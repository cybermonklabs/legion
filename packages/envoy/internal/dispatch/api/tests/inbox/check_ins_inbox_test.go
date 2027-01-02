//go:build testhooks

package inbox_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var checkInInboxStart = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

const checkInInboxOutsider = "carol"

type checkInInboxRowMark struct {
	ID        string            `json:"id"`
	State     string            `json:"state"`
	NextDueAt *time.Time        `json:"next_due_at"`
	Mark      model.CheckInMark `json:"mark"`
	FromYou   *bool             `json:"from_you"`
}

func (m checkInInboxRowMark) String() string {
	return m.ID + " " + checkInJudged{State: m.State, NextDueAt: m.NextDueAt, Mark: m.Mark}.String()
}

type checkInIssueAnswer struct {
	CheckIn *checkInInboxRowMark `json:"check_in"`
}

type checkInInboxThread struct {
	ThreadID    string                `json:"thread_id"`
	Kind        string                `json:"kind"`
	Unread      bool                  `json:"unread"`
	DismissedAt *time.Time            `json:"dismissed_at"`
	Issue       *struct{ Key string } `json:"issue"`
	CheckIn     *checkInInboxRowMark  `json:"check_in"`
	Reply       checkInInboxReply     `json:"reply"`
	AgentReply  *checkInInboxReply    `json:"agent_reply"`
}

type checkInInboxReply struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Author        model.Actor     `json:"author"`
	FirstLine     string          `json:"first_line"`
	FirstLineTree json.RawMessage `json:"first_line_tree"`
}

type checkInInboxAnswer struct {
	Items []struct {
		Kind   string              `json:"kind"`
		Type   string              `json:"type"`
		At     string              `json:"at"`
		Thread *checkInInboxThread `json:"thread"`
		Labels []string            `json:"labels"`
	} `json:"items"`
	Counts struct {
		ThreadsUnread int `json:"threads_unread"`
	} `json:"counts"`
	Total *int `json:"total"`
}

func (answer checkInInboxAnswer) threads() (map[string]checkInInboxThread, []string) {
	rows := map[string]checkInInboxThread{}
	var kinds []string
	for _, item := range answer.Items {
		kind := item.Kind
		if item.Thread != nil && item.Thread.Kind == "agent" {
			kind = "agent"
		}
		kinds = append(kinds, kind)
		if item.Thread != nil {
			rows[item.Thread.ThreadID] = *item.Thread
		}
	}
	return rows, kinds
}

type checkInInbox struct {
	*testserver.AnswersFixture
	clock *clocktest.Fake
}

func newCheckInInbox(t *testing.T) checkInInbox {
	t.Helper()
	at := clocktest.New(checkInInboxStart)
	f := checkInInbox{testserver.NewAnswersFixtureWith(t, at, nil), at}
	for _, session := range []string{apitest.AnswersSession, apitest.AnswersOther} {
		f.Credit(t, apitest.AnswersActor(session))
	}
	return f
}

func (f checkInInbox) thread(t *testing.T, issue, as, body string) string {
	t.Helper()
	return f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, as)
}

func (f checkInInbox) post(t *testing.T, issue, thread, as string) {
	t.Helper()
	f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "An update from " + as + ".", "reply_to": thread}, as)
}

func (f checkInInbox) recordReminder(t *testing.T, issue, id string) {
	t.Helper()
	response := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/check-in/reminders", map[string]any{
		"actor":       apitest.AnswersActor(apitest.AnswersSession),
		"check_in_id": id,
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("record a reminder for %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
}

func (f checkInInbox) turnOn(t *testing.T, issue, thread, session, as string) checkInInboxRowMark {
	t.Helper()
	checkIn := f.change(t, issue, map[string]any{"thread_id": thread, "session_id": session}, as)
	if checkIn == nil || checkIn.ID == "" {
		t.Fatalf("%s turns on the check-in of %s in thread %s, but the response has no check-in ID: %+v", as, issue, thread, checkIn)
	}
	return *checkIn
}

func (f checkInInbox) change(t *testing.T, issue string, body map[string]any, as string) *checkInInboxRowMark {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"check_in": body}, as)
	if response.Code != http.StatusOK {
		t.Fatalf("%s patches the check-in of %s with %v: status=%d body=%s", as, issue, body, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[checkInIssueAnswer](t, response).CheckIn
}

func (f checkInInbox) inbox(t *testing.T, as string, query url.Values) (checkInInboxAnswer, string) {
	t.Helper()
	target := "/api/v2/me/inbox"
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, as)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, as, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[checkInInboxAnswer](t, response), response.Body.String()
}

var threadReads = []string{"/api/v1/me/replies", "/api/v2/me/threads"}

func (f checkInInbox) threadRows(t *testing.T, route, as, state string) (map[string]checkInInboxThread, string) {
	t.Helper()
	target := route + "?kind=reply,agent&state=" + state
	response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, as)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", target, as, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Rows  []checkInInboxThread `json:"rows"`
		Items []checkInInboxThread `json:"items"`
	}](t, response)
	rows := map[string]checkInInboxThread{}
	for _, row := range append(page.Rows, page.Items...) {
		rows[row.ThreadID] = row
	}
	return rows, response.Body.String()
}

func (f checkInInbox) project(t *testing.T) string {
	t.Helper()
	var project string
	if err := f.Database.Pool.QueryRow(t.Context(), `select project_key from issues where key = $1`, f.Issue).Scan(&project); err != nil {
		t.Fatalf("read the project of %s: %v", f.Issue, err)
	}
	return project
}

