//go:build testhooks

package conflicts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

//nolint:paralleltest // it sets the package variable remergePause (conflicts.PauseRemerge).
func TestADeadlineAnswersARemergeStillRunningWithAnError(t *testing.T) {
	start := time.Now()
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	base := o.SHA("main")
	pairs := deadlinePairs(t, o)
	want := forwardWithNoDeadline(t, o, base, pairs)
	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, len(pairs))
	h := conflicts.NewHandlerOn(t.TempDir(), o.URL(), len(pairs), fake, observePuts(puts))
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pairs[0], {From: pairs[1].To, To: pairs[1].To}, pairs[2]})
	reached, release := conflicts.PauseRemerge(t, pairs[1].To)
	t.Cleanup(func() {
		release()
		server.Close()
		conflicts.WaitDeadlineWork(h)
	})
	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, pairs, deadline)
	testwait.Receive(t, "the re-merge of "+pairs[1].To+" to reach its hold", reached)
	counted := make(map[int]bool)
	for range 2 {
		put := testwait.Receive(t, "the answers of the pairs the test holds nothing of to count", puts)
		counted[put.k] = put.kept
	}
	if !counted[0] || !counted[2] {
		t.Fatalf("the answers put, by pair, and whether each counted, before the worker's clock reached the moment to answer by: %v, want those of pairs 0 and 2, each counted", counted)
	}
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != len(pairs) {
		t.Fatalf("%d answers for %d pairs", len(got.res.Answers), len(pairs))
	}
	requireLateAnswer(t, got.res.Answers[1], pairs[1], deadline)
	if kept := []conflicts.ForwardMergeAnswer{got.res.Answers[0], got.res.Answers[2]}; !answersEqual(kept, []conflicts.ForwardMergeAnswer{want[0], want[2]}) {
		t.Fatalf("the answers of the pairs held nothing of:\n  got:  %+v\n  want: %+v", kept, []conflicts.ForwardMergeAnswer{want[0], want[2]})
	}
	release()
	if put := testwait.Receive(t, "the held pair's answer, once its re-merge was let go", puts); put.k != 1 || put.kept {
		t.Fatalf("pair %d's answer, put once the held re-merge was let go, counted: %t; want pair 1's, not counted, since the pair work's context had ended", put.k, put.kept)
	}
	again := forwardAnswered(t, client, base, pairs[1:2])
	select {
	case <-reached:
	default:
		t.Fatal("the next request for the held pair re-merged nothing: the stopped re-merge kept a verdict")
	}
	if !answersEqual(again, want[1:2]) {
		t.Fatalf("the held pair's answer once let go: %+v, want %+v", again, want[1:2])
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

func TestADeadlineAnswersAPairBehindTheFetchLock(t *testing.T) {
	t.Parallel()
	start := time.Now()
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	base := o.SHA("main")
	fake := clocktest.New(workerArrival)
	h := conflicts.NewHandlerOn(t.TempDir(), o.URL(), 1, fake, nil)
	t.Cleanup(func() { conflicts.WaitDeadlineWork(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{{From: base, To: base}})
	fetches := func() int64 {
		st, _ := conflicts.Stats(h, "o/r")
		return st.Git["fetch"].Calls
	}
	fetched := fetches()
	release := conflicts.HoldFetch(t, h, "o/r")
	pair := conflicts.ForwardMergePair{From: base, To: o.SHA("m_far")}
	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, []conflicts.ForwardMergePair{pair}, deadline)
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != 1 {
		t.Fatalf("%d answers for 1 pair", len(got.res.Answers))
	}
	requireLateAnswer(t, got.res.Answers[0], pair, deadline)
	release()
	testwait.Returns(t, "the pair's work, let go of the fetch lock, to end", func() { conflicts.WaitDeadlineWork(h) })
	if n := fetches() - fetched; n != 0 {
		t.Fatalf("the pair's work ran %d fetches once the lock was let go, want none: its context had ended", n)
	}
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pair})
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestAGitWhoseChildHoldsItsOutputReturnsWithinItsWaitDelay: git merge-tree's lazy fetch starts an
// upload-pack that leaves git's process group, which GitCommand.Run kills whole, as a daemon would,
// and holds git's output, so git returns once its wait for that output runs out.
//
//nolint:paralleltest // it sets the package variable gitWaitDelay, and it bounds on the wall clock the span from the move to git merge-tree's return, against that wait.
func TestAGitWhoseChildHoldsItsOutputReturnsWithinItsWaitDelay(t *testing.T) {
	start := time.Now()
	const gitWaitDelay = 100 * time.Millisecond
	conflicts.SetGitWaitDelay(t, gitWaitDelay)
	o := mergewindowtest.NewOrigin(t)
	fixture := time.Since(start)
	work := o.Clone(t)
	main := o.SHA("main")
	from := o.Commit(t, work, main, "edit s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 from"})})
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	o.Git(t, work, "checkout", "--quiet", "--detach", from)
	o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
	to := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, to)
	pair := conflicts.ForwardMergePair{From: from, To: to}

	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, 1)
	gitDir := t.TempDir()
	h := conflicts.NewHandlerOn(gitDir, o.URL(), 1, fake, observePuts(puts))
	server := httptest.NewServer(h)
	t.Cleanup(func() {
		server.Close()
		conflicts.WaitDeadlineWork(h)
		conflicts.WaitMaintenance(h)
	})
	client := conflicts.NewClient(server.URL, server.Client())
	forwardAnswered(t, client, base, []conflicts.ForwardMergePair{{From: to, To: to}})

	dir := t.TempDir()
	ended, fifo := filepath.Join(dir, "ended"), filepath.Join(dir, "go-ahead")
	signals := filepath.Join(dir, "signals")
	if err := syscall.Mkfifo(signals, 0o600); err != nil {
		t.Fatal(err)
	}
	events, err := os.OpenFile(signals, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if deadline, ok := testwait.GiveUpAt(t); ok {
		if err := events.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	awaitSignal := func(want byte, what string) {
		t.Helper()
		var got [1]byte
		if _, err := io.ReadFull(events, got[:]); err != nil || got[0] != want {
			t.Fatalf("%s: got signal %q, %v; want %q", what, got[0], err, want)
		}
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	hold, err := os.OpenFile(fifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	letGo := sync.OnceFunc(func() { _ = hold.Close() })
	t.Cleanup(letGo)
	stub := filepath.Join(dir, "upload-pack")
	script := fmt.Sprintf("#!/bin/sh\nif [ -z \"$STUB_LEFT_GROUP\" ]; then STUB_LEFT_GROUP=1 && export STUB_LEFT_GROUP && exec setsid \"$0\" \"$@\"; fi\n"+
		"printf S > %s\nread -r line < %s\n: > %s\nprintf E > %s\nexit 1\n",
		shellword.Word(signals), shellword.Word(fifo), shellword.Word(ended), shellword.Word(signals))
	if err := testexec.WriteFile(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(gitDir, "o", "r")
	o.Git(t, clone, "config", "remote.origin.uploadpack", shellword.Word(stub))
	mergeTrees := func() int64 {
		st, _ := conflicts.Stats(h, "o/r")
		return st.Git["merge-tree"].Calls
	}
	before := mergeTrees()

	deadline := workerArrival.Add(deadlineAhead)
	called := forwardWithDeadline(t, client, base, []conflicts.ForwardMergePair{pair}, deadline)
	awaitSignal('S', "the re-merge's lazy fetch to start its upload-pack, which holds git merge-tree's output")
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the pair work's deadline, the request's less the margin", respondBy)
	meter := testwait.StartStallMeter(t)
	moved := time.Now()
	fake.Set(respondBy)
	if put := testwait.Receive(t, "the held pair's answer, once git merge-tree returned", puts); put.k != 0 || put.kept {
		t.Fatalf("pair %d's answer, put once git merge-tree returned, counted: %t; want pair 0's, not counted, since the move had ended the pair work's context", put.k, put.kept)
	}
	took := testwait.OnTimeWithin(t, meter, "git merge-tree, once the move ended its context", moved, gitWaitDelay, 20*time.Millisecond)
	if took < gitWaitDelay {
		t.Fatalf("git merge-tree returned %s after the move ended its context, before its %s wait for its output ran out: its wait is shorter than its bound, or nothing held that output", took, gitWaitDelay)
	}
	if _, err := os.Stat(ended); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stub had ended before git merge-tree returned (%v): this test held no output", err)
	}
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", called)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != 1 {
		t.Fatalf("%d answers for 1 pair", len(got.res.Answers))
	}
	requireLateAnswer(t, got.res.Answers[0], pair, deadline)
	letGo()
	awaitSignal('E', "the stub, let go, to end")
	o.Git(t, clone, "config", "--unset", "remote.origin.uploadpack")
	again := forwardAnswered(t, client, base, []conflicts.ForwardMergePair{pair})
	if a := again[0]; !a.ForwardMergeOnly || len(a.ConflictMerges) != 0 {
		t.Fatalf("the pair once the stub is gone: %+v, want one that only merges the base, with no conflict merges", a)
	}
	if n := mergeTrees() - before; n != 2 {
		t.Fatalf("git merge-tree ran %d times, want 2: the stopped re-merge and the next request's, since the stopped one kept no verdict", n)
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

//nolint:paralleltest // it sets the package variable remergePause (conflicts.PauseRemerge).
func TestAForwardMergeRequestWithNoDeadlineWaitsForEveryPair(t *testing.T) {
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	pairs := deadlinePairs(t, o)
	want := forwardWithNoDeadline(t, o, base, pairs)
	for _, row := range []struct {
		name     string
		deadline time.Time
	}{
		{name: "with no deadline"},
		{name: "with a deadline already past", deadline: time.Now().Add(-time.Hour)},
	} {
		t.Run(row.name, func(t *testing.T) {
			reached, release := conflicts.PauseRemerge(t, pairs[1].To)
			server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), len(pairs)))
			t.Cleanup(func() {
				release()
				server.Close()
			})
			body, err := json.Marshal(conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs, Deadline: row.deadline})
			if err != nil {
				t.Fatal(err)
			}
			if carries := bytes.Contains(body, []byte(`"deadline"`)); carries == row.deadline.IsZero() {
				t.Fatalf("the request %s carries a deadline: %v, want %v", body, carries, !row.deadline.IsZero())
			}
			type response struct {
				answers []conflicts.ForwardMergeAnswer
				err     error
			}
			responded := make(chan response, 1)
			go func() {
				res, err := server.Client().Post(server.URL+"/v1/forward-merges", "application/json", bytes.NewReader(body))
				if err != nil {
					responded <- response{err: err}
					return
				}
				defer res.Body.Close()
				if res.StatusCode != http.StatusOK {
					responded <- response{err: fmt.Errorf("the worker answered %s", res.Status)}
					return
				}
				var got conflicts.ForwardMergeResponse
				err = json.NewDecoder(res.Body).Decode(&got)
				responded <- response{answers: got.Answers, err: err}
			}()
			testwait.Receive(t, "the re-merge of "+pairs[1].To+" to reach its hold", reached)
			release()
			got := testwait.Receive(t, "the response", responded)
			if got.err != nil {
				t.Fatal(got.err)
			}
			if !answersEqual(got.answers, want) {
				t.Fatalf("answers:\n  got:  %+v\n  want: %+v", got.answers, want)
			}
		})
	}
}

