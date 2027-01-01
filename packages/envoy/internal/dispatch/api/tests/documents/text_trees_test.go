//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// If this test fails because it is brittle, delete it.
func TestEveryWriteOfAStoredTextStoresItsDisplayTree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const (
		commentBody   = "Check **this** before the deploy."
		editedBody    = "Check **that** before the deploy, and the *rollback* too."
		replyBody     = "Checked: the deploy is `green`."
		messageBody   = "The *staging* run is green."
		askQuestion   = "Ship the ~~draft~~ **release** today?"
		optionLabel   = "Yes, `ship it`"
		optionDetail  = "Ships the release *today*."
		editedOption  = "Yes, ship it **now**"
		editedAsk     = "Ship the **release** today, or wait?"
		answerText    = "Shipping **now**."
		resolvedAsk   = "Should the *rollback* be rehearsed?"
		resolveReason = "Rehearsed in the **last** deploy."
		reviewReason  = "The *rollout* section needs the rollback step."
		spec          = "# Spec\n\nThe **plan** is written here.\n"
	)
	issue := apitest.CreateInteractionIssue(t, handler, "TREES", "Stored display trees", spec)

	t.Run("a comment create", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": commentBody}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the comment: status=%d body=%s", created.Code, created.Body.String())
		}
		comment := apitest.DecodeBody[model.Comment](t, created)
		testserver.RequireStoredBodyTree(t, database, "a comment create", comment.Body)

		t.Run("its edit", func(t *testing.T) {
			edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID,
				map[string]any{"body": editedBody}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit the comment: status=%d body=%s", edited.Code, edited.Body.String())
			}
			testserver.RequireStoredBodyTree(t, database, "a comment edit", apitest.DecodeBody[model.Comment](t, edited).Body)
		})

		t.Run("a reply to it", func(t *testing.T) {
			replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
				map[string]any{"body": replyBody, "reply_to": comment.ID}, "bob")
			if replied.Code != http.StatusCreated {
				t.Fatalf("reply to the comment: status=%d body=%s", replied.Code, replied.Body.String())
			}
			testserver.RequireStoredBodyTree(t, database, "a comment reply", apitest.DecodeBody[model.Comment](t, replied).Body)
		})
	})

	t.Run("a message create", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": messageBody}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the message: status=%d body=%s", created.Code, created.Body.String())
		}
		testserver.RequireStoredBodyTree(t, database, "a message create", apitest.DecodeBody[model.Message](t, created).Body)
	})

	t.Run("an ask create, its edit and its answer", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": askQuestion,
			"options":  []map[string]string{{"label": optionLabel, "description": optionDetail}},
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, created)
		testserver.RequireStoredTree(t, database, "an ask's question", ask.Question)
		testserver.RequireStoredTree(t, database, "an ask option's label", ask.Options[0].Label)
		testserver.RequireStoredTree(t, database, "an ask option's description", ask.Options[0].Description)

		edited := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
			"question": editedAsk,
			"options":  []map[string]string{{"label": editedOption}},
		}, "alice")
		if edited.Code != http.StatusOK {
			t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
		}
		reworded := apitest.DecodeBody[model.Ask](t, edited)
		testserver.RequireStoredTree(t, database, "an edited ask's question", reworded.Question)
		testserver.RequireStoredTree(t, database, "an edited ask option's label", reworded.Options[0].Label)
		testserver.RequireStoredTree(t, database, "the question an ask edit replaced", askQuestion)
		testserver.RequireStoredTree(t, database, "the option label an ask edit replaced", optionLabel)

		answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"selected": []string{reworded.Options[0].Label}, "text": answerText,
			"expected_edited_at": reworded.EditedAt,
		}, "alice")
		if answered.Code != http.StatusOK {
			t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
		}
		testserver.RequireStoredTree(t, database, "an ask answer's text", answerText)
	})

	t.Run("an ask resolve", func(t *testing.T) {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
			map[string]any{"question": resolvedAsk}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the ask to resolve: status=%d body=%s", created.Code, created.Body.String())
		}
		ask := apitest.DecodeBody[model.Ask](t, created)
		resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": resolveReason}, "alice")
		if resolved.Code != http.StatusOK {
			t.Fatalf("resolve the ask: status=%d body=%s", resolved.Code, resolved.Body.String())
		}
		testserver.RequireStoredTree(t, database, "a resolution's reason", resolveReason)
	})

	t.Run("a review with a reason", func(t *testing.T) {
		reviewed := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews",
			map[string]any{"state": "changes_requested", "reason": reviewReason}, "alice")
		if reviewed.Code != http.StatusCreated {
			t.Fatalf("review the document: status=%d body=%s", reviewed.Code, reviewed.Body.String())
		}
		testserver.RequireStoredTree(t, database, "a review's reason", reviewReason)
	})
}

