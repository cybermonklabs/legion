package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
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
