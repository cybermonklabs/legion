package api

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	unreadableRowEdited  = "Edited by a caller who may not read it."
	unreadableRowReason  = "Settled in the thread."
	unreadableRowRetract = "The run was against the wrong commit."
	unreadableRowDecline = "Not mine to answer."
)

const unreadableRowConversation = "session-c0de00000000f11e"

const unreadableRowSesPub, unreadableRowSesPubOwner = "ses_pub_unlisted", "ses_pub_owner"

type unreadableRowSeed = func(t *testing.T, place unreadableRowPlace) (id, ifMatch string)

type unreadableRowSeeded struct{ id, ifMatch string }

type unreadableRowPlaces struct{ private, public, pod unreadableRowSeeded }

type unreadableRowShortIDs struct{ readable, hidden string }

type unreadableRowShortWrite struct {
	write unreadableRowWrite
	rows  unreadableRowShortIDs
}

type unreadableRowSeeds struct {
	t       *testing.T
	rig     *privateProjectRig
	byRoute map[string]unreadableRowWrite
}

func (s *unreadableRowSeeds) place(project string) unreadableRowPlace {
	threads := s.rig.issue(s.t, project, "Rows a caller who may not read them writes to in "+project,
		map[string]any{"spec": "# Spec\n\nAlpha bravo charlie delta echo foxtrot golf hotel.\n"})
	uploadDocument(s.t, s.rig.handler, "/api/v1/issues/"+threads, "verification.md", twoChecks)
	child := s.rig.issue(s.t, brokerTestProject, "Records on the check of "+threads, map[string]any{"parent": threads})
	return unreadableRowPlace{project: project, threads: threads, child: child}
}

func (s *unreadableRowSeeds) comment(body string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		return seededID(t, s.rig.brokerTokenRig, "comment", "/api/v1/issues/"+place.threads+"/comments", map[string]any{"body": body}), ""
	}
}

func (s *unreadableRowSeeds) suggestion(word string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		return seededID(t, s.rig.brokerTokenRig, "suggestion", "/api/v1/issues/"+place.threads+"/comments", map[string]any{
			"body": "Say " + strings.ToUpper(word) + " instead.", "anchor": map[string]any{"artifact": "spec", "quote": word},
			"suggestion": map[string]string{"replace_with": strings.ToUpper(word)},
		}), ""
	}
}

func (s *unreadableRowSeeds) resolvedComment(body string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.comment(body)(t, place)
		requireTaken(t, "resolve the comment "+id, s.rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}), http.StatusOK)
		return id, ""
	}
}

func (s *unreadableRowSeeds) commentBody(body string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.comment(body)(t, place)
		_, etag := commentBodyRead(t, s.rig.handler, id)
		return id, etag
	}
}

func (s *unreadableRowSeeds) message(body string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		return seededID(t, s.rig.brokerTokenRig, "message", "/api/v1/issues/"+place.threads+"/messages", map[string]any{"body": body}), ""
	}
}

func (s *unreadableRowSeeds) result(onChild bool) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		issue := place.threads
		if onChild {
			issue = place.child
		}
		recorded := recordResultAsSession(t, s.rig.handler, issue, brokerTestSession, resultBody("k1", "pass", headCommit, nil))
		if recorded.CheckIssueKey != place.threads {
			t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, issue, recorded.CheckIssueKey, place.threads)
		}
		return recorded.ID, ""
	}
}

func (s *unreadableRowSeeds) question(words string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		return seededID(t, s.rig.brokerTokenRig, "question", "/api/v1/issues/"+place.threads+"/asks", map[string]any{
			"question": words, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}), ""
	}
}

func (s *unreadableRowSeeds) approvalRequest(title string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		issue := createdIssue(t, "file "+title, s.rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": place.project, "title": title + " in " + place.project, "spec": "# Spec\n\nA passage to approve.\n", "force": true,
		}))
		return openApprovalAsk(t, s.rig.handler, issue.PrimaryArtifactID), ""
	}
}

func (s *unreadableRowSeeds) resolvedAsk(words string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.question(words)(t, place)
		requireTaken(t, "resolve the ask "+id, s.rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
			map[string]any{"kind": "resolved", "reason": unreadableRowReason}), http.StatusOK)
		return id, ""
	}
}

