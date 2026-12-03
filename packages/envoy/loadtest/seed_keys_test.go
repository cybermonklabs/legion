package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// seedSent is one request of a seed write a stand-in Dispatch took: the key it named and its
// body, which is what tells one write from another.
type seedSent struct{ key, body string }

// TestALoadSeedWriteRefusedServiceBusyIsSentAgainUnderItsKey drives seed against a stand-in
// Dispatch that answers the first request of one kind of create 503 SERVICE_BUSY and every other
// request as Dispatch would. Dispatch can refuse a request so after an earlier transaction of it
// committed, and a repeat with no key would store that write twice; so the seed sends the refused
// write again under the key it first sent it with, and Dispatch runs it once. Every request of the
// kind names a whole key: one write's own, on each of that write's requests.
func TestALoadSeedWriteRefusedServiceBusyIsSentAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	// Two projects of one issue each and two comments on each issue: at least two writes of
	// each kind a row refuses.
	projects := []seedProject{{"LGA", 1}, {"LGB", 1}}
	const comments = 2
	whole := regexp.MustCompile(contracts.IdempotencyKeyPattern)
	for _, tc := range []struct {
		name, route string
		writes      int
	}{
		{"the project create", "POST /api/v1/projects", len(projects)},
		{"the issue create", "POST /api/v1/issues", len(projects)},
		{"the comment", "POST /api/v1/issues/{key}/comments", len(projects) * comments},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []seedSent
			made := 0
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if r.Pattern == tc.route {
					sent = append(sent, seedSent{key: r.Header.Get(contracts.IdempotencyKeyHeader), body: string(body)})
					if len(sent) == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"code":"SERVICE_BUSY","error":"every write slot is taken"}`)
						return
					}
				}
				made++
				var named struct {
					Key     string `json:"key"`
					Project string `json:"project"`
				}
				_ = json.Unmarshal(body, &named)
				status, answer := http.StatusCreated, map[string]any{}
				switch r.Pattern {
				case "POST /api/v1/projects":
					answer["key"] = named.Key
				case "POST /api/v1/issues":
					answer["key"] = fmt.Sprintf("%s-%d", named.Project, made)
					answer["primary_artifact_id"] = fmt.Sprintf("art-%d", made)
				case "POST /api/v1/issues/{key}/comments":
					answer["id"] = fmt.Sprintf("cmt-%d", made)
				default:
					status = http.StatusOK
					answer["key"] = r.PathValue("key")
				}
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(answer)
			}
			mux := http.NewServeMux()
			for _, route := range []string{"POST /api/v1/projects", "POST /api/v1/issues", "POST /api/v1/issues/{key}/comments", "PATCH /api/v1/issues/{key}"} {
				mux.HandleFunc(route, serve)
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			if _, err := seed(context.Background(), newAPI(srv.URL, "token", 4), projects, comments, 1); err != nil {
				t.Fatalf("the seed stopped: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(sent) != tc.writes+1 {
				t.Fatalf("the stand-in took %d requests of %s, want %d: the refused write twice and each other write once", len(sent), tc.route, tc.writes+1)
			}
			keyOf := map[string]string{}
			repeats := 0
			for _, s := range sent {
				if s.key == "" {
					t.Fatalf("a request of %s named no %s: %s", tc.route, contracts.IdempotencyKeyHeader, trunc([]byte(s.body)))
				}
				if !whole.MatchString(s.key) {
					t.Errorf("key %q is not a whole idempotency key (%s)", s.key, contracts.IdempotencyKeyPattern)
				}
				if k, ok := keyOf[s.body]; ok && k != s.key {
					t.Errorf("one write of %s was sent under %q and again under %q", tc.route, k, s.key)
				}
				keyOf[s.body] = s.key
				if s.body == sent[0].body {
					repeats++
				}
			}
			if repeats != 2 {
				t.Errorf("the refused write of %s was sent %d times, want twice", tc.route, repeats)
			}
			keys := map[string]bool{}
			for _, k := range keyOf {
				keys[k] = true
			}
			if len(keyOf) != tc.writes || len(keys) != tc.writes {
				t.Errorf("%d writes of %s were sent under %d keys, want %d writes under as many keys: %v", len(keyOf), tc.route, len(keys), tc.writes, keys)
			}
		})
	}
}
