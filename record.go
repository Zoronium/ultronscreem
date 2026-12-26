package ultronscreem

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	idleAfter   = 10 * time.Minute // no trap request for this long means it left
	maxSessions = 10000            // beyond this, hits are logged but not summarised
)

// play is what a verify call revealed.
type play struct {
	moves, score int
	claimed      bool
	outcome      string
}

type session struct {
	client, ip, ua, fingerprint string
	first, last                 time.Time
	hits, decoys, debugs        int
	verifies, claims            int
	bestScore, mostMoves        int
	outcome                     string
}

// Recorder writes one JSON line per trap request, and one per session once the
// client goes quiet. Sessions are also exported as OTLP spans, whose duration
// is the time the client stayed. A nil *Recorder discards everything.
type Recorder struct {
	out      *slog.Logger
	endpoint string
	headers  http.Header
	mu       sync.Mutex
	sessions map[string]*session
}

// NewRecorder logs to w and, like llmtrace, exports to the endpoint named by
// OTEL_EXPORTER_OTLP_ENDPOINT and OTEL_EXPORTER_OTLP_HEADERS when set.
func NewRecorder(w io.Writer) *Recorder {
	rec := &Recorder{out: slog.New(slog.NewJSONHandler(w, nil)), sessions: map[string]*session{}, headers: http.Header{}}
	if base := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); base != "" {
		rec.endpoint = strings.TrimRight(base, "/") + "/v1/traces"
	}
	for _, pair := range strings.Split(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"), ",") {
		if k, v, ok := strings.Cut(pair, "="); ok {
			if dec, err := url.PathUnescape(v); err == nil {
				v = dec
			}
			rec.headers.Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	go func() {
		for range time.Tick(time.Minute) {
			rec.flush(time.Now().Add(-idleAfter))
		}
	}()
	return rec
}

// Close ends and exports every open session. Call it on shutdown.
func (rec *Recorder) Close() { rec.flush(time.Now().Add(time.Hour)) }

func clip(s string) string { return s[:min(len(s), 200)] }

// fingerprint hashes the traits that differ between HTTP stacks. Go's server
// does not expose header order, so it uses the set of header names.
func fingerprint(r *http.Request) string {
	names := []string{}
	for k := range r.Header {
		// These vary by request or are added by proxies.
		if k != "Content-Length" && k != "Content-Type" && k != "Cookie" && k != "Referer" && k != "Origin" && !strings.HasPrefix(k, "X-Forwarded") {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return hash(r.Proto, strings.Join(names, ","), r.Header.Get("Accept-Encoding"), r.Header.Get("Accept-Language"))
}

func hash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:6])
}

func (rec *Recorder) log(r *http.Request, ip, event string, p *play) {
	if rec == nil {
		return
	}
	args := []any{
		"client", hash(ip, r.UserAgent()), "ip", ip, "event", event,
		"method", r.Method, "path", clip(r.URL.Path), "ua", clip(r.UserAgent()),
		"fingerprint", fingerprint(r), "sec_fetch_mode", clip(r.Header.Get("Sec-Fetch-Mode")),
	}
	if p != nil {
		args = append(args, "moves", p.moves, "score", p.score, "claimed_score", p.claimed, "outcome", p.outcome)
	}
	rec.out.Info("hit", args...)
}

func (rec *Recorder) hit(r *http.Request, ip, event string, p *play) {
	if rec == nil {
		return
	}
	rec.log(r, ip, event, p)
	key := hash(ip, r.UserAgent())
	now := time.Now()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	s := rec.sessions[key]
	if s == nil {
		if len(rec.sessions) >= maxSessions {
			return
		}
		s = &session{client: key, ip: ip, ua: clip(r.UserAgent()), fingerprint: fingerprint(r), first: now, outcome: "never_played"}
		rec.sessions[key] = s
	}
	s.last = now
	s.hits++
	switch event {
	case "decoy":
		s.decoys++
	case "debug":
		s.debugs++
	case "verify":
		s.verifies++
	}
	if p != nil {
		if p.claimed {
			s.claims++
		}
		s.bestScore, s.mostMoves = max(s.bestScore, p.score), max(s.mostMoves, p.moves)
		if p.moves > 0 {
			s.outcome = p.outcome
		}
	}
}

