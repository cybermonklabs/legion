//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func keptRelationshipRequest(t *testing.T, rig *testserver.PrivateProjectRig, authorized bool, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if authorized {
		text, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request = httptest.NewRequest(method, path, bytes.NewReader(text))
		request.Header = apitest.AsUser(apitest.BrokerTestPerson)
		request.Header.Set("Content-Type", "application/json")
	} else {
		request = rig.Caller.Presenting(t, method, path, apitest.ScopedToken, body)
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return rig.Serve(request)
}

func requireNoEligibility(t *testing.T, issue []byte) {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(issue, &members); err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"eligible", "unmet_blockers"} {
		if value, held := members[member]; held {
			t.Errorf("a /api/v1 answer holds %s %s, want no such member: %s", member, value, issue)
		}
	}
}

func requireKeptRelationshipIssue(t *testing.T, version string, before, after []byte, want []string, unkeyedNoOp bool) {
	t.Helper()
	var original, projected map[string]json.RawMessage
	if err := json.Unmarshal(before, &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(after, &projected); err != nil {
		t.Fatal(err)
	}
	requireIssueWaits(t, "the kept reply", projected, want)
	for _, field := range []string{"parent", "priority_from"} {
		if string(projected[field]) != "null" {
			t.Errorf("the kept reply still names its hidden %s: %s", field, after)
		}
	}
	var issue model.Issue
	if err := json.Unmarshal(after, &issue); err != nil {
		t.Fatal(err)
	}
	if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 {
		t.Errorf("the kept reply lost its inherited priority: %s", after)
	}
	var first model.Issue
	if err := json.Unmarshal(before, &first); err != nil {
		t.Fatal(err)
	}
	if version == "v1" {
		for _, body := range [][]byte{before, after} {
			requireNoEligibility(t, body)
		}
	} else {
		if first.Eligible == nil || *first.Eligible || len(first.UnmetBlockers) <= len(want) {
			t.Fatalf("the first reply names no unmet blocker beside %v, so it has none to hide: %s", want, before)
		}
		if !sameBlockerKeys(issue.UnmetBlockers, want) {
			t.Errorf("the kept reply names the unmet blockers %v, want those that its caller sees, %v", issue.UnmetBlockers, want)
		}
	}
	for field, value := range original {
		switch field {
		case "parent", "priority_from", "blocked_by", "needs", "unmet_blockers", "components", "needs_change":
			continue
		case "write_recipients":
			if unkeyedNoOp {
				continue
			}
		}
		if !bytes.Equal(projected[field], value) {
			t.Errorf("the projection changed the cached bytes of %s: got %s, want %s", field, projected[field], value)
		}
	}
	var originalComponents, projectedComponents map[string]json.RawMessage
	if err := json.Unmarshal(original["components"], &originalComponents); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(projected["components"], &projectedComponents); err != nil {
		t.Fatal(err)
	}
	for field, value := range originalComponents {
		if field != "inherited_from" && !bytes.Equal(projectedComponents[field], value) {
			t.Errorf("the projection changed the cached component %s: got %s, want %s", field, projectedComponents[field], value)
		}
	}
}

func TestKeptIssueRepliesFilterRelationshipsMadePrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			parent := rig.Issue(t, apitest.PrivateTestProject, "Priority parent that becomes private", map[string]any{"priority": 1})
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Dependency that becomes private", nil)
			visible := rig.Issue(t, apitest.BrokerTestProject, "Dependency that stays visible", nil)
			type kept struct {
				name, method, path, key, issue string
				body                           map[string]any
				authorized                     bool
				initial                        *httptest.ResponseRecorder
				reclaimed                      *model.IssueClaim
			}
			var replies []kept
			keys := []string{parent, hidden, visible}
			for _, operation := range []string{"create", "patch", "claim", "release", "status change"} {
				for _, authorized := range []bool{true, false} {
					name := fmt.Sprintf("%s authorized=%t", operation, authorized)
					fields := map[string]any{"parent": parent, "needs": []string{hidden, visible}, "labels": []string{"retained"}}
					call := kept{name: name, authorized: authorized, key: uuid.NewString(), method: http.MethodPost}
					base := "/api/" + version + "/issues"
					if operation == "create" {
						call.path, call.body = base, fields
						fields["project"], fields["title"], fields["force"] = apitest.BrokerTestProject, name, true
					} else {
						if operation == "patch" {
							fields["needs"] = []string{visible}
						}
						issue := rig.Issue(t, apitest.BrokerTestProject, name, fields)
						keys = append(keys, issue)
						call.path, call.body = base+"/"+issue, map[string]any{}
						switch operation {
						case "patch":
							call.method, call.body = http.MethodPatch, map[string]any{"title": "Renamed " + name, "needs_add": []string{hidden}}
						case "claim", "release":
							call.path += "/claim"
							if operation == "release" {
								apitest.RequireTaken(t, "claim before the keyed release", keptRelationshipRequest(t, rig, authorized, http.MethodPost, "/api/v1/issues/"+issue+"/claim", uuid.NewString(), map[string]any{}), http.StatusOK)
								call.method = http.MethodDelete
							} else if version == "v2" {
								call.method = http.MethodPut
							}
						case "status change":
							call.body = map[string]any{"status": "in_progress", "include_children": true}
							if version == "v1" {
								call.path += "/status-change"
							} else {
								call.method = http.MethodPatch
							}
						}
					}
					call.initial = keptRelationshipRequest(t, rig, authorized, call.method, call.path, call.key, call.body)
					status := http.StatusOK
					if operation == "create" {
						status = http.StatusCreated
					}
					apitest.RequireTaken(t, "keep "+name, call.initial, status)
					if operation == "create" {
						keys = append(keys, apitest.DecodeBody[model.Issue](t, call.initial).Key)
					}
					original := call.initial.Body.Bytes()
					if operation == "status change" {
						original = apitest.DecodeBody[map[string]json.RawMessage](t, call.initial)["issue"]
					}
					var issue model.Issue
					if err := json.Unmarshal(original, &issue); err != nil {
						t.Fatal(err)
					}
					if issue.Parent == nil || *issue.Parent != parent || !slices.Contains(issue.Needs, hidden) || !slices.Contains(issue.Needs, visible) {
						t.Fatalf("the public reply lacks the relationships under test: %s", call.initial.Body)
					}
					call.issue = issue.Key
					if operation == "release" {
						var released bool
						if err := rig.Database.Pool.QueryRow(t.Context(), `select claimed_by is null and claimed_at is null
							and (select count(*) from events where issue_key = $1 and type = 'issue.released') = 1
							from issues where key = $1`, issue.Key).Scan(&released); err != nil || !released || issue.Claim != nil {
							t.Fatalf("the initial release did not clear its stored claim exactly once: %s, err %v", call.initial.Body, err)
						}
						if version == "v2" {
							reclaimed := keptRelationshipRequest(t, rig, authorized, http.MethodPut, call.path, uuid.NewString(), map[string]any{})
							apitest.RequireTaken(t, "reclaim after the keyed release", reclaimed, http.StatusOK)
							call.reclaimed = apitest.DecodeBody[model.Issue](t, reclaimed).Claim
							if call.reclaimed == nil {
								t.Fatalf("the later claim was not established: %s", reclaimed.Body)
							}
						}
					}
					replies = append(replies, call)
				}
			}
			rig.MakePrivate(t)
			before := rig.Written(t, keys...)
			for _, call := range replies {
				t.Run(call.name, func(t *testing.T) {
					replayed := keptRelationshipRequest(t, rig, call.authorized, call.method, call.path, call.key, call.body)
					apitest.RequireTaken(t, "repeat the issue write", replayed, call.initial.Code)
					unkeyedNoOp := version == "v1" && call.method == http.MethodDelete
					if unkeyedNoOp {
						if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
							t.Fatalf("the unkeyed v1 release reported a replay: %s", replayed.Body)
						}
						recipients := apitest.DecodeBody[struct {
							Recipients *model.WriteRecipients `json:"write_recipients"`
						}](t, replayed).Recipients
						if recipients == nil || !recipients.Known || len(recipients.Items) != 0 || len(recipients.EventIDs) != 0 {
							t.Fatalf("the unkeyed v1 no-op release reported recipients %+v, want a known empty audience", recipients)
						}
					} else if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
						t.Fatalf("the request ran instead of replaying: %s", replayed.Body)
					}
					if call.reclaimed != nil {
						var stored model.IssueClaim
						if err := rig.Database.Pool.QueryRow(t.Context(), `select claimed_by, claimed_at from issues where key = $1`, call.issue).
							Scan(&stored.Actor, &stored.At); err != nil || !stored.Actor.SameAs(call.reclaimed.Actor) || !stored.At.Equal(call.reclaimed.At) {
							t.Fatalf("replaying the release changed the newer stored claim: got %+v, want %+v, err %v", stored, call.reclaimed, err)
						}
					}
					if call.authorized {
						if unkeyedNoOp {
							got := apitest.DecodeBody[map[string]json.RawMessage](t, replayed)
							want := apitest.DecodeBody[map[string]json.RawMessage](t, call.initial)
							delete(got, "write_recipients")
							delete(want, "write_recipients")
							for field, value := range want {
								if !bytes.Equal(got[field], value) {
									t.Errorf("the authorized v1 release repeat changed %s: got %s, want %s", field, got[field], value)
								}
							}
							if len(got) != len(want) {
								t.Errorf("the authorized v1 release repeat changed top-level fields: got %d, want %d", len(got), len(want))
							}
						} else if !bytes.Equal(replayed.Body.Bytes(), call.initial.Body.Bytes()) {
							t.Errorf("the authorized replay changed cached bytes: got %s, want %s", replayed.Body, call.initial.Body)
						}
						return
					}
					for _, key := range []string{parent, hidden} {
						if strings.Contains(replayed.Body.String(), key) {
							t.Errorf("the kept reply disclosed hidden relationship %s: %s", key, replayed.Body)
						}
					}
					original, projected := call.initial.Body.Bytes(), replayed.Body.Bytes()
					if strings.HasPrefix(call.name, "status change") {
						full := apitest.DecodeBody[map[string]json.RawMessage](t, call.initial)
						got := apitest.DecodeBody[map[string]json.RawMessage](t, replayed)
						original, projected = full["issue"], got["issue"]
						var oldEntries, entries []json.RawMessage
						if err := json.Unmarshal(full["changed"], &oldEntries); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(got["changed"], &entries); err != nil || len(entries) != 1 || len(oldEntries) != 1 {
							t.Fatalf("the kept status reply lost its committed entry: %s, err %v", replayed.Body, err)
						}
						var oldEntry, entry map[string]json.RawMessage
						if err := json.Unmarshal(oldEntries[0], &oldEntry); err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(entries[0], &entry); err != nil {
							t.Fatal(err)
						}
						if string(entry["parent"]) != "null" || !bytes.Equal(entry["key"], oldEntry["key"]) {
							t.Errorf("the kept status entry lost its identity or exposed its parent: %s", entries[0])
						}
						for field, value := range oldEntry {
							if field != "parent" && field != "issue" && !bytes.Equal(entry[field], value) {
								t.Errorf("the projection changed the cached status entry %s: got %s, want %s", field, entry[field], value)
							}
						}
						requireKeptRelationshipIssue(t, version, oldEntry["issue"], entry["issue"], []string{visible}, false)
					}
					requireKeptRelationshipIssue(t, version, original, projected, []string{visible}, unkeyedNoOp)
					if strings.HasPrefix(call.name, "patch") {
						change := apitest.DecodeBody[core.IssuePatchAnswerForTest](t, replayed).NeedsChange
						if change == nil || len(change.Added) != 0 || len(change.Removed) != 0 {
							t.Errorf("the kept patch disclosed its now-private dependency change: %s", replayed.Body)
						}
					}
				})
			}
			if after := rig.Written(t, keys...); after != before {
				t.Errorf("replaying changed stored issues or repeated write effects: before %s, after %s", before, after)
			}
		})
	}
}

