package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
)

func installationBody(action, login string) map[string]any {
	return map[string]any{"action": action, "installation": map[string]any{"id": float64(7), "account": map[string]any{"login": login}}}
}

func addedBody(login string, repos ...string) map[string]any {
	body := installationBody("added", login)
	var added []any
	for _, repo := range repos {
		added = append(added, map[string]any{"name": repo, "full_name": login + "/" + repo})
	}
	body["repositories_added"] = added
	return body
}

func passesFor(t *testing.T, listener *Listener, reader *Reader, now *time.Time, d time.Duration) {
	t.Helper()
	for start := *now; now.Before(start.Add(d)); *now = now.Add(PassInterval) {
		if now.Sub(start)%ScanInterval == 0 {
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
		}
		reader.Pass(context.Background())
	}
}

func catalogReader(bucket *memBucket, github GitHub, now func() time.Time, catalog RepositoryCatalog) *Reader {
	return &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: now,
		NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
}

// lastingGitHub answers every number, or with null set (or for its first nullReads reads), a null
// alias for each number, with an error entry of errorType on its path when errorType is set, read
// by ParseAnswer.
type lastingGitHub struct {
	reads      int
	freshReads int
	err        error
	mintErr    bool
	null       bool
	nullReads  int
	errorType  string
	first      func()
}

func (g *lastingGitHub) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.reads++
	if FreshToken(ctx) {
		if g.mintErr {
			return nil, errors.New("mint token for the repository: GitHub answered 502")
		}
		g.freshReads++
		FreshTokenMinted(ctx)
	}
	if g.first != nil {
		first := g.first
		g.first = nil
		first()
	}
	if g.err != nil {
		return nil, g.err
	}
	if g.null || g.reads <= g.nullReads {
		aliases, errs := map[string]any{}, []any{}
		for _, n := range numbers {
			aliases["p"+n] = nil
			if g.errorType != "" {
				errs = append(errs, map[string]any{"type": g.errorType, "path": []any{"repository", "p" + n}, "message": "refused"})
			}
		}
		body, err := json.Marshal(map[string]any{"data": map[string]any{"repository": aliases}, "errors": errs})
		if err != nil {
			return nil, err
		}
		return ParseAnswer(owner, repo, numbers, body)
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: Mergeable}
	}
	return answers, nil
}

var errSuspended = fmt.Errorf("%w: installation 7 of acme is suspended", ErrNoInstalledRepository)

