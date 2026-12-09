package bridge

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/auth"
	"github.com/gjcourt/homelab/images/bench-chat/internal/claudestream"
	"github.com/gjcourt/homelab/images/bench-chat/internal/store"
)

// Session kinds, for the log and metrics.
const (
	kindNew     = "new"
	kindResume  = "resume"
	kindReseed  = "reseed"
	kindRestore = "restore"
)

// Notices: one line each at the top of a reply.
const (
	noticeEdited      = "Started a fresh agent session from the edited history."
	noticeInterrupted = "The previous turn in this chat was cut off when the bridge restarted; this turn carries on in the same session."
	noticeRestored    = "Restored this chat's agent session from the record."
	noticeNoSession   = "This chat has no agent session here, so this turn starts a fresh one from the visible history."
	noticeLost        = "This chat's agent session wasn't found on disk, so this turn starts a fresh one from the visible history."
	noticeDropped     = "Only the text of your message reaches the agent; images and other attachments were left out."
)

func noticeTTL(ttl time.Duration) string {
	return fmt.Sprintf("This chat's agent session was cleaned up after %s idle, so this turn starts a fresh one from the visible history.", fmtTTL(ttl))
}

func fmtTTL(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
	return fmtDuration(d)
}

func noticeModel(stored, requested string) string {
	return fmt.Sprintf("This chat runs on %s; start a new chat to use %s.", chatModels[stored].label, chatModels[requested].label)
}

// plan is how a turn reaches its session.
type plan struct {
	sessionID string
	model     string // chat model id the session runs on
	kind      string
	resume    bool
	prompt    string
	notices   []string
}

