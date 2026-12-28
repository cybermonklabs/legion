package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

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

// TestAWarmInstallationServesEverySpellingOfItsRepository: GitHub matches owner and repository
// names without letter case, and merge state reads a pull request under its owner and repository in
// lower case while other reads keep GitHub's spelling. So the installation that a token for one
// spelling looked up serves a token for the other with no installation lookup, both ways; and a mint
// GitHub refuses under one spelling forgets the installation for every spelling, so the next token
// for the other spelling looks it up again.
func TestAWarmInstallationServesEverySpellingOfItsRepository(t *testing.T) {
	t.Parallel()
	gitHubs, lower := [2]string{"CyberMonkLabs", "Legion"}, [2]string{"cybermonklabs", "legion"}
	for _, order := range [][2][2]string{{gitHubs, lower}, {lower, gitHubs}} {
		warm, other := order[0], order[1]
		t.Run(warm[0]+"/"+warm[1]+" first", func(t *testing.T) {
			t.Parallel()
			var lookups, mintStatus atomic.Int32
			mintStatus.Store(http.StatusCreated)
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.EqualFold(r.URL.Path, "/repos/cybermonklabs/legion/installation"):
					lookups.Add(1)
					_, _ = fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read"}}`)
				case r.Method == http.MethodGet && r.URL.Path == "/app/installations/7":
					_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"contents":"read","metadata":"read"}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
					status := int(mintStatus.Load())
					w.WriteHeader(status)
					if status == http.StatusCreated {
						_, _ = fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
					}
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			client := pageTestClient(t, base)
			ctx := t.Context()
			if _, err := client.RepositoryToken(ctx, warm[0], warm[1]); err != nil {
				t.Fatalf("UNKNOWN: the token for %s/%s: %v", warm[0], warm[1], err)
			}
			warmed := lookups.Load()
			if _, err := client.RepositoryToken(ctx, other[0], other[1]); err != nil {
				t.Fatalf("the token for %s/%s: %v", other[0], other[1], err)
			}
			if sent := lookups.Load() - warmed; warmed != 1 || sent != 0 {
				t.Fatalf("after the token for %s/%s sent %d installation lookups, the token for %s/%s sent %d; want 1 and then 0: one repository, one cached installation",
					warm[0], warm[1], warmed, other[0], other[1], sent)
			}
			client.mu.Lock()
			aged := client.tokens[7]
			aged.expires = client.now()
			client.tokens[7] = aged
			client.mu.Unlock()
			mintStatus.Store(http.StatusNotFound)
			if _, err := client.RepositoryToken(ctx, warm[0], warm[1]); err == nil {
				t.Fatal("UNKNOWN: GitHub's mint refusal was hidden")
			}
			mintStatus.Store(http.StatusCreated)
			before := lookups.Load()
			if _, err := client.RepositoryToken(ctx, other[0], other[1]); err != nil {
				t.Fatal(err)
			}
			if sent := lookups.Load() - before; sent != 1 {
				t.Fatalf("after GitHub refused a mint for %s/%s, the token for %s/%s sent %d installation lookups; want 1: the refusal forgets the installation for every spelling",
					warm[0], warm[1], other[0], other[1], sent)
			}
		})
	}
}

// TestARefusalForgetsTheInstallationOfEverySpelling: a refused cancellation call and a refused
// scoped mint each forget the installation a lookup cached for the repository in any spelling, as a
// refused repository token does (TestAWarmInstallationServesEverySpellingOfItsRepository): a refusal
// for CyberMonkLabs/Legion makes the next read for cybermonklabs/legion look the installation up
// again.
func TestARefusalForgetsTheInstallationOfEverySpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		refuse func(context.Context, *Client) error
	}{
		{"a refused cancellation call", func(_ context.Context, client *Client) error {
			cancel := &CancelClient{client: client, tokens: map[cancelTokenKey]cancelToken{}}
			cancel.refused("CyberMonkLabs", "Legion", cancelReads, cancelToken{installation: 7}, http.StatusUnauthorized, false)
			return nil
		}},
		{"a refused scoped mint", func(ctx context.Context, client *Client) error {
			_, err := client.mintScoped(ctx, 7, "jwt", "CyberMonkLabs/Legion", map[string]any{"repositories": [1]string{"Legion"}},
				map[string]string{"actions": "read"}, scopedRepository{FullName: "CyberMonkLabs/Legion"})
			if err == nil {
				return errors.New("the refused mint answered no error")
			}
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var lookups atomic.Int32
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && strings.EqualFold(r.URL.Path, "/repos/cybermonklabs/legion/installation"):
					lookups.Add(1)
					_, _ = fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"actions":"read","contents":"read","metadata":"read"}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			client := pageTestClient(t, base)
			ctx := t.Context()
			if _, err := client.installationID(ctx, "cybermonklabs", "legion"); err != nil || lookups.Load() != 1 {
				t.Fatalf("UNKNOWN: the first lookup answered %v after %d lookups, want one", err, lookups.Load())
			}
			if err := row.refuse(ctx, client); err != nil {
				t.Fatalf("UNKNOWN: %v", err)
			}
			if _, err := client.installationID(ctx, "cybermonklabs", "legion"); err != nil {
				t.Fatal(err)
			}
			if got := lookups.Load(); got != 2 {
				t.Fatalf("after %s for CyberMonkLabs/Legion, cybermonklabs/legion's installation took %d lookups in all; want 2: the refusal forgets the cached installation of every spelling", row.name, got)
			}
		})
	}
}
