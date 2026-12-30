package conflicts

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

func exactDiffFixture(t *testing.T, git *standInGit) (*repository, string, []Question) {
	t.Helper()
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	protected := o.commit(t, "protected", map[string]string{"base.txt": "base\n", "protected.txt": "protected\n"}, []string{base})
	var questions []Question
	for i := range 4 {
		name := fmt.Sprintf("change-%d.txt", i)
		head := o.commit(t, name, map[string]string{"base.txt": "base\n", name: "change\n"}, []string{base})
		questions = append(questions, Question{Head: head, Protected: protected})
	}
	r, err := newHandler(t.TempDir(), o.url(), 1, false).repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	shas := []string{base, protected}
	for _, q := range questions {
		shas = append(shas, q.Head)
	}
	if err := r.prepare(t.Context(), remote{}, shas); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), base)
	for _, q := range questions {
		r.landOne(t.Context(), "", landingKey{base: base, head: q.Head})
	}
	return r, base, questions
}

func exactPreparedAnswers(t *testing.T, r *repository, base string, questions []Question) {
	t.Helper()
	var keys []landingKey
	for _, q := range questions {
		keys = append(keys, landingKey{base: base, below: q.Below, head: q.Head})
	}
	r.prepareCohort(t.Context(), "", keys, func(landingKey) {})
	exactDiffAnswers(t, r, base, questions)
}

