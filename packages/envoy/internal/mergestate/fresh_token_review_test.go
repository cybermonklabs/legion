package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"
)

// acmeInstallation is the App's installation on acme as its tokens see it, as both the catalog and
// GitHub: a token sees the repositories added to the installation before its mint, a call asked
// for a fresh token mints one, and any other call reads with the token the last mint made.
type acmeInstallation struct {
	installed     []string
	visible       []string
	err           error
	listings      int
	freshListings int
	reads         int
	freshReads    int
	inside        func()
	fired         bool
	firedFresh    bool
	firedAt       int
}

func (a *acmeInstallation) add(repo string) { a.installed = append(a.installed, repo) }

func (a *acmeInstallation) call(ctx context.Context) bool {
	fresh := FreshToken(ctx)
	if fresh {
		a.visible = slices.Clone(a.installed)
		FreshTokenMinted(ctx)
	}
	if a.inside != nil {
		inside := a.inside
		a.inside = nil
		a.fired, a.firedFresh, a.firedAt = true, fresh, a.reads+a.listings
		inside()
	}
	return fresh
}

func (a *acmeInstallation) ReadInstallations(context.Context) ([]Installation, error) {
	return []Installation{{ID: 7, AccountLogin: "acme"}}, nil
}

func (a *acmeInstallation) ReadInstallationRepositoriesByID(ctx context.Context, _ int64) ([]string, error) {
	a.listings++
	if a.call(ctx) {
		a.freshListings++
	}
	var names []string
	for _, repo := range a.visible {
		names = append(names, "acme/"+repo)
	}
	return names, nil
}

func (a *acmeInstallation) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	a.reads++
	if a.call(ctx) {
		a.freshReads++
	}
	if a.err != nil {
		return nil, a.err
	}
	if !slices.Contains(a.visible, repo) {
		return nil, fmt.Errorf("%w: the token cannot see %s/%s", ErrNoInstalledRepository, owner, repo)
	}
	answers := map[string]Answer{}
	for _, n := range numbers {
		answers[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: Mergeable}
	}
	return answers, nil
}

func tokenSequences(t *testing.T, b *memBucket, p PullRequest) (install, token uint64) {
	t.Helper()
	value, _, err := b.Get(Key(p))
	if err != nil {
		t.Fatal(err)
	}
	var fields struct {
		InstallSeq uint64 `json:"install_seq"`
		TokenSeq   uint64 `json:"token_seq"`
	}
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Fatal(err)
	}
	return fields.InstallSeq, fields.TokenSeq
}

func synchronizeBody(p PullRequest) map[string]any {
	number, _ := strconv.Atoi(p.Number)
	return map[string]any{"action": "synchronize", "repository": map[string]any{"name": p.Repo, "owner": map[string]any{"login": p.Owner}},
		"pull_request": map[string]any{"number": float64(number), "state": "open", "base": map[string]any{"ref": "main"}}}
}

// TestInstallationEventDuringAFreshListingListsFreshAgain: an `added` event that lands while the
// listing after an unsuspend reads with a token minted before the addition makes a later listing
// mint again, so the topic resolves within three passes.
func TestInstallationEventDuringAFreshListingListsFreshAgain(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "newrepo", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if acme.listings != 1 {
		t.Fatalf("UNKNOWN: a topic no installation covers was listed %d times in an hour, want 1 before the event", acme.listings)
	}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	acme.inside = func() {
		acme.add("newrepo")
		if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "newrepo")); err != nil {
			t.Error(err)
		}
	}
	passesFor(t, listener, reader, &now, 3*PassInterval)
	if !acme.fired || !acme.firedFresh {
		t.Fatalf("UNKNOWN: the added event was delivered %t, inside a fresh listing %t; want it inside the fresh listing", acme.fired, acme.firedFresh)
	}
	record, _ := readRecord(t, bucket, subject)
	install, token := tokenSequences(t, bucket, subject)
	if acme.freshListings != 2 || !record.Resolved || install != 2 || token != 2 {
		t.Fatalf("within 3 passes of the unsuspend: fresh listings %d, resolved %t, install_seq %d, token_seq %d; want 2, true, 2, 2",
			acme.freshListings, record.Resolved, install, token)
	}
}

// TestInstallationEventDuringAFreshReadReadsFreshAgain: an `added` event that lands while the read
// after an unsuspend reads with a token minted before the addition, answered with no installed
// repository, makes the next read mint again, and that read applies.
func TestInstallationEventDuringAFreshReadReadsFreshAgain(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "newrepo", Number: "2"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if acme.reads != 1 {
		t.Fatalf("UNKNOWN: a pull request no installation covers was read %d times in an hour, want 1 before the event", acme.reads)
	}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	acme.inside = func() {
		acme.add("newrepo")
		if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "newrepo")); err != nil {
			t.Error(err)
		}
	}
	passesFor(t, listener, reader, &now, 3*PassInterval)
	if !acme.fired || !acme.firedFresh {
		t.Fatalf("UNKNOWN: the added event was delivered %t, inside a fresh read %t; want it inside the fresh read", acme.fired, acme.firedFresh)
	}
	if record, _ := readRecord(t, bucket, p); acme.freshReads != 2 || record.Owed {
		t.Fatalf("within 3 passes of the unsuspend: fresh reads %d, owed %t; want 2 and the answer applied", acme.freshReads, record.Owed)
	}
}

