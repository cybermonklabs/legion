//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	removalProject       = "RMV"
	removalAgentToken    = "agent-token"
	removalListenerToken = "removal-listener-token"
)

//nolint:paralleltest // its servers together hold more than one slot's connections (testdb.SlotConnections)
func TestARemovalIsRequestedUntilTheProgramReportsIt(t *testing.T) {
	rig := newRemovalRig(t)
	for _, row := range []struct {
		name string
		run  func(t *testing.T, rig *removalRig)
	}{
		{"(1) the program runs", removalRow1},
		{"(2) the program is away and the message leaves the stream", removalRow2},
		{"(3) one request reaches the program three times", removalRow3},
		{"(4) a late report ends the first of two requests", removalRow4},
		{"(5) the listener refuses the change of its record", removalRow5},
		{"(6) the listener takes the change of its record", removalRow6},
		{"(7) a program from before the rule starts again with it", removalRow7},
		{"(8) the program went away before Dispatch answered it", removalRow8},
		{"(12) the database goes back to before the first report", removalRow12},
		{"(13) a credential that proves another session", removalRow13},
		{"(15) a session removes the follow", removalRow15},
		{"(16) the event is not written or the listener is not called", removalRow16},
		{"(17) a second press where only a request names the session", removalRow17},
		{"(18) more open requests than one page", removalRow18},
		{"(19) a token without the project and one that only names the session", removalRow19},
		{"(20) the issue is closed", removalRow20},
		{"(21) an earlier event waits for another session", removalRow21},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, rig)
		})
	}
}

func removalRow1(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "The program runs")
	program := rig.program(t, issue, "ses_removal_1")
	program.Start(t)
	rig.requireCarriedOut(t, issue, program, func() apitest.UnsubscribeAnswer { return issue.Press(t, program.Session) })
}

func (rig *removalRig) requireCarriedOut(
	t *testing.T, issue apitest.UnsubscribeIssue, program *apitest.SessionProgram, press func() apitest.UnsubscribeAnswer,
) []string {
	t.Helper()
	session, topic := program.Session, issue.Topic()
	second := rig.program(t, issue, session+"_second")
	second.Follow(t, topic)
	program.Follow(t, topic)
	program.HoldsReports = true

	request := issue.Requested(t, session, press())
	issue.RequireRequested(t, "after the press", session, request)
	program.TakesRequest(t, request)
	requireFollow(t, "once the program carried the request out", program, topic, false)
	issue.RequireRequested(t, "before the program's report", session, request)
	program.SendReports(t)
	issue.RequireEnded(t, "after the program's report", session, false, request)

	report := issue.Reports(t, session, request)[0].EventID()
	apitest.SetIssueStatus(t, rig.handler, issue.Key, "todo")
	later := issue.Touch(t)
	var read []string
	for !slices.Contains(read, later) {
		read = append(read, second.Take(t).Envelope.EventID)
	}
	if !slices.Contains(read, request) || slices.Contains(read, report) {
		t.Fatalf("a second follower read %q, want the request %s among them and never its report %s", read, request, report)
	}
	if subjects := issue.Subjects(t, report); len(subjects) != 0 {
		t.Fatalf("the bus carries the report %s on %q, want no message of it", report, subjects)
	}
	return issue.Subjects(t, request)
}

func requireFollow(t *testing.T, when string, program *apitest.SessionProgram, topic string, want bool) {
	t.Helper()
	if saved, recorded := program.Follows(topic), program.RecordHolds(t, topic); saved != want || recorded != want {
		t.Fatalf("%s: %s's saved list holds %s: %t, and the listener's record: %t; want %t of both",
			when, program.Session, topic, saved, recorded, want)
	}
}

func removalRow2(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "The program is away")
	program := rig.program(t, issue, "ses_removal_2")
	program.Follow(t, issue.Topic())
	program.Stop(t)

	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	issue.DropMessage(t, program.Session, request)
	if program.RecordHolds(t, issue.Topic()) {
		t.Fatal("the listener's record still names the follow, want no record of Envoy's to name it")
	}
	issue.RequireRequested(t, "while the program is away", program.Session, request)

	program.Start(t)
	requireFollow(t, "after the program's start", program, issue.Topic(), false)
	issue.RequireEnded(t, "after the program's start", program.Session, false, request)
	program.Start(t)
	requireFollow(t, "after the program's next start", program, issue.Topic(), false)
	issue.RequireEnded(t, "after the program's next start", program.Session, false, request)
}

func removalRow3(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "One request three times")
	program := rig.program(t, issue, "ses_removal_3")
	program.Follow(t, issue.Topic())
	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	early, answered := program.Ask(t)
	if !answered || len(early) != 1 {
		t.Fatalf("the question answered %+v (%t), want the one request", early, answered)
	}
	program.CarryOut(t, early...)
	issue.RequireEnded(t, "after the report", program.Session, false, request)
	program.Follow(t, issue.Topic())

	if message := program.TakeRequest(t); message.EventID != early[0].EventID {
		t.Fatalf("the question names the request %s, and its message %s, want one id", early[0].EventID, message.EventID)
	}
	requireFollow(t, "after the request came as a message", program, issue.Topic(), true)
	program.CarryOut(t, early...)
	requireFollow(t, "after the request came in the early answer", program, issue.Topic(), true)
	if again := program.Report(t, request); again.Status != http.StatusNoContent {
		t.Fatalf("the same report again answered %s, want 204", again)
	}
	issue.RequireEnded(t, "after the same report again", program.Session, true, request)
}

