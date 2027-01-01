//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFullReadCarriesACursorAtTheHorizon(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	id, createdAt := f.NewestEvent(t)

	full := f.List(t, apitest.AnswersSession, "")
	if len(full.Items) != 1 {
		t.Fatalf("the full read lists %d items, want the comment", len(full.Items))
	}
	position, err := sessionanswers.ParseCursor(full.Cursor)
	if err != nil {
		t.Fatalf("the full read's cursor %q does not parse: %v", full.Cursor, err)
	}
	if position.ID != id || !position.CreatedAt.Equal(createdAt) || !position.Unsettled.IsZero() {
		t.Fatalf("the full read's cursor is %+v, want event %d of %s with nothing unsettled", position, id, createdAt)
	}

	quiet := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	if len(quiet.Changed) != 0 || len(quiet.Removed) != 0 || quiet.Cursor != full.Cursor {
		t.Fatalf("the caught-up session's idle delta is %+v, want no changes and cursor %q", quiet, full.Cursor)
	}
}

func TestALegacyAnswersCursorAnswers409WithWholeListRecovery(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.PublishOutbox(t)
	id, createdAt := f.NewestEvent(t)
	legacy := fmt.Sprintf("%d.%d", id, createdAt.UnixMicro())

	for _, cursor := range []string{legacy, legacy + "." + fmt.Sprint(createdAt.UnixMicro()), "r1:" + legacy} {
		response := f.AnswersRead(t, apitest.AnswersSession, "?after="+url.QueryEscape(cursor))
		t.Run("legacy cursor "+cursor, func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusConflict, "ANSWERS_CURSOR_STALE")
		})
		if body := apitest.DecodeBody[core.ErrorBodyForTest](t, response); !strings.Contains(body.Error, "read the whole list again, with no after") {
			t.Errorf("the legacy cursor refusal %q gives no whole-list recovery instruction", body.Error)
		}
	}
}

func TestMalformedAnswersCursorsAnswer400(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	for _, cursor := range []string{
		"", "not-a-cursor", "41.x", "01.5", "41.5.0", "9223372036854775808.5",
		"r1:", "r1:41", "r1:41.x", "r1:01.5", "r1:41.5.0", "r1:41.5.6.7", "r1:r1:41.5", "r3:41.5",
		"r1:9223372036854775808.5", "r1:41.9223372036854775808", "r1:41.5.9223372036854775808",
	} {
		response := f.AnswersRead(t, apitest.AnswersSession, "?after="+url.QueryEscape(cursor))
		t.Run("cursor "+cursor, func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_QUERY")
		})
	}
}

// A request with no after answers as it did before cursors: a host's read, which names since,
// max_chars and command_outcomes, carries no cursor, and a read that names none of them the same
// items and total with a cursor beside them.
func TestAReadWithNoAfterAnswersAsBefore(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.Comment(t, map[string]any{"body": "And a vacuum."}, "alice")
	f.PublishOutbox(t)

	since := time.Now().Add(-conversations.SessionAnswersWindowForTest).UTC().Format(time.RFC3339)
	host := f.AnswersRead(t, apitest.AnswersSession, "?since="+url.QueryEscape(since)+"&max_chars=100000&command_outcomes=true")
	if host.Code != http.StatusOK {
		t.Fatalf("a host's read: status=%d body=%s", host.Code, host.Body.String())
	}
	plain := f.AnswersRead(t, apitest.AnswersSession, "")
	hostAnswer := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, host)
	plainAnswer := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, plain)
	if hostAnswer.Total != 2 || plainAnswer.Total != 2 || !reflect.DeepEqual(hostAnswer.Items, plainAnswer.Items) {
		t.Fatalf("the host's read lists %+v (total %d), the plain read %+v (total %d), want the two comments in each",
			hostAnswer.Items, hostAnswer.Total, plainAnswer.Items, plainAnswer.Total)
	}
	if hostAnswer.Cursor != "" || plainAnswer.Cursor == "" {
		t.Fatalf("the host's read carries cursor %q and the plain read %q, want none on the host's read and one on the plain read",
			hostAnswer.Cursor, plainAnswer.Cursor)
	}
}