func (s *unreadableRowSeeds) answeredAsk(words string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.question(words)(t, place)
		requireTaken(t, "answer the ask "+id, s.rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}), http.StatusOK)
		return id, ""
	}
}

func (s *unreadableRowSeeds) retractedResult(onChild bool) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.result(onChild)(t, place)
		requireTaken(t, "retract the result "+id, retractAsSession(t, s.rig.handler, id, brokerTestSession, unreadableRowRetract), http.StatusCreated)
		return id, ""
	}
}

func (s *unreadableRowSeeds) acceptedSuggestion(word string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.suggestion(word)(t, place)
		requireTaken(t, "accept the suggestion "+id, s.rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/accept", map[string]any{}), http.StatusOK)
		return id, ""
	}
}

func (s *unreadableRowSeeds) routeWrites() []unreadableRowWrite {
	writes := []unreadableRowWrite{
		{route: "PATCH /api/v1/comments/{id}", method: http.MethodPatch, path: "/api/v1/comments/{id}",
			body: map[string]any{"body": unreadableRowEdited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.NotFound, seed: s.comment("A remark the v1 edit names.")},
		{route: "PATCH /api/v2/comments/{id}", method: http.MethodPatch, path: "/api/v2/comments/{id}",
			body: map[string]any{"body": unreadableRowEdited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.CommentNotFound, seed: s.comment("A remark the v2 edit names.")},
		{route: "PUT /api/v2/comments/{id}/body", method: http.MethodPut, path: "/api/v2/comments/{id}/body",
			body: map[string]any{"body": unreadableRowEdited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.CommentNotFound, seed: s.commentBody("A remark the body's replacement names.")},
		{route: "DELETE /api/v1/comments/{id}", method: http.MethodDelete, path: "/api/v1/comments/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.NotFound, seed: s.comment("A remark the v1 delete names.")},
		{route: "DELETE /api/v2/comments/{id}", method: http.MethodDelete, path: "/api/v2/comments/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.CommentNotFound, seed: s.comment("A remark the v2 delete names.")},
		{route: "POST /api/v1/comments/{id}/resolve", method: http.MethodPost, path: "/api/v1/comments/{id}/resolve",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7}, namesSession: true, delegation: true,
			missing: apicode.NotFound, seed: s.comment("A remark the v1 resolve names.")},
		{route: "PUT /api/v2/comments/{id}/state resolved", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "resolved"}, refusedBody: map[string]any{"state": "resolved", "actor": 7}, namesSession: true, delegation: true,
			missing: apicode.CommentNotFound, seed: s.comment("A remark the v2 resolve names.")},
		{route: "POST /api/v1/comments/{id}/accept", method: http.MethodPost, path: "/api/v1/comments/{id}/accept",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: s.suggestion("bravo")},
		{route: "PUT /api/v2/comments/{id}/state accepted", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "accepted"}, refusedBody: map[string]any{"state": "accepted", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: s.suggestion("delta")},
		{route: "POST /api/v1/comments/{id}/reject", method: http.MethodPost, path: "/api/v1/comments/{id}/reject",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: s.suggestion("foxtrot")},
		{route: "PUT /api/v2/comments/{id}/state rejected", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "rejected"}, refusedBody: map[string]any{"state": "rejected", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: s.suggestion("hotel")},
		{route: "POST /api/v1/comments/{id}/reopen", method: http.MethodPost, path: "/api/v1/comments/{id}/reopen",
			body: map[string]any{}, refusedBody: map[string]any{"actor": 7},
			missing: apicode.NotFound, seed: s.resolvedComment("A remark the v1 reopen names.")},
		{route: "PUT /api/v2/comments/{id}/state open", method: http.MethodPut, path: "/api/v2/comments/{id}/state",
			body: map[string]any{"state": "open"}, refusedBody: map[string]any{"state": "open", "actor": 7}, delegation: true,
			missing: apicode.CommentNotFound, seed: s.resolvedComment("A remark the v2 reopen names.")},
		{route: "PATCH /api/v1/messages/{id}", method: http.MethodPatch, path: "/api/v1/messages/{id}",
			body: map[string]any{"body": unreadableRowEdited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.NotFound, seed: s.message("A note the v1 edit names.")},
		{route: "PATCH /api/v2/messages/{id}", method: http.MethodPatch, path: "/api/v2/messages/{id}",
			body: map[string]any{"body": unreadableRowEdited}, refusedBody: map[string]any{"body": 7},
			missing: apicode.MessageNotFound, seed: s.message("A note the v2 edit names.")},
		{route: "DELETE /api/v1/messages/{id}", method: http.MethodDelete, path: "/api/v1/messages/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.NotFound, seed: s.message("A note the v1 delete names.")},
		{route: "DELETE /api/v2/messages/{id}", method: http.MethodDelete, path: "/api/v2/messages/{id}",
			refusedBody: map[string]any{"actor": 7}, missing: apicode.MessageNotFound, seed: s.message("A note the v2 delete names.")},
		{route: "POST /api/v1/results/{id}/retract", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": unreadableRowRetract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: s.result(false)},
		{route: "POST /api/v1/results/{id}/retract, recorded on the public child against its parent's check", method: http.MethodPost, path: "/api/v1/results/{id}/retract",
			body: map[string]any{"reason": unreadableRowRetract}, refusedBody: map[string]any{"reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: s.result(true)},
		{route: "PUT /api/v2/results/{id}/state retracted", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": unreadableRowRetract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: s.result(false)},
		{route: "PUT /api/v2/results/{id}/state retracted, recorded on the public child against its parent's check", method: http.MethodPut, path: "/api/v2/results/{id}/state",
			body: map[string]any{"state": "retracted", "reason": unreadableRowRetract}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.ResultNotFound, seed: s.result(true)},
		{route: "PATCH /api/v1/asks/{id}", method: http.MethodPatch, path: "/api/v1/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v1?"}, refusedBody: map[string]any{"question": 7}, namesSession: true,
			missing: apicode.NotFound, seed: s.question("Which way does the v1 reword take?")},
		{route: "PATCH /api/v2/asks/{id} question", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"question": "Which way, reworded through /api/v2?"}, refusedBody: map[string]any{"question": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: s.question("Which way does the v2 reword take?")},
		{route: "PUT /api/v1/asks/{id}/asked-of", method: http.MethodPut, path: "/api/v1/asks/{id}/asked-of",
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7}, personScope: true, podDecision: true, restrictedLogin: true,
			missing: apicode.NotFound, seed: s.question("Which way does the v1 hand-on take?")},
		{route: "PATCH /api/v2/asks/{id} asked_of", method: http.MethodPatch, path: "/api/v2/asks/{id}",
			body: map[string]any{"asked_of": brokerTestPerson}, refusedBody: map[string]any{"asked_of": 7}, bodyPersonScope: true,
			missing: apicode.AskNotFound, seed: s.question("Which way does the v2 hand-on take?")},
		{route: "POST /api/v1/asks/{id}/answer", method: http.MethodPost, path: "/api/v1/asks/{id}/answer",
			body:        map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"selected": "Yes", "expected_edited_at": nil}, personScope: true, approveOnly: true, podDecision: true,
			missing: apicode.NotFound, seed: s.question("Which way does the v1 answer take?")},
		{route: "PUT /api/v2/asks/{id}/state answered", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
			refusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil}, approveOnly: true, bodyPersonScope: true,
			missing: apicode.AskNotFound, seed: s.question("Which way does the v2 answer take?")},
		{route: "POST /api/v1/asks/{id}/resolve", method: http.MethodPost, path: "/api/v1/asks/{id}/resolve",
			body: map[string]any{"kind": "resolved", "reason": unreadableRowReason}, refusedBody: map[string]any{"kind": "resolved", "reason": 7}, namesSession: true,
			missing: apicode.NotFound, seed: s.approvalRequest("The v1 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state resolved", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "resolved", "reason": unreadableRowReason}, refusedBody: map[string]any{"state": "resolved", "reason": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: s.approvalRequest("The v2 resolve's approval request")},
		{route: "PUT /api/v2/asks/{id}/state retracted", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "retracted", "reason": unreadableRowReason}, refusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			missing: apicode.AskNotFound, seed: s.approvalRequest("The v2 retraction's approval request")},
		{route: "POST /api/v1/asks/{id}/decline", method: http.MethodPost, path: "/api/v1/asks/{id}/decline",
			body: map[string]any{"note": unreadableRowDecline}, refusedBody: map[string]any{"note": 7}, personScope: true, podDecision: true,
			missing: apicode.NotFound, seed: s.question("Which way does the v1 decline take?")},
		{route: "PUT /api/v2/asks/{id}/state declined", method: http.MethodPut, path: "/api/v2/asks/{id}/state",
			body: map[string]any{"state": "declined", "reason": unreadableRowDecline}, refusedBody: map[string]any{"state": "declined", "reason": 7}, bodyPersonScope: true,
			missing: apicode.AskNotFound, seed: s.question("Which way does the v2 decline take?")},
	}
	s.byRoute = make(map[string]unreadableRowWrite, len(writes))
	for _, write := range writes {
		s.byRoute[write.route] = write
	}
	return writes
}

func (s *unreadableRowSeeds) as(route, row string, seed unreadableRowSeed) unreadableRowWrite {
	write, found := s.byRoute[route]
	if !found {
		s.t.Fatalf("no write of %s", route)
	}
	write.route, write.seed = route+", "+row, seed
	return write
}

func (s *unreadableRowSeeds) seed(writes []unreadableRowWrite, place unreadableRowPlace) []unreadableRowSeeded {
	rows := make([]unreadableRowSeeded, len(writes))
	for index, write := range writes {
		rows[index].id, rows[index].ifMatch = write.seed(s.t, place)
	}
	return rows
}

func (s *unreadableRowSeeds) rows(writes []unreadableRowWrite, private, public unreadableRowPlace) []unreadableRowPlaces {
	podPlace := s.place(privateTestProject)
	rows := make([]unreadableRowPlaces, len(writes))
	for index, write := range writes {
		rows[index].private.id, rows[index].private.ifMatch = write.seed(s.t, private)
		rows[index].public.id, rows[index].public.ifMatch = write.seed(s.t, public)
		rows[index].pod.id, rows[index].pod.ifMatch = write.seed(s.t, podPlace)
	}
	return rows
}

func (s *unreadableRowSeeds) stored(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	var writes []unreadableRowWrite
	for _, route := range []string{
		"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	} {
		writes = append(writes,
			s.as(route, "of an ask resolved already", s.resolvedAsk("Which way, settled before "+route+"?")),
			s.as(route, "of an ask answered already", s.answeredAsk("Which way, answered before "+route+"?")))
	}
	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id} question", "PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} asked_of"} {
		writes = append(writes, s.as(route, "of an ask no longer open", s.resolvedAsk("Which way, closed before "+route+"?")))
	}
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		writes = append(writes, s.as(route, "of a result retracted already", s.retractedResult(false)))
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) reverse(private, public unreadableRowPlace) ([]unreadableRowWrite, [][2]unreadableRowSeeded) {
	reverseChild := s.rig.issue(s.t, privateTestProject, "Records on the check of "+public.threads, map[string]any{"parent": public.threads})
	reverseResult := func(t *testing.T, _ unreadableRowPlace) (string, string) {
		recorded := recordResultAsSession(t, s.rig.handler, reverseChild, brokerTestSession, resultBody("k1", "pass", headCommit, nil))
		if recorded.CheckIssueKey != public.threads {
			t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, reverseChild, recorded.CheckIssueKey, public.threads)
		}
		return recorded.ID, ""
	}
	const onPrivateIssue = "recorded on a private issue against a public issue's check"
	writes := []unreadableRowWrite{
		s.as("POST /api/v1/results/{id}/retract", onPrivateIssue, reverseResult),
		s.as("PUT /api/v2/results/{id}/state retracted", onPrivateIssue, reverseResult),
	}
	rows := make([][2]unreadableRowSeeded, len(writes))
	for index, write := range writes {
		for at := range rows[index] {
			rows[index][at].id, rows[index][at].ifMatch = write.seed(s.t, private)
		}
	}
	return writes, rows
}

func unreadableRowApproved(write unreadableRowWrite) unreadableRowWrite {
	write.body = maps.Clone(write.body)
	write.body["selected"] = []string{docs.ApprovalOptionApprove}
	return write
}

func (s *unreadableRowSeeds) approve(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	writes := []unreadableRowWrite{
		unreadableRowApproved(s.as("POST /api/v1/asks/{id}/answer", "of an approval request, approved", s.approvalRequest("The v1 approve-only answer's approval request"))),
		unreadableRowApproved(s.as("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved", s.approvalRequest("The v2 approve-only answer's approval request"))),
		s.as("POST /api/v1/asks/{id}/resolve", "of an approval request", s.approvalRequest("The v1 approve-only resolve's approval request")),
		s.as("PUT /api/v2/asks/{id}/state resolved", "of an approval request", s.approvalRequest("The v2 approve-only resolve's approval request")),
	}
	return writes, s.seed(writes, private)
}

func unreadableRowBlank(write unreadableRowWrite, member string) unreadableRowWrite {
	write.body = maps.Clone(write.body)
	write.body[member] = "   "
	return write
}

func (s *unreadableRowSeeds) order(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	writes := []unreadableRowWrite{
		unreadableRowBlank(s.as("PUT /api/v2/results/{id}/state retracted", "with a blank reason", s.result(false)), "reason"),
		unreadableRowBlank(s.as("PATCH /api/v1/comments/{id}", "with a blank body", s.comment("A remark the v1 blank edit names.")), "body"),
		unreadableRowBlank(s.as("PATCH /api/v2/comments/{id}", "with a blank body", s.comment("A remark the v2 blank edit names.")), "body"),
		unreadableRowBlank(s.as("PATCH /api/v1/messages/{id}", "with a blank body", s.message("A note the v1 blank edit names.")), "body"),
		unreadableRowBlank(s.as("PATCH /api/v2/messages/{id}", "with a blank body", s.message("A note the v2 blank edit names.")), "body"),
		s.as("PUT /api/v2/comments/{id}/state open", "of a thread open already", s.comment("A remark open already.")),
		s.as("PUT /api/v2/comments/{id}/state resolved", "of a suggestion accepted already", s.acceptedSuggestion("charlie")),
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) answered(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	writes := []unreadableRowWrite{
		s.as("POST /api/v1/asks/{id}/answer", "of a question answered already", s.answeredAsk("Which way, answered before the v1 answers of no reader?")),
		s.as("PUT /api/v2/asks/{id}/state answered", "of a question answered already", s.answeredAsk("Which way, answered before the v2 answers of no reader?")),
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) keyed(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded, []string) {
	unlistedComment := func(body string) unreadableRowSeed {
		return func(t *testing.T, place unreadableRowPlace) (string, string) {
			created := s.rig.serve(withPerson(brokerRequest(t, http.MethodPost, "/api/v1/issues/"+place.threads+"/comments", map[string]any{"body": body}, "", ""), unlistedPerson))
			requireTaken(t, "the unlisted person's comment", created, http.StatusCreated)
			return decodeBody[model.Comment](t, created).ID, ""
		}
	}
	const repeated = "repeated under its key once its caller no longer reads it"
	writes := []unreadableRowWrite{
		s.as("PATCH /api/v1/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v1.")),
		s.as("PATCH /api/v2/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v2.")),
		s.as("POST /api/v1/comments/{id}/resolve", repeated, s.comment("A remark resolved under a key through /api/v1.")),
		s.as("PUT /api/v2/comments/{id}/state resolved", repeated, s.comment("A remark resolved under a key through /api/v2.")),
		s.as("POST /api/v1/comments/{id}/reopen", repeated, s.resolvedComment("A remark reopened under a key through /api/v1.")),
		s.as("PUT /api/v2/comments/{id}/state open", repeated, s.resolvedComment("A remark reopened under a key through /api/v2.")),
		s.as("PATCH /api/v1/asks/{id}", repeated, s.question("Which way, reworded under a key through /api/v1?")),
		s.as("PATCH /api/v2/asks/{id} question", repeated, s.question("Which way, reworded under a key through /api/v2?")),
		s.as("POST /api/v1/asks/{id}/answer", repeated, s.question("Which way, answered under a key through /api/v1?")),
		s.as("POST /api/v1/asks/{id}/resolve", repeated, s.question("Which way, resolved under a key through /api/v1?")),
		s.as("POST /api/v1/asks/{id}/decline", repeated, s.question("Which way, declined under a key through /api/v1?")),
	}
	rows := make([]unreadableRowSeeded, len(writes))
	keys := make([]string, len(writes))
	for index, write := range writes {
		rows[index].id, rows[index].ifMatch = write.seed(s.t, private)
		keys[index] = uuid.NewString()
		first := withPerson(brokerRequest(s.t, write.method, strings.Replace(write.path, "{id}", rows[index].id, 1), write.body, "", ""), unlistedPerson)
		first.Header.Set(contracts.IdempotencyKeyHeader, keys[index])
		requireTaken(s.t, write.route+": the first request, while its caller reads the project", s.rig.serve(first), http.StatusOK)
	}
	return writes, rows, keys
}

func (s *unreadableRowSeeds) keyedApprove(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	writes := []unreadableRowWrite{
		unreadableRowApproved(s.as("POST /api/v1/asks/{id}/answer", "of an approval request, approved under a key", s.approvalRequest("The v1 keyed approve-only answer's approval request"))),
		unreadableRowApproved(s.as("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved under a key", s.approvalRequest("The v2 keyed approve-only answer's approval request"))),
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) shared(public unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	const otherSession = "of a readable result, by a session that neither recorded it nor holds its claim"
	writes := []unreadableRowWrite{
		s.as("POST /api/v1/results/{id}/retract", otherSession, s.result(false)),
		s.as("PUT /api/v2/results/{id}/state retracted", otherSession, s.result(false)),
	}
	return writes, s.seed(writes, public)
}

func (s *unreadableRowSeeds) sharedHidden(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	const (
		onPublicIssue          = "recorded on a public issue against the private project's check, by a session that neither recorded it nor holds its claim"
		retractedOnPublicIssue = "recorded on a public issue against the private project's check, retracted already, by a session that neither recorded it nor holds its claim"
		retractedOfHidden      = "of the private project, retracted already, by a session that neither recorded it nor holds its claim"
	)
	var writes []unreadableRowWrite
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		writes = append(writes, s.as(route, onPublicIssue, s.result(true)), s.as(route, retractedOnPublicIssue, s.retractedResult(true)),
			s.as(route, retractedOfHidden, s.retractedResult(false)))
	}
	return writes, s.seed(writes, private)
}

const unreadableRowOwnerAuthor = `{"kind":"user","id":"` + brokerTestPerson + `"}`

func (s *unreadableRowSeeds) directMessage(t *testing.T, _ unreadableRowPlace) (string, string) {
	sent := s.rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+unreadableRowRecipient+"/messages", map[string]any{"body": "A direct message to the session.", "delivery": "btw"})
	requireTaken(t, "the owner's direct message", sent, http.StatusCreated)
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID, ""
}

