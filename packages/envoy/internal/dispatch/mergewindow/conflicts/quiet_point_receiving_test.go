package conflicts_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAHeldLandingBatchLetsANewerBaseAndAnOlderBaseQuestionAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(b *heldLandingBatch)
	}{
		{"its fetch fails", func(b *heldLandingBatch) { b.origin.Release() }},
		{"it is cancelled", func(b *heldLandingBatch) {
			b.cancel()
			b.origin.Release()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := holdReceivingLandingBatch(t)
			bound := testwait.Context(t)

			b.ask(bound, t, b.newer, conflicts.Question{Head: b.first, Protected: b.protected}, conflicts.Question{Head: b.second, Protected: b.protected})
			if got := conflicts.RecordedBase(t, b.h, "o/r"); got != b.newer {
				t.Fatalf("the recorded base after the request at the newer base is %s, want %s", got, b.newer)
			}
			b.ask(bound, t, b.base, conflicts.Question{Head: b.first, Protected: b.other})
			if got := conflicts.RecordedBase(t, b.h, "o/r"); got != b.newer {
				t.Fatalf("the recorded base after a question at the older base is %s, want the newer base %s kept", got, b.newer)
			}
			if left := b.oldLooseLeft(t); len(left) != len(b.oldLoose) {
				t.Fatalf("%d of the old base's %d loose objects left the comparison store while a landing batch still read it", len(b.oldLoose)-len(left), len(b.oldLoose))
			}

			tc.end(b)
			testwait.Receive(t, "the held landing batch to end", b.done)
			b.requireSwept(t)
			b.ask(bound, t, b.base, b.held...)
			b.ask(bound, t, b.newer, conflicts.Question{Head: b.first, Protected: b.rival}, conflicts.Question{Head: b.second, Protected: b.other})
		})
	}
}

func TestTheLastLandingBatchReaderSweepsWhileTheFetchLockIsHeld(t *testing.T) {
	t.Parallel()
	b := holdReceivingLandingBatch(t)
	bound := testwait.Context(t)

	testwait.Returns(t, "the newer base to be published while a landing batch still reads the comparison store", func() {
		conflicts.EnterBase(bound, t, b.h, "o/r", b.newer)
	})
	if got := conflicts.RecordedBase(t, b.h, "o/r"); got != b.newer {
		t.Fatalf("the recorded base after entering the newer base is %s, want %s", got, b.newer)
	}
	releaseFetch := conflicts.HoldFetch(t, b.h, "o/r")
	b.origin.Release()
	testwait.Receive(t, "the held landing batch to end", b.done)
	b.requireSwept(t)
	releaseFetch()
	b.ask(bound, t, b.newer, conflicts.Question{Head: b.first, Protected: b.rival}, conflicts.Question{Head: b.second, Protected: b.other})
}

type heldLandingBatch struct {
	origin                  *mergewindowtest.StallingOrigin
	h                       http.Handler
	store                   string
	client, unchanged       *conflicts.Client
	base, newer             string
	first, second           string
	protected, rival, other string
	held                    []conflicts.Question
	oldLoose                []string
	cancel                  context.CancelFunc
	done                    chan struct{}
}

