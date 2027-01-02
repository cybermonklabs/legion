package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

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

func (s topicSubscribers) Subscriptions() ([]Subscription, error) {
	topic := s.subject
	topic.TopicOnly = true
	return []Subscription{{PullRequest: topic, Sessions: s.sessions}}, nil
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

// scansUntil runs the rig with discovery, and the listener's scan every ScanInterval, until at.
func (r *pacedRig) scansUntil(l *Listener, at time.Duration) {
	r.t.Helper()
	for r.at() < at {
		r.runResolving(r.at()+ScanInterval, nil)
		if err := l.Scan(); err != nil {
			r.t.Fatal(err)
		}
	}
}

func holdRecords(t *testing.T, b Bucket, held ...Record) {
	t.Helper()
	for _, rec := range held {
		if _, _, err := update(b, rec.PullRequest, true, func(current *Record) error { *current = rec; return nil }); err != nil {
			t.Fatal(err)
		}
	}
}

// rigListener is a listener on the rig's bucket and clock.
func rigListener(r *pacedRig, subscribers Subscribers) *Listener {
	listener, _, _ := newTestListener(nil)
	listener.Bucket, listener.Now, listener.Subscribers = r.bucket, func() time.Time { return r.now }, subscribers
	return listener
}

// countingResolver makes the rig's discovery answer the repositories catalog returns, and counts
// each lookup in lookups.
func countingResolver(r *pacedRig, lookups *int, catalog func() []PullRequest) {
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		*lookups++
		return catalog(), nil
	})
}

// mainFields are the JSON names of the fields of Record on main at 140a5d47, the release before the
// incarnation field. A listener or reader of that release decodes a record into that type and writes
// back only these. The tests of the incarnation check rewrite records as that release does.
var mainFields = []string{
	"owner", "repo", "number", "topic_only", "base", "owed", "owed_seq", "resolved", "next_read_at",
	"unknown", "first", "told", "pending", "standing", "reached", "delivered", "observed", "queued",
	"moved_to", "move_committed", "interest_until", "claim", "closed", "closed_at", "merged",
}

var pinnedMainFields = append(slices.Clone(mainFields), "incarnation")

// fieldsBeyondMain lists, sorted, the JSON names of this version's Record fields that the release
// of mainFields lacks: the fields a rewrite by that release drops.
func fieldsBeyondMain() []string {
	var beyond []string
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for i := range t.NumField() {
			field := t.Field(i)
			if field.Anonymous {
				walk(field.Type)
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !slices.Contains(mainFields, name) {
				beyond = append(beyond, name)
			}
		}
	}
	walk(reflect.TypeFor[Record]())
	slices.Sort(beyond)
	return beyond
}

// rewriteAsMain rewrites p's record as a process of the release of mainFields does when it writes it:
// it keeps only that release's fields. It returns the names of the fields it dropped.
func rewriteAsMain(t *testing.T, b Bucket, p PullRequest) []string {
	t.Helper()
	return rewriteKeeping(t, b, p, mainFields)
}

func rewriteKeeping(t *testing.T, b Bucket, p PullRequest, kept []string) []string {
	t.Helper()
	value, revision, err := b.Get(Key(p))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Fatal(err)
	}
	var dropped []string
	for name := range fields {
		if !slices.Contains(kept, name) {
			dropped = append(dropped, name)
			delete(fields, name)
		}
	}
	if value, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Update(Key(p), value, revision); err != nil {
		t.Fatal(err)
	}
	slices.Sort(dropped)
	return dropped
}

func dropsIncarnation(dropped []string) bool {
	beyond := fieldsBeyondMain()
	return slices.Contains(dropped, "incarnation") && !slices.ContainsFunc(dropped, func(name string) bool { return !slices.Contains(beyond, name) })
}

