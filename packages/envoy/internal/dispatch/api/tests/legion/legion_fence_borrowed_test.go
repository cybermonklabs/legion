//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func borrowedOperations(prefix string, scene apitest.DelegationScene) []apitest.DelegationOperation {
	operations := delegationOperations(prefix, scene)
	suffix := "/reply"
	if prefix == "/api/v2" {
		suffix = "/replies"
	}
	operations = append(operations,
		apitest.DelegationOperation{Name: "own conversation reply", Method: http.MethodPost, Path: prefix + "/messages/" + scene.Conversation + suffix,
			Kind: "comment", Event: "comment.answered", Body: map[string]any{"attempt": 1, "body": "The subject answers its conversation."}},
		apitest.DelegationOperation{Name: "own conversation follow-up", Method: http.MethodPost, Path: prefix + "/messages/" + scene.Conversation + suffix + "?follow_up=true",
			Kind: "comment", Event: "comment.answered", Body: map[string]any{"attempt": 1, "body": "The subject adds to its conversation."}},
		apitest.DelegationOperation{Name: "direct post reply", Method: http.MethodPost, Path: prefix + "/comments/" + scene.Conversation + "/direct-replies",
			Kind: "comment", Event: "comment.answered", Body: map[string]any{"attempt": 1, "body": "The subject answers the post under its comment."}})
	markdown, file, related := "/markdown/round-trip", "/markdown/file-round-trip", "/related"
	if prefix == "/api/v2" {
		markdown, file, related = "/markdown-round-trips", "/markdown-file-round-trips", "/related-searches"
	}
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": "The computation answers without recording."})
	delete(result, "role")
	if prefix == "/api/v2" {
		operations = append(operations, apitest.DelegationOperation{Name: "capability check", Method: http.MethodPost, Path: prefix + "/me/capability-checks",
			Kind: "capability", Body: map[string]any{"command": "dispatch_comment", "targets": map[string]any{"issue": scene.Issue}}})
	}
	return append(operations,
		apitest.DelegationOperation{Name: "markdown round trip", Method: http.MethodPost, Path: prefix + markdown,
			Kind: "markdown", Body: map[string]any{"markdown": "A **text** answer."}},
		apitest.DelegationOperation{Name: "file round trip", Method: http.MethodPost, Path: prefix + file,
			Kind: "file", Body: map[string]any{"file": "QSAgdGV4dC4K"}},
		apitest.DelegationOperation{Name: "related search", Method: http.MethodPost, Path: prefix + "/projects/ACME" + related,
			Kind: "related", Body: map[string]any{"title": "", "text": "", "keywords_only": true}},
		apitest.DelegationOperation{Name: "project delivery rank", Method: http.MethodPost, Path: prefix + "/projects/ACME/delivery-rank",
			Kind: "rank", Body: map[string]any{"returned": []string{}, "starting": []string{scene.Issue}}},
		apitest.DelegationOperation{Name: "delivery rank order", Method: http.MethodPost, Path: prefix + "/delivery-rank",
			Kind: "rank-order", Body: map[string]any{"issues": []string{scene.Issue}}},
		apitest.DelegationOperation{Name: "result dry run", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/results/dry-run",
			Kind: "dry-run", Body: result})
}

func borrowedScene(t *testing.T, rig *testserver.DelegationAPIRig, project apitest.ProjectFixture, operation string) apitest.DelegationScene {
	t.Helper()
	scene := rig.Scene(t, project)
	if operation == "result dry run" {
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+project.Issue, "verification.md", apitest.TwoChecks)
	}
	if operation == "project delivery rank" {
		apitest.StoreRankOrder(t, rig.Database, project.Key, "board_rank_alone")
	}
	if operation == "own conversation follow-up" {
		first := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+scene.Conversation+"/reply", map[string]any{
			"actor": model.Actor{Kind: "session", ID: rig.Subject}, "attempt": 1, "body": "The subject's first answer.",
		})
		apitest.RequireDelegationStatus(t, "the first answer before the follow-up", first, http.StatusCreated)
	}
	return scene
}

