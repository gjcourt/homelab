package claudestream_test

import (
	"bufio"
	"bytes"
	"strings"
	"testing"

	"github.com/gjcourt/homelab/images/bench-chat/internal/claudestream"
	"github.com/gjcourt/homelab/images/bench-chat/internal/stub"
)

type rec struct {
	content, reasoning strings.Builder
}

func (r *rec) Content(s string) error   { r.content.WriteString(s); return nil }
func (r *rec) Reasoning(s string) error { r.reasoning.WriteString(s); return nil }

func replay(t *testing.T, name string) (*rec, *claudestream.Translator) {
	t.Helper()
	raw, err := stub.Fixture(name)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("{{SESSION_ID}}"), []byte("sess-1"))
	raw = bytes.ReplaceAll(raw, []byte("{{CWD}}"), []byte("/data/chats/u/c"))
	r := &rec{}
	tr := claudestream.New(r, "/data/chats/u/c")
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		if err := tr.Line(sc.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	return r, tr
}

func TestTextFixture(t *testing.T) {
	r, tr := replay(t, "text")
	if got := r.content.String(); got != "hello from the fixture" {
		t.Errorf("content = %q", got)
	}
	if r.reasoning.Len() != 0 || tr.ToolCalls != 0 {
		t.Errorf("unexpected tool lines %q", r.reasoning.String())
	}
	if tr.SessionID != "sess-1" || tr.Result == nil || tr.Result.IsError || tr.Result.Usage.Output != 9 || tr.Result.CostUSD <= 0 {
		t.Errorf("result = %+v session=%q", tr.Result, tr.SessionID)
	}
}

func TestToolsFixture(t *testing.T) {
	r, tr := replay(t, "tools")
	if got, want := r.reasoning.String(), "Bash: echo fixture-ok\nRead: notes.txt\n"; got != want {
		t.Errorf("reasoning = %q, want %q", got, want)
	}
	if tr.ToolCalls != 2 {
		t.Errorf("tool calls = %d", tr.ToolCalls)
	}
	if c := r.content.String(); !strings.HasPrefix(c, "The Bash command printed") || strings.Contains(c, "fixture-ok\n") {
		t.Errorf("content = %q (tool output must not be streamed)", c)
	}
}

func TestLongFixtureSeparatesTextBlocks(t *testing.T) {
	r, tr := replay(t, "long")
	if tr.ToolCalls != 30 {
		t.Errorf("tool calls = %d", tr.ToolCalls)
	}
	if got := r.content.String(); got != "Working through the steps.\n\nAll 30 steps ran." {
		t.Errorf("content = %q", got)
	}
	if !strings.HasPrefix(r.reasoning.String(), "Bash: sleep 20 && echo step 1\n") {
		t.Errorf("reasoning = %q", r.reasoning.String()[:60])
	}
}

func TestLimitFixture(t *testing.T) {
	r, tr := replay(t, "limit")
	if !tr.LimitHit {
		t.Error("limit not detected")
	}
	// As Claude Code worded it, once.
	if got := r.content.String(); got != "You've hit your limit · resets 3pm (UTC)" {
		t.Errorf("content = %q", got)
	}
}

func TestErrorFixture(t *testing.T) {
	r, tr := replay(t, "error")
	if tr.LimitHit || tr.Result == nil || !tr.Result.IsError {
		t.Errorf("result = %+v", tr.Result)
	}
	if !strings.HasPrefix(r.content.String(), "API Error: 500") {
		t.Errorf("content = %q", r.content.String())
	}
}

func TestMaxTurnsFixture(t *testing.T) {
	_, tr := replay(t, "maxturns")
	if !tr.Result.MaxTurns() {
		t.Errorf("result = %+v", tr.Result)
	}
}

func TestResultTextOnlyWhenNothingShown(t *testing.T) {
	r := &rec{}
	tr := claudestream.New(r, "")
	_ = tr.Line([]byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}`))
	if r.content.String() != "boom" {
		t.Errorf("content = %q", r.content.String())
	}
	_ = tr.Line([]byte(`not json`))
}

func TestToolLine(t *testing.T) {
	cases := []struct{ name, input, want string }{
		{"Bash", `{"command":"go test\n  ./..."}`, "Bash: go test ./..."},
		{"Read", `{"file_path":"/data/chats/u/c/repo/main.go"}`, "Read: repo/main.go"},
		{"Read", `{"file_path":"/etc/passwd"}`, "Read: /etc/passwd"},
		{"WebFetch", `{"url":"https://example.com/a?b=c","prompt":"x"}`, "WebFetch: example.com"},
		{"WebSearch", `{"query":"go 1.27 release"}`, "WebSearch: go 1.27 release"},
		{"TodoWrite", `{"todos":[]}`, "TodoWrite: updated the task list"},
		{"mcp__x__y", `{}`, "mcp__x__y"},
		{"Bash", `{"command":"` + strings.Repeat("x", 300) + `"}`, "Bash: " + strings.Repeat("x", 153) + "…"},
	}
	for _, c := range cases {
		if got := claudestream.ToolLine(c.name, []byte(c.input), "/data/chats/u/c"); got != c.want {
			t.Errorf("ToolLine(%s, %s) = %q, want %q", c.name, c.input, got, c.want)
		}
	}
}

func TestProjectDir(t *testing.T) {
	if got := claudestream.ProjectDir("/h/.claude", "/data/chats/ab12/chat-1"); got != "/h/.claude/projects/-data-chats-ab12-chat-1" {
		t.Errorf("ProjectDir = %q", got)
	}
}
