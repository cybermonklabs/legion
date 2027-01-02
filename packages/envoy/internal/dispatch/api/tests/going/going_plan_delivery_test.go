//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

type sentMessage struct {
	w       testserver.CommandWitness
	path    string
	message string
}

func sendOnApproval(t *testing.T, w testserver.CommandWitness, words, route string, body map[string]any) sentMessage {
	t.Helper()
	path, client := w.Propose(t, words, apitest.CommandCall(t, http.MethodPost, route, body))
	plan := w.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Undoable || plan.Rows[0].Leaves != goingapi.LeavesSent || len(plan.Rows[0].Delivered) != 0 {
		t.Fatalf("the plan holds %+v, want one row with no Undo that says an Undo leaves it %s and nothing delivered yet", plan.Rows, goingapi.LeavesSent)
	}
	apitest.RequireCommandStatus(t, "approve the message", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Kind != "made" {
		t.Fatalf("the message kept %+v (%v), want one landing that names what it made", landings, err)
	}
	return sentMessage{w: w, path: path, message: landings[0].Effect.Item}
}

func (m sentMessage) attempts(t *testing.T, states ...string) {
	t.Helper()
	apitest.SeedExec(t, m.w.Db, "take away the message's attempts", `delete from comment_deliveries where comment_id = $1::uuid`, m.message)
	for i, state := range states {
		apitest.SeedExec(t, m.w.Db, "attempt "+state, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select c.id, to_session.target, $2, 'aside', substring(to_session.target from '^session:(.*)$'), $3
			from comments c, lateral (select coalesce('session:' || c.direct_session_id,
				(select t.target from comment_mentions t where t.comment_id = c.id order by t.target limit 1), 'session:legion-ferry-1') as target) to_session
			where c.id = $1::uuid`, m.message, i+1, state)
	}
}

func (m sentMessage) delivered(t *testing.T) string {
	t.Helper()
	row := m.w.ReadPlan(t, m.path).Rows[0]
	if row.State != "done" {
		t.Fatalf("the message's row is %s, want done", row.State)
	}
	return deliveredText(row.Delivered)
}

func deliveredText(delivered []goingplan.Delivered) string {
	var said []string
	for _, one := range delivered {
		said = append(said, fmt.Sprintf("%s %d", one.Outcome, one.Count))
	}
	return strings.Join(said, ", ")
}

func TestAMessageRowsResultSaysWhatBecameOfItsDeliveryByEveryAttemptOfIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route string
		body        map[string]any
	}{
		{"a message on an issue to a session", "/api/v2/issues/{issue}/messages", map[string]any{"body": "Keep the winter times.", "target": "session:legion-ferry-1", "delivery": "aside"}},
		{"a message to a session on no issue", "/api/v2/agents/legion-ferry-1/messages", map[string]any{"body": "Keep the winter times.", "delivery": "aside"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
			m := sendOnApproval(t, w, "Tell the ferry session to keep the winter times", strings.ReplaceAll(tc.route, "{issue}", issue), tc.body)
			for _, attempts := range []struct {
				states []string
				want   string
			}{
				{nil, "unknown 1"},
				{[]string{"pending"}, "pending 1"},
				{[]string{"sent"}, "sent 1"},
				{[]string{"queued"}, "queued 1"},
				{[]string{"failed"}, "failed 1"},
				{[]string{"sent", "failed"}, "sent 1"},
				{[]string{"failed", "sent"}, "sent 1"},
				{[]string{"queued", "failed"}, "queued 1"},
				{[]string{"failed", "pending"}, "pending 1"},
				{[]string{"failed", "failed"}, "failed 1"},
			} {
				m.attempts(t, attempts.states...)
				if got := m.delivered(t); got != attempts.want {
					t.Errorf("with the attempts %v the row says delivered %q, want %q", attempts.states, got, attempts.want)
				}
			}
			m.attempts(t, "failed", "queued")
			undo := w.Undo(t, m.path, http.StatusOK)
			if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) == 0 || undo.Lines[0].Fields[0].OK || undo.Lines[0].Fields[0].Message != apiMoveGoing.GoingSentNotUndoneWordsForTest {
				t.Fatalf("Undo answered %+v, want the message kept as sent", undo)
			}
			if got := m.delivered(t); got != "queued 1" {
				t.Errorf("after Undo the row says delivered %q, want %q as before", got, "queued 1")
			}
		})
	}
}

func TestAMessageRowTheServerRefusesSaysSoWithItsReasonStoresNothingAndTheOtherRowStands(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	thread := "/api/v2/issues/" + issue + "/messages"
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, thread, map[string]any{"body": "The winter times start on Monday."}, "")
	apitest.RequireCommandStatus(t, "post the message the reply answers", posted, http.StatusCreated)
	answered := apitest.DecodeBody[struct{ ID string }](t, posted).ID
	const replied, told = "Keep the winter times until March.", "Keep the summer times on the board."
	reply := map[string]any{"body": replied, "in_reply_to": answered}
	path, _ := w.Propose(t, "Answer the winter times on the issue and tell the ferry session about the board",
		apitest.CommandCall(t, http.MethodPost, thread, reply),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/agents/legion-ferry-1/messages", map[string]any{"body": told, "delivery": "aside"}))
	apitest.RequireCommandStatus(t, "approve both messages", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	apitest.DeleteIssueMessage(t, w.Alice, answered, apitest.CommandWitnessAlice)
	direct := apitest.DispatchRequest(t, w.Alice, http.MethodPost, thread, reply, "")
	refused := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, direct)
	if direct.Code < http.StatusBadRequest || refused.Code == "" || refused.Error == "" {
		t.Fatalf("control: a reply to the deleted message answers %d %s, want the route's refusal", direct.Code, direct.Body)
	}
	w.PlannerCarriesOut(t, lastTryAtOnce)
	rows := w.Reaches(t, path, "done").Plan.Rows
	if rows[0].State != "failed" || rows[0].Reason != refused.Error || len(rows[0].Delivered) != 0 {
		t.Errorf("the refused message's row reads %s %q, delivered %q; want failed with the server's words %q and nothing delivered",
			rows[0].State, rows[0].Reason, deliveredText(rows[0].Delivered), refused.Error)
	}
	if rows[1].State != "done" || len(rows[1].Delivered) != 1 {
		t.Errorf("the other message's row reads %s %q, delivered %q; want it done with its one message", rows[1].State, rows[1].Reason, deliveredText(rows[1].Delivered))
	}
	var replies, kept int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) filter (where body = $1), count(*) filter (where body = $2)
		from comments`, replied, told).Scan(&replies, &kept); err != nil {
		t.Fatal(err)
	}
	if replies != 0 || kept != 1 {
		t.Errorf("the store holds %d messages of the refused row and %d of the other, want 0 and 1", replies, kept)
	}
}

func TestAPostOnAnIssuesThreadSaysItIsPostedAndUndoLeavesIt(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	const body = "The winter times stay on the board."
	m := sendOnApproval(t, w, "Say on the thread that the winter times stay", "/api/v2/issues/"+issue+"/messages", map[string]any{"body": body})
	if got := m.delivered(t); got != "posted 1" {
		t.Fatalf("after approval the post's row says delivered %q, want %q: it named no target, so no delivery was tried", got, "posted 1")
	}
	undo := w.Undo(t, m.path, http.StatusOK)
	if len(undo.Lines) != 1 || len(undo.Lines[0].Fields) == 0 {
		t.Fatalf("Undo answered %+v, want the post's row listed", undo)
	}
	for _, field := range undo.Lines[0].Fields {
		if field.OK || field.Message != apiMoveGoing.GoingSentNotUndoneWordsForTest {
			t.Fatalf("Undo lists %+v for the post, want it kept with the words %q", field, apiMoveGoing.GoingSentNotUndoneWordsForTest)
		}
	}
	if got := m.delivered(t); got != "posted 1" {
		t.Errorf("after Undo the post's row says delivered %q, want %q as before", got, "posted 1")
	}
	var posted int
	if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2 and deleted_at is null`, issue, body).Scan(&posted); err != nil {
		t.Fatal(err)
	}
	if posted != 1 {
		t.Fatalf("after Undo %d messages on %s say %q, want the post still there", posted, issue, body)
	}
}

func TestABroadcastRowSaysWhatBecameOfEachRecipientsMessage(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	m := sendOnApproval(t, w, "Tell the planner and the tester to stand down", "/api/v2/broadcasts",
		map[string]any{"body": "Stand down and report status.", "delivery": "steer", "session_ids": []string{"planner", "tester"}})
	var recipients []string
	rows, err := w.Db.Pool.Query(t.Context(), `select id::text from comments where broadcast_id = $1::uuid order by direct_session_id`, m.message)
	if err == nil {
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				break
			}
			recipients = append(recipients, id)
		}
		rows.Close()
	}
	if err != nil || len(recipients) != 2 {
		t.Fatalf("control: the broadcast %s made the messages %v (%v), want one for each of two recipients", m.message, recipients, err)
	}
	attempt := func(message string, states ...string) {
		t.Helper()
		(sentMessage{w: w, path: m.path, message: message}).attempts(t, states...)
	}
	for _, tc := range []struct {
		planner, tester []string
		want            string
	}{
		{[]string{"sent"}, []string{"sent"}, "sent 2"},
		{[]string{"sent"}, []string{"failed"}, "sent 1, failed 1"},
		{[]string{"failed", "sent"}, []string{"queued"}, "sent 1, queued 1"},
		{[]string{"pending"}, nil, "pending 1, unknown 1"},
	} {
		attempt(recipients[0], tc.planner...)
		attempt(recipients[1], tc.tester...)
		if got := m.delivered(t); got != tc.want {
			t.Errorf("with the attempts %v and %v the broadcast's row says delivered %q, want %q", tc.planner, tc.tester, got, tc.want)
		}
	}
	attempt(recipients[0], "sent")
	attempt(recipients[1], "failed")
	w.Undo(t, m.path, http.StatusOK)
	if got := m.delivered(t); got != "sent 1, failed 1" {
		t.Errorf("after Undo the broadcast's row says delivered %q, want %q as before", got, "sent 1, failed 1")
	}
}
