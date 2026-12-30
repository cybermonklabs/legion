//go:build testhooks

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueCycleRefusalsUseStoredProjects(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, hidden := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hidden=%t", version, hidden), func(t *testing.T) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				middle, project := "PUB-2", "PRIV"
				if !hidden {
					middle, project = "PRIV-2", "PUB"
				}
				apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
				apitest.SeedIssueWriteRowIn(t, database, project, middle, "PUB-1", "triage", "B", nil)
				apitest.SeedIssueWriteRow(t, database, "PUB-3", middle, "triage", "C", nil)
				mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				for _, person := range []string{"bob", "alice"} {
					response := testserver.IssueWriteRequest(t, mounted, person, http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"parent": "PUB-3"})
					apitest.RequireTaken(t, "refuse the complete ancestor cycle", response, http.StatusConflict)
					code, reason := testserver.RefusalOf(t, response)
					wantCode, path := "ISSUE_CYCLE", "PUB-1 → PUB-3 → "+middle+" → PUB-1"
					if version == "v1" {
						wantCode = "PARENT_INPUT"
					}
					if hidden && person == "bob" {
						path = "PUB-1 → PUB-3 → PUB-1"
					}
					if code != wantCode || reason != "would create a cycle: "+path {
						t.Fatalf("cycle refusal = %d %s, want %s with path %s", response.Code, response.Body, wantCode, path)
					}
				}
				if apitest.CountRows(t, database, `select count(*) from events where issue_key = 'PUB-1'`) != 0 {
					t.Fatal("refused cycle appended an issue event")
				}
			})
		}
	}
}