func (f checkInInbox) otherIssue(t *testing.T, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": f.project(t), "title": title, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func sortedKeys[V any](rows map[string]V) []string {
	keys := make([]string, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func sortedOf(values ...string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}

// TestTheCheckInsFilterListsTheThreadsWithACheckInThatThePersonTakesPartIn is c1's data: alice
// takes part in four threads, and three have her check-in: one paused, one with no agent post and
// one she dismissed. A fifth thread has bob's check-in, and alice takes no part in it. Each check-in
// has its own issue. The filter lists the three, and no ask and no conversation with an agent, which
// the plain Inbox lists.
func TestTheCheckInsFilterListsTheThreadsWithACheckInThatThePersonTakesPartIn(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	issue := f.Issue

	paused := f.thread(t, issue, "alice", "Report on the migration here.")
	f.turnOn(t, issue, paused, apitest.AnswersSession, "alice")
	f.post(t, issue, paused, apitest.AnswersSession)
	f.change(t, issue, map[string]any{"state": "paused"}, "alice")

	release := f.otherIssue(t, "The release")
	quiet := f.thread(t, release, "alice", "Report on the release here.")
	f.turnOn(t, release, quiet, apitest.AnswersSession, "alice")

	rollout := f.otherIssue(t, "The rollout")
	dismissed := f.thread(t, rollout, "alice", "Report on the rollout here.")
	f.turnOn(t, rollout, dismissed, apitest.AnswersSession, "alice")
	f.post(t, rollout, dismissed, apitest.AnswersSession)
	if got := testserver.DismissRows(t, f.Handler, f.Database, "alice", inbox.InboxDismissReplyPrefixForTest+dismissed); got != 1 {
		t.Fatalf("alice dismissed %d threads, want 1", got)
	}

	plain := f.thread(t, issue, "alice", "Which index does the read use?")
	f.post(t, issue, plain, "bob")

	cache := f.otherIssue(t, "The cache")
	others := f.thread(t, cache, "bob", "Report on the cache here.")
	f.turnOn(t, cache, others, apitest.AnswersOther, "bob")
	f.post(t, cache, others, apitest.AnswersOther)
	storetest.LetThreadRowsLackAPart(t, f.Database)
	storetest.PlantSnoozeAlone(t, f.Database, "alice", "comment", others)

	f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which store?", "asked_of": "alice",
		"options": []map[string]string{{"label": "Postgres"}, {"label": "SQLite"}},
	}, apitest.AnswersSession)
	root := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Can you look at the build?", "delivery": "btw"}, "alice")
	apitest.SeedExec(t, f.Database, "the session's reply to alice's message", apitest.WriteAgentReplyInsert,
		root, "session", apitest.AnswersSession, time.Now().UTC().Format(time.RFC3339Nano))

	all, _ := f.inbox(t, "alice", nil)
	if _, kinds := all.threads(); !slices.Contains(kinds, "ask") || !slices.Contains(kinds, "agent") {
		t.Fatalf("the Inbox's All list has entries of kinds %v, want an ask and a conversation with an agent beside the threads", kinds)
	}

	for _, state := range []string{"", "inbox"} {
		query := url.Values{"check_ins": {"true"}}
		if state != "" {
			query.Set("state", state)
		}
		got, body := f.inbox(t, "alice", query)
		rows, kinds := got.threads()
		if want := sortedOf(paused, quiet, dismissed); !slices.Equal(sortedKeys(rows), want) {
			t.Fatalf("the Check-ins filter (%s) lists threads %v, want %v (paused, no agent post, dismissed), and not %s (no check-in) or %s (bob's): %s",
				query.Encode(), sortedKeys(rows), want, plain, others, body)
		}
		for _, kind := range kinds {
			if kind != "thread" {
				t.Fatalf("the Check-ins filter (%s) lists entries of kinds %v, want threads alone", query.Encode(), kinds)
			}
		}
		if got.Total == nil || *got.Total != 3 {
			t.Fatalf("the Check-ins filter (%s) answers total %v, want 3", query.Encode(), got.Total)
		}
		for thread, row := range rows {
			if row.CheckIn == nil {
				t.Fatalf("thread %s carries no check-in: %+v", thread, row)
			}
		}
		if mark := rows[paused].CheckIn.Mark; mark.Kind != model.CheckInMarkPaused || rows[paused].CheckIn.State != "paused" || rows[paused].CheckIn.NextDueAt != nil {
			t.Fatalf("the paused thread's check-in is %+v, want state paused, mark paused and no next due time", rows[paused].CheckIn)
		}
		if rows[dismissed].DismissedAt == nil {
			t.Fatalf("the dismissed thread's row has no dismissed_at: %+v", rows[dismissed])
		}
	}
}

// TestAThreadRowCarriesTheNewestWriteOfAnAgentSession: after the session's two reports bob answers
// in the check-in's thread, so the row's reply is bob's and its agent_reply is the second report.
// A thread that no session wrote in has no agent_reply. Each read of thread rows says the same.
func TestAThreadRowCarriesTheNewestWriteOfAnAgentSession(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	issue := f.Issue
	checked := f.thread(t, issue, "alice", "Report on the migration here.")
	f.turnOn(t, issue, checked, apitest.AnswersSession, "alice")
	plain := f.thread(t, issue, "alice", "Which index does the read use?")
	f.post(t, issue, plain, "bob")
	report := func(body string) string {
		f.clock.Set(f.clock.Now().Add(time.Minute))
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body, "reply_to": checked}, apitest.AnswersSession)
	}
	report("The copy started.\nTwo tables are left.")
	second := report("The copy is done.\nThe index is next.")
	f.clock.Set(f.clock.Now().Add(time.Minute))
	f.post(t, issue, checked, "bob")

	check := func(read string, rows map[string]checkInInboxThread, body string) {
		t.Helper()
		row, listed := rows[checked]
		if !listed {
			t.Fatalf("%s lists no row of the check-in's thread %s: %s", read, checked, body)
		}
		if row.Reply.Author.Kind != "user" || row.Reply.FirstLine != "An update from bob." {
			t.Errorf("%s gives the check-in's thread the reply %+v, want bob's", read, row.Reply)
		}
		if read == "GET /api/v1/me/replies" {
			if row.AgentReply != nil || row.CheckIn == nil || row.CheckIn.FromYou != nil {
				t.Errorf("v1 returned a v2 field in %s", body)
			}
			return
		}
		if agent := row.AgentReply; agent == nil || agent.ID != second || agent.Kind != "reply" ||
			agent.Author.Kind != "session" || agent.Author.ID != apitest.AnswersSession || agent.FirstLine != "The copy is done." {
			t.Errorf("%s gives the check-in's thread the agent_reply %+v, want the session's second report %s: %s", read, agent, second, body)
		}
		if row, listed := rows[plain]; !listed || row.AgentReply != nil {
			t.Errorf("%s gives the thread that no session wrote in the row %+v (listed %t), want one with no agent_reply", read, row, listed)
		}
	}
	answer, body := f.inbox(t, "alice", nil)
	rows, _ := answer.threads()
	check("GET /api/v2/me/inbox", rows, body)
	for _, route := range threadReads {
		rows, body := f.threadRows(t, route, "alice", "inbox")
		check("GET "+route, rows, body)
	}
}

