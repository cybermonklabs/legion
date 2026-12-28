package mergestate

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// foldedSubscribers subscribes sessions to one topic, and matches a pull request's owner and
// repository in any letter case, as the listener's subscriber registry does.
type foldedSubscribers struct {
	subject  PullRequest
	sessions []string
}

func (s foldedSubscribers) Sessions(p PullRequest) []string {
	if strings.EqualFold(p.Owner, s.subject.Owner) && strings.EqualFold(p.Repo, s.subject.Repo) && p.Number == s.subject.Number {
		return s.sessions
	}
	return nil
}

func (s foldedSubscribers) Subscriptions() ([]Subscription, error) {
	subject := s.subject
	subject.TopicOnly = true
	return []Subscription{{PullRequest: subject, Sessions: s.sessions}}, nil
}

// conflictGitHub answers every number of a query CONFLICTING at head h1, and keeps each pull request
// a query named, as spelled.
type conflictGitHub struct{ read map[PullRequest]bool }

func (g *conflictGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	if g.read == nil {
		g.read = map[PullRequest]bool{}
	}
	for _, n := range numbers {
		g.read[PullRequest{Owner: owner, Repo: repo, Number: n}] = true
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "h1", Base: "main", Mergeable: Conflicting}
	}
	return answers, nil
}

func pullRequestEvent(p PullRequest, action string) map[string]any {
	number, _ := strconv.Atoi(p.Number)
	return map[string]any{"action": action, "repository": map[string]any{"name": p.Repo, "owner": map[string]any{"login": p.Owner}},
		"pull_request": map[string]any{"number": float64(number), "state": "open", "base": map[string]any{"ref": "main"}}}
}

func pushEvent(owner, repo string) map[string]any {
	return map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": repo, "owner": map[string]any{"login": owner}}}
}

// canonicalKeys lists the keys of the pull request records (not topics) of number n.
func canonicalKeys(b *memBucket, n string) []string {
	var keys []string
	for key := range b.values {
		if strings.HasPrefix(key, KeyPrefix+".") && strings.HasSuffix(key, ".pr"+n+"."+keySuffix) {
			keys = append(keys, key)
		}
	}
	return keys
}

// canonicalRecord is the one pull request record of number n, or false when there is not exactly one.
func canonicalRecord(t *testing.T, b *memBucket, n string) (Record, bool) {
	t.Helper()
	keys := canonicalKeys(b, n)
	if len(keys) != 1 {
		return Record{}, false
	}
	r, err := decode(keys[0], b.values[keys[0]].value)
	if err != nil {
		t.Fatal(err)
	}
	return r, true
}

