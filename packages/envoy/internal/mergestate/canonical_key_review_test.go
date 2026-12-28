package mergestate

import (
	"context"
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

// conflictGitHub answers every number of a query CONFLICTING at head h1.
type conflictGitHub struct{ reads int }

func (g *conflictGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.reads++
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
		if !one || notices != 1 || record.InterestUntil <= ms(*now) {
			t.Fatalf("10 minutes after a head webhook for %s/%s#%s the pull request records are %v, s1 got %d notices and the record holds interest until %d (now %d); want one record, one notice and the subscription keeping the record read",
				lower.Owner, lower.Repo, lower.Number, canonicalKeys(bucket, mixed.Number), notices, record.InterestUntil, ms(*now))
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