func TestInboxReplyPreviewsWithholdHiddenDaemonID(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	const private = "DAEMON"
	apitest.CreateInteractionIssue(t, f.Handler, private, "Private work", "Its spec.")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, private)
	thread := f.thread(t, f.Issue, checkInInboxOutsider, "Report here.")
	const sentence = "The checks are ready."
	comment := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"reply_to": thread, "body": sentence,
	}, apitest.AnswersSession)
	daemon := "legion-daemon:" + private
	apitest.SeedExec(t, f.Database, "give the visible reply its recorded daemon author",
		`update comments
		 set author = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text,
		                                 'act', jsonb_build_object('session', $2::text))
		 where id = $1::uuid`, comment, daemon, private)

	handler := f.Handler
	f.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Dispatch-Trees", "1")
		handler.ServeHTTP(w, r)
	})
	check := func(route string, row checkInInboxThread, body string) {
		t.Helper()
		if strings.Contains(body, private) {
			t.Errorf("%s names the hidden daemon's project", route)
		}
		if reply := row.Reply; reply.ID != comment || reply.Author.Kind != "system" || reply.Author.ID != "dispatch" ||
			reply.FirstLine != sentence || len(reply.FirstLineTree) == 0 {
			t.Fatalf("%s gives the outsider reply %+v, want the visible text and a system author", route, reply)
		}
		if route == "/api/v1/me/replies" {
			if row.AgentReply != nil {
				t.Errorf("v1 gives the outsider an agent_reply")
			}
			return
		}
		if agent := row.AgentReply; agent == nil || agent.ID != row.Reply.ID || agent.Author != row.Reply.Author ||
			agent.FirstLine != row.Reply.FirstLine || !bytes.Equal(agent.FirstLineTree, row.Reply.FirstLineTree) {
			t.Errorf("%s gives agent_reply %+v and reply %+v for the same post", route, agent, row.Reply)
		}
	}
	page, body := f.inbox(t, checkInInboxOutsider, nil)
	rows, _ := page.threads()
	check("/api/v2/me/inbox", rows[thread], body)
	for _, route := range threadReads {
		rows, body := f.threadRows(t, route, checkInInboxOutsider, "inbox")
		check(route, rows[thread], body)
	}
}

func TestInboxAgentReplyLeavesOutAnUnreadablePost(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	thread := f.thread(t, f.Issue, checkInInboxOutsider, "Report here.")
	mark := f.turnOn(t, f.Issue, thread, apitest.AnswersSession, "alice")
	visible := f.Write(t, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"reply_to": thread, "body": "The checks are ready.",
	}, apitest.AnswersSession)
	const private = "PRIVATE"
	const hiddenLine = "A confidential rollout decision."
	issue := apitest.CreateInteractionIssue(t, f.Handler, private, "Private work", "Its spec.").Key
	privateThread := f.thread(t, issue, "alice", "Private report here.")
	f.clock.Set(f.clock.Now().Add(time.Minute))
	hidden := f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"reply_to": privateThread,
		"body": checkinreport.Text(issue, checkinreport.Report{
			Overall: hiddenLine, FromYou: []string{"Approve this rollout."},
		}, nil),
	}, apitest.AnswersSession)
	apitest.SeedExec(t, f.Database, "plant a private report under the public check-in thread",
		`update comments set reply_to = $2::uuid, check_in_id = $3::uuid, check_in_due_at = $4 where id = $1::uuid`,
		hidden, thread, mark.ID, f.clock.Now())
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, private)

	open := func(comment string, want int) {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/comments/"+comment, nil, checkInInboxOutsider)
		apitest.RequireGateStatus(t, response, want)
	}
	open(visible, http.StatusOK)
	open(hidden, http.StatusNotFound)

	handler := f.Handler
	f.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Dispatch-Trees", "1")
		handler.ServeHTTP(w, r)
	})
	check := func(route string, row checkInInboxThread, body string) {
		t.Helper()
		if row.AgentReply == nil || row.AgentReply.ID != visible || len(row.AgentReply.FirstLineTree) == 0 {
			t.Errorf("%s agent_reply = %+v, want readable post %s with its tree", route, row.AgentReply, visible)
		}
		if row.CheckIn == nil || row.CheckIn.FromYou == nil || *row.CheckIn.FromYou {
			t.Errorf("%s uses an unreadable post as the check-in's form", route)
		}
		if strings.Contains(body, hidden) || strings.Contains(body, hiddenLine) {
			t.Errorf("%s shows the unreadable post's id or text", route)
		}
	}
	page, body := f.inbox(t, checkInInboxOutsider, url.Values{"check_ins": {"true"}})
	rows, _ := page.threads()
	check("/api/v2/me/inbox", rows[thread], body)
	rows, body = f.threadRows(t, "/api/v2/me/threads", checkInInboxOutsider, "inbox")
	check("/api/v2/me/threads", rows[thread], body)
}

