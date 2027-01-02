package mergestate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countingBucket struct {
	Bucket
	counts   string
	scans    atomic.Int64
	failures atomic.Int64
}

func (b *countingBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	err := b.Bucket.Scan(ctx, filter, visit)
	if filter == b.counts {
		if err != nil {
			b.failures.Add(1)
		} else {
			b.scans.Add(1)
		}
	}
	return err
}

func wakeRig(t *testing.T, filter string, pulls ...PullRequest) (*runRig, *countingBucket, *Writes) {
	t.Helper()
	r := newRunRig(t, pulls...)
	return r, &countingBucket{Bucket: r.bucket, counts: filter}, &Writes{}
}

func TestAnIdleReaderOnlyListsWhenWoken(t *testing.T) {
	t.Parallel()
	for _, filter := range []string{pullKeys, topicKeys} {
		t.Run(filter, func(t *testing.T) {
			inBubble(t, func(t *testing.T, ctx context.Context) {
				r, bucket, writes := wakeRig(t, filter)
				go r.run(ctx, 0, func(paced *Reader, _ *runGitHub) {
					paced.Bucket = func() (Bucket, error) { return bucket, nil }
					paced.Wake = writes.Changed
				})
				const quiet = 10 * time.Minute
				_ = loadWait(ctx, quiet)
				if listed := bucket.scans.Load(); listed != 1 {
					t.Errorf("listed %d times in %s before the wake, want just the initial listing", listed, quiet)
				}
				writes.Wrote()
				_ = loadWait(ctx, quiet)
				if listed := bucket.scans.Load(); listed != 2 {
					t.Errorf("listed %d times after one wake, want the initial listing and one after the wake", listed)
				}
				if sent := r.queries(func(runQuery) bool { return true }); len(sent) != 0 {
					t.Errorf("sent %d queries with no record owing a read", len(sent))
				}
			})
		})
	}
}

func TestMergeStateEnumerationDistinguishesEmptyFromNothingDue(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1} {
		bucket := &loadBucket{values: map[string]memValue{}}
		if count > 0 {
			pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
			data, err := encode(Record{PullRequest: pull})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bucket.Create(Key(pull), data); err != nil {
				t.Fatal(err)
			}
		}
		var output bytes.Buffer
		writes := &Writes{}
		r := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, Wake: writes.Changed,
			Log: slog.New(slog.NewTextHandler(&output, nil))}
		r.Pass(t.Context())
		if !bytes.Contains(output.Bytes(), fmt.Appendf(nil, "records=%d due=0", count)) {
			t.Errorf("enumerating %d records did not report the number listed and due: %s", count, &output)
		}
		if unknown := bytes.Contains(output.Bytes(), []byte("result=UNKNOWN")); unknown != (count == 0) {
			t.Errorf("enumerating %d records reported UNKNOWN=%t: %s", count, unknown, &output)
		}
	}
}

func TestAnEmptyEnumerationAtADeadlineReportsUnknown(t *testing.T) {
	t.Parallel()
	for _, topic := range []bool{false, true} {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1", TopicOnly: topic}
		now := time.Unix(1_000, 0)
		deadline := now.Add(time.Minute)
		data, err := encode(Record{PullRequest: pull, Owed: true, NextReadAt: ms(deadline)})
		if err != nil {
			t.Fatal(err)
		}
		bucket := &loadBucket{values: map[string]memValue{}}
		revision, err := bucket.Create(Key(pull), data)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		writes := &Writes{}
		r := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, Wake: writes.Changed,
			Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(&output, nil)),
			NewResolver: func() RepositoryResolver {
				t.Fatal("the reader tried to resolve a record before its deadline or after deletion")
				return nil
			}}
		next := func() time.Time { return r.Pass(t.Context()) }
		if topic {
			next = func() time.Time { return r.resolveTopics(t.Context(), false) }
		}
		if got := next(); !got.Equal(deadline) {
			t.Fatalf("topic=%t: scheduled %s, want %s", topic, got, deadline)
		}
		if err := bucket.Delete(Key(pull), revision); err != nil {
			t.Fatal(err)
		}
		output.Reset()
		now = deadline
		next()
		if !bytes.Contains(output.Bytes(), []byte("records=0 due=0 result=UNKNOWN")) {
			t.Errorf("topic=%t: empty deadline enumeration did not report UNKNOWN: %s", topic, &output)
		}
	}
}

// A write that owes a read wakes the reader within a pass of the write.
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
			t.Fatalf("the write woke no query in %s", wakeGap+PassInterval)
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

