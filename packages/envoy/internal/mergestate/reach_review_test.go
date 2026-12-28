package mergestate

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

// refusableGitHub answers every number of a query CONFLICTING at head h1, or err while it is set,
// and counts its reads and the reads that minted a fresh token.
type refusableGitHub struct {
	reads, freshReads int
	err               error
}

func (g *refusableGitHub) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.reads++
	if FreshToken(ctx) {
		g.freshReads++
		FreshTokenMinted(ctx)
	}
	if g.err != nil {
		return nil, g.err
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "h1", Base: "main", Mergeable: Conflicting}
	}
	return answers, nil
}

// notFoundGitHub answers every number of a query GitHub's NOT_FOUND.
type notFoundGitHub struct{ reads int }

func (g *notFoundGitHub) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.reads++
	if FreshToken(ctx) {
		FreshTokenMinted(ctx)
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, NotFound: true}
	}
	return answers, nil
}

// TestInstallationEventReachesAParkedConflictConfirmation: a pull request read CONFLICTING once owes
// no read, only the confirmation a minute later. When the installation's suspension refuses that
// confirmation with no retries left, the confirmation waits for an installation event; the unsuspend
// ends that wait, and the next pass confirms the conflict.
func TestInstallationEventReachesAParkedConflictConfirmation(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &refusableGitHub{}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	github.err = fmt.Errorf("%w: the installation is suspended", ErrNoInstalledRepository)
	now = now.Add(ConfirmWait)
	reader.Pass(ctx)
	parked, _ := readRecord(t, bucket, p)
	if github.reads != 2 || parked.Owed || parked.Claim != nil || parked.First == nil || parked.AwaitsEvent != AwaitsInstallation || parked.NextReadAt < ms(now.Add(time.Hour)) {
		t.Fatalf("UNKNOWN: after %d reads the record owes %t, holds a claim %t, has a first read %t and waits for %q until %d (now %d); want a confirmation parked for a day after 2 reads",
			github.reads, parked.Owed, parked.Claim != nil, parked.First != nil, parked.AwaitsEvent, parked.NextReadAt, ms(now))
	}
	passesFor(t, listener, reader, &now, time.Hour)
	if github.reads != 2 {
		t.Fatalf("UNKNOWN: the parked confirmation was read %d times in an hour, want 2 in all", github.reads)
	}
	github.err = nil
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 2*ConfirmWait)
	record, _ := readRecord(t, bucket, p)
	if github.reads == 2 || record.Standing == nil || record.Standing.Head != "h1" {
		t.Fatalf("after the unsuspend the reader read the parked confirmation %d more times in 2 minutes and confirmed the conflict %t; want a read that confirms it",
			github.reads-2, record.Standing != nil)
	}
}