func TestDocumentWritesLeaveTheirDisplayTreeToTheFirstRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DTREES", "Document display trees", apitest.UnshownText("# Spec\n\nThe **plan** is written here.\n"))
	target := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/text"
	firstReadStores := func(t *testing.T, what, target, markdown string) {
		t.Helper()
		if _, held := testserver.StoredTreeIn(t, database, pmdoc.DisplayLatest, markdown); held {
			t.Fatalf("%s: the write stored the display tree of %q, want no tree before the first display read", what, markdown)
		}
		apitest.RequireDisplayTree(t, handler, target, "markdown", "markdown_tree")
		testserver.RequireStoredTree(t, database, what+", after its first display read", markdown)
	}

	t.Run("a new issue's spec and a named version over it", func(t *testing.T) {
		named := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/versions",
			map[string]string{"summary": "the plan as it stands"}, "alice")
		if named.Code != http.StatusCreated {
			t.Fatalf("write a named version: status=%d body=%s", named.Code, named.Body.String())
		}
		firstReadStores(t, "the spec and its named version", target, testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID))
	})

	t.Run("a document at a cut", func(t *testing.T) {
		apitest.RequireDisplayTree(t, handler, testserver.WithAsOf(t, target, apitest.DatabaseCut(t, database)), "markdown", "markdown_tree")
	})

	t.Run("a document upload", func(t *testing.T) {
		uploaded := testserver.UploadIssueDocument(t, handler, issue.Key, "Design notes.md", apitest.UnshownText("# Design\n\nThe **notes** are here.\n"))
		firstReadStores(t, "an uploaded document", "/api/v2/artifacts/"+uploaded.ID+"?include=text", testserver.DocumentMarkdown(t, handler, uploaded.ID))
	})
}

