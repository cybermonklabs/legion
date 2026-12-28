package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

// These tests state who writes a record's read interest and on whose clock Dispatch judges a read
// due (tests/models/stall-notice-envoy/interest_clocks.qnt). Each runs one listener and one reader
// on one bucket, each with its own clock: real time plus an offset. A pass runs every 5 seconds and
// a scan every 30, as in production.

// listening is reader r after a look that saw the listeners' heartbeat change at now: a scan
// completed then, so a subscribed record is readable for StopAfter of the reader's clock from now.
// A test whose listener does not scan between the reader's passes builds its reader with it.
func listening(r *Reader, now time.Time) *Reader {
	r.beat = look{at: now, seen: true, change: now, changed: true}
	return r
}

// The offsets the red team's counterexamples use: a listener up to 55 seconds either side of real
// time, and Dispatch up to 5 minutes 30 seconds.
var (
	listenerOffsets = []time.Duration{-55 * time.Second, 0, 55 * time.Second}
	readerOffsets   = []time.Duration{-330 * time.Second, 0, 330 * time.Second}
)

// interestGitHub answers every read UNKNOWN, so a read stays owed and is tried again LadderWait
// later, or MERGEABLE when mergeable is set. It records the real time of each query, and runs during
// inside the first query once.
type interestGitHub struct {
	w         *interestWorld
	calls     []time.Time
	mergeable bool
	during    func()
}

func (g *interestGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.calls = append(g.calls, g.w.now)
	if during := g.during; during != nil {
		g.during = nil
		during()
	}
	state := Unknown
	if g.mergeable {
		state = Mergeable
	}
	out := map[string]Answer{}
	for _, n := range numbers {
		out[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "h", Base: "main", Mergeable: state}
	}
	return out, nil
}

// interposedBucket runs a hook once, before the next read or the next write of one key.
type interposedBucket struct {
	*countedBucket
	key                     string
	beforeGet, beforeUpdate func()
	failUpdate              bool
}

func (b *interposedBucket) Get(key string) ([]byte, uint64, error) {
	if hook := b.beforeGet; hook != nil && key == b.key {
		b.beforeGet = nil
		hook()
	}
	return b.countedBucket.Get(key)
}

func (b *interposedBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if key == b.key && b.failUpdate {
		return 0, errors.New("the bucket refused the write")
	}
	if hook := b.beforeUpdate; hook != nil && key == b.key {
		b.beforeUpdate = nil
		hook()
	}
	return b.countedBucket.Update(key, value, last)
}

type interestWorld struct {
	t          *testing.T
	bucket     *interposedBucket
	subs       staticSubscribers
	listener   *Listener
	reader     *Reader
	github     *interestGitHub
	now        time.Time
	start      time.Time
	loff, roff time.Duration
}

func newInterestWorld(t *testing.T, loff, roff time.Duration, prs ...PullRequest) *interestWorld {
	t.Helper()
	if len(prs) == 0 {
		prs = []PullRequest{testPR}
	}
	w := &interestWorld{
		t:      t,
		bucket: &interposedBucket{countedBucket: &countedBucket{memBucket: newMemBucket(), writes: map[string]int{}}, key: Key(testPR)},
		subs:   staticSubscribers{},
		now:    time.Unix(1_000_000, 0),
		loff:   loff,
		roff:   roff,
	}
	w.start = w.now
	for _, p := range prs {
		w.subs[p] = []string{"s1"}
	}
	w.github = &interestGitHub{w: w}
	w.listener = &Listener{Bucket: w.bucket, Subscribers: w.subs, Publisher: &memStream{stored: map[string]contracts.Envelope{}},
		Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return w.now.Add(w.loff) }}
	w.reader = &Reader{Bucket: func() (Bucket, error) { return w.bucket.countedBucket, nil }, GitHub: w.github,
		Now: func() time.Time { return w.now.Add(w.roff) }, Log: slog.New(slog.DiscardHandler)}
	return w
}

