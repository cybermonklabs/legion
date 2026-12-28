package mergestate

import (
	"context"
	"testing"
	"time"
)

// freshLog is a GitHub that records, for each merge-state query, whether it read with a token minted
// for that call.
type freshLog struct {
	*acmeInstallation
	fresh []bool
}

func (g *freshLog) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	before := g.freshReads
	answers, err := g.acmeInstallation.MergeStates(ctx, owner, repo, numbers)
	g.fresh = append(g.fresh, g.freshReads > before)
	return answers, err
}

// missingPullRequests answers every number of a query GitHub's NOT_FOUND (ErrNoPullRequest).
type missingPullRequests struct{ *acmeInstallation }

func (g missingPullRequests) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	answers, err := g.acmeInstallation.MergeStates(ctx, owner, repo, numbers)
	if err != nil {
		return nil, err
	}
	for n, a := range answers {
		answers[n] = Answer{PullRequest: a.PullRequest, NotFound: true}
	}
	return answers, nil
}

// TestInstallationEventDuringATopicListingReadsThePullRequestWithANewToken: an installation event
// that lands while a topic's listing reads with a token minted before it leaves the pull request
// record the listing names owing a read with a token minted after the event, also when the same pass
// reads that record.
func TestInstallationEventDuringATopicListingReadsThePullRequestWithANewToken(t *testing.T) {
	ctx := context.Background()
	canonical := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	topic := PullRequest{Owner: "acme", Repo: "site", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(staticSubscribers{canonical: {"s1"}, topic: {"s2"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{installed: []string{"site"}}
	github := &freshLog{acmeInstallation: acme}
	reader := catalogReader(bucket, github, listener.Now, acme)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	readsAtEvent := -1
	acme.inside = func() {
		readsAtEvent = acme.reads
		if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
			t.Error(err)
		}
	}
	reader.Pass(ctx)
	if !acme.fired || !acme.firedFresh || readsAtEvent != 0 || acme.listings != 1 {
		t.Fatalf("UNKNOWN: the event was delivered %t, inside a fresh call %t, after %d reads, in a pass that listed %d times; want it inside the topic's fresh listing, before any read",
			acme.fired, acme.firedFresh, readsAtEvent, acme.listings)
	}
	passesFor(t, listener, reader, &now, 3*PassInterval)
	if len(github.fresh) == 0 {
		t.Fatalf("UNKNOWN: the pull request was not read within 4 passes of the event")
	}
	if !github.fresh[0] {
		t.Fatalf("the first read of %s/%s#%s after an installation event that landed during the topic's listing used the listing's token, minted before the event; reads %v (true: a token minted for the read)",
			canonical.Owner, canonical.Repo, canonical.Number, github.fresh)
	}
}

// TestWakeOfAWaitGrantsTheRetriesOfItsCauseAndANewToken: each wake that ends a record's wait for an
// installation or for a pull request grants the retries of the answer the record waits on, and the
// next read uses a token minted after the wake.
func TestWakeOfAWaitGrantsTheRetriesOfItsCauseAndANewToken(t *testing.T) {
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	headBody := func(action string) map[string]any {
		body := synchronizeBody(p)
		body["action"] = action
		return body
	}
	for _, row := range []struct {
		name    string
		missing string
		wake    func(*testing.T, *Listener)
	}{
		{"installation wait, head webhook", AwaitsInstallation, func(t *testing.T, l *Listener) {
			if err := l.Observe(context.Background(), "pull_request", headBody("synchronize")); err != nil {
				t.Fatal(err)
			}
		}},
		{"installation wait, new session", AwaitsInstallation, func(t *testing.T, l *Listener) {
			l.Subscribers = staticSubscribers{p: {"s1", "s2"}}
			if err := l.Scan(); err != nil {
				t.Fatal(err)
			}
		}},
		{"pull request wait, installation event", AwaitsPullRequest, func(t *testing.T, l *Listener) {
			if err := l.Observe(context.Background(), "installation", installationBody("unsuspend", "acme")); err != nil {
				t.Fatal(err)
			}
		}},
		{"pull request wait, opened", AwaitsPullRequest, func(t *testing.T, l *Listener) {
			if err := l.Observe(context.Background(), "pull_request", headBody("opened")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			acme := &acmeInstallation{}
			var github GitHub = acme
			if row.missing == AwaitsPullRequest {
				acme.installed, acme.visible = []string{"site"}, []string{"site"}
				github = missingPullRequests{acme}
			}
			reader := catalogReader(bucket, github, listener.Now, acme)
			passesFor(t, listener, reader, &now, time.Hour)
			if record, _ := readRecord(t, bucket, p); record.AwaitsEvent != row.missing || record.NextReadAt < ms(now.Add(time.Hour)) {
				t.Fatalf("UNKNOWN: after an hour the record waits for %q until %d (now %d); want it waiting for %q about a day",
					record.AwaitsEvent, record.NextReadAt, ms(now), row.missing)
			}
			reads, fresh := acme.reads, acme.freshReads
			row.wake(t, listener)
			passesFor(t, listener, reader, &now, 10*time.Minute)
			record, _ := readRecord(t, bucket, p)
			if got, gotFresh := acme.reads-reads, acme.freshReads-fresh; got != 1+eventRetries || gotFresh != 1 || record.AwaitsEvent != row.missing {
				t.Fatalf("after the wake the reader read the record %d times in 10 minutes, %d with a token minted for the read, and left it waiting for %q; want %d reads, the first with a new token, then the wait for %q",
					got, gotFresh, record.AwaitsEvent, 1+eventRetries, row.missing)
			}
		})
	}
}

// TestRepositoryMoveWakesARecordUnderTheFormerName: a repository renamed or transferred event wakes
// the records stored under the repository's former owner or name, as it wakes those under the new.
func TestRepositoryMoveWakesARecordUnderTheFormerName(t *testing.T) {
	moved := func(action, owner, name string, changes map[string]any) map[string]any {
		return map[string]any{"action": action, "changes": changes,
			"repository": map[string]any{"name": name, "owner": map[string]any{"login": owner}}}
	}
	for _, row := range []struct {
		name   string
		former PullRequest
		other  PullRequest
		body   map[string]any
	}{
		{"renamed", PullRequest{Owner: "acme", Repo: "OldName", Number: "1"}, PullRequest{Owner: "acme", Repo: "other", Number: "1"},
			moved("renamed", "acme", "newname", map[string]any{"repository": map[string]any{"name": map[string]any{"from": "oldname"}}})},
		{"transferred from a user", PullRequest{Owner: "olduser", Repo: "site", Number: "1"}, PullRequest{Owner: "olduser", Repo: "other", Number: "1"},
			moved("transferred", "acme", "site", map[string]any{"owner": map[string]any{"from": map[string]any{"user": map[string]any{"login": "olduser"}}}})},
		{"transferred from an organization", PullRequest{Owner: "oldorg", Repo: "site", Number: "1"}, PullRequest{Owner: "oldorg", Repo: "other", Number: "1"},
			moved("transferred", "acme", "site", map[string]any{"owner": map[string]any{"from": map[string]any{"organization": map[string]any{"login": "oldorg"}}}})},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener, bucket, _ := newTestListener(staticSubscribers{row.former: {"s1"}, row.other: {"s1"}})
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			for _, p := range []PullRequest{row.former, row.other} {
				if _, _, err := update(bucket, p, true, func(r *Record) error {
					r.Owe("")
					r.AwaitsEvent, r.InstallationRetries, r.NextReadAt = AwaitsInstallation, 0, ms(now.Add(waitBound))
					r.InterestUntil = ms(now.Add(time.Hour))
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := listener.Observe(context.Background(), "repository", row.body); err != nil {
				t.Fatal(err)
			}
			if other, _ := readRecord(t, bucket, row.other); other.AwaitsEvent != AwaitsInstallation {
				t.Fatalf("UNKNOWN: the event woke %s/%s#%s, which it does not name", row.other.Owner, row.other.Repo, row.other.Number)
			}
			record, _ := readRecord(t, bucket, row.former)
			if record.AwaitsEvent != "" || record.NextReadAt != 0 || record.InstallationRetries != eventRetries || !record.Due(now) {
				t.Fatalf("the %s event left %s/%s#%s waiting for %q until %d with %d installation retries; want it due now with %d",
					row.name, row.former.Owner, row.former.Repo, row.former.Number, record.AwaitsEvent, record.NextReadAt, record.InstallationRetries, eventRetries)
			}
		})
	}
}

// scanHookBucket runs after once, when its first Scan has listed the records.
type scanHookBucket struct {
	*memBucket
	after func()
}

func (b *scanHookBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	err := b.memBucket.Scan(ctx, filter, visit)
	if after := b.after; after != nil {
		b.after = nil
		after()
	}
	return err
}

// TestBasePushJudgesTheWaitOnTheLatestRecord: a base push decides whether a record waits for its pull
// request on the record it writes, not on the listing before it. A wait for the pull request that a
// reader stores after the listing survives the push; a wait an earlier release stored as a deadline
// alone ends, as the read the push owes the record is due now.
func TestBasePushJudgesTheWaitOnTheLatestRecord(t *testing.T) {
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	t.Run("a pull request wait stored after the listing", func(t *testing.T) {
		listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		if _, _, err := update(bucket, p, true, func(r *Record) error {
			r.Owe("main")
			r.Take(now)
			r.InterestUntil = ms(now.Add(time.Hour))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		hooked := &scanHookBucket{memBucket: bucket}
		listener.Bucket = hooked
		hooked.after = func() {
			if _, _, err := update(bucket, p, false, func(r *Record) error {
				r.Claim = nil
				r.PullRequestRetries = 0
				r.retryAfter(now, ErrNoPullRequest)
				return nil
			}); err != nil {
				t.Error(err)
			}
		}
		if err := listener.basePushed(context.Background(), p.Owner, p.Repo, "main"); err != nil {
			t.Fatal(err)
		}
		if hooked.after != nil {
			t.Fatal("UNKNOWN: the base push listed no records")
		}
		if record, _ := readRecord(t, bucket, p); record.AwaitsEvent != AwaitsPullRequest || record.NextReadAt != ms(now.Add(waitBound)) {
			t.Fatalf("a base push ended a wait for the pull request stored after its listing: waits for %q until %d; want %q until %d",
				record.AwaitsEvent, record.NextReadAt, AwaitsPullRequest, ms(now.Add(waitBound)))
		}
	})
	t.Run("a deadline an earlier release stored", func(t *testing.T) {
		listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		if _, _, err := update(bucket, p, true, func(r *Record) error {
			r.Owe("main")
			r.NextReadAt = ms(now.Add(waitBound))
			r.InterestUntil = ms(now.Add(time.Hour))
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := listener.basePushed(context.Background(), p.Owner, p.Repo, "main"); err != nil {
			t.Fatal(err)
		}
		if record, _ := readRecord(t, bucket, p); record.NextReadAt != 0 || !record.Due(now) {
			t.Fatalf("a base push left the read it owes behind a stored deadline: next read at %d (now %d), due %t; want due now",
				record.NextReadAt, ms(now), record.Due(now))
		}
	})
}
