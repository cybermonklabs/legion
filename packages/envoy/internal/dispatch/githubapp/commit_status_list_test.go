package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// statusListFake serves one commit's status list, GET /repos/acme/widgets/commits/abc/statuses,
// in pages of 100, newest first: status n (1-based) has id n and context contexts(n), and a page
// whose number is in failing answers 502. It counts the pages asked for.
type statusListFake struct {
	total    int
	contexts func(n int) string
	failing  map[int]bool

	mu    sync.Mutex
	pages []int
}

func (f *statusListFake) serve(t *testing.T) *Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /repos/acme/widgets/commits/abc/statuses" {
			githubtest.Unexpected(t, w, r)
			return
		}
		if got := r.URL.Query().Get("per_page"); got != "100" {
			t.Errorf("per_page=%q, want 100", got)
		}
		page, err := strconv.Atoi(r.URL.Query().Get("page"))
		if err != nil || page < 1 {
			t.Errorf("page=%q", r.URL.Query().Get("page"))
			page = 1
		}
		f.mu.Lock()
		f.pages = append(f.pages, page)
		f.mu.Unlock()
		if f.failing[page] {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		first, last := (page-1)*100+1, min(page*100, f.total)
		if last < f.total {
			githubtest.LinkNextPage(w, r, page+1)
		}
		statuses := []map[string]any{}
		for n := first; n <= last; n++ {
			status := map[string]any{
				"id": n, "context": f.contexts(n), "state": "success", "description": "",
				"created_at": time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).Add(-time.Duration(n) * time.Minute).Format(time.RFC3339),
				"creator":    nil,
			}
			if n%2 == 0 {
				status["creator"] = map[string]any{"login": "legion-bot[bot]", "id": 77}
			}
			statuses = append(statuses, status)
		}
		_ = json.NewEncoder(w).Encode(statuses)
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.status-list", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

func (f *statusListFake) asked() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.pages...)
}

// A list read for a held context stops at the page that holds it, and one read for several stops
// once the last of them is seen; before runs once before each page. The read reached the list's end
// only where the page it stopped at is the last: an early stop may miss a creator whose newest
// status is on a later page. Mutant: end taken as every wanted context seen (the stops at pages 1
// and 2 read as the list's end; fails).
func TestCommitStatusListStopsOnceEveryWantedContextIsSeen(t *testing.T) {
	for _, c := range []struct {
		name      string
		want      map[string]bool
		wantPages []int
		end       bool
	}{
		{"a context on page 3 alone", map[string]bool{"ci/late": true}, []int{1, 2, 3}, true},
		{"a context on page 1", map[string]bool{"ci/early": true}, []int{1}, false},
		{"contexts on pages 1 and 2", map[string]bool{"ci/early": true, "ci/middle": true}, []int{1, 2}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := &statusListFake{total: 250, contexts: func(n int) string {
				switch n {
				case 5:
					return "ci/early"
				case 150:
					return "ci/middle"
				case 240:
					return "ci/late"
				}
				return "ci/other-" + strconv.Itoa(n)
			}}
			client := fake.serve(t)
			befores := 0
			statuses, end, err := client.CommitStatusList(context.Background(), "ghs_list", "acme", "widgets", "abc", c.want, 10, func() { befores++ })
			if err != nil || end != c.end {
				t.Fatalf("CommitStatusList = end %v, %v; want end %v", end, err, c.end)
			}
			if got := fake.asked(); fmt.Sprint(got) != fmt.Sprint(c.wantPages) {
				t.Errorf("pages asked for %v, want %v", got, c.wantPages)
			}
			if befores != len(c.wantPages) {
				t.Errorf("before ran %d times, want once a page, %d", befores, len(c.wantPages))
			}
			if len(statuses) != min(len(c.wantPages)*100, 250) {
				t.Errorf("statuses %d, want every status of the pages read", len(statuses))
			}
		})
	}
}

// With no context wanted the list is read to its end: the read does not take an empty want as
// every wanted context seen. A list longer than maxPages pages stops at maxPages, not at its end.
func TestCommitStatusListWithNoWantReadsToTheEndWithinMaxPages(t *testing.T) {
	t.Run("three pages", func(t *testing.T) {
		fake := &statusListFake{total: 250, contexts: func(n int) string { return "ci/c" + strconv.Itoa(n) }}
		statuses, end, err := fake.serve(t).CommitStatusList(context.Background(), "ghs_list", "acme", "widgets", "abc", nil, 10, nil)
		if err != nil || !end {
			t.Fatalf("CommitStatusList = end %v, %v; want the list's end", end, err)
		}
		if got := fake.asked(); fmt.Sprint(got) != "[1 2 3]" {
			t.Errorf("pages asked for %v, want [1 2 3]", got)
		}
		if len(statuses) != 250 {
			t.Fatalf("statuses %d, want 250", len(statuses))
		}
		if statuses[1].GetCreator().GetLogin() != "legion-bot[bot]" || statuses[1].GetCreator().GetID() != 77 || statuses[0].Creator != nil {
			t.Errorf("creators %v and %v, want none for status 1 and legion-bot[bot] (77) for status 2", statuses[0].Creator, statuses[1].Creator)
		}
	})
	t.Run("twelve pages", func(t *testing.T) {
		fake := &statusListFake{total: 1150, contexts: func(n int) string { return "ci/c" + strconv.Itoa(n) }}
		statuses, end, err := fake.serve(t).CommitStatusList(context.Background(), "ghs_list", "acme", "widgets", "abc", map[string]bool{}, 10, nil)
		if err != nil || end {
			t.Fatalf("CommitStatusList = end %v, %v; want not the end and no error", end, err)
		}
		if got := fake.asked(); len(got) != 10 {
			t.Errorf("pages asked for %v, want the first 10", got)
		}
		if len(statuses) != 1000 {
			t.Errorf("statuses %d, want the 1000 of the 10 pages read", len(statuses))
		}
	})
}

// A page GitHub fails ends the read with its error and the statuses of the pages before it.
func TestCommitStatusListKeepsThePagesReadBeforeAFailure(t *testing.T) {
	fake := &statusListFake{total: 250, failing: map[int]bool{3: true}, contexts: func(n int) string { return "ci/c" + strconv.Itoa(n) }}
	statuses, end, err := fake.serve(t).CommitStatusList(context.Background(), "ghs_list", "acme", "widgets", "abc", map[string]bool{"ci/c240": true}, 10, nil)
	if err == nil || end {
		t.Fatalf("CommitStatusList = end %v, %v; want the third page's error", end, err)
	}
	if len(statuses) != 200 {
		t.Errorf("statuses %d, want the 200 of the two pages read", len(statuses))
	}
}