func (w *interestWorld) scan() {
	w.t.Helper()
	if err := w.listener.Scan(); err != nil {
		w.t.Fatalf("scan at %s: %v", w.at(), err)
	}
}

// pass runs one reader pass and returns the number of GitHub queries it sent.
func (w *interestWorld) pass() int {
	before := len(w.github.calls)
	w.reader.Pass(w.t.Context())
	return len(w.github.calls) - before
}

func (w *interestWorld) advance(d time.Duration) { w.now = w.now.Add(d) }

func (w *interestWorld) at() time.Duration { return w.now.Sub(w.start) }

// run advances PassInterval at a time for d, scanning each ScanInterval of real time when scanning,
// and passing the reader each step. It returns the real times, since the world started, of the
// queries those passes sent.
func (w *interestWorld) run(d time.Duration, scanning bool) []time.Duration {
	w.t.Helper()
	var calls []time.Duration
	for end := w.now.Add(d); w.now.Before(end); {
		w.advance(PassInterval)
		if scanning && w.at()%ScanInterval == 0 {
			w.scan()
		}
		for range w.pass() {
			calls = append(calls, w.at())
		}
	}
	return calls
}

func (w *interestWorld) heartbeat() (uint64, bool) {
	w.t.Helper()
	_, revision, err := w.bucket.memBucket.Get(HeartbeatKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, false
	}
	if err != nil {
		w.t.Fatal(err)
	}
	return revision, true
}

// subscribe runs the first scan of a subscribed pull request, with a reader pass before it and one
// after it, and returns the number of queries the pass after it sent.
func (w *interestWorld) subscribe() int {
	w.t.Helper()
	w.pass()
	w.scan()
	w.advance(PassInterval)
	return w.pass()
}

// A scan that finds nothing changed writes no record, and each scan writes the heartbeat once.
func TestMergeStateScanWritesInterestOnlyOnChange(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.subscribe()
	w.advance(ScanInterval)
	before := maps.Clone(w.bucket.writes)
	w.scan()
	if got := w.bucket.writes[Key(testPR)] - before[Key(testPR)]; got != 0 {
		t.Errorf("a scan that found the same session wrote the record %d times, want none", got)
	}
	if got := w.bucket.writes[HeartbeatKey] - before[HeartbeatKey]; got != 1 {
		t.Errorf("a scan wrote the heartbeat %d times, want once", got)
	}
}

// D1: after a scan that finds no session, Dispatch reads the pull request no more, whatever the
// listener's and Dispatch's clocks say.
func TestMergeStateDepartureEndsReadsOnAnyClock(t *testing.T) {
	for _, loff := range listenerOffsets {
		for _, roff := range readerOffsets {
			t.Run(fmt.Sprintf("listener %s, Dispatch %s", loff, roff), func(t *testing.T) {
				w := newInterestWorld(t, loff, roff)
				if n := w.subscribe(); n != 1 {
					t.Errorf("the pass after the first scan sent %d queries, want the owed read", n)
				}
				delete(w.subs, testPR)
				w.advance(ScanInterval - PassInterval)
				w.scan()
				departed := w.at()
				if calls := w.run(15*time.Minute, true); len(calls) != 0 {
					t.Fatalf("after the scan at %s found no session, Dispatch read the pull request at %v, want never", departed, calls)
				}
			})
		}
	}
}

// leftSubscribers lists a subscription whose session has left before the scan asks for the
// pull request's sessions.
type leftSubscribers struct{ listed staticSubscribers }

func (s leftSubscribers) Sessions(PullRequest) []string { return nil }

func (s leftSubscribers) Subscriptions() ([]Subscription, error) { return s.listed.Subscriptions() }