// TestInstallationEventDuringAChunkReadKeepsEachNumbersEvent: an `added` event that lands during
// the read of a chunk, which reads fresh for one number alone, keeps the event for every number it
// covers, so the next read of the chunk mints again.
func TestInstallationEventDuringAChunkReadKeepsEachNumbersEvent(t *testing.T) {
	ctx := context.Background()
	one := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	two := PullRequest{Owner: "acme", Repo: "site", Number: "2"}
	listener, bucket, _ := newTestListener(staticSubscribers{one: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	listener.Subscribers = staticSubscribers{one: {"s1"}, two: {"s2"}}
	acme.inside = func() {
		acme.add("site")
		if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "site")); err != nil {
			t.Error(err)
		}
	}
	readsBefore := acme.reads
	passesFor(t, listener, reader, &now, time.Minute)
	if !acme.fired || !acme.firedFresh || acme.firedAt != readsBefore+1 {
		t.Fatalf("UNKNOWN: the added event was delivered %t, inside a fresh read %t, at read %d; want it inside the first read after the unsuspend, %d",
			acme.fired, acme.firedFresh, acme.firedAt, readsBefore+1)
	}
	if acme.freshReads != 2 {
		t.Fatalf("within a minute of the unsuspend the chunk of #1 and #2 read fresh %d times, want 2: the read after the added event mints again", acme.freshReads)
	}
}

// TestInstallationEventDuringATimedReadOwesAnotherRead: an unsuspend that lands while the timed read
// of a record waiting for an installation is in flight owes the record one more read, even when
// that read succeeds.
func TestInstallationEventDuringATimedReadOwesAnotherRead(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if acme.reads != 1 {
		t.Fatalf("UNKNOWN: a pull request no installation covers was read %d times in an hour, want 1 before the timed read", acme.reads)
	}
	acme.add("site")
	acme.visible = []string{"site"}
	acme.inside = func() {
		if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
			t.Error(err)
		}
	}
	passesFor(t, listener, reader, &now, 25*time.Hour)
	if !acme.fired {
		t.Fatal("UNKNOWN: no timed read came in 25 hours, so the unsuspend was never delivered inside one")
	}
	after := acme.reads - acme.firedAt
	if record, _ := readRecord(t, bucket, p); after != 1 || record.Owed {
		t.Fatalf("after an unsuspend inside the timed read, the record was read %d more times and is owed %t; want 1 read and the answer applied", after, record.Owed)
	}
}

// TestPushDuringAFreshReadCostsNoSecondMint: a push that owes the record a read while the read after
// an unsuspend is in flight is read again with the token that read minted.
func TestPushDuringAFreshReadCostsNoSecondMint(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	acme.add("site")
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	acme.inside = func() {
		if err := listener.Observe(ctx, "pull_request", synchronizeBody(p)); err != nil {
			t.Error(err)
		}
	}
	reads := acme.reads
	passesFor(t, listener, reader, &now, time.Minute)
	if !acme.fired || !acme.firedFresh {
		t.Fatalf("UNKNOWN: the push was delivered %t, inside a fresh read %t; want it inside the fresh read", acme.fired, acme.firedFresh)
	}
	if got := acme.reads - reads; got != 2 || acme.freshReads != 1 {
		t.Fatalf("within a minute of the unsuspend, with a push inside the fresh read: reads %d, fresh reads %d; want 2 and 1", got, acme.freshReads)
	}
	if record, _ := readRecord(t, bucket, p); record.Owed {
		t.Fatal("the push's read was never applied")
	}
}

// TestStaleFailureLeavesTheNewerReadAtTheNextPass: a read that GitHub fails after an installation
// event owed the record another read leaves that read to the next pass, not to the ladder.
func TestStaleFailureLeavesTheNewerReadAtTheNextPass(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{installed: []string{"site"}, visible: []string{"site"}}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	if err := listener.Observe(ctx, "pull_request", synchronizeBody(p)); err != nil {
		t.Fatal(err)
	}
	acme.err = errors.New("GitHub answered 502")
	acme.inside = func() {
		if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
			t.Error(err)
		}
	}
	reader.Pass(ctx)
	if !acme.fired {
		t.Fatal("UNKNOWN: the push's read never reached GitHub, so the unsuspend was never delivered inside it")
	}
	acme.err = nil
	before := acme.reads
	now = now.Add(PassInterval)
	reader.Pass(ctx)
	if got := acme.reads - before; got != 1 {
		t.Fatalf("the pass %s after a read GitHub failed while an installation event owed the record another read read %d times, want 1", PassInterval, got)
	}
}