func removalRow4(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "A late report")
	program := rig.program(t, issue, "ses_removal_4")
	program.Follow(t, issue.Topic())
	program.HoldsReports = true
	first := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	program.TakesRequest(t, first)
	program.Follow(t, issue.Topic())
	second := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	if second == first {
		t.Fatalf("the second press is the request %s of the first, want one of its own", first)
	}

	program.SendReports(t)
	issue.RequireReported(t, "after the late report", program.Session, first)
	issue.RequireRequested(t, "after the late report", program.Session, second)
	if !program.Follows(issue.Topic()) {
		t.Fatal("the late report ended the new follow, want it to stand until the second request")
	}
	program.TakesRequest(t, second)
	requireFollow(t, "after the second request", program, issue.Topic(), false)
	issue.RequireEnded(t, "after the second report", program.Session, false, first, second)
}

func removalRow5(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "The listener refuses")
	program := rig.program(t, issue, "ses_removal_5")
	program.Follow(t, issue.Topic())
	program.HoldsReports = true
	rig.front.Refuse(program.Session)

	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	requireFollow(t, "after the listener refused the change", program, issue.Topic(), true)
	issue.RequireRequested(t, "after the listener refused the change", program.Session, request)
	program.TakesRequest(t, request)
	issue.RequireRequested(t, "before the program's report", program.Session, request)
	program.SendReports(t)
	requireFollow(t, "after the program's report", program, issue.Topic(), false)
	issue.RequireEnded(t, "after the program's report", program.Session, false, request)
}

func removalRow6(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "The listener takes the change")
	program := rig.program(t, issue, "ses_removal_6")
	program.Follow(t, issue.Topic())
	program.HoldsReports = true

	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	if program.RecordHolds(t, issue.Topic()) {
		t.Fatal("the press answered, and the listener's record still holds the topic, want it to leave at once")
	}
	issue.RequireRequested(t, "after the topic left the listener's record", program.Session, request)
	program.TakesRequest(t, request)
	issue.RequireRequested(t, "before the program's report", program.Session, request)
	program.SendReports(t)
	issue.RequireEnded(t, "after the program's report", program.Session, false, request)
}

func removalRow7(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "A program from before the rule")
	program := rig.program(t, issue, "ses_removal_7")
	program.PredatesTheRule = true
	program.Follow(t, issue.Topic())
	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	program.TakesRequest(t, request)
	requireFollow(t, "after the message", program, issue.Topic(), false)
	issue.RequireRequested(t, "after the program dropped the topic", program.Session, request)
	issue.DropMessage(t, program.Session, request)

	program.PredatesTheRule = false
	program.Start(t)
	issue.RequireEnded(t, "after the program's start with the rule", program.Session, false, request)
	if stored := issue.Events(t, program.Session); len(stored) != 2 {
		t.Fatalf("the issue holds the subscription events %+v, want the one press and its report", stored)
	}
}

func removalRow8(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "Dispatch never answered")
	var asked atomic.Int64
	silent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	testcleanup.Add(t, silent.Close)
	program := rig.program(t, issue, "ses_removal_8")
	program.Dispatch, program.Saved.Follows = silent.URL, []string{issue.Topic()}
	program.Start(t)
	if asked.Load() == 0 {
		t.Fatal("the program's first start asked nothing, want its question to go unanswered")
	}
	program.Leave()

	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	issue.RequireRequested(t, "after the press", program.Session, request)
	issue.DropMessage(t, program.Session, request)
	issue.RequireRequested(t, "after the message left the stream", program.Session, request)
	program.Dispatch = issue.Dispatch
	program.Start(t)
	requireFollow(t, "after the program's start", program, issue.Topic(), false)
	issue.RequireEnded(t, "after the program's start", program.Session, false, request)
}

