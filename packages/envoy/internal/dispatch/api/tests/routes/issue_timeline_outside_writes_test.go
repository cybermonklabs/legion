//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type timelineOutsideSpan struct {
	Session string    `json:"session_id"`
	Title   *string   `json:"title"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Writes  int       `json:"writes"`
}

type timelineOutsideAnswer struct {
	OutsideWrites []timelineOutsideSpan `json:"outside_writes"`
	ChildIssues   []struct {
		Key           string                `json:"key"`
		OutsideWrites []timelineOutsideSpan `json:"outside_writes"`
		Omitted       *int                  `json:"omitted_outside_writes"`
		Runs          json.RawMessage       `json:"runs"`
	} `json:"child_issues"`
	FoldedOutsideWrites []timelineOutsideSpan `json:"folded_outside_writes"`
	SignsIncomplete     bool                  `json:"signs_incomplete"`
}

func (answer timelineOutsideAnswer) child(t *testing.T, key string) []timelineOutsideSpan {
	t.Helper()
	for _, child := range answer.ChildIssues {
		if child.Key == key {
			return child.OutsideWrites
		}
	}
	t.Fatalf("the timeline has no row of %s", key)
	return nil
}

func writeAsSession(t *testing.T, tour *testserver.RouteTour, issue, eventType, session, title string, at time.Time) {
	t.Helper()
	actor := map[string]any{"kind": "session", "id": session}
	if title != "" {
		actor["origin"] = map[string]any{"session_title": title}
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatal(err)
	}
	apitest.InsertEventRow(t, tour.Database, issue, eventType, string(encoded), `{}`, at)
}

func outsideSpanWords(spans []timelineOutsideSpan, start time.Time) []string {
	var words []string
	for _, span := range spans {
		title := "untitled"
		if span.Title != nil {
			title = *span.Title
		}
		words = append(words, fmt.Sprintf("%s %s %s-%s ×%d", span.Session, title, span.From.Sub(start), span.To.Sub(start), span.Writes))
	}
	return words
}

func TestIssueTimelineOutsideWritesJoinAnOutsideSessionsWritesAndLeaveOutLegionsSessionsAndPeople(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	started, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour).Truncate(time.Second)
	outside, documents, terminal := uuid.NewString(), uuid.NewString(), uuid.NewString()
	runner, childRunner, holder, titled := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	writeAsSession(t, tour, root.Key, "comment.created", outside, "Outside helper", start)
	writeAsSession(t, tour, root.Key, "comment.created", outside, "", start.Add(2*time.Hour-time.Second))
	writeAsSession(t, tour, root.Key, "comment.created", outside, "", start.Add(4*time.Hour-time.Second))
	writeAsSession(t, tour, root.Key, "comment.delivery", outside, "", start.Add(10*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.anchor_refreshed", outside, "", start.Add(12*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.created", terminal, "LEGION: legion daemon", start.Add(time.Hour))
	apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", `{"kind":"user","id":"alice"}`, `{}`, start.Add(5*time.Hour))
	apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", `{"kind":"session","id":"legion-daemon:`+tour.ProjectOf(t, root)+`"}`, `{}`, start.Add(5*time.Hour))
	timelineRun(t, tour, root, "work", runner, start.Add(6*time.Hour), nil)
	writeAsSession(t, tour, root.Key, "comment.created", runner, "", start.Add(6*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.created", titled, "Legion implementer · "+root.Key, start.Add(6*time.Hour))
	apitest.SeedExec(t, tour.Database, "a session holds the issue's reviewer role",
		`insert into issue_role_session_holders (issue_key, role, session) values ($1, 'reviewer', $2)`, root.Key, holder)
	writeAsSession(t, tour, root.Key, "comment.created", holder, "", start.Add(6*time.Hour))
	document := apitest.EmptyDocument(t, tour.Handler, root.Key, "notes.md")
	var moved int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		with moved as (
			update events set actor = jsonb_build_object('kind', 'session', 'id', $2::text), created_at = $3
			where issue_key = $1 and type like 'artifact.%' and payload->'artifact'->>'id' = $4 returning 1)
		select count(*) from moved`, root.Key, documents, start.Add(7*time.Hour), document.ID).Scan(&moved); err != nil || moved == 0 {
		t.Fatalf("make a session the writer of the issue document's events: %d events (%v), want the document's events on the issue", moved, err)
	}
	writeTimelineReportedRun(t, tour, started, childRunner, start.Add(8*time.Hour), uuid.NewString())
	writeAsSession(t, tour, started, "comment.created", childRunner, "", start.Add(8*time.Hour))
	writeAsSession(t, tour, started, "comment.created", outside, "", start.Add(9*time.Hour))
	writeAsSession(t, tour, finished, "comment.created", outside, "", start.Add(11*time.Hour))

	answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline",
		tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	want := []string{
		outside + " Outside helper 0s-1h59m59s ×2",
		terminal + " LEGION: legion daemon 1h0m0s-1h0m0s ×1",
		outside + " Outside helper 3h59m59s-3h59m59s ×1",
		documents + " untitled 7h0m0s-7h0m0s ×1",
	}
	if got := outsideSpanWords(answer.OutsideWrites, start); strings.Join(got, "\n") != strings.Join(want, "\n") || answer.SignsIncomplete {
		t.Errorf("the issue's outside writes (signs_incomplete %t):\n%s\nwant:\n%s", answer.SignsIncomplete, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := outsideSpanWords(answer.child(t, started), start); len(got) != 1 || got[0] != outside+" Outside helper 9h0m0s-9h0m0s ×1" {
		t.Errorf("the started child's outside writes %q, want the outside session's one write and not its run session's", got)
	}
	if got := answer.FoldedOutsideWrites; len(got) != 1 || got[0].Session != outside || !got[0].From.Equal(start.Add(11*time.Hour)) {
		t.Errorf("folded outside writes %+v, want the finished child's one span", got)
	}
	if got := answer.child(t, finished); got != nil {
		t.Errorf("the finished child's outside writes %+v, want null: they come only as folded spans", got)
	}
}

func TestIssueTimelineOutsideWritesShowNoHiddenIssuesWritesAndNoHiddenSessionsTitle(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	var hidden []string
	for _, status := range []string{"in_progress", "todo"} {
		key := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": private, "parent": root.Key, "title": "Private " + status}, "alice").Key
		apitest.SeedExec(t, tour.Database, "set the private child's status", `update issues set status = $2 where key = $1`, key, status)
		hidden = append(hidden, key)
	}
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour).Truncate(time.Second)
	secret, crossing, announcer := uuid.NewString(), uuid.NewString(), uuid.NewString()
	writeAsSession(t, tour, hidden[0], "comment.created", secret, "Private helper", start)
	writeAsSession(t, tour, hidden[1], "comment.created", secret, "", start.Add(time.Minute))
	writeAsSession(t, tour, hidden[0], "comment.created", crossing, "Crossing helper", start.Add(2*time.Minute))
	writeAsSession(t, tour, root.Key, "comment.created", crossing, "", start.Add(3*time.Minute))
	apitest.InsertEventRow(t, tour.Database, root.Key, "child.added", `{"kind":"session","id":"`+announcer+`"}`,
		`{"child_key":"`+hidden[0]+`"}`, start.Add(4*time.Minute))

	read := func(reader string) (timelineOutsideAnswer, string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the timeline as "+reader, tour.Serve(timelineRequest(t, root.Key, reader)), http.StatusOK)
		return timelineOf[timelineOutsideAnswer](t, response), response.Body.String()
	}
	control, _ := read("alice")
	if got := control.child(t, hidden[0]); len(got) != 2 || len(control.FoldedOutsideWrites) != 1 || len(control.OutsideWrites) != 2 ||
		control.OutsideWrites[0].Title == nil || *control.OutsideWrites[0].Title != "Crossing helper" || control.OutsideWrites[1].Session != announcer {
		t.Fatalf("control: alice reads the started private child's spans %+v, folded spans %+v and the issue's spans %+v, "+
			"want two, one, and the crossing session's span with its title and the span of the session that added the private child",
			got, control.FoldedOutsideWrites, control.OutsideWrites)
	}
	answer, body := read("bob")
	if len(answer.ChildIssues) != 0 || answer.FoldedOutsideWrites == nil || len(answer.FoldedOutsideWrites) != 0 ||
		strings.Contains(body, secret) || strings.Contains(body, "Private helper") || answer.SignsIncomplete {
		t.Errorf("bob reads %d child rows, folded spans %+v, signs_incomplete %t and the private children's writer in the answer: %t; "+
			"want no row, an empty list, a complete answer and no trace of that writer",
			len(answer.ChildIssues), answer.FoldedOutsideWrites, answer.SignsIncomplete, strings.Contains(body, secret))
	}
	if got := answer.OutsideWrites; len(got) != 1 || got[0].Session != crossing || got[0].Title != nil || strings.Contains(body, "Crossing helper") ||
		strings.Contains(body, announcer) {
		t.Errorf("bob reads the issue's spans %+v, the crossing session's title in the answer: %t, and the session that added the "+
			"private child: %t; want the crossing session's span on the issue he sees, without the title of a session he does not "+
			"see, and no span of an event that names a child he does not see", got, strings.Contains(body, "Crossing helper"),
			strings.Contains(body, announcer))
	}
}