// A read after a cursor answers what a person wrote since it: an answer to the session's ask, then
// an edit of a comment the full read listed, each named changed at its new words as a full read
// renders it, then nothing once nothing more was written.
func TestAnAfterReadAnswersWhatAPersonWroteSinceTheCursor(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	older := f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	full := f.List(t, apitest.AnswersSession, "")
	if full.Cursor == "" || len(full.Items) != 1 {
		t.Fatalf("the full read lists %+v with cursor %q, want the comment and a cursor", full.Items, full.Cursor)
	}

	requireOnly := func(changes displaymodel.SessionAnswersChanges, kind, id string) {
		t.Helper()
		var listed *displaymodel.SessionAnswerWithTrees
		for _, item := range f.List(t, apitest.AnswersSession, "").Items {
			if item.Kind == kind && item.ID == id {
				listed = &item
			}
		}
		if listed == nil {
			t.Fatalf("the full read does not list %s %s", kind, id)
		}
		if len(changes.Changed) != 1 || !reflect.DeepEqual(changes.Changed[0], *listed) || len(changes.Removed) != 0 {
			t.Fatalf("the after read names %+v changed and %+v removed, want only %s %s as the full read lists it, %+v",
				changes.Changed, changes.Removed, kind, id, *listed)
		}
		if changes.SessionID != apitest.AnswersSession || changes.Cursor == "" {
			t.Fatalf("the after read answers session %q and cursor %q", changes.SessionID, changes.Cursor)
		}
	}

	f.Answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil)
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	answered := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	requireOnly(answered, model.SessionAnswerKindAnswer, askID)

	if edited := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/comments/"+older, map[string]any{"body": "The queue needs two indexes."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment %s: status=%d body=%s", older, edited.Code, edited.Body.String())
	}
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	edits := f.ChangesAfter(t, apitest.AnswersSession, answered.Cursor)
	requireOnly(edits, model.SessionAnswerKindComment, older)
	if edits.Changed[0].Text != "The queue needs two indexes." {
		t.Fatalf("the edited comment reads %q", edits.Changed[0].Text)
	}

	quiet := f.ChangesAfter(t, apitest.AnswersSession, edits.Cursor)
	if len(quiet.Changed) != 0 || len(quiet.Removed) != 0 {
		t.Fatalf("a read with nothing new answers %+v, want nothing", quiet)
	}
}

func TestWithdrawAnswerIsMarkedAfterTheSessionCursorAndAtACut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Withdraw an answer after a cursor", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answer := f.Answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil).Answer
	f.PublishOutboxItself(t)
	rig.Settle(t)
	before := apitest.DatabaseCut(t, f.Database)
	full := f.List(t, apitest.AnswersSession, "")
	if full.Cursor == "" || len(full.Items) != 1 || full.Items[0].WithdrawnAt != nil {
		t.Fatalf("the full read before withdrawal returned %+v, want one answer and a cursor", full)
	}

	response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "open", "expected_answer_at": answer.At,
	}, "alice")
	apitest.RequireTaken(t, "withdraw the answer", response, http.StatusOK)
	f.PublishOutboxItself(t)
	rig.Settle(t)
	after := apitest.DatabaseCut(t, f.Database)

	changes := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	if len(changes.Changed) != 1 || len(changes.Removed) != 0 || changes.Changed[0].ID != askID || changes.Changed[0].WithdrawnAt == nil {
		t.Fatalf("the after read returned %+v, want the same answer marked withdrawn", changes)
	}

	for _, entry := range []struct {
		cut  string
		want bool
	}{{before.String(), false}, {after.String(), true}} {
		path := testserver.WithAsOfValue(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers", entry.cut)
		read := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice")
		apitest.RequireTaken(t, "read the answer at "+entry.cut, read, http.StatusOK)
		got := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, read).Items
		if len(got) != 1 || got[0].ID != askID || (got[0].WithdrawnAt != nil) != entry.want {
			t.Errorf("the answer at %s reads %+v, want the original answer with withdrawn_at present = %t", entry.cut, got, entry.want)
		}
	}
}

