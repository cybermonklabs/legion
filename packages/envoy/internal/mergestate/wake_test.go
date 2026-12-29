package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// countingBucket counts the listings of one filter, as unwritableBucket does.
type countingBucket struct {
	*loadBucket
	counts string
	scans  atomic.Int64
}

func (b *countingBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if filter == b.counts {
		b.scans.Add(1)
	}
	return b.loadBucket.Scan(ctx, filter, visit)
}

func wakeRig(t *testing.T, filter string, pulls ...PullRequest) (*runRig, *countingBucket, *Writes) {
	t.Helper()
	r := newRunRig(t, pulls...)
	return r, &countingBucket{loadBucket: r.bucket, counts: filter}, &Writes{}
}

const wakeRuns = 10 * time.Minute

// A reader that Wake wakes stops listing the records on PassInterval: an hour of an idle bucket
// costs the listings of IdleInterval, not of PassInterval.
func TestAWokenReaderListsTheRecordsOnlyOnItsIdleInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		wakes bool
		most  int64
	}{
		{"on its PassInterval with no Wake", false, int64(wakeRuns/PassInterval) + 2},
		{"on its IdleInterval with Wake", true, int64(wakeRuns/IdleInterval) + 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				r, bucket, writes := wakeRig(t, pullKeys)
				go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
					paced.Bucket = func() (Bucket, error) { return bucket, nil }
					if tc.wakes {
						paced.Wake = writes.Changed
					}
				})
				_ = loadWait(ctx, wakeRuns)
				least := int64(wakeRuns/IdleInterval) - 1
				if !tc.wakes {
					least = int64(wakeRuns/PassInterval) - 1
				}
				if listed := bucket.scans.Load(); listed < least || listed > tc.most {
					t.Errorf("the records were listed %d times in %s, want %d to %d", listed, wakeRuns, least, tc.most)
				}
				if sent := r.queries(func(runQuery) bool { return true }); len(sent) != 0 {
					t.Errorf("%d queries were sent with no record owing a read", len(sent))
				}
			})
		})
	}
}

// The write that owes the read answers for the pace: a woken reader asks GitHub within wakeGap and
// a pass of it, not at its IdleInterval.
func TestAWriteWakesTheReaderAtOnce(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
		r, bucket, writes := wakeRig(t, pullKeys)
		go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
			paced.Bucket = func() (Bucket, error) { return bucket, nil }
			paced.Wake = writes.Changed
		})
		const quiet = 3 * time.Minute
		if loadWait(ctx, quiet) != nil {
			return
		}
		r.owe(pull)
		writes.Wrote()
		if loadWait(ctx, wakeGap+PassInterval) != nil {
			return
		}
		asked := r.queries(func(runQuery) bool { return true })
		if len(asked) == 0 {
			t.Fatalf("the write woke no query in %s; the reader waits for its IdleInterval of %s", wakeGap+PassInterval, IdleInterval)
		}
		if late := asked[0].start - quiet; late > wakeGap+PassInterval {
			t.Errorf("the first query came %s after the write, want no more than %s", late, wakeGap+PassInterval)
		}
	})
}

// A write that is there when the deadline comes gives one answer, a wake with no wakeGap, whichever
// of the two a select takes. A select picks at random among ready cases, so one trial of a reader
// that let it choose would pass half the time.
func TestAWriteAtTheDeadlineWakesTheReaderWithNoGap(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		r := &Reader{}
		for trial := range 64 {
			writes := &Writes{}
			woken := writes.Changed()
			writes.Wrote()
			began := time.Now()
			if !r.waitFor(ctx, began, woken) {
				t.Fatalf("trial %d: a write that was there at the deadline did not wake the reader", trial)
			}
			if waited := time.Since(began); waited != 0 {
				t.Fatalf("trial %d: the reader waited %s past its deadline for the rest of the writes", trial, waited)
			}
		}
		began := time.Now()
		writes := &Writes{}
		woken := writes.Changed()
		writes.Wrote()
		if !r.waitFor(ctx, began.Add(time.Hour), woken) {
			t.Fatal("a write before the deadline did not wake the reader")
		}
		if waited := time.Since(began); waited != wakeGap {
			t.Errorf("a write before the deadline waited %s for the rest of the writes, want %s", waited, wakeGap)
		}
		began = time.Now()
		if r.waitFor(ctx, began.Add(time.Second/2), (&Writes{}).Changed()) {
			t.Error("a deadline with no write answered a wake")
		}
		if waited := time.Since(began); waited != time.Second/2 {
			t.Errorf("a deadline with no write waited %s, want %s", waited, time.Second/2)
		}
	})
}

