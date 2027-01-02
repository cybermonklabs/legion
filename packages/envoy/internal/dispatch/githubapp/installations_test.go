package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type installationLookupWait struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *installationLookupWait) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestConcurrentAppInstallationLookupsShareOneHTTPReceiveAcrossPacing(t *testing.T) {
	t.Parallel()
	var received, permits atomic.Int32
	firstReceived := make(chan struct{})
	release := make(chan struct{})
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/installation" {
			githubtest.Unexpected(t, w, r)
			return
		}
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer || strings.Count(token, ".") != 2 {
			t.Error("installation lookup did not use the App JWT")
		}
		if received.Add(1) == 1 {
			close(firstReceived)
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		http.NotFound(w, r)
	}})
	client := pageTestClient(t, base)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	paced := WithRESTInstallationPermit(t.Context(), func(context.Context, int64) error {
		permits.Add(1)
		return errors.New("the installation permit must not be used by the App lookup")
	})
	answers := make(chan error, 2)
	lookup := func(ctx context.Context) {
		_, err := client.installationID(ctx, "acme", "widgets")
		answers <- err
	}
	go lookup(paced)
	testwait.Receive(t, "the first installation GET to reach the receiver", firstReceived)
	waiting := &installationLookupWait{Context: t.Context(), waiting: make(chan struct{})}
	go lookup(waiting)
	testwait.Receive(t, "the second caller to wait on its lookup", waiting.waiting)
	unblock()
	for range 2 {
		if err := testwait.Receive(t, "the installation lookup's answer", answers); !errors.Is(err, ErrNoInstallation) {
			t.Errorf("installation lookup returned %v, want ErrNoInstallation", err)
		}
	}
	if count := received.Load(); count != 1 {
		t.Errorf("the receiver got %d App installation GETs, want 1", count)
	}
	if count := permits.Load(); count != 0 {
		t.Errorf("the App installation GET asked for %d installation permits, want 0", count)
	}
}

func TestMissingInstallationObservationIsScopedToOnePass(t *testing.T) {
	t.Parallel()
	var lookups atomic.Int32
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/installation" {
			githubtest.Unexpected(t, w, r)
			return
		}
		lookups.Add(1)
		http.NotFound(w, r)
	}})
	client := pageTestClient(t, base)
	first := client.TrackMissingInstallations(t.Context())
	if installed, err := client.Installed(first, "acme", "widgets"); installed || err != nil {
		t.Fatalf("installation lookup returned %t, %v", installed, err)
	}
	if !client.SawMissingInstallation(first, "ACME/Widgets") || client.SawMissingInstallation(first, "acme/other") {
		t.Fatal("the first pass must observe only the checked repository")
	}
	second := client.TrackMissingInstallations(t.Context())
	if client.SawMissingInstallation(second, "acme/widgets") {
		t.Fatal("the next pass inherited the first pass's 404")
	}
	if _, err := client.RepositoryToken(second, "acme", "widgets"); !errors.Is(err, ErrNoInstallation) {
		t.Fatalf("token lookup returned %v, want a missing installation", err)
	}
	if !client.SawMissingInstallation(second, "acme/widgets") || lookups.Load() != 2 {
		t.Fatalf("the next pass did not make and observe its own lookup, got %d total", lookups.Load())
	}
}

func TestAnInstallationRepositoryLookupDoesNotInheritAnotherCallersRefusedPermit(t *testing.T) {
	t.Parallel()
	client := installationListing(t, 1)
	if _, err := client.Token(t.Context(), 7); err != nil {
		t.Fatalf("warm the installation token: %v", err)
	}
	spent := errors.New("installation permit refused")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	paced := WithRESTInstallationPermit(t.Context(), func(ctx context.Context, installation int64) error {
		if installation != 7 {
			t.Errorf("permit installation = %d, want 7", installation)
		}
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return spent
	})
	refused := make(chan error, 1)
	go func() {
		_, err := client.ListInstallationRepositoriesByID(paced, 7)
		refused <- err
	}()
	testwait.Receive(t, "the paced caller to ask for its permit", entered)
	waiting := &installationLookupWait{Context: t.Context(), waiting: make(chan struct{})}
	answer := make(chan error, 1)
	go func() {
		names, err := client.ListInstallationRepositoriesByID(waiting, 7)
		if err == nil && (len(names) != 1 || names[0] != "acme/repo-001") {
			err = fmt.Errorf("installation repository lookup returned %v, want [acme/repo-001]", names)
		}
		answer <- err
	}()
	testwait.Receive(t, "the ordinary caller to wait on its lookup", waiting.waiting)
	unblock()
	if err := testwait.Receive(t, "the paced caller's answer", refused); !errors.Is(err, spent) {
		t.Errorf("the paced caller returned %v, want its own refusal", err)
	}
	if err := testwait.Receive(t, "the ordinary caller's answer", answer); err != nil {
		t.Fatal(err)
	}
}