func removalRow12(t *testing.T, rig *removalRig) {
	database := storetest.Open(t)
	moveEventIDs(t, database, -time.Hour)
	server, _, stop := rig.Serve(t, database)
	apitest.NewUnsubscribeProject(t, server, "RMB")
	issue := apitest.NewUnsubscribeIssue(t, server, "RMB", "A restore")
	program := rig.program(t, issue, "ses_removal_12")
	program.NameItsSession(removalAgentToken)
	program.Follow(t, issue.Topic())
	program.HoldsReports = true
	first := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	program.TakesRequest(t, first)
	restore := copyTables(t, database)
	program.SendReports(t)
	issue.RequireEnded(t, "after the first report", program.Session, false, first)
	program.Follow(t, issue.Topic())
	second := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	program.TakesRequest(t, second)
	issue.RequireEnded(t, "after the second report", program.Session, false, first, second)
	program.Follow(t, issue.Topic())
	var newest int64
	if err := database.Pool.QueryRow(t.Context(), `select last_value from public.events_id_seq`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event id: %v", err)
	}
	stop()
	restore()
	var behind time.Duration
	if err := database.Pool.QueryRow(t.Context(), `
		select ((extract(epoch from clock_timestamp()) * 1000)::bigint - last_value) * 1000000 from public.events_id_seq
	`).Scan(&behind); err != nil || behind <= time.Minute {
		t.Fatalf("the restored event ids stand %s behind the clock (%v), want more than a minute", behind, err)
	}

	server, _ = rig.serveBuilt(t, database)
	issue.Dispatch, program.Dispatch = server.Dispatch, server.Dispatch
	issue.RequireRequested(t, "after the restore", program.Session, first)
	again, answered := program.Ask(t)
	if !answered || len(again) != 1 || again[0].EventID != first {
		t.Fatalf("after the restore the question answered %+v (%t), want the first request %s alone", again, answered, first)
	}
	program.HoldsReports = true
	program.Start(t)
	program.SendReports(t)
	requireFollow(t, "after the first request was reported again", program, issue.Topic(), true)
	issue.RequireEnded(t, "after the first request was reported again", program.Session, true, first)

	program.HoldsReports = true
	third := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	if id, _ := events.ParseEnvelopeEventID(third); id <= newest {
		t.Fatalf("the press after the restore got the id %s, and ids to %d were given before it, want one that no event had", third, newest)
	}
	program.TakesRequest(t, third)
	requireFollow(t, "before the report of the press after the restore", program, issue.Topic(), false)
	issue.RequireRequested(t, "before the report of the press after the restore", program.Session, third)
	program.SendReports(t)
	issue.RequireEnded(t, "after the report of the press after the restore", program.Session, false, first, third)
}

func removalRow13(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "Another session's credential")
	program, other := rig.program(t, issue, "ses_removal_13"), rig.program(t, issue, "ses_removal_13_other")
	program.Follow(t, issue.Topic())
	other.Follow(t, issue.Topic())
	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	others := issue.Requested(t, other.Session, issue.Press(t, other.Session))

	intruder := *program
	intruder.Credential = other.Credential
	for what, answer := range map[string]apitest.UnsubscribeAnswer{
		"question": intruder.AskPage(t, 0), "report": intruder.Report(t, request),
	} {
		if answer.Status != http.StatusForbidden || answer.Code() != apicode.SessionScope.Name() {
			t.Fatalf("the %s under another session's credential answered %s, want 403 SESSION_SCOPE", what, answer)
		}
	}
	issue.RequireRequested(t, "after another session's report", program.Session, request)
	for _, unknown := range []string{"dispatch-999999999999", others} {
		if answer := program.Report(t, unknown); answer.Status != http.StatusNotFound || answer.Code() != apicode.UnsubscribeRequestNotFound.Name() {
			t.Fatalf("the session's report of %s answered %s, want 404 UNSUBSCRIBE_REQUEST_NOT_FOUND", unknown, answer)
		}
	}
	issue.RequireRequested(t, "after reports of no request of its own", program.Session, request)
	issue.RequireRequested(t, "after the first session's report of it", other.Session, others)
	program.TakesRequest(t, request)
	issue.RequireEnded(t, "after the session's own report", program.Session, false, request)
}

func removalRow15(t *testing.T, rig *removalRig) {
	for _, removal := range []struct {
		name, session string
		credential    func(t *testing.T) func(*http.Request)
		copied        bool
	}{
		{"itself", "ses_removal_15a", func(t *testing.T) func(*http.Request) {
			return rig.Token(t, "ses_removal_15a", removalProject)
		}, false},
		{"another session under the person scope", "ses_removal_15b", func(t *testing.T) func(*http.Request) {
			return rig.personToken(t, "ses_removal_15b_other")
		}, true},
	} {
		t.Run(removal.name, func(t *testing.T) {
			router := rig.program(t, rig.server, removal.session+"_route")
			router.Start(t)
			issue := rig.Issue(t, "Removed by "+removal.name)
			issue.RouteTo(t, router.Session)
			program := rig.program(t, issue, removal.session)
			program.Start(t)
			credential := removal.credential(t)
			subjects := rig.requireCarriedOut(t, issue, program, func() apitest.UnsubscribeAnswer {
				return issue.Remove(t, program.Session, credential)
			})
			if !slices.Contains(subjects, contracts.LegacyAgentSubject(program.Session)) ||
				slices.Contains(subjects, contracts.LegacyAgentSubject(router.Session)) != removal.copied {
				t.Fatalf("the request went out on %q, want the session's own agent subject, and a copy to the route %s: %t",
					subjects, router.Session, removal.copied)
			}
		})
	}
}