// TestStaleTopicListingLeavesANewerCanonicalWait: a topic's listing that GitHub answered before an
// installation event writes nothing into a pull request record the event changed since the pass
// listed the records. Here another worker read that record after the event and stored its wait for
// the pull request; the stale listing leaves the wait as it is, and no read follows it.
func TestStaleTopicListingLeavesANewerCanonicalWait(t *testing.T) {
	ctx := context.Background()
	canonical := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	topic := PullRequest{Owner: "acme", Repo: "site", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(staticSubscribers{canonical: {"s1"}, topic: {"s2"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(bucket, canonical, false, func(r *Record) error {
		r.PullRequestRetries = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	github := &notFoundGitHub{}
	other := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now}
	listed := false
	worker := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now,
		NewResolver: resolverForPass(func(ctx context.Context, p PullRequest) ([]PullRequest, error) {
			if !listed {
				listed = true
				if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
					t.Error(err)
				}
				other.Pass(ctx)
			}
			return []PullRequest{canonical}, nil
		})}
	worker.Pass(ctx)
	record, _ := readRecord(t, bucket, canonical)
	if !listed {
		t.Fatal("UNKNOWN: the worker did not resolve the topic")
	}
	if github.reads != 1 || record.AwaitsEvent != AwaitsPullRequest || record.NextReadAt != ms(now.Add(waitBound)) {
		t.Fatalf("after a topic listing older than the event, the pull request was read %d times and waits for %q until %d; want the other worker's read alone and its wait for %q until %d",
			github.reads, record.AwaitsEvent, record.NextReadAt, AwaitsPullRequest, ms(now.Add(waitBound)))
	}
}

// TestTwoTopicsOfOnePassBothWriteTheirPullRequest: two subscription topics that spell one repository
// in different letter case resolve in one pass to the same pull request record. The first
// resolution's write is the pass's own, not a newer event, so the second writes too: the record holds
// both topics' sessions.
func TestTwoTopicsOfOnePassBothWriteTheirPullRequest(t *testing.T) {
	upper := PullRequest{Owner: "Acme", Repo: "Site", Number: "1", TopicOnly: true}
	lower := PullRequest{Owner: "acme", Repo: "site", Number: "1", TopicOnly: true}
	canonical := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{upper: {"s1"}, lower: {"s2"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	resolutions := 0
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &refusableGitHub{err: fmt.Errorf("unavailable")}, Now: listener.Now,
		NewResolver: resolverForPass(func(ctx context.Context, p PullRequest) ([]PullRequest, error) {
			resolutions++
			return []PullRequest{{Owner: "Acme", Repo: "Site", Number: p.Number}}, nil
		})}
	reader.Pass(context.Background())
	if resolutions != 2 {
		t.Fatalf("UNKNOWN: the first pass resolved %d topics, want both", resolutions)
	}
	record, found := readRecord(t, bucket, canonical)
	if !found || !slices.Contains(record.Observed, "s1") || !slices.Contains(record.Observed, "s2") {
		t.Fatalf("after one pass resolved both topics the record of %s/%s#%s (found %t) holds the sessions %v; want s1 and s2",
			canonical.Owner, canonical.Repo, canonical.Number, found, record.Observed)
	}
}

// TestRenameOfATopicsRepositoryResolvesItUnderTheNewName: with no configured rename, a topic that
// names a repository by its former name finds no installed repository and waits. The rename event
// that names the former name ends the wait, and the topic resolves under the repository's current
// name with one listing, no retries spent on the former name; its subscription keeps the resolved
// record read, and the event's redelivery lists nothing more.
func TestRenameOfATopicsRepositoryResolvesItUnderTheNewName(t *testing.T) {
	topic := PullRequest{Owner: "acme", Repo: "old", Number: "5", TopicOnly: true}
	current := PullRequest{Owner: "acme", Repo: "new", Number: "5"}
	listener, bucket, _ := newTestListener(staticSubscribers{topic: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{installed: []string{"new"}, visible: []string{"new"}}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if parked, _ := readRecord(t, bucket, topic); parked.Resolved || parked.AwaitsEvent != AwaitsInstallation {
		t.Fatalf("UNKNOWN: the topic under the former name resolved %t and waits for %q; want it waiting for an installation event", parked.Resolved, parked.AwaitsEvent)
	}
	listings := acme.listings
	renamed := map[string]any{"action": "renamed", "changes": map[string]any{"repository": map[string]any{"name": map[string]any{"from": "old"}}},
		"repository": map[string]any{"name": "new", "owner": map[string]any{"login": "acme"}}}
	if err := listener.Observe(context.Background(), "repository", renamed); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	resolved, _ := readRecord(t, bucket, topic)
	record, kept := readRecord(t, bucket, current)
	if got := acme.listings - listings; got != 1 || !resolved.Resolved || !kept || acme.reads == 0 {
		t.Fatalf("after the rename the reader listed the repositories %d times, resolved the topic %t, kept a record of %s/%s#%s %t and read %d times; want one listing that resolves the topic to that record, and a read",
			got, resolved.Resolved, current.Owner, current.Repo, current.Number, kept, acme.reads)
	}
	passesFor(t, listener, reader, &now, 10*time.Minute)
	if record, _ = readRecord(t, bucket, current); record.InterestUntil <= ms(now) {
		t.Fatalf("10 minutes after the resolution the record of %s/%s#%s holds interest until %d (now %d); want the subscription under the former name to keep it read",
			current.Owner, current.Repo, current.Number, record.InterestUntil, ms(now))
	}
	listings = acme.listings
	if err := listener.Observe(context.Background(), "repository", renamed); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	if got := acme.listings - listings; got != 0 {
		t.Fatalf("the rename's redelivery made the reader list the repositories %d times; want none, the topic already resolves under the current name", got)
	}
}