func (s *Server) turn(w http.ResponseWriter, r *http.Request, user auth.User, req completionRequest) {
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	out := newSSE(w, "chatcmpl-"+randomHex(12), req.Model, s.now(), s.cfg.WriteTimeout, func() { cancel(errClientGone) })
	chatID := r.Header.Get(s.cfg.ChatIDHeader)
	uk := userKey(user.Sub)

	refuse := func(reason, msg string) {
		s.m.refused.WithLabelValues(reason).Inc()
		s.log.LogAttrs(ctx, slog.LevelInfo, "refused", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("reason", reason))
		_ = out.begin()
		_ = out.Content(msg)
		out.finish(nil)
	}

	switch {
	case chatID == "":
		chatID = "-"
		refuse("no_chat_id", "This request carries no chat id, so it can't be tied to an agent session. Send it from a saved chat in Open WebUI.")
		return
	case hasAnyPrefix(chatID, temporaryPrefixes):
		refuse("temporary_chat", "Temporary chats can't run a bench agent: there is no saved chat to keep the session for. Start a normal chat.")
		return
	case !chatIDPattern.MatchString(chatID):
		refuse("bad_chat_id", "This chat's id isn't one the bridge can use, so no agent session was started.")
		return
	}
	if len(req.Messages) == 0 || req.Messages[len(req.Messages)-1].Role != "user" {
		refuse("no_user_message", "There is no new message to answer.")
		return
	}
	prompt, dropped := req.Messages[len(req.Messages)-1].text()
	if strings.TrimSpace(prompt) == "" {
		refuse("empty_message", "The newest message has no text for the agent.")
		return
	}

	key := uk + "/" + chatID
	if ok, holder := s.chats.tryLock(key, lockTurn); !ok {
		if holder == lockCleanup {
			refuse("archiving", "This chat has been idle for a long time and is being archived right now. Try again in a minute.")
			return
		}
		refuse("busy", "A turn is still running in this chat. Wait for it to finish, or press stop, then send again.")
		return
	}
	defer s.chats.unlock(key)

	_ = out.begin()
	go out.keepalive(s.cfg.Keepalive)
	defer out.close()

	err := s.lim.acquire(ctx, s.cfg.QueueTimeout, func(ahead int) {
		_ = out.Reasoning(fmt.Sprintf("Queued: number %d in line; all %d turn slots are busy.\n", ahead+1, s.cfg.MaxConcurrent))
	})
	if err != nil {
		if errors.Is(err, ErrQueueTimeout) {
			s.m.refused.WithLabelValues("queue_timeout").Inc()
			s.log.LogAttrs(ctx, slog.LevelInfo, "refused", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("reason", "queue_timeout"))
			_ = out.Content(fmt.Sprintf("Still queued after %s, so this turn was not started. Send the message again in a while.", fmtDuration(s.cfg.QueueTimeout)))
			out.finish(nil)
			return
		}
		s.m.refused.WithLabelValues("gone_while_queued").Inc()
		return
	}
	defer s.lim.release()

	hashes := userHashes(req.Messages)
	p, err := s.plan(ctx, uk, chatID, req, prompt, hashes)
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "session map", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("error", err.Error()))
		_ = out.Content("The bridge couldn't read its session map, so no agent ran. Try again; if it keeps failing, the bridge needs a look.")
		out.finish(nil)
		return
	}
	if dropped {
		p.notices = append(p.notices, noticeDropped)
	}
	cwd := s.cfg.workdir(uk, chatID)
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "workdir", slog.String("error", err.Error()))
	}
	if len(p.notices) > 0 {
		_ = out.Content(strings.Join(p.notices, "\n\n") + "\n\n")
	}

	start := s.now()
	res := s.run(ctx, out, p, cwd)
	if p.resume && res.noConversation && !res.tr.ContentSent() && res.tr.ToolCalls == 0 && ctx.Err() == nil {
		// The map says resume but the CLI has no such session (a lost
		// volume, a manual cleanup): start over from the visible history.
		s.log.LogAttrs(ctx, slog.LevelWarn, "session missing", slog.String("user", uk), slog.String("chat_id", chatID), slog.String("session_id", p.sessionID))
		p = plan{sessionID: newUUID(), model: p.model, kind: kindReseed, prompt: seedPrompt(req.Messages, prompt)}
		if err := s.store.Start(ctx, store.Session{SessionID: p.sessionID, UserHash: uk, ChatID: chatID, Model: p.model, TurnHashes: hashes}, s.now()); err == nil {
			_ = out.Content(noticeLost + "\n\n")
			res = s.run(ctx, out, p, cwd)
		}
	}
	dur := s.now().Sub(start)

	switch res.outcome {
	case outcomeCapped:
		msg := fmt.Sprintf("Stopped after %s; send a message to carry on.", fmtDuration(s.cfg.TurnTimeout))
		if res.maxTurns {
			msg = fmt.Sprintf("Stopped after %d agent steps, the limit for one turn; send a message to carry on.", s.cfg.MaxTurns)
		}
		_ = out.Content("\n\n" + msg)
	case outcomeError:
		if !res.tr.ContentSent() {
			detail := ""
			if r := res.tr.Result; r != nil && len(r.Errors) > 0 {
				detail = ": " + r.Errors[0]
			}
			_ = out.Content(fmt.Sprintf("The agent stopped with an error before answering (exit %d%s). Send the message again to retry.", res.exitCode, detail))
		}
	}
	var usage *wireUsage
	if r := res.tr.Result; r != nil {
		u := r.Usage
		in := u.Input + u.CacheRead + u.CacheCreation
		usage = &wireUsage{PromptTokens: in, CompletionTokens: u.Output, TotalTokens: in + u.Output}
	}
	if res.outcome != outcomeStopped {
		out.finish(usage)
	}

	bg := context.WithoutCancel(ctx)
	if err := s.store.Finish(bg, p.sessionID, s.now()); err != nil {
		s.log.LogAttrs(bg, slog.LevelError, "session map", slog.String("session_id", p.sessionID), slog.String("error", err.Error()))
	}
	s.record(bg, uk, chatID, req.Model, p, start, dur, res)
	if s.cfg.SyncEnabled() && res.started {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			_ = s.push(bg, uk, chatID, p.sessionID, p.model)
		}()
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// plan finds or creates the chat's session and writes the turn's hashes
// before anything runs.
func (s *Server) plan(ctx context.Context, uk, chatID string, req completionRequest, prompt string, hashes []string) (plan, error) {
	prior := hashes[:len(hashes)-1]
	now := s.now()
	cur, err := s.store.Current(ctx, uk, chatID)
	switch {
	case err == nil:
		p := plan{model: cur.Model}
		if cur.Model != req.Model {
			p.notices = append(p.notices, noticeModel(cur.Model, req.Model))
		}
		if equal(prior, cur.TurnHashes) {
			p.sessionID, p.kind, p.resume, p.prompt = cur.SessionID, kindResume, true, prompt
			if cur.State != store.StateIdle {
				p.notices = append(p.notices, noticeInterrupted)
			}
			return p, s.store.Resume(ctx, cur.SessionID, hashes, now)
		}
		// Edited or regenerated: the chat no longer shows what the session saw.
		p.sessionID, p.kind, p.prompt = newUUID(), kindReseed, seedPrompt(req.Messages, prompt)
		p.notices = append(p.notices, noticeEdited)
		return p, s.store.Start(ctx, store.Session{SessionID: p.sessionID, UserHash: uk, ChatID: chatID, Model: p.model, TurnHashes: hashes}, now)
	case errors.Is(err, store.ErrNotFound):
	default:
		return plan{}, err
	}

	p := plan{sessionID: newUUID(), model: req.Model, kind: kindNew, prompt: prompt}
	if len(prior) > 0 {
		had, err := s.store.HasHistory(ctx, uk, chatID)
		if err != nil {
			return plan{}, err
		}
		if !had && s.cfg.SyncEnabled() {
			if sid, model, ok := s.restore(ctx, uk, chatID); ok {
				p = plan{sessionID: sid, model: model, kind: kindRestore, resume: true, prompt: prompt, notices: []string{noticeRestored}}
				if model != req.Model {
					p.notices = append(p.notices, noticeModel(model, req.Model))
				}
				return p, s.store.Start(ctx, store.Session{SessionID: sid, UserHash: uk, ChatID: chatID, Model: model, TurnHashes: hashes}, now)
			}
		}
		p.kind, p.prompt = kindReseed, seedPrompt(req.Messages, prompt)
		if had {
			p.notices = []string{noticeTTL(s.cfg.TTL)}
		} else {
			p.notices = []string{noticeNoSession}
		}
	}
	return p, s.store.Start(ctx, store.Session{SessionID: p.sessionID, UserHash: uk, ChatID: chatID, Model: p.model, TurnHashes: hashes}, now)
}

