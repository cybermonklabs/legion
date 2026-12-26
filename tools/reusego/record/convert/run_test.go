package convert

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeInner stands for a test binary that records: it lists two tests, writes one raw file and
// the case records its runner asks for, and exits with the status it is told to.
const fakeInner = `#!/bin/sh
if [ "${1:-}" = -test.list ]; then
  printf '%s\n' TestFirst TestSecond
  exit 0
fi
printf '{"kind":"test"}\n' > "$LEGION_RECORD_RAW/1.jsonl"
printf '{"complete":true}\n' > "$LEGION_GO_CASE_RECORD"
exit "$FAKE_INNER_EXIT"
`

// recordedBy runs the real runner over the fake test binary and returns the directory it leaves.
func recordedBy(t *testing.T, exit string, flags ...string) string {
	t.Helper()
	work := t.TempDir()
	for name, body := range map[string]string{"inner": fakeInner, "checker": "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(filepath.Join(work, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outputs := filepath.Join(work, "outputs")
	if err := os.MkdirAll(filepath.Join(outputs, "casecap"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "bazel", "go", "wrapper.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "sh", append(append([]string{wrapper}, flags...), filepath.Join(work, "inner"))...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "TEST_TIMEOUT=30", "TEST_TMPDIR=" + work, "TEST_SRCDIR=" + work,
		"TEST_UNDECLARED_OUTPUTS_DIR=" + outputs, "LEGION_CASE_CAPS=default", "LEGION_CASE_CAP_TARGET=//fixture:go_test",
		"LEGION_CASE_CAP_CHECK=checker", "LEGION_RECORD_TARGET=//fixture:go_test", "FAKE_INNER_EXIT=" + exit,
	}
	out, err := cmd.CombinedOutput()
	if passed := err == nil; passed != (exit == "0") {
		t.Fatalf("the runner ended with %v over a test binary that exits %s:\n%s", err, exit, out)
	}
	return filepath.Join(outputs, "reuse")
}

// The runner is a shell script and the reader is this package, so the runner itself writes the
// file here.
func TestTheRunnersOwnFileIsRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		exit  string
		flags []string
		want  RunFile
	}{
		"a run that passes":       {"0", nil, RunFile{Target: "//fixture:go_test"}},
		"a run that fails":        {"3", nil, RunFile{Target: "//fixture:go_test", Exit: 3}},
		"the second shard of two": {"0", []string{"--shard", "1", "2"}, RunFile{Target: "//fixture:go_test", Shard: 2}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := recordedBy(t, tc.exit, tc.flags...)
			got, err := ReadRun(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("the run file reads as %+v, want %+v", got, tc.want)
			}
			if _, err := os.Stat(filepath.Join(RawDir(dir), "1.jsonl")); err != nil {
				t.Fatalf("the raw file is not where RawDir says: %v", err)
			}
		})
	}
}

func TestARunFileThatLacksAFieldIsRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ body, want string }{
		"no target":           {`{"shard":0,"exit":0}`, "names no target"},
		"no shard":            {`{"target":"//a:b","exit":0}`, "names no shard"},
		"no exit status":      {`{"target":"//a:b","shard":0}`, "names no exit status"},
		"a negative shard":    {`{"target":"//a:b","shard":-1,"exit":0}`, "names the shard -1"},
		"a field it lacks":    {`{"target":"//a:b","shard":0,"exit":0,"attempt":2}`, "unknown field"},
		"a file cut in half":  {`{"target":"//a:b","sha`, "unexpected EOF"},
		"a file with nothing": {``, "EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := ReadRun(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the file reads as %+v with the error %v, want one that holds %q", got, err, tc.want)
			}
		})
	}
	if _, err := ReadRun(t.TempDir()); err == nil {
		t.Fatal("a directory with no run file reads as a run")
	}
}