// returnedTopic runs a session's return as the round-12 review's B2 schedule has it, on main's
// rules. s1 subscribes to the topic of canonical, whose record is clean, and the listener scans it;
// s1 leaves until a scan removes the topic record; s1 comes back, and the scan that makes the topic
// record again finds no session for canonical in a gap of the interest cache, so it writes only the
// topic record. It returns the listener, its subscribers, and the reads and discoveries before the
// return.
func returnedTopic(t *testing.T, r *pacedRig, canonical PullRequest, lookups *int) (*Listener, int, int) {
	t.Helper()
	topic := canonical
	topic.TopicOnly = true
	countingResolver(r, lookups, func() []PullRequest { return []PullRequest{canonical} })
	holdRecords(t, r.bucket, Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	subscribed := &gapSubscribers{topicSubscribers: topicSubscribers{subject: topic, sessions: []string{"s1"}}}
	listener := rigListener(r, subscribed)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.scansUntil(listener, 2*time.Minute)
	listener.Subscribers = staticSubscribers{}
	r.scansUntil(listener, r.at()+4*ScanInterval)
	if _, _, err := r.bucket.Get(Key(topic)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("control: the topic record of the session that left was not removed: %v", err)
	}
	reads, discoveries := queriesNaming(r, canonical), *lookups
	subscribed.miss = 1
	listener.Subscribers = subscribed
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if subscribed.miss != 0 {
		t.Fatal("control: the scan did not look up the record's sessions in the gap")
	}
	if made := r.record(topic); !made.Owed {
		t.Fatalf("control: the scan made the topic record %+v, want an owed one", made)
	}
	return listener, reads, discoveries
}

// When a main-version process rewrites the returned topic record while discovery reads its catalog,
// the topic record no longer holds the incarnation discovery listed, so discovery does not mark it
// resolved, and looks the topic up once more. Each discovery owes the clean record a read: the named
// limit of the incarnation check is one more discovery, and one more read of each clean record of
// the topic, for each such rewrite.
func TestAMainRewriteDuringDiscoveryCostsOneMoreDiscoveryAndRead(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	listener, reads, discoveries := returnedTopic(t, r, canonical, &lookups)
	var dropped []string
	rewrite := true
	countingResolver(r, &lookups, func() []PullRequest {
		if rewrite {
			rewrite = false
			dropped = rewriteAsMain(t, r.bucket, topic)
		}
		return []PullRequest{canonical}
	})
	r.scansUntil(listener, r.at()+2*time.Minute)
	if !dropsIncarnation(dropped) {
		t.Fatalf("control: the rewrite during discovery dropped %v, want the incarnation among the fields this version adds to the release before it, %v", dropped, fieldsBeyondMain())
	}
	if got, found := queriesNaming(r, canonical)-reads, lookups-discoveries; got != 2 || found != 2 {
		t.Errorf("after a main-version rewrite during discovery, %s/%s#%s was read %d times and its topic looked up %d times, want 2 and 2",
			canonical.Owner, canonical.Repo, canonical.Number, got, found)
	}
	if !r.record(topic).Resolved {
		t.Error("the topic record was not resolved after the second discovery")
	}
}

// A topic record that a scan removed and made again starts its OwedSeq at 1 again. A discovery that
// listed the old topic record and read its catalog before a repository was added behind the topic
// must not mark the new topic record resolved: its incarnation differs, so the topic is looked up
// again and the added repository is found and read.
func TestADiscoveryOfARemovedTopicRecordDoesNotResolveTheNewOne(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	known := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: known, Base: "main", OwedSeq: 1, Observed: []string{"s1"}})
	listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	listed := r.record(topic)
	catalog, lookups := []PullRequest{known}, 0
	var made Record
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		old := catalog
		if lookups == 1 {
			// The old discovery holds its catalog. The topic record is removed and a scan makes it
			// again, and acme/site_io becomes available to the App.
			_, revision, err := r.bucket.Get(Key(topic))
			if err != nil {
				t.Fatal(err)
			}
			if err := r.bucket.Delete(Key(topic), revision); err != nil {
				t.Fatal(err)
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			made = r.record(topic)
			catalog = []PullRequest{known, added}
		}
		return old, nil
	})
	r.runResolving(2*time.Minute, nil)
	if made.OwedSeq != listed.OwedSeq {
		t.Fatalf("control: the topic record made again holds sequence %d, want the listed sequence %d, which only its incarnation tells apart",
			made.OwedSeq, listed.OwedSeq)
	}
	if a := queriesNaming(r, added); a != 1 || lookups != 2 {
		t.Errorf("after the topic record was made again during a discovery, acme/site_io#1 was read %d times and the topic looked up %d times, want 1 and 2", a, lookups)
	}
}

// A discovery whose lookup fails makes its topic record wait before the next lookup. When a scan
// removed that topic record and made it again during the lookup, the new record starts its OwedSeq
// at 1 again, and only its incarnation tells it from the record the failed lookup listed. The new
// record must stay due, so the next round looks the topic up at once and owes its repository a
// read.
func TestAFailedDiscoveryOfARemovedTopicRecordLeavesTheNewOneDue(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	listed := r.record(topic)
	lookups := 0
	var made Record
	r.reader.NewResolver = resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) {
		lookups++
		if lookups > 1 {
			return []PullRequest{added}, nil
		}
		// The topic record is removed and a scan makes it again while the lookup runs; then the
		// lookup fails.
		_, revision, err := r.bucket.Get(Key(topic))
		if err != nil {
			t.Fatal(err)
		}
		if err := r.bucket.Delete(Key(topic), revision); err != nil {
			t.Fatal(err)
		}
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		made = r.record(topic)
		return nil, errors.New("GitHub answered 502 Bad Gateway")
	})
	r.reader.ResolveTopics(t.Context())
	if lookups != 1 || made.OwedSeq != listed.OwedSeq || !made.Owed {
		t.Fatalf("control: the failed discovery looked the topic up %d times and the topic record made again holds owed=%t at sequence %d, want 1 lookup and owed at the listed sequence %d, which only its incarnation tells apart",
			lookups, made.Owed, made.OwedSeq, listed.OwedSeq)
	}
	if rec := r.record(topic); rec.NextReadAt != made.NextReadAt || !rec.Due(r.now) {
		t.Errorf("the failed discovery of the removed topic record made the new one wait until %d (it was %d, now is %d), want it due at once",
			rec.NextReadAt, made.NextReadAt, ms(r.now))
	}
	r.reader.ResolveTopics(t.Context())
	if rec := r.record(added); lookups != 2 || !rec.Owed || !r.record(topic).Resolved {
		t.Errorf("the next round looked the topic up %d times in all, left acme/site_io#1 owed=%t, and the topic resolved=%t, want 2 lookups, a read owed, and the topic resolved",
			lookups, rec.Owed, r.record(topic).Resolved)
	}
}
