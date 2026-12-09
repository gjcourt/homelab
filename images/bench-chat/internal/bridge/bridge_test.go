package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/store"
)

const fixtureText = "hello from the fixture"

func ptr[T any](v T) *T { return &v }

// Staging acceptance test 1: the second message resumes the first's session.
func TestSecondMessageResumes(t *testing.T) {
	h := newHarness(t, nil)
	r1 := h.chat(req{user: "alice", chat: "chat-1", msgs: []msg{u("first")}})
	if r1.content != fixtureText || !r1.done || r1.usage == nil || r1.usage.CompletionTokens != 9 {
		t.Fatalf("turn 1: %+v", r1)
	}
	r2 := h.chat(req{user: "alice", chat: "chat-1", msgs: []msg{u("first"), a(fixtureText), u("second")}})
	if r2.content != fixtureText {
		t.Fatalf("turn 2: %+v", r2)
	}
	runs := h.runs()
	if len(runs) != 2 || runs[0].Resume || !runs[1].Resume || runs[0].SessionID != runs[1].SessionID {
		t.Fatalf("runs: %+v", runs)
	}
	if runs[1].Prompt != "second" {
		t.Errorf("only the newest message is the prompt; got %q", runs[1].Prompt)
	}
	cur, err := h.srv.store.Current(context.Background(), userKey("alice"), "chat-1")
	if err != nil || cur.SessionID != runs[0].SessionID || len(cur.TurnHashes) != 2 || cur.State != store.StateIdle {
		t.Fatalf("map: %+v %v", cur, err)
	}
	if want := h.srv.cfg.workdir(userKey("alice"), "chat-1"); runs[0].Cwd != want {
		t.Errorf("cwd = %s, want %s", runs[0].Cwd, want)
	}
	for _, arg := range []string{"--permission-prompts", "--max-turns", "--allowedTools", "--include-partial-messages"} {
		if !strings.Contains(strings.Join(runs[0].Args, " "), arg) {
			t.Errorf("claude args lack %s: %v", arg, runs[0].Args)
		}
	}
}

// Staging acceptance test 2: two chats, two sessions; a chat id replayed
// with another user's JWT doesn't reach the first user's session.
func TestSessionsAreKeyedByUserAndChat(t *testing.T) {
	h := newHarness(t, nil)
	h.chat(req{user: "alice", chat: "chat-a", msgs: []msg{u("a1")}})
	h.chat(req{user: "alice", chat: "chat-b", msgs: []msg{u("b1")}})
	rb := h.chat(req{user: "bob", chat: "chat-a", msgs: []msg{u("a1"), a(fixtureText), u("a2")}})
	runs := h.runs()
	if len(runs) != 3 {
		t.Fatalf("runs: %d", len(runs))
	}
	if runs[0].SessionID == runs[1].SessionID {
		t.Error("two chats share a session")
	}
	if runs[2].Resume || runs[2].SessionID == runs[0].SessionID {
		t.Errorf("bob reached alice's session: %+v", runs[2])
	}
	if !strings.HasPrefix(rb.content, noticeNoSession) {
		t.Errorf("bob's reply: %q", rb.content)
	}
	if runs[2].Cwd != h.srv.cfg.workdir(userKey("bob"), "chat-a") || userKey("bob") == userKey("alice") {
		t.Errorf("bob's workspace: %s", runs[2].Cwd)
	}
}