func TestAReaderWhoseWakeIsLostStillReadsWhenTheWatchReattaches(t *testing.T) {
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
		r.owe(pull)
		_ = loadWait(ctx, 10*time.Minute)
		if asked := r.queries(func(runQuery) bool { return true }); len(asked) != 0 {
			t.Fatalf("the reader polled records with the watch detached: %d queries", len(asked))
		}
		writes.Wrote()
		if loadWait(ctx, wakeGap+PassInterval) != nil {
			return
		}
		if asked := r.queries(func(runQuery) bool { return true }); len(asked) == 0 {
			t.Fatal("the reader did not recover the owed read when the watch reattached")
		}
	})
}

func TestTheHeldReaderStopsAtTheGitHubFailureDeadline(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
		r, bucket, writes := wakeRig(t, pullKeys, pull)
		go r.run(ctx, 0, func(reader *Reader, github *runGitHub) {
			reader.Bucket = func() (Bucket, error) { return bucket, nil }
			reader.Wake = writes.Changed
			github.answer = func([]PullRequest) (Read, error) { return Read{}, errors.New("GitHub 502") }
		})
		const deadline = QueryTimeout + brokenLongest
		_ = loadWait(ctx, deadline+time.Second)
		calls := r.queries(func(runQuery) bool { return true })
		if len(calls) != 4 {
			t.Fatalf("the fixture made %d failed requests before the recheck deadline, want 4", len(calls))
		}
		ended := r.noted(&r.ended)
		if len(ended) != 1 || ended[0].start != deadline {
			t.Fatalf("the failed holder released at %v, want one release at %s", ended, deadline)
		}
	})
}

func TestRenewedInterestWakesAnOwedReadWithAnExpiredClaim(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T, ctx context.Context) {
		pull := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
		r, bucket, writes := wakeRig(t, pullKeys, pull)
		r.bucket.writes = writes
		if _, _, err := update(bucket, pull, false, func(rec *Record) error {
			rec.InterestUntil = ms(time.Now().Add(10 * time.Second))
			rec.Take(time.Now())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		go r.run(ctx, 0, func(reader *Reader, github *runGitHub) {
			reader.Bucket = func() (Bucket, error) { return bucket, nil }
			reader.Wake = writes.Changed
			github.answer = func(pulls []PullRequest) (Read, error) {
				return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable}), nil
			}
		})
		_ = loadWait(ctx, time.Minute)
		if asked := r.queries(func(runQuery) bool { return true }); len(asked) != 0 {
			t.Fatalf("the expired subscription produced %d queries", len(asked))
		}
		if _, _, err := update(bucket, pull, false, func(rec *Record) error {
			rec.InterestUntil = ms(time.Now().Add(time.Minute))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		_ = loadWait(ctx, wakeGap+time.Second)
		if asked := r.queries(func(runQuery) bool { return true }); len(asked) != 1 || !asked[0].names(pull) {
			t.Fatalf("renewed interest left the owed read behind its expired claim: %v", asked)
		}
	})
}

// An unknown answer is read again when it falls due without another write.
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
		{"a record a reader still holds", Record{PullRequest: pull, Owed: true, Claim: &Claim{Until: ms(time.Now().Add(time.Hour))}}, false},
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
	writes.Wrote()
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

func TestAWebhookWakesTheReaderThroughTheBucket(t *testing.T) {
	ctx := testwait.Context(t)
	client := bustest.HeldClient(t, testnats.URL(t))
	if err := Open(ctx, client, 1); err != nil {
		t.Fatalf("open the merge-state bucket: %v", err)
	}
	log := slog.New(slog.DiscardHandler)
	bucket := &countingBucket{Bucket: &Bound{Client: client, Log: log}, counts: pullKeys}
	writes := &Writes{}
	startWatch := func() func() {
		watching, stop := context.WithCancel(ctx)
		attached, ended := writes.Changed(), make(chan struct{})
		stopWatch := sync.OnceFunc(func() { stop(); <-ended })
		t.Cleanup(stopWatch)
		go func() {
			defer close(ended)
			WatchWrites(watching, client, log, writes.Wrote)
		}()
		select {
		case <-attached:
		case <-ctx.Done():
			t.Fatal("the NATS write watch did not attach")
		}
		return stopWatch
	}
	stopWatch := startWatch()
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
	testwait.Until(t, "the reader's first completed enumeration", func() (int64, bool) {
		scans := bucket.scans.Load()
		return scans, scans > 0
	})
	if asked := github.queries(); len(asked) != 0 {
		t.Fatalf("the reader asked GitHub before anything was owed: %v", asked)
	}
	if err := listener.Observe(ctx, "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatalf("observe the pull_request webhook: %v", err)
	}
	waitForAnswer := func(count uint64) {
		rec := testwait.Until(t, "the reader to discharge the owed read", func() (Record, bool) {
			record, err := readOne(bucket, testPR)
			return record, err == nil && record.OwedSeq == count && !record.Owed
		})
		if asked := github.queries(); uint64(len(asked)) != count || !slices.Contains(asked, testPR) {
			t.Fatalf("record %s had %d answered reads, but GitHub saw %v", Key(rec.PullRequest), count, asked)
		}
	}
	waitForAnswer(1)

	stopWatch()
	if err := listener.Observe(ctx, "push", map[string]any{
		"ref":        "refs/heads/main",
		"repository": map[string]any{"name": testPR.Repo, "owner": map[string]any{"login": testPR.Owner}},
	}); err != nil {
		t.Fatalf("observe the base push while the watch is detached: %v", err)
	}
	if err := listener.WorkPushes(ctx); err != nil {
		t.Fatalf("work off the base push while the watch is detached: %v", err)
	}
	if rec, err := readOne(bucket, testPR); err != nil || !rec.Owed || rec.OwedSeq != 2 {
		t.Fatalf("missed delivery must leave its owed read in NATS: %+v, %v", rec, err)
	}
	startWatch()
	waitForAnswer(2)
}

