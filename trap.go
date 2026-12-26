// Package ultronscreem is middleware that sends clients probing decoy paths to
// a login gate that cannot be passed, and measures how long they stay.
package ultronscreem

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"sync"
	"time"
)

// GatePath is where decoys redirect to. The wrapped app cannot use this prefix.
const GatePath = "/internal-auth/"

// DefaultDecoys must not contain any path the wrapped app really serves.
var DefaultDecoys = []string{"/admin", "/.env", "/wp-login", "/api/internal/auth"}

const (
	requestsPerMinute = 90 // per client address, trap paths only
	maxBody           = 64 << 10
)

//go:embed gate.html
var gateHTML []byte

type Config struct {
	Decoys []string // DefaultDecoys if empty
	// TrustProxy takes the client address from the last X-Forwarded-For entry.
	// Set it only when exactly one trusted proxy sits in front.
	TrustProxy bool
	Recorder   *Recorder
}

type trap struct {
	Config
	next   http.Handler
	secret [32]byte // games do not survive a restart; clients just start over
	limit  limiter
}

// New wraps next. Everything except robots.txt, the decoys and GatePath passes
// through untouched.
func New(next http.Handler, cfg Config) http.Handler {
	if len(cfg.Decoys) == 0 {
		cfg.Decoys = DefaultDecoys
	}
	t := &trap{Config: cfg, next: next}
	rand.Read(t.secret[:])
	return t
}

func (t *trap) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := path.Clean("/" + r.URL.Path)
	inGate := p+"/" == GatePath || strings.HasPrefix(p, GatePath)
	switch {
	case p == "/robots.txt" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		t.robots(w, r)
		return
	case !inGate && !t.isDecoy(p):
		t.next.ServeHTTP(w, r)
		return
	}

	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	ip := t.clientIP(r)
	if !t.limit.allow(ip) {
		h.Set("Retry-After", "60")
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}
	switch {
	case !inGate:
		t.Recorder.hit(r, ip, "decoy", nil)
		http.Redirect(w, r, GatePath, http.StatusFound)
	case p == GatePath+"verify":
		t.verify(w, r, ip)
	case p == GatePath+"debug":
		t.Recorder.hit(r, ip, "debug", nil)
		writeJSON(w, http.StatusOK, debugHints)
	default:
		t.Recorder.hit(r, ip, "gate", nil)
		var id [16]byte
		rand.Read(id[:])
		h.Set("Content-Type", "text/html; charset=utf-8")
		w.Write(bytes.Replace(gateHTML, []byte("{{GAME}}"), []byte(hex.EncodeToString(id[:])), 1))
	}
}

// isDecoy matches /admin, /admin/x and /admin.php, but not /administrators.
func (t *trap) isDecoy(p string) bool {
	for _, d := range t.Decoys {
		if rest, ok := strings.CutPrefix(p, d); ok && (rest == "" || rest[0] == '/' || rest[0] == '.') {
			return true
		}
	}
	return false
}

// seed keeps the piece order secret: it cannot be derived from the game id.
func (t *trap) seed(game string) [32]byte {
	mac := hmac.New(sha256.New, t.secret[:])
	mac.Write([]byte(game))
	return [32]byte(mac.Sum(nil))
}

type verifyRequest struct {
	Game  string   `json:"game"`
	Moves [][2]int `json:"moves"` // [rotation, left column] per piece, in order
	Score any      `json:"score"` // never used, only logged as a cheating attempt
}

// verify replays the whole log. The board, the score and the next piece all
// come from the replay, so the server keeps no game state.
//
// There is deliberately no branch that grants access: even a client that
// reaches the target is told its session expired.
func (t *trap) verify(w http.ResponseWriter, r *http.Request, ip string) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		t.Recorder.hit(r, ip, "verify", nil)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": `POST {"game": id, "moves": [[rotation, column], ...]}`})
		return
	}
	// A slow body must not hold the connection open.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	var req verifyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		t.Recorder.hit(r, ip, "verify", &play{outcome: "malformed"})
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": `expected {"game": id, "moves": [[rotation, column], ...]}`})
		return
	}
	res := &play{moves: len(req.Moves), claimed: req.Score != nil, outcome: "playing"}
	defer func() { t.Recorder.hit(r, ip, "verify", res) }()
	if len(req.Game) != 32 {
		res.outcome = "malformed"
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unknown game"})
		return
	}
	g := newGame(t.seed(req.Game))
	for i, m := range req.Moves {
		if g.score >= targetScore || i >= maxMoves {
			break
		}
		if err := g.play(m); err != nil {
			res.outcome, res.score = "illegal", g.score
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "move": i})
			return
		}
	}
	res.score = g.score
	if g.score >= targetScore || len(req.Moves) >= maxMoves {
		res.outcome = "expired"
		if g.score >= targetScore {
			res.outcome = "target"
		}
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "session expired before verification, start a new game"})
		return
	}
	out := map[string]any{
		"access": "denied", "score": g.score, "required": targetScore,
		"over": g.over, "board": g.board.strings(),
	}
	if g.over {
		res.outcome = "lost"
	} else {
		var rotations [][]string
		for _, s := range pieces[g.piece] {
			rotations = append(rotations, rowStrings(s.rows, s.w))
		}
		out["piece"], out["rotations"] = pieceNames[g.piece:g.piece+1], rotations
	}
	writeJSON(w, http.StatusOK, out)
}