func borrowedOperationAnswer(t *testing.T, rig *testserver.DelegationAPIRig, operation apitest.DelegationOperation, response *httptest.ResponseRecorder) {
	t.Helper()
	if operation.Event != "" {
		rig.RequireRecordedOperation(t, operation, response)
		return
	}
	apitest.RequireDelegationStatus(t, operation.Name, response, http.StatusOK)
	switch operation.Kind {
	case "markdown", "file":
		answer := apitest.DecodeBody[graph.MarkdownRoundTripResponseForTest](t, response)
		want := "A **text** answer."
		if operation.Kind == "file" {
			want = "A  text."
		}
		if strings.TrimSpace(answer.Markdown) != want {
			t.Fatalf("round trip = %q, want %q", answer.Markdown, want)
		}
	case "related":
		answer := apitest.DecodeBody[struct {
			Outcome string `json:"outcome"`
		}](t, response)
		if answer.Outcome == "" {
			t.Fatalf("related computation has no outcome: %s", response.Body.String())
		}
	case "capability":
		if answer := apitest.DecodeBody[struct {
			Decision string `json:"decision"`
		}](t, response); answer.Decision != "allowed" {
			t.Fatalf("the check of a comment answered %s, want it allowed", response.Body.String())
		}
	case "rank":
		issue := operation.Body["starting"].([]string)[0]
		type band struct {
			Band     string   `json:"band"`
			Returned []string `json:"returned"`
			Starting []string `json:"starting"`
		}
		answer := apitest.DecodeBody[struct {
			Project string    `json:"project"`
			Setting string    `json:"rank_order"`
			Bands   []band    `json:"bands"`
			ReadAt  time.Time `json:"read_at"`
		}](t, response)
		want := []band{{Band: "all", Returned: []string{}, Starting: []string{issue}}}
		if answer.Project != "ACME" || answer.Setting != "board_rank_alone" || answer.ReadAt.IsZero() || !reflect.DeepEqual(answer.Bands, want) {
			t.Fatalf("rank answer %s, want project ACME, board_rank_alone, bands %+v and snapshot time", response.Body.String(), want)
		}
	case "rank-order":
		answer := apitest.DecodeBody[issues.DeliveryRankOrderForTest](t, response)
		issue := operation.Body["issues"].([]string)[0]
		if len(answer.Order) != 1 || answer.Order[0].Issue != issue {
			t.Fatalf("rank order = %+v, want only %s", answer.Order, issue)
		}
	case "dry-run":
		want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded with no role of the issue. The computation answers without recording."
		if answer := apitest.DecodeBody[apitest.ResultDryRun](t, response); answer.Line != want {
			t.Fatalf("dry run = %q, want %q", answer.Line, want)
		}
	default:
		t.Fatalf("no assertion for %s", operation.Name)
	}
}

func borrowedRouteInventory(t *testing.T) {
	t.Helper()
	mounted, covered := map[string]bool{}, map[string]bool{}
	mux := http.NewServeMux()
	for _, route := range apptest.ReadOnlyTable() {
		if route.Method == http.MethodGet || !core.AdmitsDelegationForTest(core.ApiRoutePolicyForTest(route), route.Method) {
			continue
		}
		name := route.Method + " " + route.Pattern
		mounted[name] = true
		mux.HandleFunc(name, func(w http.ResponseWriter, _ *http.Request) {
			covered[name] = true
			w.WriteHeader(http.StatusNoContent)
		})
	}
	id := "00000000-0000-0000-0000-000000000001"
	scene := apitest.DelegationScene{
		ProjectFixture:  apitest.ProjectFixture{Key: "ACME", Issue: "ACME-1", Document: id, Comment: id},
		DocumentComment: id, Mentioned: id, Delivered: id, Conversation: id,
	}
	for _, version := range []string{"v1", "v2"} {
		for _, operation := range borrowedOperations("/api/"+version, scene) {
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(operation.Method, operation.Path, nil))
			if response.Code != http.StatusNoContent {
				t.Errorf("case %s (%s %s) names no admitted route", operation.Name, operation.Method, operation.Path)
			}
		}
	}
	for name := range mounted {
		if !covered[name] {
			t.Errorf("admitted route %s has no borrowed epoch case", name)
		}
	}
}