func TestIssueTimelineOutsideWritesNotReadInTheBudgetAreNullAndMarked(t *testing.T) {
	t.Parallel()
	fault := &apitest.FailingStatement{Marker: "/* timeline outside writes */", Passes: 1}
	tour := testserver.NewRouteTourTracing(t, fault)
	root := tour.Issue(t)
	started, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	writer := uuid.NewString()
	for _, issue := range []string{root.Key, started, finished} {
		writeAsSession(t, tour, issue, "comment.created", writer, "", start)
	}
	writeTimelineReportedRun(t, tour, started, "worker-started", start, uuid.NewString())

	read := func() timelineOutsideAnswer {
		t.Helper()
		return timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	}
	control := read()
	if fault.Failed.Load() != 0 || len(control.OutsideWrites) != 1 || len(control.child(t, started)) != 1 ||
		len(control.FoldedOutsideWrites) != 1 || control.SignsIncomplete {
		t.Fatalf("control: %d failed reads, spans %+v, started child's %+v, folded %+v, signs_incomplete %t; want one span each and a complete answer",
			fault.Failed.Load(), control.OutsideWrites, control.child(t, started), control.FoldedOutsideWrites, control.SignsIncomplete)
	}
	faulted := read()
	if fault.Failed.Load() != 1 {
		t.Fatalf("the outside writes read failed %d times, want once", fault.Failed.Load())
	}
	if faulted.OutsideWrites != nil || faulted.FoldedOutsideWrites != nil || faulted.child(t, started) != nil || !faulted.SignsIncomplete {
		t.Errorf("faulted: spans %+v, folded %+v, started child's %+v, signs_incomplete %t; want null everywhere and true",
			faulted.OutsideWrites, faulted.FoldedOutsideWrites, faulted.child(t, started), faulted.SignsIncomplete)
	}
	for _, child := range faulted.ChildIssues {
		if child.Key == started && (child.Omitted != nil || !strings.Contains(string(child.Runs), "worker-started")) {
			t.Errorf("faulted: the started child's runs are %s and its omitted_outside_writes %v, want the runs still read and null",
				child.Runs, child.Omitted)
		}
	}
}