func removalRow16(t *testing.T, rig *removalRig) {
	t.Run("the event is not written", func(t *testing.T) {
		issue := rig.Issue(t, "No event")
		program := rig.program(t, issue, "ses_removal_16a")
		program.Follow(t, issue.Topic())
		apitest.SeedExec(t, issue.Database, "a write that refuses the session's request", `
			create function refuse_removal_request() returns trigger language plpgsql as $$
			begin raise exception 'the test refuses the write'; end $$;
			create trigger refuse_removal_request before insert on events for each row
				when (new.type = 'subscription.remove_requested' and new.payload ->> 'session_id' = 'ses_removal_16a')
				execute function refuse_removal_request()`)
		if answer := issue.Press(t, program.Session); answer.Status != http.StatusInternalServerError {
			t.Fatalf("the press whose event is not written answered %s, want 500", answer)
		}
		if stored := issue.Events(t, program.Session); len(stored) != 0 {
			t.Fatalf("the press left the events %+v, want none", stored)
		}
		requireFollow(t, "after the press failed", program, issue.Topic(), true)
	})
	t.Run("the server stops before it calls the listener", func(t *testing.T) {
		database := storetest.Open(t)
		moveEventIDs(t, database, 48*time.Hour)
		apitest.SeedPeople(t, database, "alice")
		held, called := apitest.HoldUnfollow(t)
		server, process := rig.serveBuilt(t, database, held)
		apitest.NewUnsubscribeProject(t, server, "RMS")
		issue := apitest.NewUnsubscribeIssue(t, server, "RMS", "A stop")
		program := rig.program(t, issue, "ses_removal_16b")
		program.NameItsSession(removalAgentToken)
		program.Follow(t, issue.Topic())

		pressed := make(chan error, 1)
		go func() { pressed <- issue.TryPress(t, program.Session) }()
		testwait.Receive(t, "the press to reach its call of the listener", called)
		if err := process.Cmd.Process.Kill(); err != nil {
			t.Fatalf("stop the server: %v", err)
		}
		<-process.Exited
		if err := testwait.Receive(t, "the press to lose its server", pressed); err == nil {
			t.Fatal("the press got an answer, want its server to stop first")
		}
		requireFollow(t, "after the server stopped", program, issue.Topic(), true)
		stored := issue.Events(t, program.Session)
		if len(stored) != 1 {
			t.Fatalf("the stopped server left the events %+v, want the one request", stored)
		}

		server, _ = rig.serveBuilt(t, database, held)
		issue.Dispatch, program.Dispatch = server.Dispatch, server.Dispatch
		issue.RequireRequested(t, "after the restart", program.Session, stored[0].EventID())
		program.Start(t)
		requireFollow(t, "after the program's start", program, issue.Topic(), false)
		issue.RequireEnded(t, "after the program's start", program.Session, false, stored[0].EventID())
	})
}

func removalRow17(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "A second press")
	program := rig.program(t, issue, "ses_removal_17")
	program.Follow(t, issue.Topic())
	key := uuid.NewString()
	requests := []string{issue.Requested(t, program.Session, issue.PressUnder(t, program.Session, key))}
	if program.RecordHolds(t, issue.Topic()) {
		t.Fatal("the listener's record still names the follow, want only the open request to name the session")
	}
	second := issue
	second.Login = "bob"
	requests = append(requests, second.Requested(t, program.Session, second.Press(t, program.Session)))
	aged, err := issue.Database.Pool.Exec(t.Context(),
		`update request_keys set created_at = created_at - interval '25 hours' where idempotency_key = $1`, key)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the first press's key past 24 hours: %d rows: %v", aged.RowsAffected(), err)
	}
	requests = append(requests, issue.Requested(t, program.Session, issue.PressUnder(t, program.Session, key)))
	if distinct := slices.Compact(slices.Sorted(slices.Values(requests))); len(distinct) != len(requests) {
		t.Fatalf("the three presses are the requests %q, want one of its own for each", requests)
	}

	for at, request := range requests {
		issue.RequireRequested(t, fmt.Sprintf("with %d requests reported", at), program.Session, requests[at:]...)
		program.TakesRequest(t, request)
	}
	issue.RequireEnded(t, "after the last report", program.Session, false, requests...)
}