func TestWithdrawAnswerStaysInTheSessionLedgerWhenTheAskIsResolved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Resolve a reopened ask", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answer := f.Answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil).Answer
	f.PublishOutboxItself(t)
	rig.Settle(t)
	full := f.List(t, apitest.AnswersSession, "")
	path := "/api/v2/asks/" + askID + "/state"
	withdraw := apitest.DispatchRequest(t, f.Handler, http.MethodPut, path, map[string]any{
		"state": "open", "expected_answer_at": answer.At,
	}, "alice")
	apitest.RequireTaken(t, "withdraw the answer", withdraw, http.StatusOK)
	resolve := apitest.DispatchRequest(t, f.Handler, http.MethodPut, path, map[string]any{
		"state": "resolved", "reason": "The queue no longer needs a database.",
	}, "alice")
	apitest.RequireTaken(t, "resolve the reopened ask", resolve, http.StatusOK)
	f.PublishOutboxItself(t)
	rig.Settle(t)

	check := func(read string, items []displaymodel.SessionAnswerWithTrees) {
		t.Helper()
		if len(items) != 1 || items[0].ID != askID || !items[0].At.Equal(answer.At) || items[0].WithdrawnAt == nil {
			t.Errorf("%s returned %+v, want the answer at %s marked withdrawn", read, items, answer.At)
		}
	}
	check("the full read", f.List(t, apitest.AnswersSession, "").Items)
	changes := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	check("the after read", changes.Changed)
	if len(changes.Removed) != 0 {
		t.Errorf("the after read removes %+v, want the answer kept", changes.Removed)
	}
	cut := apitest.DatabaseCut(t, f.Database)
	target := testserver.WithAsOf(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers", cut)
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
	apitest.RequireTaken(t, "read the ledger at the cut after resolution", response, http.StatusOK)
	check("the cut", apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response).Items)
}

func TestWithdrawAnswerStillAppearsInTheSessionDeltaAfterTheAskIsRestored(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answer := f.Answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil).Answer
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	full := f.List(t, apitest.AnswersSession, "")

	response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "open", "expected_answer_at": answer.At,
	}, "alice")
	apitest.RequireTaken(t, "withdraw the answer", response, http.StatusOK)
	apitest.CloseIssue(t, f.Handler, f.Issue)
	apitest.ChangeIssue(t, f.Handler, f.Issue, map[string]string{"status": "todo"}, "alice")
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)

	got := f.Only(t, apitest.AnswersSession)
	changes := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
	if got.WithdrawnAt == nil || len(changes.Removed) != 0 || !reflect.DeepEqual(changes.Changed, []displaymodel.SessionAnswerWithTrees{got}) {
		t.Fatalf("the restored ask's after read returned %+v, want the withdrawn answer %+v", changes, got)
	}
}

func TestWithdrawAnswerLeavesAnUnfollowedAskUnfollowedAtACut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "Unfollow before an answer withdrawal", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	askID := f.Ask(t, apitest.AnswersSession, "Which database backs the queue?")
	answer := f.Answer(t, askID, []string{"Postgres"}, "Postgres 18.", nil).Answer
	f.Follow(t, http.MethodDelete, askID, apitest.AnswersSession)
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
		"state": "open", "expected_answer_at": answer.At,
	}, "alice")
	apitest.RequireTaken(t, "withdraw the answer after unfollowing", response, http.StatusOK)
	rig.Settle(t)

	path := "/api/v1/asks/" + askID
	for _, target := range []string{path, testserver.WithAsOf(t, path, apitest.DatabaseCut(t, f.Database))} {
		read := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, target, read, http.StatusOK)
		got := apitest.DecodeBody[struct {
			Ask       model.Ask           `json:"ask"`
			Followers []model.AskFollower `json:"followers"`
		}](t, read)
		if got.Ask.ID != askID || got.Ask.State != "open" || len(got.Followers) != 0 {
			t.Errorf("%s returned ask %s in state %s with followers %+v, want the reopened ask with no followers",
				target, got.Ask.ID, got.Ask.State, got.Followers)
		}
	}
}

