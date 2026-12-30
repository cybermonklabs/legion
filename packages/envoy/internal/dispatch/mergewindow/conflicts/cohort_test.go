package conflicts

import (
	"bufio"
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

func TestMemoCohortsClaimWithoutOverlappingOwners(t *testing.T) {
	t.Parallel()
	cache := newMemoCache[string, int](16)
	cache.putBatch(map[string]int{"ready": 7})
	ready, other, first := cache.claimBatch([]string{"ready", "a", "b", "a"})
	if ready["ready"] != 7 || len(other) != 0 || len(first) != 2 {
		t.Fatalf("first claim: ready=%v other=%d owned=%d", ready, len(other), len(first))
	}
	_, waiting, second := cache.claimBatch([]string{"b", "a", "c"})
	if len(waiting) != 2 || waiting["a"] != first["a"] || waiting["b"] != first["b"] || len(second) != 1 {
		t.Fatalf("overlapping claim: waiting=%v second=%v", waiting, second)
	}
	cache.finishFlight("c", second["c"], 3, nil)
	cache.finishFlight("a", first["a"], 1, nil)
	cache.finishFlight("b", first["b"], 0, errors.New("retry b"))
	for key, flight := range waiting {
		select {
		case <-flight.done:
		default:
			t.Fatalf("waiter on %s was not released", key)
		}
	}
	kept, _, retry := cache.claimBatch([]string{"a", "b", "c"})
	if kept["a"] != 1 || kept["c"] != 3 || len(retry) != 1 || retry["b"] == nil {
		t.Fatalf("retry: kept=%v owned=%v", kept, retry)
	}
	cache.finishFlight("b", retry["b"], 2, nil)
	if len(cache.inflight) != 0 {
		t.Fatal("completed cohort retained flights")
	}
}

func holdCohortDiff(t *testing.T, git *standInGit) <-chan struct{} {
	t.Helper()
	dir := t.TempDir()
	signal, gate := filepath.Join(dir, "signal"), filepath.Join(dir, "gate")
	for _, path := range []string{signal, gate} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	events, err := os.OpenFile(signal, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if deadline, ok := testwait.GiveUpAt(t); ok {
		if err := events.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release.Close() })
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
 printf S > %s
 read -r line < %s || exit 1
fi
exec %s "$@"
`, shellword.Word(git.real), shellword.Word(signal), shellword.Word(gate), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script+".new", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(git.script+".new", git.script); err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	go func() {
		defer close(held)
		var signal [1]byte
		if _, err := io.ReadFull(events, signal[:]); err != nil || signal[0] != 'S' {
			t.Errorf("second cohort item did not stall: %q, %v", signal, err)
		}
	}()
	return held
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortReadinessLeavesAnswerSlotsAndConcurrentRequestsFree(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	held := holdCohortDiff(t, git)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	puts := make(chan int, len(req.Questions))
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.answerAll(ctx, req, func(i int, answer Answer) {
			if i < 16 && answer.Verdict != VerdictClean {
				t.Errorf("ready prefix answer %d = %+v", i, answer)
			}
			puts <- i
		})
	}()
	testwait.Receive(t, "later cohort preparation to stall", held)
	for range 16 {
		if got := testwait.Receive(t, "a ready original sub-batch to publish during preparation", puts); got >= 16 {
			t.Fatalf("published question %d before its stalled landing group", got)
		}
	}
	concurrent := make(chan struct{})
	go func() {
		defer close(concurrent)
		other := req
		other.Questions = req.Questions[:16]
		h.answerAll(t.Context(), other, func(_ int, answer Answer) {
			if answer.Verdict != VerdictClean {
				t.Errorf("concurrent ready request = %+v", answer)
			}
		})
	}()
	testwait.Receive(t, "a concurrent ready request to finish while later preparation stalls", concurrent)
	cancel()
	testwait.Receive(t, "the canceled handler cohort to reap and end", done)
	if len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 || len(h.slots) != 0 {
		t.Fatal("canceled request retained flights or global slots")
	}
	git.plant(t)
	var retry Response
	answered(t, h, "/v1/conflicts", req, &retry)
	for _, answer := range retry.Answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("healthy retry = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortReleasesUnfinishedFlightsAfterPanic(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	keys := []landingKey{{base: req.Base, head: req.Questions[0].Head}, {base: req.Base, head: req.Questions[16].Head}}
	r.landOne(t.Context(), "", keys[0])
	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		r.prepareCohort(t.Context(), "", keys, func(landingKey) { panic("stop cohort") })
	}()
	if !panicked || len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatalf("panic cleanup: panicked=%t landing flights=%d diff flights=%d", panicked, len(r.landings.inflight), len(r.changeDiffs.inflight))
	}
	var retry Response
	answered(t, h, "/v1/conflicts", Request{Repo: "o/r", Base: req.Base, Questions: []Question{req.Questions[0], req.Questions[16]}}, &retry)
	for _, answer := range retry.Answers {
		if answer.Verdict != VerdictClean {
			t.Fatalf("retry after panic = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortOwnedWorkFinishesBeforeWaitingOnAnotherOwner(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	keys := []landingKey{{base: req.Base, head: req.Questions[0].Head}, {base: req.Base, head: req.Questions[16].Head}}
	_, _, owned := r.landings.claimBatch(keys[:1])
	ready := make(chan landingKey, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.prepareCohort(t.Context(), "", keys, func(key landingKey) { ready <- key })
	}()
	if got := testwait.Receive(t, "independent owned work before the external flight ends", ready); got != keys[1] {
		t.Fatalf("first ready key = %+v, want %+v", got, keys[1])
	}
	r.landings.finishFlight(keys[0], owned[keys[0]], landing{}, errors.New("external owner failed"))
	testwait.Receive(t, "the cohort to end after the external flight", done)
	var retry Response
	answered(t, h, "/v1/conflicts", req, &retry)
	for _, answer := range retry.Answers {
		if answer.Verdict != VerdictClean {
			t.Fatalf("healthy retry of external failure = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortGenerationClearRecomputesBeforeAnswering(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	keys := make([]landingKey, 4)
	for i := range keys {
		keys[i] = landingKey{base: req.Base, head: req.Questions[i*16].Head}
	}
	var work sync.WaitGroup
	prepared := make([]int, len(req.Questions))
	for i := range prepared {
		prepared[i] = i
	}
	readiness := h.prepareRequest(t.Context(), r, req, prepared, &work)
	work.Wait()
	misses := r.landings.misses.Load()
	r.objects.Lock()
	r.clearKept()
	r.objects.Unlock()
	if err := readiness.wait(t.Context(), req.Base, req.Questions, prepared); err != nil {
		t.Fatal(err)
	}
	answers := make([]Answer, len(req.Questions))
	h.answerBatch(t.Context(), r, req, prepared, func(i int, answer Answer) { answers[i] = answer })
	for _, answer := range answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("answer after generation clear = %+v", answer)
		}
	}
	if got := r.landings.misses.Load() - misses; got != int64(len(keys)) {
		t.Fatalf("generation clear recomputed %d landings, want %d", got, len(keys))
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortCancellationLetsTheBaseMoveProgress(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	o := &argvOrigin{root: strings.TrimPrefix(h.origin, "file://"), real: git.real, env: []string{
		"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=CI test", "GIT_AUTHOR_EMAIL=ci-test@example.com", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=CI test", "GIT_COMMITTER_EMAIL=ci-test@example.com", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}}
	newBase := o.commit(t, "next base", map[string]string{"base.txt": "base\n", "next.txt": "next\n"}, []string{req.Base})
	if err := r.prepare(t.Context(), remote{}, []string{newBase}); err != nil {
		t.Fatal(err)
	}
	held := holdCohortDiff(t, git)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.answerAll(ctx, req, func(int, Answer) {})
	}()
	testwait.Receive(t, "the cohort to hold its object generation", held)
	moved := make(chan struct{})
	go func() {
		defer close(moved)
		r.enterBase(t.Context(), newBase)
	}()
	cancel()
	testwait.Receive(t, "the canceled cohort to return its lease", done)
	testwait.Receive(t, "the waiting base move to finish", moved)
	if r.recordedBase() != newBase {
		t.Fatalf("recorded base = %s, want %s", r.recordedBase(), newBase)
	}
	git.plant(t)
	req.Base = newBase
	var retry Response
	answered(t, h, "/v1/conflicts", req, &retry)
	for _, answer := range retry.Answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("answer after base progress = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortLandingFailureKeepsNamedExactFallbackAndHealthyRetry(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	git.plant(t, plantedAnswer{pattern: "merge-tree\x1f--write-tree\x1f-z\x1f--stdin", stdout: "partial", code: 1})
	var got Response
	answered(t, h, "/v1/conflicts", req, &got)
	for _, answer := range got.Answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("named fallback answer = %+v", answer)
		}
	}
	named := 0
	for _, args := range git.calls(t) {
		args = withoutConfig(args)
		if args[0] == "merge-tree" && !slices.Contains(args, "--stdin") {
			named++
		}
	}
	if named != 20 || len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatalf("fallback: named merges=%d landing flights=%d diff flights=%d", named, len(r.landings.inflight), len(r.changeDiffs.inflight))
	}
	git.plant(t)
	other := newHandler(t.TempDir(), h.origin, 16, false)
	var retry Response
	answered(t, other, "/v1/conflicts", req, &retry)
	for _, answer := range retry.Answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("healthy retry = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortConflictedLandingAndStackUseNamedComparisons(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	root := o.commit(t, "root", map[string]string{"clash": "root\n", "f": "file\n"}, nil)
	base := o.commit(t, "base", map[string]string{"clash": "base\n", "f": "base file\n"}, []string{root})
	clean := o.commit(t, "clean", map[string]string{"clash": "base\n", "f": "base file\n", "own": "own\n"}, []string{base})
	conflicted := o.commit(t, "conflicted", map[string]string{"clash": "head\n", "f": "file\n"}, []string{root})
	directory := o.git(t, "", "rev-parse", base+":f")
	var subtree strings.Builder
	fmt.Fprintf(&subtree, "100644 blob %s\tinside\n", directory)
	tree := o.git(t, subtree.String(), "mktree")
	clash := o.git(t, "root\n", "hash-object", "-w", "--stdin")
	outer := fmt.Sprintf("100644 blob %s\tclash\n040000 tree %s\tf\n", clash, tree)
	fileDirectory := o.git(t, "", "commit-tree", "-p", root, "-m", "file directory", o.git(t, outer, "mktree"))
	o.git(t, "", "update-ref", "refs/fixture/"+fileDirectory, fileDirectory)
	upper := o.commit(t, "upper", map[string]string{"clash": "base\n", "f": "base file\n", "own": "own\n", "upper": "upper\n"}, []string{clean})
	req := Request{Repo: "o/r", Base: base, Questions: []Question{
		{Head: clean, Protected: root},
		{Head: conflicted, Protected: clean},
		{Head: fileDirectory, Protected: clean},
		{Below: clean, Head: upper, Protected: root},
	}}
	changed := newHandler(t.TempDir(), o.url(), 4, false)
	oracle := newHandler(t.TempDir(), o.url(), 4, true)
	var got, want Response
	answered(t, changed, "/v1/conflicts", req, &got)
	answered(t, oracle, "/v1/conflicts", req, &want)
	for i, answer := range got.Answers {
		expected := want.Answers[i]
		if answer.Verdict != expected.Verdict || answer.Error != expected.Error || answer.FileCount != expected.FileCount || !slices.Equal(answer.Files, expected.Files) {
			t.Fatalf("named/stacks question %d: got %+v, oracle %+v", i, answer, expected)
		}
		for _, name := range answer.Files {
			if strings.Contains(name, "~"+base) || strings.Contains(name, "~"+conflicted) || strings.Contains(name, "~"+fileDirectory) {
				t.Fatalf("raw-SHA conflict label escaped named fallback: %q", name)
			}
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestConcurrentCohortRequestsShareTheOrdinaryMemoFlights(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	var work sync.WaitGroup
	start := make(chan struct{})
	for range 2 {
		work.Go(func() {
			<-start
			var got Response
			answered(t, h, "/v1/conflicts", req, &got)
			for _, answer := range got.Answers {
				if answer.Verdict != VerdictClean || answer.Error != "" {
					t.Errorf("concurrent cohort answer = %+v", answer)
				}
			}
		})
	}
	close(start)
	work.Wait()
	if r.landings.misses.Load() != 4 || r.changeDiffs.misses.Load() != 4 || len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatalf("concurrent ownership: landing misses=%d diff misses=%d landing flights=%d diff flights=%d", r.landings.misses.Load(), r.changeDiffs.misses.Load(), len(r.landings.inflight), len(r.changeDiffs.inflight))
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestCohortLandingErrorsReleaseFlightsForHealthyRetry(t *testing.T) {
	git := newStandInGit(t)
	h, r, req := cohortFixture(t, git)
	git.plant(t,
		plantedAnswer{pattern: "merge-tree\x1f--write-tree\x1f-z\x1f--stdin", code: 1},
		plantedAnswer{pattern: "merge-tree\x1f--write-tree\x1f-z\x1f--\x1fchange\x1fpriority", code: 1},
	)
	var failed Response
	answered(t, h, "/v1/conflicts", req, &failed)
	for _, answer := range failed.Answers {
		if answer.Verdict != VerdictError {
			t.Fatalf("failed landing = %+v, want error", answer)
		}
	}
	if len(r.landings.items) != 0 || len(r.landings.inflight) != 0 || len(r.changeDiffs.items) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatal("failed landings kept partial values or unfinished flights")
	}
	git.plant(t)
	var healthy Response
	answered(t, h, "/v1/conflicts", req, &healthy)
	for _, answer := range healthy.Answers {
		if answer.Verdict != VerdictClean || answer.Error != "" {
			t.Fatalf("healthy retry = %+v", answer)
		}
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestPreparationYieldsItsGenerationBetweenCapacitySizedCohorts(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	nextBase := o.commit(t, "next base", map[string]string{"base.txt": "base\n", "next.txt": "next\n"}, []string{base})
	req := Request{Repo: "o/r", Base: base}
	shas := []string{base, nextBase}
	for i := range 64 {
		name := fmt.Sprintf("change-%d.txt", i)
		head := o.commit(t, name, map[string]string{"base.txt": "base\n", name: "change\n"}, []string{base})
		req.Questions = append(req.Questions, Question{Head: head, Protected: base})
		shas = append(shas, head)
	}
	h := newHandler(t.TempDir(), o.url(), 16, false)
	r, err := h.repository(req.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepare(t.Context(), remote{}, shas); err != nil {
		t.Fatal(err)
	}
	r.enterBase(t.Context(), base)
	dir := t.TempDir()
	signal, gate := filepath.Join(dir, "signal"), filepath.Join(dir, "gate")
	for _, path := range []string{signal, gate} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	events, err := os.OpenFile(signal, os.O_RDWR|syscall.O_NONBLOCK, 0)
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
sub= stdin=
for arg do
 [ "$arg" = merge-tree ] && sub=merge-tree
 [ "$arg" = --stdin ] && stdin=yes
done
if [ "$sub/$stdin" = merge-tree/yes ]; then
 input=%s.$$
 count=0
 while IFS= read -r line; do
  printf '%%s\n' "$line" >> "$input"
  count=$((count + 1))
 done
 printf '%%s\n' "$count" > %s
 read -r line < %s || exit 1
 exec %s "$@" < "$input"
fi
exec %s "$@"
`, shellword.Word(filepath.Join(dir, "input")), shellword.Word(signal), shellword.Word(gate), shellword.Word(git.real), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script+".new", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(git.script+".new", git.script); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var work sync.WaitGroup
	defer func() {
		cancel()
		work.Wait()
	}()
	type result struct {
		index  int
		answer Answer
	}
	answers := make(chan result, len(req.Questions))
	work.Go(func() {
		h.answerAll(ctx, req, func(i int, answer Answer) { answers <- result{index: i, answer: answer} })
	})
	reader := bufio.NewReader(events)
	nextCohort := func() {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if count, err := strconv.Atoi(strings.TrimSpace(line)); err != nil || count != 16 {
			t.Fatalf("one preparation lease admitted %q keys, want 16 of the 64 cold keys", strings.TrimSpace(line))
		}
	}
	resume := func() {
		t.Helper()
		if _, err := io.WriteString(release, "continue\n"); err != nil {
			t.Fatal(err)
		}
	}
	nextCohort()
	moved := make(chan struct{})
	work.Go(func() {
		defer close(moved)
		_, changed, err := r.moveBase(base, nextBase)
		if err != nil || !changed {
			t.Errorf("base move between cohorts: changed=%t error=%v", changed, err)
		}
	})
	testwait.Eventually(t, "the base move to queue behind the first cohort's generation", func() bool {
		if r.objects.TryRLock() {
			r.objects.RUnlock()
			return false
		}
		return true
	})
	resume()
	nextCohort()
	testwait.Receive(t, "the waiting base move to finish before the second cohort is released", moved)
	seen := make(map[int]bool)
	for range 16 {
		got := testwait.Receive(t, "the first cohort's answers while the next cohort is held", answers)
		if got.index >= 16 || seen[got.index] || got.answer.Verdict != VerdictClean || got.answer.Error != "" {
			t.Fatalf("ready prefix answer = %+v", got)
		}
		seen[got.index] = true
	}
	resume()
	for range 2 {
		nextCohort()
		resume()
	}
	work.Wait()
	for range 48 {
		got := testwait.Receive(t, "each remaining original question's answer", answers)
		if seen[got.index] || got.answer.Question != req.Questions[got.index] || got.answer.Verdict != VerdictClean || got.answer.Error != "" {
			t.Fatalf("remaining answer = %+v", got)
		}
		seen[got.index] = true
	}
	if len(seen) != 64 || len(h.slots) != 0 || len(r.landings.inflight) != 0 || len(r.changeDiffs.inflight) != 0 {
		t.Fatalf("completed request: answers=%d slots=%d landing flights=%d diff flights=%d", len(seen), len(h.slots), len(r.landings.inflight), len(r.changeDiffs.inflight))
	}
}