func exactDiffAnswers(t *testing.T, r *repository, base string, questions []Question) {
	t.Helper()
	finished := make([]bool, len(questions))
	r.judgeBatch(t.Context(), "", base, questions, func(i int, res judgeResult) {
		if finished[i] || res.err != nil || res.verdict != VerdictClean || len(res.files) != 0 {
			t.Errorf("question %d: repeated %t, result %+v; want one clean answer", i, finished[i], res)
		}
		finished[i] = true
	})
	for i, done := range finished {
		if !done {
			t.Errorf("question %d has no answer", i)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestARequestAmortizesExactChangeDiffs(t *testing.T) {
	git := newStandInGit(t)
	r, base, questions := exactDiffFixture(t, git)
	r.landings.clear()
	git.plant(t)
	exactPreparedAnswers(t, r, base, questions)
	if got := r.shortCircuits.Load(); got != int64(len(questions)) {
		t.Fatalf("short clean proofs = %d, want %d", got, len(questions))
	}
	var batches, separate, objectChecks int
	for _, args := range git.calls(t) {
		args = withoutConfig(args)
		if args[0] == "cat-file" && slices.Contains(args, "--batch-check=%(objectname) %(objecttype)") {
			objectChecks++
		}
		if args[0] != "diff-tree" {
			continue
		}
		if slices.Contains(args, "--stdin") {
			batches++
		} else {
			separate++
		}
	}
	if batches != 1 || separate != 2 || objectChecks != 1 {
		t.Fatalf("exact diffs: %d stdin processes, %d separate processes and %d tree resolvers, want one request-local process, two protected comparisons and one tree resolver", batches, separate, objectChecks)
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactDiffParentsShareResolutionsAcrossRequests(t *testing.T) {
	git := newStandInGit(t)
	h, _, first := cohortFixture(t, git)
	second := first
	second.Questions = slices.Clone(first.Questions)
	for i := range second.Questions {
		second.Questions[i].Head = first.Questions[i/16].Protected
	}
	git.plant(t)
	for _, req := range []Request{first, second} {
		var got Response
		answered(t, h, "/v1/conflicts", req, &got)
		if len(got.Answers) != len(req.Questions) {
			t.Fatalf("answers = %d, want %d", len(got.Answers), len(req.Questions))
		}
		for i, answer := range got.Answers {
			if answer.Question != req.Questions[i] || answer.Verdict != VerdictClean || answer.Error != "" || len(answer.Files) != 0 || answer.FileCount != 0 {
				t.Fatalf("question %d: %+v, want its clean answer", i, answer)
			}
		}
	}
	if got := exactParentResolverCalls(t, git); got != 1 {
		t.Fatalf("two cold landing cohorts at one parent started %d tree resolvers, want one", got)
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactDiffParentResolutionsClearWithTheGeneration(t *testing.T) {
	git := newStandInGit(t)
	r, base, questions := exactDiffFixture(t, git)
	parents := []string{base, questions[0].Protected}
	want := make([]string, len(parents))
	for i, parent := range parents {
		out, err := (&gitRunner{repo: r, dir: r.dir}).local(t.Context(), "rev-parse", "--verify", "--end-of-options", parent+"^{tree}")
		if err != nil {
			t.Fatal(err)
		}
		want[i] = strings.TrimSpace(string(out))
	}
	git.plant(t)
	check := func(parent, tree string, calls int) {
		t.Helper()
		for range 2 {
			if got, err := resolveExactDiffParent(t, r, t.Context(), parent); err != nil || got != tree {
				t.Fatalf("parent %s resolved to %q, %v, want tree %s", parent, got, err, tree)
			}
		}
		if got := exactParentResolverCalls(t, git); got != calls {
			t.Fatalf("parent tree resolver starts = %d, want %d", got, calls)
		}
	}
	check(parents[0], want[0], 1)
	check(parents[1], want[1], 2)
	r.enterBase(t.Context(), parents[1])
	check(parents[0], want[0], 3)
	r.objects.Lock()
	err := r.dropStore("")
	r.objects.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	check(parents[0], want[0], 4)
	if err := os.Rename(r.dir, r.dir+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := r.prepare(t.Context(), remote{}, parents); err != nil {
		t.Fatal(err)
	}
	check(parents[0], want[0], 5)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactDiffParentResolutionFailuresCanRetry(t *testing.T) {
	git := newStandInGit(t)
	r, base, _ := exactDiffFixture(t, git)
	out, err := (&gitRunner{repo: r, dir: r.dir}).local(t.Context(), "rev-parse", "--verify", "--end-of-options", base+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(out))
	for _, failure := range []struct {
		name   string
		stdout string
		code   int
	}{
		{"exit", "", 1},
		{"failed complete response", want + " tree\n", 1},
		{"missing", base + "^{tree} missing\n", 0},
		{"malformed", "not a tree\n", 0},
		{"truncated", want + " tree", 0},
		{"extra response", want + " tree\nextra\n", 0},
		{"wrong type", want + " blob\n", 0},
	} {
		t.Run(failure.name, func(t *testing.T) {
			r.objects.Lock()
			r.clearKept()
			r.objects.Unlock()
			git.plant(t, plantedAnswer{pattern: "--batch-check=%(objectname) %(objecttype)", stdout: failure.stdout, code: failure.code})
			for range 2 {
				if tree, err := resolveExactDiffParent(t, r, t.Context(), base); err == nil || tree != "" {
					t.Fatalf("failed parent resolution returned %q, %v, want no tree and an error", tree, err)
				}
			}
			if got := exactParentResolverCalls(t, git); got != 2 {
				t.Fatalf("failed parent resolutions started %d resolvers, want two independent retries", got)
			}
			git.plant(t)
			for range 2 {
				if tree, err := resolveExactDiffParent(t, r, t.Context(), base); err != nil || tree != want {
					t.Fatalf("healthy retry returned %q, %v, want %s", tree, err, want)
				}
			}
			if got := exactParentResolverCalls(t, git); got != 1 {
				t.Fatalf("healthy parent retries started %d resolvers, want one", got)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactDiffParentMissingObjectsAreNotKept(t *testing.T) {
	git := newStandInGit(t)
	r, _, _ := exactDiffFixture(t, git)
	git.plant(t)
	for range 2 {
		if tree, err := resolveExactDiffParent(t, r, t.Context(), strings.Repeat("0", 40)); err == nil || tree != "" {
			t.Fatalf("missing parent resolved to %q, %v, want no tree and an error", tree, err)
		}
	}
	if got := exactParentResolverCalls(t, git); got != 2 {
		t.Fatalf("missing parent retries started %d tree resolvers, want two", got)
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactDiffParentResolutionSharesFlightsAndRetriesCancellation(t *testing.T) {
	git := newStandInGit(t)
	r, base, _ := exactDiffFixture(t, git)
	out, err := (&gitRunner{repo: r, dir: r.dir}).local(t.Context(), "rev-parse", "--verify", "--end-of-options", base+"^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(out))
	dir := t.TempDir()
	signals, gate, hold := filepath.Join(dir, "signals"), filepath.Join(dir, "gate"), filepath.Join(dir, "hold")
	for _, fifo := range []string{signals, gate} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	events, err := os.OpenFile(signals, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	if deadline, ok := testwait.GiveUpAt(t); ok {
		if err := events.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release.Close()
	script := fmt.Sprintf(`#!/bin/sh
line=$(printf '%%s\037' "$@")
printf '%%s\n' "$line" >> %s
case "$line" in
 *%s*)
  if [ -f %s ]; then
   printf S > %s
   read -r line < %s || exit 2
  fi
 ;;
esac
exec %s "$@"
`, shellword.Word(git.log), shellword.Word("--batch-check=%(objectname) %(objecttype)"), shellword.Word(hold), shellword.Word(signals), shellword.Word(gate), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script+".new", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(git.script+".new", git.script); err != nil {
		t.Fatal(err)
	}
	waitOwner := func() {
		t.Helper()
		var signal [1]byte
		if _, err := io.ReadFull(events, signal[:]); err != nil || signal[0] != 'S' {
			t.Fatalf("parent resolver did not start: %q, %v", signal, err)
		}
	}
	join := func(ctx context.Context) <-chan error {
		t.Helper()
		waiting := &exactParentWaitContext{Context: ctx, reached: make(chan struct{})}
		done := make(chan error, 1)
		go func() {
			tree, err := resolveExactDiffParent(t, r, waiting, base)
			if err == nil && tree != want {
				err = fmt.Errorf("resolved parent to %s, want %s", tree, want)
			}
			done <- err
		}()
		testwait.Receive(t, "a caller to join the parent tree resolution", waiting.reached)
		return done
	}
	for _, cancelOwner := range []bool{false, true} {
		r.objects.Lock()
		r.clearKept()
		r.objects.Unlock()
		if err := os.WriteFile(git.log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(hold, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		owner := make(chan error, 1)
		go func() {
			tree, err := resolveExactDiffParent(t, r, ctx, base)
			if err == nil && tree != want {
				err = fmt.Errorf("resolved parent to %s, want %s", tree, want)
			}
			owner <- err
		}()
		waitOwner()
		waitingCtx, cancelWaiter := context.WithCancel(t.Context())
		canceled := join(waitingCtx)
		cancelWaiter()
		if err := testwait.Receive(t, "the canceled parent tree waiter", canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter returned %v, want cancellation", err)
		}
		var waiters []<-chan error
		for range 7 {
			waiters = append(waiters, join(t.Context()))
		}
		if err := os.Remove(hold); err != nil {
			t.Fatal(err)
		}
		wantCalls := 1
		if cancelOwner {
			cancel()
			wantCalls = 2
		} else if _, err := release.WriteString(strings.Repeat("\n", len(waiters)+1)); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the parent tree owner", owner); cancelOwner && !errors.Is(err, context.Canceled) || !cancelOwner && err != nil {
			t.Fatalf("owner cancellation %v returned %v", cancelOwner, err)
		}
		for _, waiter := range waiters {
			if err := testwait.Receive(t, "a healthy parent tree waiter", waiter); err != nil {
				t.Fatal(err)
			}
		}
		if tree, err := resolveExactDiffParent(t, r, t.Context(), base); err != nil || tree != want {
			t.Fatalf("reused parent tree = %q, %v, want %s", tree, err, want)
		}
		if got := exactParentResolverCalls(t, git); got != wantCalls {
			t.Fatalf("owner cancellation %v started %d parent resolvers, want %d", cancelOwner, got, wantCalls)
		}
	}
}

type exactParentWaitContext struct {
	context.Context
	reached chan struct{}
	once    sync.Once
}

func (c *exactParentWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.reached) })
	return c.Context.Done()
}

func resolveExactDiffParent(t *testing.T, r *repository, ctx context.Context, parent string) (string, error) {
	t.Helper()
	r.objects.RLock()
	defer r.objects.RUnlock()
	batch := &exactDiffBatch{g: &gitRunner{repo: r, dir: r.dir, shared: true}, ctx: ctx}
	defer batch.close()
	return batch.tree(parent)
}

func exactParentResolverCalls(t *testing.T, git *standInGit) int {
	t.Helper()
	calls := 0
	for _, args := range git.calls(t) {
		if args = withoutConfig(args); args[0] == "cat-file" && slices.Contains(args, "--batch-check=%(objectname) %(objecttype)") {
			calls++
		}
	}
	return calls
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestASmallExactDiffSetKeepsItsSingleDiffProcesses(t *testing.T) {
	git := newStandInGit(t)
	for _, count := range []int{1, 2, 4} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			r, base, questions := exactDiffFixture(t, git)
			git.plant(t)
			selected, distinct := questions[:count], count
			if count == 4 {
				selected = []Question{questions[0], questions[0], questions[0], questions[0]}
				distinct = 1
			}
			exactDiffAnswers(t, r, base, selected)
			var diffs int
			for _, args := range git.calls(t) {
				args = withoutConfig(args)
				if args[0] == "cat-file" || args[0] == "diff-tree" && slices.Contains(args, "--stdin") {
					t.Errorf("a %d-item set added tree resolution or a batch process: %q", count, args)
				}
				if args[0] == "diff-tree" {
					diffs++
				}
			}
			if diffs != distinct+2 {
				t.Fatalf("%d-question set ran %d diffs, want %d distinct single-item diffs plus two protected-tree comparisons", count, diffs, distinct)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestAChangeDiffFailureKeepsTheExactFallback(t *testing.T) {
	git := newStandInGit(t)
	for _, failure := range []struct {
		name string
		hits int64
		plantedAnswer
	}{
		{"exit", 0, plantedAnswer{pattern: "diff-tree", code: 1}},
		{"header", 0, plantedAnswer{pattern: "diff-tree", stdout: "not a framed diff\n"}},
		{"partial", 0, plantedAnswer{pattern: "diff-tree", stdout: ":100644 100644 partial"}},
		{"missing tree", 4, plantedAnswer{pattern: "--batch-check=%(objectname) %(objecttype)", stdout: "missing tree\n"}},
		{"tree exit", 4, plantedAnswer{pattern: "--batch-check=%(objectname) %(objecttype)", code: 1}},
	} {
		t.Run(failure.name, func(t *testing.T) {
			git.plant(t)
			r, base, questions := exactDiffFixture(t, git)
			r.landings.clear()
			git.plant(t, failure.plantedAnswer)
			exactPreparedAnswers(t, r, base, questions)
			if got := r.shortCircuits.Load(); got != failure.hits {
				t.Fatalf("clean proofs = %d, want %d from independent successful diffs", got, failure.hits)
			}
			if got := int64(len(r.changeDiffs.items)); got != failure.hits {
				t.Fatalf("kept summaries = %d, want %d from complete successful diffs", got, failure.hits)
			}
			git.plant(t)
			exactDiffAnswers(t, r, base, questions)
			if got := r.shortCircuits.Load(); got != failure.hits+int64(len(questions)) {
				t.Fatalf("the retry supplied %d clean proofs, want %d", got, failure.hits+int64(len(questions)))
			}
		})
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestExactChangeDiffFramingKeepsEmptyDiffsAndFilenames(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	names := []string{"\n", "line\nname", "tab\tname", "quote\"name", "back\\slash", ":header", "frame-end"}
	commit := func(message, content string, parents ...string) string {
		t.Helper()
		blob := o.git(t, content, "hash-object", "-w", "--stdin")
		var entries strings.Builder
		for _, name := range names {
			fmt.Fprintf(&entries, "100644 blob %s\t%s%c", blob, name, 0)
		}
		tree := o.git(t, entries.String(), "mktree", "-z")
		args := []string{"commit-tree", "-m", message}
		for _, parent := range parents {
			args = append(args, "-p", parent)
		}
		sha := o.git(t, "", append(args, tree)...)
		o.git(t, "", "update-ref", "refs/fixture/"+sha, sha)
		return sha
	}
	base := commit("base", "base\n")
	protected := commit("protected", "protected\n", base)
	head := commit("head", "head\n", base)
	h := newHandler(t.TempDir(), o.url(), 3, false)
	var got Response
	answered(t, h, "/v1/conflicts", Request{Repo: "o/r", Base: base, Questions: []Question{
		{Head: base, Protected: protected},
		{Head: head, Protected: protected},
		{Head: protected, Protected: head},
	}}, &got)
	slices.Sort(names)
	if len(got.Answers) != 3 || got.Answers[0].Verdict != VerdictClean || len(got.Answers[0].Files) != 0 {
		t.Fatalf("empty diff: %+v; want one clean answer with no files", got.Answers)
	}
	for _, answer := range got.Answers[1:] {
		if answer.Verdict != VerdictConflict || !slices.Equal(answer.Files, names) || answer.FileCount != len(names) {
			t.Fatalf("framed conflict: %+v; want conflict on %q", answer, names)
		}
	}
	var batches int
	for _, args := range git.calls(t) {
		if args = withoutConfig(args); args[0] == "diff-tree" && slices.Contains(args, "--stdin") {
			batches++
		}
	}
	if batches != 1 {
		t.Fatalf("framing fixture ran %d exact diff batches, want one", batches)
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestAnExactDiffBatchKeepsItsCompletedPrefixOnCancellation(t *testing.T) {
	git := newStandInGit(t)
	r, base, questions := exactDiffFixture(t, git)
	exactDiffAnswers(t, r, base, questions[:1])
	r.changeDiffs.clear()
	r.landings.clear()
	dir := t.TempDir()
	signals, gate := filepath.Join(dir, "signals"), filepath.Join(dir, "gate")
	for _, fifo := range []string{signals, gate} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	events, err := os.OpenFile(signals, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Close()
	if deadline, ok := testwait.GiveUpAt(t); ok {
		if err := events.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release.Close()
	pidFile := filepath.Join(dir, "pid")
	script := fmt.Sprintf(`#!/bin/sh
sub= stdin=
for arg do
 [ "$arg" = diff-tree ] && sub=diff-tree
 [ "$arg" = --stdin ] && stdin=yes
done
if [ "$sub/$stdin" = diff-tree/yes ]; then
 printf '%%s\n' "$$" > %s
 IFS= read -r first || exit 1
 IFS= read -r blank || exit 1
 printf '%%s\n\n' "$first" | %s "$@" || exit 1
 IFS= read -r second || exit 1
 printf S > %s
 read -r line < %s || exit 1
fi
exec %s "$@"
`, shellword.Word(pidFile), shellword.Word(git.real), shellword.Word(signals), shellword.Word(gate), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script+".new", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(git.script+".new", git.script); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := make(chan int, len(questions))
	keys := make([]landingKey, len(questions))
	for i, q := range questions {
		keys[i] = landingKey{base: base, head: q.Head}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.prepareCohort(ctx, "", keys, func(key landingKey) {
			results <- slices.Index(keys, key)
		})
	}()
	first := testwait.Receive(t, "the first exact diff's completed answer", results)
	if first != 0 {
		t.Fatalf("first prepared key = %d, want question zero", first)
	}
	stalled := make(chan error, 1)
	go func() {
		var signal [1]byte
		_, err := io.ReadFull(events, signal[:])
		if err == nil && signal[0] != 'S' {
			err = fmt.Errorf("unexpected stall signal %q", signal)
		}
		stalled <- err
	}()
	select {
	case err := <-stalled:
		if err != nil {
			t.Fatalf("the second diff did not stall: %v", err)
		}
	case <-done:
		t.Fatal("the request ended without exercising a stalled second batch item")
	case <-t.Context().Done():
		t.Fatal("the test ended before the second batch item stalled")
	}
	cancel()
	testwait.Receive(t, "the canceled diff batch to release its object lease", done)
	for range questions[1:] {
		if got := testwait.Receive(t, "an unfinished key's completion", results); got == 0 {
			t.Errorf("the completed first key was published again")
		}
	}
	if len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatal("the canceled cohort left unfinished memo flights")
	}
	pidText, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidText)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("batch process %d still exists after its object lease was released: %v", pid, err)
	}
	if got := len(r.changeDiffs.items); got != 1 {
		t.Fatalf("completed-prefix summaries = %d, want only the first diff", got)
	}
	git.plant(t)
	exactDiffAnswers(t, r, base, questions[1:])
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestAnExactDiffBatchKeepsItsCompletedPrefixOnFailure(t *testing.T) {
	git := newStandInGit(t)
	r, base, questions := exactDiffFixture(t, git)
	exactDiffAnswers(t, r, base, questions[:1])
	r.changeDiffs.clear()
	r.landings.clear()
	script := fmt.Sprintf(`#!/bin/sh
sub= stdin=
for arg do
 [ "$arg" = diff-tree ] && sub=diff-tree
 [ "$arg" = --stdin ] && stdin=yes
done
if [ "$sub/$stdin" = diff-tree/yes ]; then
 IFS= read -r first || exit 1
 IFS= read -r blank || exit 1
 printf '%%s\n\n' "$first" | %s "$@" || exit 1
 IFS= read -r second || exit 1
 printf '%%s\n:100644 100644 partial' "$second"
 echo refused-second-diff >&2
 exit 1
fi
exec %s "$@"
`, shellword.Word(git.real), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script+".new", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(git.script+".new", git.script); err != nil {
		t.Fatal(err)
	}
	before := r.shortCircuits.Load()
	exactPreparedAnswers(t, r, base, questions)
	if got := r.shortCircuits.Load() - before; got != 4 {
		t.Fatalf("completed clean proofs = %d, want every question proved after the failed item's exact retry", got)
	}
	if got := len(r.changeDiffs.items); got != 4 {
		t.Fatalf("kept summaries = %d, want four complete diffs after the failed item's exact retry", got)
	}
	git.plant(t)
	exactDiffAnswers(t, r, base, questions[1:2])
	if got := len(r.changeDiffs.items); got != len(questions) {
		t.Fatalf("the retry kept %d summaries, want %d", got, len(questions))
	}
}
