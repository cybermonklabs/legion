//go:build testhooks

package callerfixture

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CallerWrite func(t *testing.T, tour *testserver.RouteTour) CallerSend

func CallerWrites() map[string]CallerRequest {
	requests := map[string]CallerRequest{}
	for mount, write := range CallerWriteSends() {
		requests[mount] = func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
			return w.WritesBuild(m, func(t *testing.T) CallerSend {
				t.Helper()
				return write(t, w.Tour)
			})
		}
	}
	return requests
}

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

func callerAsk(t *testing.T, tour *testserver.RouteTour) string { return tour.Ask(t, tour.Issue(t)) }

func callerHook(mount string, write func(t *testing.T, tour *testserver.RouteTour, pattern string) CallerSend) map[string]CallerWrite {
	writes := map[string]CallerWrite{}
	method, pattern, _ := strings.Cut(mount, " ")
	for _, at := range []string{pattern, core.TestHookV2PatternForTest(pattern)} {
		writes[method+" "+at] = func(t *testing.T, tour *testserver.RouteTour) CallerSend { return write(t, tour, at) }
	}
	return writes
}

// A spec check's result is taken only for the project's default repository, at a commit whose check
// run Dispatch holds a record of.
func callerPassingResult(t *testing.T, tour *testserver.RouteTour, key string) any {
	t.Helper()
	testserver.SetDefaultRepository(t, tour.Handler, key, callerResultsRepo)
	cieventstest.New(t, tour.Database.Pool).Runs(apitest.SpecResultCheckRun(apitest.SpecResultsCheckRun, "go-checks", apitest.SpecResultsCommit))
	return apitest.PassOf(apitest.ProbeCheck)
}

func callerPlainHook(mount string, body any) map[string]CallerWrite {
	return callerHook(mount, func(_ *testing.T, _ *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: pattern, Body: body}
	})
}

var callerWriteRows apitest.ModuleRows[CallerWrite]

