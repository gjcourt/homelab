package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// sseWriter writes OpenAI chat.completion.chunk events. It is safe for the
// turn and the keep-alive goroutine to use at once. The first failed write
// marks it broken and calls onBroken (the client is gone).
type sseWriter struct {
	mu       sync.Mutex
	w        http.ResponseWriter
	flusher  http.Flusher
	rc       *http.ResponseController
	timeout  time.Duration // per-write deadline; 0 = none
	id       string
	model    string
	created  int64
	started  bool
	broken   bool
	closed   bool // the handler returned: no more writes
	lastSend time.Time
	onBroken func()
	stop     chan struct{}
	stopOnce sync.Once
}

func newSSE(w http.ResponseWriter, id, model string, now time.Time, writeTimeout time.Duration, onBroken func()) *sseWriter {
	f, _ := w.(http.Flusher)
	return &sseWriter{w: w, flusher: f, rc: http.NewResponseController(w), timeout: writeTimeout,
		id: id, model: model, created: now.Unix(), onBroken: onBroken, stop: make(chan struct{})}
}

type delta struct {
	Role             string  `json:"role,omitempty"`
	Content          *string `json:"content,omitempty"`
	ReasoningContent *string `json:"reasoning_content,omitempty"`
}

type choice struct {
	Index        int     `json:"index"`
	Delta        delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type wireUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type chunk struct {
	ID      string     `json:"id"`
	Object  string     `json:"object"`
	Created int64      `json:"created"`
	Model   string     `json:"model"`
	Choices []choice   `json:"choices"`
	Usage   *wireUsage `json:"usage,omitempty"`
}

func (s *sseWriter) raw(b string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken || s.closed {
		return errClientGone
	}
	if !s.started {
		s.started = true
		h := s.w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("X-Accel-Buffering", "no")
		s.w.WriteHeader(http.StatusOK)
	}
	// A client that stops reading must not hold the lock (and the turn)
	// forever: past the deadline the write fails and the client counts as gone.
	if s.timeout > 0 {
		_ = s.rc.SetWriteDeadline(time.Now().Add(s.timeout))
	}
	if _, err := fmt.Fprint(s.w, b); err != nil {
		s.broken = true
		if s.onBroken != nil {
			go s.onBroken()
		}
		return errClientGone
	}
	if s.flusher != nil {
		s.flusher.Flush()
	}
	s.lastSend = time.Now()
	return nil
}

func (s *sseWriter) event(c chunk) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.raw("data: " + string(b) + "\n\n")
}

func (s *sseWriter) chunk(d delta, finish *string) chunk {
	return chunk{ID: s.id, Object: "chat.completion.chunk", Created: s.created, Model: s.model,
		Choices: []choice{{Index: 0, Delta: d, FinishReason: finish}}}
}

func (s *sseWriter) begin() error { return s.event(s.chunk(delta{Role: "assistant"}, nil)) }

// Content implements claudestream.Sink.
func (s *sseWriter) Content(text string) error {
	return s.event(s.chunk(delta{Content: &text}, nil))
}

// Reasoning implements claudestream.Sink.
func (s *sseWriter) Reasoning(text string) error {
	return s.event(s.chunk(delta{ReasoningContent: &text}, nil))
}

func (s *sseWriter) finish(u *wireUsage) {
	stop := "stop"
	_ = s.event(s.chunk(delta{}, &stop))
	if u != nil {
		_ = s.event(chunk{ID: s.id, Object: "chat.completion.chunk", Created: s.created, Model: s.model, Choices: []choice{}, Usage: u})
	}
	_ = s.raw("data: [DONE]\n\n")
}

// keepalive sends an SSE comment whenever nothing was sent for interval, so
// the gap between two writes never exceeds it, until close is called.
func (s *sseWriter) keepalive(interval time.Duration) {
	t := time.NewTimer(interval)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		s.mu.Lock()
		wait := time.Until(s.lastSend.Add(interval))
		s.mu.Unlock()
		if wait <= 0 {
			if s.raw(": keepalive\n\n") != nil {
				return
			}
			wait = interval
		}
		t.Reset(wait)
	}
}

// close ends the keep-alives and refuses any later write. It holds the lock,
// so no write is in flight once it returns and the handler may return.
func (s *sseWriter) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stopOnce.Do(func() { close(s.stop) })
}