func TestKeptStatusChangeRepliesOmitChildrenMadePrivate(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			blocker := rig.Issue(t, apitest.PrivateTestProject, "Dependency of the changed children", nil)
			visibleBlocker := rig.Issue(t, apitest.BrokerTestProject, "Visible dependency of the changed children", nil)
			type kept struct {
				authorized                        bool
				named, hidden, visible, path, key string
				initial                           *httptest.ResponseRecorder
			}
			var replies []kept
			keys := []string{blocker, visibleBlocker}
			body := map[string]any{"status": "todo", "include_children": true}
			for _, authorized := range []bool{true, false} {
				named := rig.Issue(t, apitest.BrokerTestProject, "Visible root", map[string]any{"priority": 1})
				hidden := rig.Issue(t, apitest.PrivateTestProject, "Child title that must disappear", map[string]any{"parent": named})
				visible := rig.Issue(t, apitest.BrokerTestProject, "Child title that must remain", map[string]any{"parent": named, "needs": []string{blocker, visibleBlocker}})
				keys = append(keys, named, hidden, visible)
				method, path := http.MethodPost, "/api/v1/issues/"+named+"/status-change"
				if version == "v2" {
					method, path = http.MethodPatch, "/api/v2/issues/"+named
				}
				key := uuid.NewString()
				initial := keptRelationshipRequest(t, rig, authorized, method, path, key, body)
				apitest.RequireTaken(t, "keep the child status changes", initial, http.StatusOK)
				answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, initial)
				if len(answer.Changed) != 3 || !slices.ContainsFunc(answer.Changed, func(entry core.StatusChangeEntryForTest) bool {
					return entry.Key == hidden && entry.Issue != nil && entry.Issue.Title == "Child title that must disappear"
				}) {
					t.Fatalf("the original reply lacks its changed child identity and title: %s", initial.Body)
				}
				replies = append(replies, kept{authorized, named, hidden, visible, path, key, initial})
			}
			rig.MakePrivate(t)
			before := rig.Written(t, keys...)
			for _, call := range replies {
				method := http.MethodPost
				if version == "v2" {
					method = http.MethodPatch
				}
				replayed := keptRelationshipRequest(t, rig, call.authorized, method, call.path, call.key, body)
				apitest.RequireTaken(t, "replay the child status changes", replayed, http.StatusOK)
				if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
					t.Fatalf("the child changes did not replay: %s", replayed.Body)
				}
				if call.authorized {
					if !bytes.Equal(replayed.Body.Bytes(), call.initial.Body.Bytes()) {
						t.Errorf("the authorized child replay changed cached bytes: got %s, want %s", replayed.Body, call.initial.Body)
					}
					continue
				}
				for _, hidden := range []string{call.hidden, blocker, "Child title that must disappear"} {
					if strings.Contains(replayed.Body.String(), hidden) {
						t.Errorf("the kept status reply disclosed %q: %s", hidden, replayed.Body)
					}
				}
				answer := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, replayed)
				if answer.Issue.Key != call.named || len(answer.Changed) != 2 {
					t.Fatalf("the kept status reply lost visible changes: %s", replayed.Body)
				}
				for _, key := range []string{call.named, call.visible} {
					index := slices.IndexFunc(answer.Changed, func(entry core.StatusChangeEntryForTest) bool { return entry.Key == key })
					if index < 0 || answer.Changed[index].Issue == nil || answer.Changed[index].Issue.Status != "todo" {
						t.Fatalf("the kept status reply lost the committed issue %s: %s", key, replayed.Body)
					}
					entry := answer.Changed[index]
					if key == call.visible && (entry.Parent == nil || *entry.Parent != call.named || entry.Issue.Title != "Child title that must remain" ||
						!slices.Equal(entry.Issue.Needs, []string{visibleBlocker}) || !slices.Equal(entry.Issue.BlockedBy, []string{visibleBlocker}) ||
						entry.Issue.ResolvedPriority == nil || *entry.Issue.ResolvedPriority != 1) {
						t.Errorf("the kept child entry lost its visible parent, title, dependency or inherited priority: %s", replayed.Body)
					}
				}
			}
			if after := rig.Written(t, keys...); after != before {
				t.Errorf("replaying repeated child status effects: before %s, after %s", before, after)
			}
		})
	}
}