// TestReviewInstallationEventResolvesAnUnresolvedTopic: a topic whose owner's installation names
// no matching repository is listed again only after an installation event for that owner, once,
// and a redelivery of the event lists nothing more.
func TestReviewInstallationEventResolvesAnUnresolvedTopic(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 1 || len(catalog.installationsRead) != 1 {
		t.Fatalf("the first discovery listed the installations %d times and their repositories %d times, want 1 and 1", catalog.installationLists, len(catalog.installationsRead))
	}
	passesFor(t, listener, reader, &now, time.Hour)
	for _, other := range []map[string]any{addedBody("not-acme", "tool"), addedBody("Acme", "other")} {
		if err := listener.Observe(ctx, "installation_repositories", other); err != nil {
			t.Fatal(err)
		}
		reader.Pass(ctx)
		if catalog.installationLists != 1 || len(catalog.installationsRead) != 1 {
			t.Fatalf("after an addition of %v the topic was listed %d times and its repositories %d times, want 1 and 1", other["repositories_added"], catalog.installationLists, len(catalog.installationsRead))
		}
	}
	catalog.repositories = []string{"acme/tool"}
	if err := listener.Observe(ctx, "installation_repositories", addedBody("Acme", "tool")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 2 {
		t.Fatalf("the pass after acme's installation event listed the installations %d times in all, want 2", catalog.installationLists)
	}
	canonical := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	if record, kept := readRecord(t, bucket, canonical); !kept || !record.Owed {
		t.Fatalf("the canonical record after the resolution is kept %t, owed %t; want a record that owes a read", kept, record.Owed)
	}
	if err := listener.Observe(ctx, "installation_repositories", addedBody("Acme", "tool")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, time.Hour)
	if catalog.installationLists != 2 {
		t.Fatalf("a redelivered installation event listed the installations %d times in all, want 2", catalog.installationLists)
	}
}

// TestReviewInstallationEventMintsOneFreshTokenForAFailingRead: the first read after an installation
// event asks for a fresh token. When it fails for another cause, such as a 502, its retries on the
// ladder use the token that read minted.
func TestReviewInstallationEventMintsOneFreshTokenForAFailingRead(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	github.err = errors.New("GitHub answered 502")
	before := github.reads
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	if retries := github.reads - before; retries < 3 || github.freshReads != 1 {
		t.Fatalf("after the unsuspend, %d reads that GitHub answered 502 asked for %d fresh tokens, want several reads and 1 fresh token", retries, github.freshReads)
	}
}

// TestReviewInstallationEventListsWithOneFreshTokenForAFailingListing: the first resolution after an
// installation event lists with a fresh token. When the listing fails for another cause, its retries
// on the ladder use the token that listing minted.
func TestReviewInstallationEventListsWithOneFreshTokenForAFailingListing(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	passesFor(t, listener, reader, &now, time.Hour)
	catalog.listingErr = errors.New("GitHub answered 502")
	before := len(catalog.installationsRead)
	if err := listener.Observe(ctx, "installation", installationBody("created", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	if retries := len(catalog.installationsRead) - before; retries < 3 || catalog.freshListings != 1 {
		t.Fatalf("after the installation event, %d listings that GitHub answered 502 asked for %d fresh tokens, want several listings and 1 fresh token", retries, catalog.freshListings)
	}
}

// TestReviewInstallationEventKeepsItsFreshReadWhenTheListingNeverMints: a listing that fails before
// it mints, as when GitHub answers the installations listing 502, leaves the wake's fresh read for
// the next try, which mints, and the topic is not parked meanwhile.
func TestReviewInstallationEventKeepsItsFreshReadWhenTheListingNeverMints(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	passesFor(t, listener, reader, &now, time.Hour)
	catalog.err = errors.New("GitHub answered the installations listing 502")
	if err := listener.Observe(ctx, "installation", installationBody("created", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	if catalog.freshListings != 0 {
		t.Fatalf("a listing that never reached the mint asked for %d fresh tokens, want 0", catalog.freshListings)
	}
	if record, _ := readRecord(t, bucket, subject); record.AwaitsEvent != "" {
		t.Fatalf("a topic whose listings answered 502 awaits %q, want it on the retry ladder", record.AwaitsEvent)
	}
	catalog.err, catalog.repositories = nil, []string{"acme/tool"}
	passesFor(t, listener, reader, &now, LadderWait+PassInterval)
	if catalog.freshListings != 1 {
		t.Fatalf("the listing after the failures asked for %d fresh tokens, want 1", catalog.freshListings)
	}
	if record, _ := readRecord(t, bucket, subject); !record.Resolved {
		t.Fatal("the topic was not resolved after its listings recovered")
	}
}

// TestReviewInstallationEventKeepsItsFreshReadWhenTheReadNeverMints: a canonical read that fails
// before it mints leaves the wake's fresh read for the next try, which mints.
func TestReviewInstallationEventKeepsItsFreshReadWhenTheReadNeverMints(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	github.err, github.mintErr = errors.New("GitHub answered the token mint 502"), true
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 5*time.Minute)
	if github.freshReads != 0 {
		t.Fatalf("a read that never reached the mint asked for %d fresh tokens, want 0", github.freshReads)
	}
	github.err, github.mintErr = nil, false
	passesFor(t, listener, reader, &now, LadderWait+PassInterval)
	if github.freshReads != 1 {
		t.Fatalf("the read after the failed mints asked for %d fresh tokens, want 1", github.freshReads)
	}
}

// installationTokens models an installation's cached token: one minted before a repository was
// added to the installation does not see that repository.
type installationTokens struct {
	generation  int
	visibleFrom int
	fresh       int
	during      func()
}

func (k *installationTokens) sees(ctx context.Context) bool {
	if FreshToken(ctx) {
		k.fresh++
		if during := k.during; during != nil {
			k.during = nil
			during()
		}
		k.generation++
		FreshTokenMinted(ctx)
	}
	return k.visibleFrom != 0 && k.generation >= k.visibleFrom
}

func (k *installationTokens) addDuringMint() { k.visibleFrom = k.generation + 2 }

type tokenCatalog struct{ tokens *installationTokens }

func (c tokenCatalog) ReadInstallations(context.Context) ([]Installation, error) {
	return []Installation{{ID: 7, AccountLogin: "acme"}}, nil
}

func (c tokenCatalog) ReadInstallationRepositoriesByID(ctx context.Context, _ int64) ([]string, error) {
	if c.tokens.sees(ctx) {
		return []string{"acme/other", "acme/newrepo"}, nil
	}
	return []string{"acme/other"}, nil
}

type tokenGitHub struct{ tokens *installationTokens }

func (g tokenGitHub) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	if !g.tokens.sees(ctx) {
		return nil, fmt.Errorf("%w: the token does not see %s/%s", ErrNoInstalledRepository, owner, repo)
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: Mergeable}
	}
	return answers, nil
}

// TestReviewInstallationEventDuringAFreshListingKeepsItsFreshRead: a repository added while the
// wake's fresh listing mints its token may be missing from that token's listing. The `added` event
// that arrives during the call marks a fresh read the call does not spend, so the next listing mints
// a token that sees the repository and the topic resolves.
func TestReviewInstallationEventDuringAFreshListingKeepsItsFreshRead(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "newrepo", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	tokens := &installationTokens{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, tokenCatalog{tokens})
	passesFor(t, listener, reader, &now, time.Hour)
	tokens.during = func() {
		tokens.addDuringMint()
		if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "newrepo")); err != nil {
			t.Fatal(err)
		}
	}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 10*time.Minute)
	if record, _ := readRecord(t, bucket, subject); !record.Resolved {
		t.Fatalf("the topic is unresolved after the added event, awaiting %q, after %d fresh listings", record.AwaitsEvent, tokens.fresh)
	}
	if tokens.fresh != 2 {
		t.Fatalf("the unsuspend and the added event cost %d fresh listings, want one for each", tokens.fresh)
	}
}

