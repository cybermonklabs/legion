package mergestate

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// coldSubscribers is a listener's interest cache whose warm-up timed out at start (the listener
// then serves with a possibly empty cache): it holds no session and no subscription yet.
type coldSubscribers struct{}

func (coldSubscribers) Sessions(PullRequest) []string          { return nil }
func (coldSubscribers) Subscriptions() ([]Subscription, error) { return nil, nil }

// queriesNaming counts the rig's queries to GitHub that read p.
func queriesNaming(r *pacedRig, p PullRequest) int {
	n := 0
	for _, q := range r.queries {
		if q.names(p) {
			n++
		}
	}
	return n
}

// runResolving is the rig's runUntil with Dispatch's topic discovery after each pass, as
// Reader.Run runs ResolveTopics beside Pass.
func (r *pacedRig) runResolving(at time.Duration, each func()) {
	r.runUntil(at, func() {
		r.reader.ResolveTopics(r.t.Context())
		if each != nil {
			each()
		}
	})
}

func holdRecords(t *testing.T, b Bucket, held ...Record) {
	t.Helper()
	for _, rec := range held {
		if _, _, err := update(b, rec.PullRequest, true, func(current *Record) error { *current = rec; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

// A listener start owes each subscribed record one read, in RefreshSubscribed. Its scans of a
// record the refresh owed, which already holds the session, owe no second read. The first scan
// still sends each topic to discovery, which owes only a record it creates. A session that
// subscribed while the listener was down still owes one read, and so does a record the refresh
// missed because the listener could not yet see its session, as when the interest cache's warm-up
// timed out: the first scan that sees the session reads it once, even when the record holds a
// standing conflict, since a push may have changed the pull request while the listener could
// record nothing. A topic record missing from the bucket, or one holding a session that left,
// costs no second read of the record the refresh owed, also when the read finds the pull request
// closed.
func TestAListenerStartReadsEachSubscribedRecordOnce(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	warm := namespaceSubscribers{subject: canonical, session: "s1"}
	unseen := namespaceSubscribers{subject: PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1"}, session: "s1"}
	held := []string{"s1"}
	for _, tc := range []struct {
		name             string
		refresh          Subscribers
		coldScan         bool
		standing, closed bool
		marker           []string
		session          string
		reads, lookups   int
	}{
		{"a session the records hold", warm, false, false, false, held, "s1", 1, 1},
		{"control: a session that subscribed while the listener was down", warm, false, false, false, held, "s2", 2, 1},
		{"the refresh missed a session the records hold", unseen, false, false, false, held, "s1", 1, 1},
		{"the interest cache was still cold at the refresh and the next scan", coldSubscribers{}, true, false, false, held, "s1", 1, 1},
		{"the cold refresh missed a standing conflict", coldSubscribers{}, false, true, false, held, "s1", 1, 1},
		{"the topic record was missing", warm, false, false, false, nil, "s1", 1, 1},
		{"the topic record was missing and the pull request is closed", warm, false, false, true, nil, "s1", 1, 1},
		{"the topic record holds a session that left", warm, false, false, false, []string{"s1", "s9"}, "s1", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			if tc.closed {
				r.answer = func(pulls []PullRequest) (Read, error) {
					return readEach(pulls, Answer{State: "CLOSED", Head: "h", Base: "main"}), nil
				}
			}
			lookups := 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				return []PullRequest{canonical}, nil
			})
			kept := Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}}
			if tc.standing {
				kept.Standing = &Event{Head: "old-head", Base: "main"}
				kept.Told, kept.Reached, kept.Delivered = []string{"old-head"}, []string{"s1"}, map[string][]string{"old-head": {"s1"}}
			}
			holdRecords(t, r.bucket, kept)
			if tc.marker != nil {
				holdRecords(t, r.bucket, Record{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: tc.marker})
			}
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
			listener.Subscribers = tc.refresh
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runResolving(ScanInterval, nil)
			if tc.coldScan {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runResolving(2*ScanInterval, nil)
			}
			listener.Subscribers = namespaceSubscribers{subject: canonical, session: tc.session}
			for range 2 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runResolving(r.at()+ScanInterval, nil)
			}
			r.runResolving(r.at()+2*time.Minute, nil)
			if reads := queriesNaming(r, canonical); reads != tc.reads || lookups != tc.lookups {
				t.Errorf("a listener start and its next two scans read %s/%s#%s %d times and resolved its topic %d times, want %d and %d",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, tc.reads, tc.lookups)
			}
		})
	}
}

// headAnswers answers each query with the head GitHub has when the query reads it, and counts the
// reads that GitHub answered with new-head.
type headAnswers struct {
	head  string
	fresh int
}

func (h *headAnswers) read(asked []PullRequest) Read {
	if h.head == "new-head" {
		h.fresh += len(asked)
	}
	return readEach(asked, Answer{State: "OPEN", Head: h.head, Base: "main", Mergeable: Mergeable})
}

// A query that the reader sent before the listener could record webhooks can have read the head
// before a push that the listener acknowledged while its merge-state store was not ready, so with
// no debt. A start refresh that finds the record still at the sequence it listed owes a new read,
// so that query's answer cannot settle the record, and GitHub is asked again and answers the new
// head: one more read of the record, the named cost of a read in flight across the start.
func TestAStartRefreshOwesAReadThatAQueryInFlightCannotSettle(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
	listener.Subscribers = namespaceSubscribers{subject: p, session: "s1"}
	github, refreshed := &headAnswers{head: "old-head"}, false
	r.answer = func(asked []PullRequest) (Read, error) {
		read := github.read(asked)
		if !refreshed {
			// The query read old-head. GitHub takes a push to new-head, which the listener
			// acknowledges with no debt while its store is not ready; then the store opens and the
			// listener starts, before the query's answer is written.
			refreshed, github.head = true, "new-head"
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Error(err)
			}
		}
		return read, nil
	}
	r.runResolving(2*time.Minute, nil)
	if !refreshed {
		t.Fatal("control: the reader sent no query, so no refresh ran while a read was in flight")
	}
	if reads := queriesNaming(r, p); reads != 2 || github.fresh != 1 || r.record(p).Owed {
		t.Errorf("a start refresh during a read of old-head cost %d reads of %s/%s#%s, %d of them answered with new-head, and left it owed=%t, want 2 reads, 1 of new-head, and the record settled",
			reads, p.Owner, p.Repo, p.Number, github.fresh, r.record(p).Owed)
	}
}

