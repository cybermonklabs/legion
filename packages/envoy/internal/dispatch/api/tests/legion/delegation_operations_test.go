//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func delegationOperations(prefix string, scene apitest.DelegationScene) []apitest.DelegationOperation {
	commentReply, messageReply, messageReplyBlock := "/reply", "/messages/"+scene.Delivered+"/reply", "in_reply_to_block"
	resolveMethod, resolvePath := http.MethodPost, prefix+"/comments/"+scene.Comment+"/resolve"
	resolveBody := map[string]any{}
	if prefix == "/api/v2" {
		commentReply, messageReply, messageReplyBlock = "/replies", "/comments/"+scene.Delivered+"/replies", "reply_to_block"
		resolveMethod, resolvePath = http.MethodPut, prefix+"/comments/"+scene.Comment+"/state"
		resolveBody["state"] = "resolved"
	}
	operations := []apitest.DelegationOperation{
		{Name: "issue comment", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "A text-only answer with **Markdown**."}},
		{Name: "issue anchored comment", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "On that passage.", "anchor": map[string]any{"artifact": "spec", "quote": "A passage."}}},
		{Name: "comment thread reply", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "On that remark.", "reply_to": scene.Comment, "reply_to_block": "b1", "quote": "A remark", "occurrence": 0}},
		{Name: "ask thread reply", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "The question's answer as discussion.", "ask_id": scene.Ask, "turn": "human"}},
		{Name: "document anchored comment", Method: http.MethodPost, Path: prefix + "/artifacts/" + scene.Document + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "On the project notes.", "anchor": map[string]any{"artifact": scene.Document, "quote": "A project document."}}},
		{Name: "document thread reply", Method: http.MethodPost, Path: prefix + "/artifacts/" + scene.Document + "/comments", Kind: "comment", Event: "comment.created", Body: map[string]any{"body": "A document reply.", "reply_to": scene.DocumentComment}},
		{Name: "mention delivery reply", Method: http.MethodPost, Path: prefix + "/comments/" + scene.Mentioned + commentReply, Kind: "comment", Event: "comment.answered", Body: map[string]any{"body": "The mentioned subject answers.", "attempt": 1, "reply_to_block": "b1", "quote": "Can you answer?", "occurrence": 0}},
		{Name: "message delivery reply", Method: http.MethodPost, Path: prefix + messageReply, Kind: "comment", Event: "comment.answered", Body: map[string]any{"body": "The delivered subject answers.", "attempt": 1, messageReplyBlock: "b1", "quote": "An issue delivery.", "occurrence": 0}},
		{Name: "resolve thread", Method: resolveMethod, Path: resolvePath, Kind: "resolution", Event: "comment.resolved", Body: resolveBody},
	}
	if prefix == "/api/v1" {
		operations = append(operations,
			apitest.DelegationOperation{Name: "issue message", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/messages", Kind: "message", Event: "comment.created", Body: map[string]any{"body": "A message from the subject."}},
			apitest.DelegationOperation{Name: "message thread reply", Method: http.MethodPost, Path: prefix + "/issues/" + scene.Issue + "/messages", Kind: "message", Event: "comment.created", Body: map[string]any{"body": "A message-thread answer.", "in_reply_to": scene.Message, "in_reply_to_block": "b1", "quote": "A note", "occurrence": 0}})
	}
	return operations
}

