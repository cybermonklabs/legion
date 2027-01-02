//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	Omitted       *int                  `json:"omitted_outside_writes"`
	ChildIssues   []struct {
		Key           string                `json:"key"`
		OutsideWrites []timelineOutsideSpan `json:"outside_writes"`
		Omitted       *int                  `json:"omitted_outside_writes"`
		Runs          json.RawMessage       `json:"runs"`
	} `json:"child_issues"`
	FoldedOutsideWrites []timelineOutsideSpan `json:"folded_outside_writes"`
	FoldedOmitted       *int                  `json:"omitted_folded_outside_writes"`
	SignsIncomplete     bool                  `json:"signs_incomplete"`
}

func timelineCount(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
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
	outside, documents, terminal, named := uuid.NewString(), uuid.NewString(), uuid.NewString(), "outside-session-using-a-non-uuid-id"
	runner, childRunner, holder, titled := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()

	writeAsSession(t, tour, root.Key, "comment.created", outside, "Outside helper", start)
	writeAsSession(t, tour, root.Key, "comment.created", outside, "", start.Add(2*time.Hour-time.Second))
	writeAsSession(t, tour, root.Key, "comment.created", outside, "", start.Add(4*time.Hour-time.Second))
	writeAsSession(t, tour, root.Key, "comment.delivery", outside, "", start.Add(10*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.anchor_refreshed", outside, "", start.Add(12*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.created", terminal, "LEGION: legion daemon", start.Add(time.Hour))
	apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", `{"kind":"user","id":"alice"}`, `{}`, start.Add(5*time.Hour))
	apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", `{"kind":"session","id":"legion-daemon:`+tour.ProjectOf(t, root)+`"}`, `{}`, start.Add(5*time.Hour))
	apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", `{"kind":"system","id":"checks"}`, `{}`, start.Add(5*time.Hour))
	writeAsSession(t, tour, root.Key, "comment.created", named, "", start.Add(5*time.Hour+time.Minute))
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
		named + " untitled 5h1m0s-5h1m0s ×1",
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
	secret, crossing, recorder := uuid.NewString(), uuid.NewString(), uuid.NewString()
	writeAsSession(t, tour, hidden[0], "comment.created", secret, "Private helper", start)
	writeAsSession(t, tour, hidden[1], "comment.created", secret, "", start.Add(time.Minute))
	writeAsSession(t, tour, hidden[0], "comment.created", crossing, "Crossing helper", start.Add(2*time.Minute))
	writeAsSession(t, tour, root.Key, "comment.created", crossing, "", start.Add(3*time.Minute))
	apitest.InsertEventRow(t, tour.Database, root.Key, "result.recorded", `{"kind":"session","id":"`+recorder+`"}`,
		`{"issue":"`+hidden[0]+`"}`, start.Add(4*time.Minute))

	read := func(reader string) (timelineOutsideAnswer, string) {
		t.Helper()
		response := apitest.WantStatus(t, "read the timeline as "+reader, tour.Serve(timelineRequest(t, root.Key, reader)), http.StatusOK)
		return timelineOf[timelineOutsideAnswer](t, response), response.Body.String()
	}
	control, _ := read("alice")
	if got := control.child(t, hidden[0]); len(got) != 2 || len(control.FoldedOutsideWrites) != 1 || len(control.OutsideWrites) != 2 ||
		control.OutsideWrites[0].Title == nil || *control.OutsideWrites[0].Title != "Crossing helper" || control.OutsideWrites[1].Session != recorder {
		t.Fatalf("control: alice reads the started private child's spans %+v, folded spans %+v and the issue's spans %+v, "+
			"want two, one, and the crossing session's span with its title and the span of the session that recorded the private child's result",
			got, control.FoldedOutsideWrites, control.OutsideWrites)
	}
	answer, body := read("bob")
	if len(answer.ChildIssues) != 0 || answer.FoldedOutsideWrites == nil || len(answer.FoldedOutsideWrites) != 0 ||
		strings.Contains(body, secret) || strings.Contains(body, "Private helper") || answer.SignsIncomplete {
		t.Errorf("bob reads %d child rows, folded spans %+v, signs_incomplete %t and the private children's writer in the answer: %t; "+
			"want no row, an empty list, a complete answer and no trace of that writer",
			len(answer.ChildIssues), answer.FoldedOutsideWrites, answer.SignsIncomplete, strings.Contains(body, secret))
	}
	feed := apitest.WantStatus(t, "read the issue's event feed as bob", apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
		"/api/v2/issues/"+root.Key+"/events", nil, "bob"), http.StatusOK).Body.String()
	if got := answer.OutsideWrites; len(got) != 2 || got[0].Session != crossing || got[0].Title != nil || strings.Contains(body, "Crossing helper") ||
		got[1].Session != recorder || got[1].Title != nil || !strings.Contains(feed, recorder) {
		t.Errorf("bob reads the issue's spans %+v and the crossing session's title in the answer: %t, and his feed names the session "+
			"that recorded the private child's result: %t; want the crossing session's span without the title of a session he does "+
			"not see, and the recorder's span, as his feed shows that result with its actor", got,
			strings.Contains(body, "Crossing helper"), strings.Contains(feed, recorder))
	}
}

