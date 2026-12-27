package conflicts_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAStalledLazyFetchFailsWithinTheStallBound: two questions about one head, whose landing on the
// base merges the contents of s.txt and so starts a lazy fetch of the head's s.txt, which the origin
// holds and answers nothing to (mergewindowtest.StallingOrigin), as GitHub answered the merge
// window's four requests at a new base on 2026-12-22. The worker, whose stall bound is one second
// (conflicts.SetStallBound), answers both within a few seconds, each with an error: the fetch gave
// up, the landing's flight let both questions go, and neither error is kept. Once the origin serves
// the blob, the same questions land the head again and are answered clean. With no stall bound the
// request waits on the held fetch for as long as its caller does.
func TestAStalledLazyFetchFailsWithinTheStallBound(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	head := o.Commit(t, work, main, "edit s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 head"})})
	first := o.Commit(t, work, main, "add a", map[string]string{"a.txt": "a\n"})
	second := o.Commit(t, work, main, "add b", map[string]string{"b.txt": "b\n"})
	origin := o.ServeStalling(t)
	origin.Stall(o.Git(t, work, "rev-parse", head+":s.txt"))
	h := conflicts.NewHandler(t.TempDir(), origin.URL, 2)
	if err := conflicts.SetStallBound(h, time.Second); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	req := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: first}, {Head: head, Protected: second}}}

	const bound = 20 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	started := time.Now()
	res, err := client.Conflicts(ctx, req)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("the request whose landing's lazy fetch the origin holds: %v after %v, want its answers within %v", err, took, bound)
	}
	if origin.Held() == 0 {
		t.Fatal("the origin held no fetch: the questions started no lazy fetch of the head's s.txt")
	}
	for k, a := range res.Answers {
		if a.Verdict != conflicts.VerdictError {
			t.Fatalf("answer %d, whose landing's fetch the origin held: %+v, want an error", k, a)
		}
	}
	origin.Release()
	again, err := client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	for k, a := range again.Answers {
		if a.Verdict != conflicts.VerdictClean {
			t.Fatalf("answer %d once the origin serves the blob: %+v, want clean: the error or the landing's flight was kept", k, a)
		}
	}
}

// TestAComparisonRequestAnswersByItsDeadline: a comparison request of three questions, the second of
// whose step-2 merge of the base with its protected head starts a lazy fetch the origin holds, is
// answered once the worker's clock, a clocktest.Fake, reaches the request's deadline less the
// margin, before the deadline itself. The test moves the fake there only once the other two
// questions' answers have counted and the origin holds the fetch. Those two have the answers a
// request with no deadline gets, and the held question has an error answer that names the
// deadline, which the worker keeps no answer for: once the origin serves the blob, the next request
// asks git again and gets its answer. With no deadline the request waits on the held fetch, and
// answers none of the three.
func TestAComparisonRequestAnswersByItsDeadline(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	apart := o.Commit(t, work, main, "add p", map[string]string{"p.txt": "p\n"})
	edits := o.Commit(t, work, main, "edit s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 protected"})})
	questions := []conflicts.Question{
		{Head: o.Commit(t, work, main, "add x0", map[string]string{"x0.txt": "x0\n"}), Protected: apart},
		{Head: o.Commit(t, work, main, "add x1", map[string]string{"x1.txt": "x1\n"}), Protected: edits},
		{Head: o.Commit(t, work, main, "add x2", map[string]string{"x2.txt": "x2\n"}), Protected: apart},
	}
	origin := o.ServeStalling(t)
	origin.Stall(o.Git(t, work, "rev-parse", edits+":s.txt"))
	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, len(questions))
	h := conflicts.NewHandlerOn(t.TempDir(), origin.URL, len(questions), fake, observePuts(puts))
	if err := conflicts.SetStallBound(h, time.Hour); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(func() {
		origin.Release()
		server.Close()
		conflicts.WaitDeadlineWork(h)
	})
	client := conflicts.NewClient(server.URL, server.Client())

	deadline := workerArrival.Add(deadlineAhead)
	type called struct {
		res conflicts.Response
		err error
	}
	answered := make(chan called, 1)
	go func() {
		res, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: questions, Deadline: deadline})
		answered <- called{res, err}
	}()
	counted := map[int]bool{}
	for range 2 {
		put := testwait.Receive(t, "the answers of the questions the origin holds nothing of to count", puts)
		counted[put.k] = put.kept
	}
	if !counted[0] || !counted[2] {
		t.Fatalf("the answers put, by question, and whether each counted, before the worker's clock reached the moment to answer by: %v, want those of questions 0 and 2, each counted", counted)
	}
	testwait.Until(t, "the origin to hold the second question's fetch", func() (string, bool) {
		return "no held fetch", origin.Held() > 0
	})
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", answered)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if len(got.res.Answers) != len(questions) {
		t.Fatalf("%d answers for %d questions", len(got.res.Answers), len(questions))
	}
	for _, k := range []int{0, 2} {
		if a := got.res.Answers[k]; a.Verdict != conflicts.VerdictClean || a.Question != questions[k] {
			t.Fatalf("answer %d, of a question the origin holds nothing of: %+v, want clean", k, a)
		}
	}
	late := got.res.Answers[1]
	if late.Verdict != conflicts.VerdictError || late.Question != questions[1] ||
		!strings.Contains(late.Error, "had not answered this question by") || !strings.Contains(late.Error, deadline.Format(time.RFC3339Nano)) {
		t.Fatalf("answer 1, whose fetch the origin held past the deadline: %+v, want an error naming the deadline %s", late, deadline.Format(time.RFC3339Nano))
	}
	origin.Release()
	again, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: questions[1:2]})
	if err != nil {
		t.Fatal(err)
	}
	if a := again.Answers[0]; a.Verdict != conflicts.VerdictClean {
		t.Fatalf("the held question once the origin serves the blob: %+v, want clean: the worker kept the deadline's error", a)
	}
}

