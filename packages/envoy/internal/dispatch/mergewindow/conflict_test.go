package mergewindow_test

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestConflictWorkerMatchesTheScript holds the worker to the answers
// .github/scripts/priority-conflicts.sh gave on its own test cases. The expectations are the
// script's, captured by testdata/gen-script-verdicts.sh, never computed by the port.
//
// Not parallel: its subtest "runs nothing from the pull request's tree" sets HOME and
// GIT_CONFIG_GLOBAL for the whole process, as a worker's own environment would carry them.
func TestConflictWorkerMatchesTheScript(t *testing.T) {
	origin := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), origin.URL(), 4))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	data, err := os.ReadFile("testdata/script_verdicts.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Case, Protected, Verdict string
		Files                    []string
		About                    string
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no script verdicts read")
	}
	if len(rows) != 216 {
		t.Fatalf("read %d script verdicts, want 216", len(rows))
	}
	t.Run("script verdicts", func(t *testing.T) {
		for _, row := range rows {
			t.Run(row.Case+"/"+row.Protected, func(t *testing.T) {
				t.Parallel()
				q := conflicts.Question{Head: origin.SHA(row.Case), Protected: origin.SHA(row.Protected)}
				response, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.SHA("main"), Questions: []conflicts.Question{q}})
				if err != nil {
					t.Fatal(err)
				}
				a := response.Answers[0]
				slices.Sort(a.Files)
				if a.Verdict != row.Verdict || !slices.Equal(a.Files, row.Files) {
					t.Fatalf("got %s %q (%s), script says %s %q", a.Verdict, a.Files, a.Error, row.Verdict, row.Files)
				}
				if a.Question != q {
					t.Fatalf("answer question = %+v, want %+v", a.Question, q)
				}
			})
		}
	})
	t.Run("the method version is in every answer", func(t *testing.T) {
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.SHA("main"), Questions: []conflicts.Question{{Head: origin.SHA("m_conflict"), Protected: origin.SHA("p11")}, {Head: origin.SHA("m_new"), Protected: origin.SHA("p11")}}})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Method != 1 {
				t.Fatalf("method=%d, want 1", a.Method)
			}
		}
	})
	t.Run("runs nothing from the pull request's tree", func(t *testing.T) {
		work := cloneOrigin(t, origin)
		home := t.TempDir()
		marker := filepath.Join(home, "ran")
		// The driver a tree's .gitattributes names, and a rewrite of the origin's address that fails
		// every fetch of a git that reads this configuration at all.
		config := "[merge \"evil\"]\n\tdriver = touch " + marker + "\n[url \"file:///nonexistent-origin/\"]\n\tinsteadOf = " + origin.URL() + "/\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		base := commitOn(t, work, origin.SHA("main"), "tree names a merge driver", map[string]string{".gitattributes": "* merge=evil\n"})
		head := commitOn(t, work, base, "ours", map[string]string{"s.txt": "ours\n"})
		protected := commitOn(t, work, base, "theirs", map[string]string{"s.txt": "theirs\n"})
		// The control: git under this HOME, in a checkout of the tree, runs the driver.
		gitRun(t, work, "checkout", "--detach", head)
		cmd := exec.Command("git", "merge-tree", "--write-tree", head, protected)
		cmd.Dir = work
		cmd.Env = append(gitEnvironment(), "HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"))
		_, _ = cmd.CombinedOutput()
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("negative control did not run configured driver: %v", err)
		}
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		t.Setenv("HOME", home)
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: protected}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Verdict != "conflict" {
			t.Fatalf("hostile-tree answer: %+v", r)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("worker ran merge driver: %v", err)
		}
	})
}

func TestForwardMergeOnly(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := cloneOrigin(t, o)
	base := commitOn(t, work, o.SHA("main"), "base", map[string]string{"s.txt": "base\n"})
	forward := mergeOn(t, work, o.SHA("p14"), base, "merge main")
	changed := commitOn(t, work, forward, "new change", map[string]string{"s.txt": "new change\n"})
	side := commitOn(t, work, o.SHA("p14"), "side change", map[string]string{"side.txt": "side\n"})
	foreign := mergeOn(t, work, forward, side, "merge side")
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	pairs := []conflicts.ForwardMergePair{{From: o.SHA("p14"), To: forward}, {From: o.SHA("p14"), To: changed}, {From: o.SHA("p14"), To: foreign}, {From: changed, To: forward}}
	r, err := conflicts.NewClient(server.URL, server.Client()).ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	// From plus a merge of main; plus a commit of its own; plus a merge of a branch main lacks; and
	// a From that is not below To.
	for i, want := range []bool{true, false, false, false} {
		if r.Answers[i].Error != "" || r.Answers[i].ForwardMergeOnly != want || !reflect.DeepEqual(r.Answers[i].Pair, pairs[i]) {
			t.Errorf("pair %d: got %+v, want %v", i, r.Answers[i], want)
		}
	}
}