func TestIssueDerivedEventsUseStoredProjects(t *testing.T) {
	for _, operation := range []string{"status", "detach", "priority", "rank"} {
		for _, hidden := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/hidden=%t", operation, hidden), func(t *testing.T) {
				database := storetest.Open(t)
				apitest.SeedIssueWriteProjects(t, database)
				related, project := "PUB-10", "PRIV"
				if !hidden {
					related, project = "PRIV-10", "PUB"
				}
				apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "z", new(1))
				apitest.SeedIssueWriteRowIn(t, database, project, related, "", "triage", "M", nil)
				body, eventType := map[string]any{}, "issue.updated"
				switch operation {
				case "status", "detach":
					apitest.SeedExec(t, database, "attach the visible child", `update issues set parent_key = $1 where key = 'PUB-1'`, related)
					if operation == "status" {
						body["status"], eventType = "todo", contracts.DispatchChildStatus
					} else {
						body["parent"], eventType = nil, contracts.DispatchChildRemoved
					}
				case "priority":
					apitest.SeedExec(t, database, "attach the inheriting descendant", `update issues set parent_key = 'PUB-1' where key = $1`, related)
					body["priority"] = 2
				case "rank":
					apitest.SeedIssueWriteRow(t, database, "PUB-2", "", "triage", "M", nil)
					apitest.SeedIssueWriteRow(t, database, "PUB-3", "", "triage", "T", nil)
					apitest.SeedExec(t, database, "order the tied ranks", `update issues set created_at = '2026-01-01'::timestamptz + number * interval '1 second'`)
					body["rank"] = map[string]string{"after": "PUB-2"}
				}
				mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
				published, stop := api.ServerDepsForTest(mounted.Served).Events.Subscribe()
				defer stop()
				response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/v2/issues/PUB-1", body)
				apitest.RequireTaken(t, "write with a stored-project mismatch", response, http.StatusOK)
				if hidden && strings.Contains(response.Body.String(), related) {
					t.Fatalf("write disclosed the hidden related issue: %s", response.Body)
				}
				var sequence, last int
				if err := database.Pool.QueryRow(t.Context(), `select e.seq, i.last_seq from events e join issues i on i.key = e.issue_key where e.issue_key = $1 and e.type = $2`, related, eventType).Scan(&sequence, &last); err != nil || sequence != 1 || last != 1 {
					t.Fatalf("derived event sequence = %d, owner sequence = %d: %v", sequence, last, err)
				}
				seen := false
				for {
					select {
					case event := <-published:
						seen = seen || event.IssueKey != nil && *event.IssueKey == related && event.Type == eventType
					default:
						if seen == hidden {
							t.Errorf("derived event published = %t, hidden = %t", seen, hidden)
						}
						goto drained
					}
				}
			drained:
				if operation == "priority" || operation == "rank" {
					var payload model.IssueEventPayload
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = 'issue.updated'`, related).Scan(&payload); err != nil {
						t.Fatal(err)
					}
					if operation == "priority" && (payload.ResolvedPriority == nil || *payload.ResolvedPriority != 2 || !slices.Equal(payload.Ancestors, []string{"PUB-1"})) {
						t.Fatalf("derived priority event lost its value or ancestry: %+v", payload)
					}
					if operation == "rank" && (payload.Cause == nil || payload.Cause.Issue != "PUB-1" || !slices.Equal(payload.Changed, []string{"rank"})) {
						t.Fatalf("derived rank event lost its cause: %+v", payload)
					}
				}
			})
		}
	}
}

func TestP0ClearRefusalUsesTheSourcesStoredProject(t *testing.T) {
	for _, hidden := range []bool{true, false} {
		t.Run(fmt.Sprintf("hidden=%t", hidden), func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			parent, project := "PUB-10", "PRIV"
			if !hidden {
				parent, project = "PRIV-10", "PUB"
			}
			apitest.SeedIssueWriteRowIn(t, database, project, parent, "", "triage", "A", new(0))
			apitest.SeedIssueWriteRow(t, database, "PUB-1", parent, "triage", "B", new(1))
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			token := testserver.PersonalTokenOwnedBy(t, database, "bob", model.ScopePerson)
			before := apitest.ReadP0Issue(t, database, "PUB-1")
			response := mounted.Serve(t, apitest.BrokerRequest(t, http.MethodPatch, "/api/v2/issues/PUB-1", map[string]any{"priority": nil, "actor": apitest.SessionActor()}, "Bearer "+token, ""))
			apitest.RequireP0Refusal(t, response)
			apitest.RequireP0IssueKept(t, database, "PUB-1", before)
			if strings.Contains(response.Body.String(), parent) == hidden || hidden && !strings.Contains(response.Body.String(), "an ancestor") {
				t.Fatalf("P0 refusal used the source's prefix: %s", response.Body)
			}
		})
	}
}

func TestNeedsRemovalKeepsAuthorizedAndPublicControls(t *testing.T) {
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
			apitest.SeedIssueWriteRow(t, database, "PRIV-10", "", "triage", "B", nil)
			apitest.SeedExec(t, database, "hold a blocker for authorized removal", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10')`)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			if private {
				apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			}
			writer := "bob"
			if private {
				writer = "alice"
			}
			for _, version := range []string{"v1", "v2"} {
				if version == "v2" {
					apitest.SeedExec(t, database, "restore the authorized blocker", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10')`)
				}
				before := issueBoundaryRevisionOf(t, database, "PUB-1")
				response := testserver.IssueWriteRequest(t, mounted, writer, http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"needs_remove": []string{"PRIV-10"}})
				apitest.RequireTaken(t, "remove an authorized blocker", response, http.StatusOK)
				requireBlockerChange(t, writer, apitest.DecodeBody[blockerChangeAnswer](t, response), nil, nil, []string{"PRIV-10"})
				if apitest.CountRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1'`) != 0 || issueBoundaryRevisionOf(t, database, "PUB-1").events != before.events+1 {
					t.Fatal("authorized removal failed to delete and record its link")
				}
			}
		})
	}
}

type issueBoundaryRevision struct {
	row    string
	events int
}

