package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// coldSubscribers is a listener's interest cache whose warm-up timed out at start (the listener
// then serves with a possibly empty cache): it holds no session and no subscription yet.
type coldSubscribers struct{}

func (coldSubscribers) Sessions(PullRequest) []string          { return nil }
func (coldSubscribers) Subscriptions() ([]Subscription, error) { return nil, nil }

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

// exactSubscribers lists its subscriptions, and finds for a record the sessions of each
// subscription whose topic spells the record exactly (Topic), as main's interest adapter does.
type exactSubscribers []Subscription

func (s exactSubscribers) Sessions(p PullRequest) []string {
	var sessions []string
	for _, subscription := range s {
		if Topic(subscription.PullRequest) == Topic(p) {
			sessions = append(sessions, subscription.Sessions...)
		}
	}
	return sessions
}

func (s exactSubscribers) Subscriptions() ([]Subscription, error) { return s, nil }

// raceBucket runs before once, ahead of the first update of key that reaches it: another process's
// write that lands between this writer's read of the record and its write.
type raceBucket struct {
	Bucket
	key    string
	before func()
}

func (b *raceBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if key == b.key && b.before != nil {
		before := b.before
		b.before = nil
		before()
	}
	return b.Bucket.Update(key, value, last)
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

// mainFields are the JSON names of the fields of Record on main at 140a5d47, this branch's merge
// base. A listener or reader of that version decodes a record into that type and writes back only
// these.
var mainFields = []string{
	"owner", "repo", "number", "topic_only", "base", "owed", "owed_seq", "resolved", "next_read_at",
	"unknown", "first", "told", "pending", "standing", "reached", "delivered", "observed", "queued",
	"moved_to", "move_committed", "interest_until", "claim", "closed", "closed_at", "merged",
}

// fieldsBeyondMain lists, sorted, the JSON names of this version's Record fields that main's Record
// lacks: the fields a main-version rewrite drops.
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

// rewriteAsMain rewrites p's record as a process of main's version does when it writes it: it keeps
// only main's fields. It returns the names of the fields it dropped.
func rewriteAsMain(t *testing.T, b Bucket, p PullRequest) []string {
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
		if !slices.Contains(mainFields, name) {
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

// A start writes a read into each record it owes one: the refresh, the first scan and discovery.
// When the record already owes a read that no claim holds at its owed sequence, the write keeps that
// sequence: the reader writes its claim before it sends a query, so that read is sent after the
// write. When a claim holds the owed sequence, live or run out, its query may have been sent before
// the write, so the write owes a new sequence and the query's answer cannot settle the record. A
// settled record is owed a new read, as on main. Each write resets the count of unknown answers.
func TestAStartWriteKeepsTheSequenceOfAReadNoClaimHolds(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := p
	topic.TopicOnly = true
	now := time.Unix(1000, 0)
	lease := ms(now.Add(3 * ScanInterval))
	for _, site := range []string{"refresh", "first scan", "discovery"} {
		for _, tc := range []struct {
			name  string
			owed  bool
			claim *Claim
			bump  bool
		}{
			{"an owed read that no claim holds", true, nil, false},
			{"an owed read whose claim holds an older sequence", true, &Claim{Until: ms(now.Add(ClaimWait)), Seq: 6}, false},
			{"an owed read that a live claim holds", true, &Claim{Until: ms(now.Add(ClaimWait)), Seq: 7}, true},
			{"an owed read that a claim which ran out holds", true, &Claim{Until: ms(now.Add(-time.Second)), Seq: 7}, true},
			{"a settled record", false, nil, true},
		} {
			t.Run(site+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
				listener.Now = func() time.Time { return now }
				holdRecords(t, bucket, Record{PullRequest: p, Base: "main", Owed: tc.owed, OwedSeq: 7, Unknown: 2,
					Observed: []string{"s1"}, InterestUntil: lease, Claim: tc.claim})
				switch site {
				case "refresh":
					if err := listener.RefreshSubscribed(t.Context()); err != nil {
						t.Fatal(err)
					}
				case "first scan":
					if err := listener.Scan(); err != nil {
						t.Fatal(err)
					}
				case "discovery":
					holdRecords(t, bucket, Record{PullRequest: topic, Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: lease})
					reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, Now: listener.Now, Log: slog.New(slog.DiscardHandler),
						NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{p}, nil })}
					reader.ResolveTopics(t.Context())
					if resolved, _ := readRecord(t, bucket, topic); !resolved.Resolved {
						t.Fatal("control: discovery did not resolve the topic, so it wrote nothing to the record")
					}
				}
				got, _ := readRecord(t, bucket, p)
				want := uint64(7)
				if tc.bump {
					want++
				}
				if got.OwedSeq != want || !got.Owed || got.Unknown != 0 {
					t.Errorf("the %s left the record owed=%t at sequence %d with %d unknown answers, want owed at %d with 0", site, got.Owed, got.OwedSeq, got.Unknown, want)
				}
				if !tc.bump && !reflect.DeepEqual(got.Claim, tc.claim) {
					t.Errorf("the %s changed the claim from %+v to %+v", site, tc.claim, got.Claim)
				}
			})
		}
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
// no debt. The start refresh finds the query's claim at the owed sequence and owes a new one, so
// that query's answer cannot settle the record, and GitHub is asked again and answers the new head.
func TestAStartRefreshOwesAReadThatAQueryInFlightCannotSettle(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
	listener := rigListener(r, topicSubscribers{subject: p, sessions: []string{"s1"}})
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

// After a start whose refresh could not see the record's session, the first scan that sees it finds
// a query's claim at the owed sequence, and owes a new sequence, so that the query's answer, which
// can have read the head before a push the listener acknowledged with no debt, cannot settle the
// record. GitHub is asked again for the new head.
func TestAFirstScanAfterAColdStartOwesAReadThatAQueryInFlightCannotSettle(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	r := newPacedRig(t)
	holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
	listener := rigListener(r, coldSubscribers{})
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	listener.Subscribers = topicSubscribers{subject: p, sessions: []string{"s1"}}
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

// A query claimed at sequence 7 before the start is still in flight while the start writes. The
// refresh finds that claim at the owed sequence and owes sequence 8. The first scan and discovery
// then find a read owed at 8 that no claim holds (the claim holds 7), and keep 8. The answer at 7
// settles nothing, and the reader sends a query at 8 after the start's writes, which reads the new
// head: 2 reads in all, the second one after the start.
func TestAQueryClaimedBeforeAStartIsFollowedByOneReadAtTheStartSequence(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := p
	topic.TopicOnly = true
	r := newPacedRig(t)
	lease := ms(r.now.Add(3 * ScanInterval))
	holdRecords(t, r.bucket,
		Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 7, Observed: []string{"s1"}, InterestUntil: lease},
		Record{PullRequest: topic, Owed: true, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}, InterestUntil: lease})
	lookups := 0
	countingResolver(r, &lookups, func() []PullRequest { return []PullRequest{p} })
	listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
	github, started := &headAnswers{head: "old-head"}, false
	var claimed, afterStart uint64
	r.answer = func(asked []PullRequest) (Read, error) {
		read := github.read(asked)
		if !started {
			started, github.head = true, "new-head"
			if claim := r.record(p).Claim; claim != nil {
				claimed = claim.Seq
			}
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Error(err)
			}
			if err := listener.Scan(); err != nil {
				t.Error(err)
			}
			r.reader.ResolveTopics(t.Context())
			afterStart = r.record(p).OwedSeq
		}
		return read, nil
	}
	r.runResolving(2*time.Minute, nil)
	if !started || claimed != 7 || lookups != 1 {
		t.Fatalf("control: the start ran during a query=%t whose claim held sequence %d, and discovery ran %d times, want true, 7 and 1", started, claimed, lookups)
	}
	if afterStart != 8 {
		t.Errorf("the refresh, the first scan and discovery left the owed sequence at %d, want 8: only the refresh, which found the claim at the owed sequence, owes a new one", afterStart)
	}
	if reads := queriesNaming(r, p); reads != 2 || github.fresh != 1 || r.record(p).Owed {
		t.Errorf("a start during a query claimed before it cost %d reads of %s/%s#%s, %d of them answered with new-head, and left it owed=%t, want 2 reads, 1 of new-head, and the record settled",
			reads, p.Owner, p.Repo, p.Number, github.fresh, r.record(p).Owed)
	}
}