func borrowedRequest(t *testing.T, rig *testserver.DelegationAPIRig, operation apitest.DelegationOperation, epoch, key string) *http.Request {
	t.Helper()
	request := rig.Caller.Presenting(t, operation.Method, operation.Path, rig.Token, operation.Body)
	if epoch != "" {
		request.Header.Set(contracts.LegionEpochHeader, epoch)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func borrowedRaiseRequest(t *testing.T, rig *testserver.DelegationAPIRig, epoch int64) *http.Request {
	t.Helper()
	return rig.Caller.Presenting(t, http.MethodPut, "/api/v2/projects/ACME/legion/fence",
		rig.BrokerFixture.Daemon.AccessToken, map[string]any{"epoch": epoch})
}

func borrowedRaise(t *testing.T, rig *testserver.DelegationAPIRig, epoch int64) {
	t.Helper()
	requireFenceAnswer(t, "the daemon's raise", rig.Serve(borrowedRaiseRequest(t, rig, epoch)), "ACME", epoch)
}

func borrowedTie(t *testing.T, rig *testserver.DelegationAPIRig, want bool) {
	t.Helper()
	var tied bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from session_owners where session_id = $1 and login = $2)`, rig.Subject, rig.Person).Scan(&tied); err != nil {
		t.Fatal(err)
	}
	records := &rig.Served.SessionRecords
	core.SessionRecordsMuForTest(records).Lock()
	element := core.SessionRecordsItemsForTest(records)[rig.Subject]
	remembered := element != nil && core.SessionRecordPersonForTest(element.Value.(*core.SessionRecordForTest)) == rig.Person
	core.SessionRecordsMuForTest(records).Unlock()
	if tied != want || remembered != want {
		t.Errorf("the subject's tie: database=%t memory=%t; want both %t", tied, remembered, want)
	}
}

func borrowedSnapshot(t *testing.T, rig *testserver.DelegationAPIRig) map[string]string {
	t.Helper()
	testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	state := apitest.DatabaseFingerprint(t, rig.Database)
	delete(state, "dpop_proofs")
	for table, session := range map[string]string{"agent_sessions": "id", "session_owners": "session_id"} {
		var others string
		if err := rig.Database.Pool.QueryRow(t.Context(), fmt.Sprintf(`select coalesce(jsonb_agg(to_jsonb(t) order by t::text), '[]')::text from %s t where %s <> $1`, table, session),
			rig.Subject).Scan(&others); err != nil {
			t.Fatal(err)
		}
		state[table+" of other sessions"] = others
	}
	return state
}

func borrowedUnchanged(t *testing.T, rig *testserver.DelegationAPIRig, before map[string]string, mayStay ...string) {
	t.Helper()
	after := borrowedSnapshot(t, rig)
	before = maps.Clone(before)
	for _, table := range mayStay {
		delete(before, table)
		delete(after, table)
	}
	for table, prior := range before {
		if after[table] != prior {
			t.Errorf("the refused write changed %s: before=%s after=%s", table, prior, after[table])
		}
	}
	if slices.Contains(mayStay, "agent_sessions") {
		borrowedUse(t, rig)
	}
}

func borrowedUse(t *testing.T, rig *testserver.DelegationAPIRig) {
	t.Helper()
	if person := core.Deref(testserver.ReadSessionUse(t, rig.Database, rig.Subject).Person); person != rig.Person {
		t.Errorf("the record of the session's use names the person %q, want %q", person, rig.Person)
	}
}

func borrowedComputationUnchanged(t *testing.T, rig *testserver.DelegationAPIRig, before map[string]string, operation apitest.DelegationOperation, key string) {
	t.Helper()
	mux := http.NewServeMux()
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		name := route.Method + " " + route.Pattern
		routes[name] = route
		mux.HandleFunc(name, func(http.ResponseWriter, *http.Request) {})
	}
	_, name := mux.Handler(httptest.NewRequest(operation.Method, operation.Path, nil))
	route, mounted := routes[name]
	if !mounted {
		t.Fatalf("no route serves %s %s", operation.Method, operation.Path)
	}
	if usecases.KeyedMethodForTest(route) {
		if count := delegationKeyCount(t, rig.Database, key); count != 1 {
			t.Errorf("the admitted computation stored %d request keys for %q, want one", count, key)
		}
		before = maps.Clone(before)
		delete(before, "request_keys")
	}
	borrowedUnchanged(t, rig, before, "agent_sessions", "session_owners")
}

func TestABorrowedTokensWriteIsTheDaemons(t *testing.T) {
	t.Parallel()
	borrowedRouteInventory(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			shared := testserver.NewDelegationAPIRig(t)
			project := testserver.SeedProject(t, shared.BrokerTokenRig, "ACME", "Borrowed token fence")
			for index, template := range borrowedOperations("/api/"+version, apitest.DelegationScene{}) {
				t.Run(template.Name, func(t *testing.T) {
					borrowedRaise(t, shared, 2)
					key := fmt.Sprintf("borrowed-%s-%d", version, index)
					rig := delegationSecondSubject(t, shared, key, ciphertest.DelegationAccount)
					scene := borrowedScene(t, rig, project, template.Name)
					operation := borrowedOperations("/api/"+version, scene)[index]
					borrowedTie(t, rig, false)
					for _, row := range []struct{ name, epoch, code string }{
						{"below", "ACME/1", contracts.StaleEpochCode},
						{"missing", "", contracts.StaleEpochCode},
						{"above", "ACME/3", contracts.EpochNotRaisedCode},
					} {
						t.Run(row.name, func(t *testing.T) {
							borrowedTie(t, rig, false)
							before := borrowedSnapshot(t, rig)
							response := rig.Serve(borrowedRequest(t, rig, operation, row.epoch, key+"-"+row.name))
							borrowedUnchanged(t, rig, before)
							borrowedTie(t, rig, false)
							requireFenceRefusal(t, operation.Name, response, http.StatusConflict, row.code, "")
						})
					}
					t.Run("at the fence after refusal", func(t *testing.T) {
						var before map[string]string
						if operation.Event == "" {
							before = borrowedSnapshot(t, rig)
						}
						response := rig.Serve(borrowedRequest(t, rig, operation, "ACME/2", key+"-below"))
						borrowedOperationAnswer(t, rig, operation, response)
						borrowedTie(t, rig, true)
						if operation.Event == "" {
							borrowedComputationUnchanged(t, rig, before, operation, key+"-below")
						}
					})
					t.Run("fence zero without a header", func(t *testing.T) {
						apitest.SeedExec(t, rig.Database, "restore the fence to zero", `delete from legion_fences where project_key = 'ACME'`)
						fresh := delegationSecondSubject(t, shared, key+"-zero", ciphertest.DelegationAccount)
						scene := borrowedScene(t, fresh, project, template.Name)
						operation := borrowedOperations("/api/"+version, scene)[index]
						borrowedTie(t, fresh, false)
						var before map[string]string
						if operation.Event == "" {
							before = borrowedSnapshot(t, fresh)
						}
						borrowedOperationAnswer(t, fresh, operation, fresh.Serve(borrowedRequest(t, fresh, operation, "", key+"-zero")))
						if operation.Event == "" {
							borrowedComputationUnchanged(t, fresh, before, operation, key+"-zero")
						}
						borrowedTie(t, fresh, true)
					})
				})
			}
		})
	}
}

func TestTheSessionsOwnTokenIgnoresTheFence(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDelegationAPIRig(t)
			project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "The session's own token")
			borrowedRaise(t, rig, 2)
			borrowedTie(t, rig, false)
			own, caller := delegationOrdinarySubjectToken(t, rig)
			operation := delegationOperations("/api/"+version, apitest.DelegationScene{ProjectFixture: project})[0]
			response := rig.Serve(caller.Presenting(t, operation.Method, operation.Path, own, operation.Body))
			apitest.RequireDelegationStatus(t, operation.Name, response, http.StatusCreated)
			borrowedTie(t, rig, true)
			var actor, act string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select actor->>'id', coalesce(actor->'act'->>'session', '') from events where type = $1 order by id desc limit 1`, operation.Event).Scan(&actor, &act); err != nil {
				t.Fatal(err)
			}
			if actor != rig.Subject || act != rig.Subject {
				t.Errorf("the write is stored as %q with %q acting, want the session %q as both", actor, act, rig.Subject)
			}
		})
	}
}