func (s *unreadableRowSeeds) partylessMessage(t *testing.T, _ unreadableRowPlace) (string, string) {
	id := uuid.NewString()
	seedExec(t, s.rig.database, "a direct message with no node", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
		id, nil, unreadableRowOwnerAuthor, "A direct message an older build wrote.", "session:"+unreadableRowRecipient)
	return id, ""
}

func (s *unreadableRowSeeds) fileOf(session string) string {
	var file string
	if err := s.rig.database.Pool.QueryRow(s.t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, session).Scan(&file); err != nil {
		s.t.Fatalf("store a file of %s's conversation: %v", session, err)
	}
	seedExec(s.t, s.rig.database, "the file's version", `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text)))`, file, session)
	return file
}

func (s *unreadableRowSeeds) writeFileComment(t *testing.T, file, id string) {
	seedExec(t, s.rig.database, "a comment on a conversation's file", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
		id, file, unreadableRowOwnerAuthor, "A remark on the conversation's file.")
}

func (s *unreadableRowSeeds) writeFileAsk(t *testing.T, file, id string) {
	seedExec(t, s.rig.database, "an ask on a conversation's file", `insert into asks (id, artifact_id, author, question, options) values ($1::uuid, $2::uuid, $3::jsonb, $4, $5::jsonb)`,
		id, file, unreadableRowOwnerAuthor, "Which way, on the conversation's file?", `[{"label":"Yes"},{"label":"No"}]`)
	seedExec(t, s.rig.database, "the ask's opening event", `insert into events (artifact_id, seq, type, actor, payload, notify)
		values ($1::uuid, (select coalesce(max(seq), 0) + 1 from events where artifact_id = $1::uuid), 'ask.opened', $2::jsonb, jsonb_build_object('id', $3::text), false)`,
		file, unreadableRowOwnerAuthor, id)
}

