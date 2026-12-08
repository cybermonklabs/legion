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
	// Captured on 2026-12-03T04:41:27Z with:
	// gh api 'repos/<owner>/<repo>/issues/6563/events?per_page=100' --jq '[.[] | select(.event=="closed")] | last'
	fixture := readCloseFixture(t, "app-closed-event.json")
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
	if event.Event != "closed" || event.Actor.Login != "legion-implementer[bot]" || event.Actor.Type != "Bot" || !event.CreatedAt.Equal(created) {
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
					w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="last"`, r.Host, issueEventsPath, last))
				} else {
					want := last - (call - 2)
					if page != strconv.Itoa(want) {
						t.Errorf("page = %q, want %d", page, want)
					}
					w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="prev"`, r.Host, issueEventsPath, want-1))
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