//nolint:paralleltest // it sets the package variable maintainEvery and the repack pause.
func TestAPassInItsRepackHoldsNoQuestionOff(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	changed := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	reached, release := conflicts.PauseRepack(t)
	askBoth := func(qs ...conflicts.Question) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		req := conflicts.Request{Repo: "o/r", Base: base, Questions: qs}
		got, err := changedClient.Conflicts(ctx, req)
		if err != nil {
			t.Fatalf("the changed handler: %v", err)
		}
		want, err := unchangedClient.Conflicts(ctx, req)
		if err != nil {
			t.Fatalf("the unchanged handler: %v", err)
		}
		if !answersEqual(got.Answers, want.Answers) {
			t.Fatalf("answers:\n  changed:   %+v\n  unchanged: %+v", got.Answers, want.Answers)
		}
	}

	askBoth(conflicts.Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}, conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")})
	fetchSmallPacks(t, o, changedClient, base, 2)
	if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("the forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	testwait.Receive(t, "a maintenance pass to reach its repack", reached)
	stopped := time.Now()

	askBoth(conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")}, conflicts.Question{Head: o.SHA("m_apart"), Protected: o.SHA("p12")})
	if st, _ := conflicts.Stats(changed, "o/r"); len(st.Maintenance) != 0 {
		t.Fatalf("Stats lists %+v before the stopped pass ends", st.Maintenance)
	}
	testwait.Span(t, time.Second-time.Since(stopped), "the stop's length is what the pass must count in the time it ran and not in the time it held")
	blocked := time.Since(stopped)
	release()
	conflicts.WaitMaintenance(changed)

	st, ok := conflicts.Stats(changed, "o/r")
	if !ok {
		t.Fatal("Stats has no o/r")
	}
	if len(st.Maintenance) != 1 {
		t.Fatalf("Stats lists %d passes, want 1: %+v", len(st.Maintenance), st.Maintenance)
	}
	p := st.Maintenance[0]
	if p.Error != "" || p.Started.After(stopped) {
		t.Fatalf("pass %+v, want one without error that started before it stopped at %s", p, stopped)
	}
	if p.HeldSeconds > p.TotalSeconds {
		t.Fatalf("pass held the questions off %gs of the %gs it ran", p.HeldSeconds, p.TotalSeconds)
	}
	if p.TotalSeconds < p.HeldSeconds+blocked.Seconds() || p.HeldSeconds >= blocked.Seconds() {
		t.Fatalf("pass held %gs and ran %gs, want the %gs stop in the time it ran and not in the time it held", p.HeldSeconds, p.TotalSeconds, blocked.Seconds())
	}
	if c := st.Git["pack-objects"]; c.Calls != 1 || c.Seconds <= 0 {
		t.Fatalf("git pack-objects stats %+v, want the pass's one roll-up", c)
	}
	if c := st.Git["fetch"]; c.Calls < 2 || c.Seconds <= 0 {
		t.Fatalf("git fetch stats %+v, want the two requests' fetches", c)
	}
}

//nolint:paralleltest // it sets the package variables maintainEvery and repackPause.
func TestMaintenanceReplacesOldPacksAndKeepsConcurrentFetchPacks(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	gitDir := t.TempDir()
	changed := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	reached, releaseRepack := conflicts.PauseRepack(t)

	objectsDir := filepath.Join(gitDir, "o", "r", "objects")
	packDir := filepath.Join(objectsDir, "pack")
	store := filepath.Join(gitDir, "o", "r", "comparison-objects")

	ask := func(client *conflicts.Client, qs ...conflicts.Question) []conflicts.Answer {
		t.Helper()
		r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: qs})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range r.Answers {
			if a.Verdict == conflicts.VerdictError {
				t.Fatalf("question failed: %+v", a)
			}
		}
		return r.Answers
	}

	q1 := conflicts.Question{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")}
	q2 := conflicts.Question{Head: o.SHA("m_moved"), Protected: o.SHA("p12")}
	q3 := conflicts.Question{Head: o.SHA("m_samename"), Protected: o.SHA("p17")}
	q4 := conflicts.Question{Head: o.SHA("m_apart"), Protected: o.SHA("p12")}
	allQuestions := []conflicts.Question{q1, q2, q3, q4}

	ask(changedClient, q1)
	ask(changedClient, q2)
	fetchSmallPacks(t, o, changedClient, base, 2)
	oldPacks := clonePacks(t, packDir)
	checkPromisors(t, packDir, oldPacks)
	rolled := rolledPacks(oldPacks)
	if len(rolled) < 2 {
		t.Fatalf("the %d packs the fetches before maintenance left roll %d, so this test cannot see a pass roll them", len(oldPacks), len(rolled))
	}

	if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo:  "o/r",
		Base:  base,
		Pairs: []conflicts.ForwardMergePair{{From: base, To: base}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	testwait.Receive(t, "maintenance pass reaching its repack", reached)

	ask(changedClient, q3, q4)
	added := addedPacks(clonePacks(t, packDir), oldPacks)
	if len(added) == 0 {
		t.Fatal("fetch while paused before the roll-up added no new pack")
	}
	loose := looseObjects(t, store)
	if len(loose) == 0 {
		t.Fatal("the comparisons left no loose object in the comparison store, so this test cannot see the pass keep them")
	}

	releaseRepack()
	conflicts.WaitMaintenance(changed)

	st, ok := conflicts.Stats(changed, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
	if got := looseObjects(t, store); !slices.Equal(got, loose) {
		t.Fatalf("%d loose objects in the comparison store after the maintenance pass, want the %d before it: a pass within the budget deletes none", len(got), len(loose))
	}

	afterPacks := clonePacks(t, packDir)
	checkPromisors(t, packDir, afterPacks)
	checkRemoved(t, packDir, rolled)
	for stem, old := range oldPacks {
		if p, ok := afterPacks[stem]; !rolled[stem] && (!ok || !os.SameFile(p.info, old.info)) {
			t.Fatalf("old pack %s the pass did not roll after the pass: present %v, want the same file", stem, ok)
		}
	}
	for _, stem := range added {
		if _, ok := afterPacks[stem]; !ok {
			t.Fatalf("pack %s added by fetch during the pass was removed", stem)
		}
	}
	var newPacks []string
	for _, stem := range addedPacks(afterPacks, oldPacks) {
		if !slices.Contains(added, stem) {
			newPacks = append(newPacks, stem)
		}
	}
	if len(newPacks) != 1 {
		t.Fatalf("the pass wrote packs %v, want one; fetched during the pass: %v", newPacks, added)
	}
	checkRollUp(t, afterPacks[newPacks[0]], oldPacks, rolled)

	want := ask(unchangedClient, allQuestions...)
	o.MoveAway(t)
	fresh := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(fresh) })
	freshServer := httptest.NewServer(fresh)
	t.Cleanup(freshServer.Close)
	freshClient := conflicts.NewClient(freshServer.URL, freshServer.Client())
	got := ask(freshClient, allQuestions...)
	if !answersEqual(got, want) {
		t.Fatalf("answers from maintained clone alone:\n  got:  %+v\n  want: %+v", got, want)
	}
}