// The reader's claim and the start's write race for one record, and each decides on the revision it
// writes over. When the claim lands between the refresh's read of the record and its write, the
// refresh's write fails, and its next attempt finds the claim at the owed sequence and owes a new
// one: the claimed query's answer settles nothing, and the reader reads the record again. When the
// refresh's write lands between the reader's read and its claim, the claim's write fails, and its
// next attempt claims the sequence the refresh kept: that query is sent after the start's write and
// settles the record with one read.
func TestAClaimThatRacesAStartWriteIsFollowedByARead(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	owed := func(r *pacedRig) Record {
		return Record{PullRequest: p, Base: "main", Owed: true, OwedSeq: 7, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))}
	}
	t.Run("the claim lands first", func(t *testing.T) {
		t.Parallel()
		r := newPacedRig(t)
		holdRecords(t, r.bucket, owed(r))
		listener := rigListener(r, staticSubscribers{p: {"s1"}})
		var claim Claim
		claimed := false
		listener.Bucket = &raceBucket{Bucket: r.bucket, key: Key(p), before: func() {
			var err error
			if claim, claimed, err = take(r.bucket, p, r.now); err != nil {
				t.Error(err)
			}
		}}
		if err := listener.RefreshSubscribed(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !claimed || claim.Seq != 7 {
			t.Fatalf("control: the reader's claim before the refresh's write was written=%t at sequence %d, want true and 7", claimed, claim.Seq)
		}
		if _, err := settleClaim(r.bucket, p, claim, func(rec *Record) {
			rec.Apply(Answer{PullRequest: p, State: "OPEN", Head: "old-head", Base: "main", Mergeable: Mergeable, Seq: claim.Seq}, r.now)
		}); err != nil {
			t.Fatal(err)
		}
		if rec := r.record(p); !rec.Owed || rec.OwedSeq != 8 {
			t.Fatalf("the answer of a query claimed before the refresh's write left the record owed=%t at sequence %d, want owed at 8", rec.Owed, rec.OwedSeq)
		}
		r.runResolving(2*time.Minute, nil)
		if reads := queriesNaming(r, p); reads != 1 || r.record(p).Owed {
			t.Errorf("after the race the reader read %s/%s#%s %d times and left it owed=%t, want 1 read and the record settled", p.Owner, p.Repo, p.Number, reads, r.record(p).Owed)
		}
	})
	t.Run("the refresh lands first", func(t *testing.T) {
		t.Parallel()
		r := newPacedRig(t)
		holdRecords(t, r.bucket, owed(r))
		listener := rigListener(r, staticSubscribers{p: {"s1"}})
		refreshed := false
		race := &raceBucket{Bucket: r.bucket, key: Key(p), before: func() {
			refreshed = true
			if err := listener.RefreshSubscribed(t.Context()); err != nil {
				t.Error(err)
			}
		}}
		r.reader.Bucket = func() (Bucket, error) { return race, nil }
		r.runResolving(2*time.Minute, nil)
		if !refreshed {
			t.Fatal("control: the reader wrote no claim, so no refresh landed before it")
		}
		if reads, rec := queriesNaming(r, p), r.record(p); reads != 1 || rec.Owed || rec.OwedSeq != 7 {
			t.Errorf("after the race the reader read %s/%s#%s %d times and left it owed=%t at sequence %d, want 1 read, the record settled, and sequence 7 kept",
				p.Owner, p.Repo, p.Number, reads, rec.Owed, rec.OwedSeq)
		}
	})
}

