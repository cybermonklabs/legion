package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestListedSessionsRejectsSustainedOrFrequentReadFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fail     []int
		reads    int
		measured bool
	}{
		{"one transient in ten", []int{3}, 10, true},
		{"two consecutive in twenty", []int{3, 4}, 20, false},
		{"two separate in nineteen", []int{3, 7}, 19, false},
		{"one good then fourteen failed", []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}, 15, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				failed := false
				for _, at := range tc.fail {
					failed = failed || at == next
				}
				next++
				if failed {
					http.Error(w, "refilling", http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprint(w, `[{"session_id":"a"}]`)
			}))
			defer server.Close()
			listed := &listedSessions{Path: listedSessionsPath}
			for range tc.reads {
				listed.read(t.Context(), &api{base: server.URL, client: server.Client()})
			}
			n, _, why := listed.span()
			if (n != nil) != tc.measured {
				t.Fatalf("the lowest count = %v (%s), want measured %t", n, why, tc.measured)
			}
			if !tc.measured && !strings.Contains(why, fmt.Sprintf("%d of %d", len(tc.fail), tc.reads)) {
				t.Errorf("the missing measurement does not name its failures: %s", why)
			}
		})
	}
}