func TestAnAfterReadAnswersItemsWhoseEventsCommitLateOnceInListOrder(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	f := newAnswersFixtureOn(t, fake)
	commentOn := func(issue string) model.SessionAnswerRef {
		f.Issue = issue
		f.Route(t, "session:"+apitest.AnswersSession)
		return model.SessionAnswerRef{Kind: "comment", ID: f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")}
	}
	first := f.Issue
	second := apitest.CreateInteractionIssue(t, f.Handler, "TWO", "The other issue", "The issue's spec.").Key
	late, early := commentOn(first), commentOn(second)
	facts.ExecItems(t, f.Database.Pool, `
		update comments set created_at = case when id::text = $1 then $3::timestamptz - interval '1 minute' else $3::timestamptz end
		where id::text in ($1, $2)
	`, late.ID, early.ID, fake.Now().Add(-time.Minute))
	f.PublishOutbox(t)
	f.CatchUpAnswers(t)
	cursor := f.List(t, apitest.AnswersSession, "").Cursor

	ctx := t.Context()
	edited := func(tx pgx.Tx, issue string, comment model.SessionAnswerRef) int64 {
		t.Helper()
		event, err := f.Deps.Events.Append(ctx, tx, model.Event{
			IssueKey: new(issue), Type: "comment.edited", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{
				ID: comment.ID, IssueKey: new(issue), Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
			}},
		})
		if err != nil {
			t.Fatalf("append the edit of comment %s: %v", comment.ID, err)
		}
		return event.ID
	}
	open, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lower id's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	low := edited(open, first, late)
	committed, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the higher id's transaction: %v", err)
	}
	defer func() { _ = committed.Rollback(context.Background()) }()
	high := edited(committed, second, early)
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the higher id: %v", err)
	}
	if high <= low {
		t.Fatalf("event ids %d (open) and %d (committed) are not out of commit order, so this test proves nothing", low, high)
	}

	full := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, apitest.CutHorizonRead(t, fake, f.Handler,
		"/api/v1/agents/"+apitest.AnswersSession+"/answers", fmt.Sprintf("the full read while event %d is open", low)))
	if full.Cursor != "" {
		t.Fatalf("the full read while event %d is open carries cursor %q, want none: its list can hold what committed behind that event", low, full.Cursor)
	}

	changed := func(read displaymodel.SessionAnswersChanges) []model.SessionAnswerRef {
		t.Helper()
		if len(read.Removed) != 0 {
			t.Fatalf("the after read removed %+v, want nothing removed", read.Removed)
		}
		var refs []model.SessionAnswerRef
		for _, item := range read.Changed {
			refs = append(refs, model.SessionAnswerRef{Kind: item.Kind, ID: item.ID})
		}
		return refs
	}
	held := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, apitest.CutHorizonRead(t, fake, f.Handler,
		"/api/v1/agents/"+apitest.AnswersSession+"/answers?after="+url.QueryEscape(cursor), fmt.Sprintf("the after read while event %d is open", low)))
	if got := changed(held); len(got) != 0 {
		t.Fatalf("the after read while event %d is open answered %+v, want nothing, including the comment of committed event %d", low, got, high)
	}
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the lower id: %v", err)
	}
	next := f.ChangesAfter(t, apitest.AnswersSession, held.Cursor)
	if got, want := changed(next), []model.SessionAnswerRef{early, late}; !slices.Equal(got, want) {
		t.Fatalf("the after read once event %d has committed answered %+v, want %+v in newest-first list order", low, got, want)
	}
	if got := changed(f.ChangesAfter(t, apitest.AnswersSession, next.Cursor)); len(got) != 0 {
		t.Fatalf("the after read from the next cursor answered %+v again, want nothing", got)
	}
	if full.Total != 2 {
		t.Fatalf("the full read while event %d was open lists %d items, want both comments", low, full.Total)
	}
	full = f.List(t, apitest.AnswersSession, "")
	if full.Cursor == "" || full.Total != 2 {
		t.Fatalf("the full read once event %d has committed lists %d items with cursor %q, want both comments and a cursor", low, full.Total, full.Cursor)
	}
	if got := changed(f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)); len(got) != 0 {
		t.Fatalf("the after read from the cursor of a full read once event %d has committed answered %+v, want nothing", low, got)
	}
}