func issueBoundaryRevisionOf(t *testing.T, database *store.Store, key string) issueBoundaryRevision {
	t.Helper()
	var revision issueBoundaryRevision
	if err := database.Pool.QueryRow(t.Context(), `select to_jsonb(i)::text, (select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).Scan(&revision.row, &revision.events); err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestHiddenNeedsRemovalsMatchMissingTargets(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, mixed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/mixed=%t", version, mixed), func(t *testing.T) {
				var twin blockerChangeAnswer
				var twinBody string
				var twinHeaders http.Header
				for _, target := range []string{"PRIV-10", "PRIV-999999"} {
					database := storetest.Open(t)
					apitest.SeedIssueWriteProjects(t, database)
					apitest.SeedIssueWriteRow(t, database, "PRIV-10", "", "triage", "A", nil)
					apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-10", "triage", "B", nil)
					apitest.SeedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
					apitest.SeedExec(t, database, "seed the twins' held blockers", `insert into issue_links (issue_key, kind, target_key) values ('PUB-1', 'blocked_by', 'PRIV-10'), ('PUB-1', 'blocked_by', 'PUB-2')`)
					mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
					apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
					before := issueBoundaryRevisionOf(t, database, "PUB-1")
					body := map[string]any{"needs_remove": []string{target}}
					wantLinks, wantRemoved, wantEvents := []string{"PUB-2"}, []string(nil), 0
					if mixed {
						body["needs_remove"], body["title"] = []string{target, "PUB-2"}, "A real visible edit"
						wantLinks, wantRemoved, wantEvents = nil, []string{"PUB-2"}, 1
					}
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", body)
					apitest.RequireTaken(t, "ignore an unseen or missing removal", response, http.StatusOK)
					answer := apitest.DecodeBody[blockerChangeAnswer](t, response)
					requireBlockerChange(t, target, answer, wantLinks, nil, wantRemoved)
					normalized := testserver.CompatibilityAnswer(t, core.ApiRouteForTest{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/{key}"}, response)
					if target == "PRIV-10" {
						twinBody = normalized
					} else if normalized != twinBody {
						t.Fatalf("hidden and missing HTTP answers differ: %s, %s", twinBody, normalized)
					}
					if target == "PRIV-10" {
						twinHeaders = response.Header().Clone()
					} else {
						for _, header := range []string{"ETag", "Last-Modified", "Cache-Control", "WWW-Authenticate", "Content-Type"} {
							if !slices.Equal(twinHeaders.Values(header), response.Header().Values(header)) {
								t.Fatalf("hidden and missing %s headers differ: %v, %v", header, twinHeaders.Values(header), response.Header().Values(header))
							}
						}
					}
					after := issueBoundaryRevisionOf(t, database, "PUB-1")
					if after.events-before.events != wantEvents || !mixed && after != before {
						t.Fatalf("removal changed the wrong revision: before %+v, after %+v", before, after)
					}
					if apitest.CountRows(t, database, `select count(*) from issue_links where issue_key = 'PUB-1' and target_key = 'PRIV-10'`) != 1 {
						t.Fatal("guessed removal deleted the hidden link")
					}
					if mixed {
						var payload model.IssueEventPayload
						if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PUB-1' and type = 'issue.updated'`).Scan(&payload); err != nil {
							t.Fatal(err)
						}
						if payload.Title != "A real visible edit" || !slices.Equal(payload.BlockedBy, []string{"PRIV-10"}) || !slices.Equal(payload.Ancestors, []string{"PRIV-10"}) {
							t.Fatalf("mixed edit lost full edges or ancestry: %+v", payload)
						}
					}
					if target == "PRIV-10" {
						twin = answer
					} else if answer.LastSeq != twin.LastSeq || !sameBlockerKeys(answer.BlockedBy, twin.BlockedBy) || string(answer.NeedsChange) != string(twin.NeedsChange) {
						t.Fatalf("hidden and missing twins differ: %+v, %+v", twin, answer)
					}
				}
			})
		}
	}
}

func publicIssueKeys(first, last int) []string {
	keys := make([]string, 0, last-first+1)
	for number := first; number <= last; number++ {
		keys = append(keys, fmt.Sprintf("PUB-%d", number))
	}
	return keys
}

func newBlockerWriteServer(t *testing.T, public int, private, unseen bool) (*store.Store, *testserver.RlsServer) {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PRIV-10", "", "triage", "B", nil)
	for _, key := range publicIssueKeys(2, public+3) {
		apitest.SeedIssueWriteRow(t, database, key, "", "triage", "C", nil)
	}
	held := publicIssueKeys(2, public+1)
	if private {
		held = append(held, "PRIV-10")
	}
	apitest.SeedExec(t, database, "hold the blockers", `insert into issue_links (issue_key, kind, target_key) select 'PUB-1', 'blocked_by', unnest($1::text[])`, held)
	apitest.SeedExec(t, database, "start every case at one rank revision", `update delivery_rank_issue_revisions set revision = 1 where issue_key = 'PUB-1'`)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	if unseen {
		apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	}
	return database, mounted
}

func requireStoredBlockers(t *testing.T, what string, database *store.Store, want ...string) {
	t.Helper()
	var stored []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(target_key), '{}') from issue_links where issue_key = 'PUB-1' and kind = 'blocked_by'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !sameBlockerKeys(stored, want) {
		t.Fatalf("%s: PUB-1 holds the blockers %v, want %v", what, stored, want)
	}
}

func requireBlockerLimitRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	if code, reason := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "BLOCKED_BY_INPUT" || reason != want {
		t.Fatalf("%s answered %d %s, want 400 BLOCKED_BY_INPUT %q", what, response.Code, response.Body, want)
	}
}

func TestHiddenNeedsRemovalsCannotMakeRoomPastTwenty(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database, mounted := newBlockerWriteServer(t, 19, true, true)
			patch := func(body map[string]any) *httptest.ResponseRecorder {
				return testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", body)
			}
			filled := patch(map[string]any{"needs_add": []string{"PUB-21"}})
			apitest.RequireTaken(t, "add the twentieth blocker that the writer sees", filled, http.StatusOK)
			requireBlockerChange(t, "the twentieth visible blocker", apitest.DecodeBody[blockerChangeAnswer](t, filled), publicIssueKeys(2, 21), []string{"PUB-21"}, nil)
			requireStoredBlockers(t, "after the twentieth visible blocker", database, append(publicIssueKeys(2, 21), "PRIV-10")...)
			before := issueBoundaryRevisionOf(t, database, "PUB-1")
			const over = "blocked_by is 1 over the 20-item limit (21/20)"
			for _, target := range []string{"PRIV-10", "PRIV-999999"} {
				requireBlockerLimitRefusal(t, "a removal of "+target+" beside a twenty-first blocker",
					patch(map[string]any{"needs_add": []string{"PUB-22"}, "needs_remove": []string{target}}), over)
			}
			requireBlockerLimitRefusal(t, "a list with a twenty-first blocker", patch(map[string]any{"blocked_by": publicIssueKeys(2, 22)}), over)
			if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
				t.Fatal("a refused twenty-first blocker changed the issue or its events")
			}
			replaced := patch(map[string]any{"needs_add": []string{"PUB-22"}, "needs_remove": []string{"PUB-2", "PRIV-10"}})
			apitest.RequireTaken(t, "replace a visible blocker at the limit", replaced, http.StatusOK)
			requireStoredBlockers(t, "after a visible replacement", database, append(publicIssueKeys(3, 22), "PRIV-10")...)
			cleared := patch(map[string]any{"blocked_by": []string{}})
			apitest.RequireTaken(t, "clear the blockers that the writer sees", cleared, http.StatusOK)
			requireStoredBlockers(t, "after the writer cleared the list", database, "PRIV-10")
		})
	}
}