// D2 (2a): the last session leaves after the scan lists the subscriptions and before it writes the
// record. That scan ends the reads.
func TestMergeStateSessionLeavingInsideTheScanEndsReads(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.subscribe()
	w.listener.Subscribers = leftSubscribers{listed: staticSubscribers{testPR: {"s1"}}}
	delete(w.subs, testPR)
	w.advance(ScanInterval - PassInterval)
	w.scan()
	w.listener.Subscribers = w.subs
	if calls := w.run(15*time.Minute, true); len(calls) != 0 {
		t.Fatalf("after the scan whose session left inside it, Dispatch read the pull request at %v, want never", calls)
	}
}

// D2 (2b): Dispatch claims the record between the scan's read of it and the scan's write. The scan
// still ends the reads.
func TestMergeStateClaimDoesNotDefeatTheDeparture(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.subscribe()
	delete(w.subs, testPR)
	w.advance(ScanInterval - PassInterval)
	claimed := false
	w.bucket.beforeUpdate = func() {
		claimed = true
		if _, _, err := update(w.bucket.memBucket, testPR, false, func(r *Record) error {
			r.Take(w.reader.Now())
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	w.scan()
	if calls := w.run(15*time.Minute, true); len(calls) != 0 {
		t.Fatalf("after the scan that found no session (a claim between its read and its write: %t), Dispatch read the pull request at %v, want never", claimed, calls)
	}
}

// D2 (2c): a head webhook reads a session, the session leaves, a scan finds none, and then the
// webhook writes. The webhook owes a read, and Dispatch does not read.
func TestMergeStateWebhookOwesAndNeverGrants(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.subscribe()
	w.advance(ScanInterval - PassInterval)
	w.bucket.beforeGet = func() {
		delete(w.subs, testPR)
		w.scan()
	}
	if err := w.listener.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, w.bucket.memBucket, testPR)
	if !r.Owed {
		t.Fatalf("the webhook owes no read: %+v", r)
	}
	if calls := w.run(15*time.Minute, true); len(calls) != 0 {
		t.Fatalf("after a webhook that read a session that left before a scan found none, Dispatch read the pull request at %v, want never", calls)
	}
}

// A webhook that finds no session holds the read it owes until a scan writes the record, and a
// later webhook that finds a session does not release it: the scan that finds the session does.
func TestMergeStateWebhookWithNoSessionHoldsItsRead(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.github.mergeable = true
	w.subscribe()
	delete(w.subs, testPR)
	w.advance(PassInterval)
	if err := w.listener.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatal(err)
	}
	w.subs[testPR] = []string{"s1"}
	w.advance(PassInterval)
	if err := w.listener.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
		t.Fatal(err)
	}
	if calls := w.run(ScanInterval-3*PassInterval, false); len(calls) != 0 {
		t.Fatalf("Dispatch read the pull request at %v, before a scan released the read the webhook with no session held", calls)
	}
	w.advance(PassInterval)
	w.scan()
	if n := w.pass(); n != 1 {
		t.Fatalf("the pass after the scan that found the session again sent %d queries, want the held read", n)
	}
}

// D2 (3): Dispatch resolves a topic record, the session leaves and a scan finds none, and then
// Dispatch writes the canonical record. That record owes a read, and Dispatch does not read it.
func TestMergeStateResolutionWritesNoInterest(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	delete(w.subs, testPR)
	w.listener.Subscribers = oneTopic{subject: testPR, sessions: []string{"s1"}}
	resolved := false
	w.reader.NewResolver = func() RepositoryResolver {
		return func(context.Context, PullRequest) ([]PullRequest, error) {
			if !resolved {
				resolved = true
				w.listener.Subscribers = oneTopic{subject: testPR}
				w.scan()
			}
			return []PullRequest{testPR}, nil
		}
	}
	w.subscribe()
	if !resolved {
		t.Fatal("the reader did not resolve the subscribed topic")
	}
	r, kept := readRecord(t, w.bucket.memBucket, testPR)
	if !kept || !r.Owed {
		t.Fatalf("the resolution wrote no owed canonical record: kept=%t %+v", kept, r)
	}
	if calls := w.run(15*time.Minute, true); len(calls) != 0 {
		t.Fatalf("after a resolution that a scan with no session overtook, Dispatch read the pull request at %v, want never", calls)
	}
}