// After a start whose refresh could not see the record's session, the first scan that sees it
// finds the record still at the sequence the start listed and a query for it in flight, which can
// have read the head before a push the listener acknowledged with no debt. The scan owes a new
// read, so that answer cannot settle the record, and GitHub is asked again for the new head.
func TestAFirstScanAfterAColdStartOwesAReadThatAQueryInFlightCannotSettle(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now, listener.Subscribers = r.bucket, func() time.Time { return r.now }, coldSubscribers{}
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	listener.Subscribers = namespaceSubscribers{subject: p, session: "s1"}
	github, scanned := &headAnswers{head: "old-head"}, false
	r.answer = func(asked []PullRequest) (Read, error) {
		read := github.read(asked)
		if !scanned {
			scanned, github.head = true, "new-head"
			if err := listener.Scan(); err != nil {
				t.Error(err)
			}
		}
		return read, nil
	}
	r.runResolving(2*time.Minute, nil)
	if !scanned {
		t.Fatal("control: the reader sent no query, so no scan ran while a read was in flight")
	}
	if reads := queriesNaming(r, p); reads != 2 || github.fresh != 1 || r.record(p).Owed {
		t.Errorf("the first scan after a cold start, during a read of old-head, cost %d reads of %s/%s#%s, %d of them answered with new-head, and left it owed=%t, want 2 reads, 1 of new-head, and the record settled",
			reads, p.Owner, p.Repo, p.Number, github.fresh, r.record(p).Owed)
	}
}

// A start refresh retried after a partial failure skips the records it already owed in this
// process: each subscribed record is read once.
func TestARetriedStartRefreshReadsEachRecordOnce(t *testing.T) {
	t.Parallel()
	pulls := pullsOf("acme", 2)
	r := newPacedRig(t)
	for _, p := range pulls {
		holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	}
	listener, _, _ := newTestListener(staticSubscribers{pulls[0]: {"s1"}, pulls[1]: {"s1"}})
	listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
	r.bucket.left = 2
	if err := listener.RefreshSubscribed(t.Context()); err == nil {
		t.Fatal("control: the bucket refused no write, so the refresh did not fail part-way")
	}
	r.bucket.lost = false
	r.runResolving(time.Minute, nil)
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(3*time.Minute, nil)
	for _, p := range pulls {
		if reads := queriesNaming(r, p); reads != 1 {
			t.Errorf("a start refresh retried after a partial failure read %s/%s#%s %d times, want 1", p.Owner, p.Repo, p.Number, reads)
		}
	}
}

// A start refresh of one record leaves its topic to discovery. acme/site.io and acme/site_io share
// one topic: when site_io becomes available to the App while the listener is down, the first scan's
// discovery finds and reads it once, and does not read the refreshed site.io again. The scans after
// it, which first see the site_io record discovery made, read neither again.
func TestAStartRefreshLeavesASharedTopicToDiscovery(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	known := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	lookups := 0
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		return []PullRequest{known, added}, nil
	})
	holdRecords(t, r.bucket,
		Record{PullRequest: known, Base: "main", OwedSeq: 1, Observed: []string{"s1"}},
		Record{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}})
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
	listener.Subscribers = namespaceSubscribers{subject: topic, session: "s1"}
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(ScanInterval, nil)
	scans, next := 0, r.at()
	r.runResolving(r.at()+3*time.Minute, func() {
		if r.at() >= next {
			scans++
			next = r.at() + ScanInterval
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
	})
	if scans < 2 {
		t.Fatalf("control: the listener scanned %d times, want at least two scans", scans)
	}
	if k, a := queriesNaming(r, known), queriesNaming(r, added); k != 1 || a != 1 || lookups != 1 {
		t.Errorf("a start and its %d scans read acme/site.io#1 %d times and acme/site_io#1 %d times, and resolved their topic %d times, want 1, 1 and 1", scans, k, a, lookups)
	}
}

