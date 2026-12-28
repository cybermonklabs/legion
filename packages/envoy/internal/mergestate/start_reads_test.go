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

// A listener start owes each subscribed record one read, in RefreshSubscribed. Its first scan of a
// record the refresh owed, which already holds the session, owes no second read and sends no topic
// to be resolved again. A session that subscribed while the listener was down still owes one, and
// so does a record the refresh missed because the listener could not yet see its session, as when
// the interest cache's warm-up timed out: the first scan that sees the session reads it once.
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
		session        string
		reads, lookups int
	}{
		{"a session the records hold", warm, false, "s1", 1, 0},
		{"control: a session that subscribed while the listener was down", warm, false, "s2", 2, 1},
		{"the refresh missed a session the records hold", unseen, false, "s1", 1, 1},
		{"the interest cache was still cold at the refresh and the next scan", coldSubscribers{}, true, "s1", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPacedRig(t)
			lookups := 0
			r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
				lookups++
				return []PullRequest{canonical}, nil
			})
			for _, held := range []Record{
				{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}},
				{PullRequest: topic, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}},
			} {
				if _, _, err := update(r.bucket, held.PullRequest, true, func(current *Record) error { *current = held; return nil }); err != nil {
					t.Fatal(err)
				}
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
			reads := 0
			for _, q := range r.queries {
				if q.names(canonical) {
					reads++
				}
			}
			if reads != tc.reads || lookups != tc.lookups {
				t.Errorf("a listener start and its first scan read %s/%s#%s %d times and resolved its topic %d times, want %d and %d",
					canonical.Owner, canonical.Repo, canonical.Number, reads, lookups, tc.reads, tc.lookups)
			}
		})
	}
}