// A session that drops its topic for one scan and takes it back within main's 90-second lease
// costs no new read: main kept the resolved topic record until its lease lapsed, so it resolved
// nothing again and owed the canonical record nothing.
func TestMergeStateTopicDroppedForAScanCausesNoNewRead(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.github.mergeable = true
	delete(w.subs, testPR)
	w.listener.Subscribers = oneTopic{subject: testPR, sessions: []string{"s1"}}
	w.reader.NewResolver = func() RepositoryResolver {
		return func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{testPR}, nil }
	}
	w.subscribe()
	if calls := w.run(2*time.Minute, true); len(calls) == 0 {
		t.Fatal("Dispatch never read the pull request its subscribed topic resolves to")
	}
	w.listener.Subscribers = oneTopic{subject: testPR}
	w.run(ScanInterval, true)
	w.listener.Subscribers = oneTopic{subject: testPR, sessions: []string{"s1"}}
	if calls := w.run(5*time.Minute, true); len(calls) != 0 {
		t.Fatalf("after its session dropped the topic for one scan and took it back, Dispatch read the pull request again at %v, want never", calls)
	}
}

// A scan whose write of a new session loses its compare-and-set to a webhook does not write the
// sessions it read before that webhook: here they left, the webhook read none and held the read,
// and the scan's retry keeps the hold and ends the interest.
func TestMergeStateScanRetryReadsTheSessionsAgain(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.subscribe()
	w.subs[testPR] = []string{"s1", "s2"}
	w.bucket.beforeUpdate = func() {
		delete(w.subs, testPR)
		if err := w.listener.headPushed(testPR, "main"); err != nil {
			t.Fatal(err)
		}
	}
	w.scan()
	r, _ := readRecord(t, w.bucket.memBucket, testPR)
	if r.Interest == Subscribed && !r.AwaitsScan {
		t.Fatalf("the scan's retry wrote subscribed with no hold from sessions read before a webhook that found none: %+v", r)
	}
}

// slowHeartbeat is a bucket whose heartbeat read takes two seconds of the reader's clock.
type slowHeartbeat struct {
	*memBucket
	now *time.Time
}

func (b slowHeartbeat) Get(key string) ([]byte, uint64, error) {
	if key == HeartbeatKey {
		*b.now = b.now.Add(2 * time.Second)
	}
	return b.memBucket.Get(key)
}