func TestTwoThousandAndOneInstallationsListWhole(t *testing.T) {
	c := installationListing(t, 2001)
	listed, err := c.ListInstallations(t.Context())
	if err != nil || len(listed) != 2001 || listed[2000].ID != 2001 {
		t.Fatalf("listed %d installations: %v; want all 2001 in order", len(listed), err)
	}
}

func TestAnInstallationWithTwoThousandAndOneRepositoriesListsWhole(t *testing.T) {
	c := installationListing(t, 2001)
	listed, err := c.ListInstallationRepositoriesByID(t.Context(), 7)
	if err != nil || len(listed) != 2001 || listed[2000] != "acme/repo-2001" {
		t.Fatalf("listed %d repositories: %v; want all 2001 in order", len(listed), err)
	}
}

func TestAListingPastOneHundredThousandEntriesFailsWithANamedError(t *testing.T) {
	for _, kind := range []string{"installations", "repositories"} {
		t.Run(kind, func(t *testing.T) {
			c := installationListing(t, 100001)
			var err error
			if kind == "installations" {
				_, err = c.ListInstallations(t.Context())
			} else {
				_, err = c.ListInstallationRepositoriesByID(t.Context(), 7)
			}
			if !errors.Is(err, ErrInstallationListingTooLarge) {
				t.Fatalf("past 100,000 %s: %v, want ErrInstallationListingTooLarge", kind, err)
			}
		})
	}
}

func shortInstallationPages(t *testing.T, maxPages int, page func(n int) (entries int, next bool)) (*Client, *atomic.Int32) {
	t.Helper()
	var pages atomic.Int32
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/7":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"metadata":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"test-installation-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/app/installations", "/installation/repositories":
			n := int(pages.Add(1))
			if n > maxPages {
				githubtest.Unexpected(t, w, r)
				return
			}
			entries, next := page(n)
			if next {
				githubtest.LinkNextPage(w, r, n+1)
			}
			entry, open, end := `{"id":7,"account":{"login":"acme"}}`, "[", "]"
			if r.URL.Path == "/installation/repositories" {
				entry, open, end = `{"full_name":"acme/widgets"}`, `{"repositories":[`, "]}"
			}
			_, _ = fmt.Fprint(w, open+strings.TrimSuffix(strings.Repeat(entry+",", entries), ",")+end)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return pageTestClient(t, base), &pages
}

func installationListings(ctx context.Context) []struct {
	name string
	list func(*Client) (int, error)
} {
	return []struct {
		name string
		list func(*Client) (int, error)
	}{
		{"ListInstallations", func(c *Client) (int, error) {
			listed, err := c.ListInstallations(ctx)
			return len(listed), err
		}},
		{"ReadInstallations", func(c *Client) (int, error) {
			listed, err := c.ReadInstallations(ctx)
			return len(listed), err
		}},
		{"ListInstallationRepositoriesByID", func(c *Client) (int, error) {
			listed, err := c.ListInstallationRepositoriesByID(ctx, 7)
			return len(listed), err
		}},
	}
}

