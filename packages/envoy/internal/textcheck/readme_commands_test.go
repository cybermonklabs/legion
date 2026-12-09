package textcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestREADMEBashCommandsRunAsWritten: every command in a ```bash block of README.md names a
// program the reader can run from the repository root, where the README's own "Run one step"
// examples are run. Nothing of this package is on a reader's PATH: `stack.sh replay-seed ...` and
// `loadgen replay-plan ...` both answer "command not found", so a block that names one documents a
// command that does not run. A script is named by its path under packages/envoy/loadtest/, and
// loadgen is reached as `stack.sh loadgen ...` or as "$LOADTEST_ROOT/bin/loadgen".
func TestREADMEBashCommandsRunAsWritten(t *testing.T) {
	t.Parallel()
	const scriptDir = "packages/envoy/loadtest/"
	const readme = scriptDir + "README.md"
	// The repository root is four directories above this package, and the README is reached from
	// the same constant the refusals below tell a writer to spell a script with, so the location
	// has one spelling here.
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", filepath.FromSlash(readme)))
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	inBlock, continued := false, false
	for i, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "```bash"):
			inBlock, continued = true, false
			continue
		case strings.HasPrefix(line, "```"):
			inBlock = false
			continue
		case !inBlock:
			continue
		}
		cmd := strings.TrimSpace(line)
		wasContinued := continued
		continued = strings.HasSuffix(cmd, "\\")
		if wasContinued || cmd == "" || strings.HasPrefix(cmd, "#") {
			continue
		}
		word := commandWord(cmd)
		switch {
		case strings.HasSuffix(word, ".sh") && !strings.HasPrefix(word, scriptDir):
			bad = append(bad, fmt.Sprintf("%s:%d: %q names a script that is not on a reader's PATH; write %s%s", readme, i+1, word, scriptDir, word))
		case word == "loadgen":
			bad = append(bad, fmt.Sprintf("%s:%d: %q is not on a reader's PATH; run it as `%sstack.sh loadgen ...` or as \"$LOADTEST_ROOT/bin/loadgen\"", readme, i+1, word, scriptDir))
		}
	}
	if len(bad) > 0 {
		t.Fatalf("commands that do not run as written:\n%s", strings.Join(bad, "\n"))
	}
}

// commandWord is the program a command line runs: its first word after the leading shell
// assignments (`S=path/to/script.sh`, `FOO=1 bar`), which set a variable and run nothing of their
// own. Words are split at white space (strings.Fields), so an assignment whose quoted value holds
// a space is not read as one. A line of assignments alone runs no program and answers "".
func commandWord(cmd string) string {
	for _, word := range strings.Fields(cmd) {
		name, _, assigns := strings.Cut(word, "=")
		if assigns && isShellName(name) {
			continue
		}
		return word
	}
	return ""
}

// isShellName reports whether name can be a shell variable's name: a letter or underscore, then
// letters, digits and underscores.
func isShellName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}