// D3's bound holds after a slow heartbeat read: a look that starts 64 seconds after the change it
// dated and returns two seconds later admits no read.
func TestMergeStateSlowHeartbeatReadDoesNotStretchN(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newMemBucket()
	revision, err := b.Create(HeartbeatKey, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	r := &Reader{Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	r.beat = look{at: now.Add(-5 * time.Second), revision: revision, seen: true, change: now.Add(-64 * time.Second), changed: true}
	if r.look(slowHeartbeat{memBucket: b, now: &now}) {
		t.Fatalf("a look that returned %s after the change it dated judged the listeners live, want stopped from %s", now.Sub(r.beat.change), StopAfter)
	}
}

// A heartbeat revision lower than one the reader saw is a stale read, not a scan: revisions only
// rise.
func TestMergeStateHeartbeatRevisionThatFellIsNoChange(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newMemBucket()
	revision, err := b.Create(HeartbeatKey, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	r := &Reader{Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	r.beat = look{at: now.Add(-5 * time.Second), revision: revision + 5, seen: true}
	if r.look(b) {
		t.Fatal("a heartbeat revision lower than the one seen before made the reader judge the listeners live")
	}
}

// N's two edges and the dating of a change, on the reader's clock alone: a change a look sees is
// dated to the look before it, and a subscribed record is readable until N = 65 s after that time
// and not from it. 55 s stays readable, since an on-time listener's change can be that old
// (interest_clocks.qnt: N = 55 s breaks subscribedReadsStayDue, N = 70 s breaks
// claimsStopAfterTheListeners).
func TestMergeStateLookDatesAChangeToThePreviousLookAndStopsAtN(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newMemBucket()
	revision, err := b.Create(HeartbeatKey, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	r := &Reader{Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	if r.look(b) {
		t.Fatal("the reader's first look judged the listeners live")
	}
	previous := now
	now = now.Add(PassInterval)
	if _, err := b.Update(HeartbeatKey, []byte(`{}`), revision); err != nil {
		t.Fatal(err)
	}
	if !r.look(b) {
		t.Fatal("a look that saw a heartbeat change judged the listeners stopped")
	}
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{{55 * time.Second, true}, {65*time.Second - time.Millisecond, true}, {65 * time.Second, false}} {
		now = previous.Add(c.after)
		if got := r.alive(); got != c.want {
			t.Errorf("%s after the look before the one that saw the change, readable %t, want %t", c.after, got, c.want)
		}
	}
}

// D3: once the listeners stop, Dispatch's reads stop within StopAfter of the last scan, measured on
// Dispatch's clock alone; that holds also between two queries of one pass.
func TestMergeStateReaderStopsAfterN(t *testing.T) {
	const bound = 65 * time.Second
	for _, loff := range listenerOffsets {
		for _, roff := range readerOffsets {
			t.Run(fmt.Sprintf("listener %s, Dispatch %s", loff, roff), func(t *testing.T) {
				w := newInterestWorld(t, loff, roff)
				w.subscribe()
				if calls := w.run(2*time.Minute+ScanInterval-w.at()%ScanInterval-PassInterval, true); len(calls) == 0 {
					t.Errorf("Dispatch did not read a subscribed pull request while the listener scanned")
				}
				w.advance(PassInterval)
				w.scan()
				stopped := w.at()
				w.pass()
				for _, at := range w.run(10*time.Minute, false) {
					if at-stopped >= bound {
						t.Fatalf("Dispatch read the pull request %s after the last scan, want none from %s", at-stopped, bound)
					}
				}
			})
		}
	}
	t.Run("between two queries of one pass", func(t *testing.T) {
		var prs []PullRequest
		for n := range QueryChunk + 1 {
			prs = append(prs, PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: strconv.Itoa(100 + n)})
		}
		w := newInterestWorld(t, 0, 0, prs...)
		w.github.mergeable = true
		w.subscribe()
		w.run(ScanInterval-PassInterval, false)
		w.scan()
		stopped := w.at()
		w.pass()
		w.run(55*time.Second-PassInterval, false)
		for _, p := range prs {
			if err := w.listener.Observe(t.Context(), "pull_request", webhookOf(p, "synchronize")); err != nil {
				t.Fatal(err)
			}
		}
		w.advance(PassInterval)
		w.github.during = func() { w.advance(25 * time.Second) }
		before := len(w.github.calls)
		w.pass()
		for _, at := range w.github.calls[before:] {
			if since := at.Sub(w.start) - stopped; since >= bound {
				t.Fatalf("one pass sent a query %s after the last scan, want none from %s (queries at %v)", since, bound, w.github.calls[before:])
			}
		}
		if len(w.github.calls) == before {
			t.Fatal("the pass 55 seconds after the last scan sent no query, want the first chunk read")
		}
	})
}

// D4: while the listener scans, an owed read of a subscribed pull request is due at each pass it
// can be, whatever the listener's and Dispatch's clocks say.
func TestMergeStateSubscribedReadsStayDueOnAnyClock(t *testing.T) {
	for _, loff := range listenerOffsets {
		for _, roff := range readerOffsets {
			t.Run(fmt.Sprintf("listener %s, Dispatch %s", loff, roff), func(t *testing.T) {
				w := newInterestWorld(t, loff, roff)
				if n := w.subscribe(); n != 1 {
					t.Fatalf("the pass after the first scan sent %d queries, want the owed read", n)
				}
				last := w.at()
				for _, at := range w.run(20*time.Minute, true) {
					if at-last > LadderWait {
						t.Fatalf("an owed read of a subscribed pull request waited from %s to %s, want at most %s", last, at, LadderWait)
					}
					last = at
				}
				if end := w.at(); end-last > LadderWait {
					t.Fatalf("the last read of a subscribed pull request was at %s, %s before the end", last, end-last)
				}
			})
		}
	}
}

// failingSubscribers cannot list the subscriptions.
type failingSubscribers struct{}

func (failingSubscribers) Sessions(PullRequest) []string { return nil }

func (failingSubscribers) Subscriptions() ([]Subscription, error) {
	return nil, errors.New("the registry is not ready")
}

// A scan writes the heartbeat once it has listed the subscriptions and the records and written
// every interest; a scan that failed writes none.
func TestMergeStateFailedScanWritesNoHeartbeat(t *testing.T) {
	w := newInterestWorld(t, 0, 0)
	w.scan()
	first, ok := w.heartbeat()
	if !ok {
		t.Fatal("a scan wrote no heartbeat")
	}
	w.listener.Subscribers = failingSubscribers{}
	if err := w.listener.Scan(); err == nil {
		t.Fatal("a scan that could not list the subscriptions returned no error")
	}
	if got, _ := w.heartbeat(); got != first {
		t.Fatalf("a scan that could not list the subscriptions wrote the heartbeat (revision %d to %d)", first, got)
	}
	w.listener.Subscribers = w.subs
	w.subs[testPR] = []string{"s1", "s2"}
	w.bucket.failUpdate = true
	if err := w.listener.Scan(); err == nil {
		t.Fatal("a scan whose record write failed returned no error")
	}
	if got, _ := w.heartbeat(); got != first {
		t.Fatalf("a scan whose record write failed wrote the heartbeat (revision %d to %d)", first, got)
	}
}

// previousRecord holds what the previous release's reader reads of a record.
type previousRecord struct {
	Owed          bool       `json:"owed,omitempty"`
	Resolved      bool       `json:"resolved,omitempty"`
	NextReadAt    int64      `json:"next_read_at,omitempty"`
	First         *FirstRead `json:"first,omitempty"`
	MovedTo       *struct{}  `json:"moved_to,omitempty"`
	InterestUntil int64      `json:"interest_until,omitempty"`
	Claim         *Claim     `json:"claim,omitempty"`
	Closed        bool       `json:"closed,omitempty"`
}

// previousDue is mergestate.Record.Due at main 15f332bf, the previous release's reader.
func previousDue(value []byte, now time.Time) (bool, error) {
	var r previousRecord
	if err := json.Unmarshal(value, &r); err != nil {
		return false, err
	}
	if r.Resolved || r.MovedTo != nil {
		return false, nil
	}
	t := now.UnixMilli()
	if r.InterestUntil != 0 && t >= r.InterestUntil {
		return false, nil
	}
	if r.Closed || t < r.NextReadAt || (r.Claim != nil && t < r.Claim.Until) {
		return false, nil
	}
	return r.Owed || (r.First != nil && t >= r.First.At+ConfirmWait.Milliseconds()), nil
}

// Each release works with the other's previous release: this reader judges a record the previous
// listener wrote by its lease, with no heartbeat, and the previous reader reads a record this
// listener wrote only while a session is subscribed and no webhook holds its read.
func TestMergeStateUpgradeKeepsBothReleasesRight(t *testing.T) {
	t.Run("this reader, the previous listener's lease", func(t *testing.T) {
		w := newInterestWorld(t, 0, 0)
		if _, _, err := update(w.bucket.memBucket, testPR, true, func(r *Record) error {
			r.Owe("main")
			r.InterestUntil = ms(w.reader.Now().Add(3 * ScanInterval))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if n := w.pass(); n != 1 {
			t.Fatalf("a record the previous listener leased was read %d times by a pass with no heartbeat, want once", n)
		}
		w.github.mergeable = true
		if calls := w.run(3*ScanInterval, false); len(calls) != 1 {
			t.Fatalf("within the previous listener's lease Dispatch read at %v, want the retry once", calls)
		}
		if _, _, err := update(w.bucket.memBucket, testPR, false, func(r *Record) error { r.Owe(""); return nil }); err != nil {
			t.Fatal(err)
		}
		if n := w.pass(); n != 0 {
			t.Fatalf("after the previous listener's lease, Dispatch read %d times, want none", n)
		}
	})
	previous := func(t *testing.T, w *interestWorld) bool {
		t.Helper()
		value, _, err := w.bucket.memBucket.Get(Key(testPR))
		if err != nil {
			t.Fatal(err)
		}
		due, err := previousDue(value, w.reader.Now())
		if err != nil {
			t.Fatal(err)
		}
		return due
	}
	t.Run("the previous reader, a subscribed record", func(t *testing.T) {
		w := newInterestWorld(t, 0, 0)
		w.scan()
		if !previous(t, w) {
			t.Fatal("the previous reader does not read a subscribed record this listener scanned")
		}
	})
	t.Run("the previous reader, a departed record", func(t *testing.T) {
		w := newInterestWorld(t, 0, 0)
		w.scan()
		delete(w.subs, testPR)
		w.advance(ScanInterval)
		w.scan()
		if previous(t, w) {
			t.Fatal("the previous reader reads a record whose last scan found no session")
		}
	})
	t.Run("the previous reader, a held record", func(t *testing.T) {
		w := newInterestWorld(t, 0, 0)
		w.scan()
		delete(w.subs, testPR)
		w.advance(PassInterval)
		if err := w.listener.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
			t.Fatal(err)
		}
		if previous(t, w) {
			t.Fatal("the previous reader reads a record whose webhook found no session")
		}
	})
	t.Run("the previous reader, an unscanned record", func(t *testing.T) {
		w := newInterestWorld(t, 0, 0)
		if err := w.listener.Observe(t.Context(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
			t.Fatal(err)
		}
		if previous(t, w) {
			t.Fatal("the previous reader reads a record no scan has written")
		}
	})
}

// oneTopic subscribes sessions to one topic, and matches a pull request's owner and repository in
// any letter case, as the listener's subscriber registry does.
type oneTopic struct {
	subject  PullRequest
	sessions []string
}

func (s oneTopic) Sessions(p PullRequest) []string {
	if strings.EqualFold(p.Owner, s.subject.Owner) && strings.EqualFold(p.Repo, s.subject.Repo) && p.Number == s.subject.Number {
		return s.sessions
	}
	return nil
}

func (s oneTopic) Subscriptions() ([]Subscription, error) {
	subject := s.subject
	subject.TopicOnly = true
	return []Subscription{{PullRequest: subject, Sessions: s.sessions}}, nil
}

// countedBucket counts the writes to each key of a bucket.
type countedBucket struct {
	*memBucket
	writes map[string]int
}

func (b *countedBucket) Create(key string, value []byte) (uint64, error) {
	b.writes[key]++
	return b.memBucket.Create(key, value)
}

func (b *countedBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.writes[key]++
	return b.memBucket.Update(key, value, last)
}

// webhookOf is GitHub's pull_request webhook body for p with action.
func webhookOf(p PullRequest, action string) map[string]any {
	number, _ := strconv.Atoi(p.Number)
	return map[string]any{"action": action, "repository": map[string]any{"name": p.Repo, "owner": map[string]any{"login": p.Owner}},
		"pull_request": map[string]any{"number": float64(number), "state": "open", "base": map[string]any{"ref": "main"}}}
}
