package conflicts

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func cohortFixture(t *testing.T, git *standInGit) (*handler, *repository, Request) {
	t.Helper()
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	var commits []argvCommit
	for i := range 16 {
		name := fmt.Sprintf("protected-%d.txt", i)
		commits = append(commits, argvCommit{message: name, files: map[string]string{"base.txt": "base\n", name: "protected\n"}, parents: []string{base}})
	}
	for i := range 4 {
		name := fmt.Sprintf("change-%d.txt", i)
		commits = append(commits, argvCommit{message: name, files: map[string]string{"base.txt": "base\n", name: "change\n"}, parents: []string{base}})
	}
	made := o.commits(t, commits...)
	protected, heads := made[:16], made[16:]
	req := Request{Repo: "o/r", Base: base}
	for _, head := range heads {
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

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestProtectedHeadsShareTheMovedParentsExactDiff(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	o := &argvOrigin{root: strings.TrimPrefix(h.origin, "file://"), real: git.real, env: []string{
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}}
	previous := req.Base
	req.Base = o.commit(t, "moved base", map[string]string{"base.txt": "base\n", "moved.txt": "moved\n"}, []string{previous})
	if err := r.prepare(t.Context(), remote{}, []string{req.Base}); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), req.Base)
	oracle := newHandler(t.TempDir(), h.origin, 16, true)
	var want Response
	answered(t, oracle, "/v1/conflicts", req, &want)
	git.plant(t)
	var got Response
	answered(t, h, "/v1/conflicts", req, &got)
	if len(got.Answers) != 64 || len(want.Answers) != 64 {
		t.Fatalf("changed/oracle answer counts = %d/%d, want 64 each", len(got.Answers), len(want.Answers))
	}
	for i, answer := range got.Answers {
		if answer.Question != req.Questions[i] || answer.Verdict != VerdictClean || answer.Error != "" || len(answer.Files) != 0 || answer.FileCount != 0 ||
			answer.Verdict != want.Answers[i].Verdict || !slices.Equal(answer.Files, want.Answers[i].Files) || answer.FileCount != want.Answers[i].FileCount {
			t.Fatalf("question %d: got %+v, oracle %+v", i, answer, want.Answers[i])
		}
	}
	if hits := r.shortCircuits.Load(); hits != 64 {
		t.Fatalf("short clean proofs = %d, want 64", hits)
	}
	calls := 0
	for _, args := range git.calls(t) {
		args = withoutConfig(args)
		at := slices.Index(args, "--end-of-options")
		if args[0] == "diff-tree" && at >= 0 && len(args) > at+2 && args[at+1] == previous && args[at+2] == req.Base {
			calls++
		}
	}
	if calls != 1 {
		t.Fatalf("sixteen protected heads started %d exact diffs of the same merge-base and moved parent, want one", calls)
	}
}
