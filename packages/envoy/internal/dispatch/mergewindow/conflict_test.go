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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// The lower request itself outranks the protected head; only the upper run asks about the
// lower change. Both requests can use the worker's answer about that same landing.
func TestFullyReadStackUsesBaseConflictFoundByAnUpperRun(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	root := o.Commit(t, work, o.SHA("main"), "common base", map[string]string{"case.txt": "original\n"})
	base := o.Commit(t, work, root, "main edits the line", map[string]string{"case.txt": "main\n"})
	lower := o.Commit(t, work, root, "lower edits the same line", map[string]string{"case.txt": "lower\n"})
	upper := o.Commit(t, work, lower, "upper adds a file", map[string]string{"upper.txt": "upper\n"})
	protected := o.Commit(t, work, base, "another ready change", map[string]string{"other.txt": "other\n"})
	s := window(
		pull(1, issueAt("ACME", 15), layerOf(5, "main"), changesRequested, atHead(lower)),
		pull(2, issueAt("ACME", 52), layerOf(5, "b1"), atHead(upper)),
		pull(22, issueAt("ACME", 19), atHead(protected)),
	)
	s.BaseSHA = base
	if !asks(s, lower, protected) {
		t.Fatal("the upper run did not ask about the lower change")
	}
	cmd := exec.CommandContext(t.Context(), "git", "merge-tree", "--write-tree", base, lower)
	cmd.Dir, cmd.Env = work, o.Environment()
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), "CONFLICT (content): Merge conflict in case.txt") {
		t.Fatalf("merging the base and lower head = %v, %s; want a content conflict in case.txt", err, out)
	}
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	defer server.Close()
	r, err := conflicts.NewClient(server.URL, server.Client()).Conflicts(t.Context(), conflicts.Request{
		Repo: "o/r", Base: base, Questions: mergewindow.Needed(s),
	})
	if err != nil {
		t.Fatal(err)
	}
	answers := mergewindow.Answers{}
	for _, a := range r.Answers {
		q := a.Question
		answers[mergewindow.ConflictKey{Base: base, Below: q.Below, Head: q.Head, Protected: q.Protected}] = a
	}
	baseAnswer := answers[mergewindow.ConflictKey{Base: base, Head: lower, Protected: protected}]
	if baseAnswer.Verdict != conflicts.VerdictChangeConflictsBase || !slices.Equal(baseAnswer.Files, []string{"case.txt"}) {
		t.Fatalf("worker answer for lower change = %+v; want a base conflict in case.txt", baseAnswer)
	}
	e := mergewindow.Evaluate(s, answers)
	requireKind(t, e.Heads, 1, mergewindow.ConflictsWithBase, "#1 conflicts with main: GitHub holds it until main is merged in")
	s.QueueCap = 1
	e = mergewindow.Evaluate(s, answers)
	requireKind(t, e.Heads, 1, mergewindow.ConflictsWithBase, "")
	if slices.ContainsFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 }) {
		t.Fatal("the conflicting lower request takes a queue place")
	}
}

// scriptVerdict is one row of testdata/script_verdicts.json: the script's answer for one method
// case of testdata/origin.sh against one priority head.
type scriptVerdict struct {
	Case, Protected, Verdict string
	Files                    []string
	About                    string
}