// A reader is shown an agent, and its title with it, as a full member where no private project hides it, and as a member of
// named projects where it is theirs. An agent reads what its person reads, and itself.
func TestIssueTimelineOutsideWritesTitleEachSessionThatTheReaderSees(t *testing.T) {
	t.Parallel()
	const dave = "dave@d.example"
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Three agents write here", "What they do.").Key
	apitest.CreateInteractionIssue(t, rig.Handler, apitest.PrivateTestProject, "A private issue", "Who reads it.")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, dave, "restricted", apitest.BrokerTestProject)
	start := apitest.DatabaseClock(t, rig.Database).Add(-time.Hour)
	words := map[string]string{}
	for index, agent := range []struct{ name, person, project string }{
		{"dave's", dave, apitest.BrokerTestProject},
		{"bob's", "bob", apitest.BrokerTestProject},
		{"the private project's", "alice", apitest.PrivateTestProject},
	} {
		session := "session-" + strconv.Itoa(index)
		words[session] = agent.name
		apitest.InsertEventRow(t, rig.Database, issue, "comment.created", `{"kind":"session","id":"`+session+`","origin":{"session_title":"Helper"}}`, `{}`, start)
		apitest.SeedSession(t, rig.Database, session, agent.project)
		apitest.SeedExec(t, rig.Database, "the person of "+session, `insert into session_owners (session_id, login) values ($1, $2)`, session, agent.person)
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, apitest.PrivateTestProject)

	require := func(reader string, response *httptest.ResponseRecorder, want ...string) {
		t.Helper()
		answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline as "+reader, response, http.StatusOK))
		var titled []string
		for _, span := range answer.OutsideWrites {
			if span.Title != nil {
				titled = append(titled, words[span.Session])
			}
		}
		slices.Sort(titled)
		if slices.Sort(want); len(answer.OutsideWrites) != len(words) || !slices.Equal(titled, want) {
			t.Errorf("%s reads the titles of %q among %d sessions, want %q among %d", reader, titled, len(answer.OutsideWrites), want, len(words))
		}
	}
	for reader, want := range map[string][]string{
		"alice": {"bob's", "dave's", "the private project's"}, "bob": {"bob's", "dave's"}, dave: {"dave's"},
	} {
		require(reader, rig.Serve(timelineRequest(t, issue, reader)), want...)
	}
	path := "/api/v2/issues/" + issue + "?exclude=artifacts&include=timeline"
	require("an agent of bob", rig.AgentOf(t, "bob", apitest.BrokerTestProject)(http.MethodGet, path, nil), "bob's", "dave's")
	require("dave's agent", rig.Agent(t, "session-0", dave, "the-token-of-daves-agent")(http.MethodGet, path, nil), "dave's")
}