func observePuts(puts chan<- pairPut) func(k int, kept bool) {
	return func(k int, kept bool) {
		select {
		case puts <- pairPut{k, kept}:
		default:
		}
	}
}

//nolint:paralleltest // it sets the package variables maintainEvery and baseMovePause.
func TestARequestThatLosesABaseMoveStillRecordsItsBase(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base1 := o.SHA("main")
	base2 := o.Commit(t, work, base1, "base2 adds a file", map[string]string{"base2.txt": "base2\n"})
	base3 := o.Commit(t, work, base2, "base3 adds a file", map[string]string{"base3.txt": "base3\n"})
	reached, release := conflicts.PauseBaseMove(t, base3)

	changed := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	compare := func(base string, got []conflicts.Answer, qs []conflicts.Question) {
		t.Helper()
		if want := askAll(t, unchangedClient, base, qs...); !answersEqual(got, want) {
			t.Fatalf("answers at %s:\n  changed:   %+v\n  unchanged: %+v", base, got, want)
		}
	}
	recorded := func() string {
		t.Helper()
		return conflicts.RecordedBase(t, changed, "o/r")
	}

	first := baseHeads(o, o.SHA("p12"))
	compare(base1, askAll(t, changedClient, base1, first...), first)
	if got := recorded(); got != base1 {
		t.Fatalf("the recorded base after a request at base1 is %s, want base1 %s", got, base1)
	}

	type answered struct {
		res conflicts.Response
		err error
	}
	done := make(chan answered, 1)
	go func() {
		res, err := changedClient.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base3, Questions: first})
		done <- answered{res, err}
	}()
	testwait.Receive(t, "the request at base3 stopping just before it moves the base from base1", reached)
	conflicts.EnterBase(t.Context(), t, changed, "o/r", base2)
	if got := recorded(); got != base2 {
		t.Fatalf("the recorded base after enterBase at base2 is %s, want base2 %s", got, base2)
	}
	release()
	got := testwait.Receive(t, "the request at base3 answering", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	compare(base3, got.res.Answers, first)
	if got := recorded(); got != base3 {
		t.Errorf("the recorded base after the request at base3 is %s, want base3 %s", got, base3)
	}

	again := baseHeads(o, o.SHA("p17"))
	compare(base3, askAll(t, changedClient, base3, again...), again)
	if got := conflicts.LandingMisses(changed); got != 2*baseLandings {
		t.Errorf("LandingMisses = %d after a request at base1 and two at base3, want %d: one per distinct landing", got, 2*baseLandings)
	}
}