func TestAProjectGainedWhileAnAnswersReadWaitsForItsHorizonIsNotMissed(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"full", "after", "full of a hidden session"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			f := newAnswersFixtureOn(t, fake)
			token := ""
			if kind == "full of a hidden session" {
				token = placeSessionInANSAndMintBobsToken(t, f)
			}
			comment := commentOfAPrivateProject(t, f)
			before := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, answersReadBy(t, f, "bob@example.com", ""))
			if before.Cursor == "" || before.Total != 0 {
				t.Fatalf("bob's read before he is named lists %d items with cursor %q, want none and a cursor", before.Total, before.Cursor)
			}
			target := "/api/v1/agents/" + apitest.AnswersSession + "/answers"
			if kind == "after" {
				target += "?after=" + url.QueryEscape(before.Cursor)
			}

			release := apitest.HoldEventWrite(t, f.Database)
			testserver.SeedMember(t, f.Database, f.Deps, "carol@example.com", "full", "ANS")
			fake.Advance(time.Millisecond)
			due := fake.Now().Add(core.ReferencesSinceWaitForTest)
			answered := apitest.StartResultRequest(f.Handler, bobsRead(t, target, token).WithContext(testwait.Context(t)))
			fake.AwaitArmedAt(t, "bob's read to wait for the event log's horizon", due)
			testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "ANS")
			release()
			response := answerBefore(t, fake, due, answered)
			if kind == "after" {
				// The horizon that the read waited for can stand below the event that names bob, and its
				// cursor then does too, so the next read is the one that is refused.
				if response.Code == http.StatusOK {
					cursor := requireAnswersChanged(t, "the after read that bob was named during", response)
					response = answersReadBy(t, f, "bob@example.com", "?after="+url.QueryEscape(cursor))
				}
				apitest.RequireRefused(t, response, http.StatusConflict, "ANSWERS_CURSOR_STALE")
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("the full read that bob was named during: status=%d body=%s", response.Code, response.Body.String())
			}
			full := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
			if token != "" {
				if full.Cursor != "" || len(full.Items) != 0 {
					t.Fatalf("the full read of the session that was hidden from bob's token at its admission lists %+v with cursor %q, want no item and no cursor", full.Items, full.Cursor)
				}
				again := httptest.NewRecorder()
				f.Handler.ServeHTTP(again, bobsRead(t, target, token))
				full = apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, apitest.WantStatus(t, "the token's next full read", again, http.StatusOK))
			}
			if full.Cursor == "" || len(full.Items) != 1 || full.Items[0].ID != comment {
				t.Fatalf("the full read that bob was named during lists %+v with cursor %q, want comment %s and a cursor", full.Items, full.Cursor, comment)
			}
		})
	}
}

// An after read that leaves out what a project holds, though the project was public at the read's
// horizon, answers the cursor it was given: a cursor at the horizon would pass over what it left out,
// since a later read takes a project that was public at its cursor for one its reader saw there. The
// project is made private above a horizon that an open event write holds back, or bob's token, which
// the session was hidden from at the read's admission, gains the project while the read waits.
func TestAnAfterReadThatLeavesOutAProjectPublicAtItsHorizonKeepsItsCursor(t *testing.T) {
	t.Parallel()
	for _, gainedMeanwhile := range []bool{false, true} {
		name := "the project is made private above the horizon"
		if gainedMeanwhile {
			name = "the hidden session's project is gained during the read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			f := newAnswersFixtureOn(t, fake)
			token := ""
			if gainedMeanwhile {
				token = placeSessionInANSAndMintBobsToken(t, f)
			}
			target := "/api/v1/agents/" + apitest.AnswersSession + "/answers"
			read := func(query string) *httptest.ResponseRecorder {
				t.Helper()
				response := httptest.NewRecorder()
				f.Handler.ServeHTTP(response, bobsRead(t, target+query, token))
				return response
			}
			cursor, comment := commentAfterBobsCursor(t, f, read)
			if passed := f.List(t, apitest.AnswersSession, "").Cursor; passed == "" || passed == cursor {
				t.Fatalf("alice's read after the comment carries cursor %q, want one past bob's %q", passed, cursor)
			}

			if gainedMeanwhile {
				makeAnswersProjectPrivate(t, f)
			}
			release := apitest.HoldEventWrite(t, f.Database)
			if gainedMeanwhile {
				testserver.SeedMember(t, f.Database, f.Deps, "carol@example.com", "full", "ANS")
			} else {
				makeAnswersProjectPrivate(t, f)
			}
			fake.Advance(time.Millisecond)
			due := fake.Now().Add(core.ReferencesSinceWaitForTest)
			after := "?after=" + url.QueryEscape(cursor)
			answered := apitest.StartResultRequest(f.Handler, bobsRead(t, target+after, token).WithContext(testwait.Context(t)))
			fake.AwaitArmedAt(t, "bob's after read to wait for the event log's horizon", due)
			var response *httptest.ResponseRecorder
			if gainedMeanwhile {
				testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "ANS")
				release()
				response = answerBefore(t, fake, due, answered)
			} else {
				fake.Set(due)
				response = testwait.Receive(t, "bob's after read, once its wait for the horizon ended", answered)
				release()
				testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "ANS")
			}
			if kept := requireAnswersChanged(t, "bob's after read that leaves the project out", response); kept != cursor {
				t.Fatalf("bob's after read that leaves the project out answers cursor %q, want %q, the one it was given", kept, cursor)
			}
			requireAnswersChanged(t, "bob's next after read", read(after), comment)
		})
	}
}

