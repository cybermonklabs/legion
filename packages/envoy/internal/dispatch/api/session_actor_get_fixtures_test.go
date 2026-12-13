package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

	deleteThroughT := func(kind string, document model.Artifact) {
		if kind == "session" {
			w.writeT(t, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, http.StatusNoContent)
			return
		}
		token := w.readerToken(t, rlsOwner, "get-deleter-"+document.ID, []string{model.ScopePerson})
		wantStatus(t, "the person's delete through T", w.bearer(t, token.Token, http.MethodDelete,
			"/api/v1/artifacts/"+document.ID+"?session="+sightHidden, nil), http.StatusNoContent)
	}
	for _, kind := range []string{"session", "act"} {
		deleted := w.document(t, owner, "deleted-actor-"+kind+".md", "# Deleted actor\n\nThe retained text.\n").Artifact
		projectDeleted := w.document(t, "/api/v1/projects/"+rlsOpen, "deleted-project-actor-"+kind+".md", "# Deleted actor\n\nThe retained text.\n").Artifact
		// Deleting a document keeps any pending-settlement row for a later restore, and no
		// settlement clears it while deleted, so settle these before deleting them or the
		// final awaitSettledDocuments waits forever.
		awaitSettled(t, w.database, deleted.ID, projectDeleted.ID)
		for _, document := range []model.Artifact{deleted, projectDeleted} {
			deleteThroughT(kind, document)
		}
		link := w.document(t, owner, "deleted-links-"+kind+".md", "Read dispatch://"+w.issue+"/artifact/"+deleted.Slug+".\n")
		both("/artifacts/{id}/references", "/artifacts/"+link.Artifact.ID+"/references")
	}
	both("/issues/{key}/artifacts", "/issues/"+w.issue+"/artifacts?include_deleted=true")
	both("/projects/{key}/artifacts", "/projects/"+rlsOpen+"/artifacts?include_deleted=true")

	// A map's lane head and its cards each declare their own claim occurrence. actorWriteNewIssue
	// makes and claims each issue as session T, so the head, its grandchild, a second head and the
	// second card under it each carry T's claim, each witnessed by a real claim write.
	head := actorWriteNewIssue(t, w, w.issue)
	actorWriteNewIssue(t, w, head.Key)
	secondHead := actorWriteNewIssue(t, w, w.issue)
	actorWriteNewIssue(t, w, secondHead.Key)

	// A document block reference uses the block-address grammar, not a heading anchor.
	spec := w.document(t, owner, "spec.md", driveSpec+"\n"+waveAsk+"\nThe lantern guide is dispatch://"+rlsOpen+"/artifact/"+w.values["guideSlug"]+".\n")
	w.document(t, owner, "choices.md", ":::decision{#covered-choice shaped=\"dispatch://"+w.issue+"/spec#b-r1\"}\nThe covered choice.\n:::\n")
	awaitSettled(t, w.database, w.values["spec"])
	blockAsks := indexedDecisionBlocks(t, w.handler, w.issue, w.values["spec"], map[string]string{"wave": "How many regions take the first wave?"})
	w.seedGETAskThread(t, owner, blockAsks["wave"])

	// A plan review can name a session; an ordinary document review names a person.
	plan := w.seedGETReviewedPlan(t, w.issue)
	w.values["gatePlan"] = plan.Artifact.ID
	both("/artifacts/{id}", "/artifacts/"+plan.Artifact.ID)
	both("/artifacts/{id}/reviews", "/artifacts/"+plan.Artifact.ID+"/reviews")
	add("/api/v1/issues/{key}/artifacts/{slug}", owner+"/artifacts/"+plan.Artifact.Slug)
	// Gates select the spec and Verification document, never the plan. Reuse the spec
	// for the person's review through T and T's later request, so the gate carries
	// by.act, requested_by and requested_by.act together.
	reapprovalAsk := w.seedGETReapprovalRequest(t, spec.Artifact.ID)
	w.seedGETAskThread(t, owner, reapprovalAsk)
	both("/artifacts/{id}", "/artifacts/"+spec.Artifact.ID)
	add("/api/v1/issues/{key}/artifacts/{slug}", owner+"/artifacts/"+spec.Artifact.Slug)
	for _, ask := range []string{reapprovalAsk, w.values["approvalAsk"]} {
		both("/asks/{id}", "/asks/"+ask+"?include=thread")
	}
	outside := actorWriteNewIssue(t, w, "")
	outsidePlan := w.seedGETReviewedPlan(t, outside.Key)
	outsidePost, _ := w.seedGETCommentThread(t, "/api/v1/issues/"+outside.Key)
	outsideRef := "dispatch://" + outside.Key + "/artifact/" + outsidePlan.Artifact.Slug
	// An issue's references list as members the documents of other issues its content links to,
	// never its own, each with its deleted mark: one deleted by T, one by a person through T.
	var outsideDeleted []model.Artifact
	outsideCites := ""
	for _, kind := range []string{"session", "act"} {
		document := w.document(t, "/api/v1/issues/"+outside.Key, "deleted-outside-"+kind+".md", "# Deleted actor\n\nThe retained text.\n").Artifact
		outsideDeleted = append(outsideDeleted, document)
		outsideCites += " and dispatch://" + outside.Key + "/artifact/" + document.Slug
	}
	notes := w.document(t, owner, "notes.md", "# Covered notes\n\nThe lantern also cites "+outsideRef+" and dispatch://"+outside.Key+"/comment/"+outsidePost+outsideCites+".\n")
	// The links are indexed while their documents stand, and each is settled before its delete
	// for the reason the loop above gives.
	awaitSettled(t, w.database, notes.Artifact.ID, outsideDeleted[0].ID, outsideDeleted[1].ID)
	for index, kind := range []string{"session", "act"} {
		deleteThroughT(kind, outsideDeleted[index])
	}

	guideOwner := "/api/v1/artifacts/" + w.values["guide"]
	w.personT(t, rlsOwner, http.MethodPost, guideOwner+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, guideOwner+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "The guide also cites " + outsideRef + "."}}}, http.StatusOK)
	awaitSettled(t, w.database, w.values["guide"])
	guideApproval := decodeBody[approvalRequestResponse](t, w.writeT(t, http.MethodPost, guideOwner+"/approval-requests", nil, http.StatusCreated)).Ask.ID
	w.seedGETAskThread(t, guideOwner, guideApproval)
	both("/asks/{id}", "/asks/"+guideApproval+"?include=thread")
	// GET /api/v1/me/reviews lists a person's own reviews given with no approval ask: alice's
	// reviews of the guide and the spec through T are hers, and bob's of the review ledger, through
	// T too, is his, so each person's list holds a review whose act names T.
	ledger := w.document(t, owner, "review-ledger.md", "# Review ledger\n\nA document bob reviews through T.\n")
	awaitSettled(t, w.database, ledger.Artifact.ID)
	w.personT(t, rlsMember, http.MethodPost, "/api/v1/artifacts/"+ledger.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)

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

	// T's own comment that reached U, a session both persons see and each holds as a session of
	// their own, then deleted by T: each person's page holds it through U (person_nodes.go's
	// received arm), with T as its deleted_by. U, not T, is the session it reached, since bob does
	// not see T and so reads no tuple into T (graph_tuples' policy, dispatch_tuple_end_visible).
	reached := idOf(t, "T's comment that reached U", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The lantern note that reached U."}, http.StatusCreated))
	w.seedGETDelivery(t, reached, sightSeen, rlsMember, rlsOwner)
	w.writeT(t, http.MethodDelete, "/api/v1/comments/"+reached, nil, http.StatusOK)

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

// seedGETReapprovalRequest approves a non-plan document through T, changes it as T, and
// requests its approval again as T. Its approval keeps the person's review and act beside
// T's requester actor and act. A plan takes no such request (PLAN_APPROVED_BY_REVIEW).
func (w *actorAnswerWorld) seedGETReapprovalRequest(t *testing.T, document string) string {
	t.Helper()
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A new lantern paragraph needs approval."}}}, http.StatusOK)
	awaitSettled(t, w.database, document)
	return decodeBody[approvalRequestResponse](t, w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", nil, http.StatusCreated)).Ask.ID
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
	for _, login := range []string{rlsMember, rlsOwner} {
		w.asOK(t, login, http.MethodPost, owner+"/comments", map[string]any{"body": "The person's lantern reply.", "reply_to": root}, http.StatusCreated)
	}
	// A thread is in a person's Inbox once somebody else has written in it after them, and the
	// person's own reply takes it out of their Inbox (user_threads_record, ownReplyDismissal). The
	// owner's reply puts the thread in the member's Inbox; the member's second reply puts it in the
	// owner's and takes it out of the member's. T's quoted reply, written last, is a session's
	// write: somebody else's to both persons and neither person's own (directPersonLogin), so it
	// brings the thread back to the member's Inbox and leaves it in the owner's. Each person's
	// Inbox then holds T's thread, whose root T deletes below, which its row marks (deleted_by).
	w.asOK(t, rlsMember, http.MethodPost, owner+"/comments", map[string]any{"body": "The person's second lantern reply.", "reply_to": root}, http.StatusCreated)
	reply := idOf(t, "T's marked GET comment reply", w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern reply.", "reply_to": root, "reply_to_block": "b1"}, http.StatusCreated))
	for _, id := range []string{root, reply} {
		w.writeT(t, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": "The corrected lantern comment."}, http.StatusOK)
		w.writeT(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, http.StatusOK)
	}
	if owner == "/api/v1/issues/"+w.issue {
		// A deleted post keeps its own node and state; only its blocks are tombstoned.
		// The proposed read therefore carries this real author's made/changed actors
		// and deletion mark, including each one's act, without inventing a graph row.
		w.asOK(t, rlsOwner, http.MethodPost, statePath(w.issue, graphstore.KindComment+"/"+root, "state"), map[string]any{"state": graphstore.StateProposed}, http.StatusOK)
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

// seedGETDelivery states, as the owner, that comment reached session and that session is a
// session each of persons proved theirs, the facts a person's page reads a delivery to them by
// (personNodesTied). The delivered_to tuple is the one the outbox states for a send the listener
// took (outbox/delivered_graph.go:272-279, deliveredTo, written as graphWriter at :18), which no
// writer of this world states, since it runs no outbox; each alias_of tuple is the one a write
// whose credential proved the session for its person states (graphstore/people.go:387-421,
// aliases). Each is written through graphstore.Write as a seed with no source event
// (graphstore.NoEvent), as move_resolvers_test.go's plantMovedTo writes its tuples.
func (w *actorAnswerWorld) seedGETDelivery(t *testing.T, comment, session string, persons ...string) {
	t.Helper()
	ctx := t.Context()
	at := time.Now().UTC()
	tuples := []graphstore.Tuple{{
		FromKind: graphstore.KindComment, FromID: comment, Kind: graphstore.TupleDeliveredTo,
		ToKind: graphstore.KindSession, ToID: session,
		At: at, Who: model.Actor{Kind: "system", ID: "dispatch-outbox"}, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	for _, person := range persons {
		tuples = append(tuples, graphstore.Tuple{
			FromKind: graphstore.KindSession, FromID: session, Kind: graphstore.TupleAliasOf,
			ToKind: graphstore.KindPerson, ToID: model.CanonicalLogin(person),
			At: at, Who: model.Actor{Kind: "user", ID: person}, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delivery of %s to %s: %v", comment, session, err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		t.Fatalf("state the delivery of %s to %s and %s as a session of %v: %v", comment, session, session, persons, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the delivery of %s to %s: %v", comment, session, err)
	}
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