// TestReviewInstallationEventDuringAFreshReadKeepsItsFreshRead: as for a listing, an `added` event
// that arrives while the wake's fresh read mints its token marks a fresh read that read does not
// spend, so the next read mints a token that sees the repository and the pull request is read.
func TestReviewInstallationEventDuringAFreshReadKeepsItsFreshRead(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "newrepo", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	tokens := &installationTokens{}
	reader := catalogReader(bucket, tokenGitHub{tokens}, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	tokens.during = func() {
		tokens.addDuringMint()
		if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "newrepo")); err != nil {
			t.Fatal(err)
		}
	}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, 10*time.Minute)
	if record, _ := readRecord(t, bucket, p); record.Owed {
		t.Fatalf("the pull request is unread after the added event, awaiting %q, after %d fresh reads", record.AwaitsEvent, tokens.fresh)
	}
	if tokens.fresh != 2 {
		t.Fatalf("the unsuspend and the added event cost %d fresh reads, want one for each", tokens.fresh)
	}
}

// TestReviewRepositoryEventEndsTheWaitOfItsTopic: a repository's creation, rename or transfer under
// a topic's owner and name, which GitHub sends for a repository an installation already covers,
// ends that topic's wait, and the same event for another repository ends nothing.
func TestReviewRepositoryEventEndsTheWaitOfItsTopic(t *testing.T) {
	for _, action := range []string{"created", "renamed", "transferred"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
			listener, bucket, _ := newTestListener(nil)
			listener.Subscribers = namespaceSubscribers{subject: subject}
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			catalog := &mergeCatalog{}
			reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
			passesFor(t, listener, reader, &now, time.Hour)
			repository := func(name string) map[string]any {
				return map[string]any{"action": action, "repository": map[string]any{"name": name, "owner": map[string]any{"login": "Acme"}}}
			}
			if err := listener.Observe(ctx, "repository", repository("other")); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			if catalog.installationLists != 1 {
				t.Fatalf("after a repository %s of another repository the installations were listed %d times in all, want 1", action, catalog.installationLists)
			}
			catalog.repositories = []string{"acme/tool"}
			if err := listener.Observe(ctx, "repository", repository("tool")); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			if catalog.installationLists != 2 {
				t.Fatalf("the pass after the topic's repository %s listed the installations %d times in all, want 2", action, catalog.installationLists)
			}
		})
	}
}