// A session that leaves long enough for its topic record to expire, and then subscribes again with
// the same session ID, gets one fresh read: the pull request may have changed while nobody was
// subscribed, and no webhook debt need have survived. The record still holds the session from its
// first subscription, so only the lapsed interest shows the return.
func TestASessionThatReturnsAfterItsTopicExpiredIsReadAgain(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		return []PullRequest{canonical}, nil
	})
	holdRecords(t, r.bucket,
		Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}},
		Record{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}})
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
	subscribed := namespaceSubscribers{subject: topic, session: "s1"}
	listener.Subscribers = subscribed
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(ScanInterval, nil)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.runResolving(r.at()+2*time.Minute, nil)
	if reads := queriesNaming(r, canonical); reads != 1 {
		t.Fatalf("control: the start read %s/%s#%s %d times, want 1", canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
	listener.Subscribers = staticSubscribers{}
	for range 4 {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the topic record of the session that left did not expire: %v", err)
	}
	listener.Subscribers = subscribed
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.runResolving(r.at()+2*time.Minute, nil)
	if reads := queriesNaming(r, canonical); reads != 2 {
		t.Errorf("a session that returned after its topic record expired left %s/%s#%s read %d times in all, want 2: one at the start and one on its return",
			canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
}

// hookBucket is the listener's merge-state bucket with Dispatch's reader and a lost connection
// acting between the listener's steps: it runs wrote after each write it stores and listed after
// each listing, refuses the next refuse[key] writes of a key, a create or an update, and refuses
// everything while down.
type hookBucket struct {
	Bucket
	wrote  func(key string)
	listed func()
	refuse map[string]int
	down   bool
}

func (b *hookBucket) Get(key string) ([]byte, uint64, error) {
	if b.down {
		return nil, 0, errLost
	}
	return b.Bucket.Get(key)
}

func (b *hookBucket) Create(key string, value []byte) (uint64, error) {
	if b.down || b.refuse[key] > 0 {
		if !b.down {
			b.refuse[key]--
		}
		return 0, errLost
	}
	revision, err := b.Bucket.Create(key, value)
	if err == nil && b.wrote != nil {
		b.wrote(key)
	}
	return revision, err
}

func (b *hookBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if b.down || b.refuse[key] > 0 {
		if !b.down {
			b.refuse[key]--
		}
		return 0, errLost
	}
	revision, err := b.Bucket.Update(key, value, last)
	if err == nil && b.wrote != nil {
		b.wrote(key)
	}
	return revision, err
}

func (b *hookBucket) Delete(key string, revision uint64) error {
	if b.down {
		return errLost
	}
	return b.Bucket.Delete(key, revision)
}

func (b *hookBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if b.down {
		return errLost
	}
	err := b.Bucket.Scan(ctx, filter, visit)
	if err == nil && b.listed != nil {
		b.listed()
	}
	return err
}

// topicSubscribers subscribes sessions to the topic of subject, as the listener's interest cache
// does.
type topicSubscribers struct {
	subject  PullRequest
	sessions []string
}

func (s topicSubscribers) Sessions(p PullRequest) []string {
	if Topic(p) == Topic(s.subject) {
		return s.sessions
	}
	return nil
}

// gapSubscribers is topicSubscribers whose lookup of a record's sessions finds none the next miss
// times, as a lookup that reads the interest cache in a gap can, while the listing of the
// subscriptions and the lookup of the topic record's sessions still find them.
type gapSubscribers struct {
	topicSubscribers
	miss int
}

func (s *gapSubscribers) Sessions(p PullRequest) []string {
	if !p.TopicOnly && s.miss > 0 {
		s.miss--
		return nil
	}
	return s.topicSubscribers.Sessions(p)
}

func (s topicSubscribers) Subscriptions() ([]Subscription, error) {
	topic := s.subject
	topic.TopicOnly = true
	return []Subscription{{PullRequest: topic, Sessions: s.sessions}}, nil
}

// startedListener starts a listener on r's bucket behind a hookBucket, with s1 subscribed to the
// topic of canonical, which the bucket holds with its resolved topic record. It refreshes and
// scans every ScanInterval for two minutes, and checks that the start read the record and
// resolved its topic once each.
func startedListener(t *testing.T, r *pacedRig, canonical PullRequest, lookups *int) (*Listener, *hookBucket, func(time.Duration)) {
	t.Helper()
	topic := canonical
	topic.TopicOnly = true
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		*lookups++
		return []PullRequest{canonical}, nil
	})
	holdRecords(t, r.bucket,
		Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}},
		Record{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
	scansUntil := func(at time.Duration) {
		t.Helper()
		for r.at() < at {
			r.runResolving(r.at()+ScanInterval, nil)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	scansUntil(2 * time.Minute)
	if reads := queriesNaming(r, canonical); reads != 1 || *lookups != 1 {
		t.Fatalf("control: the start read %s/%s#%s %d times and resolved its topic %d times, want 1 and 1",
			canonical.Owner, canonical.Repo, canonical.Number, reads, *lookups)
	}
	return listener, hooked, scansUntil
}

// A scan writes the topic record, then each record of the topic. Discovery, which Dispatch runs
// once the topic record owes it, changes neither the sessions nor the lease of a record that
// exists, so it cannot hide from a scan that a session joined or returned, also when the session
// joined between the scan of the topic record and the scan of the record, which read the interest
// cache apart. A session that joins is read once; a session that returns after its topic record
// expired is read once again, also when the first write of its record failed and the next scan
// retried it, and also when the scan's lookup of the record's sessions missed the session once
// while the listing and the topic record's lookup found it, with no topic record or with one that
// already holds the record's return from a failed write. The topic record then holds no return
// still owed.
func TestDiscoveryCannotHideASessionThatJoinedOrReturned(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name                           string
		returns, refused, between, gap bool
	}{
		{"a session joins and discovery runs right after the topic record is written", false, false, false, false},
		{"a session returns and discovery runs right after the topic record is written", true, false, false, false},
		{"a session returns and the first write of its record fails", true, true, false, false},
		{"a session joins between the scan of the topic record and the scan of the record", false, false, true, false},
		{"a session returns and the record's lookup misses it once, with no topic record", true, false, false, true},
		{"a session returns, the first write of its record fails, and the record's lookup then misses it once", true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			listener, hooked, scansUntil := startedListener(t, r, canonical, &lookups)
			sessions, came := []string{"s1", "s2"}, "joined"
			if tc.returns {
				listener.Subscribers = staticSubscribers{}
				scansUntil(r.at() + 4*ScanInterval)
				if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("control: the topic record of the session that left did not expire: %v", err)
				}
				sessions, came = []string{"s1"}, "returned"
			}
			live := &topicSubscribers{subject: topic, sessions: sessions}
			if tc.between {
				live.sessions = []string{"s1"}
			}
			listener.Subscribers = live
			r.runResolving(r.at()+ScanInterval, nil)
			if tc.refused {
				hooked.refuse[Key(canonical)] = 1
				if err := listener.Scan(); err == nil {
					t.Fatal("control: the bucket refused no write, so the scan did not fail")
				}
			}
			switch {
			case tc.gap:
				if tc.refused && !slices.Contains(r.record(topic).Returned, Key(canonical)) {
					t.Fatalf("control: the topic record %+v does not hold the return of %s/%s#%s after its write failed", r.record(topic), canonical.Owner, canonical.Repo, canonical.Number)
				}
				listener.Subscribers = &gapSubscribers{topicSubscribers: *live, miss: 1}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				if _, _, err := r.bucket.Get(Key(topic)); err != nil {
					t.Fatalf("control: the scan whose lookup of the record missed the session wrote no topic record: %v", err)
				}
				listener.Subscribers = live
			case tc.refused:
			default:
				hooked.wrote = func(key string) {
					if key != Key(topic) {
						return
					}
					hooked.wrote = nil
					if tc.between {
						// The topic record, written before s2 joined, owes no discovery in this
						// scan; the next scan's does.
						live.sessions = []string{"s1", "s2"}
						return
					}
					for before, passes := lookups, 0; lookups == before && passes < 10; passes++ {
						r.now = r.now.Add(PassInterval)
						r.reader.ResolveTopics(t.Context())
					}
				}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				want := 2
				if tc.between {
					want = 1
				}
				if lookups != want {
					t.Fatalf("control: discovery ran %d times in all, want %d: once at the start, and once inside the scan unless s2 joined after the topic record was written", lookups, want)
				}
			}
			scansUntil(r.at() + 2*time.Minute)
			if reads := queriesNaming(r, canonical); reads != 2 {
				t.Errorf("a start and a session that %s read %s/%s#%s %d times in all, want 2",
					came, canonical.Owner, canonical.Repo, canonical.Number, reads)
			}
			if left := r.record(topic).Returned; len(left) != 0 {
				t.Errorf("after the return was read, the topic record still holds the returns %v", left)
			}
		})
	}
}