func TestInboxCheckInsSayWhetherTheLatestReportNeedsTheReader(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, _ := testserver.TracedIssueReadOptions(t, counter)
	at := clocktest.New(checkInInboxStart)
	options.Clock = at
	f := checkInInbox{testserver.NewAnswersFixtureServing(t, options), at}
	f.Credit(t, apitest.AnswersActor(apitest.AnswersSession))

	read := func() (map[string]checkInInboxThread, int) {
		t.Helper()
		response := apitest.CountedGet(t, f.Handler, "/api/v2/me/inbox?check_ins=true")
		apitest.RequireGateStatus(t, response, http.StatusOK)
		rows, _ := apitest.DecodeBody[checkInInboxAnswer](t, response).threads()
		trips, batched := counter.TakeBatched()
		lookups := 0
		for _, statement := range append(trips, batched...) {
			lookups += strings.Count(statement, "as report_candidates")
		}
		return rows, lookups
	}
	comment := func(issue, thread, fromYou string) string {
		t.Helper()
		body := "The checks are ready.\n\n**Finished:** nothing new\n\n**Doing:** nothing\n\n" +
			"**Blocked:** nothing\n\n**From you:** " + fromYou
		if _, err := checkinreport.Parse(body); err != nil {
			t.Fatalf("parse the test report: %v", err)
		}
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"reply_to": thread,
			"body":     body,
		}, apitest.AnswersSession)
	}
	report := func(issue, thread, checkIn, fromYou string, interval int) string {
		t.Helper()
		id := comment(issue, thread, fromYou)
		f.clock.Set(f.clock.Now().Add(time.Second))
		apitest.SeedExec(t, f.Database, "mark the comment as a report for its due time",
			`update comments set check_in_id = $1::uuid, check_in_due_at = $2 where id = $3::uuid`,
			checkIn, checkInInboxStart.Add(time.Duration(interval)*time.Hour), id)
		return id
	}

	noReport := f.thread(t, f.Issue, "alice", "Report here.")
	checkIn := f.turnOn(t, f.Issue, noReport, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, noReport, "bob")
	_, oneLookup := read()
	cases := []struct {
		name, item string
		want       bool
	}{
		{"A real item", "Approve the rollout.", true},
		{"An empty item", "tbd", false},
		{"Nothing now", "Nothing now.", false},
		{"Nothing now with context", "Nothing now. I will ask for approval after the trial.", false},
		{"Nothing now with an exclamation", "Nothing now! I will ask after the trial.", false},
		{"Nothing now with a clause", "Nothing now; a merge will be needed later.", false},
		{"An item after a placeholder", "\n\n- Nothing now.\n- Approve the rollout.", true},
		{"A deleted newest report", "Approve the rollout.", true},
		{"An ordinary reply after the report", "Approve the rollout.", true},
		{"A newer report with an earlier due time", "Approve the rollout.", false},
		{"The latest report clears an older request", "Nothing", false},
	}
	want := map[string]bool{noReport: false}
	for _, test := range cases {
		issue := f.otherIssue(t, test.name)
		thread := f.thread(t, issue, "alice", "Report here.")
		checkIn := f.turnOn(t, issue, thread, apitest.AnswersSession, "alice")
		due := 2
		if test.name == "The latest report clears an older request" {
			report(issue, thread, checkIn.ID, "Approve the rollout.", 1)
		}
		report(issue, thread, checkIn.ID, test.item, due)
		switch test.name {
		case "A deleted newest report":
			newest := report(issue, thread, checkIn.ID, "Nothing", due+1)
			response := apitest.SessionRequest(t, f.Handler, http.MethodDelete, "/api/v2/comments/"+newest,
				map[string]any{"actor": apitest.AnswersActor(apitest.AnswersSession)})
			if response.Code != http.StatusOK {
				t.Fatalf("delete the latest report: status=%d body=%s", response.Code, response.Body.String())
			}
		case "An ordinary reply after the report":
			f.clock.Set(f.clock.Now().Add(time.Second))
			f.post(t, issue, thread, apitest.AnswersSession)
		case "A newer report with an earlier due time":
			report(issue, thread, checkIn.ID, "Nothing", due-1)
		}
		want[thread] = test.want
	}
	rows, manyLookups := read()
	if len(rows) != len(want) {
		t.Fatalf("Inbox lists %d rows, want %d", len(rows), len(want))
	}
	if oneLookup != 1 || manyLookups != 1 {
		t.Errorf("report lookups for one check-in: %d, for %d check-ins: %d, want one each",
			oneLookup, len(rows), manyLookups)
	}
	assertFlags := func(route string, rows map[string]checkInInboxThread) {
		t.Helper()
		for id, expected := range want {
			mark := rows[id].CheckIn
			if route == "/api/v1/me/replies" {
				if mark == nil || mark.FromYou != nil {
					t.Errorf("v1 check-in %s gives the v2 field from_you or omits the standing", id)
				}
				continue
			}
			if mark == nil || mark.FromYou == nil {
				t.Errorf("%s check-in %s omits from_you, want %t", route, id, expected)
			} else if *mark.FromYou != expected {
				t.Errorf("%s check-in %s: from_you = %t, want %t", route, id, *mark.FromYou, expected)
			}
		}
	}
	assertFlags("/api/v2/me/inbox", rows)
	for _, route := range threadReads {
		rows, _ := f.threadRows(t, route, "alice", "inbox")
		assertFlags(route, rows)
	}

	for _, earlierReport := range []bool{false, true} {
		issue := f.otherIssue(t, "Check-in with a full batch of ordinary updates")
		thread := f.thread(t, issue, "alice", "Report here.")
		f.turnOn(t, issue, thread, apitest.AnswersSession, "alice")
		if earlierReport {
			comment(issue, thread, "Approve the rollout.")
		}
		for range 8 {
			f.clock.Set(f.clock.Now().Add(time.Second))
			f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"reply_to": thread,
				"body":     "**Notes:** Still watching.\n\n**From you:** Nothing.",
			}, apitest.AnswersSession)
		}
		want[thread] = earlierReport
	}
	rows, fallbackLookups := read()
	if fallbackLookups != manyLookups+1 {
		t.Errorf("report lookups for two full batches: %d, want %d", fallbackLookups, manyLookups+1)
	}
	assertFlags("/api/v2/me/inbox", rows)
	for _, route := range threadReads {
		rows, _ := f.threadRows(t, route, "alice", "inbox")
		assertFlags(route, rows)
	}

	hidden := report(f.Issue, noReport, checkIn.ID, "Approve the private rollout.", 3)
	apitest.QmSetNodeVisibility(t, f.Database, graphstore.KindComment, hidden, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)

	visible, _ := f.inbox(t, "alice", url.Values{"check_ins": {"true"}, "issue": {f.Issue}})
	visibleRows, _ := visible.threads()
	if mark := visibleRows[noReport].CheckIn; mark == nil || mark.FromYou == nil || !*mark.FromYou {
		t.Error("the reader with access to the report did not get from_you = true")
	}
	if agent := visibleRows[noReport].AgentReply; agent == nil || agent.ID != hidden {
		t.Errorf("the reader with access gets agent_reply %+v, want the report", agent)
	}
	apitest.SeedExec(t, f.Database, "add the reader to the check-in's public thread",
		`insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
		 values (user_threads_login($1), $2::uuid, 'comment', $3, $4, now() - interval '1 day', now())`,
		checkInInboxOutsider, noReport, f.project(t), f.Issue)
	unseen, unseenBody := f.inbox(t, checkInInboxOutsider, url.Values{"check_ins": {"true"}, "issue": {f.Issue}})
	unseenRows, _ := unseen.threads()
	if mark := unseenRows[noReport].CheckIn; mark == nil || mark.FromYou == nil || *mark.FromYou {
		t.Error("the reader without access to the report did not get from_you = false")
	}
	if unseenRows[noReport].AgentReply != nil || strings.Contains(unseenBody, "private rollout") {
		t.Error("the reader without access got the hidden report preview")
	}
	for _, route := range threadReads {
		rows, body := f.threadRows(t, route, checkInInboxOutsider, "inbox")
		mark := rows[noReport].CheckIn
		if mark == nil || route == "/api/v1/me/replies" && mark.FromYou != nil ||
			route != "/api/v1/me/replies" && (mark.FromYou == nil || *mark.FromYou) {
			t.Errorf("%s: the reader without access got the wrong check-in flag", route)
		}
		if rows[noReport].AgentReply != nil || strings.Contains(body, "private rollout") {
			t.Errorf("%s: the reader without access got the hidden report preview", route)
		}
	}
}