func TestAnInstallationListingEndsAtAnEmptyPage(t *testing.T) {
	for _, listing := range installationListings(t.Context()) {
		t.Run(listing.name, func(t *testing.T) {
			c, pages := shortInstallationPages(t, 2, func(n int) (int, bool) { return 2 - n, true })
			if listed, err := listing.list(c); err != nil || listed != 1 || pages.Load() != 2 {
				t.Fatalf("listed %d entries after %d pages: %v; want 1 entry from 2 pages", listed, pages.Load(), err)
			}
		})
	}
}

func TestAnInstallationListingOfShortPagesFailsAtItsPageCap(t *testing.T) {
	const pageCap = maxInstallationEntries/100 + 1
	for _, listing := range installationListings(t.Context()) {
		t.Run(listing.name, func(t *testing.T) {
			c, pages := shortInstallationPages(t, pageCap, func(int) (int, bool) { return 1, true })
			if _, err := listing.list(c); !errors.Is(err, ErrInstallationListingTooLarge) || pages.Load() != pageCap {
				t.Fatalf("the listing ended with %v after %d pages; want ErrInstallationListingTooLarge after %d", err, pages.Load(), pageCap)
			}
		})
	}
}

func TestASuspendedInstallationIsNotLive(t *testing.T) {
	active := githubtest.ReadFixture(t, "installations-active.json")
	suspended := githubtest.ReadFixture(t, "installations-suspended.json")
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			_, _ = fmt.Fprintf(w, "[%s,%s]", active, suspended)
		case "/repos/acme/widgets/installation":
			_, _ = w.Write(suspended)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	c := pageTestClient(t, base)
	listed, err := c.ListInstallations(t.Context())
	if err != nil || len(listed) != 2 || !listed[0].Live() || listed[1].Live() || listed[1].SuspendedAt.IsZero() {
		t.Fatalf("listed %+v, %v; want one live and one suspended installation", listed, err)
	}
	if _, err := c.Installation(t.Context(), "acme", "widgets"); !errors.Is(err, ErrInstallationSuspended) {
		t.Errorf("Installation: %v, want ErrInstallationSuspended", err)
	}
	if installed, err := c.Installed(t.Context(), "acme", "widgets"); installed || !errors.Is(err, ErrInstallationSuspended) {
		t.Errorf("Installed: %t, %v; want false and ErrInstallationSuspended", installed, err)
	}
}

func installationListing(t *testing.T, total int) *Client {
	t.Helper()
	var active, repository string
	capTest := total > maxInstallationEntries
	if !capTest {
		active = bytesWithoutNewline(githubtest.ReadFixture(t, "installations-active.json"))
		repository = bytesWithoutNewline(githubtest.ReadFixture(t, "installations-repository.json"))
	}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/7":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"metadata":"read"}}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"test-installation-token","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/app/installations", "/installation/repositories":
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			page = max(1, page)
			const size = 100
			start, end := (page-1)*size+1, min(page*size, total)
			if end < total {
				githubtest.LinkNextPage(w, r, page+1)
			}
			entries := make([]json.RawMessage, 0, max(0, end-start+1))
			isRepo := r.URL.Path == "/installation/repositories"
			var minimal json.RawMessage
			if capTest {
				minimal = json.RawMessage(`{"id":1}`)
				if isRepo {
					minimal = json.RawMessage(`{"full_name":"acme/repo-001"}`)
				}
			}
			for id := start; id <= end; id++ {
				if capTest {
					entries = append(entries, minimal)
				} else if isRepo {
					entries = append(entries, json.RawMessage(strings.Replace(repository, `"full_name":"acme/repo-001"`, fmt.Sprintf(`"full_name":"acme/repo-%03d"`, id), 1)))
				} else {
					entries = append(entries, json.RawMessage(strings.Replace(active, `"id":1`, fmt.Sprintf(`"id":%d`, id), 1)))
				}
			}
			if isRepo {
				_, _ = fmt.Fprintf(w, `{"total_count":%d,"repositories":`, total)
			}
			if err := json.NewEncoder(w).Encode(entries); err != nil {
				t.Errorf("encode installation page: %v", err)
			}
			if isRepo {
				_, _ = fmt.Fprint(w, "}")
			}
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return pageTestClient(t, base)
}

func bytesWithoutNewline(body []byte) string { return strings.TrimSpace(string(body)) }
