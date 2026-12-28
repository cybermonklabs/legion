package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const issueEventsPath = "/repos/acme/web/issues/6563/events"

func TestNewestIssueCloseEventSince(t *testing.T) {
	t.Parallel()
	fixture := githubtest.ReadFixture(t, "app-closed-event.json")
	created := time.Date(2026, 12, 3, 3, 6, 10, 0, time.UTC)
	client := closeEndpointClient(t, closeTestReadToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != issueEventsPath+"?per_page=100" {
			githubtest.Unexpected(t, w, r)
			return
		}
		fmt.Fprintf(w, `[{"event":"closed","created_at":%q},%s,{"event":"reopened","created_at":%q}]`,
			created.Add(-time.Second).Format(time.RFC3339), fixture, created.Add(time.Second).Format(time.RFC3339))
	})
	anyClose := func(IssueEvent) bool { return true }
	event, found, err := client.NewestIssueCloseEventSince(t.Context(), closeTestReadToken, "acme", "web", 6563, created, anyClose)
	if err != nil || !found {
		t.Fatalf("issue close event = %+v, found %v, error %v; want a closed event at the cutoff", event, found, err)
	}
	if event.Event != "closed" || event.Actor.Login != "fixture-close-test[bot]" || event.Actor.Type != "Bot" || !event.CreatedAt.Equal(created) {
		t.Errorf("issue event = %+v; want the App's closed event at %s", event, created)
	}
	checkCloseEndpointErrors(t, http.MethodGet, issueEventsPath, closeTestReadToken, func(ctx context.Context, client *Client) error {
		_, _, err := client.NewestIssueCloseEventSince(ctx, closeTestReadToken, "acme", "web", 6563, created, anyClose)
		return err
	})
}

func TestNewestIssueCloseEventSinceWalk(t *testing.T) {
	t.Parallel()
	const last = issueCloseEventPageLimit + 2
	for _, tc := range []struct {
		name, login string
		wantReads   int32
		wantError   string
	}{
		{name: "deciding event on the last page", login: "legion-implementer[bot]", wantReads: 2},
		{name: "refuses past its page limit", login: "other[bot]", wantReads: issueCloseEventPageLimit, wantError: "10-page limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			client := closeEndpointClient(t, closeTestReadToken, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != issueEventsPath {
					githubtest.Unexpected(t, w, r)
					return
				}
				call := int(calls.Add(1))
				page := r.URL.Query().Get("page")
				if call == 1 {
					if page != "" {
						t.Errorf("first page = %q, want the first page", page)
					}
					w.Header().Set("Link", fmt.Sprintf(`<%s?per_page=100&page=%d>; rel="last"`, githubtest.URL(r, issueEventsPath), last))
				} else {
					want := last - (call - 2)
					if page != strconv.Itoa(want) {
						t.Errorf("page = %q, want %d", page, want)
					}
					w.Header().Set("Link", fmt.Sprintf(`<%s?per_page=100&page=%d>; rel="prev"`, githubtest.URL(r, issueEventsPath), want-1))
				}
				if call == 2 {
					fmt.Fprint(w, `[
						{"event":"closed","actor":{"login":"legion-implementer[bot]","type":"Bot"},"created_at":"2026-12-03T03:06:10Z"},
						{"event":"closed","actor":{"login":"someone","type":"User"},"created_at":"2026-12-03T03:06:11Z"}
					]`)
				} else {
					fmt.Fprint(w, `[{"event":"closed","created_at":"2026-12-03T03:06:09Z"}]`)
				}
			})
			event, found, err := client.NewestIssueCloseEventSince(t.Context(), closeTestReadToken, "acme", "web", 6563, time.Time{}, func(event IssueEvent) bool {
				return event.Actor.Login == tc.login
			})
			if got := calls.Load(); got != tc.wantReads {
				t.Fatalf("page reads = %d, want %d", got, tc.wantReads)
			}
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || found || event != (IssueEvent{}) {
					t.Errorf("issue close event = %+v, found %v, error %v; want %q and no result", event, found, err, tc.wantError)
				}
			} else if err != nil || !found || event.Actor.Login != tc.login {
				t.Errorf("issue close event = %+v, found %v, error %v; want a close by %s", event, found, err, tc.login)
			}
		})
	}
}

func TestNewestIssueCloseEventSinceReusesTheFirstPage(t *testing.T) {
	t.Parallel()
	fixture := githubtest.ReadFixture(t, "app-closed-event.json")
	const linkPath = "/repositories/10/issues/6563/events"
	var calls atomic.Int32
	client := closeEndpointClient(t, closeTestReadToken, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != issueEventsPath || r.URL.Query().Get("per_page") != "100" {
			githubtest.Unexpected(t, w, r)
			return
		}
		switch calls.Add(1) {
		case 1:
			if page := r.URL.Query().Get("page"); page != "" {
				t.Errorf("first page = %q, want implicit page 1", page)
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s?page=2>; rel="last"`, githubtest.URL(r, linkPath)))
			_, _ = fmt.Fprintf(w, "[%s]", fixture)
		case 2:
			if page := r.URL.Query().Get("page"); page != "2" {
				t.Errorf("last page = %q, want 2", page)
			}
			first := githubtest.URL(r, linkPath) + "?page=1"
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="prev", <%s>; rel="first"`, first, first))
			_, _ = fmt.Fprint(w, `[{"event":"reopened","created_at":"2026-12-03T03:06:11Z"}]`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	event, found, err := client.NewestIssueCloseEventSince(t.Context(), closeTestReadToken, "acme", "web", 6563, time.Time{}, func(IssueEvent) bool { return true })
	if got := calls.Load(); got != 2 || err != nil || !found || event.Actor.Login != "fixture-close-test[bot]" {
		t.Fatalf("issue close event = %+v, found %v, error %v, requests %d; want the first page's close after 2 requests", event, found, err, got)
	}
}