func TestAReadWithABorrowedTokenRecordsItsSession(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(version+"/"+method, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewDelegationAPIRig(t)
				project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed read")
				borrowedRaise(t, rig, 2)
				borrowedTie(t, rig, false)
				read := apitest.DelegationOperation{Method: method, Path: "/api/" + version + "/issues/" + project.Issue}
				apitest.RequireDelegationStatus(t, "a read that names no epoch", rig.Serve(borrowedRequest(t, rig, read, "", "")), http.StatusOK)
				borrowedTie(t, rig, true)
			})
		}
	}
}

func TestABorrowedTokenRaisesNoFence(t *testing.T) {
	t.Parallel()
	for _, gate := range []string{"the raise gate", "an outer permission layer"} {
		t.Run(gate, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDelegationAPIRig(t)
			testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed raise refused")
			borrowedRaise(t, rig, 2)
			before, err := legion.ReadFence(t.Context(), rig.Database.Pool, "ACME")
			if err != nil {
				t.Fatal(err)
			}
			borrowedTie(t, rig, false)
			state := borrowedSnapshot(t, rig)
			request := borrowedRequest(t, rig, apitest.DelegationOperation{Method: http.MethodPut, Path: "/api/v2/projects/ACME/legion/fence", Body: map[string]any{"epoch": 3}}, "ACME/2", "borrowed-raise")
			response := httptest.NewRecorder()
			if gate == "an outer permission layer" {
				rig.Handler.ServeHTTP(response, request)
			} else {
				found := false
				for _, route := range api.ServerRoutesForTest(rig.Served) {
					if route.Method+" "+route.Pattern != fenceRaiseRoute {
						continue
					}
					found = true
					route.DelegationRead = true
					mux := http.NewServeMux()
					mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
					mux.ServeHTTP(response, request)
					break
				}
				if !found {
					t.Fatal("the server mounts no raise route")
				}
			}
			after, err := legion.ReadFence(t.Context(), rig.Database.Pool, "ACME")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Errorf("borrowed raise changed the fence: before=%+v after=%+v error=%v", before, after, err)
			}
			borrowedUnchanged(t, rig, state)
			borrowedTie(t, rig, false)
			if gate == "an outer permission layer" {
				requireDelegationRefusal(t, "a borrowed token's raise", response)
			} else {
				requireFenceRefusal(t, "a borrowed token admitted by the outer delegation layer", response, http.StatusForbidden, "FENCE_WRITER", "")
			}
		})
	}
}