func TestInboxCheckInFlagsFollowTheReadersLinkedAskStates(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, _ := testserver.TracedIssueReadOptions(t, counter)
	at := clocktest.New(checkInInboxStart)
	options.Clock = at
	f := checkInInbox{testserver.NewAnswersFixtureServing(t, options), at}
	f.Credit(t, apitest.AnswersActor(apitest.AnswersSession))
	question := func(issue, words string) string {
		return f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": words, "asked_of": "alice",
			"options": []map[string]string{{"label": "Go ahead"}, {"label": "Wait"}},
		}, apitest.AnswersSession)
	}
	answered := question(f.Issue, "Can the rollout go ahead?")
	apitest.AnswerAskV2(t, f.Handler, answered, "alice", map[string]any{"selected": []string{"Go ahead"}})
	resolved := question(f.Issue, "Is another note needed?")
	apitest.DeclineAskV2(t, f.Handler, resolved, "alice")
	open := question(f.Issue, "Who will review the rollout?")
	link := func(issue, id string) string {
		return "[the question](dispatch://" + issue + "/ask/" + id + ")"
	}

	const private = "HIDDEN"
	hiddenIssue := apitest.CreateInteractionIssue(t, f.Handler, private, "Private review", "Its spec.").Key
	hidden := question(hiddenIssue, "Can this review start?")
	apitest.DeclineAskV2(t, f.Handler, hidden, "alice")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, private)
	missing := "de9ea42f-26fe-474e-9591-dc86eb71d552"
	for _, id := range []string{hidden, missing} {
		answer := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/asks/"+id, nil, checkInInboxOutsider)
		apitest.RequireGateStatus(t, answer, http.StatusNotFound)
	}

	read := func(login, target string) (map[string]checkInInboxThread, int) {
		t.Helper()
		handler := f.Handler
		if login != "alice" {
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("X-Dispatch-User", login)
				f.Handler.ServeHTTP(w, r)
			})
		}
		answer := apitest.CountedGet(t, handler, target)
		apitest.RequireGateStatus(t, answer, http.StatusOK)
		trips, batch := counter.TakeBatched()
		statements := len(batch)
		for _, sql := range trips {
			if !strings.HasPrefix(sql, "begin ") && !strings.HasPrefix(sql, "batch of ") &&
				sql != "rollback" && sql != "commit" && sql != "select pg_export_snapshot()" {
				statements++
			}
		}
		if strings.HasPrefix(target, "/api/v2/me/inbox") {
			rows, _ := apitest.DecodeBody[checkInInboxAnswer](t, answer).threads()
			return rows, statements
		}
		page := apitest.DecodeBody[struct {
			Rows  []checkInInboxThread `json:"rows"`
			Items []checkInInboxThread `json:"items"`
		}](t, answer)
		rows := make(map[string]checkInInboxThread)
		for _, row := range append(page.Rows, page.Items...) {
			rows[row.ThreadID] = row
		}
		return rows, statements
	}
	seed := func(title, item string) string {
		t.Helper()
		issue := f.otherIssue(t, title)
		thread := f.thread(t, issue, "alice", "Report on the rollout here.")
		checkIn := f.turnOn(t, issue, thread, apitest.AnswersSession, "alice")
		body := checkinreport.Text(issue, checkinreport.Report{
			Overall: "The checks are ready.", FromYou: []string{item},
		}, nil)
		id := f.Write(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"reply_to": thread, "body": body,
		}, apitest.AnswersSession)
		apitest.SeedExec(t, f.Database, "make this comment a report for the check-in",
			`update comments set check_in_id = $1::uuid, check_in_due_at = $2 where id = $3::uuid`,
			checkIn.ID, checkInInboxStart.Add(2*time.Hour), id)
		return thread
	}
	assertFlag := func(route string, rows map[string]checkInInboxThread, id string, want bool) {
		t.Helper()
		mark := rows[id].CheckIn
		if mark == nil || mark.FromYou == nil {
			t.Errorf("%s omits from_you for %s, want %t", route, id, want)
		} else if *mark.FromYou != want {
			t.Errorf("%s from_you for %s = %t, want %t", route, id, *mark.FromYou, want)
		}
	}
	unlinked := seed("One request without a link", "Approve the rollout.")
	const target = "/api/v2/me/inbox?check_ins=true"
	one, noLinks := read("alice", target)
	assertFlag(target, one, unlinked, true)
	ended := seed("Both asks ended", "Review "+link(f.Issue, answered)+" and "+link(f.Issue, resolved)+".")
	_, oneLinked := read("alice", target)
	mixed := seed("One ask is still open", "Review "+link(f.Issue, answered)+" and "+link(f.Issue, open)+".")
	nothing := seed("Something may be asked later", "Nothing now. I will ask for approval after the trial.")
	privateLink := seed("A link into a private project", "Review "+link(hiddenIssue, hidden)+".")
	unknownLink := seed("A link to a missing question", "Review "+link(hiddenIssue, missing)+".")
	for _, thread := range []string{privateLink, unknownLink} {
		apitest.SeedExec(t, f.Database, "add a reader to the public check-in thread",
			`insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
			 select user_threads_login($1), thread_id, kind, project_key, issue_key, read_through, replied_at
			 from user_threads where login = user_threads_login('alice') and thread_id = $2::uuid`,
			checkInInboxOutsider, thread)
	}
	for _, route := range []string{target, "/api/v2/me/threads"} {
		if route != target {
			route += "?kind=reply&state=inbox"
		}
		rows, manyLinked := read("alice", route)
		for id, want := range map[string]bool{
			unlinked: true, ended: false, mixed: true, nothing: false, privateLink: false, unknownLink: true,
		} {
			assertFlag(route, rows, id, want)
		}
		if route == target {
			t.Logf("Inbox SQL statements: no links=%d, one linked report=%d, many linked reports=%d", noLinks, oneLinked, manyLinked)
			if oneLinked != noLinks+1 || manyLinked != oneLinked {
				t.Errorf("want one extra statement for all links on each Inbox page")
			}
		}
		unseen, _ := read(checkInInboxOutsider, route)
		assertFlag(route, unseen, privateLink, true)
		assertFlag(route, unseen, unknownLink, true)
	}
	apitest.DeclineAskV2(t, f.Handler, open, "alice")
	after, _ := read("alice", target)
	assertFlag(target, after, mixed, false)
}

