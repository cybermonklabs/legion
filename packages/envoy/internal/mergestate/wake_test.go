package mergestate

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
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