func removalRow18(t *testing.T, rig *removalRig) {
	const count = 53
	issue := rig.Issue(t, "Many requests")
	program := rig.program(t, issue, "ses_removal_18")
	program.Follow(t, issue.Topic())
	person := model.Actor{Kind: "user", ID: "alice"}
	var made []int64
	for range count {
		made = append(made, testserver.SeedUnsubscribeEvent(t, issue.Database, core.IssueOwnerForTest(issue.Key), "subscription.remove_requested", person,
			model.SubscriptionRemovedEventPayload{SessionID: program.Session, By: person, Topics: []string{issue.Topic()}}, time.Time{}).ID)
	}
	contract, route := testserver.NewTourContract(t), testserver.TableRoute(t, "GET /api/v2/agents/{session_id}/unsubscribe-requests")
	var listed []access.UnsubscribeRequestForTest
	for len(listed) < count {
		asked := program.AskPage(t, len(listed))
		if asked.Status != http.StatusOK {
			t.Fatalf("ask for the page from %d: status=%d body=%s", len(listed), asked.Status, asked.Body)
		}
		answer := httptest.NewRecorder()
		core.WriteJSON(answer, asked.Status, json.RawMessage(asked.Body))
		contract.Hold(t, route, answer)
		page := apitest.DecodeBody[core.PageForTest[access.UnsubscribeRequestForTest]](t, answer)
		if len(page.Items) == 0 || len(page.Items) >= count || page.Total != count {
			t.Fatalf("the page from %d holds %d of %d requests, want some and fewer than all of the %d", len(listed), len(page.Items), page.Total, count)
		}
		listed = append(listed, page.Items...)
	}

	requests, answered := program.Ask(t)
	if !answered || !slices.EqualFunc(requests, listed, func(request apitest.OpenRequest, row access.UnsubscribeRequestForTest) bool {
		return request.EventID == row.EventID && slices.Equal(request.Topics, row.Topics)
	}) || len(requests) != count {
		t.Fatalf("one question gave %d requests (%t), want each of the %d once, as the pages list them", len(requests), answered, count)
	}
	program.CarryOut(t, requests...)
	var reported []int64
	for _, event := range issue.Events(t, program.Session) {
		if event.Reported && event.Names != nil {
			reported = append(reported, *event.Names)
		}
	}
	if !slices.Equal(reported, made) {
		t.Fatalf("the program reported %v, want each request once and the oldest first: %v", reported, made)
	}
	issue.RequireEnded(t, "after every report", program.Session, false)
	left := apitest.WantStatus(t, "read the subscribers after every report",
		apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/subscribers?limit=200", nil, issue.Login), http.StatusOK)
	contract.Hold(t, testserver.TableRoute(t, "GET /api/v2/issues/{key}/subscribers"), left)
	subscribers := apitest.DecodeBody[core.PageForTest[conversationkit.SubscriberForTest]](t, left)
	if subscribers.Total != len(subscribers.Items) || slices.ContainsFunc(subscribers.Items, func(row conversationkit.SubscriberForTest) bool { return row.SessionID == program.Session }) {
		t.Fatalf("after every report the subscribers are %+v, want them all on one page and no %s", subscribers, program.Session)
	}
}

func removalRow19(t *testing.T, rig *removalRig) {
	for _, credential := range []struct {
		name, session string
		change        func(program *apitest.SessionProgram)
	}{
		{"the token lacks the project", "ses_removal_19a", func(program *apitest.SessionProgram) {
			program.Credential = rig.Token(t, program.Session, "ELSE")
		}},
		{"the credential only names the session", "ses_removal_19b", func(program *apitest.SessionProgram) {
			program.NameItsSession(removalAgentToken)
		}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			title := "Asked where " + credential.name
			issue := rig.Issue(t, title)
			program := rig.program(t, issue, credential.session)
			program.Follow(t, issue.Topic())
			request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
			credential.change(program)
			requireNothingElseOfTheIssue(t, program.AskPage(t, 0), removalProject, issue.Key, title)
			requests, answered := program.Ask(t)
			if !answered || len(requests) != 1 || !slices.Equal(requests[0].Topics, []string{issue.Topic()}) {
				t.Fatalf("the question answered %+v (%t), want the request %s of %s", requests, answered, request, issue.Topic())
			}
			issue.RequireRequested(t, "before the report", program.Session, request)
			program.CarryOut(t, requests...)
			issue.RequireEnded(t, "after the report", program.Session, false, request)
		})
	}
}

func removalRow20(t *testing.T, rig *removalRig) {
	for _, closed := range []struct {
		name, session string
		press         func(t *testing.T, issue apitest.UnsubscribeIssue, session string) apitest.UnsubscribeAnswer
	}{
		{"before the press", "ses_removal_20a", func(t *testing.T, issue apitest.UnsubscribeIssue, session string) apitest.UnsubscribeAnswer {
			apitest.CloseIssue(t, rig.handler, issue.Key)
			return issue.Press(t, session)
		}},
		{"between the press and the report", "ses_removal_20b", func(t *testing.T, issue apitest.UnsubscribeIssue, session string) apitest.UnsubscribeAnswer {
			answer := issue.Press(t, session)
			apitest.CloseIssue(t, rig.handler, issue.Key)
			return answer
		}},
	} {
		t.Run(closed.name, func(t *testing.T) {
			issue := rig.Issue(t, "Closed "+closed.name)
			program := rig.program(t, issue, closed.session)
			program.Start(t)
			rig.requireCarriedOut(t, issue, program, func() apitest.UnsubscribeAnswer { return closed.press(t, issue, program.Session) })
		})
	}
}