// TestConflictWorkerMatchesTheScript holds the worker to the answers CI's former priority check,
// .github/scripts/priority-conflicts.sh, gave on its own test cases. The expectations are the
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
	if len(rows) != 216 {
		t.Fatalf("read %d script verdicts, want 216", len(rows))
	}
	// Compare every row, using the client batch size so the worker can prepare
	// the commits and run its comparison commands in batches.
	askAll := func(t *testing.T, head func(string) string) {
		t.Helper()
		for batch := range slices.Chunk(rows, 64) {
			questions := make([]conflicts.Question, len(batch))
			for i, row := range batch {
				questions[i] = conflicts.Question{Head: head(row.Case), Protected: origin.SHA(row.Protected)}
			}
			response, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: origin.SHA("main"), Questions: questions})
			if err != nil {
				t.Fatal(err)
			}
			for i, row := range batch {
				t.Run(row.Case+"/"+row.Protected, func(t *testing.T) {
					a := response.Answers[i]
					if string(a.Verdict) != row.Verdict || !slices.Equal(a.Files, row.Files) || a.FileCount != len(row.Files) {
						t.Fatalf("got %s %q of %d (%s), script says %s %q", a.Verdict, a.Files, a.FileCount, a.Error, row.Verdict, row.Files)
					}
					if a.Question != questions[i] {
						t.Fatalf("answer question = %+v, want %+v", a.Question, questions[i])
					}
				})
			}
		}
	}
	t.Run("script verdicts", func(t *testing.T) { askAll(t, origin.SHA) })
	// Each case's commit is GitHub's test merge of a pull request's head into main, which is what
	// the script reads; Dispatch asks with the head itself, the test merge's second parent. The
	// worker lands the head on main as the queue's squash does, so the script's verdict holds.
	t.Run("pull request heads", func(t *testing.T) {
		args := []string{"rev-list", "--no-walk", "--parents"}
		merges := make(map[string]bool)
		for _, row := range rows {
			sha := origin.SHA(row.Case)
			if !merges[sha] {
				merges[sha] = true
				args = append(args, sha)
			}
		}
		heads := make(map[string]string, len(merges))
		for line := range strings.SplitSeq(origin.Git(t, origin.Repository(), args...), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 {
				t.Fatalf("wanted a test merge with two parents; git reported %q", line)
			}
			heads[fields[0]] = fields[2]
		}
		for sha := range merges {
			if heads[sha] == "" {
				t.Fatalf("git did not report both parents of %s", sha)
			}
		}
		askAll(t, func(name string) string { return heads[origin.SHA(name)] })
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
		work := origin.Clone(t)
		home := t.TempDir()
		marker := filepath.Join(home, "ran")
		// The driver a tree's .gitattributes names, and a rewrite of the origin's address that fails
		// every fetch of a git that reads this configuration at all.
		config := "[merge \"evil\"]\n\tdriver = touch " + marker + "\n[url \"file:///nonexistent-origin/\"]\n\tinsteadOf = " + origin.URL() + "/\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		base := origin.Commit(t, work, origin.SHA("main"), "tree names a merge driver", map[string]string{".gitattributes": "* merge=evil\n"})
		head := origin.Commit(t, work, base, "ours", map[string]string{"s.txt": "ours\n"})
		protected := origin.Commit(t, work, base, "theirs", map[string]string{"s.txt": "theirs\n"})
		// The control: git under this HOME, in a checkout of the tree, runs the driver.
		origin.Git(t, work, "checkout", "--detach", head)
		cmd := exec.Command("git", "merge-tree", "--write-tree", head, protected)
		cmd.Dir = work
		cmd.Env = append(origin.Environment(), "HOME="+home, "GIT_CONFIG_GLOBAL="+filepath.Join(home, ".gitconfig"))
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

// TestForwardMergeOnly reads both carry rules from the HTTP worker. ForwardMergeOnly accepts
// only clean base merges with their clean trees. BaseMergesOnly accepts every two-parent base
// merge, in either parent order, whatever tree it records: a conflict resolution and a merge that
// adds an edit too, but not ordinary edits or octopus merges. A two-parent commit whose base-held
// parent From already holds brings no base commit in: both rules accept it with From's tree, and
// neither does with an edit of its own.
// Each successful answer also lists its conflict merges, including when an ordinary commit
// prevents carry or From is not an ancestor of To. Repeating a range reuses each merge's verdict.
// Asked at the head of a stacked layer's lower layer, a merge of that layer is judged as a merge
// of main is, and the request moves none of the clone's base.
func TestForwardMergeOnly(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.Commit(t, work, o.SHA("main"), "base", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	forward := mergeOn(t, o, work, o.SHA("p14"), base, "merge main")
	changed := o.Commit(t, work, forward, "new change", map[string]string{"s.txt": "new change\n"})
	side := o.Commit(t, work, o.SHA("p14"), "side change", map[string]string{"side.txt": "side\n"})
	foreign := mergeOn(t, o, work, forward, side, "merge side")
	// A merge whose other parent, #14's head, the base does not hold, and whose tree adds a file
	// neither parent has: its range holds no commit but the merge.
	own := o.Commit(t, work, o.SHA("p14"), "own change", map[string]string{"own.txt": "own\n"})
	evil := mergeWithEdits(t, o, work, own, map[string]string{"edit.txt": "an edit the merge adds\n"}, "merge #14's head, with an edit", own, o.SHA("p14"))
	// A merge of the base into a change to the line the base changes, s5, that holds the
	// conflict's resolution.
	mine := o.Commit(t, work, o.SHA("main"), "edit s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	resolved := mergeWithEdits(t, o, work, mine, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main, resolving s5", mine, base)
	// forward with a file neither of its parents has.
	edited := mergeWithEdits(t, o, work, forward, map[string]string{"edit.txt": "an edit the merge adds\n"}, "merge main, with an edit", o.SHA("p14"), base)
	// forward's tree with a third parent, main's head, which the base holds.
	octopus := mergeWithEdits(t, o, work, forward, nil, "merge main and its parent", o.SHA("p14"), base, o.SHA("main"))
	afterResolved := o.Commit(t, work, resolved, "edit after resolving", map[string]string{"after.txt": "after\n"})
	// forward's tree and resolved's tree again, each as a merge whose first parent is the base.
	forwardBaseFirst := mergeWithEdits(t, o, work, forward, nil, "merge main, base first", base, o.SHA("p14"))
	resolvedBaseFirst := mergeWithEdits(t, o, work, resolved, nil, "merge main, base first, resolving s5", base, mine)
	pairs := []conflicts.ForwardMergePair{{From: o.SHA("p14"), To: forward}, {From: o.SHA("p14"), To: changed}, {From: o.SHA("p14"), To: foreign}, {From: changed, To: forward}, {From: own, To: evil}, {From: mine, To: resolved}, {From: o.SHA("p14"), To: edited}, {From: o.SHA("p14"), To: octopus}}
	pairs = append(pairs, conflicts.ForwardMergePair{From: base, To: resolved},
		conflicts.ForwardMergePair{From: changed, To: resolved}, conflicts.ForwardMergePair{From: mine, To: afterResolved})
	pairs = append(pairs, conflicts.ForwardMergePair{From: o.SHA("p14"), To: forwardBaseFirst}, conflicts.ForwardMergePair{From: mine, To: resolvedBaseFirst})
	// #14's head with a file of its own, as a commit whose other parent is main's head, which #14
	// already holds, in either parent order, and #14's own tree beside main's head: none brings a
	// base commit in.
	held := map[string]string{"held.txt": "an edit a merge of a held commit hides\n"}
	heldEdit := mergeWithEdits(t, o, work, o.SHA("p14"), held, "merge main's old head, which #14 holds, with an edit", o.SHA("p14"), o.SHA("main"))
	heldEditBaseFirst := mergeWithEdits(t, o, work, o.SHA("p14"), held, "the same, main's head first", o.SHA("main"), o.SHA("p14"))
	heldNoEdit := mergeWithEdits(t, o, work, o.SHA("p14"), nil, "merge main's old head, which #14 holds", o.SHA("main"), o.SHA("p14"))
	pairs = append(pairs, conflicts.ForwardMergePair{From: o.SHA("p14"), To: heldEdit}, conflicts.ForwardMergePair{From: o.SHA("p14"), To: heldEditBaseFirst},
		conflicts.ForwardMergePair{From: o.SHA("p14"), To: heldNoEdit})
	handler := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	memoServer := httptest.NewServer(handler)
	defer memoServer.Close()
	client := conflicts.NewClient(memoServer.URL, memoServer.Client())
	r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	// From plus a merge of main; plus a commit of its own; plus a merge of a branch main lacks; a
	// From that is not below To; a merge of a commit the base lacks; a merge of main that resolved
	// a conflict; a merge of main that adds an edit; a merge of three parents; three ranges that
	// hold the resolution; with the base as the first parent, a clean merge of main and a merge of
	// main that resolved a conflict; in either parent order, an edit beside a commit From already
	// holds; and that commit beside From's own tree.
	wantMerges := [][]string{{}, {}, {}, {}, {}, {resolved}, {edited}, {octopus}, {resolved}, {resolved}, {resolved}, {}, {resolvedBaseFirst}, {heldEdit}, {heldEditBaseFirst}, {}}
	wantBase := []bool{true, false, false, false, false, true, true, false, false, false, false, true, true, false, false, true}
	if len(r.Answers) != len(pairs) {
		t.Fatalf("got %d answers, want %d", len(r.Answers), len(pairs))
	}
	for i, want := range []bool{true, false, false, false, false, false, false, false, false, false, false, true, false, false, false, true} {
		if r.Answers[i].Error != "" || r.Answers[i].ForwardMergeOnly != want || !reflect.DeepEqual(r.Answers[i].Pair, pairs[i]) {
			t.Errorf("pair %d: got %+v, want %v", i, r.Answers[i], want)
		}
		if r.Answers[i].ConflictMerges == nil || !slices.Equal(r.Answers[i].ConflictMerges, wantMerges[i]) {
			t.Errorf("pair %d: conflict merges = %v, want non-nil %v", i, r.Answers[i].ConflictMerges, wantMerges[i])
		}
		if r.Answers[i].BaseMergesOnly != wantBase[i] {
			t.Errorf("pair %d: base merges only = %t, want %t", i, r.Answers[i].BaseMergesOnly, wantBase[i])
		}
	}
	before, _ := conflicts.Stats(handler, "o/r")
	if before.Git["merge-tree"].Calls != 8 {
		t.Fatalf("re-merged %d commits, want the eight distinct two-parent base merges", before.Git["merge-tree"].Calls)
	}
	// Advance main without absorbing these heads, then ask the same ranges at its new head: the
	// request moves no recorded base, and each merge's re-merge verdict is reused.
	newBase := o.Commit(t, work, base, "advance main", map[string]string{"new-base.txt": "next\n"})
	again, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: newBase, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, r) {
		t.Fatalf("base move changed answers: got %+v, want %+v", again, r)
	}
	after, _ := conflicts.Stats(handler, "o/r")
	if after.Git["merge-tree"].Calls != before.Git["merge-tree"].Calls {
		t.Fatalf("base move repeated re-merges: before %d, after %d", before.Git["merge-tree"].Calls, after.Git["merge-tree"].Calls)
	}
	t.Run("a stacked layer's merges of its lower layer, asked at that layer's head", func(t *testing.T) {
		st := stackedLayer(t, o, work, o.SHA("main"))
		// A comparison records the clone's base, newBase, which the lower layer's head does not
		// descend from, so a request that moved the base there would move it.
		if _, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: newBase, Questions: []conflicts.Question{{Head: o.SHA("p14"), Protected: o.SHA("p11")}}}); err != nil {
			t.Fatal(err)
		}
		before, _ := conflicts.Stats(handler, "o/r")
		if len(before.BaseMoves) == 0 || before.BaseMoves[len(before.BaseMoves)-1].Error != "" {
			t.Fatalf("the comparison recorded no successful base move: %+v", before.BaseMoves)
		}
		// A forward-merge request moves no recorded base, so the comparison above makes the move.
		// Repeat the original ranges after it to prove that re-merge verdicts survive it.
		repeated, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: newBase, Pairs: pairs})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(repeated, r) {
			t.Fatalf("the comparison's base move changed forward-merge answers: got %+v, want %+v", repeated, r)
		}
		if after, _ := conflicts.Stats(handler, "o/r"); after.Git["merge-tree"].Calls != before.Git["merge-tree"].Calls {
			t.Fatalf("the comparison's base move repeated re-merges: before %d, after %d", before.Git["merge-tree"].Calls, after.Git["merge-tree"].Calls)
		}
		stacked := []conflicts.ForwardMergePair{{From: st.upperApart, To: st.clean}, {From: st.upperSame, To: st.resolved}}
		got, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: st.lowerHead, Pairs: stacked})
		if err != nil {
			t.Fatal(err)
		}
		for i, want := range []conflicts.ForwardMergeAnswer{
			{Pair: stacked[0], ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}},
			{Pair: stacked[1], BaseMergesOnly: true, ConflictMerges: []string{st.resolved}},
		} {
			if !reflect.DeepEqual(got.Answers[i], want) {
				t.Errorf("pair %d at the lower layer's head: got %+v, want %+v", i, got.Answers[i], want)
			}
		}
		after, _ := conflicts.Stats(handler, "o/r")
		if len(after.BaseMoves) != len(before.BaseMoves) {
			t.Fatalf("a forward-merge request at the lower layer's head moved the clone's base: %d base moves, want the %d before it", len(after.BaseMoves), len(before.BaseMoves))
		}
	})
}