// TestStackedQuestions asks about a stack whose lower layer, L1, is x_one and whose upper layer,
// L2, is the question's Head. Protected is never in the stack.
func TestStackedQuestions(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := cloneOrigin(t, o)
	upperOnly := commitOn(t, work, o.SHA("x_one"), "the upper layer adds another file", map[string]string{"upper.txt": "upper only\n"})
	upperS5 := commitOn(t, work, o.SHA("x_one"), "the upper layer edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	protectedX2 := commitOn(t, work, o.SHA("main"), "an independent pull request edits x2", map[string]string{"x.txt": body("x", map[int]string{2: "x2 protected"})})
	stale := staleStackQuestion(t, o, work)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	for _, row := range []struct {
		name     string
		question conflicts.Question
		verdict  string
		files    []string
	}{
		// An up-to-date stack whose upper layer changes the line its lower layer changed, and a
		// Protected that touches neither. The squash of below holds no x_one in its ancestry, so
		// only the merge base x_one keeps the stack's own edit from reading as a conflict.
		{"same line twice", conflicts.Question{Below: o.SHA("x_one"), Head: o.SHA("p50"), Protected: o.SHA("p11")}, "clean", []string{}},
		// L2 changes y2, which main changed.
		{"upper conflicts with main", conflicts.Question{Below: o.SHA("x_one"), Head: o.SHA("p40"), Protected: o.SHA("p11")}, "change_conflicts_base", []string{"y.txt"}},
		// L1's x2 conflicts with Protected, and L2 adds a file alone: steps 2 and 3 take the squash
		// of below as their base, so L1's conflict is not charged to L2.
		{"only lower conflicts", conflicts.Question{Below: o.SHA("x_one"), Head: upperOnly, Protected: protectedX2}, "clean", []string{}},
		// L2's own s5 conflicts with Protected's s5.
		{"upper adds a conflict", conflicts.Question{Below: o.SHA("x_one"), Head: upperS5, Protected: o.SHA("p11")}, "conflict", []string{"s.txt"}},
		// L2 forked before L1 was amended, and adds upper.txt alone; L1's amendment adds
		// amendment.txt, which Protected adds with other text. The add/add conflict is L1's: step 2
		// finds it in the squash of below, so L2 is charged nothing and the answer is clean. Here the
		// fork point of the two branches is main, the merge base git would take too.
		{"rewritten lower branch", stale, "clean", []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: o.SHA("main"), Questions: []conflicts.Question{row.question}})
			if err != nil {
				t.Fatal(err)
			}
			a := r.Answers[0]
			if a.Verdict != row.verdict || !slices.Equal(a.Files, row.files) {
				t.Fatalf("got %s %q (%s), want %s %q", a.Verdict, a.Files, a.Error, row.verdict, row.files)
			}
		})
	}
}

// staleStackQuestion is a stack whose lower layer was amended after the upper layer forked from
// it, and a Protected that adds the file the amendment adds, with other text.
func staleStackQuestion(t *testing.T, o *mergewindowtest.Origin, work string) conflicts.Question {
	t.Helper()
	oldLower := commitOn(t, work, o.SHA("main"), "lower", map[string]string{"lower.txt": "lower\n"})
	head := commitOn(t, work, oldLower, "upper", map[string]string{"upper.txt": "upper\n"})
	below := commitOn(t, work, o.SHA("main"), "rewritten lower", map[string]string{"lower.txt": "lower\n", "amendment.txt": "lower amendment\n"})
	protected := commitOn(t, work, o.SHA("main"), "protected", map[string]string{"amendment.txt": "protected amendment\n"})
	return conflicts.Question{Below: below, Head: head, Protected: protected}
}

// gitRun runs git in dir, a directory the test made, with none of the caller's git settings.
func gitRun(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com"}, args...)...)
	cmd.Dir = dir
	cmd.Env = gitEnvironment()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitEnvironment is the test process's environment without its GIT_ variables, with no global or
// system git configuration, and with the file protocol the fixture's origin is served over.
func gitEnvironment() []string {
	env := make([]string, 0, len(os.Environ())+6)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "GIT_") {
			env = append(env, v)
		}
	}
	return append(env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=protocol.file.allow", "GIT_CONFIG_VALUE_0=always")
}

// cloneOrigin clones the origin into a work tree of the test's own, with the origin's fixture refs.
func cloneOrigin(t testing.TB, o *mergewindowtest.Origin) string {
	t.Helper()
	parent := t.TempDir()
	gitRun(t, parent, "clone", "--quiet", "--no-checkout", o.URL()+"/o/r.git", "work")
	dir := filepath.Join(parent, "work")
	gitRun(t, dir, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
	return dir
}

// commitOn commits files, each path with its content, on parent, pushes the commit to the
// origin, and answers its SHA.
func commitOn(t testing.TB, work, parent, message string, files map[string]string) string {
	t.Helper()
	gitRun(t, work, "checkout", "--quiet", "--detach", parent)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "--quiet", "-m", message)
	return pushHead(t, work)
}

// mergeOn merges other into parent with a merge commit, pushes it to the origin, and answers its
// SHA.
func mergeOn(t testing.TB, work, parent, other, message string) string {
	t.Helper()
	gitRun(t, work, "checkout", "--quiet", "--detach", parent)
	gitRun(t, work, "merge", "--quiet", "--no-ff", "-m", message, other)
	return pushHead(t, work)
}

func pushHead(t testing.TB, work string) string {
	t.Helper()
	sha := gitRun(t, work, "rev-parse", "HEAD")
	gitRun(t, work, "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
	return sha
}

// body is testdata/origin.sh's body: nine lines, <prefix>1 to <prefix>9, each line of edits
// replaced by its text.
func body(prefix string, edits map[int]string) string {
	var b strings.Builder
	for i := 1; i <= 9; i++ {
		line, ok := edits[i]
		if !ok {
			line = prefix + string(rune('0'+i))
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}
