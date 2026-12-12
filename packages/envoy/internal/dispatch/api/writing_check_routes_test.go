package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// proseRouteCase is one route the check reads, with how a writer writes text through it and the
// field the text goes in.
type proseRouteCase struct {
	route string
	field string
	// write builds a write of text through the route, writing first each record that write needs.
	// The request it answers is sent once, under a key of its own, and once again under the same
	// key, as the replay of that key.
	write func(rig *writingCheckRig, text string) writingCheckRequest
	// wantStatus is the status a write answers, 0 for any status: a second call that writes what
	// the first wrote, such as a second answer to one ask, is refused, and records nothing.
	wantStatus int
}

func proseRouteCases() []proseRouteCase {
	session := func(method string, target func(f writingCheckFixture) string, body func(text string) map[string]any) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.sessionWrite(checkWriter, method, target(rig.fixture), body(text))
		}
	}
	token := func(method string, target func(f writingCheckFixture) string, body func(text string) map[string]any) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.tokenWrite(checkWriter, method, target(rig.fixture), body(text))
		}
	}
	at := func(path string) func(writingCheckFixture) string {
		return func(writingCheckFixture) string { return path }
	}
	field := func(name string, extra ...any) func(string) map[string]any {
		return func(text string) map[string]any {
			body := map[string]any{name: text}
			for index := 0; index+1 < len(extra); index += 2 {
				body[extra[index].(string)] = extra[index+1]
			}
			return body
		}
	}
	// replace edits a document's text in place: the first call replaces the seed, and each call
	// after it the text the call before it wrote, so every call finds what it replaces.
	replace := func() func(text string) map[string]any {
		found := "Seed paragraph here."
		return func(text string) map[string]any {
			body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": found, "with": text}}}
			found = text
			return body
		}
	}
	upload := func(target func(f writingCheckFixture) string) func(*writingCheckRig, string) writingCheckRequest {
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.sessionWrite(checkWriter, http.MethodPost, target(rig.fixture),
				map[string]any{"name": fmt.Sprintf("upload %d", rig.uploads), "content": text})
		}
	}
	// reply answers a delivered attempt of the text id names: the first call answers the attempt
	// the rig delivered, and each call after it a new attempt it delivers, so every call is a reply
	// that posts. A second reply to one attempt is its replay, which posts nothing and records no
	// row (TestTheWritingCheckRecordsNoRowForAReplyThatWritesNothing).
	reply := func(target func(f writingCheckFixture) string, id func(f writingCheckFixture) string,
		deliver func(rig *writingCheckRig, id, session string, attempt int)) func(*writingCheckRig, string) writingCheckRequest {
		attempt := 0
		return func(rig *writingCheckRig, text string) writingCheckRequest {
			attempt++
			if attempt > 1 {
				deliver(rig, id(rig.fixture), checkWriter, attempt)
			}
			return rig.sessionWrite(checkWriter, http.MethodPost, target(rig.fixture), map[string]any{"body": text, "attempt": attempt})
		}
	}
	result := func(text string) map[string]any {
		return resultBody("k1", "pass", headCommit, map[string]any{"run": text, "negative_control": cleanProse})
	}
	issue := func(path string) func(f writingCheckFixture) string {
		return func(f writingCheckFixture) string { return strings.ReplaceAll(path, "{key}", f.issue) }
	}
	return []proseRouteCase{
		// Issues.
		// Both versions reuse the same titles; force permits the writes without skipping the writing check.
		{"POST /api/v1/issues", "title", session(http.MethodPost, at("/api/v1/issues"), field("title", "project", "WCK", "force", true)), http.StatusCreated},
		{"POST /api/v2/issues", "title", session(http.MethodPost, at("/api/v2/issues"), field("title", "project", "WCK", "force", true)), http.StatusCreated},
		{"PATCH /api/v1/issues/{key}", "title", session(http.MethodPatch, issue("/api/v1/issues/{key}"), field("title")), http.StatusOK},
		{"PATCH /api/v2/issues/{key}", "title", session(http.MethodPatch, issue("/api/v2/issues/{key}"), field("title")), http.StatusOK},
		// Uploads.
		{"POST /api/v1/issues/{key}/artifacts", "content", upload(issue("/api/v1/issues/{key}/artifacts")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/artifacts", "content", upload(issue("/api/v2/issues/{key}/artifacts")), http.StatusCreated},
		{"POST /api/v1/projects/{key}/artifacts", "content", upload(at("/api/v1/projects/WCK/artifacts")), http.StatusCreated},
		{"POST /api/v2/projects/{key}/artifacts", "content", upload(at("/api/v2/projects/WCK/artifacts")), http.StatusCreated},
		{"POST /api/v1/agents/{session_id}/artifacts", "summary", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.multipartWrite("/api/v1/agents/"+checkWriter+"/artifacts", fmt.Sprintf("trace-%d.txt", rig.uploads), "text/plain", "plain bytes", text, checkWriter)
		}, http.StatusCreated},
		{"POST /api/v2/agents/{session_id}/artifacts", "summary", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.uploads++
			return rig.multipartWrite("/api/v2/agents/"+checkWriter+"/artifacts", fmt.Sprintf("trace-%d.txt", rig.uploads), "text/plain", "plain bytes", text, checkWriter)
		}, http.StatusCreated},
		// Results.
		{"POST /api/v1/issues/{key}/results", "run", session(http.MethodPost, issue("/api/v1/issues/{key}/results"), result), 0},
		{"POST /api/v2/issues/{key}/results", "run", session(http.MethodPost, issue("/api/v2/issues/{key}/results"), result), 0},
		{"POST /api/v1/issues/{key}/results/dry-run", "run", session(http.MethodPost, issue("/api/v1/issues/{key}/results/dry-run"), result), http.StatusOK},
		{"POST /api/v2/issues/{key}/results/dry-run", "run", session(http.MethodPost, issue("/api/v2/issues/{key}/results/dry-run"), result), http.StatusOK},
		{"POST /api/v1/results/{id}/retract", "reason", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/results/" + f.result + "/retract"
		}, field("reason")), 0},
		{"PUT /api/v2/results/{id}/state", "reason", session(http.MethodPut, func(f writingCheckFixture) string {
			return "/api/v2/results/" + f.resultV2 + "/state"
		}, field("reason", "state", "retracted")), 0},
		// Messages.
		{"POST /api/v1/issues/{key}/messages", "body", session(http.MethodPost, issue("/api/v1/issues/{key}/messages"), field("body")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/messages", "body", session(http.MethodPost, issue("/api/v2/issues/{key}/messages"), field("body")), http.StatusCreated},
		{"POST /api/v1/messages/{id}/reply", "body", reply(func(f writingCheckFixture) string { return "/api/v1/messages/" + f.message + "/reply" },
			func(f writingCheckFixture) string { return f.message }, (*writingCheckRig).deliverMessage), http.StatusCreated},
		{"POST /api/v2/messages/{id}/replies", "body", reply(func(f writingCheckFixture) string { return "/api/v2/messages/" + f.messageV2 + "/replies" },
			func(f writingCheckFixture) string { return f.messageV2 }, (*writingCheckRig).deliverMessage), http.StatusCreated},
		{"PATCH /api/v1/messages/{id}", "body", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/messages/" + f.agentMessage }, field("body")), http.StatusOK},
		{"PATCH /api/v2/messages/{id}", "body", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/messages/" + f.agentMessage }, field("body")), http.StatusOK},
		{"POST /api/v1/agents/{session_id}/messages", "body", token(http.MethodPost, at("/api/v1/agents/"+readerSession+"/messages"), field("body", "delivery", "btw")), 0},
		{"POST /api/v2/agents/{session_id}/messages", "body", token(http.MethodPost, at("/api/v2/agents/"+readerSession+"/messages"), field("body", "delivery", "btw")), 0},
		{"POST /api/v1/broadcasts", "body", token(http.MethodPost, at("/api/v1/broadcasts"), field("body", "delivery", "btw", "session_ids", []string{readerSession})), 0},
		{"POST /api/v2/broadcasts", "body", token(http.MethodPost, at("/api/v2/broadcasts"), field("body", "delivery", "btw", "session_ids", []string{readerSession})), 0},
		// Asks.
		{"POST /api/v1/issues/{key}/asks", "question", session(http.MethodPost, issue("/api/v1/issues/{key}/asks"), field("question")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/asks", "question", session(http.MethodPost, issue("/api/v2/issues/{key}/asks"), field("question")), http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/asks", "question", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.projectDocID + "/asks" }, field("question")), http.StatusCreated},
		{"POST /api/v2/artifacts/{id}/asks", "question", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.projectDocID + "/asks" }, field("question")), http.StatusCreated},
		{"PATCH /api/v1/asks/{id}", "question", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askEdit }, field("question")), http.StatusOK},
		{"PATCH /api/v2/asks/{id}", "question", session(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/asks/" + f.askEditV2 }, field("question")), http.StatusOK},
		{"POST /api/v1/asks/{id}/answer", "text", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askAnswer + "/answer" }, field("text", "expected_edited_at", nil)), 0},
		{"PUT /api/v2/asks/{id}/state", "text", token(http.MethodPut, func(f writingCheckFixture) string { return "/api/v2/asks/" + f.askStateV2 + "/state" },
			field("text", "state", "answered", "expected_edited_at", nil)), 0},
		{"POST /api/v1/asks/{id}/resolve", "reason", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askResolve + "/resolve" }, field("reason", "kind", "resolved")), 0},
		{"POST /api/v1/asks/{id}/decline", "note", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/asks/" + f.askDecline + "/decline" }, field("note")), 0},
		// Comments.
		{"POST /api/v1/issues/{key}/comments", "body", session(http.MethodPost, issue("/api/v1/issues/{key}/comments"), field("body")), http.StatusCreated},
		{"POST /api/v2/issues/{key}/comments", "body", session(http.MethodPost, issue("/api/v2/issues/{key}/comments"), field("body")), http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/comments", "body", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.projectDocID + "/comments" }, field("body")), http.StatusCreated},
		{"POST /api/v2/artifacts/{id}/comments", "body", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.projectDocID + "/comments" }, field("body")), http.StatusCreated},
		{"POST /api/v1/comments/{id}/reply", "body", reply(func(f writingCheckFixture) string { return "/api/v1/comments/" + f.comment + "/reply" },
			func(f writingCheckFixture) string { return f.comment }, (*writingCheckRig).deliverComment), http.StatusCreated},
		{"POST /api/v2/comments/{id}/replies", "body", reply(func(f writingCheckFixture) string { return "/api/v2/comments/" + f.commentV2 + "/replies" },
			func(f writingCheckFixture) string { return f.commentV2 }, (*writingCheckRig).deliverComment), http.StatusCreated},
		{"PATCH /api/v1/comments/{id}", "body", token(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v1/comments/" + f.comment }, field("body")), http.StatusOK},
		{"PATCH /api/v2/comments/{id}", "body", token(http.MethodPatch, func(f writingCheckFixture) string { return "/api/v2/comments/" + f.commentV2 }, field("body")), http.StatusOK},
		{"PUT /api/v2/comments/{id}/body", "body", func(rig *writingCheckRig, text string) writingCheckRequest {
			return rig.commentBodyPut(rig.fixture.commentBody, text)
		}, http.StatusOK},
		// Documents.
		{"POST /api/v1/artifacts/{id}/rebuild", "markdown", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.breakNextLoad(rig.fixture.rebuildID)
			return rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+rig.fixture.rebuildID+"/rebuild", map[string]any{"markdown": text})
		}, 0},
		{"POST /api/v2/artifacts/{id}/rebuilds", "markdown", func(rig *writingCheckRig, text string) writingCheckRequest {
			rig.breakNextLoad(rig.fixture.rebuildV2ID)
			return rig.tokenWrite(checkWriter, http.MethodPost, "/api/v2/artifacts/"+rig.fixture.rebuildV2ID+"/rebuilds", map[string]any{"markdown": text})
		}, 0},
		{"POST /api/v1/artifacts/{id}/reviews", "reason", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/reviews" },
			field("reason", "state", "changes_requested")), 0},
		{"POST /api/v2/artifacts/{id}/reviews", "reason", token(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/reviews" },
			field("reason", "state", "changes_requested")), 0},
		// The versioned review names the version its writer read, which must be the version the
		// review records: the document's latest settled version, as no approval request is open on
		// it until the approval-requests case below opens one.
		{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", "reason", func(rig *writingCheckRig, text string) writingCheckRequest {
			version, err := settledVersionNumber(context.Background(), rig.database.Pool, rig.fixture.notesID)
			if err != nil {
				rig.t.Fatalf("read the settled version of the notes document: %v", err)
			}
			return rig.tokenWrite(checkWriter, http.MethodPost, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d/reviews", rig.fixture.notesID, version),
				map[string]any{"reason": text, "state": "changes_requested"})
		}, http.StatusCreated},
		{"POST /api/v1/artifacts/{id}/approval-requests", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/approval-requests" }, field("summary")), 0},
		{"POST /api/v2/artifacts/{id}/approval-requests", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/approval-requests" }, field("summary")), 0},
		{"POST /api/v1/artifacts/{id}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.notesID + "/versions" }, field("summary")), 0},
		{"POST /api/v2/artifacts/{id}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.notesV2ID + "/versions" }, field("summary")), 0},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/issues/" + f.issue + "/artifacts/" + f.notesSlug + "/versions"
		}, field("summary")), 0},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", "summary", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/versions"
		}, field("summary")), 0},
		{"POST /api/v1/artifacts/{id}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v1/artifacts/" + f.editOneID + "/edits" }, replace()), http.StatusOK},
		{"POST /api/v2/artifacts/{id}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string { return "/api/v2/artifacts/" + f.editThreeID + "/edits" }, replace()), http.StatusOK},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/issues/" + f.issue + "/artifacts/" + f.editTwoSlug + "/edits"
		}, replace()), http.StatusOK},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/edits", "ops[0].with", session(http.MethodPost, func(f writingCheckFixture) string {
			return "/api/v1/projects/WCK/artifacts/" + f.projectDocSlug + "/edits"
		}, replace()), http.StatusOK},
	}
}

