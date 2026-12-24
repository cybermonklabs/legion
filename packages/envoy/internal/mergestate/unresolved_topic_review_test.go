package mergestate

import (
	"context"
	"errors"
	"fmt"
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

type lastingGitHub struct {
	reads int
	err   error
	first func()
}

func (g *lastingGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.reads++
	if g.first != nil {
		first := g.first
		g.first = nil
		first()
	}
	if g.err != nil {
		return nil, g.err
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
	if err := listener.Observe(ctx, "installation_repositories", addedBody("not-acme", "tool")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if catalog.installationLists != 1 || len(catalog.installationsRead) != 1 {
		t.Fatalf("before acme's installation event the topic was listed %d times and its repositories %d times, want 1 and 1", catalog.installationLists, len(catalog.installationsRead))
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

// TestReviewUnresolvedTopicIsNotListedOnATimer: no clock lists a topic no installation covers
// again.
func TestReviewUnresolvedTopicIsNotListedOnATimer(t *testing.T) {
	subject := PullRequest{Owner: "elsewhere", Repo: "tool", Number: "1", TopicOnly: true}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers = namespaceSubscribers{subject: subject}
	now := time.Unix(100, 0)
	listener.Now = func() time.Time { return now }
	catalog := &mergeCatalog{}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	passesFor(t, listener, reader, &now, 6*time.Hour)
	if catalog.installationLists != 1 {
		t.Fatalf("listed the installations %d times in 6 hours for a topic no installation covers, want 1", catalog.installationLists)
	}
	if record, _ := readRecord(t, bucket, subject); record.Resolved {
		t.Fatal("a topic no installation covers was marked resolved")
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
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: &namespaceGitHub{}, Now: listener.Now,
		NewResolver: func() RepositoryResolver { return NewRepositoryResolver(catalog) }}
	reader.Pass(context.Background())
	record, _ := readRecord(t, bucket, subject)
	if record.Due(now.Add(LadderWait-time.Second)) || !record.Due(now.Add(LadderWait)) {
		t.Fatalf("a failed listing is retried at %d, want %s after %s", record.NextReadAt, LadderWait, now)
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
	catalog := &mergeCatalog{repositoriesErr: errSuspended}
	reader := catalogReader(bucket, &namespaceGitHub{}, listener.Now, catalog)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if len(catalog.installationsRead) != 1 {
		t.Fatalf("the first discovery read the installation's repositories %d times, want 1", len(catalog.installationsRead))
	}
	now = now.Add(LadderWait)
	reader.Pass(ctx)
	passesFor(t, listener, reader, &now, 3*time.Hour)
	if len(catalog.installationsRead) != 1 {
		t.Fatalf("read a suspended installation's repositories %d times in 3 hours, want 1", len(catalog.installationsRead))
	}
	catalog.repositoriesErr, catalog.repositories = nil, []string{"acme/tool"}
	if err := listener.Observe(ctx, "installation", installationBody("unsuspend", "acme")); err != nil {
		t.Fatal(err)
	}
	reader.Pass(ctx)
	if len(catalog.installationsRead) != 2 {
		t.Fatalf("the pass after the unsuspend read the installation's repositories %d times in all, want 2", len(catalog.installationsRead))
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