// A read owed at the start's first listing does not cover the start: its query may have read the
// pull request before a push that the listener acknowledged while it could record nothing. The
// start owes each listed canonical record a read at a new sequence, once, at the refresh or at the
// first scan that sees its session. A read owed at the listing that settles before that costs one
// more read. A topic record whose discovery was pending at that listing is not covered either,
// since that discovery's catalog can predate the start: the first scan sends the topic to
// discovery again, one lookup more than the start needs when the catalog did not change. The
// refresh renews the lease of each subscribed record it lists, so an owed record whose lease lapsed
// while the listener was down is read at the start, before the first scan.
func TestAReadOwedAtTheStartListingDoesNotCoverTheStart(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name                                   string
		cold, settleInRefresh, pending, lapsed bool
		early, reads                           int
	}{
		{"the read settles between the refresh's listing and its write", false, true, false, false, 2, 2},
		{"the read settles after a cold refresh, before the first scan", true, false, false, false, 1, 2},
		{"discovery finishes after the listing, before the first scan", false, false, true, false, 1, 1},
		{"the lease of the owed record lapsed while the listener was down", false, false, false, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				return []PullRequest{canonical}, nil
			})
			lease := ms(r.now.Add(3 * ScanInterval))
			kept := Record{PullRequest: canonical, Base: "main", Owed: !tc.pending, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: lease}
			if tc.lapsed {
				kept.InterestUntil = ms(r.now.Add(-time.Minute))
			}
			marker := Record{PullRequest: topic, Owed: true, OwedSeq: 1, Resolved: !tc.pending, Observed: []string{"s1"}, InterestUntil: lease}
			holdRecords(t, r.bucket, kept, marker)
			hooked := &hookBucket{Bucket: r.bucket}
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
			warm := namespaceSubscribers{subject: canonical, session: "s1"}
			listener.Subscribers = warm
			if tc.cold {
				listener.Subscribers = coldSubscribers{}
			}
			if tc.settleInRefresh {
				hooked.listed = func() {
					hooked.listed = nil
					for range 10 {
						if !r.record(canonical).Owed {
							return
						}
						r.pass()
					}
					t.Fatal("control: the read did not settle between the refresh's listing and its write")
				}
			}
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runResolving(ScanInterval, nil)
			if reads := queriesNaming(r, canonical); reads != tc.early || r.record(canonical).Owed {
				t.Fatalf("the start read %s/%s#%s %d times before its first scan and left it owed=%t, want %d reads and the record settled",
					canonical.Owner, canonical.Repo, canonical.Number, reads, r.record(canonical).Owed, tc.early)
			}
			if tc.pending && (lookups != 1 || !r.record(topic).Resolved) {
				t.Fatalf("control: discovery ran %d times before the first scan and left the topic resolved=%t, want 1 and true", lookups, r.record(topic).Resolved)
			}
			listener.Subscribers = warm
			for range 2 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runResolving(r.at()+ScanInterval, nil)
			}
			r.runResolving(r.at()+2*time.Minute, nil)
			wantLookups := 1
			if tc.pending {
				wantLookups = 2
			}
			if reads := queriesNaming(r, canonical); reads != tc.reads || lookups != wantLookups {
				t.Errorf("a start and its next two scans read %s/%s#%s %d times and resolved its topic %d times, want %d and %d",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, tc.reads, wantLookups)
			}
		})
	}
}

// A listener that loses its NATS connection and gets it back in the same process makes no
// merge-state debt and asks GitHub nothing, also when the outage outlasted the leases of the
// record and its topic record and the first writes of both after the reconnect failed: a
// subscribed topic record stays in the bucket, so the next scan does not take the session for one
// that returned.
func TestANATSReconnectOwesNoRead(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	lookups := 0
	listener, hooked, scansUntil := startedListener(t, r, canonical, &lookups)
	r.reader.Bucket = func() (Bucket, error) { return hooked, nil }
	owed := r.record(canonical).OwedSeq
	hooked.down = true
	for range 6 {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := listener.Scan(); err == nil {
			t.Fatal("control: a scan during the outage succeeded")
		}
	}
	hooked.down = false
	topic := canonical
	topic.TopicOnly = true
	hooked.refuse[Key(canonical)], hooked.refuse[Key(topic)] = 1, 1
	r.runResolving(r.at()+ScanInterval, nil)
	if err := listener.Scan(); err == nil {
		t.Fatal("control: the bucket refused no write after the reconnect, so the scan did not fail")
	}
	scansUntil(r.at() + 3*time.Minute)
	if reads, seq := queriesNaming(r, canonical), r.record(canonical).OwedSeq; reads != 1 || seq != owed || lookups != 1 {
		t.Errorf("a NATS reconnect left %s/%s#%s read %d times and resolved its topic %d times in all, and moved its owed sequence from %d to %d, want 1, 1 and no move",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, owed, seq)
	}
}