func holdReceivingLandingBatch(t *testing.T) *heldLandingBatch {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	b := &heldLandingBatch{}
	b.base = o.Commit(t, work, main, "base edits s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	b.newer = o.Commit(t, work, b.base, "newer adds a file", map[string]string{"newer.txt": "newer\n"})
	b.first = o.Commit(t, work, main, "add first", map[string]string{"first.txt": "first\n"})
	b.second = o.Commit(t, work, main, "add second", map[string]string{"second.txt": "second\n"})
	held := o.Commit(t, work, main, "head edits s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 head"})})
	last := o.Commit(t, work, main, "add last", map[string]string{"last.txt": "last\n"})
	b.protected = o.Commit(t, work, main, "add protected", map[string]string{"protected.txt": "protected\n"})
	b.rival = o.Commit(t, work, main, "add a rival first", map[string]string{"first.txt": "rival\n"})
	b.other = o.Commit(t, work, main, "add other", map[string]string{"other.txt": "other\n"})
	b.held = []conflicts.Question{{Head: held, Protected: b.protected}, {Head: last, Protected: b.protected}}
	b.origin = o.ServeStalling(t)
	holding := b.origin.HoldOnce(o.Git(t, work, "rev-parse", held+":s.txt"), nil)

	gitDir := t.TempDir()
	b.store = filepath.Join(gitDir, "o", "r", "comparison-objects")
	b.h = conflicts.NewHandler(gitDir, b.origin.URL, 2)
	if err := conflicts.SetStallBound(b.h, time.Hour); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conflicts.WaitMaintenance(b.h) })
	server := httptest.NewServer(b.h)
	t.Cleanup(server.Close)
	b.client = conflicts.NewClient(server.URL, server.Client())
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	b.unchanged = conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	var pairs []conflicts.ForwardMergePair
	for _, sha := range []string{b.base, b.newer, b.first, b.second, held, last, b.protected, b.rival, b.other} {
		pairs = append(pairs, conflicts.ForwardMergePair{From: sha, To: sha})
	}
	fetched, err := b.client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: b.base, Pairs: pairs})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range fetched.Answers {
		if a.Error != "" {
			t.Fatalf("the request that fetches the commits: %+v", a)
		}
	}
	b.ask(t.Context(), t, b.base,
		conflicts.Question{Head: b.first, Protected: b.protected},
		conflicts.Question{Head: b.second, Protected: b.protected},
		conflicts.Question{Head: b.first, Protected: b.rival})
	conflicts.ReadReceivingLandingRenames(t.Context(), t, b.h, "o/r", b.base, b.first)
	for name, n := range conflicts.ReceivingDerivedCacheSizes(t, b.h, "o/r") {
		if n == 0 {
			t.Fatalf("the old base's work kept no %s entry, so this test cannot see a sweep clear that cache", name)
		}
	}
	b.oldLoose = looseObjects(t, b.store)
	if len(b.oldLoose) == 0 {
		t.Fatal("the old base's work left no loose object in the comparison store, so this test cannot see a sweep reclaim one")
	}

	ctx, cancel := context.WithCancel(t.Context())
	b.cancel = cancel
	land := conflicts.LandingBatchWork(ctx, t, b.h, conflicts.Request{Repo: "o/r", Base: b.base, Questions: b.held})
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		land()
	}()
	t.Cleanup(func() {
		cancel()
		b.origin.Release()
		testwait.ReceiveInCleanup(t, "the held landing batch to end", b.done)
	})
	testwait.Receive(t, "the landing batch's lazy fetch of the held head's s.txt to reach the origin", holding)
	return b
}

func (b *heldLandingBatch) ask(ctx context.Context, t *testing.T, base string, qs ...conflicts.Question) {
	t.Helper()
	req := conflicts.Request{Repo: "o/r", Base: base, Questions: qs}
	got, err := b.client.Conflicts(ctx, req)
	if err != nil {
		t.Fatalf("questions at %s: %v", base, err)
	}
	want, err := b.unchanged.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatalf("the unchanged worker's answers at %s: %v", base, err)
	}
	for _, a := range want.Answers {
		if a.Verdict == conflicts.VerdictError {
			t.Fatalf("the unchanged worker failed a question at %s: %+v", base, a)
		}
	}
	if !answersEqual(got.Answers, want.Answers) {
		t.Fatalf("answers at %s:\n  got:  %+v\n  want: %+v", base, got.Answers, want.Answers)
	}
}

func (b *heldLandingBatch) oldLooseLeft(t *testing.T) []string {
	t.Helper()
	now := looseObjects(t, b.store)
	var left []string
	for _, name := range b.oldLoose {
		if _, found := slices.BinarySearch(now, name); found {
			left = append(left, name)
		}
	}
	return left
}

func (b *heldLandingBatch) requireSwept(t *testing.T) {
	t.Helper()
	testwait.Returns(t, "the handler's maintenance to end", func() { conflicts.WaitMaintenance(b.h) })
	if left := b.oldLooseLeft(t); len(left) != 0 {
		t.Errorf("%d of the old base's %d loose objects are still in the comparison store after its last reader ended: %v", len(left), len(b.oldLoose), left)
	}
	for name, n := range conflicts.ReceivingDerivedCacheSizes(t, b.h, "o/r") {
		if n != 0 {
			t.Errorf("the %s cache keeps %d entries after the last reader ended, want it cleared with the objects its entries name", name, n)
		}
	}
	if got := conflicts.RecordedBase(t, b.h, "o/r"); got != b.newer {
		t.Errorf("the recorded base after the sweep is %s, want the newer base %s", got, b.newer)
	}
	if t.Failed() {
		t.FailNow()
	}
}
