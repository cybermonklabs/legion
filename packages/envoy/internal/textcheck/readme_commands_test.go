package textcheck

//ci:reads packages/envoy/loadtest/README.md TestREADMEBashCommandsRunAsWritten reads it under ../../../.. through checkREADMEBashCommands, which checks its visible Bash blocks

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/doctext"
)

// loadtestScriptDir is the directory a README command names a loadtest script under, and
// loadtestREADME the README whose Bash blocks are checked, each from the repository root.
const (
	loadtestScriptDir = "packages/envoy/loadtest/"
	loadtestREADME    = loadtestScriptDir + "README.md"
)

// TestREADMEBashCommandsRunAsWritten: every command in a ```bash block of README.md names a
// program the reader can run from the repository root, where the README's own "Run one step"
// examples are run. Nothing of this package is on a reader's PATH: `stack.sh replay-seed ...` and
// `loadgen replay-plan ...` both answer "command not found", so a block that names one documents a
// command that does not run. A script is named by its path under packages/envoy/loadtest/, and
// loadgen is reached as `stack.sh loadgen ...` or as "$LOADTEST_ROOT/bin/loadgen".
func TestREADMEBashCommandsRunAsWritten(t *testing.T) {
	t.Parallel()
	// The repository root is four directories above this package, and the README is reached from
	// the same constant the refusals below tell a writer to spell a script with, so the location
	// has one spelling here.
	checkREADMEBashCommands(t, filepath.Join("..", "..", "..", "..", filepath.FromSlash(loadtestREADME)))
}

// checkREADMEBashCommands holds the visible Bash blocks of file to commands a reader can run, and
// names each refusal's line as a line of loadtestREADME, which file is or stands in for.
func checkREADMEBashCommands(t *testing.T, file string) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	inBlock, continued := false, false
	for i, line := range strings.Split(doctext.VisibleMarkdown(string(b)), "\n") {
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
		word, _, _ := strings.Cut(cmd, " ")
		switch {
		case strings.HasSuffix(word, ".sh") && !strings.HasPrefix(word, loadtestScriptDir):
			bad = append(bad, fmt.Sprintf("%s:%d: %q names a script that is not on a reader's PATH; write %s%s", loadtestREADME, i+1, word, loadtestScriptDir, word))
		case word == "loadgen":
			bad = append(bad, fmt.Sprintf("%s:%d: %q is not on a reader's PATH; run it as `%sstack.sh loadgen ...` or as \"$LOADTEST_ROOT/bin/loadgen\"", loadtestREADME, i+1, word, loadtestScriptDir))
		}
	}
	if len(bad) > 0 {
		t.Fatalf("commands that do not run as written:\n%s", strings.Join(bad, "\n"))
	}
}

func TestREADMECommandsIgnoreHiddenBashBlocks(t *testing.T) {
	t.Parallel()
	const childDocument = "ENVOY_README_COMMANDS_DOCUMENT"
	if file := os.Getenv(childDocument); file != "" {
		checkREADMEBashCommands(t, file)
		return
	}
	const invalid = "```bash\nstack.sh replay-seed\n```\n"
	for _, row := range []struct {
		name, document, diagnostic string
	}{
		{name: "hidden invalid command", document: "<!--\n" + invalid + "-->\n"},
		{name: "visible invalid command", document: invalid, diagnostic: "names a script that is not on a reader's PATH"},
		// A fence of four backticks shows every line it holds as written, a "```bash" line, a "<!--"
		// and a "-->" among them, so the command between those is one GitHub's page shows.
		{name: "invalid command a four-backtick fence shows",
			document:   "````markdown\n```bash\nShown <!-- hidden\n# heading\nstack.sh replay-seed\n-->\n```\n````\n",
			diagnostic: `README.md:5: "stack.sh" names a script that is not on a reader's PATH`},
	} {
		t.Run(row.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "README.md")
			if err := os.WriteFile(file, []byte(row.document), 0o600); err != nil {
				t.Fatal(err)
			}
			// The check refuses by t.Fatal, so it runs in a copy of this test binary on the file, and an
			// expected refusal fails that copy alone: the row reads the copy's exit and output.
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestREADMECommandsIgnoreHiddenBashBlocks$", "-test.count=1", "-test.v")
			child.Env = append(os.Environ(), "GOMAXPROCS=1", childDocument+"="+file)
			output, err := child.CombinedOutput()
			if (err != nil) != (row.diagnostic != "") {
				t.Fatalf("command check error = %v, want diagnostic %q\n%s", err, row.diagnostic, output)
			}
			want := row.diagnostic
			if want == "" {
				want = "\n--- PASS: TestREADMECommandsIgnoreHiddenBashBlocks ("
			}
			if !strings.Contains(string(output), want) {
				t.Fatalf("command check did not report %q:\n%s", want, output)
			}
		})
	}
}
