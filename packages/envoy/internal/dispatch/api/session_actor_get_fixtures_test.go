package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// seedGETActors supplies the optional states that one unchanged happy-path row
// cannot hold together. Every actor comes from a producing request. The GET
// harness records each variant's actual public answer before making HUSH private.
func (w *actorAnswerWorld) seedGETActors(t *testing.T) {
	t.Helper()
	owner := "/api/v1/issues/" + w.issue
	w.getVariants = map[string][]string{}
	add := func(route, target string) { w.getVariants[route] = append(w.getVariants[route], target) }
	both := func(route, target string) {
		for _, version := range []string{"v1", "v2"} {
			add("/api/"+version+route, "/api/"+version+target)
		}
	}

	// A document block reference uses the block-address grammar, not a heading anchor.
	w.document(t, owner, "spec.md", driveSpec+"\n"+waveAsk+"\nThe lantern guide is dispatch://"+rlsOpen+"/artifact/"+w.values["guideSlug"]+".\n")
	w.document(t, owner, "choices.md", ":::decision{#covered-choice shaped=\"dispatch://"+w.issue+"/spec#b-r1\"}\nThe covered choice.\n:::\n")
	awaitSettled(t, w.database, w.values["spec"])
	blockAsks := indexedDecisionBlocks(t, w.handler, w.issue, w.values["spec"], map[string]string{"wave": "How many regions take the first wave?"})
	w.seedGETAskThread(t, owner, blockAsks["wave"])

	// A plan review can name a session; an ordinary document review names a person.
	plan := w.seedGETReviewedPlan(t, w.issue)
	both("/artifacts/{id}", "/artifacts/"+plan.Artifact.ID)
	both("/artifacts/{id}/reviews", "/artifacts/"+plan.Artifact.ID+"/reviews")
	add("/api/v1/issues/{key}/artifacts/{slug}", owner+"/artifacts/"+plan.Artifact.Slug)
	// A plan takes no person's approval, so T asks again for an ordinary document's.
	reapproval, reapprovalAsk := w.seedGETReapprovalRequest(t, w.issue)
	w.seedGETAskThread(t, owner, reapprovalAsk)
	both("/artifacts/{id}", "/artifacts/"+reapproval.Artifact.ID)
	add("/api/v1/issues/{key}/artifacts/{slug}", owner+"/artifacts/"+reapproval.Artifact.Slug)
	for _, ask := range []string{reapprovalAsk, w.values["approvalAsk"]} {
		both("/asks/{id}", "/asks/"+ask+"?include=thread")
	}
	outside := actorWriteNewIssue(t, w, "")
	outsidePlan := w.seedGETReviewedPlan(t, outside.Key)
	outsidePost, _ := w.seedGETCommentThread(t, "/api/v1/issues/"+outside.Key)
	outsideRef := "dispatch://" + outside.Key + "/artifact/" + outsidePlan.Artifact.Slug
	w.document(t, owner, "notes.md", "# Covered notes\n\nThe lantern also cites "+outsideRef+" and dispatch://"+outside.Key+"/comment/"+outsidePost+".\n")

	guideOwner := "/api/v1/artifacts/" + w.values["guide"]
	w.personT(t, rlsOwner, http.MethodPost, guideOwner+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, guideOwner+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "The guide also cites " + outsideRef + "."}}}, http.StatusOK)
	awaitSettled(t, w.database, w.values["guide"])
	guideApproval := decodeBody[approvalRequestResponse](t, w.writeT(t, http.MethodPost, guideOwner+"/approval-requests", nil, http.StatusCreated)).Ask.ID
	w.seedGETAskThread(t, guideOwner, guideApproval)
	both("/asks/{id}", "/asks/"+guideApproval+"?include=thread")

	for _, askOwner := range []string{owner, guideOwner} {
		for _, state := range []string{"open", "answered", "resolved"} {
			askID := idOf(t, "T's "+state+" GET ask", w.writeT(t, http.MethodPost, askOwner+"/asks", map[string]any{"question": "Which covered lantern state is " + state + "?"}, http.StatusCreated))
			w.writeT(t, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{"question": "Which corrected lantern state is " + state + "?"}, http.StatusOK)
			w.seedGETAskThread(t, askOwner, askID)
			switch state {
			case "answered":
				w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of", map[string]any{"asked_of": rlsOwner}, http.StatusOK)
				ask, err := w.served.loadAsk(t.Context(), w.database.Pool, askID)
				if err != nil {
					t.Fatal(err)
				}
				w.personT(t, rlsOwner, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "The lantern is lit.", "expected_edited_at": ask.EditedAt}, http.StatusOK)
			case "resolved":
				w.writeT(t, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{"kind": "resolved", "reason": "The lantern question is settled."}, http.StatusOK)
			}
			both("/asks/{id}", "/asks/"+askID+"?include=thread")
		}
	}
	// The native decisions entries include resolutions from the ask node. Exercise both a
	// session actor and a person's act; the two exact occurrences have separate witnesses.
	actorAsk := idOf(t, "T's resolved decision entry", w.writeT(t, http.MethodPost, owner+"/asks",
		map[string]any{"question": "Which resolved choice belongs to T?"}, http.StatusCreated))
	w.writeT(t, http.MethodPost, "/api/v1/asks/"+actorAsk+"/resolve",
		map[string]any{"kind": "resolved", "reason": "T settled this choice."}, http.StatusOK)
	actAsk := idOf(t, "the person's resolved decision entry", w.writeT(t, http.MethodPost, owner+"/asks",
		map[string]any{"question": "Which resolved choice belongs to the person acting through T?"}, http.StatusCreated))
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/asks/"+actAsk+"/resolve",
		map[string]any{"kind": "resolved", "reason": "The person settled this choice."}, http.StatusOK)

	// A selected reply exercises a quote on the detail read. Its thread root and
	// replies independently exercise their deletion and resolution marks.
	for _, postOwner := range []string{owner, guideOwner} {
		root, reply := w.seedGETCommentThread(t, postOwner)
		if postOwner == owner {
			w.values["comment"], w.values["correctedComment"] = root, reply
			both("/comments/{id}", "/comments/"+reply)
			both("/comments/{id}", "/comments/"+root)
			add("/api/v1/comments/{id}/blocks", "/api/v1/comments/"+reply+"/blocks")
			for _, version := range []string{"v1", "v2"} {
				prefix := "/api/" + version
				ref := url.QueryEscape("dispatch://" + w.issue + "/comment/" + root)
				add(prefix+"/reference-targets", prefix+"/reference-targets?ref="+ref)
				add(prefix+"/references", prefix+"/references?to="+ref)
			}
		}
	}
	root, reply := w.seedGETMessageThread(t, owner)
	w.values["message"], w.values["correctedMessage"] = root, reply
	both("/messages/{id}", "/messages/"+reply+"?include=blocks")
	add("/api/v1/issues/{key}/messages/{id}", owner+"/messages/"+reply)

	// A person's own comment is corrected by the same person's personal token,
	// which records T in deleted_by.act without changing the comment's author kind.
	for _, login := range []string{rlsMember, rlsOwner} {
		token := mintPersonalToken(t, w.handler, login, "GET correction "+login, []string{model.ScopePerson})
		ask := idOf(t, "T's recipient ask", w.writeT(t, http.MethodPost, owner+"/asks", map[string]any{"question": "Which lantern answer is yours, " + login + "?"}, http.StatusCreated))
		comment := idOf(t, "the person's ask reply", w.asOK(t, login, http.MethodPost, owner+"/comments", map[string]any{"body": "A lantern reply to withdraw.", "ask_id": ask, "mentions": []map[string]string{{"target": "session:" + sightSeen}}, "delivery": "btw"}, http.StatusCreated))
		w.awaitWork(t)
		wantStatus(t, "the person's deletion through T", w.bearer(t, token.Token, http.MethodDelete, "/api/v1/comments/"+comment+"?session="+sightHidden, nil), http.StatusOK)
	}

	// Both priority fault sections need their own claimed issue. The listing's
	// moved cells are requested explicitly by targets.
	for _, parked := range []bool{false, true} {
		issue := actorWriteNewIssue(t, w, "")
		if parked {
			w.writeT(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"advances": []string{w.values["priority"]}}, http.StatusOK)
		}
		w.writeT(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress"}, http.StatusOK)
		w.writeT(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "backlog"}, http.StatusOK)
		if !parked {
			w.writeT(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress"}, http.StatusOK)
		}
		w.writeT(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", nil, http.StatusOK)
	}
	written := decodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, w.writeT(t, http.MethodPost, owner+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated))
	w.writeT(t, http.MethodPost, "/api/v1/results/"+written.Result.ID+"/retract", map[string]any{"reason": "The lantern result named the wrong run."}, http.StatusCreated)

	// Recipient-copy requests and successor replies are distinct stored writers.
	broadcast := w.values["broadcast"]
	read := decodeBody[struct {
		Recipients []struct {
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}](t, w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/broadcasts/"+broadcast, nil, http.StatusOK))
	if len(read.Recipients) != 1 {
		t.Fatalf("covered broadcast has %d recipients, want one", len(read.Recipients))
	}
	message := read.Recipients[0].Message.ID
	w.writeT(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated)
	restore := w.allowHiddenSuccessor(t)
	token := mintPersonalToken(t, w.handler, rlsOwner, "GET successor", []string{model.ScopePerson})
	answer := wantStatus(t, "T's real GET successor reply", w.bearer(t, token.Token, http.MethodPost, "/api/v1/messages/"+message+"/reply", actorWriteSessionBody(map[string]any{"attempt": 1, "body": "The lantern successor reports."})), http.StatusCreated)
	restore()
	w.writeT(t, http.MethodPost, "/api/v1/messages/"+idOf(t, "successor reply", answer)+"/deliveries", map[string]any{"delivery": "btw"}, http.StatusCreated)
	wantStatus(t, "the person's GET broadcast follow-up through T", w.bearer(t, token.Token, http.MethodPost, "/api/v1/agents/"+sightSeen+"/messages?session="+sightHidden, map[string]any{
		"body": "The person follows the lantern report.", "delivery": "btw", "in_reply_to": message,
	}), http.StatusCreated)
	w.awaitWork(t)
	awaitSettledDocuments(t, w.database)
}

// seedGETReviewedPlan is issue's plan, approved by T's plan review: the approval names T as the
// session that recorded it.
func (w *actorAnswerWorld) seedGETReviewedPlan(t *testing.T, issue string) uploadedArtifact {
	t.Helper()
	plan := w.document(t, "/api/v1/issues/"+issue, "plan.md", "# Plan\n\nA covered lantern plan.\n")
	awaitSettled(t, w.database, plan.Artifact.ID)
	tour := &routeTour{database: w.database}
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+plan.Artifact.ID+"/plan-reviews", map[string]any{"version": tour.latestVersion(t, plan.Artifact.ID)}, http.StatusCreated)
	awaitSettled(t, w.database, plan.Artifact.ID)
	return plan
}

