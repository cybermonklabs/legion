package githubapp

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// pagedGitHub is main's link fake (linkGitHub) with repository reads of acme/widgets and
// acme/gadgets beside its annotation listing, and a second annotation page that can refuse.
type pagedGitHub struct {
	*linkGitHub
	refuseSecondPage bool
}

const (
	pagedRepository = `{"id":42,"name":"widgets","full_name":"acme/widgets","owner":{"login":"acme"},"default_branch":"main","fork":false,"private":true}`
	pagedGadgets    = `{"id":43,"name":"gadgets","full_name":"acme/gadgets","owner":{"login":"acme"},"default_branch":"main","fork":false,"private":true}`
)

// newPagedGitHub is a client of a fresh paged fake whose conditional cache is reads.
func newPagedGitHub(t *testing.T, reads *ConditionalReads) (*Client, *pagedGitHub) {
	t.Helper()
	f := &pagedGitHub{linkGitHub: &linkGitHub{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read","checks":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_paged_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read","checks":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/acme/widgets", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.answer(w, r, "repository", pagedRepository, "")
	})
	mux.HandleFunc("GET /repos/acme/gadgets", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.answer(w, r, "gadgets", pagedGadgets, "")
	})
	mux.HandleFunc("GET /repos/acme/widgets/check-runs/7/annotations", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		refuse := f.refuseSecondPage && r.URL.Query().Get("page") == "2"
		if refuse {
			f.seen = append(f.seen, linkRequest{page: "annotations page 2", ifNoneMatch: r.Header.Get("If-None-Match"), status: http.StatusForbidden})
		}
		f.mu.Unlock()
		if refuse {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		f.numbered(w, r, "check-runs/7/annotations")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	// No Date header: the server's clock would change a 304's headers when a second passes, and a
	// changed 304 replaces the entry by its own path, hiding whether the map's answer returned.
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil
		mux.ServeHTTP(w, r)
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, WithConditionalReads(reads))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, f
}

// pagedRun is what one cache did in a schedule: the requests GitHub saw in each step, the
// listings' items or errors, the least-recently-used cache's bytes after each step, and the map's
// entries at the end.
type pagedRun struct {
	steps    [][]linkRequest
	listings []string
	// base is the cache's bytes after the token, before the first step; held is its bytes after
	// each step.
	base    int64
	held    []int64
	entries int
}

// pagedStep is one step of a paged schedule: list the annotations (one full page, no next link)
// or read a repository.
type pagedStep string

const (
	listAnnotations pagedStep = "list"
	readWidgets     pagedStep = "widgets"
	readGadgets     pagedStep = "gadgets"
)

// runPaged runs steps on a cache of limit bytes with the map on or off; grow adds an annotation,
// onto a second page, before the last step.
func runPaged(t *testing.T, limit int64, keepRepositories, grow, refuse bool, steps ...pagedStep) pagedRun {
	t.Helper()
	reads := newConditionalReads(limit)
	if keepRepositories {
		reads.repositories = newRepositoryStore()
	}
	client, github := newPagedGitHub(t, reads)
	github.refuseSecondPage = refuse
	github.addAnnotations(100)
	token := linkToken(t, client)
	github.take()
	var run pagedRun
	reads.mu.Lock()
	run.base = reads.kept.Held()
	reads.mu.Unlock()
	for i, step := range steps {
		if grow && i == len(steps)-1 {
			github.addAnnotations(1)
		}
		switch step {
		case listAnnotations:
			items, err := linkAnnotations(t.Context(), client, token)
			first, last := "", ""
			if len(items) > 0 {
				first, last = items[0], items[len(items)-1]
			}
			run.listings = append(run.listings, fmt.Sprintf("%d items, first %q, last %q, error %v", len(items), first, last, err))
		default:
			if _, err := client.Repository(t.Context(), token, "acme", string(step)); err != nil {
				t.Fatalf("read acme/%s: %v", step, err)
			}
		}
		run.steps = append(run.steps, github.take())
		reads.mu.Lock()
		run.held = append(run.held, reads.kept.Held())
		reads.mu.Unlock()
	}
	if reads.repositories != nil {
		reads.mu.Lock()
		run.entries = reads.repositories.Len()
		reads.mu.Unlock()
	}
	return run
}

// wire is a step's requests as GitHub saw them: the page, whether it carried If-None-Match, and the
// status.
func wire(step []linkRequest) []string {
	var out []string
	for _, request := range step {
		out = append(out, fmt.Sprintf("%s validator=%t status=%d", request.page, request.ifNoneMatch != "", request.status))
	}
	return out
}

// comparePaged holds the cache with the map to main's cache step by step: the requests GitHub saw,
// except at the steps in flipped, where the map's validator may answer a 304 for main's 200; the
// cache's bytes after every step; and the listings.
func comparePaged(t *testing.T, head, main pagedRun, flipped ...int) {
	t.Helper()
	for step := range max(len(head.steps), len(main.steps)) {
		var got, want []string
		if step < len(head.steps) {
			got = wire(head.steps[step])
		}
		if step < len(main.steps) {
			want = wire(main.steps[step])
		}
		if !slices.Contains(flipped, step) && !slices.Equal(got, want) {
			t.Errorf("step %d: GitHub saw %q from the cache with the map, %q from main's cache of the same bound", step+1, got, want)
		}
	}
	if !slices.Equal(head.held, main.held) {
		t.Errorf("the least-recently-used cache held %v bytes after each step with the map, %v in main's: its residency is not main's", head.held, main.held)
	}
	if !slices.Equal(head.listings, main.listings) {
		t.Errorf("the listings returned %q with the map, %q with main's cache", head.listings, main.listings)
	}
}

