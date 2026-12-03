package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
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
//
// The other rows answer every project create 409 with one code, since under a key a 409 is not
// always the project there already. KEY_COMMITTED (the create landed) and PROJECT_EXISTS let the
// seed go on; KEY_IN_FLIGHT, still the answer once callRetryKeyed's tries run out, is a create that
// has not finished, and the seed stops there before it creates an issue.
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
		// conflict, when set, is the code of the 409 the stand-in answers every request of route
		// with, in place of the 503 on the first; stops says the seed must stop on that answer.
		conflict string
		stops    bool
	}{
		{"the project create", "POST /api/v1/projects", len(projects), "", false},
		{"the issue create", "POST /api/v1/issues", len(projects), "", false},
		{"the comment", "POST /api/v1/issues/{key}/comments", len(projects) * comments, "", false},
		{"the project create still in flight", "POST /api/v1/projects", 1, contracts.IdempotencyKeyInFlight, true},
		{"the project create already committed", "POST /api/v1/projects", len(projects), contracts.IdempotencyKeyCommitted, false},
		{"the project already there", "POST /api/v1/projects", len(projects), "PROJECT_EXISTS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []seedSent
			made := 0
			issued := map[string]int{} // the issues the stand-in made in each project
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
					switch {
					case tc.conflict != "":
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.conflict, "error": "the stand-in's answer to every request of " + tc.route})
						return
					case len(sent) == 1:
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
					issued[named.Project]++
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
			sf, err := seed(context.Background(), newAPI(srv.URL, "token", 4), projects, comments, 1)
			mu.Lock()
			defer mu.Unlock()
			if tc.stops {
				if err == nil || !strings.Contains(err.Error(), "create project "+projects[0].key+": 409") || !strings.Contains(err.Error(), tc.conflict) {
					t.Fatalf("the seed did not stop at project %s, answered 409 %s on every try: %v", projects[0].key, tc.conflict, err)
				}
				if len(issued) != 0 {
					t.Errorf("the seed created issues %v after a project create that had not finished", issued)
				}
				return
			}
			if err != nil {
				t.Fatalf("the seed stopped: %v", err)
			}
			for _, p := range projects {
				if !slices.Contains(sf.Projects, p.key) {
					t.Errorf("the seed did not record project %s: %v", p.key, sf.Projects)
				}
				if issued[p.key] != p.issues {
					t.Errorf("the seed created %d issues in %s, want %d", issued[p.key], p.key, p.issues)
				}
			}
			if tc.conflict != "" {
				// A 409 the seed goes on from is not sent again; the checks after this are the 503's.
				if len(sent) != tc.writes {
					t.Errorf("the stand-in took %d requests of %s, want %d: each write once", len(sent), tc.route, tc.writes)
				}
				return
			}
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
