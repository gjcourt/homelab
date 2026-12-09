// Package claudestream turns Claude Code's `--output-format stream-json
// --verbose --include-partial-messages` output into what a chat shows:
// answer text, one line per tool call, and the turn's final result.
//
// The shapes were recorded from claude 2.1.339 (internal/stub/fixtures):
//   - system/init carries session_id and model;
//   - stream_event wraps the Messages API stream; text_delta is answer text;
//   - assistant carries each finished message, including complete tool_use
//     blocks (input already assembled), and is the fallback for text that
//     wasn't streamed (synthetic messages such as a usage-limit notice);
//   - rate_limit_event status "rejected" means the subscription limit;
//   - result ends the turn with usage, cost and subtype (success,
//     error_max_turns, error_during_execution, ...).
package claudestream

import (
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Sink receives what the chat should show.
type Sink interface {
	// Content is answer text (OpenAI delta.content).
	Content(text string) error
	// Reasoning is progress shown in the collapsible thinking block
	// (OpenAI delta.reasoning_content).
	Reasoning(text string) error
}

// Usage is the token usage of a turn.
type Usage struct {
	Input         int `json:"input_tokens"`
	Output        int `json:"output_tokens"`
	CacheRead     int `json:"cache_read_input_tokens"`
	CacheCreation int `json:"cache_creation_input_tokens"`
}

// Result is the final `result` event.
type Result struct {
	Subtype        string   `json:"subtype"`
	IsError        bool     `json:"is_error"`
	Text           string   `json:"result"`
	NumTurns       int      `json:"num_turns"`
	CostUSD        float64  `json:"total_cost_usd"`
	Usage          Usage    `json:"usage"`
	APIErrorStatus int      `json:"api_error_status"`
	TerminalReason string   `json:"terminal_reason"`
	SessionID      string   `json:"session_id"`
	Errors         []string `json:"errors"`
}

// MaxTurns reports whether the turn stopped at --max-turns.
func (r *Result) MaxTurns() bool {
	return r != nil && (r.Subtype == "error_max_turns" || r.TerminalReason == "max_turns")
}

// Translator consumes stream-json lines one at a time.
type Translator struct {
	sink Sink
	cwd  string

	streamed    map[string]bool // message ids whose text arrived as deltas
	needSep     bool            // a new text block started after earlier content
	contentSent bool

	SessionID string
	Model     string
	ToolCalls int
	LimitHit  bool
	Result    *Result
}

// New returns a Translator writing to sink. cwd shortens file paths in tool
// lines to paths relative to the chat's workspace.
func New(sink Sink, cwd string) *Translator {
	return &Translator{sink: sink, cwd: cwd, streamed: map[string]bool{}}
}

// ContentSent reports whether any answer text reached the sink.
func (t *Translator) ContentSent() bool { return t.contentSent }

type line struct {
	Type         string          `json:"type"`
	Subtype      string          `json:"subtype"`
	SessionID    string          `json:"session_id"`
	Model        string          `json:"model"`
	ParentToolID *string         `json:"parent_tool_use_id"`
	APIMessageID string          `json:"api_message_id"`
	Event        json.RawMessage `json:"event"`
	Message      json.RawMessage `json:"message"`
	RateLimit    *struct {
		Status string `json:"status"`
	} `json:"rate_limit_info"`
}

type streamEvent struct {
	Type         string `json:"type"`
	ContentBlock *struct {
		Type string `json:"type"`
	} `json:"content_block"`
	Delta *struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"delta"`
}

type message struct {
	ID      string  `json:"id"`
	Content []block `json:"content"`
}

type block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Line handles one line of stream-json. Lines that aren't JSON objects are
// ignored: the CLI owns stdout, but a stray line must not end the turn.
func (t *Translator) Line(raw []byte) error {
	var l line
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil
	}
	topLevel := l.ParentToolID == nil || *l.ParentToolID == ""
	switch l.Type {
	case "system":
		if l.Subtype == "init" {
			t.SessionID, t.Model = l.SessionID, l.Model
		}
	case "stream_event":
		if !topLevel {
			return nil // a subagent's own output is not the answer
		}
		var e streamEvent
		if err := json.Unmarshal(l.Event, &e); err != nil {
			return nil
		}
		switch {
		case e.Type == "content_block_start" && e.ContentBlock != nil && e.ContentBlock.Type == "text":
			t.needSep = t.contentSent
		case e.Type == "content_block_delta" && e.Delta != nil && e.Delta.Type == "text_delta" && e.Delta.Text != "":
			t.streamed[l.APIMessageID] = true
			return t.content(e.Delta.Text)
		}
	case "assistant":
		var m message
		if err := json.Unmarshal(l.Message, &m); err != nil {
			return nil
		}
		for _, b := range m.Content {
			switch b.Type {
			case "tool_use":
				t.ToolCalls++
				if err := t.sink.Reasoning(ToolLine(b.Name, b.Input, t.cwd) + "\n"); err != nil {
					return err
				}
			case "text":
				if topLevel && !t.streamed[m.ID] && b.Text != "" {
					t.needSep = t.contentSent
					if err := t.content(b.Text); err != nil {
						return err
					}
				}
			}
		}
	case "rate_limit_event":
		if l.RateLimit != nil && l.RateLimit.Status == "rejected" {
			t.LimitHit = true
		}
	case "result":
		var r Result
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil
		}
		t.Result = &r
		if r.APIErrorStatus == 429 {
			t.LimitHit = true
		}
		// An error with nothing shown yet (an API error, a limit) reaches the
		// chat as Claude Code worded it.
		if r.IsError && !t.contentSent && strings.TrimSpace(r.Text) != "" {
			t.needSep = false
			return t.content(r.Text)
		}
	}
	return nil
}

func (t *Translator) content(s string) error {
	if t.needSep {
		s = "\n\n" + s
		t.needSep = false
	}
	t.contentSent = true
	return t.sink.Content(s)
}

const maxToolLine = 160

// ToolLine renders a tool call as one short line: "Bash: go test ./...",
// "WebFetch: example.com". Tool output is never shown.
func ToolLine(name string, input json.RawMessage, cwd string) string {
	var in map[string]any
	_ = json.Unmarshal(input, &in)
	str := func(k string) string {
		v, _ := in[k].(string)
		return v
	}
	path := func(k string) string {
		p := str(k)
		if cwd != "" {
			if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
				return rel
			}
		}
		return p
	}
	var detail string
	switch name {
	case "Bash":
		detail = str("command")
	case "Read", "Write", "Edit", "NotebookEdit":
		detail = path("file_path")
		if detail == "" {
			detail = path("notebook_path")
		}
	case "Glob", "Grep":
		detail = str("pattern")
	case "WebFetch":
		if u, err := url.Parse(str("url")); err == nil && u.Host != "" {
			detail = u.Host
		}
	case "WebSearch":
		detail = str("query")
	case "Task", "Agent":
		detail = str("description")
	case "Skill":
		detail = str("skill")
	case "TodoWrite":
		detail = "updated the task list"
	}
	detail = strings.Join(strings.Fields(detail), " ")
	if detail == "" {
		return name
	}
	return truncate(fmt.Sprintf("%s: %s", name, detail), maxToolLine)
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
