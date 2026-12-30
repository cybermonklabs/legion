//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheKeywordTableHoldsEachVersionOfEachItem(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	defer listener.Close()
	documents := clocktest.New(time.Now())
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, DocumentClock: documents})
	ctx := t.Context()
	history := &keywordHistory{t: t, database: database}

	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rotate the signing keys",
		"# Rotation\n\nThe verifiers read the old key until Monday.\n")
	history.keep("the issue is created with its primary document")
	testserver.AgentEdit(t, handler, issue.PrimaryArtifactID, 2, apitest.ReplaceOp("until Monday.", "until Tuesday, when the auditors sign."))
	history.keep("a second version of the issue's primary document")
	apitest.WantStatus(t, "retitle the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"title": "Rotate the signing keys before the audit"}, "alice"), http.StatusOK)
	history.keep("the issue's title changes")
	apitest.WantStatus(t, "move the issue's status", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"status": "in_progress"}, "alice"), http.StatusOK)
	unchanging := []int64{keywordLatestEvent(t, database, "issue.updated", issue.Key)}
	history.keep("an issue.updated changes only the issue's status")

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The verifiers read the old key until Monday."}, "alice")
	history.keep("a comment")
	mentioned := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can the rotation ship tonight?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.SettledCommentDeliveries(t, database, mentioned.ID)
	history.keep("a comment that mentions a session")
	callbackReply := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "reply through the delivery callback",
		apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It ships at nine, the canary first.",
		}), http.StatusCreated))
	history.keep("the session's reply through the delivery callback")
	apitest.RequireEdit(t, "edit the comment", apitest.EditCommentAs(t, handler, comment.ID, "The verifiers read the old key until Wednesday.", nil, nil))
	history.keep("the comment's edit")
	apitest.WantStatus(t, "resolve the comment", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve",
		map[string]any{}, "alice"), http.StatusOK)
	unchanging = append(unchanging, keywordLatestEvent(t, database, "comment.resolved", issue.Key))
	history.keep("the comment is resolved")

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "Can the rotation wait for the freeze to end?"}, "alice")
	history.keep("an issue message")
	messageReply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "It can; the freeze ends Friday.", "in_reply_to": message.ID,
	}, "bob")
	history.keep("a reply to the issue message")

	apitest.WantStatus(t, "write an ask block into the primary document", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(), "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
		}), http.StatusOK)
	keywordSettleUntilIndexed(t, handler, documents, issue.PrimaryArtifactID, "decision")
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "decision", "Which transport?")
	askID := apitest.BlockAskID(t, handler, issue.Key, "decision")
	history.keep("an ask")
	apitest.WantStatus(t, "edit the ask", apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
		"question": "Which transport ships first?", "actor": apitest.SessionActor(),
	}), http.StatusOK)
	history.keep("the ask's edit")
	apitest.WantStatus(t, "answer the ask", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": "REST first; gRPC after the audit.", "expected_edited_at": testserver.ReadBlockAsk(t, handler, askID).EditedAt,
	}, "alice"), http.StatusOK)
	history.keep("the ask's answer")
	apitest.WantStatus(t, "delete the answered ask's block", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "delete", "block": "decision"}},
		}, "bob"), http.StatusOK)
	keywordSettleDocument(t, handler, documents, issue.PrimaryArtifactID, "after-delete")
	history.keep("the answered ask's block leaves the document")
	if _, err := database.Pool.Exec(ctx, `
		update asks
		   set state = 'resolved', answer = null,
		       resolution = jsonb_build_object(
		         'kind', 'retracted',
		         'reason', 'removed from the document in version 9',
		         'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'),
		         'at', now())
		 where id = $1`, askID); err != nil {
		t.Fatalf("write the retraction an older build's settlement wrote: %v", err)
	}
	apitest.WantStatus(t, "write the answered ask's block back", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": strings.Replace(apitest.TransportAsk,
				"Which transport?", "Which transport ships first?", 1)}},
		}, "bob"), http.StatusOK)
	keywordSettleDocument(t, handler, documents, issue.PrimaryArtifactID, "after-restore")
	var restored int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from events
		 where type = 'ask.answered' and payload->>'id' = $1 and payload->>'restored' = 'true'`, askID).Scan(&restored); err != nil {
		t.Fatalf("count the ask's restored answers: %v", err)
	}
	if restored != 1 {
		t.Fatalf("the ask's block came back with %d restored ask.answered events, want one", restored)
	}
	history.keep("the ask's answer is restored")

	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n\nPage the on-call engineer first.\n")
	documentComment := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the project document",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
			map[string]any{"body": "Name the pager rotation here."}, "alice"), http.StatusCreated))
	history.keep("a comment on a project document")
	documentAsk := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "ask on the project document",
		apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks",
			map[string]any{"question": "Who owns the pager rotation?", "actor": apitest.SessionActor()}), http.StatusCreated))
	history.keep("an ask on a project document")
	if documentComment.IssueKey != nil || documentAsk.IssueKey != nil {
		t.Fatalf("the project document's comment and ask name issues %v and %v, want none", documentComment.IssueKey, documentAsk.IssueKey)
	}

	direct := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "message the session with no issue",
		apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": "The pager rotation moves to Thursday.", "delivery": "btw"}, "alice"), http.StatusCreated))
	if direct.IssueKey != nil {
		t.Fatalf("the direct message names issue %s, want none", *direct.IssueKey)
	}
	history.keep("a message with no issue")

	longBody := keywordLongBody("verifiers")
	longComment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": longBody}, "alice")
	history.keep("a comment longer than an event carries whole")
	apitest.RequireEdit(t, "edit the long comment", apitest.EditCommentAs(t, handler, longComment.ID, longBody+" The kestrel signs it off.", nil, nil))
	history.keep("the long comment's edit")
	longMessage := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": keywordLongBody("auditors")}, "alice")
	history.keep("an issue message longer than an event carries whole")

	apitest.EditIssueMessage(t, handler, message.ID, "Can the rotation wait until the freeze ends on Friday?", "alice")
	history.keep("the issue message's edit")
	apitest.DeleteThreadComment(t, handler, comment.ID, "alice")
	history.keep("the comment's delete")
	apitest.DeleteIssueMessage(t, handler, message.ID, "alice")
	history.keep("the issue message's delete")
	editedLongMessage := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": keywordLongBody("kestrels")}, "alice")
	history.keep("a second issue message longer than an event carries whole")
	apitest.EditIssueMessage(t, handler, editedLongMessage.ID, "The kestrels moved to the spec.", "alice")
	history.keep("the second long message's edit")

	pair := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "The canary takes the first region."}, "alice")
	history.keep("the comment the reversed pair edits")
	a, aStarted := textversionstest.BeginTransaction(t, database)
	defer func() { _ = a.Rollback(context.Background()) }()
	var aBackend int32
	if err := a.QueryRow(ctx, `select pg_backend_pid()`).Scan(&aBackend); err != nil {
		t.Fatalf("read transaction A's backend: %v", err)
	}
	edited := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "B edits the comment",
		apitest.EditCommentAs(t, handler, pair.ID, "The canary takes the first two regions.", nil, nil), http.StatusOK))
	history.keepInside("inside A's window, after B's commit", aBackend)
	const aBody = "The canary takes every region at once."
	if _, err := a.Exec(ctx, `update comments set body = $2, edited_at = now() where id = $1::uuid`, pair.ID, aBody); err != nil {
		t.Fatalf("A writes the comment's body: %v", err)
	}
	payload := model.CommentEventPayload{Comment: edited}
	payload.Body = aBody
	editedAt := aStarted.UTC().Format(time.RFC3339Nano)
	payload.EditedAt = &editedAt
	issueKey := issue.Key
	aEvent, err := deps.Events.Append(ctx, a, model.Event{
		IssueKey: &issueKey, Type: "comment.edited", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
	})
	if err != nil {
		t.Fatalf("A appends its comment.edited: %v", err)
	}
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit transaction A: %v", err)
	}
	history.keep("after A's commit")
	requireReversedPair(t, database, pair.ID, aEvent.ID)

	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("fill the keyword table: %v", err)
	}
	history.keep("the end, after the fill")
	history.reversed = keywordItem{"comment", pair.ID}
	history.reversedEvent = aEvent.ID
	history.verify()
	if t.Failed() {
		return
	}

	history.requireVersion("the session's reply through the delivery callback", keywordItem{"comment", callbackReply.ID},
		func(v keywordVersion) bool { return v.eventType == "comment.answered" }, "started by its comment.answered")
	history.requireVersion("a reply to the issue message", keywordItem{"message", messageReply.ID},
		func(v keywordVersion) bool { return v.eventType == "message.answered" }, "started by its message.answered")
	history.requireVersion("a comment longer than an event carries whole", keywordItem{"comment", longComment.ID},
		func(v keywordVersion) bool { return v.truncated && v.bodyFrom == "history" }, "whole from its body history, its event's body cut")
	history.requireVersion("the long comment's edit", keywordItem{"comment", longComment.ID},
		func(v keywordVersion) bool { return v.truncated && v.bodyFrom == "row" }, "whole from its row, its event's body cut")
	history.requireVersion("an issue message longer than an event carries whole", keywordItem{"message", longMessage.ID},
		func(v keywordVersion) bool { return v.truncated && v.bodyFrom == "row" }, "whole from its row, its event's body cut")
	history.requireVersion("a second issue message longer than an event carries whole", keywordItem{"message", editedLongMessage.ID},
		func(v keywordVersion) bool { return v.truncated && v.bodyFrom == "history" }, "whole from its body history, its event's body cut")
	history.requireVersion("the issue message's edit", keywordItem{"message", message.ID},
		func(v keywordVersion) bool { return v.eventType == "message.edited" }, "started by its message.edited")
	history.requireVersion("the comment's delete", keywordItem{"comment", comment.ID},
		func(v keywordVersion) bool {
			return v.eventType == "comment.deleted" && v.body == "" && v.bodyFrom == "event"
		},
		"of the empty body, started by its comment.deleted")
	history.requireVersion("the issue message's delete", keywordItem{"message", message.ID},
		func(v keywordVersion) bool {
			return v.eventType == "message.deleted" && v.body == "" && v.bodyFrom == "event"
		},
		"of the empty body, started by its message.deleted")
	if rows := textversionstest.RowsOf(t, database, unchanging...); rows != 0 {
		t.Errorf("the status-only issue.updated and the comment.resolved (events %v) have %d rows, want none", unchanging, rows)
	}
}

// A batch of the fill takes up to 500 events, and the test needs two batches beside the requests
// after the first.
const keywordBacklogOfThreeBatches = 1100

// If this test fails because it is brittle, delete it.
func TestTheKeywordFillWritesWhileTheServerAnswers(t *testing.T) {
	t.Parallel()
	filled, quiet := newKeywordServer(t, nil), newKeywordServer(t, nil)
	backlog := seedKeywordBacklog(t, filled.database, filled.deps.Events, keywordBacklogOfThreeBatches)
	seedKeywordBacklog(t, quiet.database, quiet.deps.Events, keywordBacklogOfThreeBatches)
	last := backlog[len(backlog)-1].ID

	turns := newKeywordBatchTurns()
	fill := runKeywordFill(t, filled, reserveKeywordFillLeases(t, storetest.Traced(t, filled.database.Pool, turns, nil)))
	keywordAwaitLineFrom(t, fill, 0, keywordBatchLine)
	if cursor := textversionstest.Cursor(t, filled.database); cursor >= last {
		t.Fatalf("the fill's first batch took the cursor to %d, the backlog's last event %d: nothing is left to catch up beside the requests", cursor, last)
	}
	var rounds [][]keywordAnswer
	testwait.Until(t, fmt.Sprintf("the keyword fill's cursor to reach the backlog's last event %d while rounds of requests run", last), func() (int64, bool) {
		cursor := textversionstest.Cursor(t, filled.database)
		if cursor >= last {
			return cursor, true
		}
		if !turns.waiting() {
			fill.Wake()
			return cursor, false
		}
		turns.during(func() { rounds = append(rounds, keywordRound(t, filled, len(rounds)+1, fill.Wake)) })
		cursor = textversionstest.Cursor(t, filled.database)
		return cursor, cursor >= last
	})
	turns.Open()
	if batches := turns.overlapping(); batches < 2 {
		t.Fatalf("the fill wrote %d batches while %d rounds of requests ran, want at least two", batches, len(rounds))
	}

	for index, filledAnswers := range rounds {
		quietAnswers := keywordRound(t, quiet, index+1, func() {})
		for n := range max(len(filledAnswers), len(quietAnswers)) {
			if n >= len(filledAnswers) || n >= len(quietAnswers) {
				t.Errorf("round %d: the server with the fill answered %d requests, the one without %d", index+1, len(filledAnswers), len(quietAnswers))
				break
			}
			got, want := filledAnswers[n], quietAnswers[n]
			if got != want {
				at := keywordFirstDifference(got.body, want.body)
				t.Errorf("round %d, %s: with the fill it answered %d, from byte %d of its body %.300s\nwith no fill %s answered %d, from byte %d %.300s",
					index+1, got.request, got.status, at, got.body[at:], want.request, want.status, at, want.body[at:])
			}
		}
	}

	newest := apitest.LastEventID(t, filled.database)
	keywordAwaitCursor(t, filled.database, newest, fill.Wake)
	fill.Stop(t)
	textversionstest.RequireRowsOf(t, filled.database, backlog)
	if _, err := textversions.SweepToEnd(t.Context(), filled.database); err != nil {
		t.Fatalf("sweep the keyword table the fill beside the requests wrote: %v", err)
	}
	written := keywordTableRows(t, filled.database, newest)
	for _, statement := range []string{
		`delete from search_text_versions_spec`,
		`delete from search_text_versions`,
		`delete from search_text_versions_fill`,
	} {
		if _, err := filled.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("empty the keyword table, its marks and its cursor (%s): %v", statement, err)
		}
	}
	if err := textversions.FillToHorizon(t.Context(), filled.database, events.NewHorizon(filled.database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("fill the keyword table again on the quiet database: %v", err)
	}
	if _, err := textversions.SweepToEnd(t.Context(), filled.database); err != nil {
		t.Fatalf("sweep the keyword table filled again from no row: %v", err)
	}
	again := keywordTableRows(t, filled.database, newest)
	if len(written) != len(again) {
		t.Errorf("the fill beside the requests wrote %d rows for events up to %d; a fill from no row writes %d", len(written), newest, len(again))
	}
	for index := range min(len(written), len(again)) {
		if written[index] != again[index] {
			t.Fatalf("row %d: the fill beside the requests wrote\n%.600s\na fill from no row writes\n%.600s", index, written[index], again[index])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheKeywordFillPausesWhileTheAnswersReadIsSlow(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC))
	server := newKeywordServer(t, fake)
	backlog := seedKeywordBacklog(t, server.database, server.deps.Events, 600)
	last := backlog[len(backlog)-1].ID
	issue := apitest.CreateInteractionIssue(t, server.handler, "TEST", "Rotate the signing keys", "# Rotation\n")
	keywordRecordCursorWrites(t, server.database)
	const answers = "/api/v1/agents/" + apitest.AnswersSession + "/answers"

	gate := newKeywordBatchGate(t)
	fill := runKeywordFill(t, server, reserveKeywordFillLeases(t, storetest.Traced(t, server.database.Pool, gate, nil)))
	testcleanup.Add(t, gate.release)
	testwait.Receive(t, "the keyword fill's first batch to send its first statement", gate.reached)
	pause := newKeywordFillClock(t, fake, server.database)
	wrote := len(fill.Lines(t, ""))

	holder, _ := textversionstest.BeginTransaction(t, server.database)
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table message_deliveries in access exclusive mode`); err != nil {
		t.Fatalf("lock message_deliveries: %v", err)
	}
	held := make(chan *httptest.ResponseRecorder, 1)
	go func() { held <- apitest.DispatchRequest(t, server.handler, http.MethodGet, answers, nil, "alice") }()
	testwait.Until(t, "the answers read to wait on message_deliveries", func() (int, bool) {
		queued, err := storetest.LockWaiters(t.Context(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return queued, queued >= 1
	})
	pause.moveTo(t, fake.Now().Add(sessionanswers.SlowRead+time.Millisecond))
	if !server.latency.Slow(fake.Now()) {
		t.Fatalf("the answers read held by the lock is not slow at %s, %v after it began", fake.Now(), sessionanswers.SlowRead+time.Millisecond)
	}
	gate.release()

	if first := keywordLineAt(t, fill, wrote); !strings.HasPrefix(first, keywordBatchLine) {
		t.Fatalf("the batch held at its first statement as the answers read turned slow logged %q, not its batch line:\n%s", first, fill.Log())
	}
	pause.moveTo(t, pause.Next(t, "the keyword fill's rest after the batch in flight as the answers read turned slow"))
	switch next := keywordLineAt(t, fill, wrote+1); {
	case strings.HasPrefix(next, keywordBatchLine):
		t.Fatalf("after the answers read turned slow, the fill wrote the batch in flight and then another, %q, without pausing:\n%s", next, fill.Log())
	case !strings.HasPrefix(next, keywordPausedLine):
		t.Fatalf("after the batch in flight as the answers read turned slow, the fill logged %q, not its pause:\n%s", next, fill.Log())
	}
	pausedAt := wrote + 1
	batchesBeforePause := keywordCountLines(fill.Lines(t, "")[:pausedAt], keywordBatchLine)
	var pauseMark int64
	if before := keywordCursorWritesAfter(t, server.database, 0); len(before) > 0 {
		pauseMark = before[len(before)-1].id
	}
	paused := textversionstest.Cursor(t, server.database)
	if paused >= last {
		t.Fatalf("the fill paused with its cursor at %d, the backlog's last event %d: it was not catching up", paused, last)
	}
	requirePaused := func(when string) {
		t.Helper()
		if cursor := textversionstest.Cursor(t, server.database); cursor != paused {
			t.Fatalf("the cursor moved from %d to %d %s:\n%s", paused, cursor, when, fill.Log())
		}
		if after := keywordCursorWritesAfter(t, server.database, pauseMark); len(after) > 0 {
			t.Fatalf("the fill wrote its cursor to event %d %s:\n%s", after[0].event, when, fill.Log())
		}
		if batches := len(fill.Lines(t, keywordBatchLine)); batches != batchesBeforePause {
			t.Fatalf("the fill logged %d batches %s, want none:\n%s", batches-batchesBeforePause, when, fill.Log())
		}
	}

	writes := 0
	ask := pause.Next(t, "the paused fill's first ask again")
	for step := 1; step <= 20; step++ {
		if step%2 == 1 {
			writes++
			keywordWriteUnderLock(t, server, issue.Key, writes)
			fill.Wake()
		}
		pause.moveTo(t, ask)
		ask = pause.Next(t, fmt.Sprintf("the paused fill to ask again after its ask %d, while the answers read is held", step))
		requirePaused(fmt.Sprintf("at its ask %d while the answers read was held by the lock", step))
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release message_deliveries: %v", err)
	}
	if response := testwait.Receive(t, "the held answers read to answer once the lock is released", held); response.Code != http.StatusOK {
		t.Fatalf("the held answers read answered %d: %s", response.Code, response.Body.String())
	}
	ended := fake.Now()
	continuing := ended.Add(sessionanswers.SlowWithin)

	for ask.Before(continuing) {
		if response := apitest.DispatchRequest(t, server.handler, http.MethodGet, answers, nil, "alice"); response.Code != http.StatusOK {
			t.Fatalf("an answers read after the release answered %d: %s", response.Code, response.Body.String())
		}
		pause.moveTo(t, ask)
		since := ask.Sub(ended)
		ask = pause.Next(t, fmt.Sprintf("the paused fill to ask again after its ask %v after the held read ended", since))
		requirePaused(fmt.Sprintf("at its ask %v after the held read ended, inside the %v after it", since, sessionanswers.SlowWithin))
	}

	pause.moveTo(t, ask)
	keywordAwaitLineFrom(t, fill, pausedAt, keywordContinuesLine)
	testwait.Until(t, fmt.Sprintf("the cursor to move from %d once the fill says it continues", paused), func() (int64, bool) {
		cursor := textversionstest.Cursor(t, server.database)
		return cursor, cursor != paused
	})
	newest := apitest.LastEventID(t, server.database)
	keywordAwaitCursor(t, server.database, newest, fill.Wake)
	if after := keywordCursorWritesAfter(t, server.database, pauseMark); len(after) == 0 {
		t.Fatalf("no write of the keyword fill's cursor was recorded after its pause, though the cursor moved from %d to %d", paused, newest)
	}
	textversionstest.RequireRowsOf(t, server.database, backlog)
	var underLock int
	if err := server.database.Pool.QueryRow(t.Context(), `
		select count(distinct e.id) from events e join search_text_versions v on v.event_id = e.id
		 where e.type = 'comment.created' and e.issue_key = $1`, issue.Key).Scan(&underLock); err != nil {
		t.Fatalf("count the rows of the comments written under the lock: %v", err)
	}
	if underLock != writes {
		t.Fatalf("%d of the %d comments written under the lock have rows", underLock, writes)
	}
}

func requireReversedPair(t *testing.T, database *store.Store, comment string, aEvent int64) {
	t.Helper()
	var bEvent int64
	var aSeq, bSeq int32
	var aAt, bAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select b.id, b.seq, b.created_at, a.seq, a.created_at
		  from events a, events b
		 where a.id = $2 and b.type = 'comment.edited' and b.payload->>'id' = $1 and b.id <> a.id`,
		comment, aEvent).Scan(&bEvent, &bSeq, &bAt, &aSeq, &aAt); err != nil {
		t.Fatalf("read the reversed pair's two edits: %v", err)
	}
	if aSeq <= bSeq || !aAt.Before(bAt) {
		t.Fatalf("A's event %d has seq %d and created_at %s, B's event %d seq %d and created_at %s: not a reversed pair",
			aEvent, aSeq, aAt.Format(time.RFC3339Nano), bEvent, bSeq, bAt.Format(time.RFC3339Nano))
	}
}

func keywordLongBody(word string) string {
	paragraphs := make([]string, 3)
	for index := range paragraphs {
		sentence := fmt.Sprintf("The %s read paragraph %d of the rotation plan before the audit. ", word, index+1)
		paragraphs[index] = strings.TrimSpace(strings.Repeat(sentence, 11000/len(sentence)+1))
	}
	return strings.Join(paragraphs, "\n\n")
}

func keywordLatestEvent(t *testing.T, database *store.Store, eventType, issue string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(),
		`select id from events where type = $1 and issue_key = $2 order by id desc limit 1`, eventType, issue).Scan(&id); err != nil {
		t.Fatalf("read %s's latest %s: %v", issue, eventType, err)
	}
	return id
}

type keywordServer struct {
	handler   http.Handler
	database  *store.Store
	deps      core.Deps
	served    *api.ServerForTest
	latency   *sessionanswers.Latency
	fillClock clock.Clock
}

func newKeywordServer(t *testing.T, fake *clocktest.Fake) keywordServer {
	t.Helper()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	now, fillClock := time.Now, clock.Clock(nil)
	if fake != nil {
		now, fillClock = fake.Now, fake
	}
	latency := sessionanswers.NewLatency(now)
	deps.AnswersLatency = latency
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	return keywordServer{handler: mux, database: database, deps: deps, served: served, latency: latency, fillClock: fillClock}
}

func reserveKeywordFillLeases(t *testing.T, pool *store.Pool) *store.RawLeasePool {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := callers.ForAll(textversions.LeaseCallers()...)
	if err != nil {
		t.Fatalf("reserve the keyword fill's leases: %v", err)
	}
	return leases
}

func runKeywordFill(t *testing.T, server keywordServer, leases textversions.Leases) *textversionstest.Fill {
	t.Helper()
	serving := make(chan struct{})
	close(serving)
	config := textversions.Config{
		Leases:  leases,
		Horizon: events.NewHorizon(server.database.Pool),
		Latency: server.latency,
		Serving: serving,
		Clock:   server.fillClock,
	}
	return textversionstest.StartFill(t, func(ctx context.Context, wake <-chan struct{}, logger *slog.Logger) error {
		config.Events, config.Logger = wake, logger
		return textversions.Run(ctx, config)
	})
}

const (
	keywordBatchLine     = "dispatch: the keyword fill wrote a batch"
	keywordPausedLine    = "dispatch: the keyword fill paused:"
	keywordContinuesLine = "dispatch: the keyword fill continues:"
)

const keywordBatchFirstStatement = "select set_config('lock_timeout'"

type keywordBatchGate struct {
	held    atomic.Bool
	reached chan struct{}
	open    <-chan struct{}
	release func()
}

func newKeywordBatchGate(t *testing.T) *keywordBatchGate {
	t.Helper()
	open, release := apitest.HeldUntilReleased(t)
	return &keywordBatchGate{reached: make(chan struct{}), open: open, release: release}
}

func (g *keywordBatchGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, keywordBatchFirstStatement) && g.held.CompareAndSwap(false, true) {
		close(g.reached)
		select {
		case <-g.open:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (g *keywordBatchGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type keywordBatchTurns struct {
	mu              sync.Mutex
	running, opened bool
	held            int
	turn            chan struct{}
	inFlight        map[*pgx.Conn]time.Time
	batches, rounds []keywordSpan
}

type keywordSpan struct{ from, to time.Time }

func newKeywordBatchTurns() *keywordBatchTurns {
	return &keywordBatchTurns{turn: make(chan struct{}), inFlight: map[*pgx.Conn]time.Time{}}
}

func (k *keywordBatchTurns) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(data.SQL, keywordBatchFirstStatement) {
		return ctx
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for len(k.batches) > 0 && !k.running && !k.opened {
		turn := k.turn
		k.held++
		k.mu.Unlock()
		select {
		case <-turn:
		case <-ctx.Done():
		}
		k.mu.Lock()
		k.held--
		if ctx.Err() != nil {
			return ctx
		}
	}
	k.inFlight[conn] = time.Now()
	return ctx
}

func (k *keywordBatchTurns) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	k.mu.Lock()
	defer k.mu.Unlock()
	from, ok := k.inFlight[conn]
	if !ok {
		return
	}
	switch tag := data.CommandTag.String(); {
	case data.Err == nil && tag == "COMMIT":
		k.batches = append(k.batches, keywordSpan{from: from, to: time.Now()})
		delete(k.inFlight, conn)
	case data.Err != nil || tag == "ROLLBACK":
		delete(k.inFlight, conn)
	}
}

func (k *keywordBatchTurns) waiting() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.held > 0
}

func (k *keywordBatchTurns) during(round func()) {
	k.mu.Lock()
	k.running = true
	k.rounds = append(k.rounds, keywordSpan{from: time.Now()})
	close(k.turn)
	k.turn = make(chan struct{})
	k.mu.Unlock()
	defer func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.running = false
		k.rounds[len(k.rounds)-1].to = time.Now()
	}()
	round()
}

func (k *keywordBatchTurns) Open() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.opened = true
	close(k.turn)
	k.turn = make(chan struct{})
}

func (k *keywordBatchTurns) overlapping() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	count := 0
	for _, b := range k.batches {
		if slices.ContainsFunc(k.rounds, func(r keywordSpan) bool { return !b.from.After(r.to) && !b.to.Before(r.from) }) {
			count++
		}
	}
	return count
}

type keywordFillClock struct {
	fake            *clocktest.Fake
	database        *store.Store
	renew, lossSpan time.Duration
	renewal, loss   time.Time
}

func newKeywordFillClock(t *testing.T, fake *clocktest.Fake, database *store.Store) *keywordFillClock {
	t.Helper()
	took := fake.Now()
	armed := fake.AwaitArmed(t, "the keyword fill's hold to arm its first renewal and its loss deadline", 2)
	if len(armed) != 2 {
		t.Fatalf("with its first batch held at its first statement, the keyword fill has armed %v on the fake clock, which stands at %s; want its hold's first renewal and loss deadline alone", armed, took)
	}
	c := &keywordFillClock{fake: fake, database: database, renew: armed[0].Sub(took), lossSpan: armed[1].Sub(took), renewal: armed[0], loss: armed[1]}
	c.keepRowLive(t)
	return c
}

func (c *keywordFillClock) keepRowLive(t *testing.T) {
	t.Helper()
	tag, err := c.database.Pool.Exec(t.Context(),
		`update duty_holds set expires_at = now() + interval '1 day' where name = 'search-text-versions-fill'`)
	if err != nil {
		t.Fatalf("keep the keyword fill's hold's row live: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("keep the keyword fill's hold's row live: the update changed %d rows, want the fill's hold's one (textversions' hold name, search-text-versions-fill)", tag.RowsAffected())
	}
}

func (c *keywordFillClock) Next(t *testing.T, what string) time.Time {
	t.Helper()
	armed := c.fake.AwaitArmed(t, what, 3)
	own := slices.Clone(armed)
	for _, hold := range []time.Time{c.renewal, c.loss} {
		if at := slices.IndexFunc(own, hold.Equal); at >= 0 {
			own = slices.Delete(own, at, at+1)
		}
	}
	if len(armed) != 3 || len(own) != 1 {
		t.Fatalf("%s: the fake clock holds %v; want the hold's renewal at %s, its loss deadline at %s and one timer of the fill's",
			what, armed, c.renewal.Format(time.RFC3339Nano), c.loss.Format(time.RFC3339Nano))
	}
	return own[0]
}

func (c *keywordFillClock) moveTo(t *testing.T, at time.Time) {
	t.Helper()
	if !at.Before(c.loss) {
		t.Fatalf("moving the fake clock to %s would reach the keyword fill's hold's loss deadline %s, which no renewal moved",
			at.Format(time.RFC3339Nano), c.loss.Format(time.RFC3339Nano))
	}
	for !at.Before(c.renewal) {
		c.fake.Set(c.renewal)
		c.loss = c.renewal.Add(c.lossSpan)
		c.fake.AwaitArmedAt(t, "the keyword fill's hold to confirm its renewal and move its loss deadline", c.loss)
		c.keepRowLive(t)
		c.renewal = c.renewal.Add(c.renew)
		c.fake.AwaitArmedAt(t, "the keyword fill's hold to arm its next renewal", c.renewal)
	}
	c.fake.Set(at)
}

func keywordLineAt(t *testing.T, fill *textversionstest.Fill, index int) string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the keyword fill to log its line %d", index+1), func() (string, bool) {
		lines := fill.Lines(t, "")
		if len(lines) > index {
			return lines[index], true
		}
		return fmt.Sprintf("%d lines:\n%s", len(lines), fill.Log()), false
	})
}

func keywordAwaitLineFrom(t *testing.T, fill *textversionstest.Fill, from int, prefix string) int {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the keyword fill to log a %q line", prefix), func() (int, bool) {
		lines := fill.Lines(t, "")
		for index := from; index < len(lines); index++ {
			if strings.HasPrefix(lines[index], prefix) {
				return index, true
			}
		}
		return len(lines), false
	})
}

func keywordRecordCursorWrites(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table keyword_pause_cursor_writes (
			id bigint generated always as identity primary key,
			event_id bigint not null
		);
		create function keyword_pause_cursor_write() returns trigger language plpgsql as $$
		begin
			insert into keyword_pause_cursor_writes (event_id) values (new.event_id);
			return new;
		end
		$$;
		create trigger keyword_pause_cursor_write after insert or update on search_text_versions_fill
			for each row execute function keyword_pause_cursor_write();
	`); err != nil {
		t.Fatalf("record the writes of the keyword fill's cursor: %v", err)
	}
}