// A wake nobody delivers costs IdleInterval, not a stall: the reader lists the records again and
// finds the record that was written while it waited.
func TestAReaderWhoseWakeIsLostStillReadsWithinItsIdleInterval(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
		r, bucket, writes := wakeRig(t, pullKeys)
		go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
			paced.Bucket = func() (Bucket, error) { return bucket, nil }
			paced.Wake = writes.Changed
		})
		const quiet = 2 * time.Minute
		if loadWait(ctx, quiet) != nil {
			return
		}
		r.owe(pull) // No Wrote: the watch missed this write.
		if loadWait(ctx, IdleInterval+PassInterval) != nil {
			return
		}
		if asked := r.queries(func(runQuery) bool { return true }); len(asked) == 0 {
			t.Fatalf("a write with no wake was never read; the reader stalls")
		}
	})
}

// A record that falls due by the clock alone, after an unknown answer, is read at its own time and
// not at the reader's IdleInterval, because no write says when that moment comes.
func TestAWokenReaderKeepsTheLadderOfAnUnknownAnswer(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
		r, bucket, writes := wakeRig(t, pullKeys, pull)
		go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
			paced.Bucket = func() (Bucket, error) { return bucket, nil }
			paced.Wake = writes.Changed
		})
		const runs = QueryTimeout + 3*SettleWait + PassInterval
		if loadWait(ctx, runs) != nil {
			return
		}
		asked := r.queries(func(runQuery) bool { return true })
		if len(asked) < 2 {
			t.Fatalf("%d queries in %s, want the unknown answer asked again after %s", len(asked), runs, SettleWait)
		}
		if gap := asked[1].start - asked[0].start; gap > SettleWait+PassInterval {
			t.Errorf("the second query came %s after the first, want about %s", gap, SettleWait)
		}
	})
}

func TestAWriteThatOwesNoReadWakesNobody(t *testing.T) {
	t.Parallel()
	pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	owed := Record{PullRequest: pull, Owed: true, OwedSeq: 1}
	for _, tc := range []struct {
		name  string
		rec   Record
		wakes bool
	}{
		{"a record that owes a read", owed, true},
		{"a record a reader has claimed", Record{PullRequest: pull, Owed: true, Claim: &Claim{Until: 1}}, false},
		{"a closed record", Record{PullRequest: pull, Owed: true, Closed: true}, false},
		{"a resolved topic", Record{PullRequest: pull, Owed: true, Resolved: true}, false},
		{"a record that owes nothing", Record{PullRequest: pull}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, err := encode(tc.rec)
			if err != nil {
				t.Fatal(err)
			}
			if got := wakes(Key(pull), value); got != tc.wakes {
				t.Errorf("wakes = %t, want %t", got, tc.wakes)
			}
		})
	}
	if wakes("not-a-merge-state-key", []byte("{}")) {
		t.Error("a key of another kind woke the reader")
	}
	if wakes(Key(pull), []byte("{")) {
		t.Error("a record that cannot be read woke the reader")
	}
}

func TestWritesClosesOneChannelForEachWrite(t *testing.T) {
	t.Parallel()
	var writes Writes
	first := writes.Changed()
	select {
	case <-first:
		t.Fatal("the channel was closed before any write")
	default:
	}
	writes.Wrote()
	select {
	case <-first:
	default:
		t.Fatal("the write did not close the channel the reader waits on")
	}
	if second := writes.Changed(); second == first {
		t.Error("the next reader was given the channel the last write closed")
	}
	writes.Wrote() // A write with nobody waiting must not panic on a closed channel.
}

func TestTheWriteWatchFollowsANewConnectionAndEndsWithTheOld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		same    bool
		wantErr error
	}{
		{"the same connection keeps the watch until its updates end", true, errWatchEnded},
		{"a new connection ends the watch", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updates := make(chan jetstream.KeyValueEntry)
			changed := make(chan struct{})
			close(changed)
			asked := make(chan struct{})
			again := func() (<-chan struct{}, bool) {
				close(asked)
				return make(chan struct{}), tc.same
			}
			done := make(chan error, 1)
			go func() { done <- followWrites(t.Context(), updates, changed, again, func() {}) }()
			<-asked
			if tc.same {
				select {
				case err := <-done:
					t.Fatalf("the watch ended with %v on a change that kept its connection", err)
				case <-time.After(100 * time.Millisecond):
				}
				close(updates)
			}
			select {
			case err := <-done:
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("the watch ended with %v, want %v", err, tc.wantErr)
				}
			case <-time.After(5 * time.Second):
				t.Error("the watch did not end")
			}
		})
	}
}

