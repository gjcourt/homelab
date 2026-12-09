package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// message is one OpenAI chat message. content is a string or a list of parts.
type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type completionRequest struct {
	Model    string    `json:"model"`
	Messages []message `json:"messages"`
	Stream   bool      `json:"stream"`
}

// text returns a message's text and whether non-text parts (images, files)
// were dropped.
func (m message) text() (string, bool) {
	var s string
	if err := json.Unmarshal(m.Content, &s); err == nil {
		return s, false
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", false
	}
	var b strings.Builder
	dropped := false
	for _, p := range parts {
		if p.Type != "text" {
			dropped = true
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.Text)
	}
	return b.String(), dropped
}

// hashText is the per-message hash kept in the session map. Only user
// messages are hashed: the assistant side of the history is what this bridge
// streamed, and Open WebUI may store it reformatted, so hashing it would
// report a divergence on every turn.
func hashText(s string) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(h[:8])
}

// userHashes returns the hash of every user message, in order.
func userHashes(msgs []message) []string {
	var out []string
	for _, m := range msgs {
		if m.Role == "user" {
			t, _ := m.text()
			out = append(out, hashText(t))
		}
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// userKey hashes the verified JWT subject. It names the user's workspace
// directory and keys the map; the raw subject is never stored or logged.
func userKey(sub string) string {
	h := sha256.Sum256([]byte("bench-chat:" + sub))
	return hex.EncodeToString(h[:8])
}

var detailsBlock = regexp.MustCompile(`(?s)<details[^>]*>.*?</details>\s*`)

// seedPrompt starts a new session from the history the chat shows: used when
// the history diverged from the session, after TTL cleanup, or when the
// session is gone. Only the visible text carries over, not the old session's
// tool work.
func seedPrompt(msgs []message, prompt string) string {
	var b strings.Builder
	b.WriteString("This chat already has a conversation, shown below. You are continuing it in a new session: earlier tool results, clones and files from it may be gone, so check before relying on them.\n\n<conversation>\n")
	for _, m := range msgs[:len(msgs)-1] {
		t, _ := m.text()
		switch m.Role {
		case "user":
			b.WriteString("<user>\n" + strings.TrimSpace(t) + "\n</user>\n")
		case "assistant":
			t = detailsBlock.ReplaceAllString(t, "")
			b.WriteString("<assistant>\n" + strings.TrimSpace(t) + "\n</assistant>\n")
		}
	}
	b.WriteString("</conversation>\n\nThe newest message, which this turn answers:\n\n")
	b.WriteString(prompt)
	return b.String()
}

// chatIDPattern accepts the ids Open WebUI gives saved chats (UUIDs). The id
// becomes a directory name, so nothing else gets through.
var chatIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// temporaryPrefixes are Open WebUI's non-saved chat ids (utils/chat_id.py).
var temporaryPrefixes = []string{"temporary:", "local:"}