// TestStackedQuestions asks about stacks: Below is the head of the lower layer, L1, and Head the
// head of the upper layer, L2. Protected is never in the stack.
func TestStackedQuestions(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	upperOnly := o.Commit(t, work, o.SHA("x_one"), "the upper layer adds another file", map[string]string{"upper.txt": "upper only\n"})
	upperS5 := o.Commit(t, work, o.SHA("x_one"), "the upper layer edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	protectedX2 := o.Commit(t, work, main, "an independent pull request edits x2", map[string]string{"x.txt": body("x", map[int]string{2: "x2 protected"})})
	// The stacks of rows 5 to 7 land on fBase, main with f.txt, and Protected edits f3.
	f := func(edits map[int]string) string { return body("f", edits) }
	fBase := o.Commit(t, work, main, "base adds f", map[string]string{"f.txt": f(nil)})
	protectedF3 := o.Commit(t, work, fBase, "protected edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 protected"})})
	oldLower := o.Commit(t, work, fBase, "lower edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 lower"})})
	// Row 5: L1 rewritten after L2 forked from it, and L2 not rebased.
	upperF3 := o.Commit(t, work, oldLower, "upper edits f3 again", map[string]string{"f.txt": f(map[int]string{3: "f3 upper"})})
	rewritten := o.Commit(t, work, fBase, "lower rewritten", map[string]string{"f.txt": f(map[int]string{3: "f3 lower rewritten"})})
	// Row 6: L1 undoes, after L2 forked from it, the change L2 carries.
	upperG := o.Commit(t, work, oldLower, "upper adds g", map[string]string{"g.txt": "upper\n"})
	undone := o.Commit(t, work, oldLower, "lower undoes f3", map[string]string{"f.txt": f(nil), "lower2.txt": "lower two\n"})
	// Row 7: a criss-cross, where L1 and L2 merged each other, then L1 undid L2's f3.
	b1 := o.Commit(t, work, fBase, "lower adds lower", map[string]string{"lower.txt": "lower\n"})
	h1 := o.Commit(t, work, b1, "upper edits f3", map[string]string{"f.txt": f(map[int]string{3: "f3 upper"})})
	b2 := o.Commit(t, work, b1, "lower edits lower", map[string]string{"lower.txt": "lower 2\n"})
	b3 := mergeOn(t, o, work, b2, h1, "lower merges upper")
	h2 := mergeOn(t, o, work, h1, b2, "upper merges lower")
	b4 := o.Commit(t, work, b3, "lower undoes f3", map[string]string{"f.txt": f(nil)})
	h3 := o.Commit(t, work, h2, "upper adds g", map[string]string{"g.txt": "upper\n"})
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
		o.Git(t, work, "checkout", "--quiet", "--detach", o.SHA("x_one"))
		if err := os.WriteFile(filepath.Join(work, "late.txt"), []byte("late\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		o.Git(t, work, "add", "-A")
		o.Git(t, work, "commit", "--quiet", "-m", "a head pushed late")
		late := o.Git(t, work, "rev-parse", "HEAD")
		q := conflicts.Question{Below: o.SHA("x_one"), Head: late, Protected: o.SHA("p11")}
		if a := ask(t, main, q); a.Verdict != conflicts.VerdictError || strings.Contains(a.Error, notUpToDate) {
			t.Fatalf("a head the origin lacks: %+v, want a fetch error", a)
		}
		o.Push(t, work, late)
		if a := ask(t, main, q); a.Verdict != conflicts.VerdictClean {
			t.Fatalf("the same question once the origin holds its head: %+v, want clean", a)
		}
		// Row 5 again, with the clone deleted and the origin gone: only a kept answer can answer.
		if err := os.RemoveAll(filepath.Join(gitDir, "o", "r")); err != nil {
			t.Fatal(err)
		}
		o.MoveAway(t)
		if a := ask(t, fBase, conflicts.Question{Below: rewritten, Head: upperF3, Protected: protectedF3}); !strings.Contains(a.Error, notUpToDate) {
			t.Fatalf("row 5 with no clone and no origin: %+v, want its kept error", a)
		}
	})
}