func TestABroadcastStoresTheOneTreeOfItsBody(t *testing.T) {
	t.Parallel()
	const body = "Status, please: the **deploy** is held."
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	sent := apitest.PostBroadcast(t, handler, map[string]any{
		"body": body, "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
	}
	created := apitest.DecodeBody[apitest.BroadcastResponse](t, sent)
	testserver.AwaitBroadcastDeliveries(t, handler, created.ID)
	testserver.RequireStoredBodyTree(t, database, "a broadcast's body", body)
	sum := pmdoc.TextSum(body)
	var rows int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from text_trees where sum = $1`, sum[:]).Scan(&rows); err != nil {
		t.Fatalf("count the broadcast's rows: %v", err)
	}
	if rows != 1 {
		t.Errorf("a broadcast to two sessions stored %d rows for one body, want 1", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestThePublishPathStoresTheTreesOfAnEventsPayloadTexts(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const (
		question    = "Ship the **release** today, as the event carries it?"
		label       = "Yes, `ship it`"
		previous    = "Ship the ~~draft~~ today?"
		previousTwo = "Wait for the *rehearsal*"
		answer      = "Shipping, as the event says."
	)
	served := testserver.DirectServer(deps)
	api.ServerStoreEventDisplayTreesForTest(served, context.Background(), []model.Event{
		model.AskEdited.New(model.Event{}, model.Actor{}, model.AskEditEventPayload{
			Ask:      model.Ask{Question: question, Options: []model.AskOption{{Label: label}}},
			Previous: model.AskEditPrevious{Question: previous, Options: []model.AskOption{{Label: previousTwo}}},
		}),
		model.AskAnswered.New(model.Event{}, model.Actor{}, model.AskAnsweredEventPayload{
			PreviousAnswer: &model.AskAnswer{Text: new(answer)},
		}),
	})
	api.ServerDetachedForTest(served).Wait()
	for what, text := range map[string]string{
		"the question an event carries":         question,
		"an option label an event carries":      label,
		"the question an edit replaced":         previous,
		"the option label an edit replaced":     previousTwo,
		"the answer a second answer superseded": answer,
	} {
		testserver.RequireStoredTree(t, database, what, text)
	}
}

func TestThePublishPathReadsEachTextItsEventsCarryOnce(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const body = "The comment on a **moved** mark, which both of its events carry."
	payload := model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-0000000000c1", Body: body}}
	events := []model.Event{
		{ID: 7, Type: "issue.updated", Payload: model.IssueEventPayload{Issue: model.Issue{Title: "No text to read"}}},
		{ID: 8, Type: "comment.created", Payload: payload},
		{ID: 9, Type: "comment.anchor_refreshed", Payload: payload},
		{ID: 10, Type: "ask.edited", Payload: model.AskEditEventPayload{Ask: model.Ask{Question: body}}},
	}
	texts, first := core.EventDisplayTextsForTest(events)
	want := []texttrees.ModeText{{Mode: pmdoc.DisplayBody, Text: body}, {Mode: pmdoc.DisplayLatest, Text: body}}
	if !slices.Equal(texts, want) || first != 1 {
		t.Fatalf("the publish path reads %+v, first carried by event %d, want %+v, first carried by event 1", texts, first, want)
	}
	served := testserver.DirectServer(deps)
	api.ServerStoreEventDisplayTreesForTest(served, context.Background(), events)
	api.ServerDetachedForTest(served).Wait()
	testserver.RequireStoredBodyTree(t, database, "the body a comment's two events carry", body)
	testserver.RequireStoredTree(t, database, "an ask's question equal to that body", body)
	reader := api.ServerReadDisplayTreesForTest(served, context.Background(), true)
	core.AttachEventTreesForTest(events, reader)
	reader.Resolve()
	wantTree := pmdoc.DisplayJSONWithout(body, pmdoc.DisplayBody, nil)
	for _, event := range events[1:3] {
		if tree := event.Trees["payload.body"]; !bytes.Equal(tree, wantTree) {
			t.Errorf("%s carries the body tree\n\t%s\nwant\n\t%s", event.Type, tree, wantTree)
		}
	}
}

func TestAWriteWhoseTreeCannotBeStoredStillSucceeds(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "NOTREE", "A store that fails", "# Spec\n\nWritten here.\n")
	if _, err := database.Pool.Exec(context.Background(), `drop table text_trees`); err != nil {
		t.Fatalf("drop the table the store writes: %v", err)
	}
	const body = "The deploy is **held** until the rollback is rehearsed."
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": body}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a comment with no table to store its tree: status=%d body=%s", created.Code, created.Body.String())
	}
	if stored := apitest.DecodeBody[model.Comment](t, created).Body; stored != body {
		t.Errorf("the comment stored %q, want %q", stored, body)
	}
	apitest.RequireDisplayTree(t, handler, "/api/v1/issues/"+issue.Key+"/comments", "0.body", "0.body_tree")
}

// If this test fails because it is brittle, delete it.
func TestAWrittenTextReadsTheSameBeforeItsTreeIsStoredAsAfter(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "HELD", "Trees stored behind their writes", "# Spec\n\nWritten here.\n")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	testserver.AwaitQuietDatabase(t, database, false)
	release := make(chan struct{})
	releaseStores := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, releaseStores)
	(*api.ServerBeforeTreeStoreForTest(served)) = func() { <-release }

	write := func(target string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, target, body, "alice")
		request.Header.Set(texttrees.Header, "1")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("POST %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return response
	}
	answerText := apitest.UnshownText("Shipping **now**, with the tree's store held.")
	commentBody := apitest.UnshownText("A **comment** posted with the tree's store held.")
	answered := write("/api/v1/asks/"+ask.ID+"/answer",
		map[string]any{"selected": []string{"Ship"}, "text": answerText}, http.StatusOK)
	posted := write("/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": commentBody}, http.StatusCreated)
	reads := []struct {
		name, target, treePath string
		written                *httptest.ResponseRecorder
		writtenPath            string
		mode                   pmdoc.DisplayMode
		text                   string
	}{
		{"the answered ask", "/api/v1/asks/" + ask.ID, "ask.answer.text_tree", answered, "answer.text_tree", pmdoc.DisplayLatest, answerText},
		{"the posted comment", "/api/v1/comments/" + apitest.DecodeBody[model.Comment](t, posted).ID, "comment.body_tree", posted, "body_tree", pmdoc.DisplayBody, commentBody},
	}
	before := make([][]byte, len(reads))
	for index, read := range reads {
		before[index] = apitest.TreesRequest(t, handler, read.target, true).Body.Bytes()
	}
	for _, read := range reads {
		if _, stored := apitest.TableTreeIn(t, database, read.mode, read.text); stored {
			t.Fatalf("%s: the table holds the tree of %q while every store of a tree is held: its write stored it on its request", read.name, read.text)
		}
	}

	releaseStores()
	testserver.AwaitQuietDatabase(t, database, false)
	for index, read := range reads {
		stored, held := testserver.StoredTreeIn(t, database, read.mode, read.text)
		if !held {
			t.Fatalf("%s: the table holds no tree of %q once the stores have run", read.name, read.text)
		}
		after := apitest.TreesRequest(t, handler, read.target, true)
		if !bytes.Equal(after.Body.Bytes(), before[index]) {
			t.Errorf("%s answered before its tree was stored\n\t%s\nand after\n\t%s", read.name, before[index], after.Body.Bytes())
		}
		tree, held := apitest.ValueAt(t, after, read.treePath)
		if !held {
			t.Fatalf("%s carries no %s:\n\t%s", read.name, read.treePath, after.Body.Bytes())
		}
		written, held := apitest.ValueAt(t, read.written, read.writtenPath)
		if !held {
			t.Fatalf("the write of %s answered no %s:\n\t%s", read.name, read.writtenPath, read.written.Body.Bytes())
		}
		if !bytes.Equal(tree, written) {
			t.Errorf("%s: the read's %s is\n\t%s\nand the write's %s\n\t%s", read.name, read.treePath, tree, read.writtenPath, written)
		}
		if want := apitest.SameShape(t, stored); !bytes.Equal(tree, want) {
			t.Errorf("%s: the read's %s is\n\t%s\nand the stored tree\n\t%s", read.name, read.treePath, tree, want)
		}
	}
}

func TestNoReadOfADeletedPostServesTheTreeOfItsOldText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const (
		commentBody = "The **withdrawn** claim about the *rollout*."
		messageBody = "The **withdrawn** note on the *staging* run."
		oldWord     = "withdrawn"
	)
	issue := apitest.CreateInteractionIssue(t, handler, "TREES", "A deleted post's trees", "# Spec\n\nWritten here.\n")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": commentBody}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": messageBody}, "alice")
	reads := []struct{ name, target, treePath string }{
		{"the comment's thread", "/api/v1/comments/" + comment.ID, "comment.body_tree"},
		{"the issue's comment list", "/api/v1/issues/" + issue.Key + "/comments", "0.body_tree"},
		{"the message's thread", "/api/v1/messages/" + message.ID, "message.body_tree"},
		{"the issue's message list", "/api/v1/issues/" + issue.Key + "/messages", "0.message.body_tree"},
	}
	for _, read := range reads {
		if _, held := apitest.ValueAt(t, apitest.TreesRequest(t, handler, read.target, true), read.treePath); !held {
			t.Fatalf("%s carries no %s before the delete", read.name, read.treePath)
		}
	}
	eventLog := "/api/v1/issues/" + issue.Key + "/events"
	apitest.TreesRequest(t, handler, eventLog, true)

	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
	apitest.DeleteIssueMessage(t, handler, message.ID, "alice")
	testserver.RequireStoredBodyTree(t, database, "the deleted comment's old text", commentBody)
	testserver.RequireStoredBodyTree(t, database, "the deleted message's old text", messageBody)

	for _, read := range reads {
		answer := apitest.TreesRequest(t, handler, read.target, true)
		if tree, held := apitest.ValueAt(t, answer, read.treePath); held {
			t.Errorf("%s after the delete carries %s = %s, want none", read.name, read.treePath, tree)
		}
		if strings.Contains(answer.Body.String(), oldWord) {
			t.Errorf("%s after the delete carries the old text: %s", read.name, answer.Body.String())
		}
	}
	answer := apitest.TreesRequest(t, handler, eventLog, true)
	var events []struct {
		Type  string                     `json:"type"`
		Trees map[string]json.RawMessage `json:"trees"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
		t.Fatalf("decode the event log: %v", err)
	}
	for _, event := range events {
		if tree, held := event.Trees["payload.body"]; held {
			t.Errorf("the event log's %s after the delete carries trees[payload.body] = %s, want none", event.Type, tree)
		}
	}
	if strings.Contains(answer.Body.String(), oldWord) {
		t.Errorf("the event log after the delete carries the old text: %s", answer.Body.String())
	}
}
