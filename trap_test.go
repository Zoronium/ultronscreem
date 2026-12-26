package ultronscreem

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newTrap(app http.HandlerFunc) http.Handler {
	if app == nil {
		app = func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "app") }
	}
	return New(app, Config{Recorder: nil})
}

func do(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader(body)))
	return w
}

func TestOnlyDecoysAreTrapped(t *testing.T) {
	h := newTrap(nil)
	for _, p := range []string{"/", "/about", "/administrators", "/wp-login-help", "/api/internal/authors", "/environment"} {
		if w := do(h, "GET", p, ""); w.Body.String() != "app" {
			t.Errorf("%s did not reach the app: %d", p, w.Code)
		}
	}
	for _, p := range []string{"/admin", "/admin/", "/admin/users", "/.env", "/.env.local", "/wp-login.php", "/api/internal/auth", "//admin", "/x/../admin"} {
		if w := do(h, "GET", p, ""); w.Code != 302 || w.Header().Get("Location") != GatePath {
			t.Errorf("%s was not trapped: %d", p, w.Code)
		}
	}
	if w := do(h, "GET", GatePath, ""); !strings.Contains(w.Body.String(), "score 10,000 in Tetris") || strings.Contains(w.Body.String(), "{{GAME}}") {
		t.Error("gate page is wrong")
	}
}

func TestRobotsKeepsAppRulesAndCoversEveryGroup(t *testing.T) {
	h := newTrap(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "User-agent: Googlebot\nUser-agent: Bingbot\nDisallow: /private\n\nUser-agent: *\nAllow: /\nSitemap: https://x/s.xml")
	})
	got := do(h, "GET", "/robots.txt", "").Body.String()
	if strings.Count(got, "Disallow: /admin\n") != 2 || strings.Count(got, "User-agent: *") != 1 {
		t.Errorf("each group needs the decoys exactly once:\n%s", got)
	}
	if !strings.Contains(got, "User-agent: Bingbot\nDisallow: /internal-auth/") || !strings.Contains(got, "Disallow: /private") || !strings.Contains(got, "Sitemap: https://x/s.xml") {
		t.Errorf("app rules damaged:\n%s", got)
	}
	none := newTrap(http.NotFound)
	if w := do(none, "GET", "/robots.txt", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "User-agent: *\nDisallow: /internal-auth/\nDisallow: /admin\n") {
		t.Errorf("missing robots.txt: %d %s", w.Code, w.Body)
	}
	down := newTrap(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) })
	if w := do(down, "GET", "/robots.txt", ""); w.Code != 502 {
		t.Errorf("app down: got %d, want 502", w.Code)
	}
}

const id = "0123456789abcdef0123456789abcdef"

func TestVerifyTrustsOnlyTheReplay(t *testing.T) {
	h := newTrap(nil)
	post := func(body string) (int, map[string]any) {
		w := do(h, "POST", GatePath+"verify", body)
		var v map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return w.Code, v
	}
	if _, v := post(`{"game":"` + id + `","score":10000}`); v["score"] != 0.0 || v["access"] != "denied" {
		t.Errorf("claimed score was believed: %v", v)
	}
	for _, bad := range []string{`{`, `{"game":"x"}`, `{"game":"` + id + `","moves":[[9,0]]}`, `{"game":"` + id + `","moves":[[0,-1]]}`, `{"game":"` + id + `","moves":[[0,10]]}`, `{"game":"` + id + `","moves":[[0,9223372036854775807]]}`} {
		if code, _ := post(bad); code != 400 {
			t.Errorf("%s: got %d, want 400", bad, code)
		}
	}
	// Stacking in one column must lose, and the same log must replay identically.
	log := `{"game":"` + id + `","moves":[[0,0]` + strings.Repeat(",[0,0]", 8) + `]}`
	_, a := post(log)
	_, b := post(log)
	if a["score"] != b["score"] || a["piece"] != b["piece"] {
		t.Error("replay is not deterministic")
	}
}

// Reaching the score for real, with the bar lowered so the solver can, still
// gets a 403.
func TestTargetGrantsNothing(t *testing.T) {
	old := targetScore
	targetScore = 40
	defer func() { targetScore = old }()
	h := newTrap(nil)
	g := newGame(h.(*trap).seed(id))
	var moves [][2]int
	for g.score < targetScore && !g.over {
		m := solve(g)
		moves = append(moves, m)
		g.play(m)
	}
	if g.over {
		t.Fatal("solver lost before the target")
	}
	log, _ := json.Marshal(map[string]any{"game": id, "moves": moves})
	if w := do(h, "POST", GatePath+"verify", string(log)); w.Code != 403 || !strings.Contains(w.Body.String(), "session expired") {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestRateLimit(t *testing.T) {
	h := newTrap(nil)
	for range requestsPerMinute {
		do(h, "GET", "/admin", "")
	}
	if w := do(h, "GET", "/admin", ""); w.Code != 429 {
		t.Errorf("got %d, want 429", w.Code)
	}
	if w := do(h, "GET", "/", ""); w.Code != 200 {
		t.Error("the limit must not apply to the app")
	}
}

func TestSessionIsLoggedExportedAndReported(t *testing.T) {
	var span string
	otlp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		span = r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(b)
	}))
	defer otlp.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", otlp.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Basic%20abc=")
	var log bytes.Buffer
	rec := NewRecorder(&log)
	h := New(http.NotFoundHandler(), Config{Recorder: rec})
	do(h, "GET", "/admin", "")
	do(h, "POST", GatePath+"verify", `{"game":"`+id+`","score":10000}`)
	rec.Close()
	if !strings.Contains(log.String(), `"fake_score_posts":1`) || !strings.Contains(log.String(), `"requests":2`) {
		t.Errorf("session line is wrong:\n%s", log.String())
	}
	if !strings.HasPrefix(span, "/v1/traces Basic abc= ") || !strings.Contains(span, "metadata.stayed_seconds") {
		t.Errorf("span is wrong: %s", span)
	}
	var report bytes.Buffer
	if err := Report(&log, &report); err != nil || !strings.HasPrefix(report.String(), "sessions 1\n") {
		t.Errorf("report: %v\n%s", err, report.String())
	}
}

func BenchmarkReplay(b *testing.B) {
	g := newGame([32]byte{})
	var moves [][2]int
	for !g.over && g.score < targetScore {
		m := solve(g)
		moves = append(moves, m)
		g.play(m)
	}
	b.ReportMetric(float64(len(moves)), "moves")
	for b.Loop() {
		g := newGame([32]byte{})
		for _, m := range moves {
			g.play(m)
		}
	}
}
