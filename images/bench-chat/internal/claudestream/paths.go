package claudestream

import (
	"path/filepath"
	"regexp"
)

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// ProjectDir is where Claude Code keeps the transcripts of sessions run in
// cwd: <claude home>/projects/<cwd with every non-alphanumeric byte as "-">.
// (Paths over 200 bytes are hashed by the CLI; chat workspaces are far
// shorter.)
func ProjectDir(claudeHome, cwd string) string {
	return filepath.Join(claudeHome, "projects", nonAlnum.ReplaceAllString(cwd, "-"))
}