func TestABorrowedWriteRefusedOutsideTheFenceLeavesNoTie(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, gate := range []string{"scope", "project"} {
			t.Run(version+"/"+gate, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewDelegationAPIRig(t)
				testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed outer refusal")
				other := testserver.SeedProject(t, rig.BrokerTokenRig, "OTHER", "Outside the borrowed project")
				borrowedRaise(t, rig, 2)
				operation := apitest.DelegationOperation{Method: http.MethodPost, Path: "/api/" + version + "/issues",
					Body: map[string]any{"project": "ACME", "title": "A borrowed token cannot create an issue"}}
				if gate == "project" {
					operation.Path = "/api/" + version + "/issues/" + other.Issue + "/comments"
					operation.Body = map[string]any{"body": "Outside the delegated project."}
				}
				borrowedTie(t, rig, false)
				before := borrowedSnapshot(t, rig)
				response := rig.Serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-outer"))
				requireDelegationRefusal(t, gate+" refusal", response)
				borrowedUnchanged(t, rig, before)
				borrowedTie(t, rig, false)
			})
		}
	}
}

//nolint:paralleltest // it swaps the default logger (CaptureLog).
func TestAStaleBorrowedWriteNamesItsCaller(t *testing.T) {
	rig := testserver.NewDelegationAPIRig(t)
	project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed refusal access log")
	borrowedRaise(t, rig, 2)
	operation := delegationOperations("/api/v1", apitest.DelegationScene{ProjectFixture: project})[0]
	logged := apitest.CaptureLog(t)
	response := rig.Serve(borrowedRequest(t, rig, operation, "ACME/1", "borrowed-logged"))
	requireFenceRefusal(t, "the stale borrowed write", response, http.StatusConflict, contracts.StaleEpochCode, "")
	lines := apitest.AccessLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("one stale write logged %d access lines: %s", len(lines), logged.String())
	}
	apitest.Carries(t, lines[0], "caller_kind=session", "caller=legion-daemon:ACME", "credential=broker-token:"+rig.Person, "status=409")
}

func TestABorrowedTokensFirstWriteWaitsForItsTurnWithinTheLimit(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDelegationAPIRig(t)
			limits := rig.Database.Pool.TurnLimits()
			limits.Wait = time.Second
			rig.Database.Pool.SetTurnLimitsForTest(limits)
			project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed write behind another")
			operation := delegationOperations("/api/"+version, apitest.DelegationScene{ProjectFixture: project})[0]
			borrowedRaise(t, rig, 2)
			borrowedTie(t, rig, false)
			hold := apitest.HoldIssueElsewhere(t, rig.Database, project.Issue)
			answered := sentThrough(rig.Handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-in-turn"))
			response := testwait.Receive(t, "the borrowed write behind another process's", answered)
			if code := apitest.RefusalCode(response.Body.Bytes()); response.Code != http.StatusTooManyRequests || code != "EDIT_QUEUE_FULL" {
				t.Errorf("the borrowed write past its limit = %d %s, want 429 EDIT_QUEUE_FULL", response.Code, response.Body)
			}
			borrowedTie(t, rig, true)
			borrowedUse(t, rig)
			hold.Release()
			borrowedOperationAnswer(t, rig, operation, rig.Serve(borrowedRequest(t, rig, operation, "ACME/2", "borrowed-in-turn")))
		})
	}
}