// TestOneRecordForAPullRequestInAnyLetterCase: GitHub matches owner and repository names without
// letter case, so a pull request has one merge-state record whatever spelling reaches the listener.
// A session subscribes to CyberMonkLabs/Legion#6058 and the topic resolves to the repository GitHub
// lists. A head webhook and a close that GitHub sends as cybermonklabs/legion or as
// CyberMonkLabs/Legion owe that one record a read and write no second record, the session gets one
// notice of the conflict, and a base push in either spelling owes the one record a read.
func TestOneRecordForAPullRequestInAnyLetterCase(t *testing.T) {
	mixed := PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"}
	lower := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	setup := func(t *testing.T) (*Listener, *memBucket, *memStream, *Reader, *time.Time) {
		t.Helper()
		listener, bucket, stream := newTestListener(nil)
		listener.Subscribers = foldedSubscribers{subject: mixed, sessions: []string{"s1"}}
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &conflictGitHub{}, Now: listener.Now,
			NewResolver: resolverForPass(func(context.Context, PullRequest) ([]PullRequest, error) { return []PullRequest{mixed}, nil })}
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		reader.Pass(context.Background())
		if keys := canonicalKeys(bucket, mixed.Number); len(keys) != 1 {
			t.Fatalf("UNKNOWN: the topic's resolution wrote the pull request records %v, want one", keys)
		}
		return listener, bucket, stream, reader, &now
	}
	run := func(t *testing.T, listener *Listener, reader *Reader, now *time.Time, d time.Duration) {
		t.Helper()
		for start := *now; now.Before(start.Add(d)); *now = now.Add(PassInterval) {
			if now.Sub(start)%ScanInterval == 0 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			reader.Pass(context.Background())
			if err := listener.PublishPending(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, sent := range []PullRequest{lower, mixed} {
		t.Run("head webhook as "+sent.Owner+"/"+sent.Repo, func(t *testing.T) {
			listener, bucket, stream, reader, now := setup(t)
			if err := listener.Observe(context.Background(), "pull_request", pullRequestEvent(sent, "synchronize")); err != nil {
				t.Fatal(err)
			}
			run(t, listener, reader, now, 10*time.Minute)
			notices := 0
			for _, env := range stream.stored {
				if env.Topic == contracts.LegacyAgentSubject("s1") {
					notices++
				}
			}
			record, one := canonicalRecord(t, bucket, mixed.Number)
			read := reader.GitHub.(*conflictGitHub).read
			if !one || len(read) != 1 || notices != 1 || record.InterestUntil <= ms(*now) {
				t.Fatalf("10 minutes after a head webhook for %s/%s#%s the pull request records are %v, GitHub was asked for %v, s1 got %d notices and the record holds interest until %d (now %d); want one record read under one spelling, one notice and the subscription keeping the record read",
					sent.Owner, sent.Repo, sent.Number, canonicalKeys(bucket, mixed.Number), read, notices, record.InterestUntil, ms(*now))
			}
		})
		t.Run("close as "+sent.Owner+"/"+sent.Repo, func(t *testing.T) {
			listener, bucket, _, _, _ := setup(t)
			if err := listener.Observe(context.Background(), "pull_request", pullRequestEvent(sent, "closed")); err != nil {
				t.Fatal(err)
			}
			record, one := canonicalRecord(t, bucket, mixed.Number)
			if !one || record.ClosedAt == 0 {
				t.Fatalf("after a close for %s/%s#%s the pull request records are %v, the one closed %t; want one record, closed",
					sent.Owner, sent.Repo, sent.Number, canonicalKeys(bucket, mixed.Number), record.ClosedAt != 0)
			}
		})
	}
	for _, push := range []PullRequest{lower, mixed} {
		t.Run("base push as "+push.Owner+"/"+push.Repo, func(t *testing.T) {
			listener, bucket, _, reader, now := setup(t)
			run(t, listener, reader, now, PassInterval)
			before, one := canonicalRecord(t, bucket, mixed.Number)
			if !one || before.Owed {
				t.Fatalf("UNKNOWN: before the push the record is one %t, owes a read %t; want one record that owes none", one, before.Owed)
			}
			if err := listener.Observe(context.Background(), "push", pushEvent(push.Owner, push.Repo)); err != nil {
				t.Fatal(err)
			}
			if record, _ := canonicalRecord(t, bucket, mixed.Number); !record.Owed {
				t.Fatalf("a base push as %s/%s left the record of %s/%s#%s owing no read; want it owing one",
					push.Owner, push.Repo, record.Owner, record.Repo, record.Number)
			}
		})
	}
}

// TestARecordAnEarlierReleaseKeptInAnotherCaseStaysAsItWas: a record an earlier release kept under
// GitHub's spelling CyberMonkLabs/Legion#6058 is not moved, owed or scanned again. The listener's
// start (RefreshSubscribed) owes a read on the pull request's one record, cybermonklabs/legion#6058,
// which it creates; its scans keep that record subscribed; and a base push in either spelling owes
// that record a read. The earlier record keeps the revision it had, so its interest lapses.
func TestARecordAnEarlierReleaseKeptInAnotherCaseStaysAsItWas(t *testing.T) {
	mixed := PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"}
	lower := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = foldedSubscribers{subject: mixed, sessions: []string{"s1"}}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	standing := Event{Head: "h1", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, mixed, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Standing = 1, "main", &standing
		r.Told = []string{"h1"}
		r.recordDelivery("h1", "s1")
		r.Observed = []string{"s1"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	earlier := bucket.values[Key(mixed)].revision
	if err := listener.RefreshSubscribed(context.Background()); err != nil {
		t.Fatal(err)
	}
	if started, found := readRecord(t, bucket, lower); !found || !started.Owed {
		t.Fatalf("after the listener's start the record of %s/%s#%s is %+v (found %t); want it created, owing a read",
			lower.Owner, lower.Repo, lower.Number, started, found)
	}
	for start := now; now.Before(start.Add(4 * ScanInterval)); now = now.Add(ScanInterval) {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if err := listener.PublishPending(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if scanned, _ := readRecord(t, bucket, lower); scanned.InterestUntil <= ms(now) {
		t.Fatalf("after four scans the record of %s/%s#%s holds interest until %d (now %d); want the subscription keeping it read",
			lower.Owner, lower.Repo, lower.Number, scanned.InterestUntil, ms(now))
	}
	for _, push := range []PullRequest{mixed, lower} {
		if _, _, err := update(bucket, lower, false, func(r *Record) error {
			r.Owed = false
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := listener.Observe(context.Background(), "push", pushEvent(push.Owner, push.Repo)); err != nil {
			t.Fatal(err)
		}
		if pushed, _ := readRecord(t, bucket, lower); !pushed.Owed {
			t.Fatalf("a base push as %s/%s left the record of %s/%s#%s owing no read; want it owing one", push.Owner, push.Repo, lower.Owner, lower.Repo, lower.Number)
		}
	}
	old, _ := readRecord(t, bucket, mixed)
	if revision := bucket.values[Key(mixed)].revision; revision != earlier || old.MovedTo != nil || old.Owed {
		t.Fatalf("the earlier release's record of %s/%s#%s is at revision %d (was %d): %+v; want it as it was, neither moved nor owed",
			mixed.Owner, mixed.Repo, mixed.Number, revision, earlier, old)
	}
}

// spelledSubscribers subscribes each subscription's sessions under the subscription's own spelling,
// and matches a pull request in any letter case, as the listener's subscriber registry does.
type spelledSubscribers []Subscription

func (s spelledSubscribers) Sessions(p PullRequest) []string {
	var sessions []string
	for _, sub := range s {
		if strings.EqualFold(p.Owner, sub.Owner) && strings.EqualFold(p.Repo, sub.Repo) && p.Number == sub.Number {
			sessions = append(sessions, sub.Sessions...)
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions)
}

func (s spelledSubscribers) Subscriptions() ([]Subscription, error) { return s, nil }

// writeCounter counts the writes to each key of a bucket.
type writeCounter struct {
	*memBucket
	writes map[string]int
}

func (b *writeCounter) Create(key string, value []byte) (uint64, error) {
	b.writes[key]++
	return b.memBucket.Create(key, value)
}

func (b *writeCounter) Update(key string, value []byte, last uint64) (uint64, error) {
	b.writes[key]++
	return b.memBucket.Update(key, value, last)
}

// TestTwoSpellingsOfATopicScanTheRecordOnce: sessions subscribed to CyberMonkLabs/Legion#6058 and to
// cybermonklabs/legion#6058 join the pull request's one record. A scan copies its standing conflict
// to each session once, and a quiet scan writes the record once, not once for each spelling.
func TestTwoSpellingsOfATopicScanTheRecordOnce(t *testing.T) {
	lower := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	listener, mem, stream := newTestListener(nil)
	bucket := &writeCounter{memBucket: mem, writes: map[string]int{}}
	listener.Bucket = bucket
	listener.Subscribers = spelledSubscribers{
		{PullRequest: PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058", TopicOnly: true}, Sessions: []string{"s1"}},
		{PullRequest: PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058", TopicOnly: true}, Sessions: []string{"s2"}},
	}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	standing := Event{Head: "h1", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(mem, lower, true, func(r *Record) error {
		r.OwedSeq, r.Base, r.Standing = 1, "main", &standing
		r.Told = []string{"h1"}
		r.Observed = []string{"s1", "s2"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	copies := map[string]int{}
	for _, env := range stream.stored {
		copies[env.Topic]++
	}
	for _, session := range []string{"s1", "s2"} {
		if copies[contracts.LegacyAgentSubject(session)] != 1 {
			t.Fatalf("the first scan copied the standing conflict %v; want one copy to s1 and one to s2", copies)
		}
	}
	for range 2 {
		now = now.Add(ScanInterval)
		clear(bucket.writes)
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if got := bucket.writes[Key(lower)]; got != 1 {
			t.Fatalf("a quiet scan wrote the record of %s/%s#%s %d times; want once for its two subscribed spellings", lower.Owner, lower.Repo, lower.Number, got)
		}
	}
	if len(stream.stored) != 2 {
		t.Fatalf("after three scans the stream holds %d copies; want the two of the first scan", len(stream.stored))
	}
}

// renamedSubscribers is foldedSubscribers for a repository renamed from former: MovedRepository
// maps a pull request under former, in any letter case, to the subject's repository as the rename
// spells it.
type renamedSubscribers struct {
	foldedSubscribers
	former [2]string
}

func (s renamedSubscribers) MovedRepository(p PullRequest) (PullRequest, bool) {
	if strings.EqualFold(p.Owner, s.former[0]) && strings.EqualFold(p.Repo, s.former[1]) {
		return PullRequest{Owner: s.subject.Owner, Repo: s.subject.Repo, Number: p.Number}, true
	}
	return PullRequest{}, false
}

// descendingBucket lists its keys in descending order, as a store that lists the key written last
// first can.
type descendingBucket struct{ *memBucket }

func (b descendingBucket) Scan(_ context.Context, filter string, visit func(string, []byte) error) error {
	keys := slices.Sorted(maps.Keys(b.values))
	slices.Reverse(keys)
	for _, key := range keys {
		if keyMatches(filter, key) {
			if err := visit(key, slices.Clone(b.values[key].value)); err != nil {
				return err
			}
		}
	}
	return nil
}

// TestARenameMovesIntoTheCanonicalRecord: a record under the former name SJawhar/Legion moves into
// the pull request's canonical record, cybermonklabs/legion#6058, and not into the record an
// earlier release kept as CyberMonkLabs/Legion#6058, which the bucket lists after the canonical one.
func TestARenameMovesIntoTheCanonicalRecord(t *testing.T) {
	former := PullRequest{Owner: "SJawhar", Repo: "Legion", Number: "6058"}
	mixed := PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"}
	lower := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	listener, mem, _ := newTestListener(nil)
	listener.Bucket = descendingBucket{mem}
	listener.Subscribers = renamedSubscribers{foldedSubscribers{subject: mixed, sessions: []string{"s1"}}, [2]string{"SJawhar", "Legion"}}
	for _, p := range []PullRequest{former, mixed, lower} {
		if _, _, err := update(mem, p, true, func(r *Record) error {
			r.OwedSeq, r.Told = 1, []string{"told-as-" + p.Owner}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	earlier := mem.values[Key(mixed)].revision
	if err := listener.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	moved, _ := readRecord(t, mem, former)
	canonical, _ := readRecord(t, mem, lower)
	if moved.MovedTo == nil || *moved.MovedTo != lower || !slices.Contains(canonical.Told, "told-as-SJawhar") || mem.values[Key(mixed)].revision != earlier {
		t.Fatalf("after the listener's pass the record under %s/%s moved to %v, the canonical record told %v and the earlier release's record of %s/%s is at revision %d (was %d); want the move into %s/%s#%s alone",
			former.Owner, former.Repo, moved.MovedTo, canonical.Told, mixed.Owner, mixed.Repo, mem.values[Key(mixed)].revision, earlier, lower.Owner, lower.Repo, lower.Number)
	}
}
