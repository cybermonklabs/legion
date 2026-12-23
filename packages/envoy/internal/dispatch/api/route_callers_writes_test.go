package api

// route_callers_writes_test.go is the valid request of every write the route tour does not walk
// (callerWrites): the /api/v1 route files, which answer under a body of their own, and the test
// hooks that write, at their /api/v1 path and their /api/v2/_test path, each made on the writes'
// world's tour as the route's own tests make it, with the state the write needs to succeed: a
// pre-mortem the document reads as one, an architecture source GitHub answers whole, a project
// whose default repository is a CI job's run's, an armed pause for each pause a hook releases, and
// a repository's visibility for the hook that ages it.

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// callerWrite makes one write's request on the writes' world's tour: its target and its body.
type callerWrite func(t *testing.T, tour *routeTour) callerSend

// callerWrites is the valid request of every write the route tour does not walk, by mount.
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
	// hook is a test hook's write at its /api/v1 path and at its /api/v2/_test path, whose
	// request is the same.
	hook := func(mount string, write func(t *testing.T, tour *routeTour, pattern string) callerSend) {
		method, pattern, _ := strings.Cut(mount, " ")
		for _, at := range []string{pattern, testHookV2Pattern(pattern)} {
			add(method+" "+at, func(t *testing.T, tour *routeTour) callerSend { return write(t, tour, at) })
		}
	}
	issue := func(path string, body func(t *testing.T, tour *routeTour, issue tourIssue) any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			made := tour.issue(t)
			return callerSend{target: "/api/v1/issues/" + made.Key + path, body: body(t, tour, made)}
		}
	}
	byID := func(prefix, suffix string, object func(t *testing.T, tour *routeTour) string, body any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			return callerSend{target: prefix + object(t, tour) + suffix, body: body}
		}
	}
	none := map[string]any{}
	comment := func(t *testing.T, tour *routeTour) string { return tour.comment(t, tour.issue(t)) }
	ask := func(t *testing.T, tour *routeTour) string { return tour.ask(t, tour.issue(t)) }
	aliceAsk := func(t *testing.T, tour *routeTour) string {
		made := tour.issue(t)
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/asks",
			map[string]any{"question": "Which way does alice go?"}, "alice")
		return idOf(t, "alice's ask", created)
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	// The comments: a thread's state, its followers, and a delivery's reply.
	add("POST /api/v1/comments/{id}/resolve", byID("/api/v1/comments/", "/resolve", comment, nil))
	add("POST /api/v1/comments/{id}/reopen", byID("/api/v1/comments/", "/reopen", func(t *testing.T, tour *routeTour) string {
		return tour.resolvedComment(t, tour.issue(t))
	}, nil))
	add("POST /api/v1/comments/{id}/accept", byID("/api/v1/comments/", "/accept", func(t *testing.T, tour *routeTour) string {
		return tour.suggestion(t, tour.issue(t), true)
	}, nil))
	add("POST /api/v1/comments/{id}/reject", byID("/api/v1/comments/", "/reject", func(t *testing.T, tour *routeTour) string {
		return tour.suggestion(t, tour.issue(t), false)
	}, nil))
	add("PUT /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/comments/" + comment(t, tour) + "/followers/" + tourSession, body: none}
	})
	add("DELETE /api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, tour *routeTour) callerSend {
		thread := comment(t, tour)
		followed := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/comments/"+thread+"/followers/"+tourSession, none, "alice")
		if followed.Code != http.StatusNoContent {
			t.Fatalf("follow comment %s as %s: status=%d body=%s", thread, tourSession, followed.Code, cutBody(followed.Body.String()))
		}
		return callerSend{target: "/api/v1/comments/" + thread + "/followers/" + tourSession, body: none}
	})
	add("POST /api/v1/comments/{id}/reply", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/comments/" + tour.mentionedComment(t, tour.issue(t)) + "/reply",
			body: map[string]any{"attempt": 1, "body": "The tour can ship.", "actor": map[string]any{"kind": "session", "id": tourRecipient}}}
	})

	// The messages: a delivery's reply and its acceptance.
	add("POST /api/v1/messages/{id}/reply", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/messages/" + tour.targetedMessage(t, tour.issue(t)) + "/reply",
			body: map[string]any{"attempt": 1, "body": "Green.", "actor": map[string]any{"kind": "session", "id": tourRecipient}}}
	})
	add("POST /api/v1/messages/{id}/deliveries/{attempt}/accept", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/messages/" + tour.directMessage(t) + "/deliveries/1/accept",
			body: map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}}}
	})

	// The asks: an answer, a decline, a resolve, the person it is asked of, and an answer's
	// agreement.
	add("POST /api/v1/asks/{id}/answer", byID("/api/v1/asks/", "/answer", aliceAsk, map[string]any{"text": "Yes.", "expected_edited_at": nil}))
	add("POST /api/v1/asks/{id}/decline", byID("/api/v1/asks/", "/decline", aliceAsk, map[string]any{"note": "Decide it yourself."}))
	add("POST /api/v1/asks/{id}/resolve", byID("/api/v1/asks/", "/resolve", ask, map[string]any{"kind": "resolved", "reason": "Settled on the issue."}))
	add("PUT /api/v1/asks/{id}/asked-of", byID("/api/v1/asks/", "/asked-of", ask, map[string]any{"asked_of": "alice"}))
	// An ask's followers at /api/v1 read the session a body names, so each request sends a JSON
	// body: a session that is not yet a follower is added, and the asking session, which follows its
	// own ask, is removed.
	add("PUT /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/asks/" + ask(t, tour) + "/followers/session-tour-follower-" + uuid.NewString()[:8], body: none}
	})
	add("DELETE /api/v1/asks/{id}/followers/{session_id}", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/asks/" + ask(t, tour) + "/followers/" + tourSession, body: none}
	})
	add("PUT /api/v1/asks/{id}/agreement", func(t *testing.T, tour *routeTour) callerSend {
		asked := aliceAsk(t, tour)
		answered := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+asked+"/answer",
			map[string]any{"text": "Yes.", "expected_edited_at": nil}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("answer ask %s: status=%d body=%s", asked, answered.Code, cutBody(answered.Body.String()))
		}
		answers := answerEventIDsOf(t, tour.database, asked)
		if len(answers) == 0 {
			t.Fatalf("ask %s holds no answer event once answered", asked)
		}
		event := answers[len(answers)-1]
		return callerSend{target: "/api/v1/asks/" + asked + "/agreement", body: map[string]any{"answer_event_id": event, "agreed": true}}
	})

	// The documents: a decision's keep, a review of a version, and the edits and named versions
	// of a document addressed by its slug.
	add("POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", func(t *testing.T, tour *routeTour) callerSend {
		made := tour.issue(t)
		block, sum := tour.decision(t, made)
		var document string
		if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, made.Key).Scan(&document); err != nil {
			t.Fatalf("read the decisions document of %s: %v", made.Key, err)
		}
		return callerSend{target: "/api/v1/artifacts/" + document + "/blocks/" + block + "/keep", body: map[string]any{"text_sha256": sum}}
	})
	add("POST /api/v1/artifacts/{id}/versions/{number}/reviews", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/artifacts/" + tour.issue(t).Document + "/versions/1/reviews", body: map[string]any{"state": "approved"}}
	})
	slugged := func(suffix string, body func() any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			made := tour.issue(t)
			return callerSend{target: "/api/v1/issues/" + made.Key + "/artifacts/" + tour.slugOf(t, made.Document) + suffix, body: body()}
		}
	}
	insertLine := func() any {
		return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the tour adds."}}}
	}
	named := func() any { return map[string]any{"summary": "The version the tour names."} }
	add("POST /api/v1/issues/{key}/artifacts/{slug}/edits", slugged("/edits", insertLine))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/versions", slugged("/versions", named))
	projectSlugged := func(suffix string, body func() any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			project := tour.projectOf(t, tour.issue(t))
			document := createProjectDocument(t, tour.handler, project, "notes-"+uuid.NewString()[:8]+".md", "# Notes\n\nA passage the tour reads.\n")
			awaitSettled(t, tour.database, document.ID)
			return callerSend{target: "/api/v1/projects/" + project + "/artifacts/" + document.Slug + suffix, body: body()}
		}
	}
	add("POST /api/v1/projects/{key}/artifacts/{slug}/edits", projectSlugged("/edits", insertLine))
	add("POST /api/v1/projects/{key}/artifacts/{slug}/versions", projectSlugged("/versions", named))
	add("POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", func(t *testing.T, tour *routeTour) callerSend {
		made := tour.issue(t)
		premortem := tour.issueDocument(t, made.Key, "premortem.md", callerPremortem)
		return callerSend{target: "/api/v1/issues/" + made.Key + "/artifacts/" + premortem.Slug + "/premortem-convert", body: map[string]any{
			"prevented_by": []map[string]any{{"risk": 1, "checks": []string{}, "reason": "No check prevents it yet."}},
		}}
	})

	// The issues: a handoff by its phase, the design gates and a status change, and the tree's
	// constraints, risks and nodes.
	add("POST /api/v1/issues/{key}/handoffs/{phase}", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/issues/" + tour.issue(t).Key + "/handoffs/plan", body: map[string]any{"body": `{"plan":"the tour"}`}}
	})
	add("PUT /api/v1/issues/{key}/design-gates", issue("/design-gates", func(_ *testing.T, _ *routeTour, made tourIssue) any {
		return map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": made.Document}}}
	}))
	add("POST /api/v1/issues/{key}/status-change", issue("/status-change", func(*testing.T, *routeTour, tourIssue) any {
		return map[string]any{"status": "in_progress"}
	}))
	add("POST /api/v1/issues/{key}/constraints", issue("/constraints", func(*testing.T, *routeTour, tourIssue) any {
		return map[string]any{"standard": "Every write is idempotent.", "reference": "The keyed writes' README."}
	}))
	// lens invokes a lens of kind on made's spec as alice, as the reasoning routes' own tests do
	// (reasoningRig.invoke), and answers it.
	lens := func(t *testing.T, tour *routeTour, made tourIssue, kind string) lensInvoked {
		invoked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/lenses", map[string]any{
			"kind": kind, "on": "dispatch://" + made.Key + "/spec",
		}, "alice")
		if invoked.Code != http.StatusCreated {
			t.Fatalf("invoke a %s lens on %s's spec: status=%d body=%s", kind, made.Key, invoked.Code, cutBody(invoked.Body.String()))
		}
		return decodeBody[lensInvoked](t, invoked)
	}
	add("POST /api/v1/issues/{key}/risks", issue("/risks", func(t *testing.T, tour *routeTour, made tourIssue) any {
		return map[string]any{"lens": lens(t, tour, made, graphstore.LensKindPreMortem).Address, "heading": "Writes queue.",
			"early_warning": "The queue grows.", "prevention": "Bound it."}
	}))
	// onLens is a write of a lens's own route, at its store address (nodePath), with body; where
	// proposed is set, the lens is proposed first, as a settle needs.
	onLens := func(route string, proposed bool, body any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			made := tour.issue(t)
			address := "lens/" + lens(t, tour, made, "botec").ID
			if proposed {
				if state := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+made.Key+nodePath(address, "state"),
					map[string]any{"state": graphstore.StateProposed}, "alice"); state.Code != http.StatusOK {
					t.Fatalf("propose %s: status=%d body=%s", address, state.Code, cutBody(state.Body.String()))
				}
			}
			return callerSend{target: "/api/v1/issues/" + made.Key + nodePath(address, route), body: body}
		}
	}
	add("POST /api/v1/issues/{key}/nodes/{id}/findings", onLens("findings", false, map[string]any{"text": "The queue grows under load."}))
	add("POST /api/v1/issues/{key}/nodes/{id}/settle", onLens("settle", true, none))
	add("POST /api/v1/issues/{key}/nodes/{id}/state", onLens("state", false, map[string]any{"state": graphstore.StateOvertaken}))
	// A requirement of a spec of its own is constrained by a constraint of its issue, as the
	// reasoning routes' own tests point one (author_only_node_test.go).
	add("POST /api/v1/issues/{key}/nodes/{id}/pointers", func(t *testing.T, tour *routeTour) callerSend {
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": tour.project(t), "title": "A requirement the tour constrains",
			"spec": "An opening paragraph.\n\n:::requirement{#r1}\nEvery write is idempotent.\n:::\n",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("file an issue with a requirement: status=%d body=%s", created.Code, cutBody(created.Body.String()))
		}
		made := decodeBody[tourIssue](t, created)
		awaitSettled(t, tour.database, made.Document)
		var requirement string
		if err := tour.database.Pool.QueryRow(t.Context(), `select ref_key || '#r1' from artifacts where id = $1::uuid`, made.Document).Scan(&requirement); err != nil {
			t.Fatalf("read the requirement's node: %v", err)
		}
		constrained := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+made.Key+"/constraints",
			map[string]any{"standard": "Every write is idempotent.", "reference": "The keyed writes' README."}, "alice")
		if constrained.Code != http.StatusCreated {
			t.Fatalf("write a constraint on %s: status=%d body=%s", made.Key, constrained.Code, cutBody(constrained.Body.String()))
		}
		constraint := decodeBody[struct {
			Address string `json:"address"`
		}](t, constrained).Address
		return callerSend{target: "/api/v1/issues/" + made.Key + nodePath(requirement, "pointers"), body: map[string]any{
			"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint,
		}}
	})

	// The person's own: an agent's, an ask's, a document's, an issue's and a thread's marks, and
	// the Inbox's bulk writes.
	add("PUT /api/v1/me/agents/{session_id}/state", func(*testing.T, *routeTour) callerSend {
		return callerSend{target: "/api/v1/me/agents/" + tourSession + "/state", body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/asks/{id}/snooze", byID("/api/v1/me/asks/", "/snooze", ask, map[string]any{
		"snoozed_until": time.Now().Add(pastTheRun).UTC().Format(time.RFC3339),
	}))
	add("DELETE /api/v1/me/asks/{id}/snooze", func(t *testing.T, tour *routeTour) callerSend {
		asked := ask(t, tour)
		snoozed := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/asks/"+asked+"/snooze",
			map[string]any{"snoozed_until": time.Now().Add(pastTheRun).UTC().Format(time.RFC3339)}, "alice")
		if snoozed.Code != http.StatusOK {
			t.Fatalf("snooze ask %s: status=%d body=%s", asked, snoozed.Code, cutBody(snoozed.Body.String()))
		}
		return callerSend{target: "/api/v1/me/asks/" + asked + "/snooze"}
	})
	add("PUT /api/v1/me/documents/{id}/read", byID("/api/v1/me/documents/", "/read", func(t *testing.T, tour *routeTour) string { return tour.document(t) },
		map[string]any{"version": 1}))
	add("PUT /api/v1/me/issues/{key}/state", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/me/issues/" + tour.issue(t).Key + "/state", body: map[string]any{"pinned": true}}
	})
	add("PUT /api/v1/me/threads/{id}/read", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/me/threads/" + comment(t, tour) + "/read", body: map[string]any{"read_through": now()}}
	})
	inbox := func(path, through string) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			project := tour.projectOf(t, tour.issue(t))
			return callerSend{target: path, body: map[string]any{"project": []string{project}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss", inbox("/api/v1/me/inbox/dismiss", "dismiss_through"))
	add("POST /api/v1/me/inbox/read", inbox("/api/v1/me/inbox/read", "read_through"))
	// A bulk write by type narrows the Inbox to one kind of thread (inbox_thread_type_test.go).
	byType := func(path, through string) callerWrite {
		return func(*testing.T, *routeTour) callerSend {
			return callerSend{target: path, body: map[string]any{"type": []string{"decision"}, through: now()}}
		}
	}
	add("POST /api/v1/me/inbox/dismiss-by-type", byType("/api/v1/me/inbox/dismiss-by-type", "dismiss_through"))
	add("POST /api/v1/me/inbox/read-by-type", byType("/api/v1/me/inbox/read-by-type", "read_through"))

	// The projects: the settings PATCH /api/v2/projects/{key} took over, the architecture syncs,
	// the spec sources and a CI job's spec check results.
	project := func(path string, body func(t *testing.T, tour *routeTour, project string) any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			key := tour.projectOf(t, tour.issue(t))
			return callerSend{target: "/api/v1/projects/" + key + path, body: body(t, tour, key)}
		}
	}
	add("PUT /api/v1/projects/{key}/default-assignee", project("/default-assignee", func(*testing.T, *routeTour, string) any {
		return map[string]any{"assignee": "alice"}
	}))
	add("PUT /api/v1/projects/{key}/default-repository", project("/default-repository", func(*testing.T, *routeTour, string) any {
		return map[string]any{"repo": "acme/" + strings.ToLower(uuid.NewString()[:8])}
	}))
	add("PUT /api/v1/projects/{key}/gated-steps", project("/gated-steps", func(*testing.T, *routeTour, string) any {
		return map[string]any{"steps": []string{"spec"}}
	}))
	add("PUT /api/v1/projects/{key}/proven-sessions", project("/proven-sessions", func(*testing.T, *routeTour, string) any { return none }))
	add("DELETE /api/v1/projects/{key}/proven-sessions", project("/proven-sessions", func(t *testing.T, tour *routeTour, key string) any {
		if proven := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", none, "alice"); proven.Code != http.StatusOK {
			t.Fatalf("prove %s's sessions: status=%d body=%s", key, proven.Code, cutBody(proven.Body.String()))
		}
		return nil
	}))
	add("POST /api/v1/projects/{key}/architecture-source/sync", func(t *testing.T, tour *routeTour) callerSend {
		key, _ := tour.architectureSource(t)
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-source/sync"}
	})
	add("POST /api/v1/projects/{key}/architecture-sources/sync", func(t *testing.T, tour *routeTour) callerSend {
		key, _ := tour.architectureSource(t)
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-sources/sync"}
	})
	add("POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", func(t *testing.T, tour *routeTour) callerSend {
		key := tour.project(t)
		if saved := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/architecture-sources/"+callerArchRepo,
			map[string]any{"branch": "main"}, "alice"); saved.Code != http.StatusOK {
			t.Fatalf("save the architecture source %s of %s: status=%d body=%s", callerArchRepo, key, saved.Code, cutBody(saved.Body.String()))
		}
		return callerSend{target: "/api/v1/projects/" + key + "/architecture-sources/" + callerArchRepo + "/sync"}
	})
	add("PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *routeTour) callerSend {
		key := tour.projectOf(t, tour.issue(t))
		return callerSend{target: "/api/v1/projects/" + key + "/spec-sources/" + tour.architectureRepo(t), body: map[string]any{"branch": "main"}}
	})
	add("DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}", func(t *testing.T, tour *routeTour) callerSend {
		key, repo := tour.projectOf(t, tour.issue(t)), tour.architectureRepo(t)
		if put := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/spec-sources/"+repo, map[string]any{"branch": "main"}, "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s a spec source of %s: status=%d body=%s", repo, key, put.Code, cutBody(put.Body.String()))
		}
		return callerSend{target: "/api/v1/projects/" + key + "/spec-sources/" + repo}
	})
	// A CI job's result is of its project's default repository, which the job's run is of.
	add("POST /api/v1/projects/{key}/results", project("/results", func(t *testing.T, tour *routeTour, key string) any {
		if set := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/default-repository",
			map[string]any{"repo": callerResultsRepo}, "alice"); set.Code != http.StatusOK {
			t.Fatalf("set %s's default repository to %s: status=%d body=%s", key, callerResultsRepo, set.Code, cutBody(set.Body.String()))
		}
		return passOf(probeCheck)
	}))

	// The credentials the secrets broker holds: an approval, a denial and a dismissal of a
	// request, and the revocation of a grant, a machine login and a sign-in.
	broker := func(path, action string, body any, answer func(record string) any) callerWrite {
		return func(t *testing.T, tour *routeTour) callerSend {
			record := "caller-" + uuid.NewString()
			tour.secrets.answer(http.MethodPost, "/v1/credential-requests/"+record+action, http.StatusOK, answer(record))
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
		return func(*testing.T, *routeTour) callerSend {
			return callerSend{target: path + uuid.NewString() + "/revoke"}
		}
	}
	add("POST /api/v1/credential-grants/{id}/revoke", revoke("/api/v1/credential-grants/"))
	add("POST /api/v1/machine-logins/{id}/revoke", revoke("/api/v1/machine-logins/"))
	add("POST /api/v1/signins/{id}/revoke", revoke("/api/v1/signins/"))

	// The writes of a row both versions serve that the tour does not walk: a project's Legion
	// daemon and its removal, and the delivery settings.
	daemon := map[string]any{"state_url": "http://legion-tour.example:13370"}
	settings := map[string]any{
		"deploy_repo": callerArchRepo, "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{"octocat"},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		add("PUT "+prefix+"/projects/{key}/legion/daemon", func(t *testing.T, tour *routeTour) callerSend {
			return callerSend{target: prefix + "/projects/" + tour.projectOf(t, tour.issue(t)) + "/legion/daemon", body: daemon}
		})
		add("DELETE "+prefix+"/projects/{key}/legion/daemon", func(t *testing.T, tour *routeTour) callerSend {
			key := tour.projectOf(t, tour.issue(t))
			if put := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", daemon, "alice"); put.Code != http.StatusOK {
				t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, cutBody(put.Body.String()))
			}
			return callerSend{target: prefix + "/projects/" + key + "/legion/daemon"}
		})
		add("PUT "+prefix+"/settings/delivery", func(*testing.T, *routeTour) callerSend {
			return callerSend{target: prefix + "/settings/delivery", body: settings}
		})
	}

	// The /api/v1 writes whose body is not their successor's: an ask's and an issue's edits, a
	// review, a broadcast and a result's retraction.
	add("PATCH /api/v1/asks/{id}", byID("/api/v1/asks/", "", aliceAsk, map[string]any{"question": "Which way does alice go now?"}))
	add("PATCH /api/v1/issues/{key}", issue("", func(*testing.T, *routeTour, tourIssue) any {
		return map[string]any{"title": "The tour renamed this issue"}
	}))
	add("POST /api/v1/artifacts/{id}/reviews", func(t *testing.T, tour *routeTour) callerSend {
		return callerSend{target: "/api/v1/artifacts/" + tour.issue(t).Document + "/reviews", body: map[string]any{"state": "approved"}}
	})
	add("POST /api/v1/broadcasts", func(*testing.T, *routeTour) callerSend {
		return callerSend{target: "/api/v1/broadcasts", body: map[string]any{"body": "Report your state.", "delivery": "btw", "session_ids": []string{tourRecipient}}}
	})
	add("POST /api/v1/results/{id}/retract", byID("/api/v1/results/", "/retract", func(t *testing.T, tour *routeTour) string {
		return tour.result(t, tour.issue(t))
	}, map[string]any{"reason": "The tour ran it at the wrong commit."}))

	// The test hooks that write.
	document := func(t *testing.T, tour *routeTour, pattern string, body any) callerSend {
		target := strings.ReplaceAll(pattern, "{id}", tour.document(t))
		return callerSend{target: strings.ReplaceAll(target, "{point}", "after-commit"), body: body}
	}
	onDocument := func(mount string, body any) {
		hook(mount, func(t *testing.T, tour *routeTour, pattern string) callerSend {
			return document(t, tour, pattern, body)
		})
	}
	plain := func(mount string, body any) {
		hook(mount, func(_ *testing.T, _ *routeTour, pattern string) callerSend {
			return callerSend{target: pattern, body: body}
		})
	}
	hook("POST /api/v1/agents/{session_id}/stream/_test/publish", func(_ *testing.T, _ *routeTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{session_id}", "11111111-2222-3333-4444-555555555555"),
			raw: []byte(`{"v":1,"kind":"test"}`), contentType: "application/json"}
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/hold-persistence", map[string]any{"duration": "10ms"})
	onDocument("PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", nil)
	hook("DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}", func(t *testing.T, tour *routeTour, pattern string) callerSend {
		armed := document(t, tour, pattern, nil)
		if put := dispatchRequest(t, tour.handler, http.MethodPut, armed.target, nil, "alice"); put.Code != http.StatusNoContent {
			t.Fatalf("arm the pause %s: status=%d body=%s", armed.target, put.Code, cutBody(put.Body.String()))
		}
		return armed
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/newer-content", nil)
	onDocument("POST /api/v1/artifacts/{id}/_test/outside-schema", nil)
	hook("POST /api/v1/artifacts/{id}/_test/block-cut", func(t *testing.T, tour *routeTour, pattern string) callerSend {
		document := tour.issueDocument(t, tour.issue(t).Key, "tasks.md", "- [x] A task the tour cuts\n")
		return callerSend{target: strings.ReplaceAll(pattern, "{id}", document.ID), body: map[string]any{
			"block_id": tour.firstBlock(t, document.ID), "excerpt": "- [x] <!-- -->", "text_gone": true,
		}}
	})
	onDocument("POST /api/v1/artifacts/{id}/_test/emptied-task", nil)
	onDocument("POST /api/v1/artifacts/{id}/_test/stored-version", map[string]any{"markdown": "- [x] one\n"})
	plain("POST /api/v1/artifacts/_test/quiesce", nil)
	hook("POST /api/v1/github/_test/age", func(t *testing.T, tour *routeTour, pattern string) callerSend {
		if _, err := tour.database.Pool.Exec(t.Context(), `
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
	// The task progress worker's pause, released before the request that arms it and armed before
	// the request that releases it, so each request is the one that changes it; first's own answer
	// is 200, or settled, the status that says the pause already stood as first leaves it.
	pause := func(mount, first string, settled int) {
		hook(mount, func(t *testing.T, tour *routeTour, pattern string) callerSend {
			if answer := dispatchRequest(t, tour.handler, first, pattern, nil, "alice"); answer.Code != http.StatusOK && answer.Code != settled {
				t.Fatalf("%s %s first: status=%d body=%s", first, pattern, answer.Code, cutBody(answer.Body.String()))
			}
			return callerSend{target: pattern}
		})
	}
	pause("PUT /api/v1/issues/_test/task-progress-worker/pause", http.MethodDelete, http.StatusNotFound)
	pause("DELETE /api/v1/issues/_test/task-progress-worker/pause", http.MethodPut, http.StatusConflict)
	hook("POST /api/v1/issues/{key}/_test/ask-repair", func(t *testing.T, tour *routeTour, pattern string) callerSend {
		return callerSend{target: strings.ReplaceAll(pattern, "{key}", tour.issue(t).Key), body: map[string]any{"ask_id": ask(t, tour)}}
	})
	add("POST /api/v2/session-moves", func(_ *testing.T, _ *routeTour) callerSend {
		return callerSend{target: "/api/v2/session-moves", body: map[string]any{"sandbox_uid": callerSessionMoveSandbox, "registration_proof": "callers-proof"}}
	})
	add("POST /api/v2/session-moves/assign", func(_ *testing.T, _ *routeTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/assign", body: map[string]any{"session_id": tourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice", "generation": "2026-12-21T14:25:00Z"}}
	})
	add("POST /api/v2/session-moves/consume", func(_ *testing.T, _ *routeTour) callerSend {
		return callerSend{target: "/api/v2/session-moves/consume", body: map[string]any{"session_id": tourSession,
			"sandbox_uid": callerSessionMoveSandbox, "person": "alice"}}
	})
	return requests
}

// callerSessionMoveSandbox is the Sandbox each session move request names.
const callerSessionMoveSandbox = "0b5c3a8e-1f2d-4c6b-9a7e-3d2f1e0c9b8a"

// callerPremortem is a pre-mortem as the conversion reads one (parsePremortem): its verdict, one
// numbered risk with its early warning and its prevention, and the two closing sections.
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