func TestAnIdleReaderGivesUpTheHoldWhenItLosesNATS(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	healthy := bustest.HeldClient(t, url)
	if err := Open(testwait.Context(t), healthy, 1); err != nil {
		t.Fatal(err)
	}
	proxy := testnats.StartProxy(t, url)
	client := bustest.HeldClient(t, proxy.URL())
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()

	var writes Writes
	log := slog.New(slog.DiscardHandler)
	attached := writes.Changed()
	workers.Go(func() { WatchWrites(ctx, client, log, writes.Wrote) })
	testwait.Receive(t, "the merge-state watch to attach", attached)

	bucket := &countingBucket{Bucket: &Bound{Client: client, Log: log}, counts: pullKeys}
	var failuresAtCut atomic.Pointer[int64]
	reader := &Reader{
		Bucket: func() (Bucket, error) { return bucket, nil },
		Now: func() time.Time {
			now := time.Now()
			if before := failuresAtCut.Load(); before != nil {
				now = now.Add(time.Duration(bucket.failures.Load()-*before) * PassInterval)
			}
			return now
		},
		Log:  log,
		Wake: writes.Changed,
	}
	var shared loadShared
	dead := func() bool { return false }
	workers.Go(func() {
		reader.Run(ctx, func(context.Context) (Hold, error) { return shared.take(dead), nil })
	})
	testwait.Until(t, "the holder to finish its empty pull-request listing", func() (int64, bool) {
		scans := bucket.scans.Load()
		return scans, scans > 0
	})
	if other := shared.take(dead); other != nil {
		_ = other.Release(ctx)
		t.Fatal("a second worker could take the hold before the first lost NATS")
	}

	changed := client.ConnectionChanged()
	cutAt := time.Now()
	beforeCut := bucket.failures.Load()
	failuresAtCut.Store(&beforeCut)
	proxy.Cut()
	t.Cleanup(proxy.Restore)
	testwait.Receive(t, "the holder's bus client to report the cut connection", changed)
	if !healthy.Connection().IsConnected() {
		t.Fatal("the cut reached the healthy worker's connection")
	}
	testwait.Until(t, "the cut-off reader to release the hold", func() (bool, bool) {
		shared.mu.Lock()
		defer shared.mu.Unlock()
		released := shared.holder == nil
		return released, released
	})
	other := shared.take(dead)
	if other == nil {
		t.Fatal("the healthy worker could not take the released hold")
	}
	defer func() { _ = other.Release(ctx) }()
	if failed := bucket.failures.Load() - beforeCut; failed != 10 {
		t.Fatalf("the cut-off holder attempted %d failed pull-request listings before it released the hold, want 10", failed)
	}
	t.Logf("the healthy worker took the hold %s after the connection was cut", time.Since(cutAt))
}

func TestTheWriteWatchRecoversItsLastDroppedDelivery(t *testing.T) {
	url := testnats.URL(t)
	writer := bustest.HeldClient(t, url)
	proxy := testnats.StartProxy(t, url)
	client := bustest.HeldClient(t, proxy.URL())
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := Open(ctx, writer, 1); err != nil {
		t.Fatal(err)
	}
	writes := &Writes{}
	log := slog.New(slog.DiscardHandler)
	attached := writes.Changed()
	done := make(chan struct{})
	go func() {
		defer close(done)
		WatchWrites(ctx, client, log, writes.Wrote)
	}()
	defer func() {
		cancel()
		<-done
	}()
	wait := func(forWhat string, ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", forWhat)
		}
	}
	wait("watch attachment", attached)
	bucket := &Bound{Client: writer, Log: log}
	listener := &Listener{Bucket: bucket, Subscribers: staticSubscribers{testPR: {"s1"}}, Log: log}
	write := func() {
		t.Helper()
		if err := listener.Observe(ctx, "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
			t.Fatal(err)
		}
	}
	first := writes.Changed()
	write()
	wait("the first write", first)

	conn := client.Connection()
	held := proxy.WithholdDelivery("", `"owed_seq":2`)
	defer held.Drop()
	second := writes.Changed()
	write()
	wait("the proxy to withhold the final write", held.Held())
	if held.Count() != 1 {
		t.Fatalf("the proxy withheld %d deliveries, want one", held.Count())
	}
	select {
	case <-second:
		t.Fatal("the withheld delivery already woke the reader")
	default:
	}
	held.Drop()
	wait("the ordered consumer to replay the dropped write", second)
	if client.Connection() != conn || !conn.IsConnected() {
		t.Fatal("the connection changed during the replay")
	}
}