func removalRow21(t *testing.T, rig *removalRig) {
	issue := rig.Issue(t, "An earlier event waits")
	testwait.Until(t, "the outbox to publish the issue's first events (how many wait)", func() (int, bool) {
		waiting := apitest.UnpublishedEvents(t, issue.Database, issue.Key)
		return waiting, waiting == 0
	})
	const other = "ses_removal_21_other"
	rig.refused.Store(contracts.LegacyAgentSubject(other), true)
	issue.RouteTo(t, other)
	earlier := testwait.Until(t, "the outbox to back off the event that owes "+other+" alone a send", func() (int64, bool) {
		var id int64
		err := issue.Database.Pool.QueryRow(t.Context(), `
			update event_delivery_state set next_attempt_at = now() + interval '6 hours'
			where id in (select id from events where issue_key = $1) and published_at is null and next_attempt_at > now() and owed_keys = array[$2::text]
			returning id
		`, issue.Key, contracts.LegacyAgentSubject(other)).Scan(&id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("put the next try of the event that owes %s a send six hours away: %v", other, err)
		}
		return id, err == nil
	})

	program := rig.program(t, issue, "ses_removal_21")
	program.Follow(t, issue.Topic())
	program.HoldsReports = true
	request := issue.Requested(t, program.Session, issue.Press(t, program.Session))
	program.TakesRequest(t, request)

	mentioned := rig.program(t, issue, "ses_removal_21_mentioned")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.handler, issue.Key, map[string]any{
		"body": "Read this.", "mentions": []map[string]any{{"target": "session:" + mentioned.Session}},
	}))
	if tries := testserver.SettledCommentDeliveries(t, issue.Database, comment.ID); len(tries) != 1 || tries[0].State != model.DeliveryStateFailed {
		t.Fatalf("the mention of a session that never registered has the tries %+v, want one, failed", tries)
	}
	mentioned.Start(t)
	mentioned.Stop(t)
	testwait.Until(t, "each waiting event to rest until the earlier one's next try, on a record as new as the issue's newest event (how many do not)", func() (int, bool) {
		var unsettled int
		if err := issue.Database.Pool.QueryRow(t.Context(), `
			select count(*) from event_delivery e join issues i on i.key = e.issue_key
			where i.key = $1 and e.published_at is null
			  and (e.owed_seq is distinct from i.last_seq or e.next_attempt_at is null or e.next_attempt_at < now() + interval '1 hour')
		`, issue.Key).Scan(&unsettled); err != nil {
			t.Fatalf("read the outbox's records of %s: %v", issue.Key, err)
		}
		return unsettled, unsettled == 0
	})

	program.SendReports(t)
	issue.RequireReported(t, "before the mention is sent again", program.Session, request)
	retried := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retried.Code != http.StatusCreated {
		t.Fatalf("send the mention again: status=%d body=%s, want 201", retried.Code, retried.Body.String())
	}
	tries := testserver.SettledCommentDeliveries(t, issue.Database, comment.ID)
	if last := tries[len(tries)-1]; len(tries) != 2 || last.State != model.DeliveryStateQueued {
		t.Fatalf("the last of the mention's %d tries is %s (%s), want a second one queued for the stopped session",
			len(tries), last.State, conversations.ReceiptErrorForTest(last.Error))
	}
	mentioned.Start(t)
	own, _, err := contracts.DispatchSessionCopyNames(removalProject, mentioned.Session)
	if err != nil {
		t.Fatalf("name the subject of %s: %v", mentioned.Session, err)
	}
	if message := mentioned.Take(t); message.Subject != own ||
		!strings.Contains(message.Envelope.Payload, comment.ID) {
		t.Fatalf("%s took %+v, want the mention of comment %s on its own subject", mentioned.Session, message, comment.ID)
	}
	var waits bool
	if err := issue.Database.Pool.QueryRow(t.Context(), `
		select published_at is null and next_attempt_at > now() from event_delivery where id = $1
	`, earlier).Scan(&waits); err != nil || !waits {
		t.Fatalf("the event that owes %s a send still waits for its next try: %t (%v), want the mention to go out before it", other, waits, err)
	}
}

func requireNothingElseOfTheIssue(t *testing.T, answer apitest.UnsubscribeAnswer, names ...string) {
	t.Helper()
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(answer.Body, &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("the question answered %s (%v), want one request", answer, err)
	}
	request := page.Items[0]
	if members := slices.Sorted(maps.Keys(request)); !slices.Equal(members, []string{"event_id", "requested_at", "topics"}) {
		t.Fatalf("the request in the answer holds %q, want its event id, its topics and its time alone", members)
	}
	besideTheTopics := strings.Replace(string(answer.Body), string(request["topics"]), "", 1)
	for _, name := range names {
		if strings.Contains(besideTheTopics, name) {
			t.Fatalf("the answer %s names %q beside the topics, want the topics alone to name it", answer, name)
		}
	}
}

type removalRig struct {
	natsURL  string
	conn     *natsgo.Conn
	listener string
	front    *apitest.SessionsFront
	sends    *envoybus.Publisher
	broker   *ciphertokentest.StubBroker
	dispatch string
	server   apitest.UnsubscribeIssue
	handler  http.Handler
	refused  sync.Map
}