// A discovery that took its catalog while the listener was down can miss a repository that became
// available behind the topic since. A start does not count such a discovery, pending at its first
// listing, as covering the topic: its first scan sends the topic to discovery again, so the
// repository is found and read, also when the old discovery is still running at that scan.
func TestAStartFindsARepositoryAnOlderDiscoveryMissed(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	known := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	for _, tc := range []struct {
		name    string
		running bool
	}{
		{"the old discovery finishes before the first scan", false},
		{"the old discovery is still running at the first scan", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lease := ms(r.now.Add(3 * ScanInterval))
			holdRecords(t, r.bucket,
				Record{PullRequest: known, Base: "main", OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: lease},
				Record{PullRequest: topic, Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: lease})
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
			listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
			catalog, lookups := []PullRequest{known}, 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				old := catalog
				if lookups == 1 {
					// The old discovery holds its catalog. acme/site_io becomes available to the App,
					// and the listener starts.
					catalog = []PullRequest{known, added}
					if err := listener.RefreshSubscribed(t.Context()); err != nil {
						t.Fatal(err)
					}
					if tc.running {
						if err := listener.Scan(); err != nil {
							t.Fatal(err)
						}
					}
				}
				return old, nil
			})
			r.runResolving(ScanInterval, nil)
			if lookups == 0 {
				t.Fatal("control: the old discovery did not run, so the listener did not start during it")
			}
			for range 6 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runResolving(r.at()+ScanInterval, nil)
			}
			if k, a := queriesNaming(r, known), queriesNaming(r, added); k != 1 || a != 1 || lookups != 2 {
				t.Errorf("a start during an old discovery read acme/site.io#1 %d times and acme/site_io#1 %d times, and resolved their topic %d times, want 1, 1 and 2", k, a, lookups)
			}
		})
	}
}

// A start whose bucket holds no topic record, and whose first scan runs only after the lease of
// the record the start read has lapsed (for example after a NATS cut), reads the record a second
// time with no change of session: a missing topic record and a lapsed lease are what a session
// that returned shows. This is a named limit of the change, and the test pins its count at 2 so
// that a change in it is seen. When the bucket refuses to make the topic record in that scan and
// in the next, which also runs only after the record's lease lapsed, no scan owes the return until
// one makes the topic record, which owes it once: still 2 reads, and the topic is discovered once
// the topic record is made.
func TestADelayedFirstScanAfterAStartWithNoTopicRecordReadsAgain(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name    string
		refused int
	}{
		{"the first scan makes the topic record", 0},
		{"the bucket refuses to make the topic record in two scans that each run after the lease lapsed", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				return []PullRequest{canonical}, nil
			})
			holdRecords(t, r.bucket, Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
			hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{Key(topic): tc.refused}}
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
			listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runResolving(4*ScanInterval, nil)
			if reads := queriesNaming(r, canonical); reads != 1 || r.record(canonical).Owed {
				t.Fatalf("control: the start read %s/%s#%s %d times before the first scan and left it owed=%t, want 1 read and the record settled",
					canonical.Owner, canonical.Repo, canonical.Number, reads, r.record(canonical).Owed)
			}
			for range tc.refused {
				if err := listener.Scan(); err == nil {
					t.Fatal("control: the bucket made the topic record")
				}
				r.runResolving(r.at()+3*ScanInterval+PassInterval, nil)
				if r.record(canonical).Owed {
					t.Fatalf("control: the read of %s/%s#%s did not settle before the next scan", canonical.Owner, canonical.Repo, canonical.Number)
				}
			}
			for range 4 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runResolving(r.at()+ScanInterval, nil)
			}
			if reads := queriesNaming(r, canonical); reads != 2 || lookups != 1 || !r.record(topic).Resolved {
				t.Errorf("a first scan delayed past the lease after a start with no topic record left %s/%s#%s read %d times in all and its topic resolved %d times (resolved=%t), want 2 reads, the start's and the delayed scan's, and 1 discovery",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, r.record(topic).Resolved)
			}
		})
	}
}

// A start with no topic record whose first scan cannot make one, because the bucket refuses or the
// lookup of the topic's sessions finds none in that instant, or whose first scan lists the bucket
// but not yet a subscription of the topic, makes it at a later scan. That scan owes each record of
// the topic its return read, as every scan after the start's first that makes a topic record does,
// also when the record's lease is live: one more read of a record the start read, at most once for
// each topic record that the start's first scan did not make. This is a named limit of the change,
// and the test pins its count at 2 so that a change in it is seen. On main the first scan that
// lists the topic reads the record again anyway, and the discovery of the new topic record owes it
// a read once more.
func TestATopicRecordTheFirstScanCouldNotMakeCostsOneMoreRead(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name  string
		first string
	}{
		{"the bucket refuses to make the topic record", "refused"},
		{"the lookup of the topic's sessions finds none", "gap"},
		{"the first scan lists no subscription of the topic", "unlisted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				return []PullRequest{canonical}, nil
			})
			holdRecords(t, r.bucket, Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
			hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
			live := topicSubscribers{subject: topic, sessions: []string{"s1"}}
			listener.Subscribers = live
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runResolving(ScanInterval, nil)
			if reads := queriesNaming(r, canonical); reads != 1 || r.record(canonical).Owed {
				t.Fatalf("control: the start read %s/%s#%s %d times before the first scan and left it owed=%t, want 1 read and the record settled",
					canonical.Owner, canonical.Repo, canonical.Number, reads, r.record(canonical).Owed)
			}
			switch tc.first {
			case "refused":
				hooked.refuse[Key(topic)] = 1
				if err := listener.Scan(); err == nil {
					t.Fatal("control: the bucket made the topic record")
				}
			case "gap":
				listener.Subscribers = &topicGapSubscribers{topicSubscribers: live, miss: 1}
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			case "unlisted":
				listed := false
				hooked.listed = func() { listed = true }
				listener.Subscribers = staticSubscribers{}
				if err := listener.Scan(); err != nil || !listed {
					t.Fatalf("control: the first scan listed the bucket %t, with the error %v, want a listing and no error", listed, err)
				}
				hooked.listed = nil
			}
			listener.Subscribers = live
			if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("control: the first scan made the topic record: %v", err)
			}
			for range 4 {
				r.runResolving(r.at()+ScanInterval, nil)
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			r.runResolving(r.at()+ScanInterval, nil)
			if reads := queriesNaming(r, canonical); reads != 2 || lookups != 1 || !r.record(topic).Resolved {
				t.Errorf("a start whose first scan could not make the topic record left %s/%s#%s read %d times in all and its topic resolved %d times (resolved=%t), want 2 reads, the start's and the return the next scan owed when it made the topic record, and 1 discovery",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, r.record(topic).Resolved)
			}
		})
	}
}