// dueAt is the first moment from now on at which Due holds with no write, for every combination of
// the fields Due reads.
func TestDueAtIsTheFirstMomentTheRecordIsDue(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_000_000)
	at := func(d time.Duration) int64 { return ms(now.Add(d)) }
	times := []int64{0, at(-time.Minute), at(0), at(3 * time.Second), at(2 * time.Minute)}
	checked := 0
	for _, owed := range []bool{false, true} {
		for _, closed := range []bool{false, true} {
			for _, resolved := range []bool{false, true} {
				for _, next := range times {
					for _, interest := range times {
						for _, claim := range append([]int64{-1}, times...) {
							for _, first := range append([]int64{-1}, times...) {
								rec := Record{Owed: owed, Closed: closed, Resolved: resolved, NextReadAt: next, InterestUntil: interest}
								if claim >= 0 {
									rec.Claim = &Claim{Until: claim}
								}
								if first >= 0 {
									rec.First = &FirstRead{At: first}
								}
								checked++
								due, ok := rec.dueAt(now)
								if !ok {
									for _, d := range []time.Duration{0, time.Second, time.Minute, time.Hour} {
										if rec.Due(now.Add(d)) {
											t.Fatalf("%+v: dueAt says only a write makes it due, yet Due holds %s from now", rec, d)
										}
									}
									continue
								}
								if due.Before(now) || !rec.Due(due) {
									t.Fatalf("%+v: dueAt answers %s, where Due is %t", rec, due.Sub(now), rec.Due(due))
								}
								if due.After(now) && rec.Due(due.Add(-time.Millisecond)) {
									t.Fatalf("%+v: Due already holds before dueAt's %s", rec, due.Sub(now))
								}
							}
						}
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no record was checked")
	}
}

type wakeGitHub struct {
	mu     sync.Mutex
	asked  []PullRequest
	answer Answer
}

func (g *wakeGitHub) MergeStates(_ context.Context, _ int64, pulls []PullRequest) (Read, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = append(g.asked, pulls...)
	answers := map[PullRequest]Answer{}
	for _, p := range pulls {
		a := g.answer
		a.PullRequest = p
		answers[p] = a
	}
	return Read{Answers: answers, Sent: true}, nil
}

func (g *wakeGitHub) queries() []PullRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

// The whole path, over a real NATS bucket: a pull_request webhook reaches the listener, the listener
// writes the record, the watch of the bucket wakes the reader, and the reader asks GitHub. The
// reader's own interval is an hour here, so only the write can have woken it.
func TestAWebhookWakesTheReaderThroughTheBucket(t *testing.T) {
	ctx := testwait.Context(t)
	client := bustest.HeldClient(t, testnats.URL(t))
	if err := Open(ctx, client, 1); err != nil {
		t.Fatalf("open the merge-state bucket: %v", err)
	}
	bucket := &Bound{Client: client, Log: slog.New(slog.DiscardHandler)}
	writes := &Writes{}
	watching, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go WatchWrites(watching, client, slog.New(slog.DiscardHandler), writes.Wrote)
	github := &wakeGitHub{answer: Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable}}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner,
		Log: slog.New(slog.DiscardHandler), Wake: writes.Changed}
	listener := &Listener{Bucket: bucket, Subscribers: staticSubscribers{testPR: {"s1"}},
		Publisher: &memStream{stored: map[string]contracts.Envelope{}}, Log: slog.New(slog.DiscardHandler)}
	reading, stopReading := context.WithCancel(ctx)
	defer stopReading()
	done := make(chan struct{})
	go func() {
		defer close(done)
		reader.Run(reading, func(context.Context) (Hold, error) { return wakeHold{lost: make(chan struct{})}, nil })
	}()
	defer func() { stopReading(); <-done }()
	// A reader with the hold waits QueryTimeout before its first query, and that wait is not a pass.
	testwait.Until(t, "the reader to take the hold and finish its first pass", func() (string, bool) {
		return "no query yet", len(github.queries()) == 0
	})
	if err := listener.Observe(ctx, "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatalf("observe the pull_request webhook: %v", err)
	}
	testwait.Until(t, "the write of the webhook to wake a query of GitHub", func() (string, bool) {
		asked := github.queries()
		return fmt.Sprintf("%d pull requests asked", len(asked)), slices.Contains(asked, testPR)
	})
	rec, err := readOne(bucket, testPR)
	if err != nil {
		t.Fatalf("read the record the query answered: %v", err)
	}
	if rec.Owed {
		t.Errorf("the record still owes a read after GitHub answered it: %+v", rec)
	}
}

func readOne(b Bucket, p PullRequest) (Record, error) {
	value, _, err := b.Get(Key(p))
	if err != nil {
		return Record{}, err
	}
	return decode(Key(p), value)
}

type wakeHold struct{ lost chan struct{} }

func (h wakeHold) Deadline() time.Time           { return time.Now().Add(time.Hour) }
func (h wakeHold) Lost() <-chan struct{}         { return h.lost }
func (h wakeHold) Release(context.Context) error { return nil }
