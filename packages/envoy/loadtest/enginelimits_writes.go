package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// elRouteRecordID is the id of the i-th record of kind a write batch makes, unique per document
// size: the step, plan and retro routes take a client's id, and a first write under an id makes
// the record.
func elRouteRecordID(kind, size, i int) string {
	return fmt.Sprintf("%08x-%04x-4000-8000-%012x", size, kind, i)
}

// elRouteEditTokens is the revision token the i-th route edit finds and the one it writes in its
// place. The seeding edit leaves the spec at r1, and the edits swap r1 and r2: each changes the
// spec and keeps its length, which a spec at the document limit needs, since r10 for r9 would add
// a byte past it.
func elRouteEditTokens(i int) (find, with string) {
	if i%2 == 0 {
		return revisionToken(1), revisionToken(2)
	}
	return revisionToken(2), revisionToken(1)
}

// routeWrites measures each write of production's busiest hour on doc's issue. text is the
// generated document an upload, a project document and a file round trip send whole, and
// childSpec the longest of it a new issue's JSON body carries.
func (r *elRun) routeWrites(ctx context.Context, doc elDocument, text, childSpec, commentID, messageID, projectDocID string, n, repeats int) error {
	issuePath := "/api/v1/issues/" + doc.Issue
	actor := sessionActor(elRouteSession)
	daemon := sessionActor("legion-daemon:" + r.project)
	post := func(method, path, person string, body func(int) any) func(context.Context, int) elAnswer {
		return func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, method, path, person, body(i), nil)
		}
	}
	askSets := make([][]struct {
		ID       string          `json:"id"`
		EditedAt json.RawMessage `json:"edited_at"`
	}, 3)
	for set := range askSets {
		for i := 0; i <= n*repeats; i++ {
			answer := r.request(ctx, http.MethodPost, issuePath+"/asks", "", map[string]any{
				"question": fmt.Sprintf("Engine limits %d/%d: ship **this**?", set, i),
				"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}}, "actor": actor,
			}, nil)
			var ask struct {
				ID       string          `json:"id"`
				EditedAt json.RawMessage `json:"edited_at"`
			}
			if answer.status/100 != 2 || json.Unmarshal(answer.body, &ask) != nil || ask.ID == "" {
				return fmt.Errorf("prepare ask %d/%d for %s: %s", set, i, doc.Name, answer)
			}
			if len(ask.EditedAt) == 0 {
				ask.EditedAt = json.RawMessage("null")
			}
			askSets[set] = append(askSets[set], ask)
		}
	}
	planID, _, err := r.routeUpload(ctx, issuePath, "plan.md", "# Plan\n\nMeasure the **engine** routes.\n")
	if err != nil {
		return err
	}
	resultIDs := make([]string, n*repeats+1)
	resultBody := func(i int) any {
		return map[string]any{"check": "engine-limits", "verdict": "pass", "commit": elRouteCommit,
			"observed":         fmt.Sprintf("The generated document answered at sample %d.", i),
			"negative_control": "Stopped Dispatch and the request failed.", "actor": actor}
	}
	started := time.Now().UTC()
	routes := []elRoute{
		{"PUT /api/v1/issues/{key}/role-holders", "", post(http.MethodPut, issuePath+"/role-holders", "", func(i int) any {
			return map[string]any{"actor": daemon, "holders": []map[string]string{{"role": "tester", "session": elRouteSession + strconv.Itoa(i%2)}}}
		})},
		{"POST /api/v1/issues/{key}/results", "", func(ctx context.Context, i int) elAnswer {
			answer := r.request(ctx, http.MethodPost, issuePath+"/results", "", resultBody(i), nil)
			var result struct {
				Result struct {
					ID string `json:"id"`
				} `json:"result"`
			}
			if json.Unmarshal(answer.body, &result) == nil {
				resultIDs[i] = result.Result.ID
			}
			return answer
		}},
		{"POST /api/v1/issues/{key}/artifacts", "new document", post(http.MethodPost, issuePath+"/artifacts", "", func(i int) any {
			return map[string]any{"name": fmt.Sprintf("route-%d.md", i), "content": text, "actor": actor}
		})},
		{"POST /api/v1/artifacts/{id}/edits", "replace revision token", post(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/edits", "", func(i int) any {
			find, with := elRouteEditTokens(i)
			return map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}, "actor": actor}
		})},
		{"PUT /api/v1/issues/{key}/steps/{id}", "new record", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPut, issuePath+"/steps/"+elRouteRecordID(1, doc.Bytes, i), "", map[string]any{
				"actor": daemon, "task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
				"generation": 1, "agent": elRouteSession, "started_at": started.Add(time.Duration(i) * time.Second),
			}, nil)
		}},
		{"POST /api/v1/markdown/file-round-trip", "generated document", post(http.MethodPost, "/api/v1/markdown/file-round-trip", "", func(int) any {
			return map[string]any{"file": []byte(text), "new_document": true}
		})},
		{"PATCH /api/v1/issues/{key}", "title", post(http.MethodPatch, issuePath, "person-0", func(i int) any {
			return map[string]any{"title": fmt.Sprintf("Engine limits %s sample %d", doc.Name, i)}
		})},
		{"POST /api/v1/issues/{key}/handoffs/{phase}", "JSON object", post(http.MethodPost, issuePath+"/handoffs/implement", "", func(i int) any {
			note, _ := json.Marshal(map[string]any{"round": i, "note": elCommentBody(doc.Issue, i)})
			return map[string]any{"body": string(note), "actor": actor}
		})},
		{"PUT /api/v1/issues/{key}/design-gates", "", post(http.MethodPut, issuePath+"/design-gates", "", func(i int) any {
			return map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": doc.ID, "holds": i%2 == 0}}, "actor": daemon}
		})},
		{"PUT /api/v1/issues/{key}/plans/{id}", "new record", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPut, issuePath+"/plans/"+elRouteRecordID(2, doc.Bytes, i), "", map[string]any{
				"actor": daemon, "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}}},
			}, nil)
		}},
		{"POST /api/v1/issues/{key}/results/dry-run", "", post(http.MethodPost, issuePath+"/results/dry-run", "", resultBody)},
		{"POST /api/v1/artifacts/{id}/plan-reviews", "", post(http.MethodPost, "/api/v1/artifacts/"+planID+"/plan-reviews", "", func(int) any {
			return map[string]any{"actor": actor, "version": 1}
		})},
		{"PUT /api/v1/me/threads/{id}/read", "", post(http.MethodPut, "/api/v1/me/threads/"+commentID+"/read", "person-0", func(int) any {
			return map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
		})},
		{"PUT /api/v1/me/issues/{key}/state", "pin", post(http.MethodPut, "/api/v1/me/issues/"+doc.Issue+"/state", "person-0", func(i int) any {
			return map[string]any{"pinned": i%2 == 0}
		})},
		{"POST /api/v1/issues", "generated spec", post(http.MethodPost, "/api/v1/issues", "", func(i int) any {
			return map[string]any{"project": r.project, "title": fmt.Sprintf("Engine limits %s child %d", doc.Name, i), "spec": childSpec, "force": true, "actor": actor}
		})},
		{"POST /api/v1/me/inbox/dismiss", "through now", post(http.MethodPost, "/api/v1/me/inbox/dismiss", "person-0", func(int) any {
			return map[string]any{"dismiss_through": time.Now().UTC().Format(time.RFC3339Nano)}
		})},
		{"POST /api/v1/issues/{key}/claim", "person", post(http.MethodPost, issuePath+"/claim", "person-0", func(int) any { return map[string]any{} })},
		{"POST /api/v1/issues/{key}/asks", "", post(http.MethodPost, issuePath+"/asks", "", func(i int) any {
			return map[string]any{"question": fmt.Sprintf("Sample %d: ship **this**?", i), "options": []map[string]string{{"label": "Ship"}, {"label": "Hold"}}, "actor": actor}
		})},
		{"POST /api/v1/issues/{key}/messages", "", post(http.MethodPost, issuePath+"/messages", "person-0", func(i int) any {
			return map[string]any{"body": elCommentBody(doc.Issue, i)}
		})},
		{"PATCH /api/v1/comments/{id}", "", post(http.MethodPatch, "/api/v1/comments/"+commentID, "person-0", func(i int) any {
			return map[string]any{"body": elCommentBody(doc.Issue, elRouteComments+i+1)}
		})},
		{"POST /api/v1/deploys", "", post(http.MethodPost, "/api/v1/deploys", "person-0", func(i int) any {
			return map[string]any{"repo": "example/engine-limits", "program": "engine-limits", "commit": elRouteCommit, "generation": i + 1}
		})},
		{"POST /api/v1/results/{id}/retract", "", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, "/api/v1/results/"+resultIDs[i]+"/retract", "", map[string]any{
				"actor": actor, "reason": "The route drive recorded and retracted this result.",
			}, nil)
		}},
		{"POST /api/v1/asks/{id}/answer", "fresh ask", func(ctx context.Context, i int) elAnswer {
			ask := askSets[0][i]
			return r.request(ctx, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", "person-0", map[string]any{
				"selected": []string{"Ship"}, "text": "Ship the **engine**.", "expected_edited_at": ask.EditedAt,
			}, nil)
		}},
		{"POST /api/v1/artifacts/{id}/approval-requests", "", post(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/approval-requests", "", func(int) any {
			return map[string]any{"actor": actor}
		})},
		{"PUT /api/v1/me/documents/{id}/read", "", post(http.MethodPut, "/api/v1/me/documents/"+doc.ID+"/read", "person-0", func(int) any {
			return map[string]any{"version": 1}
		})},
		{"POST /api/v1/artifacts/{id}/reviews", "approved", post(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/reviews", "person-0", func(int) any {
			return map[string]any{"state": "approved"}
		})},
		{"POST /api/v1/projects/{key}/related", "keywords", post(http.MethodPost, "/api/v1/projects/"+r.project+"/related", "person-0", func(int) any {
			return map[string]any{"title": "Engine limits", "text": elCommentBody(doc.Issue, 0), "keywords_only": true}
		})},
		{"POST /api/v1/asks/{id}/decline", "fresh ask", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPost, "/api/v1/asks/"+askSets[1][i].ID+"/decline", "person-0", map[string]any{"note": "The **route** was measured."}, nil)
		}},
		{"PUT /api/v1/issues/{key}/steps/{id}/rating", "new retro", func(ctx context.Context, i int) elAnswer {
			return r.request(ctx, http.MethodPut, issuePath+"/steps/"+elRouteRecordID(3, doc.Bytes, i)+"/rating", "", map[string]any{
				"actor": daemon, "task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": 1, "rating": 3, "rating_reason": "Measured.",
			}, nil)
		}},
		{"PUT /api/v1/projects/{key}/gated-steps", "", post(http.MethodPut, "/api/v1/projects/"+r.project+"/gated-steps", "", func(i int) any {
			steps := []string{}
			if i%2 == 0 {
				steps = append(steps, "spec")
			}
			return map[string]any{"steps": steps, "actor": daemon}
		})},
		{"PATCH /api/v1/asks/{id}", "open ask", post(http.MethodPatch, "/api/v1/asks/"+askSets[2][0].ID, "", func(i int) any {
			return map[string]any{"question": fmt.Sprintf("Changed **question** %d?", i), "actor": actor}
		})},
		{"POST /api/v1/agents/{session_id}/messages", "aside", post(http.MethodPost, "/api/v1/agents/"+elRouteSession+"/messages", "person-0", func(i int) any {
			return map[string]any{"body": elCommentBody(doc.Issue, i), "delivery": "aside"}
		})},
		{"POST /api/v1/projects/{key}/artifacts", "new document", post(http.MethodPost, "/api/v1/projects/"+r.project+"/artifacts", "", func(i int) any {
			return map[string]any{"name": fmt.Sprintf("%s-project-%d.md", doc.Name, i), "content": text, "actor": actor}
		})},
		{"DELETE /api/v1/issues/{key}/claim", "person", post(http.MethodDelete, issuePath+"/claim", "person-0", func(int) any { return map[string]any{} })},
		{"POST /api/v1/artifacts/{id}/comments", "project document", post(http.MethodPost, "/api/v1/artifacts/"+projectDocID+"/comments", "person-0", func(i int) any {
			return map[string]any{"body": elCommentBody(doc.Issue, i)}
		})},
		{"POST /api/v1/messages/{id}/reply", "", post(http.MethodPost, "/api/v1/messages/"+messageID+"/reply", "", func(i int) any {
			return map[string]any{"actor": actor, "attempt": 1, "body": elCommentBody(doc.Issue, i)}
		})},
	}
	cut := map[string]int{"POST /api/v1/issues": len(childSpec)}
	for _, route := range routes {
		r.routeCost(ctx, elRouteDoc(doc, route.route, cut), route, n, repeats)
	}
	return nil
}