type refusingPublisher struct {
	*envoybustest.Client
	refused *sync.Map
}

func (p refusingPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return refusingSender{Sender: p.Client.WindowUntil(deadline), refused: p.refused}
}

type refusingSender struct {
	envoybustest.Sender
	refused *sync.Map
}

func (s refusingSender) PublishAsync(item contracts.Envelope) <-chan error {
	if _, refused := s.refused.Load(item.Topic); !refused {
		return s.Sender.PublishAsync(item)
	}
	answer := make(chan error, 1)
	answer <- errors.New("the test refuses the send")
	return answer
}

func newRemovalRig(t *testing.T) *removalRig {
	t.Helper()
	_, natsURL := testnats.Start(t)
	conn := testnats.Connect(t, natsURL)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if err := envoybustest.ProvisionDispatchEndpoints(js, 1); err != nil {
		t.Fatalf("provision what the listener's endpoints for Dispatch read: %v", err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision the CI evidence streams: %v", err)
	}
	listener := apitest.StartListener(t, natsURL, removalListenerToken)
	rig := &removalRig{
		natsURL: natsURL, conn: conn, listener: listenerAs(t, listener, removalListenerToken), broker: ciphertokentest.NewStubBroker(t),
		dispatch: cmdtest.BuildCommand(t, cmdtest.Command{
			Name: "envoy-dispatch", Dir: "../../../../../cmd/dispatch", Flags: []string{"-tags", "testhooks"},
		}),
	}
	rig.front, rig.sends = reachSessions(t, natsURL)
	rig.server, rig.handler, _ = rig.Serve(t, storetest.Open(t))
	apitest.NewUnsubscribeProject(t, rig.server, removalProject)
	return rig
}

// reachSessions has the connections that a server at DISPATCH_SESSION_DELIVERY=envoy makes to Envoy.
func reachSessions(t *testing.T, natsURL string) (*apitest.SessionsFront, *envoybus.Publisher) {
	t.Helper()
	const identity = "removal"
	sessions, err := envoybus.ConnectDispatchSessions(t.Name(), []string{natsURL}, testnats.SeedOnly(""), natsgrant.DispatchEndpointsReplyPrefix(identity), identity)
	if err != nil {
		t.Fatalf("connect to the listener's endpoints for Dispatch: %v", err)
	}
	testcleanup.Add(t, sessions.Close)
	sends, err := envoybus.ConnectPublisher(t.Name(), []string{natsURL}, testnats.SeedOnly(""), natsgrant.DispatchPublisherReplyPrefix(identity), envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("connect to the notification stream: %v", err)
	}
	testcleanup.Add(t, sends.Close)
	return &apitest.SessionsFront{SessionsClient: sessions}, sends
}

func listenerAs(t *testing.T, listener, bearer string) string {
	t.Helper()
	target, err := url.Parse(listener)
	if err != nil {
		t.Fatalf("parse the listener's address %q: %v", listener, err)
	}
	server := httptest.NewServer(&httputil.ReverseProxy{
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(target)
			request.Out.Header.Set("Authorization", "Bearer "+bearer)
		},
	})
	testcleanup.Add(t, server.Close)
	return server.URL
}

func (rig *removalRig) Serve(t *testing.T, database *store.Store) (apitest.UnsubscribeIssue, http.Handler, func()) {
	t.Helper()
	handler, deps, served, stopServer := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{
		Store: database, EnvoyURL: rig.listener, EnvoyDirectory: testserver.Direct(rig.front, rig.sends), BrokerTokens: apitest.StubBrokerTokens(t, rig.broker),
	})
	web := httptest.NewServer(handler)
	client := envoybustest.HeldClient(t, rig.natsURL)
	holders := roleresolution.NewBuckets(client, roleresolution.Windows{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Publisher: refusingPublisher{Client: client, refused: &rig.refused}, Broker: deps.Events, Listen: database.Pool.Listener,
			RoleClaims: holders, Sessions: holders, KeptLanes: client, Intents: api.ServerBackgroundForTest(served).RelayIntent,
		}).Run(ctx)
	}()
	stop := sync.OnceFunc(func() {
		web.Close()
		cancel()
		<-stopped
		stopServer()
	})
	testcleanup.Add(t, stop)
	return apitest.UnsubscribeIssue{Dispatch: web.URL, Database: database, NATS: rig.conn, Login: "alice"}, handler, stop
}