func TestARaiseOvertakesABorrowedTokensWrite(t *testing.T) {
	t.Parallel()
	const (
		beforeUse      = "before the use commits"
		usePersonKnown = "before the use of a session whose person is known commits"
		gateHeld       = "while the raise holds the gate past the short wait"
		queuedBetween  = "queued behind the use"
		beforeTie      = "before the tie commits"
		afterTie       = "after the tie commits"
	)
	for _, version := range []string{"v1", "v2"} {
		for _, point := range []struct {
			name             string
			tied, tiedBefore bool
			mayStay          []string
		}{
			{name: beforeUse},
			{name: usePersonKnown, tied: true, tiedBefore: true},
			{name: gateHeld},
			{name: queuedBetween, mayStay: []string{"agent_sessions"}},
			{name: beforeTie, mayStay: []string{"agent_sessions"}},
			{name: afterTie, tied: true, mayStay: []string{"agent_sessions", "session_owners"}},
		} {
			t.Run(version+"/"+point.name, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewDelegationAPIRig(t)
				if point.tiedBefore {
					beforeItsProject := apitest.DelegationOperation{Method: http.MethodGet, Path: "/api/" + version + "/issues/ACME-1"}
					apitest.RequireDelegationStatus(t, "a read before the project exists",
						rig.Serve(borrowedRequest(t, rig, beforeItsProject, "", "")), http.StatusNotFound)
				}
				project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed commit race")
				scene := rig.Scene(t, project)
				operation := delegationOperations("/api/"+version, scene)[0]
				borrowedRaise(t, rig, 2)
				borrowedTie(t, rig, point.tiedBefore)
				apitest.SeedExec(t, rig.Database, "a session whose use has no row", `delete from agent_sessions where id = $1`, rig.Subject)
				before := borrowedSnapshot(t, rig)
				delete(before, "legion_fences")
				check, gate, raiseGate := &fenceBarrier{}, &fenceBarrier{}, &fenceBarrier{}
				rig.Served.Hooks.AfterFenceCheck, rig.Served.FenceStepHooks.AfterGate, rig.Served.FenceRaiseHooks.AfterGate = check.pass, gate.pass, raiseGate.pass
				hold, err := rig.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
				var holder uint32
				if err := hold.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
					t.Fatal(err)
				}
				if point.name == beforeTie {
					_, err = hold.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1), hashtext($2::text))`, store.SessionOwnerLock, rig.Person)
				} else {
					err = rig.Deps.Events.LockOwners(t.Context(), hold, model.Event{IssueKey: &project.Issue})
				}
				if err != nil {
					t.Fatal(err)
				}
				write := func() <-chan *httptest.ResponseRecorder {
					return sentThrough(rig.Handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-race"))
				}
				raise := func() <-chan *httptest.ResponseRecorder {
					return sentThrough(rig.Handler, borrowedRaiseRequest(t, rig, 3))
				}
				var answered <-chan *httptest.ResponseRecorder
				switch point.name {
				case beforeUse, usePersonKnown:
					reached, release := check.arm(t)
					answered = write()
					testwait.Receive(t, "the borrowed write's first fence check", reached)
					borrowedRaise(t, rig, 3)
					release()
				case gateHeld:
					reached, release := raiseGate.arm(t)
					raised := raise()
					testwait.Receive(t, "the raise to 3 to hold the gate", reached)
					answered = write()
					borrowedWaitForGate(t, hold, "the borrowed write", answered, 250*time.Millisecond)
					release()
					requireFenceAnswer(t, "the raise to 3", testwait.Receive(t, "the raise to 3", raised), "ACME", 3)
				case queuedBetween:
					reached, release := gate.arm(t)
					answered = write()
					testwait.Receive(t, "the fenced transaction of the session's use", reached)
					raised := raise()
					borrowedWaitForGate(t, hold, "the raise to 3", raised, 0)
					release()
					requireFenceAnswer(t, "the raise to 3", testwait.Receive(t, "the raise to 3", raised), "ACME", 3)
				case beforeTie, afterTie:
					answered = write()
					borrowedWaitForLock(t, rig, hold, holder, answered)
					borrowedTie(t, rig, point.tied)
					borrowedRaise(t, rig, 3)
					if err := hold.Rollback(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				response := testwait.Receive(t, "the borrowed write", answered)
				if point.name != beforeTie && point.name != afterTie {
					if err := hold.Rollback(t.Context()); err != nil {
						t.Fatalf("the borrowed write waited for its issue's lock before it was refused, until the database ended the holder: %v", err)
					}
				}
				requireFenceRefusal(t, point.name, response, http.StatusConflict, contracts.StaleEpochCode, "")
				if names := response.Header().Values("Dispatch-Caller"); len(names) != 1 {
					t.Errorf("the borrowed write refused %s names the callers %q, want one", point.name, names)
				}
				borrowedUnchanged(t, rig, before, point.mayStay...)
				borrowedTie(t, rig, point.tied)
				retry := rig.Serve(borrowedRequest(t, rig, operation, "ACME/3", "borrowed-race"))
				borrowedOperationAnswer(t, rig, operation, retry)
				borrowedTie(t, rig, true)
			})
		}
	}
}

func TestABorrowedTokensFirstUseIsRecordedPastARaiseThatFails(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewDelegationAPIRig(t)
			project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed write behind a raise that fails")
			operation := delegationOperations("/api/"+version, rig.Scene(t, project))[0]
			borrowedRaise(t, rig, 2)
			apitest.SeedExec(t, rig.Database, "a session whose use has no row", `delete from agent_sessions where id = $1`, rig.Subject)
			observer, err := rig.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = observer.Rollback(context.Background()) })
			gate := &fenceBarrier{}
			rig.Served.FenceRaiseHooks.AfterGate = gate.pass
			reached, release := gate.arm(t)
			raising, giveUp := context.WithCancel(t.Context())
			defer giveUp()
			raised := sentThrough(rig.Handler, borrowedRaiseRequest(t, rig, 3).WithContext(raising))
			testwait.Receive(t, "the raise to 3 to hold the gate", reached)
			answered := sentThrough(rig.Handler, borrowedRequest(t, rig, operation, "ACME/2", "borrowed-past-raise"))
			borrowedWaitForGate(t, observer, "the borrowed write", answered, 250*time.Millisecond)
			giveUp()
			release()
			if response := testwait.Receive(t, "the raise to 3", raised); response.Code < http.StatusInternalServerError {
				t.Fatalf("the raise whose caller left = %d %s, want it to fail", response.Code, response.Body)
			}
			borrowedOperationAnswer(t, rig, operation, testwait.Receive(t, "the borrowed write", answered))
			borrowedUse(t, rig)
		})
	}
}

func borrowedWaitForGate(t *testing.T, observer store.Queryer, what string, answered <-chan *httptest.ResponseRecorder, longerThan time.Duration) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what+" to wait for the fence's gate", what, answered, func() (bool, bool) {
		var waits bool
		err := observer.QueryRow(t.Context(), `select exists (
			select from pg_locks where locktype = 'advisory' and not granted and classid = $1::bigint::oid
				and database = (select oid from pg_database where datname = current_database())
				and waitstart < clock_timestamp() - make_interval(secs => $2)
		)`, int64(legion.FenceGateNamespace), longerThan.Seconds()).Scan(&waits)
		return waits, err == nil && waits
	})
}

func TestABorrowedTokenRevokedWhileTheSessionsRecordWaits(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, change := range []string{"revoked", "authority narrowed", "broker unreachable", "unchanged"} {
			t.Run(version+"/"+change, func(t *testing.T) {
				t.Parallel()
				registry := metrics.New()
				rig := testserver.NewDelegationAPIRigOn(t, nil, testserver.TestServerOptions{Metrics: registry})
				project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Borrowed token rechecked")
				scene := rig.Scene(t, project)
				operation := delegationOperations("/api/"+version, scene)[0]
				borrowedRaise(t, rig, 2)
				const narrowerPerson = "borrowed-narrowed@example.com"
				apitest.SeedExec(t, rig.Database, "a person with no project access", `insert into people (email, member_kind) values ($1, 'restricted')`, narrowerPerson)
				fake := clocktest.New(time.Now())
				fixture := rig.BrokerFixture.Broker
				var narrow, unreachable atomic.Bool
				var introspections atomic.Int64
				proxy := apitest.StandInProxy(t, fixture.URL)
				proxy.ModifyResponse = func(response *http.Response) error {
					if response.Request.URL.Path != ciphertoken.IntrospectPath {
						return nil
					}
					introspections.Add(1)
					if unreachable.Load() {
						response.StatusCode = http.StatusBadGateway
						return nil
					}
					if !narrow.Load() {
						return nil
					}
					var answer map[string]any
					err := json.NewDecoder(response.Body).Decode(&answer)
					_ = response.Body.Close()
					if err != nil {
						return err
					}
					answer["person"] = narrowerPerson
					body, err := json.Marshal(answer)
					if err != nil {
						return err
					}
					response.Body = io.NopCloser(bytes.NewReader(body))
					response.ContentLength = -1
					response.Header.Del("Content-Length")
					return nil
				}
				broker := httptest.NewServer(proxy)
				testcleanup.Add(t, broker.Close)
				verifier, err := ciphertoken.New(ciphertoken.Options{
					BrokerURL: broker.URL,
					Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, fixture.UIToken)),
					Origins:   []string{apitest.TestServerURL}, Replay: dpopreplay.NewDPoPProofs(rig.Database.Pool), Address: auth.ForwardedAddress,
					ServesDelegation: true, Now: fake.Now,
				})
				if err != nil {
					t.Fatal(err)
				}
				rig.Served.Deps.BrokerTokens = verifier
				borrowedTie(t, rig, false)
				before := borrowedSnapshot(t, rig)
				hold, err := rig.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
				var holder uint32
				if err := hold.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
					t.Fatal(err)
				}
				if _, err := hold.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1), hashtext($2::text))`,
					store.SessionOwnerLock, rig.Person); err != nil {
					t.Fatal(err)
				}
				observed, spent := testserver.AuthCounts(t, registry), testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest)
				request := borrowedRequest(t, rig, operation, "ACME/2", "borrowed-rechecked")
				request.Header.Set(contracts.DispatchInvocationIDHeader, "borrowed-rechecked")
				request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
				sent := time.Now()
				answered := sentThrough(rig.Handler, request)
				borrowedWaitForLock(t, rig, hold, holder, answered)
				waits := time.Now()
				switch change {
				case "revoked":
					form := url.Values{"token": {rig.Token}, "client_id": {ciphertoken.ExchangeClientID}}
					request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixture.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
					if err != nil {
						t.Fatal(err)
					}
					request.Header.Set("Authorization", "Bearer "+fixture.UIToken)
					request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					revoked, err := http.DefaultClient.Do(request)
					if err != nil {
						t.Fatal(err)
					}
					_ = revoked.Body.Close()
					if revoked.StatusCode != http.StatusOK {
						t.Fatalf("revoke the borrowed token: status=%d; want 200", revoked.StatusCode)
					}
					if fixture.Introspect(t, rig.Token).Active {
						t.Fatal("the revoked token remains active at the broker")
					}
				case "authority narrowed":
					narrow.Store(true)
				case "broker unreachable":
					unreachable.Store(true)
				}
				fake.Set(fake.Now().Add(9 * time.Second))
				testwait.Span(t, waits.Sub(sent), "authTime reads the real clock, which no fake clock moves, so the session's record waits longer than all that the request did before it")
				held := time.Since(waits)
				if err := hold.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				response := testwait.Receive(t, "the rechecked borrowed write", answered)
				if count := introspections.Load(); count != 2 {
					t.Errorf("the ownership wait cost %d introspections, want the initial answer and its refresh", count)
				}
				if change != "unchanged" {
					borrowedUnchanged(t, rig, before, "agent_sessions", "session_owners")
				}
				borrowedTie(t, rig, true)
				testserver.RequireAuthMoved(t, "the rechecked borrowed write", observed, testserver.AuthCounts(t, registry), map[core.AuthCredentialForTest]int64{core.AuthBrokerTokenForTest: 1})
				if timed := testserver.AuthSum(t, registry, core.AuthBrokerTokenForTest) - spent; timed < held.Seconds() {
					t.Errorf("the borrowed write was observed with %.3f s on authentication, want at least the %s that its session's record and the broker's fresh answer took", timed, held)
				}
				ended := change == "revoked" || change == "authority narrowed"
				if names := response.Header().Values("Dispatch-Caller"); (len(names) == 0) != ended {
					t.Errorf("the borrowed write in the case %q names the callers %q, want none only where the token has ended", change, names)
				}
				if steps := strings.Contains(response.Body.String(), `steps":`); steps != (version == "v2" && change == "broker unreachable") {
					t.Errorf("the borrowed write in the case %q lists its invocation's steps: %t, want them only in a v2 refusal of a token that has not ended: %s", change, steps, response.Body)
				}
				switch change {
				case "revoked":
					requireFenceRefusal(t, "the token revoked during its tie", response, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE", "")
				case "authority narrowed":
					requireFenceRefusal(t, "authority narrowed during its tie", response, http.StatusUnauthorized, "BROKER_TOKEN_NOT_A_SESSION", "")
				case "broker unreachable":
					requireFenceRefusal(t, "the broker lost during its tie", response, http.StatusServiceUnavailable, "BROKER_UNAVAILABLE", "")
				case "unchanged":
					borrowedOperationAnswer(t, rig, operation, response)
				}
			})
		}
	}
}

func borrowedWaitForLock(t *testing.T, rig *testserver.DelegationAPIRig, hold pgx.Tx, holder uint32, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the borrowed request to wait on the held lock", "the borrowed write", answered, func() (bool, bool) {
		var waits bool
		err := hold.QueryRow(t.Context(), `select exists (
			select from pg_locks where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
		)`, holder).Scan(&waits)
		return waits, err == nil && waits
	})
}