func (s *unreadableRowSeeds) commentOn(file string) unreadableRowSeed {
	return func(t *testing.T, _ unreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writeFileComment(t, file, id)
		return id, ""
	}
}

func (s *unreadableRowSeeds) commentBodyOn(file string) unreadableRowSeed {
	return func(t *testing.T, place unreadableRowPlace) (string, string) {
		id, _ := s.commentOn(file)(t, place)
		_, etag := commentBodyRead(t, s.rig.handler, id)
		return id, etag
	}
}

func (s *unreadableRowSeeds) askOn(file string) unreadableRowSeed {
	return func(t *testing.T, _ unreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writeFileAsk(t, file, id)
		return id, ""
	}
}

var (
	unreadableRowCommentRoutes = []string{
		"PATCH /api/v1/comments/{id}", "DELETE /api/v1/comments/{id}", "POST /api/v1/comments/{id}/resolve", "POST /api/v1/comments/{id}/accept",
		"POST /api/v1/comments/{id}/reject", "POST /api/v1/comments/{id}/reopen", "PATCH /api/v2/comments/{id}", "DELETE /api/v2/comments/{id}",
		"PUT /api/v2/comments/{id}/state resolved", "PUT /api/v2/comments/{id}/state accepted", "PUT /api/v2/comments/{id}/state rejected",
		"PUT /api/v2/comments/{id}/state open",
	}
	unreadableRowAskRoutes = []string{
		"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} question", "PATCH /api/v2/asks/{id} asked_of",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	}
	unreadableRowMessageRoutes = []string{"PATCH /api/v1/messages/{id}", "DELETE /api/v1/messages/{id}", "PATCH /api/v2/messages/{id}", "DELETE /api/v2/messages/{id}"}
)