// The issue's event feed shows the reader as Dispatch the actor of a workflow or document event
// that names a project the reader does not see; the timeline takes no write from such an event,
// in either world in which a reader does not see a project: a private one, and a public one that a
// restricted member is not listed on.
func TestIssueTimelineOutsideWritesTakeNoWriteWhoseActorTheFeedShowsAsDispatch(t *testing.T) {
	t.Parallel()
	scoped := []string{"workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "plan.recorded",
		"artifact.created", "artifact.renamed", "artifact.removed", "artifact.version"}
	for _, world := range []struct{ name, reader string }{{"private", "bob"}, {"unlisted", apitest.SightRestricted}} {
		t.Run(world.name, func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t)
			root := tour.Issue(t)
			foreign := tour.Project(t)
			if world.reader == "bob" {
				testserver.MakeDependencyNoticeProjectPrivate(t, tour, foreign)
			} else {
				testserver.SeedMember(t, tour.Database, *api.ServerDepsForTest(tour.Served), world.reader, "restricted", tour.ProjectOf(t, root))
			}
			start := apitest.DatabaseClock(t, tour.Database).Add(-24 * time.Hour).Truncate(time.Second)
			writers := map[string]string{}
			for i, kind := range scoped {
				session := uuid.NewString()
				writers[session] = kind
				actor := fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, session, foreign)
				at := start.Add(time.Duration(i) * time.Hour)
				apitest.InsertEventRow(t, tour.Database, root.Key, kind, actor, `{}`, at)
				apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", actor, `{}`, at.Add(time.Minute))
			}
			feed := func(reader string) map[string]string {
				t.Helper()
				response := apitest.WantStatus(t, "read the issue's event feed as "+reader, apitest.DispatchRequest(t, tour.Handler,
					http.MethodGet, "/api/v2/issues/"+root.Key+"/events?limit=100", nil, reader), http.StatusOK)
				var page struct {
					Items []struct {
						Type  string `json:"type"`
						Actor struct {
							Kind string `json:"kind"`
							ID   string `json:"id"`
						} `json:"actor"`
					} `json:"items"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
					t.Fatalf("decode the feed: %v: %s", err, response.Body)
				}
				actors := map[string]string{}
				for _, item := range page.Items {
					key := item.Type
					if key == "comment.created" {
						key += " " + item.Actor.ID
					}
					actors[key] = item.Actor.Kind + ":" + item.Actor.ID
				}
				return actors
			}
			spans := func(reader string) map[string]string {
				t.Helper()
				answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline as "+reader,
					tour.Serve(timelineRequest(t, root.Key, reader)), http.StatusOK))
				if answer.SignsIncomplete || len(answer.OutsideWrites) != len(scoped) {
					t.Fatalf("%s reads %d spans (signs_incomplete %t), want one for each of the %d sessions: %+v", reader,
						len(answer.OutsideWrites), answer.SignsIncomplete, len(scoped), answer.OutsideWrites)
				}
				got := map[string]string{}
				for _, span := range answer.OutsideWrites {
					got[writers[span.Session]] = fmt.Sprintf("%s ×%d", span.From.Sub(start)%time.Hour, span.Writes)
				}
				return got
			}
			shown, withheld := feed("alice"), feed(world.reader)
			control, answer := spans("alice"), spans(world.reader)
			for session, kind := range writers {
				wantControl := "0s ×2"
				if kind == model.PlanRecordedEventType {
					wantControl = "1m0s ×1"
				}
				if shown[kind] != "session:"+session || control[kind] != wantControl {
					t.Errorf("control: alice's feed shows the %s actor as %q and her timeline its session's span as %q; want the session "+
						"and %q", kind, shown[kind], control[kind], wantControl)
				}
				if comment := withheld["comment.created "+session]; withheld[kind] != "system:dispatch" || comment != "session:"+session ||
					answer[kind] != "1m0s ×1" {
					t.Errorf("%s's feed shows the %s actor as %q and the session's comment's as %q, and the timeline its session's span "+
						"as %q; want system:dispatch, the session, and a span of the session's comment alone", world.reader, kind,
						withheld[kind], comment, answer[kind])
				}
			}
		})
	}
}

// A title in Legion's form leaves its session out only for a reader who sees the session: to
// another, whose issue feed is the same whatever the session's title, the timeline is the same too.
func TestIssueTimelineOutsideWritesLeaveOutALegionTitledSessionOnlyWhereTheReaderSeesIt(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	private := tour.Project(t)
	testserver.MakeDependencyNoticeProjectPrivate(t, tour, private)
	hidden := apitest.CreateIssue(t, tour.Handler, map[string]string{"project": private, "title": "A private issue"}, "alice")
	session := uuid.NewString()
	at := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour)
	writeAsSession(t, tour, hidden.Key, "comment.created", session, "Legion implementer · "+hidden.Key, at)
	writeAsSession(t, tour, root.Key, "comment.created", session, "", at.Add(time.Minute))
	read := func(reader string) (string, string) {
		t.Helper()
		answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline as "+reader,
			tour.Serve(timelineRequest(t, root.Key, reader)), http.StatusOK))
		feed := apitest.WantStatus(t, "read the issue's event feed as "+reader, apitest.DispatchRequest(t, tour.Handler,
			http.MethodGet, "/api/v2/issues/"+root.Key+"/events", nil, reader), http.StatusOK).Body.String()
		var spans []string
		for _, span := range answer.OutsideWrites {
			spans = append(spans, fmt.Sprintf("%s titled %t ×%d", span.Session, span.Title != nil, span.Writes))
		}
		return fmt.Sprintf("%q signs_incomplete %t", spans, answer.SignsIncomplete), feed
	}
	if got, _ := read("alice"); got != `[] signs_incomplete false` {
		t.Errorf("alice, who sees the session, reads %s; want no span of a session with a title in Legion's form", got)
	}
	legion, legionFeed := read("bob")
	apitest.SeedExec(t, tour.Database, "give the session an ordinary title", `update session_titles set title = $2 where session_id = $1`,
		session, "An ordinary title")
	ordinary, ordinaryFeed := read("bob")
	want := fmt.Sprintf(`["%s titled false ×1"] signs_incomplete false`, session)
	if !strings.Contains(legionFeed, session) || legionFeed != ordinaryFeed || legion != want || ordinary != want {
		t.Errorf("bob's feed names the session: %t, and is the same under either title: %t; his timeline under the title in "+
			"Legion's form is %s and under an ordinary one %s; want %s under both", strings.Contains(legionFeed, session),
			legionFeed == ordinaryFeed, legion, ordinary, want)
	}
}

// A session's reply to a resolved thread appends comment.created and comment.reopened, both writes
// of their own elsewhere, in one transaction: one write.
func TestIssueTimelineOutsideWritesCountAReplyThatReopensAThreadOnce(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A reply reopens its thread", "before")
	root := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "root"}, "alice")
	apitest.WantStatus(t, "resolve the thread", apitest.PutCommentState(t, handler, root.ID, "resolved", "alice"), http.StatusOK)
	apitest.WantStatus(t, "reply as a session", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments",
		map[string]any{"body": "a reply", "reply_to": root.ID, "actor": apitest.SessionActor()}), http.StatusCreated)
	session := apitest.SessionActor()["id"].(string)
	created, reopened := apitest.EventWriters(t, handler, issue.Key, "comment.created"), apitest.EventWriters(t, handler, issue.Key, "comment.reopened")
	answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", apitest.DispatchRequest(t, handler,
		http.MethodGet, "/api/v2/issues/"+issue.Key+"?include=timeline", nil, "alice"), http.StatusOK))
	var writes []int
	for _, span := range answer.OutsideWrites {
		if span.Session == session {
			writes = append(writes, span.Writes)
		}
	}
	if !slices.Contains(created, "session/"+session) || !slices.Equal(reopened, []string{"session/" + session}) ||
		answer.SignsIncomplete || !slices.Equal(writes, []int{1}) {
		t.Errorf("comment.created by %q and comment.reopened by %q; the session's spans count %v writes (signs_incomplete %t); "+
			"want both events by session/%s and one span of 1 write", created, reopened, writes, answer.SignsIncomplete, session)
	}
}

// One edit of a document is one write, whatever events Dispatch adds to it: an edit that moves an
// ask's anchor also writes an ask.anchor_refreshed as the editing session.
func TestIssueTimelineOutsideWritesCountAnEditThatMovesAnAskOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAnchorRig(t, testserver.TestServerOptions{}, apitest.AnchorEventSpec)
	rig.Ask(t, "Is beta right?", "beta")
	before := apitest.LastEventID(t, rig.Database)
	apitest.WantStatus(t, "edit the anchored text as a session", apitest.SessionRequest(t, rig.Handler, http.MethodPost,
		"/api/v2/artifacts/"+rig.Spec+"/edits", map[string]any{"actor": apitest.SessionActor(),
			"ops": []map[string]string{{"op": "replace", "find": "beta", "with": "different"}}}), http.StatusOK)
	var session string
	var types []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select min(actor->>'id'), array_agg(type order by id) from events
		where issue_key = $1 and id > $2 and actor->>'kind' = 'session'`, rig.Key, before).Scan(&session, &types); err != nil {
		t.Fatalf("read the edit's events: %v", err)
	}
	answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", apitest.DispatchRequest(t, rig.Handler,
		http.MethodGet, "/api/v2/issues/"+rig.Key+"?include=timeline", nil, "alice"), http.StatusOK))
	var writes []int
	for _, span := range answer.OutsideWrites {
		if span.Session == session {
			writes = append(writes, span.Writes)
		}
	}
	if !slices.Contains(types, "ask.anchor_refreshed") || answer.SignsIncomplete || !slices.Equal(writes, []int{1}) {
		t.Errorf("the edit wrote %q as the session %s; the timeline's spans of the session count %v writes (signs_incomplete %t); "+
			"want an ask.anchor_refreshed among the events, and one span of 1 write", types, session, writes, answer.SignsIncomplete)
	}
}