// TestReviewNewSessionEndsAnUnresolvedTopicsWait: a session that subscribes to a topic waiting for
// an installation gets its own discovery at the next pass, and the topic then waits again.
func TestReviewNewSessionEndsAnUnresolvedTopicsWait(t *testing.T) {
	subject := PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s1"}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	reader.Pass(context.Background())
	if catalog.installationLists != 1 {
		t.Fatalf("the first discovery listed the installations %d times, want 1", catalog.installationLists)
	}
	now = now.Add(PassInterval)
	listener.Subscribers = namespaceSubscribers{subject: subject, session: "s2"}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(context.Background())
	if catalog.installationLists != 2 {
		t.Fatalf("a new session's discovery listed the installations %d times in all, want 2: the wait held it back", catalog.installationLists)
	}
	passesFor(t, listener, reader, &now, time.Hour)
	if catalog.installationLists != 2 {
		t.Fatalf("listed the installations %d times in all within an hour of the new session's discovery, want 2", catalog.installationLists)
	}
}

// TestReviewFailedTopicListingRetriesAfterLadderWait: a resolution that fails for any other cause,
// such as an installations listing GitHub did not answer, is retried after LadderWait.
func TestReviewFailedTopicListingRetriesAfterLadderWait(t *testing.T) {
	subject := PullRequest{Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	catalog := &mergeCatalog{err: errors.New("injected listing failure")}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	reader.Pass(context.Background())
	now = now.Add(LadderWait - time.Second)
	reader.Pass(context.Background())
	if catalog.installationLists != 1 {
		t.Fatalf("a failed listing was listed again %d times in all within %s, want 1", catalog.installationLists, LadderWait)
	}
	now = now.Add(time.Second)
	reader.Pass(context.Background())
	if catalog.installationLists != 2 {
		t.Fatalf("a failed listing was listed %d times in all %s after it, want 2", catalog.installationLists, LadderWait)
	}
}

// TestReviewPullRequestGitHubDoesNotHaveWaitsForAWebhook: a pull request GitHub keeps answering
// NOT_FOUND for is read again a bounded number of times after the scan that found its subscriber,
// then only after a webhook that owes it a read, not on a clock.
func TestReviewPullRequestGitHubDoesNotHaveWaitsForAWebhook(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &lastingGitHub{null: true, errorType: "NOT_FOUND"}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	retried := github.reads
	if retried < 2 {
		t.Fatalf("read a pull request GitHub answered NOT_FOUND for %d times in an hour, want it retried", retried)
	}
	passesFor(t, listener, reader, &now, 3*time.Hour)
	if github.reads != retried {
		t.Fatalf("read a pull request GitHub does not have %d times in the hour and %d in four, want no read after the retries", retried, github.reads)
	}
	github.null = false
	opened := map[string]any{"action": "opened", "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": float64(1), "state": "open", "base": map[string]any{"ref": "main"}}}
	if err := listener.Observe(ctx, "pull_request", opened); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if github.reads != retried+1 {
		t.Fatalf("the pass after the pull request's opened webhook read %d times, want 1", github.reads-retried)
	}
}

// TestReviewLaggedNotFoundAfterAWebhookIsRetried: a pull request GitHub answers NOT_FOUND for twice
// after the webhook that owes it a read, as a lagging GitHub can just after `opened`, is read on the
// ladder until GitHub finds it, and is then not waiting for a webhook: a push to its base owes it a
// read.
func TestReviewLaggedNotFoundAfterAWebhookIsRetried(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	opened := map[string]any{"action": "opened", "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": float64(1), "state": "open", "base": map[string]any{"ref": "main"}}}
	if err := listener.Observe(ctx, "pull_request", opened); err != nil {
		t.Fatal(err)
	}
	github := &lastingGitHub{nullReads: 2, errorType: "NOT_FOUND"}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	if github.reads != 3 {
		t.Fatalf("read a pull request GitHub answered NOT_FOUND for twice %d times in an hour, want the two answers and one more read", github.reads)
	}
	push := map[string]any{"ref": "refs/heads/main", "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}}}
	if err := listener.Observe(ctx, "push", push); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if github.reads != 4 {
		t.Fatalf("a push to the base of a pull request GitHub found read it %d more times, want 1", github.reads-3)
	}
}