const (
	unreadableRowBetweenParties = "of a direct message between the owner and a session"
	unreadableRowOnFile         = "on an agent's conversation file"
)

func (s *unreadableRowSeeds) noProject(private unreadableRowPlace, file string) ([]unreadableRowWrite, []unreadableRowSeeded) {
	const noParties = "of a direct message with no parties"
	var writes []unreadableRowWrite
	for _, route := range unreadableRowMessageRoutes {
		writes = append(writes, s.as(route, unreadableRowBetweenParties, s.directMessage), s.as(route, noParties, s.partylessMessage))
	}
	fileComment := s.commentOn(file)
	for _, route := range unreadableRowCommentRoutes {
		writes = append(writes, s.as(route, "of a comment "+unreadableRowOnFile, fileComment))
	}
	writes = append(writes, s.as("PUT /api/v2/comments/{id}/body", "of a comment "+unreadableRowOnFile, s.commentBodyOn(file)))
	fileAsk := s.askOn(file)
	for _, route := range unreadableRowAskRoutes {
		writes = append(writes, s.as(route, "of an ask "+unreadableRowOnFile, fileAsk))
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) control(private unreadableRowPlace, file string) ([]unreadableRowWrite, []unreadableRowSeeded) {
	writes := []unreadableRowWrite{
		s.as("PATCH /api/v1/messages/{id}", unreadableRowBetweenParties+", by the session", s.directMessage),
		s.as("PATCH /api/v1/comments/{id}", "of a comment "+unreadableRowOnFile+", by the conversation's session", s.commentOn(file)),
		s.as("PATCH /api/v1/asks/{id}", "of an ask "+unreadableRowOnFile+", by the conversation's session", s.askOn(file)),
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) sessions() {
	seedExec(s.t, s.rig.database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(s.t, s.rig.database, "the sessions' pairs", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`,
		unreadableRowSesPub, unreadableRowSesPubOwner, brokerTestProject)
	seedExec(s.t, s.rig.database, "the sessions' ties", `insert into session_owners (session_id, login) values ($1, $3), ($2, $4)`,
		unreadableRowSesPub, unreadableRowSesPubOwner, unlistedPerson, brokerTestPerson)
	seedMember(s.t, s.rig.database, s.rig.deps, listedPerson, "full", "")
}

func (s *unreadableRowSeeds) writePartiedMessage(t *testing.T, id, author string, parties ...string) {
	actor := `{"kind":"user","id":"` + author + `"}`
	seedExec(t, s.rig.database, "a direct message", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
		id, nil, actor, "A direct message between a person and a session.", parties[len(parties)-1])
	seedExec(t, s.rig.database, "the direct message's node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		values ('message', $1, 'message', 'project', 'live', now(), $2::jsonb, 0, $3::text[])`, id, actor, parties)
}

func (s *unreadableRowSeeds) partiedMessage(author string, parties ...string) unreadableRowSeed {
	return func(t *testing.T, _ unreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writePartiedMessage(t, id, author, parties...)
		return id, ""
	}
}

func (s *unreadableRowSeeds) admitted(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded) {
	const ofAdmitted = "whose conversation every open viewer reads"
	admittedMessage := s.partiedMessage(unreadableRowRestricted, "person:"+unreadableRowRestricted, "session:"+unreadableRowSesPub)
	admittedFile := s.fileOf(unreadableRowSesPub)
	var writes []unreadableRowWrite
	for _, route := range unreadableRowMessageRoutes {
		writes = append(writes, s.as(route, "of a direct message "+ofAdmitted, admittedMessage))
	}
	for _, route := range unreadableRowCommentRoutes {
		writes = append(writes, s.as(route, "of a comment on a file "+ofAdmitted, s.commentOn(admittedFile)))
	}
	writes = append(writes, s.as("PUT /api/v2/comments/{id}/body", "of a comment on a file "+ofAdmitted, s.commentBodyOn(admittedFile)))
	for _, route := range unreadableRowAskRoutes {
		writes = append(writes, s.as(route, "of an ask on a file "+ofAdmitted, s.askOn(admittedFile)))
	}
	return writes, s.seed(writes, private)
}

func (s *unreadableRowSeeds) refusedParty(private unreadableRowPlace) ([]unreadableRowWrite, []unreadableRowSeeded, unreadableRowWrite, unreadableRowSeeded) {
	const ofRefusedParty = "of a direct message whose person party may not read its session"
	refusedPartyMessage := s.partiedMessage(unlistedPerson, "person:"+unlistedPerson, "session:"+unreadableRowSesPubOwner)
	var writes []unreadableRowWrite
	for _, route := range unreadableRowMessageRoutes {
		writes = append(writes, s.as(route, ofRefusedParty, refusedPartyMessage))
	}
	rows := s.seed(writes, private)
	control := s.as("PATCH /api/v1/messages/{id}", ofRefusedParty+", by the owner, who sees the private project", refusedPartyMessage)
	var controlRow unreadableRowSeeded
	controlRow.id, controlRow.ifMatch = control.seed(s.t, private)
	return writes, rows, control, controlRow
}

func (s *unreadableRowSeeds) short(public unreadableRowPlace, file string) []unreadableRowShortWrite {
	shortRows := func(seed unreadableRowSeed, hide func(t *testing.T, id string)) unreadableRowShortIDs {
		readable, _ := seed(s.t, public)
		rows := unreadableRowShortIDs{readable: readable, hidden: chosenID(readable[:8], 1)}
		hide(s.t, rows.hidden)
		return rows
	}
	shortMessage := shortRows(s.message("A note a short id names."), func(t *testing.T, id string) {
		s.writePartiedMessage(t, id, brokerTestPerson, "person:"+brokerTestPerson, "session:"+unreadableRowConversation)
	})
	shortComment := shortRows(s.comment("A remark a short id names."), func(t *testing.T, id string) { s.writeFileComment(t, file, id) })
	shortAsk := shortRows(s.resolvedAsk("Which way, named by a short id?"), func(t *testing.T, id string) { s.writeFileAsk(t, file, id) })
	return []unreadableRowShortWrite{
		{s.as("PATCH /api/v1/messages/{id}", "named by a short id", nil), shortMessage},
		{s.as("PATCH /api/v2/messages/{id}", "named by a short id", nil), shortMessage},
		{s.as("PATCH /api/v1/comments/{id}", "named by a short id", nil), shortComment},
		{s.as("PATCH /api/v2/comments/{id}", "named by a short id", nil), shortComment},
		{s.as("PATCH /api/v1/asks/{id}", "named by a short id", nil), shortAsk},
		{s.as("PATCH /api/v2/asks/{id} question", "named by a short id", nil), shortAsk},
	}
}
