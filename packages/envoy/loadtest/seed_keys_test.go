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
// The landed rows' first request makes its issue or comment and is then refused 503, as a write
// whose transaction committed before its answer was lost is, and the repeat under its key makes
// nothing: it is answered 409 KEY_COMMITTED, or a replayed 201 reading ANSWER_NOT_KEPT, and
// neither answer carries what the write made. The seed goes on, and reads the issue's key and
// document, or the comment's id, back from the stand-in's lists (both issue and comment creates
// are exercised under KEY_COMMITTED and replayed 201 ANSWER_NOT_KEPT, the latter being both ok
// and landed).
//
// The pre-seeded row runs seed once first against the stand-in so GET /api/v1/issues lists the
// earlier run's issues ahead of the second run's, then lands the second run's first issue create
// and verifies the second run records only its own newly created issues and never the earlier
// run's. The ambiguous-list row returns the created issue twice on GET /api/v1/issues, so the
// landed read-back refuses the list with more than one match and stops the seed before recording
// any issue or creating later ones.
//
// The other rows answer every project create 409 with one code, since under a key a 409 is not
// always the project there already. KEY_COMMITTED (the create landed) and PROJECT_EXISTS let the
// seed go on; KEY_IN_FLIGHT, still the answer once callRetryKeyed's tries run out, is a create that
// has not finished, and the seed stops there before it creates an issue.
//
// Wherever the seed goes on, it records each issue and comment the stand-in made, which made each
// once.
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
		// landed, when set, is the code the stand-in answers the repeat of the first request of
		// route with, a 409 KEY_COMMITTED or a replayed 201 ANSWER_NOT_KEPT: that first request
		// made its object before its 503, and the repeat makes nothing.
		landed string
		// preseed runs seed once against the stand-in before the measured run so the stand-in's
		// lists hold an earlier run's issues and comments ahead of the second run's.
		preseed bool
		// dupList makes GET /api/v1/issues return every matching issue twice so a landed issue
		// read-back sees an ambiguous list and stops the seed.
		dupList bool
	}{
		{"the project create", "POST /api/v1/projects", len(projects), "", false, "", false, false},
		{"the issue create", "POST /api/v1/issues", len(projects), "", false, "", false, false},
		{"the comment", "POST /api/v1/issues/{key}/comments", len(projects) * comments, "", false, "", false, false},
		{"the project create still in flight", "POST /api/v1/projects", 1, contracts.IdempotencyKeyInFlight, true, "", false, false},
		{"the project create already committed", "POST /api/v1/projects", len(projects), contracts.IdempotencyKeyCommitted, false, "", false, false},
		{"the project already there", "POST /api/v1/projects", len(projects), "PROJECT_EXISTS", false, "", false, false},
		{"the issue create that landed, answered KEY_COMMITTED", "POST /api/v1/issues", len(projects), "", false, contracts.IdempotencyKeyCommitted, false, false},
		{"the comment that landed, answered KEY_COMMITTED", "POST /api/v1/issues/{key}/comments", len(projects) * comments, "", false, contracts.IdempotencyKeyCommitted, false, false},
		{"the issue create that landed, answered ANSWER_NOT_KEPT", "POST /api/v1/issues", len(projects), "", false, contracts.IdempotencyAnswerNotKept, false, false},
		{"the comment that landed, answered ANSWER_NOT_KEPT", "POST /api/v1/issues/{key}/comments", len(projects) * comments, "", false, contracts.IdempotencyAnswerNotKept, false, false},
		{"the issue create that landed after an earlier run", "POST /api/v1/issues", len(projects), "", false, contracts.IdempotencyKeyCommitted, true, false},
		{"the issue create that landed on an ambiguous list", "POST /api/v1/issues", len(projects), "", false, contracts.IdempotencyKeyCommitted, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []seedSent
			injecting := !tc.preseed
			made := 0
			issued := map[string]int{} // the issues the stand-in made in each project
			// issues is every issue the stand-in made, and commented each issue's comments, as
			// its lists answer them.
			var issues []map[string]string
			commented := map[string][]map[string]string{}
			// create makes what one request of a create asks for and answers it as Dispatch would.
			create := func(r *http.Request, body []byte) (int, map[string]string) {
				made++
				var named struct {
					Key     string `json:"key"`
					Project string `json:"project"`
					Title   string `json:"title"`
					Body    string `json:"body"`
				}
				_ = json.Unmarshal(body, &named)
				switch r.Pattern {
				case "POST /api/v1/projects":
					return http.StatusCreated, map[string]string{"key": named.Key}
				case "POST /api/v1/issues":
					issue := map[string]string{"key": fmt.Sprintf("%s-%d", named.Project, made), "project": named.Project,
						"title": named.Title, "primary_artifact_id": fmt.Sprintf("art-%d", made)}
					issues = append(issues, issue)
					issued[named.Project]++
					return http.StatusCreated, issue
				case "POST /api/v1/issues/{key}/comments":
					comment := map[string]string{"id": fmt.Sprintf("cmt-%d", made), "body": named.Body}
					commented[r.PathValue("key")] = append(commented[r.PathValue("key")], comment)
					return http.StatusCreated, comment
				}
				return http.StatusOK, map[string]string{"key": r.PathValue("key")}
			}
			serve := func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if injecting && r.Pattern == tc.route {
					key := r.Header.Get(contracts.IdempotencyKeyHeader)
					sent = append(sent, seedSent{key: key, body: string(body)})
					switch {
					case tc.conflict != "":
						w.WriteHeader(http.StatusConflict)
						_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.conflict, "error": "the stand-in's answer to every request of " + tc.route})
						return
					case len(sent) == 1:
						if tc.landed != "" {
							create(r, body)
						}
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = io.WriteString(w, `{"code":"SERVICE_BUSY","error":"every write slot is taken"}`)
						return
					case tc.landed != "" && key == sent[0].key:
						if tc.landed == contracts.IdempotencyAnswerNotKept {
							w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
							w.WriteHeader(http.StatusCreated)
						} else {
							w.WriteHeader(http.StatusConflict)
						}
						_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.landed, "error": "the write under this key ran, and its answer was not kept"})
						return
					}
				}
				status, answer := create(r, body)
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(answer)
			}
			// list answers the issues of the project a GET names, or the comments of its issue.
			list := func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				rows := []map[string]string{}
				if r.Pattern == "GET /api/v1/issues" {
					for _, issue := range issues {
						if issue["project"] == r.URL.Query().Get("project") {
							rows = append(rows, issue)
							if tc.dupList {
								rows = append(rows, issue)
							}
						}
					}
				} else {
					rows = append(rows, commented[r.PathValue("key")]...)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(rows)
			}
			mux := http.NewServeMux()
			for _, route := range []string{"POST /api/v1/projects", "POST /api/v1/issues", "POST /api/v1/issues/{key}/comments", "PATCH /api/v1/issues/{key}"} {
				mux.HandleFunc(route, serve)
			}
			for _, route := range []string{"GET /api/v1/issues", "GET /api/v1/issues/{key}/comments"} {
				mux.HandleFunc(route, list)
			}
			srv := httptest.NewServer(mux)
			defer srv.Close()
			client := newAPI(srv.URL, "token", 4)
			priorCount := 0
			priorKeys := map[string]bool{}
			if tc.preseed {
				prior, err := seed(context.Background(), client, projects, comments, 1)
				if err != nil {
					t.Fatalf("the earlier seed stopped: %v", err)
				}
				mu.Lock()
				priorCount = len(issues)
				for _, is := range prior.Issues {
					priorKeys[is.Key] = true
				}
				for _, issue := range issues {
					priorKeys[issue["key"]] = true
				}
				issued = map[string]int{}
				injecting = true
				mu.Unlock()
			}
			sf, err := seed(context.Background(), client, projects, comments, 1)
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
			if tc.dupList {
				if err == nil || !strings.Contains(err.Error(), "more than one") {
					t.Fatalf("the seed did not stop on an ambiguous issue list: %v", err)
				}
				if len(sf.Issues) != 0 {
					t.Errorf("the seed recorded issues %v after an ambiguous list", sf.Issues)
				}
				if len(commented) != 0 {
					t.Errorf("the seed created comments %v after an ambiguous list", commented)
				}
				if issued[projects[1].key] != 0 {
					t.Errorf("the seed created %d issues in %s after stopping on an ambiguous list", issued[projects[1].key], projects[1].key)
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
			// What the seed recorded is what the stand-in made: each issue under its key and
			// document, and the ids of its comments, each made once.
			runIssues := issues[priorCount:]
			unrecorded := map[string]map[string]string{}
			for _, issue := range runIssues {
				unrecorded[issue["key"]] = issue
			}
			for _, is := range sf.Issues {
				if priorKeys[is.Key] {
					t.Errorf("the seed recorded issue %s from the earlier run instead of its own", is.Key)
				}
				issue, ok := unrecorded[is.Key]
				delete(unrecorded, is.Key)
				if !ok || issue["project"] != is.Project || issue["primary_artifact_id"] != is.ArtifactID {
					t.Errorf("the seed recorded issue %s of %s with document %s, which the stand-in did not make once: %v", is.Key, is.Project, is.ArtifactID, runIssues)
					continue
				}
				var ids []string
				for _, c := range commented[is.Key] {
					ids = append(ids, c["id"])
				}
				recorded := slices.Concat(is.PlainCommentIDs, is.AnchoredCommentIDs)
				slices.Sort(ids)
				slices.Sort(recorded)
				if len(ids) != comments || !slices.Equal(recorded, ids) {
					t.Errorf("the stand-in made comments %v on %s and the seed recorded %v, want %d, each made once and recorded", ids, is.Key, recorded, comments)
				}
			}
			if len(unrecorded) != 0 {
				t.Errorf("the seed did not record issues the stand-in made: %v", unrecorded)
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

// TestLoopWriterReadBackRefusesAmbiguousList checks that loopWriter.readBack refuses a GET list
// with more than one element matching the written object's field, returning "" and an error
// naming "more than one" rather than taking the first element.
func TestLoopWriterReadBackRefusesAmbiguousList(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		send loopSend
		rows []map[string]string
	}{
		{
			name: "issue",
			send: loopSend{kind: loopKindIssue, url: "/api/v1/issues", match: "title", body: map[string]any{"title": "dup (proposal 0000)"}},
			rows: []map[string]string{
				{"key": "LOOP-1", "title": "dup (proposal 0000)"},
				{"key": "LOOP-2", "title": "dup (proposal 0000)"},
			},
		},
		{
			name: "artifact",
			send: loopSend{kind: loopKindPart, url: "/api/v1/issues/LOOP-1/artifacts", match: "name", body: map[string]any{"name": "part-001.md"}},
			rows: []map[string]string{
				{"id": "art-1", "name": "part-001.md"},
				{"id": "art-2", "name": "part-001.md"},
			},
		},
		{
			name: "comment",
			send: loopSend{kind: loopKindThread, url: "/api/v1/issues/LOOP-1/comments", match: "body", body: map[string]any{"body": "REQ-0000-000000.000 text"}},
			rows: []map[string]string{
				{"id": "cmt-1", "body": "REQ-0000-000000.000 text"},
				{"id": "cmt-2", "body": "REQ-0000-000000.000 text"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(tc.rows)
			}))
			defer srv.Close()
			w := &loopWriter{api: newAPI(srv.URL, "token", 4), project: "LOOP"}
			got, err := w.readBack(context.Background(), tc.send)
			if got != "" || err == nil || !strings.Contains(err.Error(), "more than one") {
				t.Fatalf("readBack(%s) = (%q, %v), want (\"\", error naming \"more than one\")", tc.name, got, err)
			}
		})
	}
}
