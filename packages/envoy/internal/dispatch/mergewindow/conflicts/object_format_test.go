package conflicts_test

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The worker's clone of a repository takes the object format of the commits it is first asked
// about, and judges a question at heads of that format; a question whose commits are of the other
// format is refused, naming both. Each subtest's origin is a bare repository of its format, with
// one base on main and three heads on it: one that edits the line a protected head edits, and one
// that edits a line five lines away from it. The formats are named here rather than read from
// commitid's table, so a table that drops one fails.
func TestTheConflictWorkerJudgesASHA256Repository(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"sha1", "sha256"} {
		format, ok := commitid.FormatNamed(name)
		if !ok {
			t.Fatalf("commitid's table holds no format %s", name)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			gitDir := t.TempDir()
			server := httptest.NewServer(conflicts.NewHandler(gitDir, origin.url, 2))
			defer server.Close()
			client := conflicts.NewClient(server.URL, server.Client())

			other := strings.Repeat("a", otherFormat(t, format).HexLength())
			r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.base, Questions: []conflicts.Question{
				{Head: origin.conflicting, Protected: origin.protected},
				{Head: origin.clean, Protected: origin.protected},
				{Head: other, Protected: origin.protected},
			}})
			if err != nil {
				t.Fatalf("a %s request: %v", format.Name(), err)
			}
			if a := r.Answers[0]; a.Verdict != conflicts.VerdictConflict || len(a.Files) != 1 || a.Files[0] != "f" {
				t.Errorf("the head that edits the protected head's line: %+v, want a conflict in f", a)
			}
			if a := r.Answers[1]; a.Verdict != conflicts.VerdictClean {
				t.Errorf("the head that edits another line: %+v, want clean", a)
			}
			if a := r.Answers[2]; a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, format.Name()) || !strings.Contains(a.Error, otherFormat(t, format).Name()) {
				t.Errorf("a head of the other format: %+v, want an error naming %s and %s", a, format.Name(), otherFormat(t, format).Name())
			}
			if got := gitOutput(t, filepath.Join(gitDir, "o", "r"), "rev-parse", "--show-object-format"); got != format.Name() {
				t.Errorf("the worker's clone is %s, want %s", got, format.Name())
			}
		})
	}
}

// formatOrigin is a bare repository o/r of one object format under url, which serves a filter and
// any commit by its id, as GitHub does, and the commits pushed to it.
type formatOrigin struct {
	url                                 string
	base, protected, conflicting, clean string
}

func newFormatOrigin(t *testing.T, format commitid.Format) formatOrigin {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "server", "o", "r.git")
	work := filepath.Join(root, "work")
	gitOutput(t, root, "init", "--quiet", "--bare", "--object-format="+format.Name(), bare)
	gitOutput(t, bare, "config", "uploadpack.allowFilter", "true")
	gitOutput(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	gitOutput(t, root, "init", "--quiet", "--object-format="+format.Name(), "-b", "main", work)
	commit := func(parent, line, text string) string {
		t.Helper()
		if parent != "" {
			gitOutput(t, work, "checkout", "--quiet", "--detach", parent)
		}
		lines := []string{"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9"}
		if line != "" {
			lines[line[0]-'1'] = text
		}
		if err := os.WriteFile(filepath.Join(work, "f"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitOutput(t, work, "add", "f")
		gitOutput(t, work, "commit", "--quiet", "-m", "edit "+line)
		sha := gitOutput(t, work, "rev-parse", "HEAD")
		if got, ok := commitid.FormatOf(sha); !ok || got != format {
			t.Fatalf("the work tree made %q, not a %s commit id", sha, format.Name())
		}
		return sha
	}
	o := formatOrigin{url: "file://" + filepath.Join(root, "server")}
	o.base = commit("", "", "")
	o.protected = commit(o.base, "2", "protected")
	o.conflicting = commit(o.base, "2", "head")
	o.clean = commit(o.base, "8", "clean")
	gitOutput(t, work, "push", "--quiet", bare, o.base+":refs/heads/main", o.protected+":refs/heads/protected",
		o.conflicting+":refs/heads/conflicting", o.clean+":refs/heads/clean")
	return o
}

// otherFormat is a format of the table other than format.
func otherFormat(t *testing.T, format commitid.Format) commitid.Format {
	t.Helper()
	for other := range commitid.Formats() {
		if other != format {
			return other
		}
	}
	t.Fatalf("the table holds no format but %s", format.Name())
	return commitid.Format{}
}

// gitOutput runs git in dir with no configuration but the fixture's identity, and answers its
// trimmed output, failing t on an error.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}
