package api

// route_sweep_requests_v2_write_test.go is the /api/v2 write family of the sweep's request
// builders (sweepRequests): every mutating /api/v2 mount, driven from TestV2RouteTour's step setups
// (tourSteps) with the tour steered at the sweep world's private project TGT, hidden session
// sweepTargetSession and repository sweepTargetRepo. Access writes use fresh targets that leave
// TGT hidden from the readers (sweepAccessWrites).

import (
	"bytes"
	"cmp"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

// sweepKeyedMounts is every mount keyedMethod keys, read once from the server's route table with
// test hooks on: every write builder wraps its sends with a fresh Idempotency-Key where the mount
// is keyed, so no stored answer stands in for a later caller's operation.
var sweepKeyedMounts = sync.OnceValue(keyedRouteNames)

// withSweepIdempotency attaches a fresh Idempotency-Key header to every call of build when mount
// is a keyed write.
func withSweepIdempotency(mount string, build func(t *testing.T) sweepSend) func(t *testing.T) sweepSend {
	keyed := sweepKeyedMounts()[mount]
	return func(t *testing.T) sweepSend {
		t.Helper()
		send := build(t)
		if keyed {
			if send.header == nil {
				send.header = http.Header{}
			}
			if send.header.Get(contracts.IdempotencyKeyHeader) == "" {
				send.header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			}
		}
		return send
	}
}

// sweepMultipart encodes a tourUpload as multipart/form-data bytes and its Content-Type header.
func sweepMultipart(t *testing.T, upload tourUpload) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(upload.Fields)) {
		if err := writer.WriteField(name, upload.Fields[name]); err != nil {
			t.Fatalf("write multipart field %s: %v", name, err)
		}
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+upload.Filename+`"`)
	header.Set("Content-Type", cmp.Or(upload.ContentType, "application/octet-stream"))
	part, err := writer.CreatePart(header)
	if err != nil {
		t.Fatalf("create multipart file part %s: %v", upload.Filename, err)
	}
	if _, err := part.Write(upload.Content); err != nil {
		t.Fatalf("write multipart file part %s: %v", upload.Filename, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart body: %v", err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}

// sweepControlFor answers the control credential that both reads TGT and may make the write at
// mount: TGT's daemon on daemon routes, the session a delivery reached or an
// own-session upload names, alice's personal token listing TGT on handoffs, the CI results token
// on spec check results, and alice's browser sign-in on every other write.
func sweepControlFor(w *sweepWorld, mount string) sweepCredential {
	switch mount {
	case "POST /api/v1/comments/{id}/reply",
		"POST /api/v2/comments/{id}/replies",
		"POST /api/v1/messages/{id}/reply",
		"POST /api/v2/messages/{id}/replies",
		"POST /api/v1/messages/{id}/deliveries/{attempt}/accept",
		"PUT /api/v2/messages/{id}/deliveries/{attempt}/state",
		"POST /api/v1/agents/{session_id}/artifacts",
		"POST /api/v2/agents/{session_id}/artifacts":
		return w.targetSession
	case "POST /api/v1/issues/{key}/handoffs/{phase}",
		"POST /api/v2/issues/{key}/handoffs":
		return w.aliceToken
	case "PUT /api/v1/issues/{key}/steps/{id}",
		"PUT /api/v2/issues/{key}/steps/{id}",
		"PUT /api/v1/issues/{key}/steps/{id}/rating",
		"PUT /api/v2/issues/{key}/steps/{id}/rating",
		"PUT /api/v1/issues/{key}/steps/{id}/experiment",
		"PUT /api/v2/issues/{key}/steps/{id}/experiment",
		"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v2/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v1/issues/{key}/plans/{id}",
		"PUT /api/v2/issues/{key}/plans/{id}",
		"PUT /api/v1/issues/{key}/role-holders",
		"PUT /api/v2/issues/{key}/role-holder-set":
		return w.targetDaemon
	case "POST /api/v1/projects/{key}/results":
		return w.targetResults
	default:
		return w.alice
	}
}

// sweepExpandPath fills every {param} wildcard in pattern from values and appends query if set.
func sweepExpandPath(t *testing.T, pattern string, values map[string]string, query url.Values) string {
	t.Helper()
	target := sweepWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		name := wildcard[1 : len(wildcard)-1]
		value, ok := values[name]
		if !ok {
			t.Fatalf("path %s names wildcard {%s} with no value in %v", pattern, name, values)
		}
		return url.PathEscape(value)
	})
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return target
}