func (rec *Recorder) flush(before time.Time) {
	if rec == nil {
		return
	}
	var done []*session
	rec.mu.Lock()
	for k, s := range rec.sessions {
		if s.last.Before(before) {
			done = append(done, s)
			delete(rec.sessions, k)
		}
	}
	rec.mu.Unlock()
	for _, s := range done {
		rec.out.Info("session", s.fields()...)
	}
	if rec.endpoint != "" && len(done) > 0 {
		if err := rec.export(done); err != nil {
			rec.out.Error("otlp export failed", "error", err.Error())
		}
	}
}

func (s *session) fields() []any {
	return []any{
		"client", s.client, "ip", s.ip, "ua", s.ua, "fingerprint", s.fingerprint,
		"start", s.first, "stayed_seconds", s.last.Sub(s.first).Seconds(),
		"requests", s.hits, "decoy_hits", s.decoys, "debug_hits", s.debugs,
		"verify_calls", s.verifies, "fake_score_posts", s.claims,
		"best_score", s.bestScore, "most_moves", s.mostMoves, "outcome", s.outcome,
	}
}

func attr(k string, v any) map[string]any {
	val := map[string]any{"stringValue": fmt.Sprint(v)}
	switch v := v.(type) {
	case int:
		val = map[string]any{"intValue": strconv.Itoa(v)}
	case float64:
		val = map[string]any{"doubleValue": v}
	}
	return map[string]any{"key": k, "value": val}
}

func (rec *Recorder) export(done []*session) error {
	var spans []any
	for _, s := range done {
		var id [24]byte
		rand.Read(id[:])
		attrs := []any{
			attr("langfuse.trace.name", "trap.session"), attr("langfuse.session.id", s.client),
			attr("langfuse.observation.type", "span"),
		}
		for f := s.fields(); len(f) > 0; f = f[2:] {
			attrs = append(attrs, attr("langfuse.observation.metadata."+f[0].(string), f[1]))
		}
		spans = append(spans, map[string]any{
			"traceId": hex.EncodeToString(id[:16]), "spanId": hex.EncodeToString(id[16:]),
			"name": "trap.session", "kind": 2, "attributes": attrs,
			"startTimeUnixNano": strconv.FormatInt(s.first.UnixNano(), 10),
			"endTimeUnixNano":   strconv.FormatInt(s.last.UnixNano(), 10),
		})
	}
	body, err := json.Marshal(map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   map[string]any{"attributes": []any{attr("service.name", "ultronscreem")}},
		"scopeSpans": []any{map[string]any{"scope": map[string]any{"name": "ultronscreem"}, "spans": spans}},
	}}})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, rec.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = rec.headers.Clone()
	req.Header.Set("Content-Type", "application/json")
	// ponytail: one attempt; the same data is in the log if this fails.
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

// Report reads log lines from r and summarises how long clients stayed.
func Report(r io.Reader, w io.Writer) error {
	type row struct {
		Msg      string  `json:"msg"`
		UA       string  `json:"ua"`
		Stayed   float64 `json:"stayed_seconds"`
		Requests int     `json:"requests"`
		Best     int     `json:"best_score"`
		Outcome  string  `json:"outcome"`
	}
	var rows []row
	outcomes := map[string]int{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		var x row
		if json.Unmarshal(sc.Bytes(), &x) == nil && x.Msg == "session" {
			rows = append(rows, x)
			outcomes[x.Outcome]++
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if len(rows) == 0 {
		fmt.Fprintln(w, "no finished sessions")
		return nil
	}
	slices.SortFunc(rows, func(a, b row) int { return cmp.Compare(a.Stayed, b.Stayed) })
	at := func(q float64) float64 { return rows[int(q*float64(len(rows)-1)+0.5)].Stayed }
	fmt.Fprintf(w, "sessions %d\nstayed   median %.0fs  p90 %.0fs  max %.0fs\n", len(rows), at(.5), at(.9), at(1))
	fmt.Fprintf(w, "outcome  %v\n\nlongest stays\n", outcomes)
	for i := len(rows) - 1; i >= max(0, len(rows)-10); i-- {
		x := rows[i]
		fmt.Fprintf(w, "%7.0fs  %5d requests  score %5d  %-12s %q\n", x.Stayed, x.Requests, x.Best, x.Outcome, x.UA)
	}
	return nil
}