// A scan that owed a returned record its read, but could not then drop the record from the topic
// record, leaves it there. The record holds the incarnation of the topic record whose return it was
// owed, so the next scan owes it no second read, and drops it.
func TestAReturnTheTopicRecordCouldNotDropIsReadOnce(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	listener, hooked, scansUntil := startedListener(t, r, canonical, &lookups)
	listener.Subscribers = staticSubscribers{}
	scansUntil(r.at() + 4*ScanInterval)
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the topic record of the session that left did not expire: %v", err)
	}
	listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
	hooked.wrote = func(key string) {
		if key == Key(canonical) {
			hooked.wrote = nil
			hooked.refuse[Key(topic)] = 1
		}
	}
	r.runResolving(r.at()+ScanInterval, nil)
	if err := listener.Scan(); err == nil {
		t.Fatal("control: the bucket refused no write of the topic record after the record's")
	}
	if returned := r.record(topic).Returned; !slices.Contains(returned, Key(canonical)) {
		t.Fatalf("control: the topic record holds the returns %v, want the return of %s/%s#%s that the scan could not drop", returned, canonical.Owner, canonical.Repo, canonical.Number)
	}
	r.runResolving(r.at()+time.Minute, nil)
	scansUntil(r.at() + 2*time.Minute)
	if reads := queriesNaming(r, canonical); reads != 2 {
		t.Errorf("a return the scan could not drop from the topic record left %s/%s#%s read %d times in all, want 2: the start's and the return's",
			canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
	if left := r.record(topic).Returned; len(left) != 0 {
		t.Errorf("after the return was read, the topic record still holds the returns %v", left)
	}
}

// A failed write of one record of a topic does not keep the topic record missing: the scan makes the
// topic record first and keeps in it the record whose return it could not write, so later scans owe
// that record its return read and take no other record for one whose session returned. A start
// with no topic record whose first scan runs after the lease of the record it read still reads that
// record once more (TestADelayedFirstScanAfterAStartWithNoTopicRecordReadsAgain), but later scans
// delayed past its lease do not, and the failing record is read once when its writes succeed again.
func TestASiblingWriteFailureRepeatsNoReadOfAWrittenRecord(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	served := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	failing := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	lookups := 0
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		return []PullRequest{served, failing}, nil
	})
	holdRecords(t, r.bucket,
		Record{PullRequest: served, Base: "main", OwedSeq: 1, Observed: []string{"s1"}},
		Record{PullRequest: failing, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(ScanInterval, nil)
	reads := func() (int, int) { return queriesNaming(r, served), queriesNaming(r, failing) }
	if s, f := reads(); s != 1 || f != 1 {
		t.Fatalf("control: the start read acme/site.io#1 %d times and acme/site_io#1 %d times, want 1 and 1", s, f)
	}
	hooked.refuse[Key(failing)] = 1 << 20
	failedScan := func() {
		t.Helper()
		if err := listener.Scan(); err == nil {
			t.Fatal("control: the bucket refused no write of acme/site_io#1")
		}
	}
	for range 2 {
		// This scan runs only after the lease of acme/site.io#1 lapsed.
		r.runResolving(r.at()+3*ScanInterval+PassInterval, nil)
		failedScan()
	}
	for range 3 {
		r.runResolving(r.at()+ScanInterval, nil)
		failedScan()
	}
	r.runResolving(r.at()+ScanInterval, nil)
	if s, f := reads(); s != 2 || f != 1 {
		t.Errorf("two delayed scans and three on time while acme/site_io#1 could not be written read acme/site.io#1 %d times and acme/site_io#1 %d times in all, want 2 (the start's read and the first delayed scan's, with no topic record yet) and 1", s, f)
	}
	hooked.refuse[Key(failing)] = 0
	for range 3 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		r.runResolving(r.at()+ScanInterval, nil)
	}
	if s, f := reads(); s != 2 || f != 2 || lookups != 1 {
		t.Errorf("once acme/site_io#1 could be written again, acme/site.io#1 was read %d times and acme/site_io#1 %d times in all, and their topic resolved %d times, want 2, 2 and 1", s, f, lookups)
	}
}

