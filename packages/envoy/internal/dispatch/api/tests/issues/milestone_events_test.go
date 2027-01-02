//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestMilestoneRecordLeavesTheIssueAsItWas(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	issue := rig.Issue.Key
	path := "/api/v2/issues/" + issue
	read := func() model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		return apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "read the issue", response, http.StatusOK))
	}
	before := read()
	other := apitest.CreateIssue(t, rig.Handler, map[string]any{
		"project": before.Project, "title": "An issue updated after work on the first issue", "force": true,
	}, "alice")
	if !other.UpdatedAt.After(before.UpdatedAt) {
		t.Fatalf("the second issue's updated_at %s must be after the first issue's %s", other.UpdatedAt, before.UpdatedAt)
	}
	listed := func(query string) []string {
		t.Helper()
		target := "/api/v2/projects/" + before.Project + "/issues?limit=50" + query
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "bob")
		page := apitest.DecodeBody[core.PageForTest[model.Issue]](t, apitest.WantStatus(t, "list the issues", response, http.StatusOK))
		keys := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			keys = append(keys, item.Key)
		}
		return keys
	}
	order := listed("")
	if len(order) != 2 || !slices.Contains(order, issue) || !slices.Contains(order, other.Key) {
		t.Fatalf("the initial issue list = %v, want %s and %s", order, issue, other.Key)
	}
	if got := listed("&unread=true"); !slices.Contains(got, issue) || !slices.Contains(got, other.Key) {
		t.Fatalf("before the read mark, the unread list = %v, want both issues", got)
	}
	mark := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks",
		map[string]any{"items": []map[string]any{{"kind": "issue", "id": issue, "last_read_seq": before.LastSeq}}}, "bob")
	apitest.WantStatus(t, "bob reads the issue", mark, http.StatusOK)
	wantRecent := []string{other.Key}
	recent := "&updated_from=" + url.QueryEscape(other.UpdatedAt.Format(time.RFC3339Nano))
	for _, query := range []string{"&unread=true", recent} {
		if got := listed(query); !slices.Equal(got, wantRecent) {
			t.Fatalf("initial issue list with %s = %v, want %v", query, got, wantRecent)
		}
	}

	write := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path, milestoneEventWrite(), "alice")
	apitest.WantStatus(t, "record the milestone", write, http.StatusOK)
	after := read()
	if after.LastSeq != before.LastSeq || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("milestone moved %s from last_seq %d, updated_at %s to %d, %s", issue, before.LastSeq, before.UpdatedAt, after.LastSeq, after.UpdatedAt)
	}
	if got := listed(""); !slices.Equal(got, order) {
		t.Errorf("milestone changed issue list order from %v to %v", order, got)
	}
	for _, query := range []string{"&unread=true", recent} {
		if got := listed(query); !slices.Equal(got, wantRecent) {
			t.Errorf("after the milestone, issue list with %s = %v, want %v", query, got, wantRecent)
		}
	}
	if log := apitest.IssueEventsOfType(t, rig.Handler, issue, model.MilestoneRecordedEventType); len(log) != 0 {
		t.Errorf("the issue log contains %d milestone events", len(log))
	}
	edit := map[string]any{"title": "Written after the milestone", "expected_sequence": before.LastSeq}
	patched := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path, edit, "alice")
	if patched.Code != http.StatusOK {
		t.Errorf("PATCH using sequence %d from before the milestone = %d %s, want 200", before.LastSeq, patched.Code, patched.Body.String())
		return
	}
	edit["title"] = "Written with a stale sequence"
	stale := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, path, edit, "alice")
	if code, _ := testserver.RefusalOf(t, stale); stale.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
		t.Fatalf("PATCH using sequence %d after an issue edit = %d %s, want 409 ISSUE_CHANGED", before.LastSeq, stale.Code, stale.Body.String())
	}
}

