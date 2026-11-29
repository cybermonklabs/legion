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

// scriptVerdict is one row of testdata/script_verdicts.json: the script's answer for one method
// case of testdata/origin.sh against one priority head.
type scriptVerdict struct {
	Case, Protected, Verdict string
	Files                    []string
	About                    string
}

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
	var rows []scriptVerdict
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("no script verdicts read")
	}
	if len(rows) != 216 {
		t.Fatalf("read %d script verdicts, want 216", len(rows))
	}
	// ask asks one parity row with head, and holds the answer to the script's.
	ask := func(t *testing.T, head string, row scriptVerdict) {
		t.Helper()
		q := conflicts.Question{Head: head, Protected: origin.SHA(row.Protected)}
		response, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.SHA("main"), Questions: []conflicts.Question{q}})
		if err != nil {
			t.Fatal(err)
		}
		a := response.Answers[0]
		if string(a.Verdict) != row.Verdict || !slices.Equal(a.Files, row.Files) || a.FileCount != len(row.Files) {
			t.Fatalf("got %s %q of %d (%s), script says %s %q", a.Verdict, a.Files, a.FileCount, a.Error, row.Verdict, row.Files)
		}
		if a.Question != q {
			t.Fatalf("answer question = %+v, want %+v", a.Question, q)
		}
	}
	t.Run("script verdicts", func(t *testing.T) {
		for _, row := range rows {
			t.Run(row.Case+"/"+row.Protected, func(t *testing.T) {
				t.Parallel()
				ask(t, origin.SHA(row.Case), row)
			})
		}
	})
	// Each case's commit is GitHub's test merge of a pull request's head into main, which is what
	// the script reads; Dispatch asks with the head itself, the test merge's second parent. The
	// worker lands the head on main as the queue's squash does, so the script's verdict holds.
	t.Run("pull request heads", func(t *testing.T) {
		work := cloneOrigin(t, origin)
		heads := map[string]string{}
		for _, row := range rows {
			if heads[row.Case] == "" {
				heads[row.Case] = gitRun(t, work, "rev-parse", origin.SHA(row.Case)+"^2")
			}
		}
		for _, row := range rows {
			t.Run(row.Case+"/"+row.Protected, func(t *testing.T) {
				t.Parallel()
				ask(t, heads[row.Case], row)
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
	// A merge whose other parent, #14's head, the base does not hold, and whose tree adds a file
	// neither parent has: its range holds no commit but the merge.
	own := commitOn(t, work, o.SHA("p14"), "own change", map[string]string{"own.txt": "own\n"})
	gitRun(t, work, "checkout", "--quiet", "--detach", own)
	if err := os.WriteFile(filepath.Join(work, "edit.txt"), []byte("an edit the merge adds\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, work, "add", "-A")
	evil := gitRun(t, work, "commit-tree", "-p", own, "-p", o.SHA("p14"), "-m", "merge #14's head, with an edit", gitRun(t, work, "write-tree"))
	gitRun(t, work, "push", "--quiet", "origin", evil+":refs/fixture/"+evil)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	pairs := []conflicts.ForwardMergePair{{From: o.SHA("p14"), To: forward}, {From: o.SHA("p14"), To: changed}, {From: o.SHA("p14"), To: foreign}, {From: changed, To: forward}, {From: own, To: evil}}
	r, err := conflicts.NewClient(server.URL, server.Client()).ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	// From plus a merge of main; plus a commit of its own; plus a merge of a branch main lacks; a
	// From that is not below To; and a merge of a commit the base lacks.
	for i, want := range []bool{true, false, false, false, false} {
		if r.Answers[i].Error != "" || r.Answers[i].ForwardMergeOnly != want || !reflect.DeepEqual(r.Answers[i].Pair, pairs[i]) {
			t.Errorf("pair %d: got %+v, want %v", i, r.Answers[i], want)
		}
	}
}

// TestStackedQuestions asks about stacks: Below is the head of the lower layer, L1, and Head the
// head of the upper layer, L2. Protected is never in the stack.
func TestStackedQuestions(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := cloneOrigin(t, o)
	main := o.SHA("main")
	upperOnly := commitOn(t, work, o.SHA("x_one"), "the upper layer adds another file", map[string]string{"upper.txt": "upper only\n"})
	upperS5 := commitOn(t, work, o.SHA("x_one"), "the upper layer edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	protectedX2 := commitOn(t, work, main, "an independent pull request edits x2", map[string]string{"x.txt": body("x", map[int]string{2: "x2 protected"})})
	// The stacks of rows 5 to 7 land on fBase, main with f.txt, and Protected edits f3.
	f := func(edits map[int]string) string { return body("f", edits) }
	fBase := commitOn(t, work, main, "base adds f", map[string]string{"f.txt": f(nil)})
	protectedF3 := commitOn(t, work, fBase, "protected edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 protected"})})
	oldLower := commitOn(t, work, fBase, "lower edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 lower"})})
	// Row 5: L1 rewritten after L2 forked from it, and L2 not rebased.
	upperF3 := commitOn(t, work, oldLower, "upper edits f3 again", map[string]string{"f.txt": f(map[int]string{3: "f3 upper"})})
	rewritten := commitOn(t, work, fBase, "lower rewritten", map[string]string{"f.txt": f(map[int]string{3: "f3 lower rewritten"})})
	// Row 6: L1 undoes, after L2 forked from it, the change L2 carries.
	upperG := commitOn(t, work, oldLower, "upper adds g", map[string]string{"g.txt": "upper\n"})
	undone := commitOn(t, work, oldLower, "lower undoes f3", map[string]string{"f.txt": f(nil), "lower2.txt": "lower two\n"})
	// Row 7: a criss-cross, where L1 and L2 merged each other, then L1 undid L2's f3.
	b1 := commitOn(t, work, fBase, "lower adds lower", map[string]string{"lower.txt": "lower\n"})
	h1 := commitOn(t, work, b1, "upper edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 upper"})})
	b2 := commitOn(t, work, b1, "lower edits lower", map[string]string{"lower.txt": "lower 2\n"})
	b3 := mergeOn(t, work, b2, h1, "lower merges upper")
	h2 := mergeOn(t, work, h1, b2, "upper merges lower")
	b4 := commitOn(t, work, b3, "lower undoes f3", map[string]string{"f.txt": f(nil)})
	h3 := commitOn(t, work, h2, "upper adds g", map[string]string{"g.txt": "upper\n"})
	gitDir := t.TempDir()
	server := httptest.NewServer(conflicts.NewHandler(gitDir, o.URL(), 2))
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())
	ask := func(t *testing.T, base string, q conflicts.Question) conflicts.Answer {
		t.Helper()
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{q}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Answers[0]
	}
	notUpToDate := "the stack is not up to date"
	for _, row := range []struct {
		name     string
		base     string
		question conflicts.Question
		verdict  conflicts.Verdict
		files    []string
	}{
		// 1. An up-to-date stack whose upper layer changes the line its lower layer changed, and a
		// Protected that touches neither. The squash of below holds no x_one in its ancestry, so
		// only the merge base x_one keeps the stack's own edit from reading as a conflict.
		{"same line twice", main, conflicts.Question{Below: o.SHA("x_one"), Head: o.SHA("p50"), Protected: o.SHA("p11")}, conflicts.VerdictClean, []string{}},
		// 2. L2 changes y2, which main changed.
		{"upper conflicts with main", main, conflicts.Question{Below: o.SHA("x_one"), Head: o.SHA("p40"), Protected: o.SHA("p11")}, conflicts.VerdictChangeConflictsBase, []string{"y.txt"}},
		// 3. L1's x2 conflicts with Protected, and L2 adds a file alone: steps 2 and 3 take the
		// squash of below as their base, so L1's conflict is not charged to L2.
		{"only lower conflicts", main, conflicts.Question{Below: o.SHA("x_one"), Head: upperOnly, Protected: protectedX2}, conflicts.VerdictClean, []string{}},
		// 4. L2's own s5 conflicts with Protected's s5.
		{"upper adds a conflict", main, conflicts.Question{Below: o.SHA("x_one"), Head: upperS5, Protected: o.SHA("p11")}, conflicts.VerdictConflict, []string{"s.txt"}},
		// 5. L1 rewritten after L2 forked from it, L2 not rebased: Below is not an ancestor of Head,
		// so the stack is not judged. Merged over merge-base(Below, Head), fBase, both layers'
		// f3 would read as Head's change against the base: change_conflicts_base.
		{"lower rewritten, upper not rebased", fBase, conflicts.Question{Below: rewritten, Head: upperF3, Protected: protectedF3}, conflicts.VerdictError, []string{}},
		// 6. L1 undoes L2's inherited f3 after L2 forked: merged over merge-base(Below, Head),
		// L2's landing would keep f3 as it is and answer clean, where GitHub's squash of L2 lands
		// "f3 lower" and conflicts with Protected.
		{"lower undoes what upper carries", fBase, conflicts.Question{Below: undone, Head: upperG, Protected: protectedF3}, conflicts.VerdictError, []string{}},
		// 7. A criss-cross: Below and Head have two merge bases, and Below is no ancestor of Head.
		{"criss-cross", fBase, conflicts.Question{Below: b4, Head: h3, Protected: protectedF3}, conflicts.VerdictError, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := ask(t, row.base, row.question)
			if a.Verdict != row.verdict || !slices.Equal(a.Files, row.files) {
				t.Fatalf("got %s %q (%s), want %s %q", a.Verdict, a.Files, a.Error, row.verdict, row.files)
			}
			if row.verdict == conflicts.VerdictError && !strings.Contains(a.Error, notUpToDate) {
				t.Fatalf("error %q, want one naming the stack as not up to date", a.Error)
			}
		})
	}
	t.Run("a failed fetch's error is not kept, and a stack's that is not up to date is", func(t *testing.T) {
		// A Head the origin does not hold yet: its fetch fails, and once the origin holds it the
		// same question is judged.
		gitRun(t, work, "checkout", "--quiet", "--detach", o.SHA("x_one"))
		if err := os.WriteFile(filepath.Join(work, "late.txt"), []byte("late\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		gitRun(t, work, "add", "-A")
		gitRun(t, work, "commit", "--quiet", "-m", "a head pushed late")
		late := gitRun(t, work, "rev-parse", "HEAD")
		q := conflicts.Question{Below: o.SHA("x_one"), Head: late, Protected: o.SHA("p11")}
		if a := ask(t, main, q); a.Verdict != conflicts.VerdictError || strings.Contains(a.Error, notUpToDate) {
			t.Fatalf("a head the origin lacks: %+v, want a fetch error", a)
		}
		pushHead(t, work)
		if a := ask(t, main, q); a.Verdict != conflicts.VerdictClean {
			t.Fatalf("the same question once the origin holds its head: %+v, want clean", a)
		}
		// Row 5 again, with the clone deleted and the origin gone: only a kept answer can answer.
		if err := os.RemoveAll(filepath.Join(gitDir, "o", "r")); err != nil {
			t.Fatal(err)
		}
		origin := filepath.Join(strings.TrimPrefix(o.URL(), "file://"), "o", "r.git")
		if err := os.Rename(origin, origin+".away"); err != nil {
			t.Fatal(err)
		}
		if a := ask(t, fBase, conflicts.Question{Below: rewritten, Head: upperF3, Protected: protectedF3}); !strings.Contains(a.Error, notUpToDate) {
			t.Fatalf("row 5 with no clone and no origin: %+v, want its kept error", a)
		}
	})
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