// A failed write of a record that exists holds back neither the topic record nor its discovery:
// while every write of acme/site.io#1 fails, discovery finds acme/site_io#1, which has no record
// yet, makes its record with the topic's session and lease, and the reader reads it.
func TestAFailedRecordWriteHoldsBackNoDiscoveryOfAnotherRepository(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	known := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		return []PullRequest{known, added}, nil
	})
	holdRecords(t, r.bucket, Record{PullRequest: known, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{Key(known): 1 << 20}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
	if err := listener.RefreshSubscribed(t.Context()); err == nil {
		t.Fatal("control: the bucket refused no write of acme/site.io#1 at the start")
	}
	for range 4 {
		if err := listener.Scan(); err == nil {
			t.Fatal("control: the bucket refused no write of acme/site.io#1")
		}
		r.runResolving(r.at()+ScanInterval, nil)
	}
	if reads := queriesNaming(r, added); reads != 1 {
		t.Errorf("while every write of acme/site.io#1 failed, GitHub read acme/site_io#1, which only discovery could find, %d times, want 1", reads)
	}
}

// A session that leaves until a scan removes its topic record, and comes back before the lease of
// the topic's record lapses, is read again: the removal of the topic record shows the return. Two
// refused writes of the topic record, while the scans still wrote the record, leave the topic
// record's lease a minute shorter than the record's, so the topic record is removed while the
// record's lease is live. On main, discovery owes the record that read when the scan makes the
// topic record again; here discovery leaves an existing record as it is.
func TestAReturnIsReadWhenItsTopicRecordWasRemovedBeforeTheRecordLeaseLapsed(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	listener, hooked, scansUntil := startedListener(t, r, canonical, &lookups)
	hooked.refuse[Key(topic)] = 2
	for range 2 {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := listener.Scan(); err == nil {
			t.Fatal("control: the bucket refused no write of the topic record")
		}
	}
	listener.Subscribers = staticSubscribers{}
	r.runResolving(r.at()+ScanInterval, nil)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the scan after the session left kept its topic record: %v", err)
	}
	listener.Subscribers = topicSubscribers{subject: topic, sessions: []string{"s1"}}
	r.runResolving(r.at()+ScanInterval, nil)
	if lease := r.record(canonical).InterestUntil; ms(r.now) >= lease {
		t.Fatalf("control: the lease of %s/%s#%s ended at %d, before the session came back at %d",
			canonical.Owner, canonical.Repo, canonical.Number, lease, ms(r.now))
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	scansUntil(r.at() + 2*time.Minute)
	if reads := queriesNaming(r, canonical); reads != 2 {
		t.Errorf("a session that came back after its topic record was removed, while the lease of %s/%s#%s was live, left it read %d times in all, want 2: the start's and the return's",
			canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
}

// A session that came back once while the bucket refused to make its topic record, then left again
// for longer than the record's lease, and came back again, is read after its second return. It
// does not matter whether the listener's scans could list the bucket while the session was away, or
// ran at all: on main the read is owed when the scan makes the topic record, after the second
// return.
func TestASecondReturnIsReadAfterTheTopicRecordCouldNotBeMade(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name     string
		unlisted bool
	}{
		{"the scans cannot list the bucket while the session is away", true},
		{"no scan runs while the session is away", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			listener, hooked, scansUntil := startedListener(t, r, canonical, &lookups)
			subscribed := topicSubscribers{subject: topic, sessions: []string{"s1"}}
			listener.Subscribers = staticSubscribers{}
			scansUntil(r.at() + 4*ScanInterval)
			if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("control: the topic record of the session that left did not expire: %v", err)
			}
			listener.Subscribers = subscribed
			hooked.refuse[Key(topic)] = 1
			r.runResolving(r.at()+ScanInterval, nil)
			if err := listener.Scan(); err == nil {
				t.Fatal("control: the bucket made the topic record at the first return")
			}
			if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("control: the bucket holds a topic record after it refused to make one: %v", err)
			}
			r.runResolving(r.at()+time.Minute, nil)
			listener.Subscribers = staticSubscribers{}
			if tc.unlisted {
				hooked.down = true
				for range 4 {
					r.runResolving(r.at()+ScanInterval, nil)
					if err := listener.Scan(); err == nil {
						t.Fatal("control: a scan listed the bucket while it was down")
					}
				}
				hooked.down = false
			} else {
				r.runResolving(r.at()+4*ScanInterval, nil)
			}
			before := queriesNaming(r, canonical)
			listener.Subscribers = subscribed
			scansUntil(r.at() + 2*time.Minute)
			if after := queriesNaming(r, canonical) - before; after != 1 {
				t.Errorf("after the session came back a second time, GitHub read %s/%s#%s %d times, want 1",
					canonical.Owner, canonical.Repo, canonical.Number, after)
			}
		})
	}
}

// topicGapSubscribers is topicSubscribers whose lookup of the topic record's sessions finds none the
// next miss times, as a lookup that reads the interest cache in a gap can, while the listing of the
// subscriptions and the lookup of each record's sessions still find them.
type topicGapSubscribers struct {
	topicSubscribers
	miss int
}

func (s *topicGapSubscribers) Sessions(p PullRequest) []string {
	if p.TopicOnly && s.miss > 0 {
		s.miss--
		return nil
	}
	return s.topicSubscribers.Sessions(p)
}

// A start with no topic record, whose scans each run after the lease of the record lapsed while the
// bucket refuses to make the topic record, with a scan between them whose lookup of the topic's
// sessions found none in that instant, reads the record no more often than main before the topic
// record is made: main reads it twice by then, the start's read and the first scan's. Once the
// topic record is made, its return is read once.
func TestATopicLookupGapRepeatsNoReturnReadWhileTheTopicRecordCannotBeMade(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		return []PullRequest{canonical}, nil
	})
	holdRecords(t, r.bucket, Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	live := topicSubscribers{subject: topic, sessions: []string{"s1"}}
	listener.Subscribers = live
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(4*ScanInterval, nil)
	if reads := queriesNaming(r, canonical); reads != 1 || r.record(canonical).Owed {
		t.Fatalf("control: the start read %s/%s#%s %d times before the first scan and left it owed=%t, want 1 read and the record settled",
			canonical.Owner, canonical.Repo, canonical.Number, reads, r.record(canonical).Owed)
	}
	refused := func() {
		t.Helper()
		hooked.refuse[Key(topic)] = 1
		if err := listener.Scan(); err == nil {
			t.Fatal("control: the bucket made the topic record")
		}
		r.runResolving(r.at()+3*ScanInterval+PassInterval, nil)
	}
	refused()
	listener.Subscribers = &topicGapSubscribers{topicSubscribers: live, miss: 1}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the scan whose lookup of the topic's sessions found none made the topic record: %v", err)
	}
	listener.Subscribers = live
	r.runResolving(r.at()+3*ScanInterval+PassInterval, nil)
	refused()
	if reads := queriesNaming(r, canonical); reads > 2 {
		t.Errorf("before the topic record was made, GitHub read %s/%s#%s %d times, want at most 2, as main",
			canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
	for range 4 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		r.runResolving(r.at()+ScanInterval, nil)
	}
	if reads := queriesNaming(r, canonical); reads != 2 || lookups != 1 || !r.record(topic).Resolved {
		t.Errorf("once the topic record was made, GitHub had read %s/%s#%s %d times in all and the topic was resolved %d times (resolved=%t), want 2 reads, the start's and the return's, and 1 discovery",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, r.record(topic).Resolved)
	}
}