func CallerWriteSends() map[string]CallerWrite {
	writes := map[string]CallerWrite{}
	add := func(mount string, write CallerWrite) {
		method, _, _ := strings.Cut(mount, " ")
		if _, twice := writes[mount]; twice {
			panic("callerWriteSends names " + mount + " twice")
		}
		writes[mount] = func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			t.Helper()
			send := write(t, tour)
			send.Method = method
			return send
		}
	}
	issue := func(path string, body func(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			made := tour.Issue(t)
			return CallerSend{Target: "/api/v1/issues/" + made.Key + path, Body: body(t, tour, made)}
		}
	}
	byID := func(prefix, suffix string, object func(t *testing.T, tour *testserver.RouteTour) string, body any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			return CallerSend{Target: prefix + object(t, tour) + suffix, Body: body}
		}
	}
	none := map[string]any{}
	comment := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.Issue(t)) }
	aliceAsk := func(t *testing.T, tour *testserver.RouteTour) string {
		made := tour.Issue(t)
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/asks",
			map[string]any{"question": "Which way does alice go?"}, "alice")
		return testserver.IdOf(t, "alice's ask", created)
	}
	now := func() string { return apitest.DriveClock(0, time.RFC3339Nano) }

	add("POST /api/v2/issues/{key}/search-intake", func(t *testing.T, tour *testserver.RouteTour) callerSend {
		t.Helper()
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into new_issue_settings (label, session, updated_by) values ('', $1, '{}')
			on conflict (singleton) do update set session = excluded.session`, apitest.TourRecipient); err != nil {
			t.Fatalf("configure the search intake session: %v", err)
		}
		if _, err := tour.Database.Pool.Exec(t.Context(), `
			insert into duty_holds (name, holder, token, expires_at) values ('dispatch-outbox', gen_random_uuid(), $1, now() + interval '1 day')
			on conflict (name) do update set token = excluded.token, expires_at = excluded.expires_at`,
			model.SearchIntakeRelayTokenPrefix+"callers"); err != nil {
			t.Fatalf("hold the outbox as a relay that reads search intakes: %v", err)
		}
		return callerSend{target: "/api/v2/issues/" + tour.Issue(t).Key + "/search-intake",
			body: map[string]any{"body": "A search the tour captures.", "session": apitest.TourRecipient}}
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
	add("PUT /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/comments/" + comment(t, tour) + "/followers/" + apitest.TourSession, Body: none}
	})
	add("DELETE /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		thread := comment(t, tour)
		followed := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/comments/"+thread+"/followers/"+apitest.TourSession, none, "alice")
		if followed.Code != http.StatusNoContent {
			t.Fatalf("follow comment %s as %s: status=%d body=%s", thread, apitest.TourSession, followed.Code, apitest.CutBody(followed.Body.String()))
		}
		return CallerSend{Target: "/api/v1/comments/" + thread + "/followers/" + apitest.TourSession, Body: none}
	})
	add("POST /api/v1/comments/{id}/reply", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/comments/" + tour.MentionedComment(t, tour.Issue(t)) + "/reply",
			Body: map[string]any{"attempt": 1, "body": "The tour can ship.", "actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})

	add("POST /api/v1/messages/{id}/reply", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/messages/" + tour.TargetedMessage(t, tour.Issue(t)) + "/reply",
			Body: map[string]any{"attempt": 1, "body": "Green.", "actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})
	add("POST /api/v1/messages/{id}/deliveries/{attempt}/accept", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/messages/" + tour.DirectMessage(t) + "/deliveries/1/accept",
			Body: map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}}}
	})

	add("POST /api/v1/asks/{id}/answer", byID("/api/v1/asks/", "/answer", aliceAsk, map[string]any{"text": "Yes.", "expected_edited_at": nil}))
	add("POST /api/v1/asks/{id}/decline", byID("/api/v1/asks/", "/decline", aliceAsk, map[string]any{"note": "Decide it yourself."}))
	add("POST /api/v1/asks/{id}/resolve", byID("/api/v1/asks/", "/resolve", callerAsk, map[string]any{"kind": "resolved", "reason": "Settled on the issue."}))
	add("PUT /api/v1/asks/{id}/asked-of", byID("/api/v1/asks/", "/asked-of", callerAsk, map[string]any{"asked_of": "alice"}))
	add("PUT /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/asks/" + callerAsk(t, tour) + "/followers/session-tour-follower-" + uuid.NewString()[:8], Body: none}
	})
	add("DELETE /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/asks/" + callerAsk(t, tour) + "/followers/" + apitest.TourSession, Body: none}
	})
	add("PUT /api/v1/asks/{id}/agreement", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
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
		return CallerSend{Target: "/api/v1/asks/" + asked + "/agreement", Body: map[string]any{"answer_event_id": event, "agreed": true}}
	})

	add("POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		made := tour.Issue(t)
		block, sum := tour.Decision(t, made)
		var document string
		if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, made.Key).Scan(&document); err != nil {
			t.Fatalf("read the decisions document of %s: %v", made.Key, err)
		}
		return CallerSend{Target: "/api/v1/artifacts/" + document + "/blocks/" + block + "/keep", Body: map[string]any{"text_sha256": sum}}
	})
	add("POST /api/v1/artifacts/{id}/versions/{number}/reviews", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/artifacts/" + tour.Issue(t).Document + "/versions/1/reviews", Body: map[string]any{"state": "approved"}}
	})
	slugged := func(suffix string, body func() any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			made := tour.Issue(t)
			return CallerSend{Target: "/api/v1/issues/" + made.Key + "/artifacts/" + tour.SlugOf(t, made.Document) + suffix, Body: body()}
		}
	}
	insertLine := func() any {
		return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
	}
	named := func() any { return map[string]any{"summary": "The version the tour names."} }
	add("POST /api/v1/issues/{key}/artifacts/{slug}/edits", slugged("/edits", insertLine))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/versions", slugged("/versions", named))
	projectSlugged := func(suffix string, body func() any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			project := tour.ProjectOf(t, tour.Issue(t))
			document := testserver.CreateProjectDocument(t, tour.Handler, project, "notes-"+uuid.NewString()[:8]+".md", "# Notes\n\nA passage the tour reads.\n")
			testserver.AwaitSettled(t, tour.Database, document.ID)
			return CallerSend{Target: "/api/v1/projects/" + project + "/artifacts/" + document.Slug + suffix, Body: body()}
		}
	}
	add("POST /api/v1/projects/{key}/artifacts/{slug}/edits", projectSlugged("/edits", insertLine))
	add("POST /api/v1/projects/{key}/artifacts/{slug}/versions", projectSlugged("/versions", named))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		made := tour.Issue(t)
		premortem := tour.IssueDocument(t, made.Key, "premortem.md", callerPremortem)
		return CallerSend{Target: "/api/v1/issues/" + made.Key + "/artifacts/" + premortem.Slug + "/premortem-convert", Body: map[string]any{
			"prevented_by": []map[string]any{{"risk": 1, "checks": []string{}, "reason": "No check prevents it yet."}},
		}}
	})

	add("POST /api/v1/issues/{key}/handoffs/{phase}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/issues/" + tour.Issue(t).Key + "/handoffs/plan", Body: map[string]any{"body": `{"plan":"the tour"}`}}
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
		invoked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+made.Key+"/lenses", map[string]any{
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
	onLens := func(route string, proposed bool, body any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			made := tour.Issue(t)
			address := "lens/" + lens(t, tour, made, "botec").ID
			if proposed {
				if state := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+apitest.NodePath(address, "state"),
					map[string]any{"state": graphstore.StateProposed}, "alice"); state.Code != http.StatusOK {
					t.Fatalf("propose %s: status=%d body=%s", address, state.Code, apitest.CutBody(state.Body.String()))
				}
			}
			return CallerSend{Target: "/api/v1/issues/" + made.Key + apitest.NodePath(address, route), Body: body}
		}
	}
	add("POST /api/v1/issues/{key}/nodes/{id}/findings", onLens("findings", false, map[string]any{"text": "The queue grows under load."}))
	add("POST /api/v1/issues/{key}/nodes/{id}/settle", onLens("settle", true, none))
	add("POST /api/v1/issues/{key}/nodes/{id}/state", onLens("state", false, map[string]any{"state": graphstore.StateOvertaken}))
	add("POST /api/v1/issues/{key}/nodes/{id}/pointers", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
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
		return CallerSend{Target: "/api/v1/issues/" + made.Key + apitest.NodePath(requirement, "pointers"), Body: map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": issuekit.PointerAppendForTest, "to": constraint,
		}}
	})

	add("PUT /api/v1/me/agents/{session_id}/state", func(*testing.T, *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/me/agents/" + apitest.TourSession + "/state", Body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/documents/{id}/read", byID("/api/v1/me/documents/", "/read", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Document(t) },
		map[string]any{"version": 1}))
	add("PUT /api/v1/me/issues/{key}/state", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/me/issues/" + tour.Issue(t).Key + "/state", Body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/threads/{id}/read", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/me/threads/" + comment(t, tour) + "/read", Body: map[string]any{"read_through": now()}}
	})
	replied := func(t *testing.T, tour *testserver.RouteTour) string {
		t.Helper()
		made := tour.Issue(t)
		answered := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/comments", map[string]any{
			"body": "The tour answers.", "reply_to": tour.Comment(t, made), "actor": map[string]any{"kind": "session", "id": apitest.TourSession},
		})
		if answered.Code != http.StatusCreated {
			t.Fatalf("answer alice's thread on %s: status=%d body=%s", made.Key, answered.Code, apitest.CutBody(answered.Body.String()))
		}
		return tour.ProjectOf(t, made)
	}
	inbox := func(path, through string) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			project := replied(t, tour)
			return CallerSend{Target: path, Body: map[string]any{"project": []string{project}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss", inbox("/api/v1/me/inbox/dismiss", "dismiss_through"))
	add("POST /api/v1/me/inbox/read", inbox("/api/v1/me/inbox/read", "read_through"))
	byType := func(path, through string) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			replied(t, tour)
			return CallerSend{Target: path, Body: map[string]any{"type": []string{"comment"}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss-by-type", byType("/api/v1/me/inbox/dismiss-by-type", "dismiss_through"))
	add("POST /api/v1/me/inbox/read-by-type", byType("/api/v1/me/inbox/read-by-type", "read_through"))

	project := func(path string, body func(t *testing.T, tour *testserver.RouteTour, project string) any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			key := tour.ProjectOf(t, tour.Issue(t))
			return CallerSend{Target: "/api/v1/projects/" + key + path, Body: body(t, tour, key)}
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
		if proven := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v2/projects/"+key, map[string]any{"proven_sessions": true}, "alice"); proven.Code != http.StatusOK {
			t.Fatalf("prove %s's sessions: status=%d body=%s", key, proven.Code, apitest.CutBody(proven.Body.String()))
		}
		return nil
	}))
	imported := func(t *testing.T, tour *testserver.RouteTour) string {
		t.Helper()
		key := tour.Project(t)
		testserver.PutSource(t, tour.Handler, key, callerArchRepo, "main")
		return key
	}
	for _, sync := range []string{"/architecture-source/sync", "/architecture-sources/sync"} {
		add("POST /api/v1/projects/{key}"+sync, func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			return CallerSend{Target: "/api/v1/projects/" + imported(t, tour) + sync}
		})
	}
	add("POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/projects/" + imported(t, tour) + "/architecture-sources/" + callerArchRepo + "/sync"}
	})
	add("PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		return CallerSend{Target: "/api/v1/projects/" + key + "/spec-sources/" + tour.ArchitectureRepo(t), Body: map[string]any{"branch": "main"}}
	})
	add("DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		key, repo := tour.ProjectOf(t, tour.Issue(t)), tour.ArchitectureRepo(t)
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/spec-sources/"+repo, map[string]any{"branch": "main"}, "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of %s: status=%d body=%s", repo, key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return CallerSend{Target: "/api/v1/projects/" + key + "/spec-sources/" + repo}
	})
	add("POST /api/v1/projects/{key}/results", project("/results", callerPassingResult))

	broker := func(path, action string, body any, answer func(record string) any) CallerWrite {
		return func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			record := "caller-" + uuid.NewString()
			tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+action, http.StatusOK, answer(record))
			return CallerSend{Target: path + record + action, Body: body}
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
	add("POST /api/v1/credential-grants/{id}/revoke", func(*testing.T, *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/credential-grants/" + uuid.NewString() + "/revoke"}
	})

	add("PATCH /api/v1/asks/{id}", byID("/api/v1/asks/", "", aliceAsk, map[string]any{"question": "Which way does alice go now?"}))
	add("PATCH /api/v1/issues/{key}", issue("", func(*testing.T, *testserver.RouteTour, apitest.TourIssue) any {
		return map[string]any{"title": "The tour renamed this issue"}
	}))
	add("POST /api/v1/artifacts/{id}/reviews", func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		return CallerSend{Target: "/api/v1/artifacts/" + tour.Issue(t).Document + "/reviews", Body: map[string]any{"state": "approved"}}
	})
	add("POST /api/v1/results/{id}/retract", byID("/api/v1/results/", "/retract", func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.Result(t, tour.Issue(t))
	}, map[string]any{"reason": "The tour ran it at the wrong commit."}))

	for mount, write := range callerWriteRows.All() {
		add(mount, write)
	}
	return writes
}