// Dispatch carries a session's approval to a version that restores the approved text, under the
// session's actor, in another's write. The carry copies an approval of the same document, so it
// adds a write to a session that already wrote on the issue, and gives a row to no other.
func TestIssueTimelineOutsideWritesGiveACarriedApprovalToTheSessionThatApproved(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A session's approval is carried", apitest.RestoreSpec)
	plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne.\n").Artifact.ID
	apitest.WantStatus(t, "approve the plan as a session", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+plan+"/plan-reviews", map[string]any{"actor": apitest.SessionActor(), "version": 1}), http.StatusCreated)
	session := apitest.SessionActor()["id"].(string)
	spans := func() string {
		t.Helper()
		answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", apitest.DispatchRequest(t, handler,
			http.MethodGet, "/api/v2/issues/"+issue.Key+"?include=timeline", nil, "alice"), http.StatusOK))
		var got []string
		for _, span := range answer.OutsideWrites {
			got = append(got, fmt.Sprintf("%s ×%d", span.Session, span.Writes))
		}
		return fmt.Sprintf("%q signs_incomplete %t", got, answer.SignsIncomplete)
	}
	approved := spans()
	for version, edit := range []map[string]string{apitest.ReplaceOp("One.", "Two."), apitest.ReplaceOp("Two.", "One.")} {
		apitest.WantStatus(t, "edit the plan as alice", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+plan+"/edits",
			map[string]any{"ops": []map[string]string{edit}}, "alice"), http.StatusOK)
		apitest.WaitForArtifactVersion(t, handler, plan, version+2)
	}
	approvals := apitest.EventWriters(t, handler, issue.Key, "artifact.approved")
	carried := spans()
	if !slices.Equal(approvals, []string{"session/" + session, "session/" + session}) ||
		approved != fmt.Sprintf(`["%s ×1"] signs_incomplete false`, session) || carried != fmt.Sprintf(`["%s ×2"] signs_incomplete false`, session) {
		t.Errorf("artifact.approved by %q; the spans after the approval %s and after alice restored the text %s; want the "+
			"approval and its carry by session/%s, one write of it, and then two in the same row", approvals, approved, carried, session)
	}
}