func bobsRead(t *testing.T, target, token string) *http.Request {
	t.Helper()
	if token == "" {
		return apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob@example.com")
	}
	return apitest.BrokerRequest(t, http.MethodGet, target, nil, "Bearer "+token, "")
}

// placeSessionInANSAndMintBobsToken is called while ANS is public. A personal token reads a private
// project only where its list names it, and a mint lists only what its maker sees.
func placeSessionInANSAndMintBobsToken(t *testing.T, f *testserver.AnswersFixture) string {
	t.Helper()
	testserver.SeedMember(t, f.Database, f.Deps, "bob@example.com", "full", "")
	apitest.SeedExec(t, f.Database, "place the session in ANS",
		`insert into session_projects (session_id, project_key) values ($1, 'ANS')`, apitest.AnswersSession)
	minted := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "answers-reader", "projects": []string{"ANS"}}, "bob@example.com")
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint bob a token that lists ANS", minted, http.StatusCreated)).Token
}

// answerBefore moves the clock through the timers armed before due, where the read's wait for the
// horizon ends, so an answer means that the horizon was proven.
func answerBefore(t *testing.T, fake *clocktest.Fake, due time.Time, answered <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Until(t, "bob's read to answer once the held event write ended", func() (time.Time, bool) {
		select {
		case response = <-answered:
			return fake.Now(), true
		default:
		}
		fake.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			next := due
			for _, at := range armed {
				if at.After(now) && at.Before(next) {
					next = at
				}
			}
			return next, next.Before(due)
		})
		return fake.Now(), false
	})
	return response
}

