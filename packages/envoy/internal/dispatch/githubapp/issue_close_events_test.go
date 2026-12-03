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

	"github.com/sjawhar/envoy/internal/githubtest"
)

const issueEventsPath = "/repos/acme/web/issues/6563/events"

func TestListIssueCloseEventsSince(t *testing.T) {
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
	events, err := client.ListIssueCloseEventsSince(t.Context(), closeTestReadToken, "acme", "web", 6563, created)
	if err != nil || len(events) != 1 {
		t.Fatalf("issue close events = %+v, %v; want one closed event at the cutoff", events, err)
	}
	event := events[0]
	if event.Event != "closed" || event.Actor.Login != "legion-implementer[bot]" || event.Actor.Type != "Bot" || !event.CreatedAt.Equal(created) {
		t.Errorf("issue event = %+v; want the App's closed event at %s", event, created)
	}
	checkCloseEndpointErrors(t, http.MethodGet, issueEventsPath, closeTestReadToken, func(ctx context.Context, client *Client) error {
		_, err := client.ListIssueCloseEventsSince(ctx, closeTestReadToken, "acme", "web", 6563, created)
		return err
	})
}

func TestListIssueCloseEventsSinceRefusesPastItsPageLimit(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	const last = issueCloseEventPageLimit + 2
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
		fmt.Fprint(w, `[{"event":"closed","created_at":"2026-12-03T03:06:10Z"}]`)
	})
	events, err := client.ListIssueCloseEventsSince(t.Context(), closeTestReadToken, "acme", "web", 6563, time.Time{})
	if err == nil || !strings.Contains(err.Error(), "10-page limit") || events != nil {
		t.Errorf("issue close events = %+v, %v; want an error at the page limit and no partial result", events, err)
	}
	if got := calls.Load(); got != issueCloseEventPageLimit {
		t.Errorf("page reads = %d, want %d", got, issueCloseEventPageLimit)
	}
}