// A session that comes back while the bucket refuses to make its topic record is read at once when
// discovery made the record of the topic after the start and no scan of this listener wrote it
// before the session left: main's first scan of the record owes it that read. Once the topic record
// is made, the record is read once more, as main's discovery of the new topic record owes it.
func TestAReturnWhileTheTopicRecordCannotBeMadeReadsARecordNoScanWrote(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		return []PullRequest{canonical}, nil
	})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	subscribed := topicSubscribers{subject: topic, sessions: []string{"s1"}}
	listener.Subscribers = subscribed
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	listener.Subscribers = staticSubscribers{}
	r.runResolving(ScanInterval, nil)
	if reads := queriesNaming(r, canonical); reads != 1 || lookups != 1 || r.record(canonical).Owed {
		t.Fatalf("control: discovery made %s/%s#%s and GitHub read it %d times, the topic resolved %d times, and the record owed=%t, want 1 read, 1 discovery and the record settled",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, r.record(canonical).Owed)
	}
	for r.at() < 5*ScanInterval {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the topic record of the session that left was not removed: %v", err)
	}
	if lease := r.record(canonical).InterestUntil; ms(r.now) < lease {
		t.Fatalf("control: the lease of %s/%s#%s ends at %d, after the session comes back at %d",
			canonical.Owner, canonical.Repo, canonical.Number, lease, ms(r.now))
	}
	listener.Subscribers = subscribed
	hooked.refuse[Key(topic)] = 1 << 20
	for range 3 {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := listener.Scan(); err == nil {
			t.Fatal("control: the bucket made the topic record")
		}
	}
	r.runResolving(r.at()+ScanInterval, nil)
	if reads := queriesNaming(r, canonical); reads != 2 || r.record(canonical).Owed {
		t.Errorf("a session that came back while the bucket refused to make its topic record left %s/%s#%s read %d times in all and owed=%t, want 2 reads, discovery's and the return's, and the record settled",
			canonical.Owner, canonical.Repo, canonical.Number, reads, r.record(canonical).Owed)
	}
	hooked.refuse[Key(topic)] = 0
	for range 4 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		r.runResolving(r.at()+ScanInterval, nil)
	}
	if reads := queriesNaming(r, canonical); reads != 3 || lookups != 2 {
		t.Errorf("once the topic record was made, GitHub had read %s/%s#%s %d times in all and the topic was resolved %d times, want 3 reads, as on main (discovery's, the return's and the one the new topic record owes), and 2 discoveries",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups)
	}
}

// spellingSubscribers lists its subscriptions, whose topics spell one repository in other letter
// cases, and finds for any record of that topic the sessions of each, as the listener's interest
// cache does (SameTopic).
type spellingSubscribers []Subscription

func (s spellingSubscribers) Sessions(p PullRequest) []string {
	var sessions []string
	for _, spelling := range s {
		if SameTopic(spelling.PullRequest, p) {
			sessions = append(sessions, spelling.Sessions...)
		}
	}
	return sessions
}

func (s spellingSubscribers) Subscriptions() ([]Subscription, error) { return s, nil }

// Two sessions that spell one topic in other letter cases share its record. When both come back
// after their topic records were removed, the scan makes a topic record for each spelling, and the
// record owes one return read for both. A scan that could not then drop the record from the first
// spelling's topic record repeats no read for it at the next scan, also after the second spelling's
// topic record wrote its own incarnation to the record.
func TestTwoSpellingsOfATopicRepeatNoReturnReadThatOneTopicRecordCouldNotDrop(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	lower := PullRequest{Owner: "acme", Repo: "widgets", Number: "7", TopicOnly: true}
	upper := PullRequest{Owner: "acme", Repo: "Widgets", Number: "7", TopicOnly: true}
	r := newPacedRig(t)
	lookups := 0
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		return []PullRequest{canonical}, nil
	})
	holdRecords(t, r.bucket,
		Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1", "s2"}},
		Record{PullRequest: lower, OwedSeq: 1, Resolved: true, Observed: []string{"s1", "s2"}},
		Record{PullRequest: upper, OwedSeq: 1, Resolved: true, Observed: []string{"s1", "s2"}})
	hooked := &hookBucket{Bucket: r.bucket, refuse: map[string]int{}}
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = hooked, func() time.Time { return r.now }
	subscribed := spellingSubscribers{{PullRequest: lower, Sessions: []string{"s1"}}, {PullRequest: upper, Sessions: []string{"s2"}}}
	listener.Subscribers = subscribed
	scansUntil := func(at time.Duration) {
		t.Helper()
		for r.at() < at {
			r.runResolving(r.at()+ScanInterval, nil)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	scansUntil(2 * time.Minute)
	if reads := queriesNaming(r, canonical); reads != 1 || lookups != 2 {
		t.Fatalf("control: the start read %s/%s#%s %d times and resolved the two spellings of its topic %d times, want 1 and 2",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups)
	}
	listener.Subscribers = staticSubscribers{}
	scansUntil(r.at() + 4*ScanInterval)
	for _, topic := range []PullRequest{lower, upper} {
		if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("control: the topic record %s/%s#%s of the session that left did not expire: %v", topic.Owner, topic.Repo, topic.Number, err)
		}
	}
	listener.Subscribers = subscribed
	hooked.wrote = func(key string) {
		if key == Key(canonical) {
			hooked.wrote = nil
			hooked.refuse[Key(lower)] = 1
		}
	}
	r.runResolving(r.at()+ScanInterval, nil)
	if err := listener.Scan(); err == nil {
		t.Fatal("control: the bucket refused no write of the first spelling's topic record after the record's")
	}
	if returned := r.record(lower).Returned; !slices.Contains(returned, Key(canonical)) {
		t.Fatalf("control: the first spelling's topic record holds the returns %v, want the return of %s/%s#%s that the scan could not drop", returned, canonical.Owner, canonical.Repo, canonical.Number)
	}
	if returned := r.record(upper).Returned; len(returned) != 0 {
		t.Fatalf("control: the second spelling's topic record holds the returns %v, want none", returned)
	}
	r.runResolving(r.at()+ScanInterval, nil)
	if reads := queriesNaming(r, canonical); reads != 2 || lookups != 4 {
		t.Fatalf("control: after both sessions came back, GitHub read %s/%s#%s %d times in all and the two spellings were resolved %d times, want 2 reads, the start's and one for both returns, and 4 discoveries",
			canonical.Owner, canonical.Repo, canonical.Number, reads, lookups)
	}
	scansUntil(r.at() + 2*time.Minute)
	if reads := queriesNaming(r, canonical); reads != 2 {
		t.Errorf("a return the scan could not drop from the first spelling's topic record left %s/%s#%s read %d times in all, want 2: the start's and one for both returns",
			canonical.Owner, canonical.Repo, canonical.Number, reads)
	}
	for _, topic := range []PullRequest{lower, upper} {
		if left := r.record(topic).Returned; len(left) != 0 {
			t.Errorf("after the returns were read, the topic record %s/%s#%s still holds the returns %v", topic.Owner, topic.Repo, topic.Number, left)
		}
	}
}