// TestADeadlineKeepsEachAnswerItsSubBatchFinished: with one comparison slot, a request's two
// questions are one sub-batch. The first needs no file contents and is answered at once; the second's
// step-2 merge starts a lazy fetch the origin holds. Once the first answer has counted, the test
// moves the worker's clock, a clocktest.Fake, to the request's deadline less the margin: the
// response has the first question's clean answer, finished before the deadline though its
// sub-batch was not, and an error that names the deadline for the second.
func TestADeadlineKeepsEachAnswerItsSubBatchFinished(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	apart := o.Commit(t, work, main, "add p", map[string]string{"p.txt": "p\n"})
	edits := o.Commit(t, work, main, "edit s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 protected"})})
	questions := []conflicts.Question{
		{Head: o.Commit(t, work, main, "add x0", map[string]string{"x0.txt": "x0\n"}), Protected: apart},
		{Head: o.Commit(t, work, main, "add x1", map[string]string{"x1.txt": "x1\n"}), Protected: edits},
	}
	origin := o.ServeStalling(t)
	origin.Stall(o.Git(t, work, "rev-parse", edits+":s.txt"))
	fake := clocktest.New(workerArrival)
	puts := make(chan pairPut, len(questions))
	h := conflicts.NewHandlerOn(t.TempDir(), origin.URL, 1, fake, observePuts(puts))
	if err := conflicts.SetStallBound(h, time.Hour); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(func() {
		origin.Release()
		server.Close()
		conflicts.WaitDeadlineWork(h)
	})
	client := conflicts.NewClient(server.URL, server.Client())

	deadline := workerArrival.Add(deadlineAhead)
	type called struct {
		res conflicts.Response
		err error
	}
	answered := make(chan called, 1)
	go func() {
		res, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: questions, Deadline: deadline})
		answered <- called{res, err}
	}()
	testwait.Until(t, "the origin to hold the second question's fetch", func() (string, bool) {
		return "no held fetch", origin.Held() > 0
	})
	select {
	case put := <-puts:
		if put.k != 0 || !put.kept {
			t.Fatalf("the answer put while the second question's fetch is held: question %d, counted %t; want the first's, counted", put.k, put.kept)
		}
	case <-time.After(10 * time.Second):
		t.Log("the first question's answer had not counted 10 s after the origin held the second's fetch")
	}
	respondBy := deadline.Add(-conflicts.DeadlineMargin)
	fake.AwaitArmedAt(t, "the work's deadline, the request's less the margin", respondBy)
	fake.Set(respondBy)
	got := testwait.Receive(t, "the response, once the worker's clock reached the moment to answer by", answered)
	if got.err != nil {
		t.Fatalf("the request with a deadline: %v", got.err)
	}
	if a := got.res.Answers[0]; a.Verdict != conflicts.VerdictClean {
		t.Fatalf("the first question, answered before the deadline in a sub-batch the deadline cut: %+v, want clean", a)
	}
	if a := got.res.Answers[1]; a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, deadline.Format(time.RFC3339Nano)) {
		t.Fatalf("the second question, whose fetch the origin held past the deadline: %+v, want an error naming the deadline", a)
	}
}

