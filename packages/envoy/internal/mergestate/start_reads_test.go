package mergestate

import (
	"context"
	"testing"
	"time"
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

func holdRecords(t *testing.T, b Bucket, held ...Record) {
	t.Helper()
	for _, rec := range held {
		if _, _, err := update(b, rec.PullRequest, true, func(current *Record) error { *current = rec; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

// A listener start owes each subscribed record one read, in RefreshSubscribed. Its first scan of a
// record the refresh owed, which already holds the session, owes no second read. The first scan
// still sends each topic to discovery, which owes only a record it creates or one a session is new
// to. A session that subscribed while the listener was down still owes one read, and so does a
// record the refresh missed because the listener could not yet see its session, as when the
// interest cache's warm-up timed out: the first scan that sees the session reads it once. A topic
// record missing from the bucket costs no second read of the record the refresh owed.
func TestAListenerStartReadsEachSubscribedRecordOnce(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	warm := namespaceSubscribers{subject: canonical, session: "s1"}
	unseen := namespaceSubscribers{subject: PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1"}, session: "s1"}
	for _, tc := range []struct {
		name           string
		refresh        Subscribers
		coldScan       bool
		marker         bool
		session        string
		reads, lookups int
	}{
		{"a session the records hold", warm, false, true, "s1", 1, 1},
		{"control: a session that subscribed while the listener was down", warm, false, true, "s2", 2, 1},
		{"the refresh missed a session the records hold", unseen, false, true, "s1", 1, 1},
		{"the interest cache was still cold at the refresh and the next scan", coldSubscribers{}, true, true, "s1", 1, 1},
		{"the topic record was missing", warm, false, false, "s1", 1, 1},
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
			if tc.marker {
				holdRecords(t, r.bucket, Record{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}})
			}
			listener, _, _ := newTestListener(nil)
			listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
			listener.Subscribers = tc.refresh
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runUntil(ScanInterval, nil)
			if tc.coldScan {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				r.runUntil(2*ScanInterval, nil)
			}
			listener.Subscribers = namespaceSubscribers{subject: canonical, session: tc.session}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r.runUntil(r.at()+2*time.Minute, nil)
			if reads := queriesNaming(r, canonical); reads != tc.reads || lookups != tc.lookups {
				t.Errorf("a listener start and its first scan read %s/%s#%s %d times and resolved its topic %d times, want %d and %d",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, tc.reads, tc.lookups)
			}
		})
	}
}

// A start refresh that finds a record already owing a read renews its lease and keeps its
// sequence, so the answer of a query already in flight settles the record and GitHub is not asked
// again.
func TestAStartRefreshKeepsAReadInFlight(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now = r.bucket, func() time.Time { return r.now }
	listener.Subscribers = namespaceSubscribers{subject: p, session: "s1"}
	refreshed := false
	r.answer = func(asked []PullRequest) (Read, error) {
		if !refreshed {
			refreshed = true
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Error(err)
			}
		}
		return r.all(asked, Mergeable), nil
	}
	r.runUntil(2*time.Minute, nil)
	if !refreshed {
		t.Fatal("control: the reader sent no query, so no refresh ran while a read was in flight")
	}
	if reads := queriesNaming(r, p); reads != 1 || r.record(p).Owed {
		t.Errorf("a start refresh during a read in flight cost %d reads of %s/%s#%s and left it owed=%t, want 1 read and the record settled",
			reads, p.Owner, p.Repo, p.Number, r.record(p).Owed)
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
	r.runUntil(time.Minute, nil)
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runUntil(3*time.Minute, nil)
	for _, p := range pulls {
		if reads := queriesNaming(r, p); reads != 1 {
			t.Errorf("a start refresh retried after a partial failure read %s/%s#%s %d times, want 1", p.Owner, p.Repo, p.Number, reads)
		}
	}
}

// A start refresh of one record leaves its topic to discovery. acme/site.io and acme/site_io share
// one topic: when site_io becomes available to the App while the listener is down, the first scan's
// discovery finds and reads it once, and does not read the refreshed site.io again.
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
	r.runUntil(ScanInterval, nil)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.runUntil(r.at()+2*time.Minute, nil)
	if k, a := queriesNaming(r, known), queriesNaming(r, added); k != 1 || a != 1 || lookups != 1 {
		t.Errorf("a start and its first scan read acme/site.io#1 %d times and acme/site_io#1 %d times, and resolved their topic %d times, want 1, 1 and 1", k, a, lookups)
	}
}