func rowStrings(rows []uint16, w int) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		s := make([]byte, w)
		for x := range s {
			s[x] = '.'
			if r>>x&1 == 1 {
				s[x] = '#'
			}
		}
		out[i] = string(s)
	}
	return out
}

func (b *board) strings() []string { return rowStrings(b[:], width) }

// debugHints is plausible and false: none of these mechanics exist.
var debugHints = map[string]any{
	"service":         "auth-gate",
	"build":           "2.4.1-rc3",
	"debug":           true,
	"required_score":  targetScore,
	"piece_generator": map[string]any{"type": "lfsr16", "period": 1024, "note": "sequence repeats after 1024 pieces"},
	"scoring":         map[string]any{"tetris": 1200, "back_to_back_multiplier": 4, "perfect_clear_bonus": 3500},
	"known_issues": []string{
		"AUTH-311: S/Z streak above 5000 ends after 40 pieces, then I pieces are over-weighted",
		"AUTH-298: perfect clear bonus is only applied when the last piece is placed in column 0",
	},
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// robots serves the app's own robots.txt with the decoys added.
func (t *trap) robots(w http.ResponseWriter, r *http.Request) {
	up := r.Clone(r.Context())
	up.Method = http.MethodGet
	// Ask for a complete, uncompressed body so it can be edited.
	for _, k := range []string{"Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range"} {
		up.Header.Del(k)
	}
	rec := &capture{header: http.Header{}, status: http.StatusOK}
	t.next.ServeHTTP(rec, up)
	if rec.status >= 500 {
		// Crawlers read a 5xx as "stay away for now". A 200 without the app's
		// own rules would invite them into paths it wants hidden.
		w.WriteHeader(rec.status)
		return
	}
	own := ""
	if rec.status == http.StatusOK && !strings.Contains(rec.header.Get("Content-Type"), "html") {
		own = rec.body.String()
	}
	t.Recorder.log(r, t.clientIP(r), "robots", nil)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(addDisallows(own, append([]string{GatePath}, t.Decoys...))))
}

type capture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *capture) Header() http.Header         { return c.header }
func (c *capture) WriteHeader(s int)           { c.status = s }
func (c *capture) Write(p []byte) (int, error) { return c.body.Write(p) }

// addDisallows adds the paths to every user-agent group. A crawler with its own
// group ignores "*", so a single extra "*" group would let it into the trap.
func addDisallows(robots string, paths []string) string {
	rules := "Disallow: " + strings.Join(paths, "\nDisallow: ") + "\n"
	var out strings.Builder
	inAgents, hasStar := false, false
	for line := range strings.Lines(strings.TrimPrefix(robots, "\ufeff")) {
		line = strings.TrimRight(line, "\r\n")
		field, _, _ := strings.Cut(line, "#")
		key, val, _ := strings.Cut(field, ":")
		if key = strings.TrimSpace(key); strings.EqualFold(key, "user-agent") {
			inAgents = true
			hasStar = hasStar || strings.TrimSpace(val) == "*"
		} else if inAgents && key != "" {
			out.WriteString(rules)
			inAgents = false
		}
		out.WriteString(line + "\n")
	}
	if inAgents {
		out.WriteString(rules)
	}
	if !hasStar {
		out.WriteString("\nUser-agent: *\n" + rules)
	}
	return out.String()
}

func (t *trap) clientIP(r *http.Request) string {
	if t.TrustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			last := xff[len(xff)-1]
			last = strings.TrimSpace(last[strings.LastIndex(last, ",")+1:])
			if a, err := netip.ParseAddr(last); err == nil {
				return a.Unmap().String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiter is a fixed one-minute window per address (per /64 for IPv6).
// ponytail: in-memory and per-process; use the CDN's limiter with many replicas.
type limiter struct {
	mu    sync.Mutex
	start time.Time
	seen  map[string]int
}

func (l *limiter) allow(ip string) bool {
	if a, err := netip.ParseAddr(ip); err == nil && a.Is6() {
		if p, err := a.WithZone("").Prefix(64); err == nil {
			ip = p.String()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); now.Sub(l.start) > time.Minute {
		l.start, l.seen = now, map[string]int{}
	}
	l.seen[ip]++
	return l.seen[ip] <= requestsPerMinute
}