func TestDelegationAllowedOperations(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Delegated text answers")
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			scene := rig.Scene(t, own)
			for index, operation := range delegationOperations(prefix, scene) {
				t.Run(operation.Name, func(t *testing.T) {
					key := fmt.Sprintf("allowed-%s-%d", strings.TrimPrefix(prefix, "/api/"), index)
					response := rig.Send(t, operation.Method, operation.Path, operation.Body, key)
					rig.RequireRecordedOperation(t, operation, response)
				})
			}
			posts, suffix := prefix+"/messages/", "/reply"
			if prefix == "/api/v2" {
				posts, suffix = prefix+"/comments/", "/replies"
			}
			operation := apitest.DelegationOperation{
				Name: "own conversation reply", Method: http.MethodPost, Kind: "comment", Event: "comment.answered",
				Path: posts + scene.Conversation + suffix,
				Body: map[string]any{"attempt": 1, "body": "The stopped subject's conversation answer."},
			}
			rig.RequireRecordedOperation(t, operation, rig.Send(t, operation.Method, operation.Path, operation.Body, ""))
			operation.Name, operation.Path = "own conversation follow-up", operation.Path+"?follow_up=true"
			operation.Body["body"] = "An additional text answer."
			before := delegationEffectSnapshot(t, rig)
			followed := rig.Send(t, operation.Method, operation.Path, operation.Body, "")
			if prefix == "/api/v1" {
				rig.RequireRecordedOperation(t, operation, followed)
			} else {
				requireDelegationRefusal(t, operation.Name, followed)
				delegationUnchanged(t, rig, before, operation.Name)
			}

			other := rig.DeliveredMessage(t, func() string {
				return testserver.CreatedID(t, apitest.PostAgentMessage(t, rig.Handler, "another-subject", map[string]any{"body": "Not this subject's question.", "delivery": "btw"}, "alice"))
			})
			before = delegationEffectSnapshot(t, rig)
			refused := rig.Send(t, http.MethodPost, posts+other+suffix, map[string]any{"attempt": 1, "body": "Not my delivery."}, "other-conversation-"+strings.TrimPrefix(prefix, "/api/"))
			if refused.Code != http.StatusForbidden {
				t.Fatalf("another subject's conversation = %d %s; want 403", refused.Code, refused.Body.String())
			}
			if after := delegationEffectSnapshot(t, rig); before != after {
				t.Fatalf("another subject's refused conversation reply changed state: before=%s after=%s", before, after)
			}
		})
	}

	for _, read := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/issues/" + own.Issue, nil},
		{http.MethodGet, "/api/v2/issues/" + own.Issue, nil},
		{http.MethodGet, "/api/v1/whoami", nil},
		{http.MethodGet, "/api/v2/me", nil},
		{http.MethodGet, "/api/v2/openapi", nil},
		{http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": "A **text** answer."}},
		{http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "A **text** answer."}},
		{http.MethodPost, "/api/v1/markdown/file-round-trip", map[string]any{"file": "QSAgdGV4dC4K"}},
		{http.MethodPost, "/api/v2/markdown-file-round-trips", map[string]any{"file": "QSAgdGV4dC4K"}},
		{http.MethodPost, "/api/v1/projects/ACME/related", map[string]any{"title": "", "text": "", "keywords_only": true}},
		{http.MethodPost, "/api/v2/projects/ACME/related-searches", map[string]any{"title": "", "text": "", "keywords_only": true}},
	} {
		t.Run(read.method+" "+read.path, func(t *testing.T) {
			response := rig.Send(t, read.method, read.path, read.body, "")
			apitest.RequireDelegationStatus(t, "session read or computation", response, http.StatusOK)
		})
	}
	wrong := rig.Send(t, http.MethodPost, "/api/v2/markdown-round-trips", map[string]any{"markdown": "a\x00b"}, "")
	if wrong.Code != http.StatusBadRequest || apitest.GateRefusalOf(wrong).Code != "NUL_CHARACTER" {
		t.Fatalf("ordinary computation input validation = %d %s; want 400 NUL_CHARACTER", wrong.Code, wrong.Body.String())
	}
	t.Run("computation reads preserve ordinary session checks", func(t *testing.T) {
		other := testserver.SeedProject(t, rig.BrokerTokenRig, "OTHER", "Public computation reads")
		for _, project := range []apitest.ProjectFixture{own, other} {
			apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+project.Issue, "verification.md", apitest.TwoChecks)
		}
		apitest.StoreRankOrder(t, rig.Database, own.Key, "board_rank_alone")
		testserver.SettlePendingDocuments(t, rig.Database, rig.Served)
		testserver.AwaitBackgroundWrites(t, rig.Served)
		ordinaryToken, ordinaryCaller := delegationOrdinarySubjectToken(t, rig)
		ordinary := func(t *testing.T, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			return rig.Serve(ordinaryCaller.Presenting(t, http.MethodPost, path, ordinaryToken, body))
		}
		resultCounts := func(t *testing.T) [2]int {
			t.Helper()
			var counts [2]int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select (select count(*) from check_results),
				       (select count(*) from events where type = 'result.recorded')
			`).Scan(&counts[0], &counts[1]); err != nil {
				t.Fatal(err)
			}
			return counts
		}
		body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": "The computation answers without recording."})
		delete(body, "role")
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			t.Run(prefix+"/delivery-rank", func(t *testing.T) {
				path := prefix + "/projects/" + own.Key + "/delivery-rank"
				request := issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{own.Issue}}
				bands := []issueswire.RankBand{{Band: "all", Returned: []string{}, Starting: []string{own.Issue}}}
				named := testserver.RequireDeliveryRank(t, ordinary(t, path, request), own.Key, bands)
				delegated := testserver.RequireDeliveryRank(t, rig.Send(t, http.MethodPost, path, request, ""), own.Key, bands)
				delegated.ReadAt = named.ReadAt
				if !reflect.DeepEqual(delegated, named) {
					t.Fatalf("delegated rank = %+v; want ordinary named session's %+v", delegated, named)
				}
				foreign := prefix + "/projects/" + other.Key + "/delivery-rank"
				foreignBody := issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{other.Issue}}
				namedRefusal := ordinary(t, foreign, foreignBody)
				delegatedRefusal := rig.Send(t, http.MethodPost, foreign, foreignBody, "")
				apitest.AssertRankRouteRefusal(t, namedRefusal, http.StatusForbidden, "PROJECT_SCOPE")
				apitest.AssertRankRouteRefusal(t, delegatedRefusal, http.StatusForbidden, "PROJECT_SCOPE")
				if apitest.GateRefusalOf(delegatedRefusal) != apitest.GateRefusalOf(namedRefusal) {
					t.Fatalf("foreign delegated rank = %s; want ordinary refusal %s", delegatedRefusal.Body.String(), namedRefusal.Body.String())
				}
				invalid := json.RawMessage(`{"returned":[],"starting":null}`)
				apitest.AssertRankRouteRefusal(t, ordinary(t, path, invalid), http.StatusBadRequest, "INVALID_BODY")
				apitest.AssertRankRouteRefusal(t, rig.Send(t, http.MethodPost, path, invalid, ""), http.StatusBadRequest, "INVALID_BODY")
			})
			for _, project := range []apitest.ProjectFixture{own, other} {
				t.Run(prefix+"/dry-run/"+project.Key, func(t *testing.T) {
					path := prefix + "/issues/" + project.Issue + "/results/dry-run"
					before := resultCounts(t)
					want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded with no role of the issue. The computation answers without recording."
					for _, response := range []*httptest.ResponseRecorder{
						ordinary(t, path, body),
						rig.Send(t, http.MethodPost, path, body, ""),
					} {
						apitest.RequireDelegationStatus(t, "result dry run", response, http.StatusOK)
						if got := apitest.DecodeBody[apitest.ResultDryRun](t, response).Line; got != want {
							t.Fatalf("dry-run line = %q; want %q", got, want)
						}
						if after := resultCounts(t); after != before {
							t.Fatalf("dry run changed result rows/events from %v to %v", before, after)
						}
					}
					unknown := apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil)
					for _, response := range []*httptest.ResponseRecorder{
						ordinary(t, path, unknown),
						rig.Send(t, http.MethodPost, path, unknown, ""),
					} {
						apitest.AssertRankRouteRefusal(t, response, http.StatusBadRequest, "UNKNOWN_CHECK")
					}
					if after := resultCounts(t); after != before {
						t.Fatalf("refused dry run changed result rows/events from %v to %v", before, after)
					}
				})
			}
			lookup := prefix + "/credential-requests/machine-lookup"
			if prefix == "/api/v2" {
				lookup = prefix + "/machine-login-lookups"
			}
			for _, forbidden := range []struct {
				path string
				body any
			}{
				{prefix + "/issues/" + own.Issue + "/results", body},
				{lookup, map[string]any{"code": "ABCD-1234"}},
			} {
				t.Run(forbidden.path+" stays refused", func(t *testing.T) {
					before, counts := delegationEffectSnapshot(t, rig), resultCounts(t)
					refused := rig.Send(t, http.MethodPost, forbidden.path, forbidden.body, "computation-refusal-"+strings.TrimPrefix(prefix, "/api/"))
					requireDelegationRefusal(t, forbidden.path, refused)
					delegationUnchanged(t, rig, before, forbidden.path)
					if after := resultCounts(t); after != counts {
						t.Fatalf("refused computation neighbor changed result rows/events from %v to %v", counts, after)
					}
				})
			}
		}
	})
}