// sweepV2WriteRequests builds the request builder of every mutating /api/v2 mount: each v2 write
// tourSteps drives, plus sweepBothVersionWrites and sweepAccessWrites.
func sweepV2WriteRequests() map[string]sweepRequest {
	requests := map[string]sweepRequest{}
	chosen := map[string]tourStep{}
	for _, step := range tourSteps() {
		if step.Method == http.MethodGet {
			continue
		}
		mount := step.route()
		// Multi-step routes pick the canonical TGT-targeting step: an issue mark for
		// PATCH /me/marks/{kind}/{id}, the primary create for POST /issues, and the first
		// declared step for every other route.
		switch mount {
		case "PATCH /api/v2/me/marks/{kind}/{id}":
			if step.Name == "issue" {
				chosen[mount] = step
			}
		case "POST /api/v2/issues":
			if step.Name == "" {
				chosen[mount] = step
			}
		default:
			if _, ok := chosen[mount]; !ok {
				chosen[mount] = step
			}
		}
	}
	for mount, step := range chosen {
		requests[mount] = sweepTourWrite(step)
	}
	for mount, req := range sweepBothVersionWrites(apiV2) {
		requests[mount] = req
	}
	for mount, req := range sweepAccessWrites(apiV2) {
		requests[mount] = req
	}
	return requests
}

