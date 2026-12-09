// Package stub is a fake `claude` for staging and tests. It replays recorded
// stream-json fixtures, so everything around the CLI (sessions, SSE, caps,
// cancellation, cleanup) can be exercised without a subscription token.
//
// The fixture is picked by a "[fixture:NAME]" marker in the prompt (the last
// one wins); without one it is "text". Fixtures: text, tools and maxturns
// were recorded from claude 2.1.339 and scrubbed; long, limit and error are
// synthesized from those recordings (see README.md).
//
// Lines of the form {"_stub": {...}} are directions to the stub, not output:
// sleep_ms (scaled by BENCH_CHAT_STUB_TIME_SCALE), spawn_child (start a
// long-lived child in the same process group, to prove cancellation kills
// the whole group) and exit (the exit code).
package stub

import (
	"bufio"
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gjcourt/homelab/images/bench-chat/internal/claudestream"
)

//go:embed fixtures/*.jsonl
var fixtures embed.FS

// Fixture returns a fixture's raw lines.
func Fixture(name string) ([]byte, error) {
	return fixtures.ReadFile("fixtures/" + name + ".jsonl")
}

var marker = regexp.MustCompile(`\[fixture:([a-z]+)\]`)

type directive struct {
	Stub *struct {
		SleepMS    int  `json:"sleep_ms"`
		SpawnChild bool `json:"spawn_child"`
		Exit       *int `json:"exit"`
	} `json:"_stub"`
}

// LogEntry is one line of BENCH_CHAT_STUB_LOG: what a run was asked to do.
type LogEntry struct {
	PID       int      `json:"pid"`
	ChildPID  int      `json:"child_pid,omitempty"`
	Args      []string `json:"args"`
	SessionID string   `json:"session_id"`
	Resume    bool     `json:"resume"`
	Model     string   `json:"model"`
	Fixture   string   `json:"fixture"`
	Cwd       string   `json:"cwd"`
	Prompt    string   `json:"prompt"`
}

// Main runs the fake CLI. args exclude the program name.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		if s == syscall.SIGINT {
			os.Exit(130)
		}
		os.Exit(143)
	}()

	entry := LogEntry{PID: os.Getpid(), Args: args}
	for i := 0; i < len(args); i++ {
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch args[i] {
		case "--session-id":
			entry.SessionID = next()
		case "--resume", "-r":
			entry.SessionID, entry.Resume = next(), true
		case "--model":
			entry.Model = next()
		}
	}
	promptB, _ := io.ReadAll(stdin)
	entry.Prompt = string(promptB)
	entry.Fixture = "text"
	if m := marker.FindAllStringSubmatch(entry.Prompt, -1); len(m) > 0 {
		entry.Fixture = m[len(m)-1][1]
	}
	cwd, _ := os.Getwd()
	entry.Cwd = cwd
	transcript := filepath.Join(claudestream.ProjectDir(claudeHome(), cwd), entry.SessionID+".jsonl")

	if entry.SessionID == "" {
		fmt.Fprintln(stderr, "stub: no --session-id or --resume")
		return 1
	}
	_, statErr := os.Stat(transcript)
	switch {
	case entry.Resume && errors.Is(statErr, os.ErrNotExist):
		writeLog(entry)
		// The shape claude 2.1.339 printed for a --resume of an unknown id.
		fmt.Fprintf(stdout, `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"session_id":%q,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},"errors":["No conversation found with session ID: %s"]}`+"\n", entry.SessionID, entry.SessionID)
		fmt.Fprintf(stderr, "No conversation found with session ID: %s\n", entry.SessionID)
		return 1
	case !entry.Resume && statErr == nil:
		writeLog(entry)
		fmt.Fprintf(stderr, "Error: Session ID %s is already in use.\n", entry.SessionID)
		return 1
	}

	raw, err := Fixture(entry.Fixture)
	if err != nil {
		fmt.Fprintf(stderr, "stub: unknown fixture %q\n", entry.Fixture)
		return 1
	}
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		fmt.Fprintln(stderr, "stub:", err)
		return 1
	}
	tf, err := os.OpenFile(transcript, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(stderr, "stub:", err)
		return 1
	}
	defer tf.Close()
	pj, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]string{"role": "user", "content": entry.Prompt}})
	_, _ = tf.Write(append(pj, '\n'))

	scale := 1.0
	if v, err := strconv.ParseFloat(os.Getenv("BENCH_CHAT_STUB_TIME_SCALE"), 64); err == nil && v >= 0 {
		scale = v
	}
	repl := strings.NewReplacer("{{SESSION_ID}}", entry.SessionID, "{{CWD}}", cwd)
	code := 0
	logged := false
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		ln := sc.Bytes()
		var d directive
		if bytes.Contains(ln, []byte(`"_stub"`)) && json.Unmarshal(ln, &d) == nil && d.Stub != nil {
			switch {
			case d.Stub.SleepMS > 0:
				time.Sleep(time.Duration(float64(d.Stub.SleepMS)*scale) * time.Millisecond)
			case d.Stub.SpawnChild:
				c := exec.Command("sleep", "3600")
				if err := c.Start(); err == nil {
					entry.ChildPID = c.Process.Pid
				}
			case d.Stub.Exit != nil:
				code = *d.Stub.Exit
			}
			continue
		}
		if !logged {
			writeLog(entry) // after any child is spawned, before output
			logged = true
		}
		out := repl.Replace(string(ln)) + "\n"
		if _, err := io.WriteString(stdout, out); err != nil {
			return 1
		}
		_, _ = tf.WriteString(out)
	}
	if !logged {
		writeLog(entry)
	}
	return code
}

func claudeHome() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

func writeLog(e LogEntry) {
	p := os.Getenv("BENCH_CHAT_STUB_LOG")
	if p == "" {
		return
	}
	b, _ := json.Marshal(e)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}