// pagedSeconds are the second annotation pages each schedule runs against.
var pagedSeconds = []struct {
	name         string
	grow, refuse bool
	// items is what main's last listing returns: a fresh first page ends it unless GitHub links
	// a second.
	items int
}{
	{name: "empty second page", items: 100},
	{name: "second page gained an annotation", grow: true, items: 101},
	{name: "second page refused", refuse: true, items: 100},
}

// mainListed checks main's last listing on its own, so that the comparison with main cannot pass
// on a run that listed nothing.
func mainListed(t *testing.T, main pagedRun, items int) {
	t.Helper()
	last := main.listings[len(main.listings)-1]
	if !strings.HasPrefix(last, fmt.Sprintf("%d items,", items)) || !strings.HasSuffix(last, "error <nil>") {
		t.Fatalf("main's last listing returned %s, want %d items and no error", last, items)
	}
	if len(main.steps[len(main.steps)-1]) == 0 {
		t.Fatalf("main's last listing sent no request")
	}
}

// TestARepositoryAnswerEvictsTheListingMainsEvicts pairs a cache with the repository map against
// main's cache of the same bound through the real page walker: a full last page with no next link
// that was a 304 replay makes the walker ask for the next page (pages.go), so a listing that one
// cache still holds and the other evicted would send another request. The repository answer takes
// its place in the least-recently-used cache as in main, so both caches evict the listing and send
// the same requests, whatever the second page holds.
func TestARepositoryAnswerEvictsTheListingMainsEvicts(t *testing.T) {
	t.Parallel()
	steps := []pagedStep{listAnnotations, readWidgets, listAnnotations}
	// The bound holds the listing or the repository answer, not both: the repository read evicts
	// the listing in main's cache.
	sized := runPaged(t, 1<<30, false, false, false, steps...)
	listing, repository := sized.held[0]-sized.base, sized.held[1]-sized.held[0]
	if listing <= 0 || repository <= 0 {
		t.Fatalf("the cache grew by %d bytes for the listing and %d for the repository answer, want both", listing, repository)
	}
	limit := max(listing, repository) + min(listing, repository)/2

	for _, second := range pagedSeconds {
		t.Run(second.name, func(t *testing.T) {
			t.Parallel()
			head := runPaged(t, limit, true, second.grow, second.refuse, steps...)
			main := runPaged(t, limit, false, second.grow, second.refuse, steps...)
			mainListed(t, main, second.items)
			if head.entries != 1 {
				t.Errorf("the repository map holds %d entries after the repository read, want 1: the read was not in the map", head.entries)
			}
			comparePaged(t, head, main)
		})
	}
}

// TestARepositoryAnswerTheMapKeptReturnsToTheCacheAsMainsDoes is the map's own answer: the cache
// evicted acme/widgets, the map answers its reread with a validator (a 304 here, a 200 to no
// validator in main's), and the cache takes the answer back as main's takes that 200, so it evicts
// the listing main evicts and the listing sends main's requests, whatever the second page holds.
func TestARepositoryAnswerTheMapKeptReturnsToTheCacheAsMainsDoes(t *testing.T) {
	t.Parallel()
	steps := []pagedStep{readWidgets, listAnnotations, readGadgets, readWidgets, listAnnotations}
	const reread, relist = 3, 4
	sized := runPaged(t, 1<<30, false, false, false, steps...)
	widgets, listing, gadgets := sized.held[0]-sized.base, sized.held[1]-sized.held[0], sized.held[2]-sized.held[1]
	if widgets <= 0 || listing <= 0 || gadgets <= 0 {
		t.Fatalf("the cache grew by %d, %d and %d bytes for acme/widgets, the listing and acme/gadgets, want each", widgets, listing, gadgets)
	}
	// acme/gadgets evicts acme/widgets (the oldest) and keeps the listing; acme/widgets' reread
	// then evicts the listing in main's cache.
	limit := listing + gadgets + widgets/2

	for _, second := range pagedSeconds {
		t.Run(second.name, func(t *testing.T) {
			t.Parallel()
			head := runPaged(t, limit, true, second.grow, second.refuse, steps...)
			main := runPaged(t, limit, false, second.grow, second.refuse, steps...)
			if got, want := wire(head.steps[reread]), []string{"repository validator=true status=304"}; !slices.Equal(got, want) {
				t.Fatalf("the reread of acme/widgets: GitHub saw %q from the cache with the map, want %q: the map did not answer it", got, want)
			}
			if got, want := wire(main.steps[reread]), []string{"repository validator=false status=200"}; !slices.Equal(got, want) {
				t.Fatalf("the reread of acme/widgets: GitHub saw %q from main's cache, want %q: main's cache still held it", got, want)
			}
			mainListed(t, main, second.items)
			for _, request := range main.steps[relist] {
				if request.ifNoneMatch != "" {
					t.Fatalf("main's cache sent %q for the listing after the reread, want no If-None-Match: it still held the listing", wire(main.steps[relist]))
				}
			}
			if head.entries != 2 {
				t.Errorf("the repository map holds %d entries, want 2", head.entries)
			}
			comparePaged(t, head, main, reread)
		})
	}
}