// mergeOn merges other into parent with a merge commit, pushes it to the origin, and answers its
// SHA.
func mergeOn(t testing.TB, o *mergewindowtest.Origin, work, parent, other, message string) string {
	t.Helper()
	o.Git(t, work, "checkout", "--quiet", "--detach", parent)
	o.Git(t, work, "merge", "--quiet", "--no-ff", "-m", message, other)
	sha := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, sha)
	return sha
}

// stackedMerges is a stacked layer's merges of the layer below it: the lower layer edits u5, and
// its later head, lowerHead, edits u5 again; the upper layer branches from the lower layer's first
// commit and merges lowerHead into a commit of its own that leaves u5 alone (clean, a merge into
// upperApart) and into one that edits u5 too, resolving the conflict (resolved, a merge into
// upperSame).
type stackedMerges struct {
	lowerHead, upperApart, clean, upperSame, resolved string
}

// stackedLayer makes stackedMerges on o through work, the lower layer branching from main, and
// pushes each commit to the origin.
func stackedLayer(t testing.TB, o *mergewindowtest.Origin, work, main string) stackedMerges {
	t.Helper()
	u5 := func(line string) map[string]string {
		return map[string]string{"u.txt": body("u", map[int]string{5: line})}
	}
	lower := o.Commit(t, work, main, "the lower layer edits u5", u5("u5 lower"))
	var m stackedMerges
	m.upperApart = o.Commit(t, work, lower, "the upper layer adds a file", map[string]string{"upper.txt": "upper\n"})
	m.upperSame = o.Commit(t, work, lower, "the upper layer edits u5", u5("u5 upper"))
	m.lowerHead = o.Commit(t, work, lower, "the lower layer edits u5 again", u5("u5 lower again"))
	m.clean = mergeOn(t, o, work, m.upperApart, m.lowerHead, "merge the lower layer")
	m.resolved = mergeWithEdits(t, o, work, m.upperSame, u5("u5 lower again and upper"), "merge the lower layer, resolving u5", m.upperSame, m.lowerHead)
	return m
}

// mergeWithEdits makes a merge commit of parents, in their order, whose tree is start's tree with
// files written over it, each slash-separated path with its content: what a merge whose author
// resolved a conflict or added an edit leaves. It pushes the merge to the origin, leaves work at
// it, and answers its SHA.
func mergeWithEdits(t testing.TB, o *mergewindowtest.Origin, work, start string, files map[string]string, message string, parents ...string) string {
	t.Helper()
	o.Git(t, work, "checkout", "--quiet", "--detach", start)
	for name, content := range files {
		path := filepath.Join(work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	o.Git(t, work, "add", "-A")
	args := []string{"commit-tree", "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	sha := o.Git(t, work, append(args, o.Git(t, work, "write-tree"))...)
	o.Push(t, work, sha)
	o.Git(t, work, "checkout", "--quiet", "--detach", sha)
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