func TestAFullBlockerListKeepsAHiddenBlockerWithoutASign(t *testing.T) {
	steps := []struct {
		name             string
		body             map[string]any
		visible, changed []string
	}{
		{"resend the visible list", map[string]any{"blocked_by": []string{"PUB-2", "PUB-3"}}, []string{"PUB-2", "PUB-3"}, nil},
		{"resend it beside a new title", map[string]any{"blocked_by": []string{"PUB-2", "PUB-3"}, "title": "A visible edit"}, []string{"PUB-2", "PUB-3"}, []string{"title"}},
		{"replace a visible blocker", map[string]any{"blocked_by": []string{"PUB-3", "PUB-4", "PUB-3"}}, []string{"PUB-3", "PUB-4"}, []string{"blocked_by"}},
		{"clear the list", map[string]any{"needs": []string{}}, nil, []string{"blocked_by"}},
		{"clear it again", map[string]any{"blocked_by": []string{}}, nil, nil},
	}
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			var twin []string
			for _, private := range []bool{true, false} {
				database, mounted := newBlockerWriteServer(t, 2, private, true)
				apitest.SeedExec(t, database, "end the hidden blocker, so that both twins may start alike", `update issues set status = 'done', closed_at = now() where key = 'PRIV-10'`)
				var hidden, transcript []string
				if private {
					hidden = []string{"PRIV-10"}
				}
				keep := func(method, pattern string, response *httptest.ResponseRecorder) {
					t.Helper()
					apitest.RequireTaken(t, method+" "+pattern, response, http.StatusOK)
					if strings.Contains(response.Body.String(), "PRIV-10") {
						t.Fatalf("%s %s names the hidden blocker: %s", method, pattern, response.Body)
					}
					transcript = append(transcript, testserver.CompatibilityAnswer(t, core.ApiRouteForTest{Method: method, Pattern: "/api/" + version + pattern}, response))
				}
				for _, step := range steps {
					before := issueBoundaryRevisionOf(t, database, "PUB-1")
					response := testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", step.body)
					keep(http.MethodPatch, "/issues/{key}", response)
					answer := apitest.DecodeBody[blockerChangeAnswer](t, response)
					transcript = append(transcript, fmt.Sprintf("%s: last_seq %d", step.name, answer.LastSeq))
					if !sameBlockerKeys(answer.BlockedBy, step.visible) || answer.Needs == nil || !sameBlockerKeys(*answer.Needs, step.visible) || len(answer.NeedsChange) != 0 {
						t.Fatalf("%s answered %+v, want the blockers %v and no needs_change", step.name, answer, step.visible)
					}
					requireStoredBlockers(t, step.name, database, slices.Concat(step.visible, hidden)...)
					after := issueBoundaryRevisionOf(t, database, "PUB-1")
					var payload model.IssueEventPayload
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = 'PUB-1' order by seq desc limit 1`).Scan(&payload); err != nil {
						t.Fatal(err)
					}
					if after.events != before.events+1 || !slices.Equal(payload.Changed, step.changed) || !sameBlockerKeys(payload.BlockedBy, slices.Concat(step.visible, hidden)) {
						t.Fatalf("%s stored %d events, the last with changed %v and blocked_by %v, want one with %v and %v",
							step.name, after.events-before.events, payload.Changed, payload.BlockedBy, step.changed, slices.Concat(step.visible, hidden))
					}
				}
				keep(http.MethodGet, "/issues/{key}", testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/"+version+"/issues/PUB-1", nil))
				keep(http.MethodGet, "/issues/{key}/events", testserver.IssueWriteRequest(t, mounted, "bob", http.MethodGet, "/api/"+version+"/issues/PUB-1/events", nil))
				if !private {
					for index, got := range transcript {
						if got != twin[index] {
							t.Fatalf("the writer can tell the hidden blocker: with it\n%s\nwithout it\n%s", twin[index], got)
						}
					}
					continue
				}
				twin = transcript
				inside := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodGet, "/api/"+version+"/issues/PUB-1/events", nil)
				apitest.RequireTaken(t, "read the events as a person who sees the blocker", inside, http.StatusOK)
				if !strings.Contains(inside.Body.String(), "PRIV-10") {
					t.Fatalf("the events lost the kept blocker for a person who sees it: %s", inside.Body)
				}
				removed := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{"blocked_by": []string{}})
				apitest.RequireTaken(t, "clear the list as a person who sees the blocker", removed, http.StatusOK)
				requireStoredBlockers(t, "after a person who sees the blocker cleared the list", database)
			}
		})
	}
}

func TestAHeldHiddenBlockerInAListAnswersAsAMissingOne(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database, mounted := newBlockerWriteServer(t, 20, true, true)
			seen := publicIssueKeys(2, 21)
			before := issueBoundaryRevisionOf(t, database, "PUB-1")
			for _, list := range []struct {
				field string
				named []string
			}{
				{"blocked_by", nil}, {"blocked_by", seen[:1]}, {"blocked_by", seen}, {"needs_add", nil}, {"needs_add", seen}, {"needs_remove", seen},
			} {
				write := func(target string) *httptest.ResponseRecorder {
					return testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{list.field: slices.Concat(list.named, []string{target})})
				}
				hidden := write("PRIV-10")
				requireEquivalentIssueWrite(t, hidden, write("PRIV-999999"), "PRIV-10")
				if code, _ := testserver.RefusalOf(t, hidden); hidden.Code != http.StatusBadRequest || code != "BLOCKED_BY_INPUT" {
					t.Fatalf("%s with %d visible blockers and a hidden one answered %d %s", list.field, len(list.named), hidden.Code, hidden.Body)
				}
			}
			if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
				t.Fatal("a refused list changed the issue or its events")
			}
			requireStoredBlockers(t, "after the refused lists", database, append(seen, "PRIV-10")...)
		})
	}
}

func TestABlockerWriteThatAddsNoneIsNeverRefusedForTheLimit(t *testing.T) {
	const over = "blocked_by is 1 over the 20-item limit (21/20)"
	for _, version := range []string{"v1", "v2"} {
		for person, unseen := range map[string]bool{"alice": true, "bob": false} {
			t.Run(fmt.Sprintf("%s/private=%t", version, unseen), func(t *testing.T) {
				database, mounted := newBlockerWriteServer(t, 22, true, unseen)
				held := append(publicIssueKeys(2, 23), "PRIV-10")
				patch := func(body map[string]any) *httptest.ResponseRecorder {
					return testserver.IssueWriteRequest(t, mounted, person, http.MethodPatch, "/api/"+version+"/issues/PUB-1", body)
				}
				apitest.RequireTaken(t, "remove one of twenty-three blockers", patch(map[string]any{"needs_remove": held[:1]}), http.StatusOK)
				requireStoredBlockers(t, "after the removal of one", database, held[1:]...)
				kept := held[2:]
				dropped := patch(map[string]any{"blocked_by": kept})
				apitest.RequireTaken(t, "drop one of twenty-two blockers with a full list", dropped, http.StatusOK)
				if answer := apitest.DecodeBody[blockerChangeAnswer](t, dropped); !sameBlockerKeys(answer.BlockedBy, kept) {
					t.Fatalf("the shorter list answered %v, want %v", answer.BlockedBy, kept)
				}
				requireStoredBlockers(t, "after the shorter list", database, kept...)
				before := issueBoundaryRevisionOf(t, database, "PUB-1")
				apitest.RequireTaken(t, "add a held blocker over the limit", patch(map[string]any{"needs_add": kept[:1]}), http.StatusOK)
				requireBlockerLimitRefusal(t, "a list that swaps a blocker over the limit",
					patch(map[string]any{"blocked_by": append(slices.Clone(kept[1:]), "PUB-24")}), over)
				requireBlockerLimitRefusal(t, "a merge that swaps a blocker over the limit",
					patch(map[string]any{"needs_add": []string{"PUB-24"}, "needs_remove": kept[:1]}), over)
				if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
					t.Fatal("a merge that moves no blocker or a refused write changed the issue or its events")
				}
				apitest.RequireTaken(t, "resend a list over the limit with a key twice", patch(map[string]any{"blocked_by": append(slices.Clone(kept), kept[0])}), http.StatusOK)
				requireStoredBlockers(t, "after the resent list", database, kept...)
				removed := patch(map[string]any{"needs_remove": kept})
				apitest.RequireTaken(t, "remove twenty-one held blockers at once", removed, http.StatusOK)
				requireBlockerChange(t, "the removal of every blocker", apitest.DecodeBody[blockerChangeAnswer](t, removed), nil, nil, kept)
				requireStoredBlockers(t, "after the removal of every blocker", database)
			})
		}
	}
}

func TestALongBlockerListIsRefusedFirstWhereNoIssueHoldsMore(t *testing.T) {
	const over = "is 1 over the 20-item limit (21/20)"
	database, mounted := newBlockerWriteServer(t, 20, false, false)
	held := publicIssueKeys(2, 21)
	before := issueBoundaryRevisionOf(t, database, "PUB-1")
	for name, keys := range map[string][]string{
		"one more":                      append(slices.Clone(held), "PUB-22"),
		"every held blocker, one twice": append(slices.Clone(held), held[0]),
	} {
		for _, version := range []string{"v1", "v2"} {
			for _, field := range []string{"blocked_by", "needs_add", "needs_remove"} {
				t.Run(name+"/"+version+"/"+field, func(t *testing.T) {
					requireBlockerLimitRefusal(t, "a list of twenty-one beside a missing parent",
						testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/"+version+"/issues/PUB-1", map[string]any{field: keys, "parent": "PUB-999"}), field+" "+over)
				})
			}
		}
	}
	if after := issueBoundaryRevisionOf(t, database, "PUB-1"); after != before {
		t.Fatal("a refused list changed the issue or its events")
	}
}

func TestListedIssuePrechecksUseOnlyTheAdmittedWriteViewer(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.PrivateTestProject}, Settle: time.Hour})
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
			root := rig.Issue(t, apitest.PrivateTestProject, "Listed Legion parent", map[string]any{"labels": []string{"legion"}})
			key := rig.Issue(t, apitest.PrivateTestProject, "Listed child with pending work", map[string]any{"parent": root, "spec": "Context\n"})
			read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
			issue := apitest.DecodeBody[model.Issue](t, read)
			if _, err := apitest.ReplaceDocumentText(rig.Database, rig.Deps.Docs, issue.PrimaryArtifactID, "Context\n\n:::ask{#listed-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
				t.Fatal(err)
			}
			repo := "o/" + strings.Repeat("r", 36)
			own := core.RepoLabelPrefixForTest + repo
			apitest.SeedExec(t, rig.Database, "retain the import's own long repository label", `update issues set labels = $2 where key = $1`, key, []string{own, "before"})
			apitest.SeedExec(t, rig.Database, "retain the matching imported issue link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, key, "https://github.com/"+repo+"/issues/1")
			rig.MakePrivate(t)
			token := rig.NamingTokenOf(apitest.UnlistedPerson)
			before := issueBoundaryRevisionOf(t, rig.Database, key)
			versions := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID)
			refused := rig.Send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"status": "done", "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}})
			requireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED", "done")
			if after := issueBoundaryRevisionOf(t, rig.Database, key); after != before || apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID) != versions {
				t.Fatal("refused listed close settled the document or changed the issue")
			}
			replacement := []string{own, "after"}
			accepted := rig.Send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"labels": replacement, "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}})
			apitest.RequireTaken(t, "retain the admitted issue's own long repo label", accepted, http.StatusOK)
			if got := apitest.DecodeBody[model.Issue](t, accepted).Labels; !slices.Equal(got, replacement) {
				t.Fatalf("replacement labels = %v, want %v", got, replacement)
			}
			invalid := rig.Send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"labels": []string{own, strings.Repeat("x", 41)}, "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}})
			apitest.RequireRefused(t, invalid, http.StatusBadRequest, "LABELS_INPUT")
			apitest.RequireTaken(t, "admitted write does not widen an ordinary read", rig.Send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
		t.Run(version+"/p0-precheck", func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
			parent := rig.Issue(t, apitest.PrivateTestProject, "Listed priority source", map[string]any{"priority": 0})
			key := rig.Issue(t, apitest.PrivateTestProject, "Listed priority child", map[string]any{"parent": parent, "priority": 1, "spec": "Context\n"})
			read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
			issue := apitest.DecodeBody[model.Issue](t, read)
			if _, err := apitest.ReplaceDocumentText(rig.Database, rig.Deps.Docs, issue.PrimaryArtifactID, "Context\n\n:::ask{#listed-p0 urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
				t.Fatal(err)
			}
			rig.MakePrivate(t)
			token := rig.NamingTokenOf(apitest.UnlistedPerson)
			before := issueBoundaryRevisionOf(t, rig.Database, key)
			versions := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID)
			response := rig.Send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"status": "done", "priority": nil, "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession}})
			apitest.RequireP0Refusal(t, response)
			if after := issueBoundaryRevisionOf(t, rig.Database, key); after != before || apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID) != versions {
				t.Fatal("refused listed P0 close settled the document or changed the issue")
			}
			apitest.RequireTaken(t, "P0 precheck does not widen an ordinary read", rig.Send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
	}
}

func TestListedNeedsRemovalUsesItsAdmittedProject(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		for _, field := range []string{"needs_remove", "blocked_by"} {
			t.Run(version+"/"+field, func(t *testing.T) {
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
				testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
				target := rig.Issue(t, apitest.PrivateTestProject, "A listed blocker", nil)
				key := rig.Issue(t, apitest.PrivateTestProject, "Its listed blocked issue", map[string]any{"blocked_by": []string{target}})
				rig.MakePrivate(t)
				token := rig.NamingTokenOf(apitest.UnlistedPerson)
				list := []string{}
				if field == "needs_remove" {
					list = []string{target}
				}
				response := rig.Send(t, token, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{
					field: list, "actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession},
				})
				apitest.RequireTaken(t, "remove the blocker through the admitted write", response, http.StatusOK)
				if field == "needs_remove" {
					requireBlockerChange(t, "listed-project removal", apitest.DecodeBody[blockerChangeAnswer](t, response), nil, nil, []string{target})
				}
				if apitest.CountRows(t, rig.Database, `select count(*) from issue_links where issue_key = $1`, key) != 0 {
					t.Fatal("admitted removal retained its authorized blocker")
				}
				apitest.RequireTaken(t, "removal admission does not widen ordinary reads", rig.Send(t, token, http.MethodGet, "/api/v1/issues/"+target, nil), http.StatusNotFound)
			})
		}
	}
}

func TestListedAskCreateChecksItsAdmittedProject(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
			key := rig.Issue(t, apitest.PrivateTestProject, "A listed issue", nil)
			rig.MakePrivate(t)
			token := rig.NamingTokenOf(apitest.UnlistedPerson)
			response := rig.Send(t, token, http.MethodPost, "/api/"+version+"/issues/"+key+"/asks", map[string]any{
				"question": "Which harbor light fails first?", "options": []map[string]any{{"label": "North"}, {"label": "South"}},
				"actor": model.Actor{Kind: "session", ID: apitest.BrokerTestSession},
			})
			apitest.RequireTaken(t, "ask on the admitted issue", response, http.StatusCreated)
			got := apitest.DecodeBody[struct {
				Advice struct {
					Suggestions displaymodel.Suggestions `json:"suggestions"`
				} `json:"advice"`
			}](t, response).Advice.Suggestions
			if got.Outcome != core.RelatedNoneForTest {
				t.Fatalf("the admitted ask's related check = %+v, want %s", got, core.RelatedNoneForTest)
			}
			apitest.RequireTaken(t, "ask admission does not widen ordinary reads", rig.Send(t, token, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
		})
	}
}

func TestListedWritesFindTheirAdmittedIssue(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	key := rig.Issue(t, apitest.PrivateTestProject, "A listed issue to write under", nil)
	rig.MakePrivate(t)
	listed := rig.NamingTokenOf(apitest.UnlistedPerson)
	unlisted := "the unlisted person's own token"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Person, answer.ProjectScope, answer.Projects = apitest.UnlistedPerson, ciphertoken.ProjectScopePerson, nil
	rig.Broker.Says(unlisted, answer)
	actor := model.Actor{Kind: "session", ID: apitest.BrokerTestSession}
	text := func(fields map[string]any) map[string]any {
		body := map[string]any{"actor": actor, "body": "A note for the harbor crew."}
		maps.Copy(body, fields)
		return body
	}
	for _, write := range []struct {
		method, version, path string
		body                  map[string]any
		status                int
	}{
		{http.MethodPost, "v1", "/comments", text(nil), http.StatusForbidden},
		{http.MethodPost, "v2", "/comments", text(nil), http.StatusForbidden},
		{http.MethodPost, "v1", "/messages", text(nil), http.StatusCreated},
		{http.MethodPost, "v2", "/messages", text(nil), http.StatusCreated},
		{http.MethodPost, "v1", "/asks", text(map[string]any{"question": "Which harbor light fails first?"}), http.StatusCreated},
		{http.MethodPost, "v1", "/handoffs/test", text(map[string]any{"body": `{"tested":"H1"}`}), http.StatusCreated},
		{http.MethodPost, "v2", "/handoffs", text(map[string]any{"phase": "test", "body": `{"tested":"H2"}`}), http.StatusCreated},
		{http.MethodPost, "v1", "/constraints", map[string]any{"actor": actor, "standard": "RFC 9110", "reference": "section 9.2.2"}, http.StatusCreated},
		{http.MethodPost, "v1", "/artifacts", nil, http.StatusNotFound},
		{http.MethodPost, "v2", "/artifacts", nil, http.StatusNotFound},
		{http.MethodDelete, "v1", "/subscribers/" + apitest.BrokerTestSession, nil, http.StatusNotFound},
		{http.MethodDelete, "v2", "/subscribers/" + apitest.BrokerTestSession, nil, http.StatusNotFound},
	} {
		t.Run(write.version+write.path, func(t *testing.T) {
			send := func(token, issue string) *httptest.ResponseRecorder {
				path := "/api/" + write.version + "/issues/" + issue + write.path
				if write.path == "/artifacts" {
					return rig.Serve(rig.Caller.PresentingUpload(t, path, token, write.version+".png", "image/png", apitest.PngBytes(write.version)))
				}
				return rig.Send(t, token, write.method, path, write.body)
			}
			missing := apitest.PrivateTestProject + "-999999"
			before := rig.Written(t, key)
			hidden, absent := send(unlisted, key), send(unlisted, missing)
			if hidden.Code != http.StatusNotFound || hidden.Code != absent.Code ||
				strings.ReplaceAll(hidden.Body.String(), key, "KEY") != strings.ReplaceAll(absent.Body.String(), missing, "KEY") {
				t.Errorf("under an issue the caller cannot see: %d %s, and under a missing one %d %s; want one 404 for both",
					hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
			}
			if after := rig.Written(t, key); after != before {
				t.Errorf("the refused write changed %s to %s", before, after)
			}
			apitest.RequireTaken(t, "under the issue of the project the token lists, as main answers it", send(listed, key), write.status)
		})
	}
	apitest.RequireTaken(t, "the admitted writes do not widen an ordinary read", rig.Send(t, listed, http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
}