// The events of one transaction share its time and are one write: a reply that reopens a thread
// appends comment.created and comment.reopened. An event that Dispatch adds for a write made on
// another issue or in an earlier transaction is none, though it names the session.
func TestIssueTimelineOutsideWritesCountOneWriteForATransactionAndNoneForAnEventDispatchAddsLater(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	session := uuid.NewString()
	start := apitest.DatabaseClock(t, tour.Database).Add(-time.Hour).Truncate(time.Second)
	writeAsSession(t, tour, root.Key, "comment.created", session, "", start)
	writeAsSession(t, tour, root.Key, "comment.reopened", session, "", start)
	writeAsSession(t, tour, root.Key, contracts.DispatchChildStatus, session, "", start.Add(time.Minute))
	writeAsSession(t, tour, root.Key, "block.invalid", session, "", start.Add(2*time.Minute))
	writeAsSession(t, tour, root.Key, "issue.updated", session, "", start.Add(3*time.Minute))
	answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline",
		tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
	var got []string
	for _, span := range answer.OutsideWrites {
		got = append(got, fmt.Sprintf("%s %s-%s ×%d", span.Session, span.From.Sub(start), span.To.Sub(start), span.Writes))
	}
	if want := session + " 0s-3m0s ×2"; len(got) != 1 || got[0] != want || answer.SignsIncomplete {
		t.Errorf("outside writes %q (signs_incomplete %t), want %q: the reply and the issue update", got, answer.SignsIncomplete, want)
	}
}