func TestMilestoneRecordReachesOpenFeedsOfItsIssueReaders(t *testing.T) {
	t.Parallel()
	checkOwnerlessRecordVisibility(t, model.MilestoneRecordedEventType, nil, func(t *testing.T, rig *testserver.PrivateProjectRig, project, issue string) apitest.RecordedEvent[model.MilestoneRecordedEventPayload] {
		t.Helper()
		token := "milestone-writer-" + project
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Session, answer.Projects = "ses_"+token, []string{project}
		rig.Broker.Says(token, answer)
		response := rig.Send(t, token, http.MethodPatch, "/api/v2/issues/"+issue, milestoneEventWrite())
		apitest.WantStatus(t, "record the milestone of "+issue, response, http.StatusOK)
		var stored apitest.RecordedEvent[model.MilestoneRecordedEventPayload]
		var actor, payload []byte
		if err := rig.Database.Pool.QueryRow(t.Context(), `select id, issue_key, seq, actor, notify, payload
			from events where type = 'milestone.recorded' and (issue_key = $1 or payload ->> 'issue' = $1)`, issue).
			Scan(&stored.ID, &stored.IssueKey, &stored.Seq, &actor, &stored.Notify, &payload); err != nil {
			t.Fatalf("read the stored milestone event: %v", err)
		}
		if err := json.Unmarshal(actor, &stored.Actor); err != nil {
			t.Fatalf("read the milestone actor: %v", err)
		}
		if err := json.Unmarshal(payload, &stored.Record); err != nil {
			t.Fatalf("read the milestone payload: %v", err)
		}
		var named struct {
			Issue string `json:"issue"`
		}
		if err := json.Unmarshal(payload, &named); err != nil {
			t.Fatalf("read the issue named by the milestone payload: %v", err)
		}
		if named.Issue != issue || stored.Record.ID != "first-eval" || stored.Record.Removed || stored.Actor.ID != answer.Session {
			t.Errorf("stored milestone = %+v with payload %s, want first-eval of %s by %s", stored, payload, issue, answer.Session)
		}
		return stored
	}, nil)
}

func TestMilestoneEventConcealsAForeignWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Relay: true})
	private := rig.Issue(t, apitest.PrivateTestProject, "The writer's private work", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "The public milestone", nil)
	rig.MakePrivate(t)
	apitest.WantStatus(t, "the scoped reader cannot see the writer's issue",
		rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusNotFound)
	apitest.WantStatus(t, "the approved reader can see the writer's issue",
		rig.Send(t, apitest.NamingToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusOK)

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=milestone-writer"
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, header).ServedBy(rig.Database).Read()
	}
	readers := []struct {
		token, wantKind, wantID string
		client                  *testserver.SocketClient
		after                   int64
	}{
		{token: apitest.ScopedToken, wantKind: "system", wantID: "dispatch"},
		{token: apitest.NamingToken, wantKind: "session", wantID: "session-hidden-writer"},
	}
	for index := range readers {
		reader := &readers[index]
		reader.client = dial(t, reader.token)
		reader.after = testserver.SubscribeEvents(t, reader.client, "events", nil)
	}

	writer := apitest.LiveNamedToken(rig.Caller.Jkt)
	writer.Session, writer.Projects = "session-hidden-writer", []string{apitest.PrivateTestProject}
	rig.Broker.Says(writer.Session, writer)
	path := "/api/v2/issues/" + public
	written := milestoneAnswer(t, "the foreign session writes the public milestone",
		rig.Send(t, writer.Session, http.MethodPatch, path, milestoneEventWrite()))
	if wrote := written.Change["first-eval"]; wrote.UpdatedBy.ID != writer.Session {
		t.Fatalf("milestone writer is %+v, want %s", wrote.UpdatedBy, writer.Session)
	}
	var id int64
	var writerProject string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id, actor->>'project' from events
		where type = 'milestone.recorded' and payload->>'issue' = $1`, public).Scan(&id, &writerProject); err != nil {
		t.Fatalf("read milestone event: %v", err)
	}
	if writerProject != apitest.PrivateTestProject {
		t.Fatalf("the stored writer belongs to %s, want %s", writerProject, apitest.PrivateTestProject)
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of the milestone writer control", nil)
	check := func(t *testing.T, who, kind, want string, actor model.Actor) {
		t.Helper()
		if actor.Kind != kind || actor.ID != want {
			t.Errorf("reader %s gets writer %+v, want %s/%s", who, actor, kind, want)
		} else if kind == "system" && actor != (model.Actor{Kind: kind, ID: want}) {
			t.Errorf("reader %s gets private writer details %+v", who, actor)
		}
	}
	type eventRead struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	checkEvent := func(t *testing.T, who, kind, want string, row eventRead) {
		t.Helper()
		if row.ID != id || row.Type != model.MilestoneRecordedEventType {
			t.Fatalf("reader %s got event %d of type %s, want milestone event %d", who, row.ID, row.Type, id)
		}
		var payload struct {
			Issue   string `json:"issue"`
			ID      string `json:"id"`
			Removed *bool  `json:"removed"`
		}
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			t.Fatalf("reader %s got an invalid milestone payload %s: %v", who, row.Payload, err)
		}
		if payload.Issue != public || payload.ID != "first-eval" || payload.Removed == nil || *payload.Removed {
			t.Fatalf("reader %s got milestone payload %s, want first-eval of %s with removed=false", who, row.Payload, public)
		}
		check(t, who, kind, want, row.Actor)
	}
	checkSocket := func(t *testing.T, client *testserver.SocketClient, who, kind, want string) {
		t.Helper()
		for range 32 {
			frame, feed := testserver.NextEvent(t, client, "events")
			if feed.Type == "issue.created" && feed.IssueKey != nil && *feed.IssueKey == marker {
				break
			}
			if feed.ID == id {
				var row eventRead
				if err := json.Unmarshal(frame.Event, &row); err != nil {
					t.Fatal(err)
				}
				checkEvent(t, who, kind, want, row)
				return
			}
		}
		t.Fatalf("reader %s did not receive milestone event %d before the public marker", who, id)
	}
	t.Run("live", func(t *testing.T) {
		for _, reader := range readers {
			checkSocket(t, reader.client, reader.token, reader.wantKind, reader.wantID)
		}
	})
	t.Run("resumed", func(t *testing.T) {
		for _, reader := range readers {
			client := dial(t, reader.token)
			if start := testserver.SubscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("the resumed reader %s could not replay the milestone: %+v", reader.token, start)
			}
			checkSocket(t, client, reader.token, reader.wantKind, reader.wantID)
		}
	})
	getAsBob := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), "bob"))
	}
	apitest.WantStatus(t, "Bob cannot read the writer's private issue",
		getAsBob(t, "/api/v2/issues/"+private), http.StatusNotFound)
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(route, func(t *testing.T) {
			target := fmt.Sprintf("%s?after=%d&limit=1", route, id-1)
			checkLog := func(who, kind, want string, get func() *httptest.ResponseRecorder) {
				read := func() []eventRead {
					response := apitest.WantStatus(t, target, get(), http.StatusOK)
					if route == "/api/v1/events/log" {
						return apitest.DecodeBody[[]eventRead](t, response)
					}
					return apitest.DecodeBody[core.LogPageForTest[eventRead]](t, response).Items
				}
				rows := apitest.AwaitHorizonRead(t, rig.Database, target, read,
					func(rows []eventRead) bool { return len(rows) == 1 },
					func(rows []eventRead) string { return fmt.Sprintf("%d rows", len(rows)) })
				checkEvent(t, who, kind, want, rows[0])
			}
			for _, reader := range readers {
				checkLog(reader.token, reader.wantKind, reader.wantID, func() *httptest.ResponseRecorder {
					return rig.Send(t, reader.token, http.MethodGet, target, nil)
				})
			}
			checkLog("bob", "system", "dispatch", func() *httptest.ResponseRecorder { return getAsBob(t, target) })
		})
	}
	target := path + "?include=milestones"
	checkRead := func(who string, response *httptest.ResponseRecorder) {
		t.Helper()
		answer := milestoneAnswer(t, who+" reads the public milestone", response)
		if len(answer.Milestones) != 1 || answer.Milestones[0].ID != "first-eval" {
			t.Fatalf("reader %s got milestones %+v, want first-eval alone", who, answer.Milestones)
		}
		check(t, who, "system", "dispatch", answer.Milestones[0].UpdatedBy)
	}
	checkRead(apitest.ScopedToken, rig.Send(t, apitest.ScopedToken, http.MethodGet, target, nil))
	checkRead("bob", getAsBob(t, target))
}

func TestMilestoneReplayConcealsAFormerlyVisibleWriter(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "The writer's work", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "The visible blocker", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "The public milestone",
		map[string]any{"blocked_by": []string{hidden, visible}})
	writer := apitest.LiveNamedToken(rig.Caller.Jkt)
	writer.Session, writer.Projects = "session-hidden-writer", []string{apitest.PrivateTestProject}
	rig.Broker.Says(writer.Session, writer)
	path := "/api/v2/issues/" + public
	deadline := map[string]any{"due_date": "2030-04-05"}
	seed := milestonePatch(firstMilestone, map[string]any{"name": "First evaluation", "due_date": deadline["due_date"]})
	milestoneChange(t, rig.Send(t, writer.Session, http.MethodPatch, path, seed), firstMilestone)
	send := func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPatch, path, milestonePatch(firstMilestone, deadline), "bob", key)
	}
	const requestKey = "read-kept-milestone"
	firstReply := send(requestKey)
	first := milestoneAnswer(t, "repeat the existing deadline", firstReply)
	if blocked := apitest.DecodeBody[model.Issue](t, firstReply).BlockedBy; !slices.Contains(blocked, hidden) || !slices.Contains(blocked, visible) {
		t.Fatalf("the first issue answer did not name both visible blockers: %v", blocked)
	}
	if len(first.Milestones) != 1 || first.Milestones[0].UpdatedBy.ID != writer.Session ||
		first.Change[firstMilestone].DueDateBy == nil || first.Change[firstMilestone].DueDateBy.ID != writer.Session {
		t.Fatalf("the first issue answer did not show its visible writer: %+v", first)
	}
	rig.MakePrivate(t)
	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path+milestoneInclude, nil, "bob")
	if read := milestoneInIssue(t, read, firstMilestone); read.UpdatedBy.ID != "dispatch" {
		t.Fatalf("a fresh read still named the foreign writer: %+v", read)
	}
	response := send(requestKey)
	replayed := milestoneAnswer(t, "replay the deadline after the writer's project went private", response)
	if !apitest.Replayed(response) || len(replayed.Milestones) != 1 {
		t.Fatalf("the repeat did not read the kept milestone: %s", response.Body)
	}
	for _, reply := range []*httptest.ResponseRecorder{response, send("read-current-milestone")} {
		issue := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "read the issue beside the milestone change", reply, http.StatusOK))
		if !slices.Equal(issue.BlockedBy, []string{visible}) || !slices.Equal(issue.Needs, []string{visible}) {
			t.Errorf("the issue answer did not keep just the visible blocker: blocked_by=%v needs=%v", issue.BlockedBy, issue.Needs)
		}
	}
	for _, row := range []readMilestone{replayed.Milestones[0], replayed.Change[firstMilestone]} {
		if row.UpdatedBy.ID != "dispatch" || row.DueDateBy == nil || row.DueDateBy.ID != "dispatch" {
			t.Errorf("the kept milestone revealed its formerly visible writer: %+v", row)
		}
	}
}

func milestoneEventWrite() map[string]any {
	return map[string]any{
		"milestones": map[string]any{"first-eval": map[string]any{"name": "First evaluation"}},
	}
}