// TestTheWritingCheckRecordsAndWritesOnEveryProseRoute is the check's behaviour on every route
// whose request carries prose, at both versions: a body breaking an enabled rule is written at
// once and recorded findings with the rule, its field and its reader, and a clean one is recorded
// clean. A route whose text no person reads (readerNone) writes the body, recorded
// exempt_no_reader. A write the route refuses records nothing, as it writes nothing else
// (recordTakenWrites), and every route takes at least one of its writes, which records exactly one
// row; that write sent again under its key is the key's replay, which runs no handler and records
// no row. A dry run, which the check does not read, records none. The cases are held to the
// route table: a route that starts to carry prose needs a case here.
func TestTheWritingCheckRecordsAndWritesOnEveryProseRoute(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	cases := proseRouteCases()
	rules := writingRules()
	covered := map[string]bool{}
	for _, c := range cases {
		if covered[c.route] {
			t.Errorf("%s has two cases", c.route)
		}
		covered[c.route] = true
	}
	requests := mountedRequests()
	for _, name := range slices.Sorted(maps.Keys(requests)) {
		if slices.ContainsFunc(requests[name], requestCarriesProse) && !covered[name] && !strings.Contains(name, "/_test") {
			t.Errorf("%s carries prose and has no case in proseRouteCases", name)
		}
	}
	for _, c := range cases {
		t.Run(c.route, func(t *testing.T) {
			rig.t = t
			method, route, _ := strings.Cut(c.route, " ")
			policy, mounted := rules[c.route]
			if !mounted {
				t.Fatalf("%s is no mounted route", c.route)
			}
			if policy.DryRun != "" {
				// The check does not read a dry run, which writes nothing, so it records nothing,
				// whatever its words break.
				for _, text := range []string{badProse, cleanProse} {
					rig.clearEvents()
					if answered := rig.send(c.write(rig, text)); answered.Code != c.wantStatus {
						t.Fatalf("%s: %d %s, want %d", c.route, answered.Code, answered.Body.String(), c.wantStatus)
					}
					rig.wantRows("the dry run", 0)
				}
				return
			}
			taken := 0
			replayed := false
			// write writes text through the route and answers the one row a write that took place
			// recorded, and false for a write the route refused, which must have recorded none.
			// The first write taken is sent again under its key: the replay records no row.
			write := func(text, what string) (writingCheckEventRow, bool) {
				t.Helper()
				rig.clearEvents()
				request := c.write(rig, text)
				key := uuid.NewString()
				written := rig.send(request, contracts.IdempotencyKeyHeader, key)
				if written.Code == http.StatusUnprocessableEntity || (c.wantStatus != 0 && written.Code != c.wantStatus) {
					t.Fatalf("%s: %d %s, want %d", what, written.Code, written.Body.String(), c.wantStatus)
				}
				if written.Code < 200 || written.Code >= 300 {
					rig.wantRows(fmt.Sprintf("%s, refused (%d %s),", what, written.Code, written.Body.String()), 0)
					return writingCheckEventRow{}, false
				}
				taken++
				event := rig.lastEvent(what)
				if !replayed {
					replayed = true
					rig.clearEvents()
					again := rig.send(request, contracts.IdempotencyKeyHeader, key)
					if again.Code != written.Code || again.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
						t.Errorf("%s sent again under its key: %d %s, want the replay of its %d", what, again.Code, again.Body.String(), written.Code)
					}
					rig.wantRows("the keyed replay of "+what, 0)
				}
				return event, true
			}
			defer func() {
				if taken == 0 {
					t.Errorf("the route took none of its writes, so none shows it records one: give its case a write it takes")
				}
			}()
			if policy.Reader == readerNone {
				if event, took := write(badProse, "bad text to no person"); took && (event.Outcome != store.WritingCheckExemptNoReader ||
					event.Reader != "" || event.Route != route || event.Method != method) {
					t.Errorf("event = %+v, want %s with no reader on %s", event, store.WritingCheckExemptNoReader, c.route)
				}
				return
			}
			if event, took := write(badProse, "bad text"); took && (event.Outcome != store.WritingCheckFindings || event.Route != route ||
				event.Method != method || event.Reader != "alice" || !slices.Equal(event.Rules, []string{badRule}) ||
				!slices.Equal(event.Fields, []string{c.field})) {
				t.Errorf("bad text event = %+v, want %s with %s in %s and reader alice on %s", event, store.WritingCheckFindings, badRule, c.field, c.route)
			}
			want := store.WritingCheckClean
			if strings.HasSuffix(c.route, "/agents/{session_id}/artifacts") {
				want = store.WritingCheckExemptUnreadUpload
			}
			if event, took := write(cleanProse, "clean text"); took && (event.Outcome != want || event.Reader != "alice") {
				t.Errorf("clean event = %+v, want %s with reader alice", event, want)
			}
		})
	}
}