func TestKeptIssueRepliesOmitUnverifiedRelationshipArrays(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		version      string
		statusChange bool
	}{{"v1", false}, {"v1", true}, {"v2", false}, {"v2", true}} {
		version, statusChange := form.version, form.statusChange
		t.Run(fmt.Sprintf("%s status_change=%t", version, statusChange), func(t *testing.T) {
			lost := &apitest.FailingStatement{Marker: "select k.key from unnest($1::text[]) with ordinality"}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: lost})
			parent := rig.Issue(t, apitest.PrivateTestProject, "Unverified priority parent", map[string]any{"priority": 1})
			hidden := rig.Issue(t, apitest.PrivateTestProject, "Unverified hidden dependency", nil)
			visible := rig.Issue(t, apitest.BrokerTestProject, "Unverified visible dependency", nil)
			issue := rig.Issue(t, apitest.BrokerTestProject, "Committed issue", map[string]any{"parent": parent, "needs": []string{hidden, visible}})
			method, path, body := http.MethodPatch, "/api/"+version+"/issues/"+issue, map[string]any{"title": "Committed renamed issue"}
			if statusChange {
				body = map[string]any{"status": "in_progress", "include_children": true}
				if version == "v1" {
					method, path = http.MethodPost, path+"/status-change"
				}
			}
			key := uuid.NewString()
			initial := keptRelationshipRequest(t, rig, false, method, path, key, body)
			apitest.RequireTaken(t, "keep the committed answer", initial, http.StatusOK)
			if !strings.Contains(initial.Body.String(), hidden) || !strings.Contains(initial.Body.String(), visible) {
				t.Fatalf("the original reply lacks the dependencies under test: %s", initial.Body)
			}
			rig.MakePrivate(t)
			before, failures := rig.Written(t, issue), lost.Failed.Load()
			replayed := keptRelationshipRequest(t, rig, false, method, path, key, body)
			apitest.RequireTaken(t, "replay without unverified relationships", replayed, http.StatusOK)
			if replayed.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
				t.Fatalf("the committed answer did not replay: %s", replayed.Body)
			}
			if lost.Failed.Load() == failures {
				t.Fatal("the relationship visibility query did not encounter the injected failure")
			}
			for _, key := range []string{parent, hidden, visible} {
				if strings.Contains(replayed.Body.String(), key) {
					t.Errorf("the kept reply disclosed unverified relationship %s: %s", key, replayed.Body)
				}
			}
			original, projected := initial.Body.Bytes(), replayed.Body.Bytes()
			if statusChange {
				original = apitest.DecodeBody[map[string]json.RawMessage](t, initial)["issue"]
				projected = apitest.DecodeBody[map[string]json.RawMessage](t, replayed)["issue"]
				changed := apitest.DecodeBody[core.StatusChangeAnswerForTest](t, replayed).Changed
				if len(changed) != 1 || changed[0].Key != issue || changed[0].Parent != nil || changed[0].Issue == nil ||
					len(changed[0].Issue.Needs) != 0 || len(changed[0].Issue.BlockedBy) != 0 {
					t.Errorf("the kept reply's changed entries are not the answered issue alone, without its relationships: %s", replayed.Body)
				}
			}
			requireKeptRelationshipIssue(t, version, original, projected, []string{}, false)
			if after := rig.Written(t, issue); after != before {
				t.Errorf("the failed visibility lookup repeated a committed write: before %s, after %s", before, after)
			}
		})
	}
}