// TestReviewPullRequestLeftOutForAnotherCauseRetriesAtLadderWait: a null alias with no error, or
// with an error other than NOT_FOUND, is read again after LadderWait.
func TestReviewPullRequestLeftOutForAnotherCauseRetriesAtLadderWait(t *testing.T) {
	for _, errorType := range []string{"", "FORBIDDEN", "INTERNAL"} {
		t.Run("error type "+errorType, func(t *testing.T) {
			ctx := context.Background()
			p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
			listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
			now := time.Unix(100, 0)
			listener.Now = func() time.Time { return now }
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			github := &lastingGitHub{null: true, errorType: errorType}
			reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
			reader.Pass(ctx)
			now = now.Add(LadderWait - time.Second)
			reader.Pass(ctx)
			if github.reads != 1 {
				t.Fatalf("read a left-out pull request %d times within %s, want 1", github.reads, LadderWait)
			}
			now = now.Add(time.Second)
			reader.Pass(ctx)
			if github.reads != 2 {
				t.Fatalf("read a left-out pull request %d times in all %s after the first read, want 2", github.reads, LadderWait)
			}
		})
	}
}

// TestReviewSuspendedInstallationWaitsForItsUnsuspend: a topic whose installation is suspended
// lists its repositories again only after the installation's unsuspend.
func TestReviewSuspendedInstallationWaitsForItsUnsuspend(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{suspended: true, repositories: []string{"acme/tool"}}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 1 || len(catalog.installationsRead) != 0 {
		t.Fatalf("the first discovery listed the installations %d times and the suspended installation's repositories %d times, want 1 and 0", catalog.installationLists, len(catalog.installationsRead))
	}
	now = now.Add(LadderWait)
	reader.Pass(ctx)
	passesFor(t, listener, reader, &now, 3*time.Hour)
	if catalog.installationLists != 1 || len(catalog.installationsRead) != 0 {
		t.Fatalf("in 3 hours a topic whose installation is suspended listed the installations %d times and its repositories %d times, want 1 and 0", catalog.installationLists, len(catalog.installationsRead))
	}
	catalog.suspended = false
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 2 || len(catalog.installationsRead) != 1 {
		t.Fatalf("the pass after the unsuspend listed the installations %d times and the repositories %d times in all, want 2 and 1", catalog.installationLists, len(catalog.installationsRead))
	}
	if record, kept := readRecord(t, bucket, PullRequest{Owner: "acme", Repo: "tool", Number: "1"}); !kept || !record.Owed {
		t.Fatalf("the canonical record after the unsuspend is kept %t, owed %t; want a record that owes a read", kept, record.Owed)
	}
}

// TestReviewCanonicalReadOfASuspendedInstallationWaitsForItsUnsuspend: a read that the
// installation's suspension refuses is tried again only after its unsuspend, and a redelivery of
// the unsuspend reads nothing more.
func TestReviewCanonicalReadOfASuspendedInstallationWaitsForItsUnsuspend(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	reader.Pass(ctx)
	if github.reads != 1 {
		t.Fatalf("the first pass read %d times, want 1", github.reads)
	}
	now = now.Add(LadderWait)
	reader.Pass(ctx)
	passesFor(t, listener, reader, &now, 3*time.Hour)
	if github.reads != 1 {
		t.Fatalf("read a suspended installation's pull request %d times in 3 hours, want 1", github.reads)
	}
	github.err = nil
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "ACME")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if github.reads != 2 {
		t.Fatalf("the pass after the unsuspend read %d times in all, want 2", github.reads)
	}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "ACME")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, time.Hour)
	if github.reads != 2 {
		t.Fatalf("a redelivered unsuspend read %d times in all, want 2", github.reads)
	}
}

// TestReviewInstallationEventDuringAResolutionIsNotLost: an installation event that lands while a
// pass resolves the topic against the listing it took before the event is not overwritten by that
// pass's wait.
func TestReviewInstallationEventDuringAResolutionIsNotLost(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	resolutions := 0
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Now: listener.Now,
		NewResolver: resolverForPass(func(ctx context.Context, p PullRequest) ([]PullRequest, error) {
			resolutions++
			if resolutions == 1 {
				if err := listener.Observe(ctx, "installation", installationBody("created", "acme")); err != nil {
					t.Error(err)
				}
				return nil, fmt.Errorf("%w: listed before the installation", ErrNoInstalledRepository)
			}
			return []PullRequest{{Owner: "acme", Repo: "tool", Number: p.Number}}, nil
		})}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	now = now.Add(PassInterval)
	reader.Pass(ctx)
	if resolutions != 2 {
		t.Fatalf("resolved the topic %d times, want 2: the installation that landed during the first resolution was lost", resolutions)
	}
}

