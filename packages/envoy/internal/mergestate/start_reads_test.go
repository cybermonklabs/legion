package mergestate

import (
	"context"
	"testing"
	"time"
)

// A listener start owes each subscribed record one read, in RefreshSubscribed. Its first scan of a
// record that already holds the session owes no second read and sends no topic to be resolved
// again; a session that subscribed while the listener was down still owes one.
func TestAListenerStartReadsEachSubscribedRecordOnce(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	for _, tc := range []struct {
		name           string
		session        string
		reads, lookups int
	}{
		{"a session the records hold", "s1", 1, 0},
		{"control: a session that subscribed while the listener was down", "s2", 2, 1},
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
			listener.Subscribers = namespaceSubscribers{subject: canonical, session: "s1"}
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.runUntil(ScanInterval, nil)
			listener.Subscribers = namespaceSubscribers{subject: canonical, session: tc.session}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r.runUntil(ScanInterval+2*time.Minute, nil)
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