// seedGETReapprovalRequest is an ordinary document of issue that a person approved through T,
// that T then changed, and whose approval T asked a person for again, with that request's ask: its
// approval names T as the act of its review and as its requester. A plan takes no such request
// (requestApproval refuses it with PLAN_APPROVED_BY_REVIEW), so this document is not one.
func (w *actorAnswerWorld) seedGETReapprovalRequest(t *testing.T, issue string) (uploadedArtifact, string) {
	t.Helper()
	document := w.document(t, "/api/v1/issues/"+issue, "approval-notes.md", "# Approval notes\n\nA covered lantern passage.\n")
	awaitSettled(t, w.database, document.Artifact.ID)
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A new lantern paragraph needs approval."}}}, http.StatusOK)
	awaitSettled(t, w.database, document.Artifact.ID)
	ask := decodeBody[approvalRequestResponse](t, w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+document.Artifact.ID+"/approval-requests", nil, http.StatusCreated)).Ask.ID
	return document, ask
}

func (w *actorAnswerWorld) seedGETAskThread(t *testing.T, owner, ask string) {
	t.Helper()
	parent := idOf(t, "T's GET ask comment", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern needs a reply.", "ask_id": ask}, http.StatusCreated))
	reply := idOf(t, "T's GET quoted ask reply", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern reply.", "reply_to": parent, "reply_to_block": "b1"}, http.StatusCreated))
	for _, id := range []string{parent, reply} {
		w.writeT(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "The covered lantern, corrected."}, http.StatusOK)
		w.writeT(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, http.StatusOK)
	}
	for _, id := range []string{parent, reply} {
		w.writeT(t, http.MethodDelete, "/api/v1/comments/"+id, nil, http.StatusOK)
	}
	w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern's last reply.", "ask_id": ask, "turn": "agent"}, http.StatusCreated)
}

func (w *actorAnswerWorld) seedGETCommentThread(t *testing.T, owner string) (string, string) {
	t.Helper()
	root := idOf(t, "T's marked GET comment", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern comment."}, http.StatusCreated))
	reply := idOf(t, "T's marked GET comment reply", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern reply.", "reply_to": root, "reply_to_block": "b1"}, http.StatusCreated))
	for _, login := range []string{rlsMember, rlsOwner} {
		w.asOK(t, login, http.MethodPost, owner+"/comments", map[string]any{"body": "The person's lantern reply.", "reply_to": root}, http.StatusCreated)
	}
	for _, id := range []string{root, reply} {
		w.writeT(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "The corrected lantern comment."}, http.StatusOK)
		w.writeT(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, http.StatusOK)
	}
	if owner == "/api/v1/issues/"+w.issue {
		w.seedGETDeletedMeaningPost(t, "comment", root)
	} else {
		w.writeT(t, http.MethodDelete, "/api/v1/comments/"+root, nil, http.StatusOK)
	}
	w.writeT(t, http.MethodDelete, "/api/v1/comments/"+reply, nil, http.StatusOK)
	if owner != "/api/v1/issues/"+w.issue {
		return root, reply
	}
	// A standing source can still name the deleted target; its own changed block
	// supplies graph-edge actor paths without recreating the target's removed text.
	ref := "dispatch://" + w.issue + "/comment/" + root
	linked := idOf(t, "T's standing graph source", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The lantern cites " + ref + " and dispatch://" + w.issue + "."}, http.StatusCreated))
	w.writeT(t, http.MethodPatch, "/api/v1/comments/"+linked, map[string]any{"body": "The corrected lantern cites " + ref + " and dispatch://" + w.issue + "."}, http.StatusOK)
	for _, version := range []string{"v1", "v2"} {
		route := "/api/" + version + "/references"
		w.getVariants[route] = append(w.getVariants[route], route+"?from="+url.QueryEscape("dispatch://"+w.issue+"/comment/"+linked))
	}
	return root, reply
}

func (w *actorAnswerWorld) seedGETMessageThread(t *testing.T, owner string) (string, string) {
	t.Helper()
	root := idOf(t, "T's marked GET message", w.writeT(t, http.MethodPost, owner+"/messages", map[string]any{"body": "The covered lantern message.", "target": "session:" + sightSeen, "delivery": "btw"}, http.StatusCreated))
	reply := idOf(t, "T's marked GET message reply", w.writeT(t, http.MethodPost, owner+"/messages", map[string]any{"body": "The covered lantern message reply.", "in_reply_to": root, "in_reply_to_block": "b1", "target": "session:" + sightSeen, "delivery": "btw"}, http.StatusCreated))
	for _, id := range []string{root, reply} {
		w.writeT(t, http.MethodPatch, "/api/v1/messages/"+id, map[string]any{"body": "The corrected lantern message."}, http.StatusOK)
	}
	w.seedGETDeletedMeaningPost(t, "message", root)
	w.writeT(t, http.MethodDelete, "/api/v1/messages/"+reply, nil, http.StatusOK)
	return root, reply
}

// Restore the real pre-delete embedding rows to exercise the stored-window
// backstop, as TestSearchMeaningHitOfADeletedPostCarriesItsDeleteMark does.
// Both the post and the deletion are real requests; no actor is fabricated.
func (w *actorAnswerWorld) seedGETDeletedMeaningPost(t *testing.T, kind, id string) {
	t.Helper()
	embedder, ok := w.served.deps.Embedder.(*fakeEmbedder)
	if !ok {
		t.Fatal("the GET world has no configured meaning embedder")
	}
	axis := 2
	if kind == "message" {
		axis = 3
	}
	embedWindowsAs(t, w.database, embedder, kind+"_block", kind+"/"+id, angledVector(0.9, axis))
	processAllPending(t, w.database, embedder)
	windows := postWindowRows(t, w.database, kind+"/"+id)
	w.writeT(t, http.MethodDelete, "/api/v1/"+kind+"s/"+id, nil, http.StatusOK)
	writeBackPostWindows(t, w.database, kind+"_block_state", kind+"_id", id, windows)
	if count := postEmbeddingWindows(t, w.database, kind+"/"+id); count == 0 {
		t.Fatalf("the deleted %s has no retained meaning window", kind)
	}
}
