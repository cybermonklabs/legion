package mergestate

import (
	"context"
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
// lists. A head webhook and a close that GitHub sends as cybermonklabs/legion owe that one record a
// read and write no second record, the session gets one notice of the conflict, and a base push in
// either spelling owes the one record a read.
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
	t.Run("head webhook", func(t *testing.T) {
		listener, bucket, stream, reader, now := setup(t)
		if err := listener.Observe(context.Background(), "pull_request", pullRequestEvent(lower, "synchronize")); err != nil {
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
				lower.Owner, lower.Repo, lower.Number, canonicalKeys(bucket, mixed.Number), read, notices, record.InterestUntil, ms(*now))
		}
	})
	t.Run("close", func(t *testing.T) {
		listener, bucket, _, _, _ := setup(t)
		if err := listener.Observe(context.Background(), "pull_request", pullRequestEvent(lower, "closed")); err != nil {
			t.Fatal(err)
		}
		record, one := canonicalRecord(t, bucket, mixed.Number)
		if !one || record.ClosedAt == 0 {
			t.Fatalf("after a close for %s/%s#%s the pull request records are %v, the one closed %t; want one record, closed",
				lower.Owner, lower.Repo, lower.Number, canonicalKeys(bucket, mixed.Number), record.ClosedAt != 0)
		}
	})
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

// TestARecordAnEarlierReleaseKeptInAnotherCaseMovesWhole: a record an earlier release kept under
// GitHub's spelling CyberMonkLabs/Legion#6058 moves to the one record of the pull request at the
// listener's first pass, whole. Its owed read, its standing conflict, the head it told and the
// session it reached carry over; its queued copy goes out under the stream key it was queued with;
// the read after the move asks GitHub once and tells no session the standing conflict again; and a
// webhook in GitHub's spelling then finds the one record.
func TestARecordAnEarlierReleaseKeptInAnotherCaseMovesWhole(t *testing.T) {
	mixed := PullRequest{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"}
	lower := PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	listener, bucket, stream := newTestListener(nil)
	listener.Subscribers = foldedSubscribers{subject: mixed, sessions: []string{"s1", "s2"}}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	standing := Event{Head: "h1", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, mixed, true, func(r *Record) error {
		r.Owe("main")
		r.Standing = &standing
		r.Told = []string{"h1"}
		r.recordDelivery("h1", "s1")
		r.queue(standing, "s2")
		r.Observed = []string{"s1", "s2"}
		r.InterestUntil = ms(now.Add(3 * ScanInterval))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if keys := canonicalKeys(bucket, mixed.Number); len(keys) != 1 {
		t.Fatalf("UNKNOWN: the earlier release's record is at %v, want one key", keys)
	}
	if err := listener.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	old, _ := readRecord(t, bucket, mixed)
	moved, found := readRecord(t, bucket, lower)
	if !old.MoveCommitted || old.MovedTo == nil || *old.MovedTo != lower || !found || !moved.Owed || moved.Standing == nil || moved.Standing.Head != "h1" ||
		!slices.Equal(moved.Told, []string{"h1"}) || !slices.Contains(moved.Delivered["h1"], "s1") || len(moved.Observed) != 2 {
		t.Fatalf("after the listener's first pass the earlier record is %+v and the record of %s/%s#%s is %+v (found %t); want the earlier record moved to it whole",
			old, lower.Owner, lower.Repo, lower.Number, moved, found)
	}
	want := Copy(mixed, standing, "s2").DedupeKey
	if len(stream.stored) != 1 {
		t.Fatalf("the move published %d copies, want the one queued copy to s2", len(stream.stored))
	}
	for _, env := range stream.stored {
		if env.Topic != contracts.LegacyAgentSubject("s2") || env.DedupeKey != want {
			t.Fatalf("the queued copy went to %s under stream key %s, want s2 under %s", env.Topic, env.DedupeKey, want)
		}
	}
	github := &conflictGitHub{}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now}
	reader.Pass(context.Background())
	if err := listener.PublishPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(github.read) != 1 || !github.read[lower] || len(stream.stored) != 1 {
		t.Fatalf("the read after the move asked GitHub for %v and the stream holds %d copies; want %s/%s#%s read once and no copy beyond the queued one",
			github.read, len(stream.stored), lower.Owner, lower.Repo, lower.Number)
	}
	if err := listener.Observe(context.Background(), "pull_request", pullRequestEvent(mixed, "synchronize")); err != nil {
		t.Fatal(err)
	}
	var active []string
	for _, key := range canonicalKeys(bucket, mixed.Number) {
		if r, err := decode(key, bucket.values[key].value); err != nil {
			t.Fatal(err)
		} else if r.MovedTo == nil {
			active = append(active, key)
		}
	}
	if after, _ := readRecord(t, bucket, lower); len(active) != 1 || !after.Owed {
		t.Fatalf("after a webhook as %s/%s the pull request's records are %v and the record of %s/%s owes a read %t; want one record, owing one",
			mixed.Owner, mixed.Repo, active, lower.Owner, lower.Repo, after.Owed)
	}
}
