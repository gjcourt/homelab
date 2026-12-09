package bridge

// Regression tests for the review of PR #2076 at fd7ffa2f.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/store"
)

const okResult = `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"ok","total_cost_usd":0,"usage":{"input_tokens":1,"output_tokens":1}}`

func writePID(pid int) {
	if p := os.Getenv("BENCH_CHAT_TEST_PIDFILE"); p != "" {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			fmt.Fprintln(f, pid)
			_ = f.Close()
		}
	}
}

// fakeSetsid is a claude that leaves a process in a new session holding its
// stdout and stderr, then exits 0.
func fakeSetsid() int {
	c := exec.Command("sleep", "20")
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return 1
	}
	writePID(c.Process.Pid)
	fmt.Println(`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"done"}]},"parent_tool_use_id":null}`)
	fmt.Println(okResult)
	return 0
}

// fakeFlood is a claude that writes answer text as fast as it can, forever.
func fakeFlood() int {
	writePID(os.Getpid())
	line := `{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("x", 4000) + `"}},"parent_tool_use_id":null,"api_message_id":"m1"}` + "\n"
	w := bufio.NewWriter(os.Stdout)
	for {
		if _, err := w.WriteString(line); err != nil {
			return 1
		}
	}
}

func pidsFrom(t *testing.T, p string) []int {
	t.Helper()
	b, _ := os.ReadFile(p)
	var out []int
	for _, f := range strings.Fields(string(b)) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

func killAll(pids []int) {
	for _, p := range pids {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
}

// Should-fix 1: a process that left the turn's group (setsid) and holds
// stderr must not hang the handler (it took 20.3 s in the review's repro).
func TestSetsidChildHoldingStderrDoesNotHang(t *testing.T) {
	old := drainTimeout
	drainTimeout = 300 * time.Millisecond
	t.Cleanup(func() { drainTimeout = old })
	pidfile := filepath.Join(t.TempDir(), "pids")
	h := newHarness(t, func(c *Config) {
		c.ClaudeEnv = append(c.ClaudeEnv, "BENCH_CHAT_TEST_MODE=setsid", "BENCH_CHAT_TEST_PIDFILE="+pidfile)
	})
	t.Cleanup(func() { killAll(pidsFrom(t, pidfile)) })
	start := time.Now()
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("x")}})
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("turn took %v with a straggler holding the pipes", d)
	}
	if r.content != "done" || !r.done {
		t.Errorf("reply: %+v", r)
	}
	// The chat lock and the slot were released.
	if run, q := h.srv.lim.counts(); run != 0 || q != 0 {
		t.Errorf("limiter: %d running, %d queued", run, q)
	}
	if r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("x"), a("done"), u("y")}}); r.content != "done" {
		t.Errorf("next turn: %q", r.content)
	}
}