// A cursor names its event by id and by created_at. Once the log was reset - its events above an
// earlier point deleted and its sequence set back, as packages/dispatch/e2e/reset.ts resets it -
// a cursor above the log's newest event answers 409 ANSWERS_CURSOR_STALE, and so does the cursor
// once the log grows past it again, its id now naming another event, written later.
func TestACursorTheLogNoLongerHoldsAnswers409(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+apitest.AnswersSession)
	first := f.Comment(t, map[string]any{"body": "The queue needs an index."}, "alice")
	f.Comment(t, map[string]any{"body": "And a vacuum."}, "alice")
	f.PublishOutbox(t)
	full := f.List(t, apitest.AnswersSession, "")
	cursor, err := sessionanswers.ParseCursor(full.Cursor)
	if err != nil {
		t.Fatalf("the full read's cursor %q does not parse: %v", full.Cursor, err)
	}

	var floor int64
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload->>'id' = $1
	`, first).Scan(&floor); err != nil {
		t.Fatalf("read the first comment's event: %v", err)
	}
	if _, err := f.Database.Pool.Exec(context.Background(), `
		with gone as (delete from events where id >= $1)
		select setval(pg_get_serial_sequence('events', 'id'), $1 - 1)
	`, floor); err != nil {
		t.Fatalf("reset the log below event %d: %v", floor, err)
	}
	apitest.RequireRefused(t, f.AnswersRead(t, apitest.AnswersSession, "?after="+url.QueryEscape(full.Cursor)), http.StatusConflict, "ANSWERS_CURSOR_STALE")

	for written := 0; ; written++ {
		if id, _ := f.NewestEvent(t); id >= cursor.ID {
			break
		}
		if written > 50 {
			t.Fatalf("the log holds no event at %d after %d comments", cursor.ID, written)
		}
		f.Comment(t, map[string]any{"body": "Written after the reset."}, "alice")
	}
	apitest.RequireRefused(t, f.AnswersRead(t, apitest.AnswersSession, "?after="+url.QueryEscape(full.Cursor)), http.StatusConflict, "ANSWERS_CURSOR_STALE")
}

// after reads what changed since a full read, so it names neither the start of a window nor a
// cap on one: after beside max_chars or since is 400 INVALID_QUERY, and so is an after no read
// answered or one named twice.
func TestAfterWithMaxCharsIs400(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	full := f.List(t, apitest.AnswersSession, "")
	after := "after=" + url.QueryEscape(full.Cursor)
	since := "since=" + url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	for _, query := range []string{
		"?" + after + "&max_chars=1000",
		"?" + after + "&" + since,
		"?after=not-a-cursor",
		"?after=",
		"?" + after + "&" + after,
	} {
		response := f.AnswersRead(t, apitest.AnswersSession, query)
		t.Run("a read with "+query, func(t *testing.T) {
			apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_QUERY")
		})
	}
}

// At a cut nothing changes after any point, so an after read at a cut answers no change and the
// cursor it was given, whatever was written since that cursor.
func TestAnAfterReadAtACutAnswersNoChange(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ANS", "After at a cut", "The issue's spec.")
	f := &testserver.AnswersFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps, Served: rig.Served, Issue: issue.Key}
	f.Route(t, "session:"+apitest.AnswersSession)
	f.Comment(t, map[string]any{"body": "Before the cursor."}, "alice")
	f.PublishOutboxItself(t)
	full := f.List(t, apitest.AnswersSession, "")
	if full.Cursor == "" {
		t.Fatal("the full read of the present carries no cursor")
	}
	f.Comment(t, map[string]any{"body": "After the cursor."}, "alice")
	f.PublishOutboxItself(t)
	rig.Settle(t)
	cut := apitest.DatabaseCut(t, f.Database)

	target := testserver.WithAsOf(t, "/api/v1/agents/"+apitest.AnswersSession+"/answers?after="+url.QueryEscape(full.Cursor), cut)
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("an after read at a cut: status=%d body=%s", response.Code, response.Body.String())
	}
	changes := apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response)
	if changes.Cursor != full.Cursor || changes.Changed == nil || len(changes.Changed) != 0 || changes.Removed == nil || len(changes.Removed) != 0 {
		t.Fatalf("an after read at a cut answers %s, want no change and the cursor %q", response.Body.String(), full.Cursor)
	}
}

func outcomeAfterFollowUp(t *testing.T, followUp, outcome string) {
	t.Helper()
	f := testserver.NewCommandReplyFixture(t, 1)
	read := func(query string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/s1/answers?command_outcomes=true"+query, nil, "alice")
	}
	deferred := f.Send("/cost", "steer", true)
	f.Body(deferred.ID, apitest.WaitingForCost, "", false, http.StatusCreated)
	response := read("")
	if response.Code != http.StatusOK {
		t.Fatalf("full read: status=%d body=%s", response.Code, response.Body.String())
	}
	full := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response)
	apitest.RequireCommandAnswer(t, full.Items, deferred, "not_known")
	if full.Cursor == "" {
		t.Fatalf("the full read carries no cursor: %s", response.Body.String())
	}

	f.Body(deferred.ID, followUp, outcome, true, http.StatusCreated)
	apitest.RequireCommandAnswer(t, f.Answers(), deferred, "ran")

	response = read("&after=" + url.QueryEscape(full.Cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("after read: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.RequireCommandAnswer(t, apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response).Changed, deferred, "ran")
}

// A follow-up that records a command's outcome is named on the read after the cursor.
func TestAnAfterReadCarriesTheOutcomeAFollowUpRecords(t *testing.T) {
	t.Parallel()
	outcomeAfterFollowUp(t, "123 tokens; 0 errors.", "ran")
}

// A follow-up whose body the legacy classifier reads as ran is named on the read after the cursor.
func TestAnAfterReadCarriesTheOutcomeALegacyFollowUpShows(t *testing.T) {
	t.Parallel()
	outcomeAfterFollowUp(t, "/cost ran in this session and printed nothing.", "")
}

func itemOf(t *testing.T, items []displaymodel.SessionAnswerWithTrees, kind, id string) displaymodel.SessionAnswerWithTrees {
	t.Helper()
	for _, item := range items {
		if item.Kind == kind && item.ID == id {
			return item
		}
	}
	t.Fatalf("no %s %s in %+v", kind, id, items)
	return displaymodel.SessionAnswerWithTrees{}
}

// B reads by the issue's route the answer to A's ask, as answered_an_ask, and a person's reply in
// the ask's thread, as commented_on_an_issue. B then comments in the thread, which makes B a
// follower of the ask (asks.FollowAuthor) and writes no ask.follower_added: the full read then
// renders the answer as answered_your_ask and the reply as replied_on_your_ask (the control), and
// the read after the earlier cursor must name both so, through B's comment's ask and its thread.
func TestAnAfterReadCarriesTheAskACommentInItsThreadMadeTheSessionsOwn(t *testing.T) {
	t.Parallel()
	f := testserver.NewAnswersFixture(t)
	f.Route(t, "session:"+askSessionB)
	askID := f.Ask(t, askSessionA, "Which database backs the queue?")
	f.Answer(t, askID, []string{"Postgres"}, "Postgres, for the pool.", nil)
	reply := f.Comment(t, map[string]any{"body": "And the pool holds 40.", "ask_id": askID}, "alice")
	f.PublishOutbox(t)
	full := f.List(t, askSessionB, "")
	if got := itemOf(t, full.Items, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredAnAsk {
		t.Fatalf("before its comment B reads the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredAnAsk)
	}
	if got := itemOf(t, full.Items, model.SessionAnswerKindComment, reply); got.Relation == model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("before its comment B reads the person's reply as %s, an owner's relation", got.Relation)
	}
	if full.Cursor == "" {
		t.Fatal("the full read carries no cursor")
	}

	f.Comment(t, map[string]any{"body": "I will take the pool size.", "ask_id": askID}, askSessionB)
	f.PublishOutbox(t)
	now := f.List(t, askSessionB, "").Items
	if got := itemOf(t, now, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredYourAsk {
		t.Fatalf("after its comment the full read renders the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredYourAsk)
	}
	if got := itemOf(t, now, model.SessionAnswerKindComment, reply); got.Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("after its comment the full read renders the person's reply as %s, want %s", got.Relation, model.SessionAnswerRelationRepliedOnYourAsk)
	}

	changes := f.ChangesAfter(t, askSessionB, full.Cursor)
	if got := itemOf(t, changes.Changed, model.SessionAnswerKindAnswer, askID); got.Relation != model.SessionAnswerRelationAnsweredYourAsk {
		t.Fatalf("the after read names the answer as %s, want %s", got.Relation, model.SessionAnswerRelationAnsweredYourAsk)
	}
	if got := itemOf(t, changes.Changed, model.SessionAnswerKindComment, reply); got.Relation != model.SessionAnswerRelationRepliedOnYourAsk {
		t.Fatalf("the after read names the person's reply as %s, want %s", got.Relation, model.SessionAnswerRelationRepliedOnYourAsk)
	}
}

// An after read renders the session's list of the 7 days before it, whatever start the full read
// that took its cursor named, so that read's cursor holds at an earlier published event the
// catch-up pass has not passed even where the event falls before the read's own start
// (sessionanswers.PositionAt's floor): once the pass writes the event's row, the next after read
// names the comment, with and without a catch-up cursor.
func TestAnAfterReadNamesACatchUpRowBeforeItsFullReadsStart(t *testing.T) {
	t.Parallel()
	for _, hasCursor := range []bool{false, true} {
		t.Run(fmt.Sprintf("catch-up-cursor=%t", hasCursor), func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			f.Route(t, "session:"+apitest.AnswersSession)
			comment := f.Comment(t, map[string]any{"body": "The shard moved."}, "alice")
			f.PublishOutbox(t)
			id := apitest.CommentEventID(t, f.Database, comment)
			apitest.Unmark(t, f.Database, id)
			earlier := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
			apitest.SeedExec(t, f.Database, "date the comment's event two hours back",
				`update events set created_at = $2 where id = $1`, id, earlier)
			apitest.SeedExec(t, f.Database, "date the event's publication two hours back",
				`update event_delivery_state set published_at = $2 where id = $1`, id, earlier)
			apitest.SeedExec(t, f.Database, "date the comment two hours back",
				`update comments set created_at = $2 where id = $1::uuid`, comment, earlier)
			apitest.SeedExec(t, f.Database, "clear the catch-up cursor", `delete from event_recipients_catch_up`)
			if hasCursor {
				apitest.SeedExec(t, f.Database, "hold the catch-up cursor before the event",
					`insert into event_recipients_catch_up (published_at, event_id) values ($1, 0)`, earlier.Add(-time.Second))
			}

			full := f.List(t, apitest.AnswersSession, "?since="+url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)))
			if len(full.Items) != 0 {
				t.Fatalf("the full read from an hour back lists %d items, want none before its start", len(full.Items))
			}
			f.CatchUpAnswers(t)

			change := f.ChangesAfter(t, apitest.AnswersSession, full.Cursor)
			if len(change.Changed) != 1 || change.Changed[0].ID != comment {
				t.Fatalf("the after read names %+v changed, want the comment %s whose row the catch-up pass wrote", change.Changed, comment)
			}
		})
	}
}
