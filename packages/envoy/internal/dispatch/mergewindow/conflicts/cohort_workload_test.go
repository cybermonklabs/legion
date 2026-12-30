package conflicts

import (
	"fmt"
	"slices"
	"testing"
)

func cohortFixture(t *testing.T, git *standInGit) (*handler, *repository, Request) {
	t.Helper()
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	var protected []string
	for i := range 16 {
		name := fmt.Sprintf("protected-%d.txt", i)
		protected = append(protected, o.commit(t, name, map[string]string{"base.txt": "base\n", name: "protected\n"}, []string{base}))
	}
	req := Request{Repo: "o/r", Base: base}
	for i := range 4 {
		name := fmt.Sprintf("change-%d.txt", i)
		head := o.commit(t, name, map[string]string{"base.txt": "base\n", name: "change\n"}, []string{base})
		for _, prot := range protected {
			req.Questions = append(req.Questions, Question{Head: head, Protected: prot})
		}
	}
	h := newHandler(t.TempDir(), o.url(), 16, false)
	r, err := h.repository(req.Repo)
	if err != nil {
		t.Fatal(err)
	}
	shas := []string{base}
	for _, q := range req.Questions {
		shas = append(shas, q.Head, q.Protected)
	}
	if err := r.prepare(t.Context(), remote{}, shas); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), base)
	var dirs []string
	for range h.parallel {
		dir, err := r.borrowComparison(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, dir)
	}
	for _, dir := range dirs {
		r.returnComparison(dir)
	}
	return h, r, req
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestTheHandlerAmortizesOneKeyPerAnswerSubBatch(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	oracle := newHandler(t.TempDir(), h.origin, 16, true)
	var want Response
	answered(t, oracle, "/v1/conflicts", req, &want)
	git.plant(t)
	var got Response
	answered(t, h, "/v1/conflicts", req, &got)
	if len(got.Answers) != 64 {
		t.Fatalf("handler returned %d answers, want 64", len(got.Answers))
	}
	for i, answer := range got.Answers {
		if answer.Question != req.Questions[i] || answer.Verdict != VerdictClean || answer.Error != "" || len(answer.Files) != 0 ||
			answer.Verdict != want.Answers[i].Verdict || !slices.Equal(answer.Files, want.Answers[i].Files) || answer.FileCount != want.Answers[i].FileCount {
			t.Fatalf("question %d: got %+v, oracle %+v", i, answer, want.Answers[i])
		}
	}
	var merges, diffs, resolvers, allMerges, allDiffs int
	for _, args := range git.calls(t) {
		args = withoutConfig(args)
		switch args[0] {
		case "merge-tree":
			allMerges++
			if slices.Contains(args, "--stdin") {
				merges++
			}
		case "diff-tree":
			allDiffs++
			if slices.Contains(args, "--stdin") {
				diffs++
			}
		case "cat-file":
			if slices.Contains(args, "--batch-check=%(objectname) %(objecttype)") {
				resolvers++
			}
		}
	}
	if merges != 1 || diffs != 1 || resolvers != 1 {
		t.Fatalf("64 questions, four contiguous groups, parallel 16: landing batches=%d exact-diff batches=%d tree resolvers=%d, want 1 each", merges, diffs, resolvers)
	}
	if allMerges != 17 || allDiffs != 33 {
		t.Fatalf("process starts: merge-tree=%d diff-tree=%d, want 17 and 33 instead of the old 20 and 36", allMerges, allDiffs)
	}
	if r.landings.misses.Load() != 4 || r.changeDiffs.misses.Load() != 4 {
		t.Fatalf("memo ownership: landing misses=%d diff misses=%d, want four each", r.landings.misses.Load(), r.changeDiffs.misses.Load())
	}
}