var workerArrival = time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)

const deadlineAhead = time.Minute

func fetchSmallPacks(t *testing.T, o *mergewindowtest.Origin, client *conflicts.Client, base string, n int) {
	t.Helper()
	work := o.Clone(t)
	for i := range n {
		sha := o.Commit(t, work, base, fmt.Sprintf("small pack %d", i), map[string]string{fmt.Sprintf("small/%d.txt", i): fmt.Sprintf("small %d\n", i)})
		f, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}})
		if err != nil {
			t.Fatal(err)
		}
		if f.Answers[0].Error != "" {
			t.Fatalf("the forward-merge answer that fetches small pack %d: %+v", i, f.Answers[0])
		}
	}
}

func deadlinePairs(t *testing.T, o *mergewindowtest.Origin) []conflicts.ForwardMergePair {
	t.Helper()
	work := o.Clone(t)
	return []conflicts.ForwardMergePair{
		{From: o.Git(t, work, "rev-parse", o.SHA("m_new")+"^2"), To: o.SHA("m_new")},
		{From: o.SHA("main"), To: o.SHA("m_conflict")},
		{From: o.SHA("main"), To: o.SHA("m_far")},
	}
}

func forwardWithNoDeadline(t *testing.T, o *mergewindowtest.Origin, base string, pairs []conflicts.ForwardMergePair) []conflicts.ForwardMergeAnswer {
	t.Helper()
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), len(pairs)))
	defer server.Close()
	return forwardAnswered(t, conflicts.NewClient(server.URL, server.Client()), base, pairs)
}

func forwardAnswered(t *testing.T, client *conflicts.Client, base string, pairs []conflicts.ForwardMergePair) []conflicts.ForwardMergeAnswer {
	t.Helper()
	r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range r.Answers {
		if a.Error != "" || a.ConflictMerges == nil {
			t.Fatalf("answer %+v, want one with no error", a)
		}
	}
	return r.Answers
}

func forwardWithDeadline(t *testing.T, client *conflicts.Client, base string, pairs []conflicts.ForwardMergePair, deadline time.Time) <-chan forwardCall {
	ctx := t.Context()
	called := make(chan forwardCall, 1)
	go func() {
		res, err := client.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs, Deadline: deadline})
		called <- forwardCall{res, err}
	}()
	return called
}

type pairPut struct {
	k    int
	kept bool
}