// A topic record holds no claim, so a start owes its discovery again also when the discovery is
// still owed: a discovery that took its catalog while the listener was down can miss a repository
// that became available behind the topic since, and the topic's new sequence keeps that discovery
// from marking the topic resolved. The repository is found and read, also when the old discovery is
// still running at the first scan.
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
			listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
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
			if k, a := queriesNaming(r, known), queriesNaming(r, added); k == 0 || a == 0 || lookups != 2 {
				t.Errorf("a start during an old discovery read acme/site.io#1 %d times and acme/site_io#1 %d times, and resolved their topic %d times, want each read and 2 discoveries", k, a, lookups)
			}
		})
	}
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

// A main-version process that writes a record keeps only main's fields. When it rewrites the topic
// record that a session's return made, before discovery reads it, the topic still owes discovery,
// which owes the clean record its read: the return is read once, as on main.
func TestAMainRewriteOfAReturnedTopicRecordLeavesItsReadOwed(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := canonical
	topic.TopicOnly = true
	r := newPacedRig(t)
	lookups := 0
	listener, reads, discoveries := returnedTopic(t, r, canonical, &lookups)
	if dropped, beyond := rewriteAsMain(t, r.bucket, topic), fieldsBeyondMain(); !slices.Equal(dropped, beyond) {
		t.Fatalf("control: the rewrite dropped %v, want the fields this version adds to main's, %v", dropped, beyond)
	}
	r.scansUntil(listener, r.at()+2*time.Minute)
	if got, found := queriesNaming(r, canonical)-reads, lookups-discoveries; got != 1 || found != 1 {
		t.Errorf("after a main-version rewrite of the returned topic record, %s/%s#%s was read %d times and its topic looked up %d times, want 1 and 1",
			canonical.Owner, canonical.Repo, canonical.Number, got, found)
	}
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
	if beyond := fieldsBeyondMain(); !slices.Equal(dropped, beyond) {
		t.Fatalf("control: the rewrite during discovery dropped %v, want the fields this version adds to main's, %v", dropped, beyond)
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

// The round-13 design review's lost-read schedules, each run on the rules this change keeps from
// main, and each must keep the read main gives.

// A session moves from one spelling of a topic to another that the listener already scanned: the
// topic record of that spelling finds the session new and owes discovery, which owes the clean record
// a read.
func TestASessionThatMovesToAnotherSpellingOfItsTopicIsReadAgain(t *testing.T) {
	t.Parallel()
	canonical := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	lower := PullRequest{Owner: "acme", Repo: "widgets", Number: "7", TopicOnly: true}
	upper := PullRequest{Owner: "acme", Repo: "Widgets", Number: "7", TopicOnly: true}
	r := newPacedRig(t)
	lookups := 0
	countingResolver(r, &lookups, func() []PullRequest { return []PullRequest{canonical} })
	lease := ms(r.now.Add(3 * ScanInterval))
	holdRecords(t, r.bucket,
		Record{PullRequest: canonical, Base: "main", OwedSeq: 1, Observed: []string{"s2", "s1"}, InterestUntil: lease},
		Record{PullRequest: lower, Owed: true, OwedSeq: 1, Resolved: true, Observed: []string{"s2"}, InterestUntil: lease},
		Record{PullRequest: upper, Owed: true, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}, InterestUntil: lease})
	listener := rigListener(r, exactSubscribers{{PullRequest: lower, Sessions: []string{"s2"}}, {PullRequest: upper, Sessions: []string{"s1"}}})
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.scansUntil(listener, 2*time.Minute)
	reads, discoveries := queriesNaming(r, canonical), lookups
	if reads == 0 || discoveries == 0 {
		t.Fatalf("control: before the move %s/%s#%s was read %d times and its topic looked up %d times, want both", canonical.Owner, canonical.Repo, canonical.Number, reads, discoveries)
	}
	listener.Subscribers = exactSubscribers{{PullRequest: lower, Sessions: []string{"s1", "s2"}}}
	r.scansUntil(listener, r.at()+2*time.Minute)
	if got, found := queriesNaming(r, canonical)-reads, lookups-discoveries; got != 1 || found != 1 {
		t.Errorf("after s1 moved to the lower-case spelling, %s/%s#%s was read %d more times and its topic looked up %d more times, want 1 and 1",
			canonical.Owner, canonical.Repo, canonical.Number, got, found)
	}
}

// A repository becomes available to the App behind a resolved topic after the start's refresh and
// before its first scan. The first scan owes the topic's discovery again, which finds and reads it.
func TestARepositoryInstalledBeforeTheFirstScanIsFound(t *testing.T) {
	t.Parallel()
	topic := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	known := PullRequest{Owner: "acme", Repo: "site.io", Number: "1"}
	added := PullRequest{Owner: "acme", Repo: "site_io", Number: "1"}
	r := newPacedRig(t)
	catalog, lookups := []PullRequest{known}, 0
	countingResolver(r, &lookups, func() []PullRequest { return catalog })
	lease := ms(r.now.Add(3 * ScanInterval))
	holdRecords(t, r.bucket,
		Record{PullRequest: known, Base: "main", OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: lease},
		Record{PullRequest: topic, Owed: true, OwedSeq: 1, Resolved: true, Observed: []string{"s1"}, InterestUntil: lease})
	listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
	if err := listener.RefreshSubscribed(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.runResolving(ScanInterval, nil)
	if reads := queriesNaming(r, known); reads == 0 || lookups != 0 {
		t.Fatalf("control: before the first scan acme/site.io#1 was read %d times and the topic looked up %d times, want a read and no lookup", reads, lookups)
	}
	catalog = []PullRequest{known, added}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r.runResolving(r.at()+time.Minute, nil)
	if a := queriesNaming(r, added); a != 1 || lookups != 1 {
		t.Errorf("a repository installed before the first scan was read %d times and the topic looked up %d times, want 1 and 1", a, lookups)
	}
}

// A close webhook that merged the pull request owes its record a read, and the record is removed
// only by a scan after that. The reader reads it before the first scan, and a conflict notice the
// record still held is published before the scan removes the record.
func TestAMergedRecordIsReadAndToldBeforeTheFirstScanRemovesIt(t *testing.T) {
	t.Parallel()
	p := PullRequest{Owner: "acme", Repo: "widgets", Number: "7"}
	topic := p
	topic.TopicOnly = true
	t.Run("the read", func(t *testing.T) {
		t.Parallel()
		r := newPacedRig(t)
		r.answer = func(pulls []PullRequest) (Read, error) {
			return readEach(pulls, Answer{State: "MERGED", Head: "h", Base: "main"}), nil
		}
		holdRecords(t, r.bucket, Record{PullRequest: p, Base: "main", OwedSeq: 1, Observed: []string{"s1"}, InterestUntil: ms(r.now.Add(3 * ScanInterval))})
		listener := rigListener(r, topicSubscribers{subject: topic, sessions: []string{"s1"}})
		if err := listener.closePushed(p, "main", true); err != nil {
			t.Fatal(err)
		}
		if err := listener.RefreshSubscribed(t.Context()); err != nil {
			t.Fatal(err)
		}
		r.runResolving(ScanInterval, nil)
		if reads := queriesNaming(r, p); reads != 1 {
			t.Fatalf("before the first scan the reader read the merged %s/%s#%s %d times, want 1", p.Owner, p.Repo, p.Number, reads)
		}
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.bucket.Get(Key(p)); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("the first scan kept the merged record after its read: %v", err)
		}
	})
	t.Run("the notice", func(t *testing.T) {
		t.Parallel()
		now := time.Unix(1000, 0)
		listener, bucket, stream := newTestListener(nil)
		listener.Now, listener.Subscribers = func() time.Time { return now }, topicSubscribers{subject: topic, sessions: []string{"s1"}}
		event := &Event{Head: "h", Base: "main", ConfirmedAt: ms(now)}
		holdRecords(t, bucket, Record{PullRequest: p, Base: "main", OwedSeq: 2, Observed: []string{"s1"}, InterestUntil: ms(now.Add(3 * ScanInterval)),
			Standing: event, Pending: event, Told: []string{"h"}})
		if err := listener.closePushed(p, "main", true); err != nil {
			t.Fatal(err)
		}
		if err := listener.RefreshSubscribed(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := listener.PublishPending(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if len(stream.stored) != 1 {
			t.Errorf("the merged record's pending conflict was published %d times before the first scan removed the record, want 1", len(stream.stored))
		}
	})
}