// TestAMergeThatStalledOnceIsMergedAgain is the incident's shape at one worker: three subjects ask
// about one protected head, as every subject asks about a member of a group in flight, so their
// questions share one step-2 merge of the base with that head, whose lazy fetch of the head's s.txt
// the origin holds the first time and serves after. With a one-second stall bound the held fetch
// gives up, and the merge's flight runs once more, for the question that ran it and for each that
// waited on it, inside the request's deadline: every question is answered clean.
func TestAMergeThatStalledOnceIsMergedAgain(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	flying := o.Commit(t, work, main, "edit s5", map[string]string{"s.txt": bodyLines("s", map[int]string{5: "s5 in flight"})})
	var questions []conflicts.Question
	for _, name := range []string{"x0", "x1", "x2"} {
		questions = append(questions, conflicts.Question{Head: o.Commit(t, work, main, "add "+name, map[string]string{name + ".txt": name + "\n"}), Protected: flying})
	}
	origin := o.ServeStalling(t)
	origin.StallOnce(o.Git(t, work, "rev-parse", flying+":s.txt"))
	h := conflicts.NewHandler(t.TempDir(), origin.URL, len(questions))
	if err := conflicts.SetStallBound(h, time.Second); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	res, err := client.Conflicts(ctx, conflicts.Request{Repo: "o/r", Base: base, Questions: questions})
	if err != nil {
		t.Fatal(err)
	}
	if origin.Held() != 1 {
		t.Fatalf("the origin held %d fetches, want the one of the shared merge", origin.Held())
	}
	for k, a := range res.Answers {
		if a.Verdict != conflicts.VerdictClean {
			t.Fatalf("answer %d, of a question that shares the merge whose fetch stalled once: %+v, want clean", k, a)
		}
	}
}

func TestACancelledLandingBatchKeepsNoPartialResults(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "base edits s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	first := o.Commit(t, work, main, "add first", map[string]string{"first.txt": "first\n"})
	held := o.Commit(t, work, main, "head edits s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 head"})})
	last := o.Commit(t, work, main, "add last", map[string]string{"last.txt": "last\n"})
	protected := o.Commit(t, work, main, "add protected", map[string]string{"protected.txt": "protected\n"})
	origin := o.ServeStalling(t)
	holding := origin.HoldOnce(o.Git(t, work, "rev-parse", held+":s.txt"), nil)
	h := conflicts.NewHandler(t.TempDir(), origin.URL, 2)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	heads := []string{first, held, last}
	pairs := []conflicts.ForwardMergePair{{From: base, To: base}, {From: protected, To: protected}}
	req := conflicts.Request{Repo: "o/r", Base: base}
	for _, head := range heads {
		pairs = append(pairs, conflicts.ForwardMergePair{From: head, To: head})
		req.Questions = append(req.Questions, conflicts.Question{Head: head, Protected: protected})
	}
	fetched, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range fetched.Answers {
		if a.Error != "" {
			t.Fatalf("the request that fetches the commits: %+v", a)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	land := conflicts.LandingBatchWork(ctx, t, h, req)
	done := make(chan struct{})
	go func() {
		defer close(done)
		land()
	}()
	testwait.Receive(t, "the landing batch's lazy fetch to reach the origin", holding)
	cancel()
	origin.Release()
	testwait.Receive(t, "the cancelled landing batch to end", done)
	for _, head := range heads {
		if conflicts.LandingKept(t, h, "o/r", base, head) {
			t.Fatalf("the cancelled batch kept a landing for %s", head)
		}
	}
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	unchanged := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	got, err := client.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	want, err := unchanged.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !answersEqual(got.Answers, want.Answers) {
		t.Fatalf("answers after cancellation:\n  got:  %+v\n  want: %+v", got.Answers, want.Answers)
	}
}