type keywordCursorWrite struct {
	id    int64
	event int64
}

func keywordCursorWritesAfter(t *testing.T, database *store.Store, after int64) []keywordCursorWrite {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(),
		`select id, event_id from keyword_pause_cursor_writes where id > $1 order by id`, after)
	if err != nil {
		t.Fatalf("read the writes of the keyword fill's cursor: %v", err)
	}
	writes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keywordCursorWrite, error) {
		var write keywordCursorWrite
		err := row.Scan(&write.id, &write.event)
		return write, err
	})
	if err != nil {
		t.Fatalf("read the writes of the keyword fill's cursor: %v", err)
	}
	return writes
}

func keywordCountLines(lines []string, prefix string) int {
	count := 0
	for _, line := range lines {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

func keywordAwaitCursor(t *testing.T, database *store.Store, id int64, wake func()) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the fill's cursor to reach event %d", id), func() (int64, bool) {
		cursor := textversionstest.Cursor(t, database)
		if cursor >= id {
			return cursor, true
		}
		wake()
		return cursor, false
	})
}

func seedKeywordBacklog(t *testing.T, database *store.Store, broker *events.Broker, n int) []textversionstest.Written {
	t.Helper()
	textversionstest.SeedProject(t, database)
	var seeded []textversionstest.Written
	for number := 1; len(seeded) < n; number++ {
		seeded = append(seeded, textversionstest.WriteIssue(t, database, broker, number)...)
	}
	return seeded
}