// Staging acceptance test 3: bad credentials are 401 and start nothing.
func TestAuth(t *testing.T) {
	h := newHarness(t, nil)
	now := time.Now()
	expired := func() string {
		return signFor(jwtSecret, now.Add(-time.Hour))
	}
	cases := map[string]req{
		"no key":   {user: "alice", chat: "c", msgs: []msg{u("x")}, noAuth: true},
		"bad key":  {user: "alice", chat: "c", msgs: []msg{u("x")}, noAuth: true, headers: map[string]string{"Authorization": "Bearer nope"}},
		"no jwt":   {user: "alice", chat: "c", msgs: []msg{u("x")}, noJWT: true},
		"expired":  {user: "alice", chat: "c", msgs: []msg{u("x")}, noJWT: true, headers: map[string]string{"X-OpenWebUI-User-Jwt": expired()}},
		"forged":   {user: "alice", chat: "c", msgs: []msg{u("x")}, noJWT: true, headers: map[string]string{"X-OpenWebUI-User-Jwt": signFor("other-secret", now)}},
		"plain id": {user: "alice", chat: "c", msgs: []msg{u("x")}, noJWT: true, headers: map[string]string{"X-OpenWebUI-User-Id": "alice"}},
	}
	for name, r := range cases {
		if rep := h.chat(r); rep.status != http.StatusUnauthorized {
			t.Errorf("%s: status %d", name, rep.status)
		}
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("a rejected request started claude: %+v", runs)
	}
	if rep := h.chat(req{user: "carol", chat: "c", msgs: []msg{u("x")}}); rep.content != fixtureText {
		t.Fatalf("second account: %+v", rep)
	}
	if _, err := os.Stat(h.srv.cfg.workdir(userKey("carol"), "c")); err != nil {
		t.Errorf("carol's workspace: %v", err)
	}

	// /v1/models needs the key only.
	get := func(auth string) *http.Response {
		r, _ := http.NewRequest(http.MethodGet, h.http.URL+"/v1/models", nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := get(""); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("models without key: %d", resp.StatusCode)
	}
	resp := get("Bearer " + clientKey)
	defer resp.Body.Close()
	var list struct {
		Data []struct{ ID string } `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	if len(list.Data) != 3 || list.Data[0].ID != ModelOpus || list.Data[1].ID != ModelSonnet || list.Data[2].ID != ModelTask {
		t.Errorf("models: %+v", list)
	}
}

func signFor(secret string, at time.Time) string {
	return signAt(secret, "alice", at)
}

// Staging acceptance test 4: an edited earlier message starts a new session
// with a notice; the old row is kept. Regenerating does the same.
func TestDivergenceReseeds(t *testing.T) {
	h := newHarness(t, nil)
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one"), a(fixtureText), u("two")}})
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one EDITED"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, noticeEdited+"\n\n") || !strings.HasSuffix(r.content, fixtureText) {
		t.Fatalf("reply: %q", r.content)
	}
	runs := h.runs()
	last := runs[len(runs)-1]
	if last.Resume || last.SessionID == runs[0].SessionID {
		t.Fatalf("edited history resumed the old session: %+v", last)
	}
	if !strings.Contains(last.Prompt, "<user>\none EDITED\n</user>") || !strings.HasSuffix(last.Prompt, "two") {
		t.Errorf("seed prompt: %q", last.Prompt)
	}
	hist, _ := h.srv.store.History(context.Background(), userKey("alice"), "c")
	if len(hist) != 2 || hist[0].State != store.StateSuperseded || hist[1].SessionID != last.SessionID {
		t.Fatalf("history: %+v", hist)
	}

	// Regenerate: the same request again; the session already answered it.
	r = h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one EDITED"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, noticeEdited) {
		t.Errorf("regenerate: %q", r.content)
	}
}

// Staging acceptance test 5: tasks never reach claude; stream:false is refused.
func TestTaskDecoyAndNoStream(t *testing.T) {
	h := newHarness(t, nil)
	r := h.chat(req{user: "alice", chat: "c", model: ModelTask, msgs: []msg{u("### Task: title")}})
	if r.content != "{}" || !r.done {
		t.Errorf("streamed task: %+v", r)
	}
	resp, err := h.post(context.Background(), req{user: "alice", chat: "c", model: ModelTask, stream: ptr(false), msgs: []msg{u("### Task: tags")}})
	if err != nil {
		t.Fatal(err)
	}
	var cc struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cc)
	resp.Body.Close()
	if resp.StatusCode != 200 || len(cc.Choices) != 1 || cc.Choices[0].Message.Content != "{}" {
		t.Errorf("task: %d %+v", resp.StatusCode, cc)
	}
	if r := h.chat(req{user: "alice", chat: "c", stream: ptr(false), msgs: []msg{u("x")}}); r.status != http.StatusBadRequest {
		t.Errorf("stream:false to bench-sonnet: %d", r.status)
	}
	if r := h.chat(req{user: "alice", chat: "c", model: "gpt-4", msgs: []msg{u("x")}}); r.status != http.StatusNotFound {
		t.Errorf("unknown model: %d", r.status)
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("claude ran %d times", len(runs))
	}
}

// Staging acceptance test 6: the long fixture streams tool lines and
// keep-alives; the turn cap stops it with the closing line; the next
// message resumes.
func TestLongTurnCapAndKeepalive(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.TurnTimeout = time.Second })
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("go [fixture:long]")}})
	if !strings.HasPrefix(r.reasoning, "Bash: sleep 20 && echo step 1\nBash: sleep 20 && echo step 2\n") {
		t.Errorf("reasoning: %q", r.reasoning)
	}
	if r.keepalives == 0 {
		t.Error("no keep-alives during 200 ms silences with a 50 ms interval")
	}
	if !strings.HasSuffix(r.content, "Stopped after 1s; send a message to carry on.") || !r.done {
		t.Errorf("content: %q", r.content)
	}
	runs := h.runs()
	assertGone(t, runs[0].PID, runs[0].ChildPID)
	h.srv.cfg.TurnTimeout = 30 * time.Second
	r = h.chat(req{user: "alice", chat: "c", msgs: []msg{u("go [fixture:long]"), a(r.content), u("carry on")}})
	runs = h.runs()
	if len(runs) != 2 || !runs[1].Resume || runs[1].SessionID != runs[0].SessionID || r.content != fixtureText {
		t.Fatalf("after the cap: %+v %q", runs, r.content)
	}
	if !strings.Contains(h.logBuf.String(), `"exit_reason":"capped"`) {
		t.Error("capped turn not logged")
	}
}

func TestKeepaliveInterval(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Keepalive = 100 * time.Millisecond })
	resp, err := h.post(context.Background(), req{user: "alice", chat: "c", msgs: []msg{u("[fixture:long]")}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	// Read for a second, timing the gap between any two lines.
	buf := make([]byte, 64<<10)
	last, worst := time.Now(), time.Duration(0)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if _, err := resp.Body.Read(buf); err != nil {
			break
		}
		if g := time.Since(last); g > worst {
			worst = g
		}
		last = time.Now()
	}
	if worst > 180*time.Millisecond { // 100 ms interval plus scheduling slack
		t.Errorf("longest silence %v with a 100 ms keep-alive", worst)
	}
}

// assertGone checks the processes are gone (or zombies awaiting their
// reaper, which no longer run).
func assertGone(t *testing.T, pids ...int) {
	t.Helper()
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		waitFor(t, "process exit", func() bool {
			if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
				return true
			}
			b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
			return err == nil && strings.Contains(string(b), ") Z ")
		})
	}
}

// Staging acceptance test 7: closing the stream kills the process group.
func TestDisconnectKillsProcessGroup(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	resp, err := h.post(ctx, req{user: "alice", chat: "c", msgs: []msg{u("[fixture:long]")}})
	if err != nil {
		t.Fatal(err)
	}
	readSSE(t, resp.Body, func(rep *reply) {
		if strings.Count(rep.reasoning, "\n") >= 2 {
			cancel()
		}
	})
	resp.Body.Close()
	waitFor(t, "stub run logged", func() bool { return len(h.runs()) == 1 })
	run := h.runs()[0]
	if run.ChildPID == 0 {
		t.Fatal("the long fixture's child wasn't started")
	}
	assertGone(t, run.PID, run.ChildPID)
	waitFor(t, "turn logged", func() bool { return strings.Contains(h.logBuf.String(), `"exit_reason":"stopped"`) })
	cur, _ := h.srv.store.Current(context.Background(), userKey("alice"), "c")
	if cur.State != store.StateIdle {
		t.Errorf("state after stop: %s", cur.State)
	}
}

// Staging acceptance test 8: a fourth turn queues and says so; a second turn
// in a running chat is refused; the queue times out.
func TestConcurrencyCaps(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.QueueTimeout = 2 * time.Second })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, 3)
	for i := range 3 {
		go func() {
			resp, err := h.post(ctx, req{user: "alice", chat: "busy-" + strconv.Itoa(i), msgs: []msg{u("[fixture:long]")}})
			if err != nil {
				return
			}
			defer resp.Body.Close()
			once := false
			readSSE(t, resp.Body, func(rep *reply) {
				if !once && rep.reasoning != "" {
					once = true
					started <- struct{}{}
				}
			})
		}()
	}
	for range 3 {
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("three turns didn't start")
		}
	}
	if r := h.chat(req{user: "alice", chat: "busy-0", msgs: []msg{u("again")}}); !strings.HasPrefix(r.content, "A turn is still running in this chat") {
		t.Errorf("second turn in a running chat: %q", r.content)
	}
	r := h.chat(req{user: "alice", chat: "fourth", msgs: []msg{u("x")}})
	if !strings.HasPrefix(r.reasoning, "Queued: number 1 in line; all 3 turn slots are busy.") {
		t.Errorf("queued reasoning: %q", r.reasoning)
	}
	if !strings.HasPrefix(r.content, "Still queued after 2s") {
		t.Errorf("queue timeout: %q", r.content)
	}
	if n := len(h.runs()); n != 3 {
		t.Errorf("claude ran %d times, want 3", n)
	}
	cancel()
	waitFor(t, "slots free", func() bool { run, q := h.srv.lim.counts(); return run == 0 && q == 0 })
	if r := h.chat(req{user: "alice", chat: "fourth", msgs: []msg{u("x")}}); r.content != fixtureText {
		t.Errorf("after the queue drained: %q", r.content)
	}
}

// Staging acceptance test 9: TTL cleanup deletes the workspace, tombstones
// the row, and the next message starts a new seeded session.
func TestTTLCleanup(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.TTL = time.Minute })
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	wd := h.srv.cfg.workdir(userKey("alice"), "c")
	if err := os.WriteFile(filepath.Join(wd, "clone.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, _ := h.srv.CleanupOnce(context.Background()); n != 0 {
		t.Fatal("cleaned up a fresh chat")
	}
	h.srv.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if n, err := h.srv.CleanupOnce(context.Background()); n != 1 || err != nil {
		t.Fatalf("cleanup: %d %v", n, err)
	}
	if _, err := os.Stat(wd); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workdir still there: %v", err)
	}
	hist, _ := h.srv.store.History(context.Background(), userKey("alice"), "c")
	if len(hist) != 1 || hist[0].State != store.StateTombstoned {
		t.Fatalf("history: %+v", hist)
	}
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, "This chat's agent session was cleaned up after 1 min idle") {
		t.Errorf("reply: %q", r.content)
	}
	runs := h.runs()
	if runs[1].Resume || runs[1].SessionID == runs[0].SessionID || !strings.Contains(runs[1].Prompt, "<conversation>") {
		t.Errorf("after cleanup: %+v", runs[1])
	}
}

// Staging acceptance test 12: a mid-chat model switch keeps the chat's model
// and says so.
func TestModelSwitchKeepsModel(t *testing.T) {
	h := newHarness(t, nil)
	h.chat(req{user: "alice", chat: "c", model: ModelSonnet, msgs: []msg{u("one")}})
	r := h.chat(req{user: "alice", chat: "c", model: ModelOpus, msgs: []msg{u("one"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, "This chat runs on Sonnet; start a new chat to use Opus.\n\n") {
		t.Errorf("reply: %q", r.content)
	}
	runs := h.runs()
	if runs[1].Model != "sonnet" || !runs[1].Resume {
		t.Errorf("run: %+v", runs[1])
	}
	if !strings.Contains(h.logBuf.String(), `"model":"bench-sonnet","requested_model":"bench-opus"`) {
		t.Error("log doesn't show the kept model")
	}
	h.chat(req{user: "alice", chat: "o", model: ModelOpus, msgs: []msg{u("one")}})
	if runs := h.runs(); runs[2].Model != "opus" {
		t.Errorf("opus chat ran %q", runs[2].Model)
	}
}

func TestRefusedChatIDs(t *testing.T) {
	h := newHarness(t, nil)
	cases := map[string]string{
		"":                       "This request carries no chat id",
		"temporary:abc":          "Temporary chats can't run a bench agent",
		"local:abc":              "Temporary chats can't run a bench agent",
		"../../etc":              "This chat's id isn't one the bridge can use",
		"channel:" + "x":         "This chat's id isn't one the bridge can use",
		strings.Repeat("x", 200): "This chat's id isn't one the bridge can use",
	}
	for id, want := range cases {
		if r := h.chat(req{user: "alice", chat: id, msgs: []msg{u("x")}}); !strings.HasPrefix(r.content, want) || !r.done {
			t.Errorf("chat id %q: %q", id, r.content)
		}
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("claude ran: %+v", runs)
	}
}

func TestInterruptedTurnResumesWithNotice(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(t, dir)
	h := startHarness(t, cfg, filepath.Join(dir, "stub.log"))
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	cur, _ := h.srv.store.Current(context.Background(), userKey("alice"), "c")
	// As if the bridge died mid-turn two: the row was left running.
	if err := h.srv.store.Resume(context.Background(), cur.SessionID, append(cur.TurnHashes, hashText("two")), time.Now()); err != nil {
		t.Fatal(err)
	}
	h.http.Close()
	_ = h.srv.Close()

	h2 := startHarness(t, cfg, filepath.Join(dir, "stub.log"))
	if !strings.Contains(h2.logBuf.String(), `"interrupted_turns":1`) {
		t.Errorf("startup log: %s", h2.logBuf.String())
	}
	r := h2.chat(req{user: "alice", chat: "c", msgs: []msg{u("one"), a(fixtureText), u("two"), a(""), u("three")}})
	if !strings.HasPrefix(r.content, noticeInterrupted) {
		t.Errorf("reply: %q", r.content)
	}
	if runs := h2.runs(); !runs[len(runs)-1].Resume || runs[len(runs)-1].SessionID != cur.SessionID {
		t.Errorf("runs: %+v", runs)
	}
}

func TestLimitAndErrorPassThrough(t *testing.T) {
	h := newHarness(t, nil)
	if r := h.chat(req{user: "alice", chat: "l", msgs: []msg{u("[fixture:limit]")}}); r.content != "You've hit your limit · resets 3pm (UTC)" {
		t.Errorf("limit: %q", r.content)
	}
	if !strings.Contains(h.logBuf.String(), `"exit_reason":"limit"`) {
		t.Error("limit not logged")
	}
	if r := h.chat(req{user: "alice", chat: "e", msgs: []msg{u("[fixture:error]")}}); !strings.HasPrefix(r.content, "API Error: 500") {
		t.Errorf("error: %q", r.content)
	}
	if !strings.Contains(h.logBuf.String(), `"exit_reason":"error"`) {
		t.Error("error not logged")
	}
	r := h.chat(req{user: "alice", chat: "m", msgs: []msg{u("[fixture:maxturns]")}})
	if !strings.HasSuffix(r.content, "Stopped after 200 agent steps, the limit for one turn; send a message to carry on.") {
		t.Errorf("max turns: %q", r.content)
	}
}

func TestLostSessionReseeds(t *testing.T) {
	h := newHarness(t, nil)
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	if err := os.RemoveAll(h.srv.projectDir(userKey("alice"), "c")); err != nil {
		t.Fatal(err)
	}
	r := h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, noticeLost) || !strings.HasSuffix(r.content, fixtureText) {
		t.Errorf("reply: %q", r.content)
	}
	runs := h.runs()
	if len(runs) != 3 || !runs[1].Resume || runs[2].Resume {
		t.Fatalf("runs: %+v", runs)
	}
}

func writeFakeRsync(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "fake-rsync")
	script := `#!/usr/bin/env bash
echo "$*" >> "$FAKE_RSYNC_LOG"
args=()
for a in "$@"; do
  if [[ $a == fakehost:* ]]; then a="$FAKE_REMOTE/${a#fakehost:}"; fi
  args+=("$a")
done
exec rsync "${args[@]}"
`
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRecordSyncAndRestore(t *testing.T) {
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote")
	rlog := filepath.Join(dir, "rsync.log")
	_ = os.MkdirAll(remote, 0o700)
	key := filepath.Join(dir, "id_inbox")
	_ = os.WriteFile(key, []byte("k"), 0o600)
	mk := func(sub string) Config {
		cfg := testConfig(t, filepath.Join(dir, sub))
		cfg.SyncDest, cfg.SyncKey, cfg.Rsync = "fakehost:", key, writeFakeRsync(t, dir)
		cfg.ClaudeEnv = append(cfg.ClaudeEnv, "FAKE_REMOTE="+remote, "FAKE_RSYNC_LOG="+rlog,
			"BENCH_CHAT_STUB_LOG="+filepath.Join(dir, "stub.log"))
		return cfg
	}
	h := startHarness(t, mk("pod1"), filepath.Join(dir, "stub.log"))
	h.chat(req{user: "alice", chat: "c", model: ModelOpus, msgs: []msg{u("one")}})
	h.srv.bg.Wait()
	sid := h.runs()[0].SessionID
	base := filepath.Join(remote, "chats", userKey("alice"), "c")
	if _, err := os.Stat(filepath.Join(base, "transcripts", sid+".jsonl")); err != nil {
		t.Fatalf("transcript not on the record: %v", err)
	}
	var meta recordMeta
	b, _ := os.ReadFile(filepath.Join(base, "meta.json"))
	if json.Unmarshal(b, &meta) != nil || meta.SessionID != sid || meta.Model != ModelOpus {
		t.Fatalf("meta: %s", b)
	}

	// The volume is lost: a new pod, empty data and home.
	h2 := startHarness(t, mk("pod2"), filepath.Join(dir, "stub.log"))
	r := h2.chat(req{user: "alice", chat: "c", model: ModelOpus, msgs: []msg{u("one"), a(fixtureText), u("two")}})
	if !strings.HasPrefix(r.content, noticeRestored+"\n\n"+fixtureText) {
		t.Errorf("reply: %q", r.content)
	}
	runs := h2.runs()
	if last := runs[len(runs)-1]; !last.Resume || last.SessionID != sid || last.Model != "opus" {
		t.Errorf("restored run: %+v", last)
	}

	// TTL cleanup syncs, then removes transcripts too.
	h2.srv.bg.Wait()
	h2.srv.cfg.TTL = time.Minute
	h2.srv.now = func() time.Time { return time.Now().Add(time.Hour) }
	if n, _ := h2.srv.CleanupOnce(context.Background()); n != 1 {
		t.Fatal("cleanup didn't run")
	}
	if _, err := os.Stat(h2.srv.projectDir(userKey("alice"), "c")); !errors.Is(err, os.ErrNotExist) {
		t.Error("transcripts kept after a successful final sync")
	}
}

func TestSyncOffWithoutKey(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, func(c *Config) {
		c.SyncDest, c.SyncKey, c.Rsync = "fakehost:", filepath.Join(dir, "missing-key"), writeFakeRsync(t, dir)
		c.ClaudeEnv = append(c.ClaudeEnv, "FAKE_RSYNC_LOG="+filepath.Join(dir, "rsync.log"))
	})
	if h.cfg.SyncEnabled() {
		t.Fatal("sync enabled without its key")
	}
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("one")}})
	h.chat(req{user: "alice", chat: "d", msgs: []msg{u("one"), a("x"), u("two")}})
	h.srv.bg.Wait()
	if _, err := os.Stat(filepath.Join(dir, "rsync.log")); !errors.Is(err, os.ErrNotExist) {
		t.Error("rsync ran with the sync off")
	}
	// With the sync off, cleanup keeps the transcripts (they aren't anywhere else).
	h.srv.cfg.TTL = time.Minute
	h.srv.now = func() time.Time { return time.Now().Add(time.Hour) }
	if n, _ := h.srv.CleanupOnce(context.Background()); n != 2 {
		t.Fatal("cleanup didn't run")
	}
	if _, err := os.Stat(h.srv.projectDir(userKey("alice"), "c")); err != nil {
		t.Error("transcripts deleted although they're on no record")
	}
}

// What is logged: one line per turn, no chat content.
func TestLogHasNoChatContent(t *testing.T) {
	h := newHarness(t, nil)
	secret := "the-secret-prompt-words"
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u(secret + " [fixture:tools]")}})
	logs := h.logBuf.String()
	for _, banned := range []string{secret, "fixture-ok", "echo", "notes.txt", "The Bash command", "alice"} {
		if strings.Contains(logs, banned) {
			t.Errorf("log contains %q:\n%s", banned, logs)
		}
	}
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs), "\n") {
		if strings.Contains(l, `"msg":"turn"`) {
			_ = json.Unmarshal([]byte(l), &line)
		}
	}
	for _, k := range []string{"user", "chat_id", "session_id", "model", "start", "duration_s", "exit_reason", "tool_calls", "cost_usd", "output_tokens"} {
		if _, ok := line[k]; !ok {
			t.Errorf("turn line lacks %s: %v", k, line)
		}
	}
	if line["tool_calls"].(float64) != 2 || line["exit_reason"] != "ok" {
		t.Errorf("turn line: %v", line)
	}
}

func TestMetricsAndReady(t *testing.T) {
	h := newHarness(t, nil)
	h.chat(req{user: "alice", chat: "c", msgs: []msg{u("[fixture:tools]")}})
	h.chat(req{user: "alice", chat: "c", model: ModelTask, msgs: []msg{u("t")}})
	ms := httpGet(t, h, h.srv.MetricsHandler(), "/metrics")
	for _, want := range []string{
		`bench_chat_turns_total{model="bench-sonnet",outcome="ok"} 1`,
		`bench_chat_tool_calls_total{model="bench-sonnet"} 2`,
		`bench_chat_task_requests_total 1`,
		`bench_chat_sessions_started_total{kind="new"} 1`,
		`bench_chat_turns_running 0`,
		`bench_chat_tokens_total{kind="output",model="bench-sonnet"}`,
		`bench_chat_cost_usd_total{model="bench-sonnet"}`,
	} {
		if !strings.Contains(ms, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
	if got := httpGet(t, h, h.srv.Handler(), "/readyz"); got != "ok\n" {
		t.Errorf("readyz: %q", got)
	}
}

func httpGet(t *testing.T, _ *harness, hd http.Handler, path string) string {
	t.Helper()
	rec := &recorder{header: http.Header{}}
	r, _ := http.NewRequest(http.MethodGet, path, nil)
	hd.ServeHTTP(rec, r)
	return rec.body.String()
}

type recorder struct {
	header http.Header
	body   strings.Builder
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(c int)           { r.code = c }

var _ io.Writer = (*recorder)(nil)
