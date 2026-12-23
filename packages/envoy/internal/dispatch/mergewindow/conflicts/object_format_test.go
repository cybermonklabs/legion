package conflicts_test

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The worker's clone of a repository takes the object format of the commits it is first asked
// about, and judges a question at heads of that format; a later question whose head is of the
// other format is refused, naming both. Each subtest's origin is a bare repository of its format,
// with one base on main and three heads on it: one that edits the line a protected head edits, and
// one that edits a line five lines away from it. The formats, their lengths and the other format's
// head are written here rather than read from commitid's table, so a table that drops one fails;
// the other format's head goes in a request of its own, so the subtest's own format is judged
// whatever the table says of the other.
func TestTheConflictWorkerJudgesASHA256Repository(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		format    string
		digits    int
		other     string
		otherHead string
	}{
		{"sha1", 40, "sha256", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{"sha256", 64, "sha1", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	} {
		t.Run(row.format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, row.format, row.digits)
			gitDir := t.TempDir()
			server := httptest.NewServer(conflicts.NewHandler(gitDir, origin.url, 2))
			defer server.Close()
			client := conflicts.NewClient(server.URL, server.Client())

			r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.base, Questions: []conflicts.Question{
				{Head: origin.conflicting, Protected: origin.protected},
				{Head: origin.clean, Protected: origin.protected},
			}})
			if err != nil {
				t.Fatalf("a %s request: %v", row.format, err)
			}
			if a := r.Answers[0]; a.Verdict != conflicts.VerdictConflict || len(a.Files) != 1 || a.Files[0] != "f" {
				t.Errorf("the head that edits the protected head's line: %+v, want a conflict in f", a)
			}
			if a := r.Answers[1]; a.Verdict != conflicts.VerdictClean {
				t.Errorf("the head that edits another line: %+v, want clean", a)
			}
			if got := gitOutput(t, filepath.Join(gitDir, "o", "r"), "rev-parse", "--show-object-format"); got != row.format {
				t.Errorf("the worker's clone is %s, want %s", got, row.format)
			}
			other, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.base, Questions: []conflicts.Question{
				{Head: row.otherHead, Protected: origin.protected},
			}})
			if err != nil {
				t.Fatalf("a request at a %s head in a %s clone: %v", row.other, row.format, err)
			}
			if a := other.Answers[0]; a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, row.format) || !strings.Contains(a.Error, row.other) {
				t.Errorf("a head of the other format: %+v, want an error naming %s and %s", a, row.format, row.other)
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

func newFormatOrigin(t *testing.T, format string, digits int) formatOrigin {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "server", "o", "r.git")
	work := filepath.Join(root, "work")
	gitOutput(t, root, "init", "--quiet", "--bare", "--object-format="+format, bare)
	gitOutput(t, bare, "config", "uploadpack.allowFilter", "true")
	gitOutput(t, bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	gitOutput(t, root, "init", "--quiet", "--object-format="+format, "-b", "main", work)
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
		if len(sha) != digits || strings.Trim(sha, "0123456789abcdef") != "" {
			t.Fatalf("the work tree made %q, not a %d-digit %s commit id", sha, digits, format)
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