// Outcomes, as logged and counted.
const (
	outcomeOK      = "ok"
	outcomeCapped  = "capped"
	outcomeStopped = "stopped"
	outcomeError   = "error"
	outcomeLimit   = "limit"
)

type runResult struct {
	outcome        string
	tr             *claudestream.Translator
	exitCode       int
	started        bool
	maxTurns       bool
	noConversation bool
}

func (s *Server) claudeArgs(p plan) []string {
	args := append([]string{}, s.cfg.ClaudeArgs...)
	args = append(args, "-p",
		"--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", chatModels[p.model].alias)
	if p.resume {
		args = append(args, "--resume", p.sessionID)
	} else {
		args = append(args, "--session-id", p.sessionID)
	}
	args = append(args,
		"--permission-mode", "acceptEdits",
		"--permission-prompts", "none",
		"--max-turns", strconv.Itoa(s.cfg.MaxTurns),
		"--append-system-prompt", s.cfg.SystemPrompt,
		"--allowedTools")
	return append(args, s.cfg.AllowedTools...)
}

// childEnv is the bridge's environment without its own secrets. (The agent
// runs as the same user and could read them from /proc anyway; this keeps
// them out of `env` and out of anything the agent writes down.)
func (s *Server) childEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "BENCH_CHAT_") && !strings.HasPrefix(kv, "BENCH_CHAT_STUB_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, s.cfg.ClaudeEnv...)
}