func (rig *removalRig) serveBuilt(t *testing.T, database *store.Store, sessionsAt string) (apitest.UnsubscribeIssue, *cmdtest.Process) {
	t.Helper()
	cmd := exec.Command(rig.dispatch)
	held := cmdtest.HoldPort(t)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"HOME=" + cmd.Dir, "XDG_CONFIG_HOME=" + cmd.Dir, "XDG_DATA_HOME=" + cmd.Dir, "DISPATCH_WEB_DIST=" + cmd.Dir,
		"DATABASE_URL=" + database.Pool.Config().ConnString(), "NATS_URLS=" + rig.natsURL,
		"ENVOY_URL=" + sessionsAt, "DISPATCH_TEST_SESSIONS_AT_ENVOY_URL=1", "ENVOY_ACCOUNT_TOKEN_FILE=" + apitest.TestEnvoyAccountTokenFile(t, sessionsAt),
		"DISPATCH_AGENT_TOKEN=" + removalAgentToken, "DISPATCH_SIGNING_KEY=removal-signing-key",
		"DISPATCH_IDENTITY=header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(held.Port),
		"DISPATCH_TEST_POOL_BUDGET=" + strconv.Itoa(store.MinBudget()),
		"DISPATCH_TEST_HORIZON_STALL_AFTER=" + horizontest.StallWarning.String(),
		"DISPATCH_TEST_HORIZON_WARN_EVERY=" + horizontest.StallWarning.String(),
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "Dispatch", cmd)
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	process.WaitForOutput(t, `"message":"dispatch: listening","addr":"`+held.Addr+`"`)
	server := apitest.UnsubscribeIssue{Dispatch: "http://" + held.Addr, Database: database, NATS: rig.conn, Login: "alice"}
	testwait.Until(t, "Dispatch to serve", func() (string, bool) {
		status := server.Health(t)
		return status, status == "200 OK"
	})
	return server, process
}

func (rig *removalRig) Issue(t *testing.T, title string) apitest.UnsubscribeIssue {
	t.Helper()
	return apitest.NewUnsubscribeIssue(t, rig.server, removalProject, title)
}

func (rig *removalRig) program(t *testing.T, issue apitest.UnsubscribeIssue, session string) *apitest.SessionProgram {
	t.Helper()
	return &apitest.SessionProgram{
		Session: session, Listener: rig.listener, Dispatch: issue.Dispatch, NATS: rig.conn,
		Credential: rig.Token(t, session, removalProject),
	}
}

func (rig *removalRig) Token(t *testing.T, session, project string) func(*http.Request) {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Projects = session, []string{project}
	return rig.Credential(t, caller, answer)
}

func (rig *removalRig) personToken(t *testing.T, session string) func(*http.Request) {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = session
	return rig.Credential(t, caller, answer)
}

func (rig *removalRig) Credential(t *testing.T, caller *testserver.BrokerCaller, answer ciphertoken.Introspection) func(*http.Request) {
	t.Helper()
	token := "removal-" + uuid.NewString()
	rig.broker.Says(token, answer)
	return func(request *http.Request) {
		signed := caller.Caller.Signed(t, request.Method, apitest.TestServerURL+request.URL.Path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func moveEventIDs(t *testing.T, database *store.Store, fromTheClock time.Duration) {
	t.Helper()
	apitest.SeedExec(t, database, "event ids away from the clock", `
		select setval('public.events_id_seq', (extract(epoch from clock_timestamp()) * 1000)::bigint + $1)
	`, fromTheClock.Milliseconds())
}

func copyTables(t *testing.T, database *store.Store) (restore func()) {
	t.Helper()
	const plainTables = `select relname from pg_class where relnamespace = 'public'::regnamespace and relkind = 'r'`
	script := func(what, statements string) {
		t.Helper()
		if err := storetest.RunScript(context.Background(), database.Pool, "begin; set local statement_timeout = 0; "+statements+"; commit"); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	var newest int64
	if err := database.Pool.QueryRow(t.Context(), `select last_value from public.events_id_seq`).Scan(&newest); err != nil {
		t.Fatalf("copy the event ids: %v", err)
	}
	script("a copy of every table", `
		create schema backup;
		do $$ declare name text; begin
			for name in `+plainTables+` loop
				execute format('create table backup.%1$I as table public.%1$I', name);
			end loop;
		end $$`)
	return func() {
		t.Helper()
		script("every table as the copy has it", `
			do $$ declare name text; columns text; switch text; switches text[]; begin
				perform set_config('session_replication_role', 'replica', true);
				switches := array(select format('alter table %s %%s trigger %I', tgrelid::regclass, tgname)
					from pg_trigger where tgenabled = 'A' and not tgisinternal);
				foreach switch in array switches loop
					execute format(switch, 'disable');
				end loop;
				execute (select 'truncate ' || string_agg(format('public.%I', relname), ', ') || ' cascade'
					from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p'));
				for name in `+plainTables+` loop
					select string_agg(quote_ident(attname), ', ' order by attnum) into columns from pg_attribute
						where attrelid = format('public.%I', name)::regclass and attnum > 0 and not attisdropped and attgenerated = '';
					execute format('insert into public.%1$I (%2$s) overriding system value select %2$s from backup.%1$I', name, columns);
				end loop;
				foreach switch in array switches loop
					execute format(switch, 'enable always');
				end loop;
			end $$;
			drop schema backup cascade`)
		apitest.SeedExec(t, database, "the event ids as the copy has them", `select setval('public.events_id_seq', $1)`, newest)
	}
}