// sweepTourWrite adapts one /api/v2 route-tour write step to a sweepRequest on w.tour (steered at
// TGT, sweepTargetSession and sweepTargetRepo).
func sweepTourWrite(step tourStep) sweepRequest {
	mount := step.route()
	fullPattern := "/api/v2" + step.Pattern
	return func(_ *testing.T, w *sweepWorld) sweepCall {
		control := sweepControlFor(w, mount)
		build := func(t *testing.T, twin bool) sweepSend {
			t.Helper()
			req := step.Setup(t, w.tour)
			pathValues := maps.Clone(req.Path)
			body := req.Body
			id := ""
			// Replace the root hidden item with its missing-id twin: path param first, else body
			// target, else own twin (id == "").
			if param, missingVal := sweepTourMissingParam(fullPattern, step.Missing); param != "" {
				id = pathValues[param]
				if twin {
					pathValues[param] = missingVal
					id = missingVal
					if param == "key" {
						body = sweepReplaceDaemonActor(body, missingVal)
					}
				}
			} else {
				body, id = sweepTourBodyTarget(mount, body, twin)
			}
			send := sweepSend{
				method: step.Method,
				target: sweepExpandPath(t, fullPattern, pathValues, req.Query),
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
			status:  step.Status,
		}
	}
}

// sweepReplaceDaemonActor replaces a Legion daemon session in body's actor field with the daemon
// session of key's project (isIssueDaemon), so a missing-key twin changes key and daemon together.
func sweepReplaceDaemonActor(body any, key string) any {
	m, ok := body.(map[string]any)
	if !ok {
		return body
	}
	actor, ok := m["actor"].(map[string]any)
	if !ok {
		return body
	}
	actorID, _ := actor["id"].(string)
	if !strings.HasPrefix(actorID, legionDaemonSessionPrefix) {
		return body
	}
	cloned := maps.Clone(m)
	clonedActor := maps.Clone(actor)
	clonedActor["id"] = legionDaemonSessionOf(key)
	cloned["actor"] = clonedActor
	return cloned
}

// sweepTourMissingParam chooses the root path wildcard to replace for the missing twin of a tour
// step: "key" (project or issue) over "id" (object uuid or broker record) over "session_id"
// (conversation routes, which tour ruling A leaves out of step.Missing).
func sweepTourMissingParam(pattern string, missing []tourMissing) (param, value string) {
	byParam := map[string]string{}
	for _, entry := range missing {
		byParam[entry.Param] = entry.Value
	}
	if val, ok := byParam["key"]; ok {
		if strings.HasPrefix(pattern, "/api/v2/projects/") {
			return "key", rlsMissingProject
		}
		if strings.HasPrefix(pattern, "/api/v2/issues/") {
			return "key", rlsMissingIssue
		}
		return "key", val
	}
	if val, ok := byParam["id"]; ok {
		if _, err := uuid.Parse(val); err == nil {
			return "id", missingUUID()
		}
		if strings.HasPrefix(pattern, "/api/v2/me/marks/") {
			return "id", rlsMissingIssue
		}
		return "id", val
	}
	if strings.Contains(pattern, "{session_id}") {
		return "session_id", sweepMissingSession
	}
	return "", ""
}

// sweepTourBodyTarget replaces the hidden item named in a body-targeted /api/v2 route's JSON body
// when twin is true, and returns the updated body and the item id (or "" for a deployment-global
// route that names no hidden item).
func sweepTourBodyTarget(mount string, body any, twin bool) (any, string) {
	m, ok := body.(map[string]any)
	if !ok {
		return body, ""
	}
	cloned := maps.Clone(m)
	switch mount {
	case "POST /api/v2/issues":
		// The tour's create names one title, and every call of the entry is a create in the one
		// project, so each is forced: unforced, each create after the first is a near copy of it
		// and is answered 409 POSSIBLE_DUPLICATE for what the caller before it made.
		cloned["force"] = true
		fallthrough
	case "POST /api/v2/going-requests":
		if twin {
			cloned["project"] = rlsMissingProject
			return cloned, rlsMissingProject
		}
		return cloned, sweepTarget
	case "POST /api/v2/broadcasts":
		if twin {
			cloned["session_ids"] = []string{sweepMissingSession}
			return cloned, sweepMissingSession
		}
		return cloned, sweepTargetSession
	case "POST /api/v2/session-groups":
		if twin {
			cloned["sessions"] = []string{sweepMissingSession}
			return cloned, sweepMissingSession
		}
		if sessions, _ := cloned["sessions"].([]string); len(sessions) > 0 {
			return cloned, sessions[0]
		}
		return cloned, sweepTargetSession
	case "POST /api/v2/deploys":
		if twin {
			cloned["repo"] = sweepMissingRepo
			return cloned, sweepMissingRepo
		}
		return cloned, sweepTargetRepo
	case "PATCH /api/v2/me/marks":
		items, _ := cloned["items"].([]map[string]any)
		if len(items) == 0 {
			return cloned, ""
		}
		issueID, _ := items[0]["id"].(string)
		if !twin {
			return cloned, issueID
		}
		replaced := make([]map[string]any, len(items))
		for i, item := range items {
			cp := maps.Clone(item)
			switch cp["kind"] {
			case "issue":
				cp["id"] = rlsMissingIssue
			case "agent":
				cp["id"] = sweepMissingSession
			default:
				cp["id"] = missingUUID()
			}
			replaced[i] = cp
		}
		cloned["items"] = replaced
		return cloned, rlsMissingIssue
	default:
		return body, ""
	}
}

// sweepBothVersionWrites returns the request builders for the four writes mounted at
// both /api/v1 and /api/v2: PUT /projects/{key}/controller, PUT and DELETE
// /projects/{key}/legion/daemon and PUT /settings/delivery.
func sweepBothVersionWrites(version apiVersion) map[string]sweepRequest {
	prefix := versionPrefix(version)
	putController := http.MethodPut + " " + prefix + "/projects/{key}/controller"
	putDaemon := http.MethodPut + " " + prefix + "/projects/{key}/legion/daemon"
	deleteDaemon := http.MethodDelete + " " + prefix + "/projects/{key}/legion/daemon"
	putDelivery := http.MethodPut + " " + prefix + "/settings/delivery"
	daemonBody := map[string]any{"state_url": "http://legion-" + sweepWord + ".internal:13370"}
	deliveryBody := map[string]any{
		"deploy_repo": sweepTargetRepo, "deploy_workflow_path": ".github/workflows/deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors": []string{"octocat"},
	}
	return map[string]sweepRequest{
		putController: func(_ *testing.T, w *sweepWorld) sweepCall {
			return sweepCall{
				hidden: withSweepIdempotency(putController, func(t *testing.T) sweepSend {
					rev := w.controllerRevs.Add(1)
					pub := w.serve(t, w.targetDaemon.present(t, sweepSend{
						method: http.MethodPut,
						target: "/api/v1/projects/" + sweepTarget + "/controller",
						body:   map[string]any{"session": sweepTargetSession, "revision": rev},
					}))
					if pub.Code != http.StatusOK {
						t.Fatalf("publish %s controller (rev %d): %d %s", sweepTarget, rev, pub.Code, cutBody(pub.Body.String()))
					}
					return sweepSend{
						method: http.MethodPut,
						target: prefix + "/projects/" + sweepTarget + "/controller",
						id:     sweepTarget,
						body:   map[string]any{"session": nil},
					}
				}),
				control: w.alice,
				missing: withSweepIdempotency(putController, func(*testing.T) sweepSend {
					return sweepSend{
						method: http.MethodPut,
						target: prefix + "/projects/" + rlsMissingProject + "/controller",
						id:     rlsMissingProject,
						body:   map[string]any{"session": nil},
					}
				}),
				status: http.StatusOK,
			}
		},
		putDaemon: func(_ *testing.T, w *sweepWorld) sweepCall {
			return sweepCall{
				hidden: withSweepIdempotency(putDaemon, func(*testing.T) sweepSend {
					return sweepSend{method: http.MethodPut, target: prefix + "/projects/" + sweepTarget + "/legion/daemon", id: sweepTarget, body: daemonBody}
				}),
				control: w.alice,
				missing: withSweepIdempotency(putDaemon, func(*testing.T) sweepSend {
					return sweepSend{method: http.MethodPut, target: prefix + "/projects/" + rlsMissingProject + "/legion/daemon", id: rlsMissingProject, body: daemonBody}
				}),
				status: http.StatusOK,
			}
		},
		deleteDaemon: func(_ *testing.T, w *sweepWorld) sweepCall {
			ensureDaemon := func(t *testing.T) {
				t.Helper()
				w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/projects/"+sweepTarget+"/legion/daemon", daemonBody, http.StatusOK)
			}
			return sweepCall{
				hidden: withSweepIdempotency(deleteDaemon, func(t *testing.T) sweepSend {
					ensureDaemon(t)
					return sweepSend{method: http.MethodDelete, target: prefix + "/projects/" + sweepTarget + "/legion/daemon", id: sweepTarget}
				}),
				control: w.alice,
				missing: withSweepIdempotency(deleteDaemon, func(*testing.T) sweepSend {
					return sweepSend{method: http.MethodDelete, target: prefix + "/projects/" + rlsMissingProject + "/legion/daemon", id: rlsMissingProject}
				}),
				status: http.StatusNoContent,
			}
		},
		putDelivery: func(_ *testing.T, w *sweepWorld) sweepCall {
			send := withSweepIdempotency(putDelivery, func(*testing.T) sweepSend {
				return sweepSend{method: http.MethodPut, target: prefix + "/settings/delivery", body: deliveryBody}
			})
			return sweepCall{hidden: send, control: w.alice, missing: send, status: http.StatusOK}
		},
	}
}