type movedClient struct {
	*bus.Client
	moved atomic.Bool
}

func (c *movedClient) Connection() *nats.Conn {
	if c.moved.Load() {
		return nil
	}
	return c.Client.Connection()
}

// The write watch's stop deletes the consumer that nats.go made for the watch, a CONSUMER.DELETE.
// A delete that the server answers with an error code, here 10014 for a consumer it lost, writes
// that answer's line, as watchWrites; a delete the server makes writes none. The watch ends at a
// change of connection and not at the end of its context, since nats.go deletes the consumer
// itself at that end, and the stop could find it gone or its subscription closed. The lost
// consumer is held lost with testnats.HoldConsumerLost: it sends the client, until the test ends,
// the idle heartbeat the server would, carrying the consumer's own sequences, so nats.go reads the
// subscription as alive and replaces nothing, however long the code under test takes; the client
// must have taken every message the consumer delivered, and the bucket must take no write
// meanwhile. The heartbeats are the test's own timers, so a stall of a process past a whole check
// can still let nats.go replace the consumer: ConsumerHold.Replaced says whether it did, and the
// row requires the loss's own line only where it did not.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheWriteWatchsStopWritesALineOnlyForADeleteTheServerRefused(t *testing.T) {
	for _, row := range []struct {
		name      string
		lost      bool
		wantLines []eventlinetest.APIError
	}{
		{"a delete the server refused", true, []eventlinetest.APIError{{Family: "CONSUMER.DELETE", Caller: "watchWrites", Code: 10014}}},
		{"a delete the server made", false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			url := testnats.URL(t)
			client := &movedClient{Client: bustest.HeldClient(t, url)}
			ctx := testwait.Context(t)
			if err := Open(ctx, client, 1); err != nil {
				t.Fatal(err)
			}
			lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
			changed, attached, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() { ended <- watchWrites(ctx, client, changed, sync.OnceFunc(func() { close(attached) })) }()
			stopWatch := sync.OnceFunc(func() {
				client.moved.Store(true)
				close(changed)
			})
			watchEnded := false
			t.Cleanup(func() {
				stopWatch()
				if !watchEnded {
					testwait.ReceiveInCleanup(t, "the write watch to end at the new connection", ended)
				}
			})
			testwait.Receive(t, "the merge-state write watch to attach", attached)

			admin := testnats.Connect(t, url)
			stream := "KV_" + bus.MergeStateBucket
			consumers := mergeStateConsumers(t, ctx, admin, stream)
			if len(consumers) != 1 {
				t.Fatalf("the merge-state stream holds the consumers %q, want the watch's one", consumers)
			}
			var hold *testnats.ConsumerHold
			if row.lost {
				hold = testnats.HoldConsumerLost(t, admin, stream, consumers[0])
			}
			stopWatch()
			err := testwait.Receive(t, "the write watch to end at the new connection", ended)
			watchEnded = true
			if err != nil {
				t.Fatalf("the write watch ended with %v, want nil at a new connection", err)
			}
			if hold != nil && hold.Replaced(t) {
				t.Logf("nats.go replaced the held consumer before the stop: the stop met the replacement, so the row requires no line of the loss")
				return
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.wantLines) {
				t.Fatalf("the write watch's stop wrote the API error lines %v, want %v", got, row.wantLines)
			}
			if !row.lost {
				if left := mergeStateConsumers(t, ctx, admin, stream); len(left) != 0 {
					t.Fatalf("the merge-state stream holds the consumers %q after the stop, want none", left)
				}
			}
		})
	}
}

func mergeStateConsumers(t *testing.T, ctx context.Context, conn *nats.Conn, stream string) []string {
	t.Helper()
	infos, err := bus.ListConsumers(ctx, conn, stream)
	if err != nil {
		t.Fatalf("list the consumers of %s: %v", stream, err)
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
	}
	return names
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