func keywordTableRows(t *testing.T, database *store.Store, upTo int64) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select concat_ws(' | ', kind, id, issue_key, project_key, event_id, event_seq, started_at, body_from,
		                 spec_artifact_id, spec_version, md5(body), search::text)
		  from search_text_versions
		 where event_id <= $1
		 order by kind, id, event_seq`, upTo)
	if err != nil {
		t.Fatalf("read the keyword table: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keyword table: %v", err)
	}
	return lines
}

type keywordAnswer struct {
	request string
	status  int
	body    string
}

func keywordRound(t *testing.T, server keywordServer, round int, wake func()) []keywordAnswer {
	t.Helper()
	var answers []keywordAnswer
	project := fmt.Sprintf("LOAD%d", round)
	answer := func(request string, response *httptest.ResponseRecorder, wrote bool) *httptest.ResponseRecorder {
		t.Helper()
		answers = append(answers, keywordAnswer{request: request, status: response.Code, body: keywordMasked(response.Body.String())})
		if wrote {
			wake()
			testserver.AwaitBackgroundWrites(t, server.served)
		}
		return response
	}
	h := server.handler
	answer("POST /api/v1/projects", apitest.DispatchRequest(t, h, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Load " + project}, "alice"), true)
	created := apitest.WantStatus(t, "create the round's issue", answer("POST /api/v1/issues", apitest.DispatchRequest(t, h, http.MethodPost,
		"/api/v1/issues", map[string]string{
			"project": project, "title": fmt.Sprintf("Rotate the signing keys of round %d", round),
			"spec": fmt.Sprintf("# Round %d\n\nThe verifiers read the old key until the audit.\n", round),
		}, "alice"), true), http.StatusCreated)
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	answer("GET /api/v1/issues/{key}", apitest.DispatchRequest(t, h, http.MethodGet, "/api/v1/issues/"+issue, nil, "alice"), false)

	comment := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the round's issue", answer("POST /api/v1/issues/{key}/comments",
		apitest.DispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": fmt.Sprintf("Round %d: the verifiers read the old key until Monday.", round)}, "alice"), true), http.StatusCreated))
	answer("PATCH /api/v1/comments/{id}", apitest.DispatchRequest(t, h, http.MethodPatch, "/api/v1/comments/"+comment.ID,
		map[string]any{"body": fmt.Sprintf("Round %d: the verifiers read the old key until Tuesday.", round)}, "alice"), true)
	answer("GET /api/v1/comments/{id}", apitest.DispatchRequest(t, h, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice"), false)

	ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "ask on the round's issue", answer("POST /api/v1/issues/{key}/asks",
		apitest.SessionRequest(t, h, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": fmt.Sprintf("Rotate round %d's keys now?", round),
			"options":  []map[string]string{{"label": "Rotate now"}, {"label": "Wait a week"}},
			"actor":    apitest.SessionActor(),
		}), true), http.StatusCreated))
	answer("POST /api/v1/asks/{id}/answer", apitest.DispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		map[string]any{"selected": []string{"Rotate now"}, "text": "Before the audit."}, "alice"), true)
	answer("GET /api/v1/asks/{id}", apitest.DispatchRequest(t, h, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, "alice"), false)

	answer("POST /api/v1/issues/{key}/messages", apitest.DispatchRequest(t, h, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
		map[string]any{"body": fmt.Sprintf("Can round %d wait for the freeze to end?", round)}, "alice"), true)
	answer("GET /api/v1/issues/{key}/messages", apitest.DispatchRequest(t, h, http.MethodGet, "/api/v1/issues/"+issue+"/messages", nil, "alice"), false)

	answer("GET /api/v1/issues/{backlog key}", apitest.DispatchRequest(t, h, http.MethodGet, fmt.Sprintf("/api/v1/issues/ACME-%d", round), nil, "alice"), false)
	answer("GET /api/v1/search", apitest.DispatchRequest(t, h, http.MethodGet, "/api/v1/search?q=Tuesday&project="+project, nil, "alice"), false)
	return answers
}

var (
	keywordUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	keywordTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	keywordTook = regexp.MustCompile(`("[a-z_]+_ms"):\d+`)
)

func keywordMasked(body string) string {
	masked := keywordTime.ReplaceAllString(keywordUUID.ReplaceAllString(body, "<uuid>"), "<time>")
	return keywordTook.ReplaceAllString(masked, "$1:<ms>")
}

func keywordFirstDifference(a, b string) int {
	at := 0
	for at < min(len(a), len(b)) && a[at] == b[at] {
		at++
	}
	return max(0, at-100)
}

func keywordWriteUnderLock(t *testing.T, server keywordServer, issue string, n int) {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, server.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": fmt.Sprintf("Note %d, written while the answers read waits.", n)}, "alice")
	}()
	if response := testwait.Receive(t, fmt.Sprintf("comment %d, written under the lock on message_deliveries, to answer", n), answered); response.Code != http.StatusCreated {
		t.Fatalf("write comment %d under the lock: status=%d body=%s", n, response.Code, response.Body.String())
	}
}

func keywordSettleUntilIndexed(t *testing.T, handler http.Handler, documents *clocktest.Fake, artifactID, blockID string) {
	t.Helper()
	apitest.AwaitSettledOn(t, fmt.Sprintf("ask block %q on %s to be indexed (the inbox's ask blocks)", blockID, artifactID), func() ([]string, bool) {
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
		}
		var listed []string
		for _, ask := range apitest.DecodeBody[[]model.Ask](t, inbox) {
			if ask.BlockID == nil {
				continue
			}
			listed = append(listed, *ask.BlockID)
			if *ask.BlockID == blockID {
				return listed, true
			}
		}
		return listed, false
	}, documents)
}

func keywordSettleDocument(t *testing.T, handler http.Handler, documents *clocktest.Fake, artifactID, marker string) {
	t.Helper()
	edited := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{
			"op":       "insert",
			"after":    "end",
			"markdown": ":::ask{#" + marker + " urgency=\"low\" multiple=\"false\"}\nMarker " + marker + "?\n:::\n",
		}},
	}, "alice")
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the document to trigger settlement: status=%d body=%s", edited.Code, edited.Body.String())
	}
	keywordSettleUntilIndexed(t, handler, documents, artifactID, marker)
	apitest.AwaitIndexedAskBlock(t, handler, artifactID, marker, "Marker "+marker+"?")
}