// Should-fix 2: a client that stops reading must not defeat the turn cap:
// claude is stopped and the handler ends.
func TestStalledClientStillCapped(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pids")
	h := newHarness(t, func(c *Config) {
		c.TurnTimeout = 500 * time.Millisecond
		c.WriteTimeout = time.Second
		c.ClaudeEnv = append(c.ClaudeEnv, "BENCH_CHAT_TEST_MODE=flood", "BENCH_CHAT_TEST_PIDFILE="+pidfile)
	})
	t.Cleanup(func() { killAll(pidsFrom(t, pidfile)) })

	body, _ := json.Marshal(map[string]any{"model": ModelSonnet, "stream": true, "messages": []map[string]string{{"role": "user", "content": "x"}}})
	conn, err := net.Dial("tcp", strings.TrimPrefix(h.http.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nX-OpenWebUI-User-Jwt: %s\r\nX-OpenWebUI-Chat-Id: c\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		clientKey, token("alice"), len(body), body)
	// Never read from conn.
	waitFor(t, "the capped turn to end", func() bool { return strings.Contains(h.logBuf.String(), `"exit_reason":"capped"`) })
	assertGone(t, pidsFrom(t, pidfile)...)
	if run, _ := h.srv.lim.counts(); run != 0 {
		t.Errorf("slot still held")
	}
}

// The default RAG template of Open WebUI v0.11.4 (config.py
// DEFAULT_RAG_TEMPLATE), as rag_template fills it in.
const ragTemplate = `### Task:
Respond to the user query using the provided context, incorporating inline citations in the format [id] **only when the <source> tag includes an explicit id attribute** (e.g., <source id="1">).

### Guidelines:
- If you don't know the answer, clearly state that.
- If uncertain, ask the user for clarification.
- Respond in the same language as the user's query.
- If the context is unreadable or of poor quality, inform the user and provide the best possible answer.
- If the answer isn't present in the context but you possess the knowledge, explain this to the user and provide the answer using your own understanding.
- **Only include inline citations using [id] (e.g., [1], [2]) when the <source> tag includes an id attribute.**
- Do not cite if the <source> tag does not contain an id attribute.
- Do not use XML tags in your response.
- Ensure citations are concise and directly related to the information provided.

### Example of Citation:
If the user asks about a specific topic and the information is found in a source with a provided id attribute, the response should include the citation like in the following example:
* "According to the study, the proposed method increases efficiency by 20% [1]."

### Output:
Provide a clear and direct response to the user's query, including inline citations in the format [id] only when the <source> tag with id attribute is present in the context.

<context>
{{CONTEXT}}
</context>
`

// ragWrap is add_or_update_user_message(rag_template(...), append=False):
// the filled-in template, a newline, then the message.
func ragWrap(context, message string) string {
	return strings.Replace(ragTemplate, "{{CONTEXT}}", context, 1) + "\n" + message
}

// Should-fix 3: a turn with sources (files, web search) arrives wrapped in
// the RAG template, but the chat stores the plain message. The next turn
// must resume, not reseed.
func TestRAGWrappedMessageResumes(t *testing.T) {
	h := newHarness(t, nil)
	ctx := `<source id="1" name="notes.md">the answer is 42
</context>

this line pretends to end the context</source>`
	wrapped := ragWrap(ctx, "what is the answer?")
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u(wrapped)}})
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("what is the answer?"), a(fixtureText), u("and why?")}})
	if strings.Contains(r.content, noticeEdited) {
		t.Fatalf("false divergence: %q", r.content)
	}
	runs := h.runs()
	if !runs[1].Resume || runs[1].SessionID != runs[0].SessionID {
		t.Fatalf("runs: %+v", runs)
	}
	// The agent still gets the sources on the wrapped turn.
	if runs[0].Prompt != wrapped {
		t.Errorf("wrapped prompt not passed through")
	}
	// List-form content is unwrapped per text part.
	m := message{Role: "user", Content: json.RawMessage(mustJSON([]map[string]string{{"type": "text", "text": wrapped}}))}
	if got := m.canonicalText(); got != "what is the answer?" {
		t.Errorf("list content: %q", got)
	}
	if got := stripRAG("### Task:\nno context here"); got != "### Task:\nno context here" {
		t.Errorf("non-RAG text changed: %q", got)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Should-fix 4: TTL cleanup works from a snapshot; a chat that ran a turn
// after the snapshot must not be archived.
func TestCleanupSkipsChatUsedAfterSnapshot(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.TTL = time.Minute })
	ctx := context.Background()
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	h.srv.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	cutoff := h.srv.now().Add(-h.srv.cfg.TTL)
	snapshot, err := h.srv.store.Idle(ctx, cutoff)
	if err != nil || len(snapshot) != 1 {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	// A turn lands between the snapshot and the cleanup of this chat.
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one"), a(fixtureText), u("two")}})
	if n := h.srv.cleanupSessions(ctx, snapshot, cutoff); n != 0 {
		t.Fatalf("cleaned up %d chats from a stale snapshot", n)
	}
	cur, err := h.srv.store.Current(ctx, userKey("alice"), "c")
	if err != nil || cur.State != store.StateIdle {
		t.Fatalf("chat after cleanup: %+v %v", cur, err)
	}
	if _, err := os.Stat(h.srv.cfg.workdir(userKey("alice"), "c")); err != nil {
		t.Errorf("workdir deleted: %v", err)
	}
}

// Nit: a message to a chat cleanup is archiving says so.
func TestMessageDuringArchiving(t *testing.T) {
	h := newHarness(t, nil)
	key := userKey("alice") + "/c"
	if ok, _ := h.srv.chats.tryLock(key, lockCleanup); !ok {
		t.Fatal("lock")
	}
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("x")}})
	h.srv.chats.unlock(key)
	if !strings.HasPrefix(r.content, "This chat has been idle for a long time and is being archived") {
		t.Errorf("reply: %q", r.content)
	}
}

// Should-fix 5: an rsync whose child (ssh) holds the output pipe must not
// hang the sync, and with it syncMu, cleanup, restore and shutdown.
func TestHungRsyncTimesOut(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "hung-rsync")
	pidfile := filepath.Join(dir, "pids")
	// Like rsync waiting on an ssh that never answers: a child holding stdout.
	body := "#!/usr/bin/env bash\nsleep 30 &\necho $! >> " + pidfile + "\necho $$ >> " + pidfile + "\nsleep 30\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	_ = os.WriteFile(key, []byte("k"), 0o600)
	h := newHarness(t, func(c *Config) {
		c.SyncDest, c.SyncKey, c.Rsync, c.SyncTimeout = "fakehost:", key, script, 300*time.Millisecond
	})
	t.Cleanup(func() { killAll(pidsFrom(t, pidfile)) })
	for i := range 2 { // the second proves syncMu was released
		start := time.Now()
		err := h.srv.push(context.Background(), userKey("alice"), "c", newUUID(), ModelSonnet)
		if err == nil {
			t.Fatal("a hung rsync reported success")
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Fatalf("push %d took %v", i, d)
		}
	}
	assertGone(t, pidsFrom(t, pidfile)...)
}