// TestCheckInsOfAnIssueShowOnlyThreadsTheReaderSees: carol, who cannot see the private project
// of a thread, learns nothing of its check-in from the issue's check-in, from the Check-ins filter
// for the issue, from the filter of her own threads, or from the thread reads Done takes its rows
// from, though a row of hers names the thread.
func TestCheckInsOfAnIssueShowOnlyThreadsTheReaderSees(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	thread := f.thread(t, f.Issue, "alice", "Report on the deploy here.")
	checkIn := f.turnOn(t, f.Issue, thread, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, thread, apitest.AnswersSession)
	project := f.project(t)
	apitest.SeedExec(t, f.Database, "carol's place in the thread", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
		values (user_threads_login($1), $2::uuid, 'comment', $3, $4, now() - interval '1 day', now())`,
		checkInInboxOutsider, thread, project, f.Issue)
	for _, query := range []url.Values{{"check_ins": {"true"}}, {"check_ins": {"true"}, "issue": {f.Issue}}} {
		got, body := f.inbox(t, checkInInboxOutsider, query)
		if rows, _ := got.threads(); rows[thread].CheckIn == nil || !rows[thread].Unread {
			t.Fatalf("before the project is private, carol's Check-ins filter (%s) does not list the thread %s as unread: %s", query.Encode(), thread, body)
		}
	}
	for _, route := range threadReads {
		for _, state := range []string{"unread", inbox.MyRepliesStateInboxForTest} {
			if rows, body := f.threadRows(t, route, checkInInboxOutsider, state); rows[thread].CheckIn == nil || rows[thread].CheckIn.ID != checkIn.ID {
				t.Fatalf("before the project is private, carol's %s?state=%s does not carry the check-in %s on the thread %s: %s", route, state, checkIn.ID, thread, body)
			}
		}
	}
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, project)

	seen, body := f.inbox(t, "alice", url.Values{"check_ins": {"true"}, "issue": {f.Issue}})
	if rows, _ := seen.threads(); rows[thread].CheckIn == nil || rows[thread].CheckIn.ID != checkIn.ID {
		t.Fatalf("alice's Check-ins filter for %s does not list her check-in %s: %s", f.Issue, checkIn.ID, body)
	}
	target := "/api/v2/issues/" + f.Issue + "?include=check_in"
	own := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
	if own.Code != http.StatusOK {
		t.Fatalf("alice's read of %s's check-in: status=%d body=%s, want 200", f.Issue, own.Code, own.Body.String())
	}
	if held := apitest.DecodeBody[checkInIssueAnswer](t, own).CheckIn; held == nil || held.ID != checkIn.ID {
		t.Fatalf("alice's read of %s's check-in: got %+v, want %s", f.Issue, held, checkIn.ID)
	}

	hidden := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, checkInInboxOutsider)
	if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), apitest.AnswersSession) {
		t.Errorf("carol's read of %s's check-in: status=%d body=%s, want 404 that names no session", f.Issue, hidden.Code, hidden.Body.String())
	}
	for _, query := range []url.Values{
		{"check_ins": {"true"}, "issue": {f.Issue}},
		{"check_ins": {"true"}, "issue": {f.Issue}, "state": {"unread"}},
		{"check_ins": {"true"}},
		{"check_ins": {"true"}, "state": {"unread"}},
	} {
		got, body := f.inbox(t, checkInInboxOutsider, query)
		if len(got.Items) != 0 || strings.Contains(body, checkIn.ID) || strings.Contains(body, apitest.AnswersSession) || strings.Contains(body, thread) {
			t.Errorf("carol's Check-ins filter (%s) tells of the check-in: %s", query.Encode(), body)
		}
		if got.Counts.ThreadsUnread != 0 {
			t.Errorf("carol's Check-ins filter (%s) counts threads_unread %d, want 0", query.Encode(), got.Counts.ThreadsUnread)
		}
	}
	for _, route := range threadReads {
		for _, state := range []string{"unread", inbox.MyRepliesStateInboxForTest, inbox.MyRepliesStateDismissedForTest} {
			if _, body := f.threadRows(t, route, checkInInboxOutsider, state); strings.Contains(body, checkIn.ID) || strings.Contains(body, apitest.AnswersSession) || strings.Contains(body, thread) {
				t.Errorf("carol's %s?state=%s tells of the check-in: %s", route, state, body)
			}
		}
	}
}

// TestTheThreadReadsCarryAThreadsCheckInAsTheInboxDoes: GET /api/v1/me/replies, which Done reads,
// and GET /api/v2/me/threads answer on the row of a thread with a check-in the check_in that the
// Inbox's row of the thread answers, in each state: unread and inbox, then dismissed once alice
// dismissed the thread. The check-in is past its due time with no reminder, so a read judged by
// another clock answers another mark. A thread with no check-in carries none. A row without its
// check-in is of the type comment, so Done lists it under Threads and a write under its type
// misses it.
func TestTheThreadReadsCarryAThreadsCheckInAsTheInboxDoes(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	checked := f.thread(t, f.Issue, "alice", "Report on the migration here.")
	f.turnOn(t, f.Issue, checked, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, checked, apitest.AnswersSession)
	plain := f.thread(t, f.Issue, "alice", "Which index does the read use?")
	f.post(t, f.Issue, plain, "bob")
	missed := checkInInboxStart.Add(checkins.DefaultIntervalHours * time.Hour)
	f.clock.Set(missed.Add(checkins.NotRemindedAfter + time.Minute))

	got, body := f.inbox(t, "alice", url.Values{"check_ins": {"true"}})
	listed, _ := got.threads()
	want := listed[checked].CheckIn
	if want == nil || want.Mark.Kind != model.CheckInMarkNotReminded {
		t.Fatalf("the Check-ins filter answers the thread %s with check-in %v, want one not reminded: %s", checked, want, body)
	}
	read := func(state string) {
		t.Helper()
		for _, route := range threadReads {
			rows, body := f.threadRows(t, route, "alice", state)
			if row, held := rows[checked]; !held || row.CheckIn == nil || row.CheckIn.String() != want.String() {
				t.Errorf("%s?state=%s answers the thread %s with check-in %v, and the Inbox with %v: %s", route, state, checked, row.CheckIn, want, body)
			}
			if row, held := rows[plain]; !held || row.CheckIn != nil {
				t.Errorf("%s?state=%s answers the thread %s, which has no check-in, as %+v: %s", route, state, plain, row, body)
			}
		}
	}
	read("unread")
	read(inbox.MyRepliesStateInboxForTest)
	rows := []string{inbox.InboxDismissReplyPrefixForTest + checked, inbox.InboxDismissReplyPrefixForTest + plain}
	if dismissed := testserver.DismissRows(t, f.Handler, f.Database, "alice", rows...); dismissed != len(rows) {
		t.Fatalf("alice dismissed %d threads, want %d", dismissed, len(rows))
	}
	read(inbox.MyRepliesStateDismissedForTest)
}

func threadTypesBut(skipped string) map[string]any {
	types := []string{}
	for _, one := range []string{"question", "decision", "approval", "comment", "check-in", "message", "agent"} {
		if one != skipped {
			types = append(types, one)
		}
	}
	return map[string]any{"type": types}
}

// TestAWriteNarrowedByTypeTakesAThreadWithACheckInUnderCheckInAlone: a comment thread with a
// check-in is of the type check-in, which comment does not cover. So Mark all read and a dismissal
// under every other type leave alice's unread thread with a check-in as it is, and a write under
// check-in takes that thread alone; a removed check-in makes its thread a comment thread again.
func TestAWriteNarrowedByTypeTakesAThreadWithACheckInUnderCheckInAlone(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	checked := f.thread(t, f.Issue, "alice", "Report on the migration here.")
	f.turnOn(t, f.Issue, checked, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, checked, apitest.AnswersSession)
	plain := f.thread(t, f.Issue, "alice", "Which index does the read use?")
	f.post(t, f.Issue, plain, "bob")
	unread := func() []string {
		t.Helper()
		return apitest.UnreadThreads(t, f.Handler, "alice")
	}
	if got, want := unread(), sortedOf(checked, plain); !slices.Equal(got, want) {
		t.Fatalf("at the start, alice's unread threads are %v, want %v", got, want)
	}
	listed, body := f.inbox(t, "alice", url.Values{"check_ins": {"true"}, "state": {"unread"}})
	if rows, _ := listed.threads(); !slices.Equal(sortedKeys(rows), []string{checked}) || !rows[checked].Unread {
		t.Fatalf("the unread Check-ins filter lists %v, want the thread %s with a check-in alone: %s", sortedKeys(rows), checked, body)
	}
	f.clock.Set(time.Now())

	if marked := markedByType(t, f.Handler, "alice", f.clock.Now(), threadTypesBut("check-in")); marked != 1 {
		t.Fatalf("Mark all read under every type but check-in marked %d threads, want %s alone", marked, plain)
	}
	if got, want := unread(), []string{checked}; !slices.Equal(got, want) {
		t.Fatalf("after Mark all read under every type but check-in, alice's unread threads are %v, want %v", got, want)
	}
	if dismissed := dismissedByType(t, f.Handler, "alice", f.clock.Now(), threadTypesBut("check-in")); dismissed != 1 {
		t.Fatalf("a dismissal under every type but check-in took %d threads, want %s alone", dismissed, plain)
	}
	if got, want := apitest.ThreadsInState(t, f.Handler, "alice", inbox.MyRepliesStateInboxForTest), []string{checked}; !slices.Equal(got, want) {
		t.Fatalf("after the dismissal under every type but check-in, alice's Inbox holds %v, want %v", got, want)
	}

	if marked := markedByType(t, f.Handler, "alice", f.clock.Now(), map[string]any{"type": []string{"check-in"}}); marked != 1 {
		t.Fatalf("Mark all read under check-in marked %d threads, want %s", marked, checked)
	}
	if got := unread(); len(got) != 0 {
		t.Fatalf("after Mark all read under check-in, alice's unread threads are %v, want none", got)
	}
	if dismissed := dismissedByType(t, f.Handler, "alice", f.clock.Now(), map[string]any{"type": []string{"check-in"}}); dismissed != 1 {
		t.Fatalf("a dismissal under check-in took %d threads, want %s", dismissed, checked)
	}
	restore := map[string]any{"type": []string{"comment"}, "restore": true}
	if restored := dismissedByType(t, f.Handler, "alice", f.clock.Now(), restore); restored != 1 {
		t.Fatalf("a restore under comment put back %d threads, want %s alone", restored, plain)
	}

	f.change(t, f.Issue, nil, "alice")
	if restored := dismissedByType(t, f.Handler, "alice", f.clock.Now(), restore); restored != 1 {
		t.Fatalf("after the removal of its check-in, a restore under comment put back %d threads, want %s", restored, checked)
	}
	if got, want := apitest.ThreadsInState(t, f.Handler, "alice", inbox.MyRepliesStateInboxForTest), sortedOf(checked, plain); !slices.Equal(got, want) {
		t.Fatalf("after the restores, alice's Inbox holds %v, want %v", got, want)
	}
}

// TestAThreadRowCarriesItsCheckInMarkInAll: the All list carries check_in on the row of a thread
// with a check-in, judged by the check-in clock, and on no other row; a removed check-in leaves its
// row without one.
func TestAThreadRowCarriesItsCheckInMarkInAll(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	checked := f.thread(t, f.Issue, "alice", "Report on the migration here.")
	checkIn := f.turnOn(t, f.Issue, checked, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, checked, apitest.AnswersSession)
	plain := f.thread(t, f.Issue, "alice", "Which index does the read use?")
	f.post(t, f.Issue, plain, "bob")

	read := func(when string) checkInInboxRowMark {
		t.Helper()
		got, body := f.inbox(t, "alice", nil)
		rows, _ := got.threads()
		if _, held := rows[plain]; !held || rows[plain].CheckIn != nil {
			t.Fatalf("%s, the All list's row of %s, which has no check-in, is %+v: %s", when, plain, rows[plain], body)
		}
		row, held := rows[checked]
		if !held || row.CheckIn == nil {
			t.Fatalf("%s, the All list's row of %s carries no check-in: %s", when, checked, body)
		}
		return *row.CheckIn
	}
	due := checkInInboxStart.Add(2 * time.Hour)
	got := read("at the start")
	if got.ID != checkIn.ID || got.State != "active" || got.NextDueAt == nil || !got.NextDueAt.Equal(due) || got.Mark.Kind != "" {
		t.Fatalf("at the start, the row's check-in is %+v, want %s, active, due %s, and no mark", got, checkIn.ID, due)
	}

	f.clock.Set(due)
	f.recordReminder(t, f.Issue, checkIn.ID)
	got = read("after a reminder with no post")
	if got.Mark.Kind != model.CheckInMarkSilent || got.Mark.Since == nil || !got.Mark.Since.Equal(due) || got.NextDueAt == nil || !got.NextDueAt.Equal(due.Add(2*time.Hour)) {
		t.Fatalf("after a reminder with no post, the row's check-in is %+v (mark since %v), want silent since %s and due %s", got, got.Mark.Since, due, due.Add(2*time.Hour))
	}

	missed := due.Add(2 * time.Hour)
	f.clock.Set(missed.Add(checkins.NotRemindedAfter + time.Minute))
	got = read("past the next due time with no reminder")
	if got.Mark.Kind != model.CheckInMarkNotReminded || got.Mark.Since == nil || !got.Mark.Since.Equal(missed) {
		t.Fatalf("past the next due time with no reminder, the row's mark is %+v (since %v), want not_reminded since %s", got.Mark, got.Mark.Since, missed)
	}

	f.change(t, f.Issue, nil, "alice")
	all, body := f.inbox(t, "alice", nil)
	if rows, _ := all.threads(); rows[checked].CheckIn != nil {
		t.Fatalf("after the removal, the All list's row of %s carries check-in %+v: %s", checked, rows[checked].CheckIn, body)
	}
}

// TestACheckInOnAClosedIssueHasNoNextDueTime: a check-in whose issue is closed is not due, so its
// row answers next_due_at null in the All list and in the Check-ins filter for its issue, which lists
// no other issue's thread, while the active check-in of an open issue answers its due time in both.
func TestACheckInOnAClosedIssueHasNoNextDueTime(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	closed := f.otherIssue(t, "The release")
	open := f.thread(t, f.Issue, "alice", "Report on the migration here.")
	f.turnOn(t, f.Issue, open, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, open, apitest.AnswersSession)
	ending := f.thread(t, closed, "alice", "Report on the release here.")
	f.turnOn(t, closed, ending, apitest.AnswersSession, "alice")
	f.post(t, closed, ending, apitest.AnswersSession)
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}

	due := checkInInboxStart.Add(checkins.DefaultIntervalHours * time.Hour)
	for _, read := range []struct {
		name    string
		query   url.Values
		threads []string
	}{
		{"the All list", nil, []string{open, ending}},
		{"the Check-ins filter for " + f.Issue, url.Values{"check_ins": {"true"}, "issue": {f.Issue}}, []string{open}},
		{"the Check-ins filter for " + closed, url.Values{"check_ins": {"true"}, "issue": {closed}}, []string{ending}},
	} {
		got, body := f.inbox(t, "alice", read.query)
		rows, _ := got.threads()
		if listed, want := sortedKeys(rows), sortedOf(read.threads...); !slices.Equal(listed, want) {
			t.Fatalf("%s lists the threads %v, want %v: %s", read.name, listed, want, body)
		}
		for _, thread := range read.threads {
			row, held := rows[thread]
			if !held || row.CheckIn == nil {
				t.Fatalf("%s does not list the thread %s with its check-in: %s", read.name, thread, body)
			}
			if thread == open && (row.CheckIn.NextDueAt == nil || !row.CheckIn.NextDueAt.Equal(due)) {
				t.Errorf("%s answers the check-in of the open issue %s with next_due_at %v, want %s", read.name, f.Issue, row.CheckIn.NextDueAt, due)
			}
			if thread == ending && row.CheckIn.NextDueAt != nil {
				t.Errorf("%s answers the check-in of the closed issue %s with next_due_at %s, want null", read.name, closed, row.CheckIn.NextDueAt)
			}
		}
	}
}

type checkInJudged struct {
	State     string            `json:"state"`
	NextDueAt *time.Time        `json:"next_due_at"`
	Mark      model.CheckInMark `json:"mark"`
}

func (j checkInJudged) String() string {
	at := func(t *time.Time) string {
		if t == nil {
			return "null"
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	return j.State + " due " + at(j.NextDueAt) + " mark " + j.Mark.Kind + " since " + at(j.Mark.Since)
}

// TestAnInboxRowJudgesItsCheckInAsTheIssuesCheckInDoes: the Inbox's row of a thread answers the
// state, next due time and mark that GET /api/v2/issues/{key}?include=check_in answers for the
// same check-in at the same check-in clock, in the All list, in the Check-ins filter and in the Check-ins
// filter for its issue: an active check-in silent since a reminder and later not reminded, a paused
// one, and one whose issue is closed, each of its own issue. The active check-in has its own
// interval, not the default, so a row judged by the default interval differs. A person reads the
// mark in either place, so the two must not tell her different things.
func TestAnInboxRowJudgesItsCheckInAsTheIssuesCheckInDoes(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	pausedIssue := f.otherIssue(t, "The cache")
	closed := f.otherIssue(t, "The release")
	start := func(issue, body string) string {
		t.Helper()
		thread := f.thread(t, issue, "alice", body)
		id := f.turnOn(t, issue, thread, apitest.AnswersSession, "alice").ID
		f.post(t, issue, thread, apitest.AnswersSession)
		return id
	}
	silent := start(f.Issue, "Report on the migration here.")
	paused := start(pausedIssue, "Report on the cache here.")
	f.change(t, pausedIssue, map[string]any{"state": "paused"}, "alice")
	ended := start(closed, "Report on the release here.")
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}
	interval := 4 * time.Hour
	f.change(t, f.Issue, map[string]any{"interval_hours": int(interval / time.Hour)}, "alice")

	due := checkInInboxStart.Add(interval)
	f.clock.Set(due)
	f.recordReminder(t, f.Issue, silent)

	issues, ids := []string{f.Issue, pausedIssue, closed}, []string{silent, paused, ended}
	type checkInRead struct {
		name  string
		query url.Values
		ids   []string
	}
	listed := func() map[string]checkInJudged {
		t.Helper()
		judged := map[string]checkInJudged{}
		for _, issue := range issues {
			target := "/api/v2/issues/" + issue + "?include=check_in"
			response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
			}
			one := apitest.DecodeBody[struct {
				CheckIn *struct {
					ID string `json:"id"`
					checkInJudged
				} `json:"check_in"`
			}](t, response).CheckIn
			if one == nil {
				t.Fatalf("GET %s answers no check-in: %s", target, response.Body.String())
			}
			judged[one.ID] = one.checkInJudged
		}
		return judged
	}
	rowsOf := func(query url.Values) map[string]checkInJudged {
		t.Helper()
		got, _ := f.inbox(t, "alice", query)
		rows, _ := got.threads()
		judged := map[string]checkInJudged{}
		for _, row := range rows {
			if row.CheckIn != nil {
				judged[row.CheckIn.ID] = checkInJudged{State: row.CheckIn.State, NextDueAt: row.CheckIn.NextDueAt, Mark: row.CheckIn.Mark}
			}
		}
		return judged
	}
	missed := due.Add(interval)
	for _, at := range []struct {
		name  string
		clock time.Time
		marks map[string]string
	}{
		{"at the reminder", due, map[string]string{silent: model.CheckInMarkSilent, paused: model.CheckInMarkPaused, ended: ""}},
		{"past the next due time", missed.Add(checkins.NotRemindedAfter + time.Minute), map[string]string{silent: model.CheckInMarkNotReminded, paused: model.CheckInMarkPaused, ended: ""}},
	} {
		f.clock.Set(at.clock)
		want := listed()
		for id, kind := range at.marks {
			if one, held := want[id]; !held || one.Mark.Kind != kind || (id == silent) != (one.NextDueAt != nil) {
				t.Fatalf("%s, the issues' check-ins answer %s as %v, want mark %q and a next due time only for the active check-in of the open issue", at.name, id, one, kind)
			}
		}
		reads := []checkInRead{
			{"the All list", nil, ids},
			{"the Check-ins filter", url.Values{"check_ins": {"true"}}, ids},
		}
		for index, issue := range issues {
			reads = append(reads, checkInRead{"the Check-ins filter for " + issue, url.Values{"check_ins": {"true"}, "issue": {issue}}, ids[index : index+1]})
		}
		for _, read := range reads {
			got := rowsOf(read.query)
			for _, id := range read.ids {
				row, held := got[id]
				if !held {
					t.Fatalf("%s, %s has no row with check-in %s", at.name, read.name, id)
				}
				if row.String() != want[id].String() {
					t.Errorf("%s, %s judges check-in %s as %v, and the issue's check-in as %v", at.name, read.name, id, row, want[id])
				}
			}
		}
	}
}

// TestACheckInRowCarriesItsIssuesLabels: a thread with a check-in names the labels its issue
// carries under the Check-ins filter, in both states, as the plain Inbox names them.
func TestACheckInRowCarriesItsIssuesLabels(t *testing.T) {
	t.Parallel()
	f := newCheckInInbox(t)
	thread := f.thread(t, f.Issue, "alice", "Report on the deploy here.")
	f.turnOn(t, f.Issue, thread, apitest.AnswersSession, "alice")
	f.post(t, f.Issue, thread, apitest.AnswersSession)
	want := []string{"Frontend", "ops"}
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue,
		map[string]any{"labels": want}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("label %s: status=%d body=%s", f.Issue, response.Code, response.Body.String())
	}
	for _, query := range []url.Values{
		{"check_ins": {"true"}},
		{"check_ins": {"true"}, "state": {"unread"}},
		{"check_ins": {"true"}, "issue": {f.Issue}},
		{},
	} {
		got, body := f.inbox(t, "alice", query)
		var labels []string
		found := false
		for _, item := range got.Items {
			if item.Thread != nil && item.Thread.ThreadID == thread {
				found, labels = true, item.Labels
			}
		}
		if !found {
			t.Fatalf("the Inbox (%s) lists no entry of the check-in's thread %s: %s", query.Encode(), thread, body)
		}
		if !slices.Equal(labels, want) {
			t.Fatalf("the Inbox (%s) names labels %v for the check-in's thread, want %v: %s", query.Encode(), labels, want, body)
		}
	}
}
