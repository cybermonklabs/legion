//go:build testhooks

package delivery

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// countedNamesClock is a heldNamesClock that also counts the names writes that began.
type countedNamesClock struct {
	heldNamesClock
	began atomic.Int32
}

func (c *countedNamesClock) databaseNow(ctx context.Context, pool *store.Pool) (time.Time, error) {
	c.began.Add(1)
	return c.heldNamesClock.databaseNow(ctx, pool)
}

func newCountedNamesClock(t *testing.T) (*countedNamesClock, func()) {
	t.Helper()
	clock := &countedNamesClock{heldNamesClock: heldNamesClock{entered: make(chan struct{}), release: make(chan struct{})}}
	release := sync.OnceFunc(func() { close(clock.release) })
	t.Cleanup(release)
	return clock, release
}

// A results read stores what its reads of GitHub named only once it has made every decision it asks
// GitHub for (DeferRepositoryNames), so the time the writes take moves none of its requests: here a
// read that tries one name, then another, as currentName does when the first answers another id.
func TestAResultsReadStoresWhatGitHubNamedOnlyOnceItEnds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, alias = "acme/old", "acme/alias"
	other := githubapp.RepositoryAnswer{ID: 8, DefaultBranch: "trunk", FullName: "acme/old"}
	renamed := githubapp.RepositoryAnswer{ID: 7, DefaultBranch: "main", FullName: "acme/new"}
	fake := newFakeGitHub(t)
	var mu sync.Mutex
	var sent []string
	for name, answer := range map[string]githubapp.RepositoryAnswer{repo: other, alias: renamed} {
		fake.handle("GET /repos/"+name, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			sent = append(sent, r.Method+" "+r.URL.Path)
			mu.Unlock()
			mustEncode(t, w, answer)
		})
	}
	client := fake.newTestClient()
	branches, write := &Branches{}, &BranchWrite{Pool: pool, Broker: events.NewBroker()}
	clock, release := newCountedNamesClock(t)
	readCtx, storeNames := DeferRepositoryNames(withFactsClock(ctx, clock))
	read := make(chan []RepositoryFacts, 1)
	go func() {
		var found []RepositoryFacts
		for _, name := range []string{repo, alias} {
			_, _, facts := branches.FreshRepositoryFacts(readCtx, client, write, nil, name, time.Now())
			found = append(found, facts)
			if facts.ID == renamed.ID {
				break
			}
		}
		read <- found
	}()
	var found []RepositoryFacts
	select {
	case <-clock.entered:
		release()
		<-read
		t.Fatalf("a names write began while the results read was still asking GitHub; want none before the read ends")
	case found = <-read:
	}
	if len(found) != 2 || found[0].ID != other.ID || found[1].ID != renamed.ID {
		t.Fatalf("the results read found %+v; want id %d at %s, then id %d at %s", found, other.ID, repo, renamed.ID, alias)
	}
	mu.Lock()
	requests := slices.Clone(sent)
	mu.Unlock()
	if want := []string{"GET /repos/" + repo, "GET /repos/" + alias}; !slices.Equal(requests, want) {
		t.Errorf("the results read sent GitHub:\n\t%s\nwant:\n\t%s", strings.Join(requests, "\n\t"), strings.Join(want, "\n\t"))
	}
	for _, name := range []string{repo, alias} {
		requireNoNames(t, "before the results read ended", requireFactsRow(t, ctx, pool, "before the results read ended", name))
	}
	release()
	storeNames(readCtx)
	if began := clock.began.Load(); began != 2 {
		t.Errorf("once the results read ended, %d names writes began; want 2, one for each read", began)
	}
	requireNamed(t, "once the results read ended", requireFactsRow(t, ctx, pool, "once the results read ended", repo), other)
	requireNamed(t, "once the results read ended", requireFactsRow(t, ctx, pool, "once the results read ended", alias), renamed)
}

// A pass that ends while it stores what its reads named starts no further names write, so a database
// that does not answer holds it for one time limit at most.
func TestAPassThatEndsStartsNoFurtherNamesWrite(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	answers := []githubapp.RepositoryAnswer{
		{ID: 21, DefaultBranch: "main", FullName: "acme/first"},
		{ID: 22, DefaultBranch: "trunk", FullName: "acme/second"},
	}
	var named []pendingNames
	for _, answer := range answers {
		readAt := time.Now()
		if err := recordRepositoryBranch(ctx, pool, events.NewBroker(), answer.FullName, answer.DefaultBranch, readAt); err != nil {
			t.Fatalf("setup: store the branch of %s: %v", answer.FullName, err)
		}
		named = append(named, pendingNames{pool: pool, repo: answer.FullName, answer: answer, readAt: readAt})
	}
	clock, _ := newCountedNamesClock(t)
	pass, end := context.WithCancel(withFactsClock(ctx, clock))
	defer end()
	stored := make(chan struct{})
	go func() {
		storeRepositoryNames(pass, named...)
		close(stored)
	}()
	select {
	case <-clock.entered:
	case <-stored:
		t.Fatalf("setup: the names writes ended without reading the database's time")
	}
	end()
	<-stored
	if began := clock.began.Load(); began != 1 {
		t.Errorf("after the pass ended during its first names write, %d names writes had begun; want 1", began)
	}
	for _, answer := range answers {
		requireNoNames(t, "after the pass ended", requireFactsRow(t, ctx, pool, "after the pass ended", answer.FullName))
	}
}

// A pass whose reads of GitHub ran out of time still stores what the reads that ended named, under
// the pass's own context.
func TestNamesOfAPassWhoseReadsRanOutAreStillStored(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	first := githubapp.RepositoryAnswer{ID: 31, DefaultBranch: "main", FullName: "acme/first"}
	const second = "acme/second"
	reads, expire := context.WithCancel(ctx)
	defer expire()
	fake := newFakeGitHub(t)
	for index, name := range []string{first.FullName, second} {
		key := strings.ToUpper(strings.TrimPrefix(name, "acme/"))
		seedProjectRepository(t, ctx, pool, key, key, name)
		// Each repository waits on a retry that is due, the first the earlier, so the pass reads them
		// in this order.
		retryAt := time.Now().Add(-time.Duration(2-index) * time.Minute)
		if _, err := pool.Exec(ctx, `insert into repository_default_branch_read_retries (repo, retry_at, write_failed)
			values (lower($1), $2, false)`, name, retryAt); err != nil {
			t.Fatalf("setup: seed the wait of %s: %v", name, err)
		}
	}
	fake.handle("GET /repos/"+first.FullName, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, first)
	})
	fake.handle("GET /repos/"+second, func(w http.ResponseWriter, r *http.Request) {
		expire()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	_ = refreshRepositoryBranchesIn(ctx, reads, pool, events.NewBroker(), fake.newTestClient(), "")
	if reads.Err() == nil {
		t.Fatalf("setup: the pass's reads did not run out")
	}
	requireNamed(t, "after the pass", requireFactsRow(t, ctx, pool, "after the pass", first.FullName), first)
}