// TestReviewInstallationEventDuringAReadIsNotLost: an unsuspend that lands while a read the
// suspension refuses is in flight owes the record a read, so the refusal waits LadderWait, not for
// another installation event.
func TestReviewInstallationEventDuringAReadIsNotLost(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	github := &lastingGitHub{err: errSuspended}
	github.first = func() {
		if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
			t.Error(err)
		}
	}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	reader.Pass(ctx)
	github.err = nil
	now = now.Add(LadderWait)
	reader.Pass(ctx)
	if github.reads != 2 {
		t.Fatalf("read %d times, want 2: the unsuspend that landed during the first read was lost", github.reads)
	}
}

// TestReviewWebhookDuringARefusedReadIsReadAgain: a pull_request webhook that owes the record a
// read while a read the suspension refuses is in flight is read after LadderWait: the refusal
// answered the older trigger, so it does not make the newer one wait for an installation event.
func TestReviewWebhookDuringARefusedReadIsReadAgain(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	github := &lastingGitHub{err: errSuspended}
	github.first = func() {
		synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}},
			"pull_request": map[string]any{"number": float64(1), "state": "open", "base": map[string]any{"ref": "main"}}}
		if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
			t.Error(err)
		}
	}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	reader.Pass(ctx)
	now = now.Add(LadderWait)
	reader.Pass(ctx)
	if github.reads != 2 {
		t.Fatalf("read %d times, want 2: the webhook that landed during the refused read was lost", github.reads)
	}
}