func TestARecoveredAdmissionNamesTheBlockersItsReaderSees(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			target, hidden := rig.Issue.Key, rig.RouteTour.Issue(t).Key
			inProject := func(beside, title string) string {
				return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create "+title, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": core.LegionProjectOfForTest(beside), "title": title, "force": true}, "alice"), http.StatusCreated)).Key
			}
			visible, hiddenOpen, visibleOpen := inProject(target, "A closed blocker"), inProject(hidden, "An open blocker beside the hidden one"), inProject(target, "An open blocker")
			apitest.SeedExec(t, rig.Database, "close the blockers of the eligible issue", `update issues set status = 'done', closed_at = now() where key = any($1)`, []string{hidden, visible})
			testserver.WriteRule7Issue(t, rig, target, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{hidden, visible}})
			sequence, key := readIssueSequence(t, rig.Database, target), uuid.NewString()
			admit := func(what string) (string, map[string]any) {
				t.Helper()
				request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/" + target}}),
					testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true, "status": "in_progress",
						"blocked_by": []string{hidden, visible, hiddenOpen, visibleOpen}}}, key)
				answer := apitest.WantStatus(t, what, rig.Serve(request), http.StatusOK)
				text := answer.Body.String()
				return text, apitest.DecodeBody[map[string]any](t, answer)
			}
			recover := func(what string) (string, map[string]any) {
				t.Helper()
				apitest.SeedExec(t, rig.Database, "lose the answer of the committed admission", `update request_keys set status = null, headers = null, response = null, leased_at = null
					where idempotency_key = $1 and committed_at is not null`, key)
				before := apitest.LastEventID(t, rig.Database)
				text, answer := admit(what)
				if after := apitest.LastEventID(t, rig.Database); after != before {
					t.Errorf("%s stored the events %d to %d, want none", what, before+1, after)
				}
				return text, answer
			}
			names := func(answer map[string]any, field string) []string {
				var keys []string
				for _, name := range answer[field].([]any) {
					keys = append(keys, name.(string))
				}
				return slices.Sorted(slices.Values(keys))
			}
			requireNames := func(what string, answer map[string]any, field string, want ...string) {
				t.Helper()
				if got := names(answer, field); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
					t.Errorf("%s names %v in %s, want %v", what, got, field, want)
				}
			}
			original, granted := admit("grant the admission of an eligible issue")
			requireNames("the grant", granted, "blocked_by", hidden, visible, hiddenOpen, visibleOpen)
			if version == "v1" {
				requireNoEligibility(t, []byte(original))
			} else {
				requireNames("the grant", granted, "unmet_blockers", hiddenOpen, visibleOpen)
			}
			if text, _ := recover("recover the grant with unchanged access"); text != original {
				t.Errorf("the recovered grant is %s, want it byte for byte: %s", text, original)
			}
			apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, core.LegionProjectOfForTest(hidden), "bob")
			text, narrowed := recover("recover the grant once two blockers are hidden")
			requireNames("the recovered grant", narrowed, "blocked_by", visible, visibleOpen)
			requireNames("the recovered grant", narrowed, "needs", visible, visibleOpen)
			if version == "v1" {
				requireNoEligibility(t, []byte(text))
			} else {
				requireNames("the recovered grant", narrowed, "unmet_blockers", visibleOpen)
			}
			if strings.Contains(text, core.LegionProjectOfForTest(hidden)+"-") {
				t.Errorf("the recovered grant names an issue of the hidden project %s: %s", core.LegionProjectOfForTest(hidden), text)
			}
			requireVisibleRecipients(t, rig.Database, narrowed, core.LegionProjectOfForTest(target))
			for field, want := range granted {
				if !slices.Contains([]string{"blocked_by", "needs", "unmet_blockers", "write_recipients"}, field) && !reflect.DeepEqual(narrowed[field], want) {
					t.Errorf("the recovered grant gives %s as %v, want the decision's %v", field, narrowed[field], want)
				}
			}
			apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, core.LegionProjectOfForTest(target), "bob")
			if listed, _ := recover("recover the grant of a private project as the daemon that lists it"); listed != text {
				t.Errorf("the daemon that lists the private project recovers %s, want %s", listed, text)
			}
		})
	}
}