// run runs one claude process in its own process group and streams its
// output. It returns when the process has exited and its output is drained.
func (s *Server) run(ctx context.Context, out *sseWriter, p plan, cwd string) runResult {
	turnCtx, cancel := context.WithTimeoutCause(ctx, s.cfg.TurnTimeout, errTurnCap)
	defer cancel()
	res := runResult{tr: claudestream.New(out, cwd), exitCode: -1}
	s.m.sessions.WithLabelValues(p.kind).Inc()

	cmd := exec.Command(s.cfg.ClaudeBin, s.claudeArgs(p)...)
	cmd.Dir = cwd
	cmd.Env = s.childEnv()
	cmd.Stdin = strings.NewReader(p.prompt)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// os.Pipe, not StdoutPipe: Wait then returns when claude exits, even if
	// something it left behind still holds the pipe open.
	pr, pw, err := os.Pipe()
	if err != nil {
		res.outcome = outcomeError
		return res
	}
	er, ew, err := os.Pipe()
	if err != nil {
		_ = pr.Close()
		_ = pw.Close()
		res.outcome = outcomeError
		return res
	}
	cmd.Stdout, cmd.Stderr = pw, ew
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{pr, pw, er, ew} {
			_ = f.Close()
		}
		s.log.LogAttrs(ctx, slog.LevelError, "start claude", slog.String("error", err.Error()))
		res.outcome = outcomeError
		return res
	}
	res.started = true
	_ = pw.Close()
	_ = ew.Close()
	pgid := cmd.Process.Pid

	lines := make(chan []byte, 64)
	go func() {
		defer close(lines)
		rd := bufio.NewReaderSize(pr, 1<<16)
		for {
			b, err := rd.ReadBytes('\n')
			if len(b) > 0 {
				lines <- b
			}
			if err != nil {
				return
			}
		}
	}()
	stderr := &tail{max: 8 << 10}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		buf := make([]byte, 4096)
		for {
			n, err := er.Read(buf)
			stderr.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	// The cap and the stop button act on the process directly, not through
	// the read loop below: that loop can be stuck in a write to a client that
	// stopped reading, and claude then blocks on its own stdout.
	go func() {
		select {
		case <-turnCtx.Done():
			s.stop(pgid, exited)
		case <-exited:
		}
	}()

	procExited := exited
	var drain <-chan time.Time
	streamOK := true
	for lines != nil {
		select {
		case b, ok := <-lines:
			if !ok {
				lines = nil
				continue
			}
			if streamOK && res.tr.Line(b) != nil {
				streamOK = false // the client is gone; onBroken cancels ctx
			}
		case <-procExited:
			procExited = nil
			// Whatever the agent left running in its group goes with it.
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			drain = time.After(drainTimeout)
		case <-drain:
			// A straggler outside the group (setsid) still holds stdout:
			// stop reading. stderr gets the same treatment below.
			_ = pr.Close()
			drain = nil
		}
	}
	<-exited
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	_ = pr.Close()
	select {
	case <-stderrDone:
	case <-time.After(drainTimeout):
		_ = er.Close() // unblocks the reader
		<-stderrDone
	}
	_ = er.Close()

	res.exitCode = cmd.ProcessState.ExitCode()
	_ = waitErr
	r := res.tr.Result
	switch cause := context.Cause(turnCtx); {
	case errors.Is(cause, errTurnCap):
		res.outcome = outcomeCapped
	case ctx.Err() != nil:
		res.outcome = outcomeStopped
	case res.tr.LimitHit:
		res.outcome = outcomeLimit
	case r != nil && r.MaxTurns():
		res.outcome, res.maxTurns = outcomeCapped, true
	case r == nil || r.IsError || res.exitCode != 0:
		res.outcome = outcomeError
		res.noConversation = strings.Contains(stderr.String(), "No conversation found")
		if r != nil {
			for _, e := range r.Errors {
				res.noConversation = res.noConversation || strings.Contains(e, "No conversation found")
			}
		}
	default:
		res.outcome = outcomeOK
	}
	return res
}

// drainTimeout bounds how long a turn waits, after claude exits, for output
// pipes that something outside its process group still holds open.
var drainTimeout = 5 * time.Second

// stop ends a turn's process group: SIGINT, then SIGTERM, then SIGKILL, a
// grace period apart, until the CLI has exited.
func (s *Server) stop(pgid int, exited <-chan struct{}) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL} {
		_ = syscall.Kill(-pgid, sig)
		select {
		case <-exited:
			return
		case <-time.After(s.cfg.KillGrace):
		}
	}
}

// record logs one line per turn and updates metrics. No chat content: not
// the prompt, not the answer, not tool input or output.
func (s *Server) record(ctx context.Context, uk, chatID, requested string, p plan, start time.Time, dur time.Duration, res runResult) {
	model := p.model
	s.m.turns.WithLabelValues(model, res.outcome).Inc()
	s.m.turnDuration.WithLabelValues(model, res.outcome).Observe(dur.Seconds())
	s.m.toolCalls.WithLabelValues(model).Add(float64(res.tr.ToolCalls))
	attrs := []slog.Attr{
		slog.String("user", uk), slog.String("chat_id", chatID), slog.String("session_id", p.sessionID),
		slog.String("model", model), slog.String("requested_model", requested), slog.String("session", p.kind),
		slog.Time("start", start.UTC()), slog.Float64("duration_s", dur.Seconds()),
		slog.String("exit_reason", res.outcome), slog.Int("exit_code", res.exitCode), slog.Int("tool_calls", res.tr.ToolCalls),
	}
	if r := res.tr.Result; r != nil {
		u := r.Usage
		s.m.tokens.WithLabelValues(model, "input").Add(float64(u.Input))
		s.m.tokens.WithLabelValues(model, "output").Add(float64(u.Output))
		s.m.tokens.WithLabelValues(model, "cache_read").Add(float64(u.CacheRead))
		s.m.tokens.WithLabelValues(model, "cache_creation").Add(float64(u.CacheCreation))
		s.m.cost.WithLabelValues(model).Add(r.CostUSD)
		attrs = append(attrs, slog.Int("num_turns", r.NumTurns), slog.Int("input_tokens", u.Input),
			slog.Int("output_tokens", u.Output), slog.Int("cache_read_tokens", u.CacheRead),
			slog.Int("cache_creation_tokens", u.CacheCreation), slog.Float64("cost_usd", r.CostUSD))
	}
	s.log.LogAttrs(ctx, slog.LevelInfo, "turn", attrs...)
}

// tail keeps the last max bytes written to it.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
