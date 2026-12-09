package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/auth"
	"github.com/gjcourt/homelab/images/bench-chat/internal/stub"
)

// The test binary doubles as the stub claude: the bridge runs os.Args[0]
// with BENCH_CHAT_TEST_STUB=1, and TestMain hands over to stub.Main.
func TestMain(m *testing.M) {
	switch os.Getenv("BENCH_CHAT_TEST_MODE") {
	case "setsid":
		os.Exit(fakeSetsid())
	case "flood":
		os.Exit(fakeFlood())
	}
	if os.Getenv("BENCH_CHAT_TEST_STUB") == "1" {
		os.Exit(stub.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

const (
	clientKey = "client-key"
	jwtSecret = "jwt-secret"
)

type harness struct {
	t       *testing.T
	cfg     Config
	srv     *Server
	http    *httptest.Server
	stubLog string
	logBuf  *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testConfig(t *testing.T, dir string) Config {
	t.Helper()
	cfg := Defaults()
	cfg.ClientKeys = []string{clientKey}
	cfg.JWTSecret = jwtSecret
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.ClaudeHome = filepath.Join(dir, "home", ".claude")
	cfg.ClaudeBin = os.Args[0]
	cfg.ClaudeEnv = []string{
		"BENCH_CHAT_TEST_STUB=1",
		"BENCH_CHAT_STUB_LOG=" + filepath.Join(dir, "stub.log"),
		"BENCH_CHAT_STUB_TIME_SCALE=0.01", // long fixture: 200 ms a step
		"CLAUDE_CONFIG_DIR=" + cfg.ClaudeHome,
	}
	cfg.KillGrace = 300 * time.Millisecond
	cfg.Keepalive = 50 * time.Millisecond
	cfg.TurnTimeout = 30 * time.Second
	cfg.QueueTimeout = 30 * time.Second
	return cfg
}

func newHarness(t *testing.T, mutate func(*Config)) *harness {
	t.Helper()
	dir := t.TempDir()
	cfg := testConfig(t, dir)
	if mutate != nil {
		mutate(&cfg)
	}
	return startHarness(t, cfg, filepath.Join(dir, "stub.log"))
}

func startHarness(t *testing.T, cfg Config, stubLog string) *harness {
	t.Helper()
	buf := &syncBuffer{}
	srv, err := New(context.Background(), cfg, slog.New(slog.NewJSONHandler(buf, nil)))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, cfg: cfg, srv: srv, http: httptest.NewServer(srv.Handler()), stubLog: stubLog, logBuf: buf}
	t.Cleanup(func() {
		h.http.CloseClientConnections()
		h.http.Close()
		_ = srv.Close()
	})
	return h
}

func token(sub string) string {
	now := time.Now()
	return auth.Sign(jwtSecret, map[string]any{
		"sub": sub, "email": sub + "@example.invalid", "name": sub, "role": "user",
		"iss": "open-webui", "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	})
}

type msg struct{ Role, Content string }

func u(s string) msg { return msg{"user", s} }
func a(s string) msg { return msg{"assistant", s} }

type reply struct {
	status     int
	content    string
	reasoning  string
	keepalives int
	done       bool
	usage      *wireUsage
	body       string
}

type req struct {
	user, chat, model string
	msgs              []msg
	stream            *bool
	headers           map[string]string
	noAuth, noJWT     bool
}

func (h *harness) post(ctx context.Context, r req) (*http.Response, error) {
	if r.model == "" {
		r.model = ModelSonnet
	}
	stream := true
	if r.stream != nil {
		stream = *r.stream
	}
	ms := make([]map[string]string, 0, len(r.msgs))
	for _, m := range r.msgs {
		ms = append(ms, map[string]string{"role": m.Role, "content": m.Content})
	}
	body, _ := json.Marshal(map[string]any{"model": r.model, "messages": ms, "stream": stream})
	hr, _ := http.NewRequestWithContext(ctx, http.MethodPost, h.http.URL+"/v1/chat/completions", bytes.NewReader(body))
	if !r.noAuth {
		hr.Header.Set("Authorization", "Bearer "+clientKey)
	}
	if !r.noJWT {
		hr.Header.Set("X-OpenWebUI-User-Jwt", token(r.user))
	}
	if r.chat != "" {
		hr.Header.Set("X-OpenWebUI-Chat-Id", r.chat)
	}
	for k, v := range r.headers {
		hr.Header.Set(k, v)
	}
	return http.DefaultClient.Do(hr)
}

// readSSE reads a stream to its end, calling each (if set) per data event.
func readSSE(t *testing.T, body io.Reader, each func(rep *reply)) *reply {
	t.Helper()
	rep := &reply{}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		ln := sc.Text()
		switch {
		case ln == ": keepalive":
			rep.keepalives++
		case ln == "data: [DONE]":
			rep.done = true
		case strings.HasPrefix(ln, "data: "):
			var c chunk
			if err := json.Unmarshal([]byte(ln[6:]), &c); err != nil {
				t.Fatalf("bad chunk %q: %v", ln, err)
			}
			for _, ch := range c.Choices {
				if ch.Delta.Content != nil {
					rep.content += *ch.Delta.Content
				}
				if ch.Delta.ReasoningContent != nil {
					rep.reasoning += *ch.Delta.ReasoningContent
				}
			}
			if c.Usage != nil {
				rep.usage = c.Usage
			}
			if each != nil {
				each(rep)
			}
		}
	}
	return rep
}

func (h *harness) chat(r req) *reply {
	h.t.Helper()
	resp, err := h.post(context.Background(), r)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		b, _ := io.ReadAll(resp.Body)
		return &reply{status: resp.StatusCode, body: string(b)}
	}
	rep := readSSE(h.t, resp.Body, nil)
	rep.status = resp.StatusCode
	return rep
}

func (h *harness) runs() []stub.LogEntry {
	h.t.Helper()
	b, err := os.ReadFile(h.stubLog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	var out []stub.LogEntry
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e stub.LogEntry
		if err := json.Unmarshal([]byte(ln), &e); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func signAt(secret, sub string, at time.Time) string {
	return auth.Sign(secret, map[string]any{
		"sub": sub, "role": "user", "iss": "open-webui", "iat": at.Unix(), "exp": at.Add(5 * time.Minute).Unix(),
	})
}