func requireVisibleRecipients(t *testing.T, database *store.Store, answer map[string]any, project string) {
	t.Helper()
	recipients, _ := answer["write_recipients"].(map[string]any)
	ids, _ := recipients["event_ids"].([]any)
	if len(ids) == 0 {
		t.Fatalf("the answer names no event of its write: %v", answer["write_recipients"])
	}
	events := make([]int64, len(ids))
	for index, id := range ids {
		events[index] = int64(id.(float64))
	}
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(distinct coalesce(i.project_key, e.project_key, 'no project') order by coalesce(i.project_key, e.project_key, 'no project'))
		from events e left join issues i on i.key = e.issue_key where e.id = any($1)`, events).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(projects, []string{project}) {
		t.Errorf("the answer names the events %v of the projects %v, want %s alone", events, projects, project)
	}
}

func TestAnAdmissionGrantedBesideAHiddenBlockerIsRecoveredAsItWasAnswered(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			target, hidden, visible := rig.Issue.Key, rig.RouteTour.Issue(t).Key, rig.RouteTour.Issue(t).Key
			apitest.SeedExec(t, rig.Database, "close both blockers", `update issues set status = 'done', closed_at = now() where key = any($1)`, []string{hidden, visible})
			testserver.WriteRule7Issue(t, rig, target, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{hidden, visible}})
			apitest.MakeProjectPrivateTo(t, rig.Database, api.ServerDepsForTest(rig.Served).Events, core.LegionProjectOfForTest(hidden), "bob")
			sequence, key := readIssueSequence(t, rig.Database, target), uuid.NewString()
			admit := func(what string) string {
				t.Helper()
				request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/" + target}}),
					testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true, "status": "in_progress"}}, key)
				answer := apitest.WantStatus(t, what, rig.Serve(request), http.StatusOK)
				text := answer.Body.String()
				if read := apitest.DecodeBody[map[string]any](t, answer); strings.Contains(text, hidden) || !reflect.DeepEqual(read["blocked_by"], []any{visible}) {
					t.Errorf("%s names the blockers %v, want %s alone: %s", what, read["blocked_by"], visible, text)
				}
				return text
			}
			granted := admit("grant the admission beside a hidden blocker")
			apitest.SeedExec(t, rig.Database, "lose the answer of the committed admission", `update request_keys set status = null, headers = null, response = null, leased_at = null
				where idempotency_key = $1 and committed_at is not null`, key)
			if recovered := admit("recover the grant"); recovered != granted {
				t.Errorf("the recovered grant is %s, want it byte for byte: %s", recovered, granted)
			}
		})
	}
}