// TestTopicSubscribedAfterItsRepositoryWasAddedListsWithATokenMintedAfterTheSubscription: a topic a
// session subscribes to after its repository was added to the installation, whose `added` event
// found no record to wake, is listed with a token minted after the subscription, so it resolves
// within a minute and does not wait a day on the token the process cached before the addition.
func TestTopicSubscribedAfterItsRepositoryWasAddedListsWithATokenMintedAfterTheSubscription(t *testing.T) {
	ctx := context.Background()
	subject := PullRequest{Owner: "acme", Repo: "newrepo", Number: "3", TopicOnly: true}
	listener, bucket, _ := newTestListener(staticSubscribers{})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{installed: []string{"site"}, visible: []string{"site"}}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	acme.add("newrepo")
	if err := listener.Observe(ctx, "installation_repositories", addedBody("acme", "newrepo")); err != nil {
		t.Fatal(err)
	}
	if _, found := readRecord(t, bucket, subject); found {
		t.Fatal("UNKNOWN: the added event wrote the topic's record before any session subscribed")
	}
	listener.Subscribers = namespaceSubscribers{subject: subject}
	passesFor(t, listener, reader, &now, time.Minute)
	record, found := readRecord(t, bucket, subject)
	if !found || acme.listings == 0 {
		t.Fatalf("UNKNOWN: a minute after the subscription the topic's record exists %t and the installation was listed %d times; want a record and a listing", found, acme.listings)
	}
	if !record.Resolved || acme.freshListings != 1 {
		t.Fatalf("a minute after a subscription to a topic whose repository was added before it: resolved %t, listings %d, with a token minted after the subscription %d; want resolved by 1 such listing",
			record.Resolved, acme.listings, acme.freshListings)
	}
}

// TestFirstScanDuringAWaitingReadOwesAnotherRead: a listener's first scan that ends the wait of a
// record holding a standing conflict while the record's timed read is in flight owes the record one
// more read, so that read's answer cannot put the record back to waiting for a day.
func TestFirstScanDuringAWaitingReadOwesAnotherRead(t *testing.T) {
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(bucket, p, false, func(r *Record) error {
		r.Standing = &Event{Head: "head", Base: "main", ConfirmedAt: ms(now)}
		r.AwaitsEvent, r.NextReadAt = AwaitsInstallation, ms(now.Add(waitBound))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	acme.inside = func() {
		listener.scanned = nil
		if err := listener.Scan(); err != nil {
			t.Error(err)
		}
	}
	passesFor(t, listener, reader, &now, waitBound+time.Minute)
	if !acme.fired || acme.firedAt != 1 {
		t.Fatalf("UNKNOWN: the first scan ran inside a read %t, at read %d; want it inside the timed read, read 1", acme.fired, acme.firedAt)
	}
	if after := acme.reads - acme.firedAt; after != 1 {
		t.Fatalf("in the minute after a first scan inside the timed read the record was read %d times, want 1", after)
	}
}

// TestReadAppliesAfterAnEarlierReleaseRewritesItsClaim: a listener of the release before the
// installation sequences rewrites the record while its read is in flight, dropping the fields it does
// not know, the claim's install_seq among them; the read's answer still applies.
func TestReadAppliesAfterAnEarlierReleaseRewritesItsClaim(t *testing.T) {
	ctx := context.Background()
	p := PullRequest{Owner: "acme", Repo: "site", Number: "1"}
	listener, bucket, _ := newTestListener(staticSubscribers{p: {"s1"}})
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	acme := &acmeInstallation{}
	reader := catalogReader(bucket, acme, listener.Now, acme)
	passesFor(t, listener, reader, &now, time.Hour)
	acme.add("site")
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	var claimSeq any
	acme.inside = func() {
		value, revision, err := bucket.Get(Key(p))
		if err != nil {
			t.Error(err)
			return
		}
		var fields map[string]any
		if err := json.Unmarshal(value, &fields); err != nil {
			t.Error(err)
			return
		}
		delete(fields, "install_seq")
		delete(fields, "token_seq")
		if claim, ok := fields["claim"].(map[string]any); ok {
			claimSeq = claim["install_seq"]
			delete(claim, "install_seq")
		}
		rewritten, err := json.Marshal(fields)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := bucket.Update(Key(p), rewritten, revision); err != nil {
			t.Error(err)
		}
	}
	reader.Pass(ctx)
	if !acme.fired || claimSeq == nil {
		t.Fatalf("UNKNOWN: the rewrite ran inside the read %t, and removed a claim install_seq of %v; want both", acme.fired, claimSeq)
	}
	if record, _ := readRecord(t, bucket, p); record.Owed || record.Claim != nil {
		t.Fatalf("after a rewrite inside the read the record is owed %t with claim %+v; want the answer applied", record.Owed, record.Claim)
	}
}