func TestIssueTimelineOutsideWritesAreNotReadWhereTheChildrensRunsWereNot(t *testing.T) {
	t.Parallel()
	fault := &apitest.FailingStatement{Marker: "ranked_groups", Passes: 1}
	recorder := &apitest.FailingStatement{Marker: "/* timeline outside writes */", Passes: 1 << 30}
	tour := testserver.NewRouteTourTracing(t, multitracer.New(fault, recorder))
	root := tour.Issue(t)
	started, _ := writeTimelineChildren(t, tour, root)
	writer := uuid.NewString()
	writeAsSession(t, tour, started, "comment.created", writer, "", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour))

	read := func() timelineOutsideAnswer {
		t.Helper()
		return timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	}
	control := read()
	if fault.Failed.Load() != 0 || len(control.child(t, started)) != 1 || recorder.Asked.Load() != 1 {
		t.Fatalf("control: %d failed reads, the started child's spans %+v, %d reads of the writes; want none, one span and one read",
			fault.Failed.Load(), control.child(t, started), recorder.Asked.Load())
	}
	faulted := read()
	if fault.Failed.Load() != 1 {
		t.Fatalf("the children's runs read failed %d times, want once", fault.Failed.Load())
	}
	if faulted.OutsideWrites != nil || faulted.FoldedOutsideWrites != nil || faulted.child(t, started) != nil ||
		!faulted.SignsIncomplete || recorder.Asked.Load() != 1 {
		t.Errorf("faulted: spans %+v, folded %+v, started child's %+v, signs_incomplete %t and %d reads of the writes in all; "+
			"want null everywhere, true and no second read", faulted.OutsideWrites, faulted.FoldedOutsideWrites,
			faulted.child(t, started), faulted.SignsIncomplete, recorder.Asked.Load())
	}
}