// TestReviewPushOwesNoReadToAPullRequestGitHubDoesNotHave: pushes to branches of the repository
// add no read to a pull request GitHub answers NOT_FOUND for: a push opens no pull request.
func TestReviewPushOwesNoReadToAPullRequestGitHubDoesNotHave(t *testing.T) {
	reads := func(pushes int) int {
		ctx := context.Background()
		p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
		listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		github := &lastingGitHub{null: true, errorType: "NOT_FOUND"}
		reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
		for n := range 20 {
			if n < pushes {
				push := map[string]any{"ref": fmt.Sprintf("refs/heads/feature-%d", n), "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}}}
				if err := listener.Observe(ctx, "push", push); err != nil {
					t.Fatal(err)
				}
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader.Pass(ctx)
			now = now.Add(LadderWait)
		}
		return github.reads
	}
	const pushes = 10
	if quiet, pushed := reads(0), reads(pushes); pushed != quiet {
		t.Fatalf("%d pushes to the repository read a pull request GitHub does not have %d times, want the %d reads it gets with no push", pushes, pushed, quiet)
	}
}

// TestReviewListenerRestartEndsAnInstallationWait: a listener process's first scan, and its
// store's readiness, end the waits of the records it scans, so an installation event the listener
// answered before its store was ready is not lost.
func TestReviewListenerRestartEndsAnInstallationWait(t *testing.T) {
	ctx := context.Background()
	t.Run("topic", func(t *testing.T) {
		subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
		listener, bucket, _ := newTestListener(nil)
		listener.Subscribers = namespaceSubscribers{subject: subject}
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		catalog := &mergeCatalog{}
		reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
		passesFor(t, listener, reader, &now, time.Hour)
		if catalog.installationLists != 1 {
			t.Fatalf("listed the installations %d times in an hour, want 1", catalog.installationLists)
		}
		restarted := &Listener{Bucket: bucket, Subscribers: listener.Subscribers, Publisher: listener.Publisher, Log: listener.Log, Now: listener.Now}
		if err := restarted.Scan(); err != nil {
			t.Fatal(err)
		}
		reader.Pass(ctx)
		if catalog.installationLists != 2 {
			t.Fatalf("the pass after a restarted listener's first scan listed the installations %d times in all, want 2", catalog.installationLists)
		}
	})
	t.Run("canonical", func(t *testing.T) {
		p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
		listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
		now := time.Unix(100, 0)
		listener.Now = func() time.Time { return now }
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		github := &lastingGitHub{err: errSuspended}
		reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
		passesFor(t, listener, reader, &now, time.Hour)
		if github.reads != 1 {
			t.Fatalf("read %d times in an hour, want 1", github.reads)
		}
		restarted := &Listener{Bucket: bucket, Subscribers: listener.Subscribers, Publisher: listener.Publisher, Log: listener.Log, Now: listener.Now}
		if err := restarted.RefreshSubscribed(ctx); err != nil {
			t.Fatal(err)
		}
		reader.Pass(ctx)
		if github.reads != 2 {
			t.Fatalf("the pass after a restarted listener's store became ready read %d times in all, want 2", github.reads)
		}
	})
}

// TestReviewWaitingRecordIsReadAtItsStoredNextRead: a record that waits for an event (a topic no
// installation covers, a pull request whose installation is suspended, a pull request GitHub answers
// NOT_FOUND for), once any retries are spent, stores a finite next read in the future, is read at it
// and not before it, and then waits again, so its reads come at one steady period.
func TestReviewWaitingRecordIsReadAtItsStoredNextRead(t *testing.T) {
	const waits = 3
	for _, row := range []struct {
		name   string
		topic  bool
		github *lastingGitHub
	}{
		{"a topic no installation covers", true, &lastingGitHub{}},
		{"a suspended installation's pull request", false, &lastingGitHub{err: errSuspended}},
		{"a pull request GitHub answers NOT_FOUND for", false, &lastingGitHub{null: true, errorType: "NOT_FOUND"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			p := PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1"}
			listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
			catalog := &mergeCatalog{}
			reads := func() int { return row.github.reads }
			if row.topic {
				p.TopicOnly = true
				listener.Subscribers = namespaceSubscribers{subject: p}
				reads = func() int { return catalog.installationLists }
			}
			start := time.Unix(100, 0)
			now := start
			listener.Now = func() time.Time { return now }
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			reader := catalogReader(bucket, row.github, listener.Now, catalog)
			reader.Pass(ctx)
			passesFor(t, listener, reader, &now, time.Hour)
			var gaps []int64
			var readAt int64
			for wait := 1; wait <= waits; wait++ {
				record, _ := readRecord(t, bucket, p)
				next := record.NextReadAt
				if next <= ms(now) || next == math.MaxInt64 {
					t.Fatalf("wait %d: a waiting record stores its next read at %d, want a finite time after %d", wait, next, ms(now))
				}
				before := reads()
				for ms(now) < next {
					now = now.Add(PassInterval)
					if now.Unix()%30 == 0 {
						if err := listener.Scan(); err != nil {
							t.Fatal(err)
						}
					}
					reader.Pass(ctx)
					if reads() != before && ms(now) < next {
						t.Fatalf("wait %d: read a waiting record at %d, before its stored next read %d", wait, ms(now), next)
					}
				}
				if got := reads() - before; got != 1 {
					t.Fatalf("wait %d: read a waiting record %d times at its stored next read %d, want once", wait, got, next)
				}
				if readAt != 0 {
					gaps = append(gaps, ms(now)-readAt)
				}
				readAt = ms(now)
			}
			for _, gap := range gaps[1:] {
				if gap != gaps[0] {
					t.Fatalf("the reads of a waiting record came %v milliseconds apart, want one steady period", gaps)
				}
			}
			record, _ := readRecord(t, bucket, p)
			if row.topic && record.Resolved {
				t.Fatal("a topic no installation covers was marked resolved")
			}
		})
	}
}

// TestReviewWaitStrippedByAnEarlierListenerIsEndedByAWebhook: a listener of an earlier release
// rewrites a waiting record without the wait's marker and keeps its next read a long way off; a
// webhook that owes the record a read still ends that wait at once.
func TestReviewWaitStrippedByAnEarlierListenerIsEndedByAWebhook(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	value, revision, err := bucket.Get(Key(p))
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "awaits_event")
	if value, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Update(Key(p), value, revision); err != nil {
		t.Fatal(err)
	}
	before := github.reads
	github.err = nil
	synchronize := map[string]any{"action": "synchronize", "repository": map[string]any{"name": "tool", "owner": map[string]any{"login": "acme"}},
		"pull_request": map[string]any{"number": float64(1), "state": "open", "base": map[string]any{"ref": "main"}}}
	if err := listener.Observe(ctx, "pull_request", synchronize); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if got := github.reads - before; got != 1 {
		t.Fatalf("the pass after a webhook read a wait an earlier listener stripped %d times, want 1", got)
	}
}

// TestReviewFirstScanEndsTheInstallationWaitOfAStandingRecord: a pull request with a standing
// conflict that waits for an installation, whose unsuspend the listener answered before its store
// was ready, is read at a restarted listener's first scan that finds a subscriber.
func TestReviewFirstScanEndsTheInstallationWaitOfAStandingRecord(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(bucket, p, false, func(r *Record) error {
		r.Standing = &Event{Head: "old-head", Base: "main", ConfirmedAt: ms(now.Add(-time.Hour))}
		r.Told, r.Reached = []string{"old-head"}, []string{"s1"}
		r.Delivered = map[string][]string{"old-head": {"s1"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	if github.reads != 1 {
		t.Fatalf("read a suspended installation's pull request %d times in an hour, want 1", github.reads)
	}
	github.err = nil
	restarted := &Listener{Bucket: bucket, Subscribers: staticSubscribers{p: {"s2"}}, Publisher: listener.Publisher, Log: listener.Log, Now: listener.Now}
	if err := restarted.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if github.reads != 2 {
		t.Fatalf("the pass after a restarted listener's first scan read a standing record %d times in all, want 2", github.reads)
	}
}

// TestReviewStaleListingAfterAnInstallationEventIsRetried: the pass after an installation event can
// read a listing that does not show the installation yet. The topic is listed again on the ladder
// and resolves once the listing shows it.
func TestReviewStaleListingAfterAnInstallationEventIsRetried(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	passesFor(t, listener, reader, &now, time.Hour)
	if err := listener.Observe(ctx, "installation", installationBody("created", "acme")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 2 {
		t.Fatalf("the pass after the installation event listed the installations %d times in all, want 2", catalog.installationLists)
	}
	catalog.repositories = []string{"acme/tool"}
	passesFor(t, listener, reader, &now, LadderWait+PassInterval)
	if catalog.installationLists != 3 {
		t.Fatalf("a stale listing after the installation event was listed again %d times in all, want 3", catalog.installationLists)
	}
	if record, kept := readRecord(t, bucket, PullRequest{Owner: "acme", Repo: "tool", Number: "1"}); !kept || !record.Owed {
		t.Fatalf("the canonical record after the retried listing is kept %t, owed %t; want a record that owes a read", kept, record.Owed)
	}
}

// TestReviewStaleListingsAfterAnInstallationEventWaitAgain: listings that keep naming no
// repository after an installation event are retried a bounded number of times, and the topic
// then waits for another event.
func TestReviewStaleListingsAfterAnInstallationEventWaitAgain(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	passesFor(t, listener, reader, &now, time.Hour)
	before := catalog.installationLists
	if err := listener.Observe(ctx, "installation", installationBody("created", "acme")); err != nil {
		t.Fatal(err)
	}
	passesFor(t, listener, reader, &now, time.Hour)
	retried := catalog.installationLists - before
	if retried < 2 {
		t.Fatalf("an installation event's stale listing was listed %d times, want it retried", retried)
	}
	passesFor(t, listener, reader, &now, 3*time.Hour)
	if after := catalog.installationLists - before; after != retried {
		t.Fatalf("stale listings after an installation event were listed %d times within an hour and %d within four, want no listing after the retries", retried, after)
	}
}

// TestReviewStaleReadAfterAnUnsuspendIsRetried: the read after an unsuspend can still be refused as
// suspended; it is read again on the ladder.
func TestReviewStaleReadAfterAnUnsuspendIsRetried(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "tool", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	github := &lastingGitHub{err: errSuspended}
	reader := catalogReader(bucket, github, listener.Now, &mergeCatalog{})
	passesFor(t, listener, reader, &now, time.Hour)
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if github.reads != 2 {
		t.Fatalf("the pass after the unsuspend read %d times in all, want 2", github.reads)
	}
	github.err = nil
	passesFor(t, listener, reader, &now, LadderWait+PassInterval)
	if github.reads != 3 {
		t.Fatalf("a read refused as suspended after the unsuspend was read again %d times in all, want 3", github.reads)
	}
}