// A session is a session whatever form the broker gives its id.
func TestIssueTimelineOutsideWritesTakeTheWritesOfASessionOfAnyName(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	root := rig.Issue(t, apitest.BrokerTestProject, "Outside writers on one issue", nil)
	named := "outside-session-using-a-non-uuid-id"
	sessions := []string{uuid.NewString(), named}
	for i, id := range sessions {
		token := fmt.Sprintf("outside-writer-%d", i)
		credential := apitest.LiveNamedToken(rig.Caller.Jkt)
		credential.Session = id
		credential.Projects = []string{apitest.BrokerTestProject}
		rig.Broker.Says(token, credential)
		apitest.WantStatus(t, "write a comment as "+id, rig.Send(t, token, http.MethodPost, "/api/v2/issues/"+root+"/comments",
			map[string]string{"body": fmt.Sprintf("A note from outside writer %d.", i)}), http.StatusCreated)
	}
	feed := apitest.WantStatus(t, "read the issue's event feed", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v2/issues/"+root+"/events", nil, "alice"), http.StatusOK).Body.String()
	answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", rig.Serve(timelineRequest(t, root, "alice")), http.StatusOK))
	var got []string
	for _, span := range answer.OutsideWrites {
		got = append(got, span.Session)
	}
	slices.Sort(got)
	slices.Sort(sessions)
	if !strings.Contains(feed, named) || !slices.Equal(got, sessions) || answer.SignsIncomplete {
		t.Errorf("the feed names %s: %t; the timeline's spans are of %q (signs_incomplete %t); want both sessions, as the feed names them",
			named, strings.Contains(feed, named), got, answer.SignsIncomplete)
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
	if faulted.OutsideWrites != nil || faulted.FoldedOutsideWrites != nil || faulted.child(t, started) != nil || !faulted.SignsIncomplete ||
		faulted.Omitted != nil || faulted.FoldedOmitted != nil {
		t.Errorf("faulted: spans %+v, folded %+v, started child's %+v, signs_incomplete %t, omitted %s and %s folded; want null everywhere and true",
			faulted.OutsideWrites, faulted.FoldedOutsideWrites, faulted.child(t, started), faulted.SignsIncomplete,
			timelineCount(faulted.Omitted), timelineCount(faulted.FoldedOmitted))
	}
	for _, child := range faulted.ChildIssues {
		if child.Key == started && (child.Omitted != nil || !strings.Contains(string(child.Runs), "worker-started")) {
			t.Errorf("faulted: the started child's runs are %s and its omitted_outside_writes %v, want the runs still read and null",
				child.Runs, child.Omitted)
		}
	}
}

// A lock that the read waits on until the budget runs out cuts the writes off by a real timeout
// of the database.
func TestIssueTimelineOutsideWritesThatADatabaseTimeoutCutOffCountNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	root := tour.Issue(t)
	started, finished := writeTimelineChildren(t, tour, root)
	start := apitest.DatabaseClock(t, tour.Database).Add(-1000 * time.Hour)
	writer := uuid.NewString()
	for i := range 201 {
		apitest.InsertEventRow(t, tour.Database, root.Key, "comment.created", fmt.Sprintf(`{"kind":"session","id":%q}`, writer), `{}`,
			start.Add(time.Duration(i)*3*time.Hour))
	}
	writeAsSession(t, tour, started, "comment.created", writer, "", start)
	writeAsSession(t, tour, finished, "comment.created", writer, "", start)
	writeTimelineReportedRun(t, tour, started, "worker-started", start, uuid.NewString())
	read := func() (timelineOutsideAnswer, string) {
		t.Helper()
		answer := timelineOf[timelineOutsideAnswer](t, apitest.WantStatus(t, "read the timeline", tour.Serve(timelineRequest(t, root.Key, "alice")), http.StatusOK))
		for _, child := range answer.ChildIssues {
			if child.Key == started && strings.Contains(string(child.Runs), "worker-started") {
				return answer, timelineCount(child.Omitted)
			}
		}
		t.Fatalf("the started child %s has no run of worker-started: %+v", started, answer.ChildIssues)
		return answer, ""
	}
	control, childOmitted := read()
	if control.SignsIncomplete || len(control.OutsideWrites) != 200 || timelineCount(control.Omitted) != "1" ||
		len(control.FoldedOutsideWrites) != 1 || timelineCount(control.FoldedOmitted) != "0" || childOmitted != "0" {
		t.Fatalf("control: signs_incomplete %t, %d spans with %s omitted, %d folded with %s omitted, the started child's %s omitted; "+
			"want a complete answer, 200 spans with 1 omitted, 1 folded with 0 omitted and 0", control.SignsIncomplete,
			len(control.OutsideWrites), timelineCount(control.Omitted), len(control.FoldedOutsideWrites),
			timelineCount(control.FoldedOmitted), childOmitted)
	}
	lock, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context())
	if _, err := lock.Exec(t.Context(), "lock table public.issue_sessions in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	faulted, childOmitted := read()
	if !faulted.SignsIncomplete || faulted.OutsideWrites != nil || faulted.FoldedOutsideWrites != nil || faulted.child(t, started) != nil ||
		faulted.Omitted != nil || faulted.FoldedOmitted != nil || childOmitted != "null" {
		t.Errorf("timed out: signs_incomplete %t, spans %+v with %s omitted, folded %+v with %s omitted, the started child's %+v with %s "+
			"omitted; want true, and null spans and null counts everywhere", faulted.SignsIncomplete, faulted.OutsideWrites,
			timelineCount(faulted.Omitted), faulted.FoldedOutsideWrites, timelineCount(faulted.FoldedOmitted), faulted.child(t, started),
			childOmitted)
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
		!faulted.SignsIncomplete || recorder.Asked.Load() != 1 || faulted.Omitted != nil || faulted.FoldedOmitted != nil {
		t.Errorf("faulted: spans %+v, folded %+v, started child's %+v, signs_incomplete %t, omitted %s and %s folded, and %d reads "+
			"of the writes in all; want null everywhere, true and no second read", faulted.OutsideWrites, faulted.FoldedOutsideWrites,
			faulted.child(t, started), faulted.SignsIncomplete, timelineCount(faulted.Omitted), timelineCount(faulted.FoldedOmitted),
			recorder.Asked.Load())
	}
}
