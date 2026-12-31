//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type callerWrite func(t *testing.T, tour *testserver.RouteTour) callerSend

func callerWrites() map[string]callerRequest {
	requests := map[string]callerRequest{}
	add := func(mount string, write callerWrite) {
		method, _, _ := strings.Cut(mount, " ")
		if _, twice := requests[mount]; twice {
			panic("callerWrites names " + mount + " twice")
		}
		requests[mount] = func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
			return w.writesBuild(m, func(t *testing.T) callerSend {
				t.Helper()
				send := write(t, w.tour)
				send.method = method
				return send
			})
		}
	}
	hook := func(mount string, write func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend) {
		method, pattern, _ := strings.Cut(mount, " ")
		for _, at := range []string{pattern, core.TestHookV2PatternForTest(pattern)} {
			add(method+" "+at, func(t *testing.T, tour *testserver.RouteTour) callerSend { return write(t, tour, at) })
		}
	}
	issue := func(path string, body func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			made := tour.Issue(t)
			return callerSend{target: "/api/v1/issues/" + made.Key + path, body: body(t, tour, made)}
		}
	}
	byID := func(prefix, suffix string, object func(t *testing.T, tour *testserver.RouteTour) string, body any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			return callerSend{target: prefix + object(t, tour) + suffix, body: body}
		}
	}
	none := map[string]any{}
	comment := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.Issue(t)) }
	ask := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Ask(t, tour.Issue(t)) }
	aliceAsk := func(t *testing.T, tour *testserver.RouteTour) string {
		made := tour.Issue(t)
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/asks",
			map[string]any{"question": "Which way does alice go?"}, "alice")
		return testserver.IdOf(t, "alice's ask", created)
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	reported := callerTourWrites()[reportWriteRow]
	add(reportWriteRow, func(t *testing.T, tour *testserver.RouteTour) callerSend {
		t.Helper()
		made := reported.Setup(t, tour)
		bound, err := tour.Database.Pool.Exec(context.Background(), `update workflow_run_launches set session = $2 where run_id = $1::uuid`, made.Path["run"], apitest.TourSession)
		if err != nil || bound.RowsAffected() != 1 {
			t.Fatalf("bind the launch of the run %s to %s: %v (%v)", made.Path["run"], apitest.TourSession, bound, err)
		}
		return callerSend{target: callerFilled(t, strings.TrimPrefix(reportWriteRow, "PUT "), made.Path, nil), body: made.Body}
	})
	add("POST /api/v2/issues/{key}/notice-comments", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		made := tour.Issue(t)
		return callerSend{target: "/api/v2/issues/" + made.Key + "/notice-comments", body: map[string]any{
			"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(made.Key)},
		}}
	})
	add("POST /api/v1/comments/{id}/resolve", byID("/api/v1/comments/", "/resolve", comment, nil))
	add("POST /api/v1/comments/{id}/reopen", byID("/api/v1/comments/", "/reopen", func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.ResolvedComment(t, tour.Issue(t))
	}, nil))
	add("POST /api/v1/comments/{id}/accept", byID("/api/v1/comments/", "/accept", func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.Suggestion(t, tour.Issue(t), true)
	}, nil))
	add("POST /api/v1/comments/{id}/reject", byID("/api/v1/comments/", "/reject", func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.Suggestion(t, tour.Issue(t), false)
	}, nil))
	add("PUT /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/comments/" + comment(t, tour) + "/followers/" + apitest.TourSession, body: none}
	})
	add("DELETE /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		thread := comment(t, tour)
		followed := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/comments/"+thread+"/followers/"+apitest.TourSession, none, "alice")
		if followed.Code != http.StatusNoContent {
			t.Fatalf("follow comment %s as %s: status=%d body=%s", thread, apitest.TourSession, followed.Code, apitest.CutBody(followed.Body.String()))
		}
		return callerSend{target: "/api/v1/comments/" + thread + "/followers/" + apitest.TourSession, body: none}
	})
	add("POST /api/v1/comments/{id}/reply", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/comments/" + tour.MentionedComment(t, tour.Issue(t)) + "/reply",
			body: map[string]any{"attempt": 1, "body": "The tour can ship.", "actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})

	add("POST /api/v1/messages/{id}/reply", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/messages/" + tour.TargetedMessage(t, tour.Issue(t)) + "/reply",
			body: map[string]any{"attempt": 1, "body": "Green.", "actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})
	add("POST /api/v1/messages/{id}/deliveries/{attempt}/accept", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/messages/" + tour.DirectMessage(t) + "/deliveries/1/accept",
			body: map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})

	add("POST /api/v1/asks/{id}/answer", byID("/api/v1/asks/", "/answer", aliceAsk, map[string]any{"text": "Yes.", "expected_edited_at": nil}))
	add("POST /api/v1/asks/{id}/decline", byID("/api/v1/asks/", "/decline", aliceAsk, map[string]any{"note": "Decide it yourself."}))
	add("POST /api/v1/asks/{id}/resolve", byID("/api/v1/asks/", "/resolve", ask, map[string]any{"kind": "resolved", "reason": "Settled on the issue."}))
	add("PUT /api/v1/asks/{id}/asked-of", byID("/api/v1/asks/", "/asked-of", ask, map[string]any{"asked_of": "alice"}))
	add("PUT /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/asks/" + ask(t, tour) + "/followers/session-tour-follower-" + uuid.NewString()[:8], body: none}
	})
	add("DELETE /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/asks/" + ask(t, tour) + "/followers/" + apitest.TourSession, body: none}
	})
	add("PUT /api/v1/asks/{id}/agreement", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		asked := aliceAsk(t, tour)
		answered := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/asks/"+asked+"/answer",
			map[string]any{"text": "Yes.", "expected_edited_at": nil}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("answer ask %s: status=%d body=%s", asked, answered.Code, apitest.CutBody(answered.Body.String()))
		}
		answers := apitest.AnswerEventIDsOf(t, tour.Database, asked)
		if len(answers) == 0 {
			t.Fatalf("ask %s holds no answer event once answered", asked)
		}
		event := answers[len(answers)-1]
		return callerSend{target: "/api/v1/asks/" + asked + "/agreement", body: map[string]any{"answer_event_id": event, "agreed": true}}
	})

	add("POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		made := tour.Issue(t)
		block, sum := tour.Decision(t, made)
		var document string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, made.Key).Scan(&document); err != nil {
			t.Fatalf("read the decisions document of %s: %v", made.Key, err)
		}
		return callerSend{target: "/api/v1/artifacts/" + document + "/blocks/" + block + "/keep", body: map[string]any{"text_sha256": sum}}
	})
	add("POST /api/v1/artifacts/{id}/versions/{number}/reviews", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/artifacts/" + tour.Issue(t).Document + "/versions/1/reviews", body: map[string]any{"state": "approved"}}
	})
	slugged := func(suffix string, body func() any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			made := tour.Issue(t)
			return callerSend{target: "/api/v1/issues/" + made.Key + "/artifacts/" + tour.SlugOf(t, made.Document) + suffix, body: body()}
		}
	}
	insertLine := func() any {
		return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
	}
	named := func() any { return map[string]any{"summary": "The version the tour names."} }
	add("POST /api/v1/issues/{key}/artifacts/{slug}/edits", slugged("/edits", insertLine))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/versions", slugged("/versions", named))
	projectSlugged := func(suffix string, body func() any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			project := tour.ProjectOf(t, tour.Issue(t))
			document := testserver.CreateProjectDocument(t, tour.Handler, project, "notes-"+uuid.NewString()[:8]+".md", "# Notes\n\nA passage the tour reads.\n")
			testserver.AwaitSettled(t, tour.Database, document.ID)
			return callerSend{target: "/api/v1/projects/" + project + "/artifacts/" + document.Slug + suffix, body: body()}
		}
	}
	add("POST /api/v1/projects/{key}/artifacts/{slug}/edits", projectSlugged("/edits", insertLine))
	add("POST /api/v1/projects/{key}/artifacts/{slug}/versions", projectSlugged("/versions", named))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		made := tour.Issue(t)
		premortem := tour.IssueDocument(t, made.Key, "premortem.md", callerPremortem)
		return callerSend{target: "/api/v1/issues/" + made.Key + "/artifacts/" + premortem.Slug + "/premortem-convert", body: map[string]any{
			"prevented_by": []map[string]any{{"risk": 1, "checks": []string{}, "reason": "No check prevents it yet."}},
		}}
	})

	add("POST /api/v1/issues/{key}/handoffs/{phase}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/issues/" + tour.Issue(t).Key + "/handoffs/plan", body: map[string]any{"body": `{"plan":"the tour"}`}}
	})
	add("PUT /api/v1/issues/{key}/design-gates", issue("/design-gates", func(_ *testing.T, _ *testserver.RouteTour, made apitest.TourIssue) any {
		return map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": made.Document}}}
	}))
	add("POST /api/v1/issues/{key}/status-change", issue("/status-change", func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
		return map[string]any{"status": "in_progress"}
	}))
	add("POST /api/v1/issues/{key}/constraints", issue("/constraints", func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
		return map[string]any{"standard": "Every write is idempotent.", "reference": "The keyed writes' README."}
	}))
	lens := func(t *testing.T, tour *testserver.RouteTour, made apitest.TourIssue, kind string) issues.LensInvokedForTest {
		invoked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/lenses", map[string]any{
			"kind": kind, "on": "dispatch://" + made.Key + "/spec",
		}, "alice")
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a %s lens on %s's spec: status=%d body=%s", kind, made.Key, invoked.Code, apitest.CutBody(invoked.Body.String()))
		}
		return apitest.DecodeBody[issues.LensInvokedForTest](t, invoked)
	}
	add("POST /api/v1/issues/{key}/risks", issue("/risks", func(t *testing.T, tour *testserver.RouteTour, made apitest.TourIssue) any {
		return map[string]any{"lens": lens(t, tour, made, graphstore.LensKindPreMortem).Address, "heading": "Writes queue.",
			"early_warning": "The queue grows.", "prevention": "Bound it."}
	}))
	onLens := func(route string, proposed bool, body any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			made := tour.Issue(t)
			address := "lens/" + lens(t, tour, made, "botec").ID
			if proposed {
				if state := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+apitest.NodePath(address, "state"),
					map[string]any{"state": graphstore.StateProposed}, "alice"); state.Code != http.StatusOK {
					t.Fatalf("propose %s: status=%d body=%s", address, state.Code, apitest.CutBody(state.Body.String()))
				}
			}
			return callerSend{target: "/api/v1/issues/" + made.Key + apitest.NodePath(address, route), body: body}
		}
	}
	add("POST /api/v1/issues/{key}/nodes/{id}/findings", onLens("findings", false, map[string]any{"text": "The queue grows under load."}))
	add("POST /api/v1/issues/{key}/nodes/{id}/settle", onLens("settle", true, none))
	add("POST /api/v1/issues/{key}/nodes/{id}/state", onLens("state", false, map[string]any{"state": graphstore.StateOvertaken}))
	add("POST /api/v1/issues/{key}/nodes/{id}/pointers", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": tour.Project(t), "title": "A requirement the tour constrains",
			"spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("file an issue with a requirement: status=%d body=%s", created.Code, apitest.CutBody(created.Body.String()))
		}
		made := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, tour.Database, made.Document)
		var requirement string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select ref_key || '#r1' from artifacts where id = $1::uuid`, made.Document).Scan(&requirement); err != nil {
			t.Fatalf("read the requirement's node: %v", err)
		}
		constrained := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/constraints",
			map[string]any{"standard": "Every write is idempotent.", "reference": "The keyed writes' README."}, "alice")
		if constrained.Code != http.StatusCreated {
			t.Fatalf("write a constraint on %s: status=%d body=%s", made.Key, constrained.Code, apitest.CutBody(constrained.Body.String()))
		}
		constraint := apitest.DecodeBody[struct {
			Address string `json:"address"`
		}](t, constrained).Address
		return callerSend{target: "/api/v1/issues/" + made.Key + apitest.NodePath(requirement, "pointers"), body: map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": core.PointerAppendForTest, "to": constraint,
		}}
	})

	add("PUT /api/v1/me/agents/{session_id}/state", func(*testing.T, *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/me/agents/" + apitest.TourSession + "/state", body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/asks/{id}/snooze", byID("/api/v1/me/asks/", "/snooze", ask, map[string]any{
		"snoozed_until": time.Now().Add(apitest.PastTheRun).UTC().Format(time.RFC3339),
	}))
	add("DELETE /api/v1/me/asks/{id}/snooze", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		asked := ask(t, tour)
		snoozed := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/me/asks/"+asked+"/snooze",
			map[string]any{"snoozed_until": time.Now().Add(apitest.PastTheRun).UTC().Format(time.RFC3339)}, "alice")
		if snoozed.Code != http.StatusOK {
			t.Fatalf("snooze ask %s: status=%d body=%s", asked, snoozed.Code, apitest.CutBody(snoozed.Body.String()))
		}
		return callerSend{target: "/api/v1/me/asks/" + asked + "/snooze"}
	})
	add("PUT /api/v1/me/documents/{id}/read", byID("/api/v1/me/documents/", "/read", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Document(t) },
		map[string]any{"version": 1}))
	add("PUT /api/v1/me/issues/{key}/state", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/me/issues/" + tour.Issue(t).Key + "/state", body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/threads/{id}/read", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/me/threads/" + comment(t, tour) + "/read", body: map[string]any{"read_through": now()}}
	})
	inbox := func(path, through string) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			project := tour.ProjectOf(t, tour.Issue(t))
			return callerSend{target: path, body: map[string]any{"project": []string{project}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss", inbox("/api/v1/me/inbox/dismiss", "dismiss_through"))
	add("POST /api/v1/me/inbox/read", inbox("/api/v1/me/inbox/read", "read_through"))
	byType := func(path, through string) callerWrite {
		return func(*testing.T, *testserver.RouteTour) callerSend {
			return callerSend{target: path, body: map[string]any{"type": []string{"decision"}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss-by-type", byType("/api/v1/me/inbox/dismiss-by-type", "dismiss_through"))
	add("POST /api/v1/me/inbox/read-by-type", byType("/api/v1/me/inbox/read-by-type", "read_through"))

	project := func(path string, body func(t *testing.T, tour *testserver.RouteTour, project string) any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			key := tour.ProjectOf(t, tour.Issue(t))
			return callerSend{target: "/api/v1/projects/" + key + path, body: body(t, tour, key)}
		}
	}
	add("PUT /api/v1/projects/{key}/default-assignee", project("/default-assignee", func(*testing.T, *testserver.RouteTour, string) any {
		return map[string]any{"assignee": "alice"}
	}))
	add("PUT /api/v1/projects/{key}/default-repository", project("/default-repository", func(*testing.T, *testserver.RouteTour, string) any {
		return map[string]any{"repo": "acme/" + strings.ToLower(uuid.NewString()[:8])}
	}))
	add("PUT /api/v1/projects/{key}/gated-steps", project("/gated-steps", func(*testing.T, *testserver.RouteTour, string) any {
		return map[string]any{"steps": []string{"spec"}}
	}))
	add("PUT /api/v1/projects/{key}/proven-sessions", project("/proven-sessions", func(*testing.T, *testserver.RouteTour, string) any { return none }))
	add("DELETE /api/v1/projects/{key}/proven-sessions", project("/proven-sessions", func(t *testing.T, tour *testserver.RouteTour, key string) any {
		if proven := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", none, "alice"); proven.Code != http.StatusOK {
			t.Fatalf("prove %s's sessions: status=%d body=%s", key, proven.Code, apitest.CutBody(proven.Body.String()))
		}
		return nil
	}))
	add("POST /api/v1/projects/{key}/architecture-source/sync", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key, _ := tour.ArchitectureSource(t)
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-source/sync"}
	})
	add("POST /api/v1/projects/{key}/architecture-sources/sync", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key, _ := tour.ArchitectureSource(t)
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-sources/sync"}
	})
	add("POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.Project(t)
		if saved := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/architecture-sources/"+callerArchRepo,
			map[string]any{"branch": "main"}, "alice"); saved.Code != http.StatusOK {
			t.Fatalf("save the architecture source %s of %s: status=%d body=%s", callerArchRepo, key, saved.Code, apitest.CutBody(saved.Body.String()))
		}
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-sources/" + callerArchRepo + "/sync"}
	})
	add("PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		return callerSend{target: "/api/v1/projects/" + key + "/spec-sources/" + tour.ArchitectureRepo(t), body: map[string]any{"branch": "main"}}
	})
	add("DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key, repo := tour.ProjectOf(t, tour.Issue(t)), tour.ArchitectureRepo(t)
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/spec-sources/"+repo, map[string]any{"branch": "main"}, "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of %s: status=%d body=%s", repo, key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return callerSend{target: "/api/v1/projects/" + key + "/spec-sources/" + repo}
	})
	passingResult := func(t *testing.T, tour *testserver.RouteTour, key string) any {
		if set := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/default-repository",
			map[string]any{"repo": callerResultsRepo}, "alice"); set.Code != http.StatusOK {
			t.Fatalf("set %s's default repository to %s: status=%d body=%s", key, callerResultsRepo, set.Code, apitest.CutBody(set.Body.String()))
		}
		return apitest.PassOf(apitest.ProbeCheck)
	}
	add("POST /api/v1/projects/{key}/results", project("/results", passingResult))
	add("POST /api/v2/projects/{key}/spec-check-results", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		return callerSend{target: "/api/v2/projects/" + key + "/spec-check-results", body: passingResult(t, tour, key)}
	})

	broker := func(path, action string, body any, answer func(record string) any) callerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) callerSend {
			record := "caller-" + uuid.NewString()
			tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+action, http.StatusOK, answer(record))
			return callerSend{target: path + record + action, body: body}
		}
	}
	add("POST /api/v1/credential-requests/{id}/approve", broker("/api/v1/credential-requests/", "/approve", map[string]any{"code": "ABCD-1234"},
		func(string) any { return map[string]any{"credential_id": "caller-credential", "state": "approved"} }))
	add("POST /api/v1/credential-requests/{id}/deny", broker("/api/v1/credential-requests/", "/deny", map[string]any{"code": "ABCD-1234"},
		func(string) any { return map[string]any{"state": "denied"} }))
	add("POST /api/v1/credential-requests/{id}/dismiss", broker("/api/v1/credential-requests/", "/dismiss", nil,
		func(record string) any {
			return map[string]any{"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z"}
		}))
	revoke := func(path string) callerWrite {
		return func(*testing.T, *testserver.RouteTour) callerSend {
			return callerSend{target: path + uuid.NewString() + "/revoke"}
		}
	}
	add("POST /api/v1/credential-grants/{id}/revoke", revoke("/api/v1/credential-grants/"))
	add("POST /api/v1/machine-logins/{id}/revoke", revoke("/api/v1/machine-logins/"))
	add("POST /api/v1/signins/{id}/revoke", revoke("/api/v1/signins/"))

	daemon := map[string]any{"state_url": "http://legion-tour.example:13370"}
	settings := map[string]any{
		"deploy_repo": callerArchRepo, "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{"octocat"},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		add("PUT "+prefix+"/projects/{key}/legion/daemon", func(t *testing.T, tour *testserver.RouteTour) callerSend {
			return callerSend{target: prefix + "/projects/" + tour.ProjectOf(t, tour.Issue(t)) + "/legion/daemon", body: daemon}
		})
		add("DELETE "+prefix+"/projects/{key}/legion/daemon", func(t *testing.T, tour *testserver.RouteTour) callerSend {
			key := tour.ProjectOf(t, tour.Issue(t))
			if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", daemon, "alice"); put.Code != http.StatusOK {
				t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, apitest.CutBody(put.Body.String()))
			}
			return callerSend{target: prefix + "/projects/" + key + "/legion/daemon"}
		})
	}
	add("PUT /api/v2/settings/delivery", func(*testing.T, *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/settings/delivery", body: settings}
	})

	add("PATCH /api/v1/asks/{id}", byID("/api/v1/asks/", "", aliceAsk, map[string]any{"question": "Which way does alice go now?"}))
	add("PATCH /api/v1/issues/{key}", issue("", func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
		return map[string]any{"title": "The tour renamed this issue"}
	}))
	add("POST /api/v1/artifacts/{id}/reviews", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/artifacts/" + tour.Issue(t).Document + "/reviews", body: map[string]any{"state": "approved"}}
	})
	add("POST /api/v1/broadcasts", func(*testing.T, *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/broadcasts", body: map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient}}}
	})
	add("POST /api/v1/results/{id}/retract", byID("/api/v1/results/", "/retract", func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.Result(t, tour.Issue(t))
	}, map[string]any{"reason": "The tour ran it at the wrong commit."}))

	document := func(t *testing.T, tour *testserver.RouteTour, pattern string, body any) callerSend {
		target := strings.ReplaceAll(pattern, "{id}", tour.Document(t))
		return callerSend{target: strings.ReplaceAll(target, "{point}", "after-commit"), body: body}
	}
	onDocument := func(mount string, body any) {
		hook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
			return document(t, tour, pattern, body)
		})
	}
	plain := func(mount string, body any) {
		hook(mount, func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
			return callerSend{target: pattern, body: body}
		})
	}
	hook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			raw: []byte(`{"v":1,"kind":"test"}`), contentType: "application/json"}
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/hold-persistence", map[string]any{"duration": "10ms"})
	onDocument("PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", nil)
	hook("DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		armed := document(t, tour, pattern, nil)
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, armed.target, nil, "alice"); put.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", armed.target, put.Code, apitest.CutBody(put.Body.String()))
		}
		return armed
	})
	pauseOn := func(mount, point string, armed bool) {
		hook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
			fresh := tour.IssueDocument(t, tour.Issue(t).Key, "pause-"+uuid.NewString()+".md", "A document the tour pauses.\n").ID
			target := strings.ReplaceAll(strings.ReplaceAll(pattern, "{id}", fresh), "{point}", point)
			if armed {
				if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, target, nil, "alice"); put.Code != http.StatusNoContent {
					t.Fatalf("arm the pause %s: status=%d body=%s", target, put.Code, apitest.CutBody(put.Body.String()))
				}
			}
			return callerSend{target: target}
		})
	}
	pauseOn("PUT /api/v1/artifacts/{id}/_test/socket-pauses/{point}", "before-token", false)
	pauseOn("DELETE /api/v1/artifacts/{id}/_test/socket-pauses/{point}", "before-token", true)
	pauseOn("PUT /api/v1/artifacts/{id}/_test/write-pauses/{point}", "after-read", false)
	pauseOn("DELETE /api/v1/artifacts/{id}/_test/write-pauses/{point}", "after-read", true)
	pauseOn("PUT /api/v1/artifacts/{id}/_test/compaction-pauses/{point}", "after-fold", false)
	pauseOn("DELETE /api/v1/artifacts/{id}/_test/compaction-pauses/{point}", "after-fold", true)
	onDocument("POST /api/v1/artifacts/{id}/_test/compactions", map[string]any{})
	onDocument("POST /api/v1/artifacts/{id}/_test/delete-mark", map[string]any{"action": "clear"})
	plain("PUT /api/v1/artifacts/_test/create-staged", map[string]any{"on": false})
	plain("PUT /api/v1/artifacts/_test/safe-delete", map[string]any{})
	plain("PUT /api/v1/artifacts/_test/room-faults", map[string]any{})
	hook("POST /api/v1/issues/{key}/_test/events", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key),
			body: map[string]any{"type": "artifact.restored", "payload": map[string]any{}}}
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/newer-content", nil)
	onDocument("POST /api/v1/artifacts/{id}/_test/outside-schema", nil)
	hook("POST /api/v1/artifacts/{id}/_test/block-cut", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		document := tour.IssueDocument(t, tour.Issue(t).Key, "tasks.md", "- [x] A task the tour cuts\n")
		return callerSend{target: strings.ReplaceAll(pattern, "{id}", document.ID), body: map[string]any{
			"block_id": tour.FirstBlock(t, document.ID), "excerpt": "- [x] <!-- -->", "text_gone": true,
		}}
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/emptied-task", nil)
	onDocument("POST /api/v1/artifacts/{id}/_test/stored-version", map[string]any{"markdown": "- [x] one\n"})
	plain("POST /api/v1/artifacts/_test/quiesce", nil)
	plain("PUT /api/v1/artifacts/_test/version-pass", nil)
	plain("POST /api/v1/database/_test/forget", nil)
	hook("POST /api/v1/github/_test/age", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
			values ('acme/widgets', 3130, 'PUBLIC', 1, now()) on conflict (repository) do nothing`); err != nil {
			t.Fatalf("record acme/widgets's visibility: %v", err)
		}
		return callerSend{target: pattern, body: map[string]any{"kind": "visibility", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1000}}
	})
	plain("POST /api/v1/live/_test/disconnect", nil)
	plain("POST /api/v1/live/_test/rotate", nil)
	plain("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""})
	plain("POST /api/v1/writes/_test/slow", map[string]any{"method": "POST", "path": "/api/v1/issues", "delay_ms": 0})
	pause := func(mount, first string, settled int) {
		hook(mount, func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
			if answer := apitest.DispatchRequest(t, tour.Handler, first, pattern, nil, "alice"); answer.Code != http.StatusOK && answer.Code != settled {
				t.Fatalf("%s %s first: status=%d body=%s", first, pattern, answer.Code, apitest.CutBody(answer.Body.String()))
			}
			return callerSend{target: pattern}
		})
	}
	pause("PUT /api/v1/issues/_test/task-progress-worker/pause", http.MethodDelete, http.StatusNotFound)
	pause("DELETE /api/v1/issues/_test/task-progress-worker/pause", http.MethodPut, http.StatusConflict)
	hook("POST /api/v1/issues/{key}/_test/ask-repair", func(t *testing.T, tour *testserver.RouteTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.Issue(t).Key), body: map[string]any{"ask_id": ask(t, tour)}}
	})
	add("POST /api/v2/session-moves", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves", body: map[string]any{"sandbox_uid": callerSessionMoveSandbox, "registration_proof": "callers-proof"}}
	})
	add("POST /api/v2/session-moves/assign", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/assign", body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice", "generation": "2026-12-21T14:25:00Z"}}
	})
	add("POST /api/v2/session-moves/consume", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/consume", body: map[string]any{"session_id": apitest.TourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice"}}
	})
	add("POST /api/v2/hosted-ci/facts", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/hosted-ci/facts", body: map[string]any{"repository": "example-org/example-repo",
			"workflow": ".github/workflows/envoy.yaml", "ref": "refs/heads/main", "run_id": 30000001, "run_attempt": 1}}
	})
	add("POST /api/v2/hosted-ci/census/requests", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/hosted-ci/census/requests", body: map[string]any{"version": 1, "scope": callerHostedCIScope}}
	})
	add("PUT /api/v2/hosted-ci/census/{census_id}/receipt", func(_ *testing.T, _ *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/hosted-ci/census/" + callerHostedCICensus + "/receipt?request_id=" + callerHostedCIRequest,
			body: map[string]any{"version": 1, "census_id": callerHostedCICensus, "request_ids": []string{callerHostedCIRequest}, "scope": callerHostedCIScope}}
	})
	return requests
}

var callerHostedCIScope = map[string]string{"repository": "example-org/example-repo", "workflow": ".github/workflows/envoy.yaml", "branch": "main", "event": "workflow_dispatch"}

const (
	callerHostedCICensus  = "0123456789abcdef0123456789abcdef"
	callerHostedCIRequest = "fedcba9876543210fedcba9876543210"
)

const callerSessionMoveSandbox = "0b5c3a8e-1f2d-4c6b-9a7e-3d2f1e0c9b8a"

const callerPremortem = `# Pre-mortem

## Verdict (confidence: high)

The writes queue behind the read.

## The ten ways it goes wrong

### 1. The writes queue

- **Early warning:** The queue grows.
- **Prevention:** Bound it.

## What a world-class implementation looks like

Every write is bounded.

## The smallest first slice that proves the model

One bounded queue.
`
