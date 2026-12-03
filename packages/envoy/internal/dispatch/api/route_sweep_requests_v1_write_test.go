package api

// route_sweep_requests_v1_write_test.go is the /api/v1 write family of the sweep's request
// builders (sweepRequests, plan A2): the 71 /api/v1 writes reused from sessionActorWrites, the
// remaining 41 /api/v1 writes (reusing w.tour helpers, the fake secrets broker and the CI results
// token), for all 112 mutating /api/v1 mounts.

import (
	"cmp"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// sweepV1WriteRequests builds the request builder of every mutating /api/v1 mount (hooks off).
func sweepV1WriteRequests() map[string]sweepRequest {
	requests := map[string]sweepRequest{}
	byMount := map[string]apiRoute{}
	for _, route := range readOnlyTable() {
		if route.Version == apiV1 && route.Method != http.MethodGet {
			byMount[route.Method+" "+route.Pattern] = route
		}
	}
	for mount, write := range sessionActorWrites() {
		if !strings.Contains(mount, " /api/v1/") {
			continue
		}
		route, ok := byMount[mount]
		if !ok {
			continue
		}
		requests[mount] = sweepActorWrite(mount, route, write)
	}
	// Shared INFRA-979 writes (overwrites PUT /projects/{key}/legion/daemon and PUT
	// /settings/delivery with the TGT-preserving builders, and adds DELETE .../legion/daemon).
	for mount, req := range sweepBothVersionWrites(apiV1) {
		requests[mount] = req
	}
	for mount, req := range sweepV1ExtraWrites() {
		requests[mount] = req
	}
	return requests
}

// sweepActorWrite adapts one /api/v1 sessionActorWrite to a sweepRequest on w.asActorSweep().
// Browser-controlled routes drop the body's actor field; bearer/session/daemon-controlled routes
// carry the control session in actor so bearerSessionActor accepts them.
func sweepActorWrite(mount string, route apiRoute, write sessionActorWrite) sweepRequest {
	status := cmp.Or(route.shape().Status, http.StatusOK)
	return func(_ *testing.T, w *sweepWorld) sweepCall {
		control := sweepControlFor(w, mount)
		needsActor := control.who != w.alice.who
		build := func(t *testing.T, twin bool) sweepSend {
			t.Helper()
			sweep := w.asActorSweep()
			req := write.setup(t, sweep, sweepTargetSession)
			session := cmp.Or(req.session, sweepTargetSession)
			pathValues := maps.Clone(req.path)
			id := ""
			param, missingVal := sweepV1MissingParam(route.Pattern, pathValues)
			if param != "" {
				id = pathValues[param]
				if twin {
					pathValues[param] = missingVal
					id = missingVal
					// A Legion daemon's body session is a function of the issue key's project
					// (isIssueDaemon), so the twin replaces both the key and its daemon session together.
					if param == "key" && strings.HasPrefix(session, legionDaemonSessionPrefix) {
						session = legionDaemonSessionOf(missingVal)
					}
				}
			}
			var body any
			if req.file != "" {
				body = req.sent(t, session)
			} else if needsActor {
				body = req.sent(t, session)
			} else if req.body != nil {
				body = maps.Clone(req.body)
			}
			if param == "" {
				body, id = sweepV1BodyTarget(mount, body, twin)
			}
			send := sweepSend{
				method: route.Method,
				target: sweepExpandPath(t, route.Pattern, pathValues, nil),
				id:     id,
			}
			if upload, isUpload := body.(tourUpload); isUpload {
				send.raw, send.contentType = sweepMultipart(t, upload)
			} else {
				send.body = body
			}
			return send
		}
		return sweepCall{
			hidden:  withSweepIdempotency(mount, func(t *testing.T) sweepSend { return build(t, false) }),
			control: control,
			missing: withSweepIdempotency(mount, func(t *testing.T) sweepSend { return build(t, true) }),
			status:  status,
		}
	}
}

// sweepV1MissingParam chooses the root path wildcard and its missing-id twin for a /api/v1 route.
func sweepV1MissingParam(pattern string, pathValues map[string]string) (param, missing string) {
	if _, ok := pathValues["key"]; ok {
		if strings.HasPrefix(pattern, "/api/v1/projects/") {
			return "key", rlsMissingProject
		}
		return "key", rlsMissingIssue
	}
	if val, ok := pathValues["id"]; ok {
		if _, err := uuid.Parse(val); err == nil {
			return "id", missingUUID()
		}
		if strings.HasPrefix(pattern, "/api/v1/priorities/") {
			return "id", "no-such-priority"
		}
		return "id", missingUUID()
	}
	if _, ok := pathValues["session_id"]; ok {
		return "session_id", sweepMissingSession
	}
	return "", ""
}

// sweepV1BodyTarget replaces the hidden item in a body-targeted /api/v1 sessionActorWrite when
// twin is true.
func sweepV1BodyTarget(mount string, body any, twin bool) (any, string) {
	m, ok := body.(map[string]any)
	if !ok {
		return body, ""
	}
	cloned := maps.Clone(m)
	switch mount {
	case "POST /api/v1/issues":
		if twin {
			cloned["project"] = rlsMissingProject
			return cloned, rlsMissingProject
		}
		return cloned, sweepTarget
	case "POST /api/v1/delivery/session-groups":
		if twin {
			cloned["sessions"] = []string{sweepMissingSession}
			return cloned, sweepMissingSession
		}
		if sessions, _ := cloned["sessions"].([]string); len(sessions) > 0 {
			return cloned, sessions[0]
		}
		return cloned, sweepTargetSession
	default:
		return body, ""
	}
}

// sweepV1ExtraWrites builds the request builders for the 40 /api/v1 write mounts outside
// sessionActorWrites and sweepBothVersionWrites.
func sweepV1ExtraWrites() map[string]sweepRequest {
	req := map[string]sweepRequest{}
	add := func(mount string, builder sweepRequest) {
		req[mount] = builder
	}
	// simple registers a browser-controlled write whose hidden and missing builds share one fn.
	simple := func(mount, method string, status int, build func(t *testing.T, w *sweepWorld, twin bool) sweepSend) {
		add(mount, func(_ *testing.T, w *sweepWorld) sweepCall {
			return sweepCall{
				hidden: withSweepIdempotency(mount, func(t *testing.T) sweepSend {
					s := build(t, w, false)
					s.method = method
					return s
				}),
				control: sweepControlFor(w, mount),
				missing: withSweepIdempotency(mount, func(t *testing.T) sweepSend {
					s := build(t, w, true)
					s.method = method
					return s
				}),
				status: status,
			}
		})
	}
	// byID is a write on /api/v1/<prefix>/<id><suffix> whose hidden id comes from makeID and whose
	// missing twin uses missingID.
	byID := func(mount, method, prefix, suffix, missingID string, status int, makeID func(t *testing.T, w *sweepWorld) string, body func(w *sweepWorld) any) {
		simple(mount, method, status, func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			id := missingID
			if !twin {
				id = makeID(t, w)
			} else if id == "" {
				id = missingUUID()
			}
			var b any
			if body != nil {
				b = body(w)
			}
			return sweepSend{target: prefix + id + suffix, id: id, body: b}
		})
	}

	// Artifacts: delete, rename, rebuild, decision keep, subscriber unsubscribe.
	byID("DELETE /api/v1/artifacts/{id}", http.MethodDelete, "/api/v1/artifacts/", "", "", http.StatusNoContent,
		func(t *testing.T, w *sweepWorld) string {
			doc := emptyDocument(t, w.handler, w.tour.issue(t).Key, "Sweep scratch notes")
			awaitSettled(t, w.database, doc.ID)
			return doc.ID
		}, nil)
	byID("PATCH /api/v1/artifacts/{id}", http.MethodPatch, "/api/v1/artifacts/", "", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string {
			return w.tour.issueDocument(t, w.tour.issue(t).Key, "Sweep notes.md", "# Notes\n\nWhat the sweep saw.\n").ID
		},
		func(*sweepWorld) any { return map[string]any{"name": "Sweep notes, renamed.md"} })
	byID("POST /api/v1/artifacts/{id}/rebuild", http.MethodPost, "/api/v1/artifacts/", "/rebuild", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.unloadableDocument(t) },
		func(*sweepWorld) any { return map[string]any{} })
	simple("POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", http.MethodPost, http.StatusOK,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			issue := w.tour.issue(t)
			doc := w.tour.issueDocument(t, issue.Key, "decisions.md", "## Keep the sweep short\n\nThe sweep reads one decision and keeps it.\n")
			read := dispatchRequest(t, w.handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/decisions", nil, rlsOwner)
			if read.Code != http.StatusOK {
				t.Fatalf("read decisions of %s: %d %s", issue.Key, read.Code, read.Body.String())
			}
			decisions := decodeBody[issueDecisions](t, read).Decisions
			if len(decisions) == 0 {
				t.Fatalf("%s holds no decision", issue.Key)
			}
			id := doc.ID
			if twin {
				id = missingUUID()
			}
			return sweepSend{
				target: "/api/v1/artifacts/" + id + "/blocks/" + decisions[0].BlockID + "/keep",
				id:     id,
				body:   map[string]any{"text_sha256": decisions[0].TextSHA256},
			}
		})
	simple("DELETE /api/v1/artifacts/{id}/subscribers/{session_id}", http.MethodDelete, http.StatusNoContent,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			doc := w.tour.document(t)
			session := w.tour.subscribeToDocument(t, doc)
			id := doc
			if twin {
				id = missingUUID()
			}
			return sweepSend{target: "/api/v1/artifacts/" + id + "/subscribers/" + session, id: id}
		})
	simple("DELETE /api/v1/issues/{key}/subscribers/{session_id}", http.MethodDelete, http.StatusNoContent,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			issue := w.tour.issue(t)
			session := w.tour.subscribeToIssue(t, issue.Key)
			key := issue.Key
			if twin {
				key = rlsMissingIssue
			}
			return sweepSend{target: "/api/v1/issues/" + key + "/subscribers/" + session, id: key}
		})

	// Comments, asks, agent messages, broadcasts.
	byID("POST /api/v1/comments/{id}/reopen", http.MethodPost, "/api/v1/comments/", "/reopen", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.resolvedComment(t, w.tour.issue(t)) }, nil)
	byID("PUT /api/v1/asks/{id}/asked-of", http.MethodPut, "/api/v1/asks/", "/asked-of", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.ask(t, w.tour.issue(t)) },
		func(*sweepWorld) any { return map[string]any{"asked_of": rlsOwner} })
	simple("POST /api/v1/agents/{session_id}/messages", http.MethodPost, http.StatusCreated,
		func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			session := sweepTargetSession
			if twin {
				session = sweepMissingSession
			}
			return sweepSend{
				target: "/api/v1/agents/" + session + "/messages",
				id:     session,
				body:   map[string]any{"body": "A sweep BTW.", "delivery": "btw"},
			}
		})
	simple("POST /api/v1/broadcasts", http.MethodPost, http.StatusCreated,
		func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			session := sweepTargetSession
			if twin {
				session = sweepMissingSession
			}
			return sweepSend{
				target: "/api/v1/broadcasts",
				id:     session,
				body:   map[string]any{"body": "A sweep broadcast.", "delivery": "btw", "session_ids": []string{session}},
			}
		})

	// Deploys, going requests, markdown round-trips and an opened search hit.
	simple("POST /api/v1/deploys", http.MethodPost, http.StatusCreated,
		func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			repo := sweepTargetRepo
			if twin {
				repo = sweepMissingRepo
			}
			return sweepSend{
				target: "/api/v1/deploys",
				id:     repo,
				body:   map[string]any{"repo": repo, "program": "sweep-" + uuid.NewString()[:8], "commit": tourDeployCommit},
			}
		})
	simple("POST /api/v1/going/requests", http.MethodPost, http.StatusCreated,
		func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			}
			return sweepSend{
				target: "/api/v1/going/requests",
				id:     project,
				body:   map[string]any{"project": project, "words": "Which way does the sweep go?"},
			}
		})
	simple("POST /api/v1/markdown/round-trip", http.MethodPost, http.StatusOK,
		func(*testing.T, *sweepWorld, bool) sweepSend {
			return sweepSend{target: "/api/v1/markdown/round-trip", body: map[string]any{"markdown": "1. one\n1. two\n"}}
		})
	simple("POST /api/v1/markdown/file-round-trip", http.MethodPost, http.StatusOK,
		func(*testing.T, *sweepWorld, bool) sweepSend {
			return sweepSend{target: "/api/v1/markdown/file-round-trip", body: map[string]any{"file": []byte("1. one\n1. two\n")}}
		})
	// An opened hit of alice's own search, the first hit it answered at rank 1, once its record is
	// stored (routeTour.searchRecord), as the /api/v2 tour's step sends it.
	simple("POST /api/v1/search-records/{id}/opened-hits", http.MethodPost, http.StatusCreated,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			search, hit := w.tour.searchRecord(t)
			if twin {
				search = missingUUID()
			}
			return sweepSend{
				target: "/api/v1/search-records/" + search + "/opened-hits",
				id:     search,
				body:   map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1},
			}
		})

	// Caller's own tokens, marks and Inbox bulk writes.
	simple("POST /api/v1/me/agent-tokens", http.MethodPost, http.StatusCreated,
		func(*testing.T, *sweepWorld, bool) sweepSend {
			return sweepSend{target: "/api/v1/me/agent-tokens", body: map[string]any{"name": "a token the sweep mints", "scopes": []string{model.ScopePerson}}}
		})
	byID("PATCH /api/v1/me/agent-tokens/{id}", http.MethodPatch, "/api/v1/me/agent-tokens/", "", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.agentToken(t) },
		func(*sweepWorld) any { return map[string]any{"scopes": []string{model.ScopePerson}} })
	byID("DELETE /api/v1/me/agent-tokens/{id}", http.MethodDelete, "/api/v1/me/agent-tokens/", "", "", http.StatusNoContent,
		func(t *testing.T, w *sweepWorld) string { return w.tour.agentToken(t) }, nil)
	simple("PUT /api/v1/me/agents/{session_id}/state", http.MethodPut, http.StatusOK,
		func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			session := sweepTargetSession
			if twin {
				session = sweepMissingSession
			}
			return sweepSend{target: "/api/v1/me/agents/" + session + "/state", id: session, body: map[string]any{"pinned": true}}
		})
	byID("PUT /api/v1/me/asks/{id}/snooze", http.MethodPut, "/api/v1/me/asks/", "/snooze", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.ask(t, w.tour.issue(t)) },
		func(w *sweepWorld) any {
			return map[string]any{"snoozed_until": w.clock.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}
		})
	byID("DELETE /api/v1/me/asks/{id}/snooze", http.MethodDelete, "/api/v1/me/asks/", "/snooze", "", http.StatusNoContent,
		func(t *testing.T, w *sweepWorld) string {
			ask := w.tour.ask(t, w.tour.issue(t))
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze",
				map[string]any{"snoozed_until": databaseNow(t, w.database.Pool).Add(time.Hour).UTC().Format(time.RFC3339)}, http.StatusOK)
			return ask
		}, nil)
	byID("PUT /api/v1/me/documents/{id}/read", http.MethodPut, "/api/v1/me/documents/", "/read", "", http.StatusOK,
		func(t *testing.T, w *sweepWorld) string { return w.tour.document(t) },
		func(*sweepWorld) any { return map[string]any{"version": 1} })
	byID("PUT /api/v1/me/threads/{id}/read", http.MethodPut, "/api/v1/me/threads/", "/read", "", http.StatusNoContent,
		func(t *testing.T, w *sweepWorld) string { return w.unreadTargetThread(t) },
		func(w *sweepWorld) any {
			return map[string]any{"read_through": w.clock.Now().UTC().Format(time.RFC3339Nano)}
		})
	simple("POST /api/v1/me/inbox/dismiss", http.MethodPost, http.StatusOK,
		func(_ *testing.T, w *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			}
			return sweepSend{
				target: "/api/v1/me/inbox/dismiss",
				id:     project,
				body: map[string]any{
					"project":         []string{project},
					"dismiss_through": w.clock.Now().UTC().Format(time.RFC3339Nano),
				},
			}
		})
	simple("POST /api/v1/me/inbox/read", http.MethodPost, http.StatusOK,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			} else {
				w.unreadTargetThread(t)
			}
			return sweepSend{
				target: "/api/v1/me/inbox/read",
				id:     project,
				body: map[string]any{
					"project":      []string{project},
					"read_through": w.clock.Now().UTC().Format(time.RFC3339Nano),
				},
			}
		})

	// Project settings, architecture syncs, spec-source removal, related check and CI spec results.
	onProject := func(mount, method, suffix string, status int, body any) {
		simple(mount, method, status, func(_ *testing.T, _ *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			}
			return sweepSend{target: "/api/v1/projects/" + project + suffix, id: project, body: body}
		})
	}
	onProject("POST /api/v1/projects/{key}/architecture-source/sync", http.MethodPost, "/architecture-source/sync", http.StatusOK, nil)
	onProject("POST /api/v1/projects/{key}/architecture-sources/sync", http.MethodPost, "/architecture-sources/sync", http.StatusOK, nil)
	onProject("POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", http.MethodPost, "/architecture-sources/"+driveSpecRepo+"/sync", http.StatusOK, nil)
	onProject("PUT /api/v1/projects/{key}/default-assignee", http.MethodPut, "/default-assignee", http.StatusOK, map[string]any{"assignee": rlsOwner})
	simple("PUT /api/v1/projects/{key}/default-repository", http.MethodPut, http.StatusOK,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			} else {
				w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/default-repository",
					map[string]any{"repo": nil}, http.StatusOK)
			}
			return sweepSend{
				target: "/api/v1/projects/" + project + "/default-repository",
				id:     project,
				body:   map[string]any{"repo": sweepTargetRepo},
			}
		})
	simple("DELETE /api/v1/projects/{key}/proven-sessions", http.MethodDelete, http.StatusOK,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			} else {
				w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/proven-sessions", nil, http.StatusOK)
			}
			return sweepSend{target: "/api/v1/projects/" + project + "/proven-sessions", id: project}
		})
	onProject("POST /api/v1/projects/{key}/related", http.MethodPost, "/related", http.StatusOK,
		map[string]any{"title": "The " + sweepWord + "issue " + rlsCommonWord + " issue", "text": "The " + sweepWord + "issue " + rlsCommonWord + " issue."})
	onProject("POST /api/v1/projects/{key}/results", http.MethodPost, "/results", http.StatusCreated, passOf(probeCheck))
	simple("DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}", http.MethodDelete, http.StatusNoContent,
		func(t *testing.T, w *sweepWorld, twin bool) sweepSend {
			repo := w.tour.architectureRepo(t)
			w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/spec-sources/"+repo,
				map[string]any{"branch": "main"}, http.StatusOK)
			project := sweepTarget
			if twin {
				project = rlsMissingProject
			}
			return sweepSend{target: "/api/v1/projects/" + project + "/spec-sources/" + repo, id: project}
		})

	// Credential broker writes (against w.secrets, newSweepSecretsBroker).
	simple("POST /api/v1/credential-requests/machine-lookup", http.MethodPost, http.StatusOK,
		func(_ *testing.T, w *sweepWorld, _ bool) sweepSend {
			w.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK,
				tourLoginRecord("sweep-record-"+uuid.NewString(), "pending"))
			return sweepSend{target: "/api/v1/credential-requests/machine-lookup", body: map[string]any{"code": "ABCD-1234"}}
		})
	brokerAction := func(mount, pathPrefix, pathSuffix, brokerAction, missingID string, body any, answer func(record string) any) {
		simple(mount, http.MethodPost, http.StatusOK, func(_ *testing.T, w *sweepWorld, twin bool) sweepSend {
			if twin {
				return sweepSend{target: pathPrefix + missingID + pathSuffix, id: missingID, body: body}
			}
			id := "sweep-" + uuid.NewString()
			if answer != nil {
				w.secrets.answer(http.MethodPost, brokerAction+id+pathSuffix, http.StatusOK, answer(id))
			}
			return sweepSend{target: pathPrefix + id + pathSuffix, id: id, body: body}
		})
	}
	brokerAction("POST /api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/", "/approve",
		"/v1/credential-requests/", "no-such-request", map[string]any{"code": "ABCD-1234"},
		func(string) any { return map[string]any{"credential_id": "sweep-credential", "state": "approved"} })
	brokerAction("POST /api/v1/credential-requests/{id}/deny", "/api/v1/credential-requests/", "/deny",
		"/v1/credential-requests/", "no-such-request", map[string]any{"code": "ABCD-1234"},
		func(string) any { return map[string]any{"state": "denied"} })
	brokerAction("POST /api/v1/credential-requests/{id}/dismiss", "/api/v1/credential-requests/", "/dismiss",
		"/v1/credential-requests/", "no-such-request", nil,
		func(record string) any {
			return map[string]any{"record_id": record, "dismissed_by": rlsOwner, "dismissed_at": "2026-11-19T00:00:00Z"}
		})
	byID("POST /api/v1/credential-grants/{id}/revoke", http.MethodPost, "/api/v1/credential-grants/", "/revoke", "no-such-grant", http.StatusOK,
		func(*testing.T, *sweepWorld) string { return uuid.NewString() }, nil)
	byID("POST /api/v1/machine-logins/{id}/revoke", http.MethodPost, "/api/v1/machine-logins/", "/revoke", "no-such-login", http.StatusOK,
		func(*testing.T, *sweepWorld) string { return uuid.NewString() }, nil)
	byID("POST /api/v1/signins/{id}/revoke", http.MethodPost, "/api/v1/signins/", "/revoke", "no-such-signin", http.StatusOK,
		func(*testing.T, *sweepWorld) string { return uuid.NewString() }, nil)

	return req
}
