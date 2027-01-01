//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkins"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestACheckInOnAPublicIssueKeepsItsPrivateAgentsDetailsPrivate(t *testing.T) {
	t.Parallel()
	const (
		privateSession = "ses_checkin_private_writer"
		publicSession  = "ses_checkin_public_replacement"
		privateWriter  = "checkin-hidden-writer@example.com"
		privateTitle   = "The check-in agent's private title"
		privateOrigin  = "/private-check-in-writer-worktree"
		outsider       = "checkin-public-reader@example.com"
		privateToken   = "checkin-private-agent"
	)
	listener, _ := apitest.NewBroadcastListener(t, `[
		{"session_id":"`+privateSession+`","title":"`+privateTitle+`","last_seen":200},
		{"session_id":"`+publicSession+`","title":"Public replacement","last_seen":100}
	]`)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Relay: true, EnvoyURL: listener.URL})
	issue := rig.Issue(t, apitest.BrokerTestProject, "A public issue with a private agent", nil)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, privateWriter, "full", apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "place the two assigned agents",
		`insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4)`,
		privateSession, apitest.PrivateTestProject, publicSession, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the session project pairs are filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "title the private agent",
		`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, privateSession, privateTitle)
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Person, answer.Projects = privateSession, privateWriter, []string{apitest.PrivateTestProject}
	rig.Broker.Says(privateToken, answer)
	thread := testserver.SeededID(t, rig.BrokerTokenRig, "thread", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Report here."})

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *testserver.SocketClient {
		t.Helper()
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=check-in-event-privacy"
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, apitest.AsUser(login)).ServedBy(rig.Database).Read()
	}
	member, other := dial(t, apitest.BrokerTestPerson), dial(t, outsider)
	memberAfter := testserver.SubscribeEvents(t, member, "events", nil)
	otherAfter := testserver.SubscribeEvents(t, other, "events", nil)

	turned := rig.AsPerson(t, http.MethodPut, checkInTarget(issue), map[string]any{"thread_id": thread, "session_id": privateSession})
	requireStatus(t, "the member starts the private agent's check-in on the public issue", turned, http.StatusCreated, "")
	view := apitest.DecodeBody[checkInView](t, turned)
	rig.Deps.CheckInClock.(*checkins.OffsetClock).Set(3 * time.Hour)
	writer := model.Actor{Kind: "session", ID: privateSession, Origin: &model.ActorOrigin{Cwd: privateOrigin}}
	reminded := rig.Send(t, privateToken, http.MethodPost, checkInRemindersTarget(issue), map[string]any{
		"check_in_id": view.ID, "actor": writer,
	})
	requireStatus(t, "the assigned private agent records a reminder", reminded, http.StatusCreated, "")
	reminder, err := strconv.ParseInt(apitest.DecodeBody[recordedReminder](t, reminded).Reminder.ID, 10, 64)
	if err != nil {
		t.Fatalf("read the reminder's event ID: %v", err)
	}
	comment := rig.Send(t, privateToken, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		map[string]any{"body": "A public progress note.", "actor": writer})
	requireStatus(t, "the same private agent posts a comment on the public issue", comment, http.StatusCreated, "")
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID
	moved := rig.AsPerson(t, http.MethodPut, checkInTarget(issue), map[string]any{"session_id": publicSession})
	requireStatus(t, "the member reassigns the check-in to the public agent", moved, http.StatusOK, "")
	posted := testserver.SeededID(t, rig.BrokerTokenRig, "public marker", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The public marker."})
	var marker, started, reassigned, commented int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select (select id from events where type = 'comment.created' and payload->>'id' = $1),
		       (select id from events where type = 'check_in.changed' and payload->>'check_in_id' = $2 and payload->>'change' = $3),
		       (select id from events where type = 'check_in.changed' and payload->>'check_in_id' = $2 and payload->>'change' = $4),
		       (select id from events where type = 'comment.created' and payload->>'id' = $5)`,
		posted, view.ID, model.CheckInChangeCreated, model.CheckInChangeAgent, commentID).Scan(&marker, &started, &reassigned, &commented); err != nil {
		t.Fatalf("read the check-in changes and public marker: %v", err)
	}
	if !(max(memberAfter, otherAfter) < started && started < reminder && reminder < commented && commented < reassigned && reassigned < marker) {
		t.Fatalf("subscriptions (%d, %d), create %d, reminder %d, comment %d, reassignment %d and marker %d did not advance in order",
			memberAfter, otherAfter, started, reminder, commented, reassigned, marker)
	}

	check := func(t *testing.T, all string, byID map[int64]json.RawMessage, seesPrivate, isIssueList bool) {
		t.Helper()
		if !seesPrivate {
			for _, hidden := range []string{apitest.PrivateTestProject, privateTitle, privateOrigin} {
				if strings.Contains(all, hidden) {
					t.Errorf("the public-only reader sees %q in the event response", hidden)
				}
			}
		}
		for _, id := range []int64{started, reassigned} {
			if changed := string(byID[id]); !strings.Contains(changed, model.CheckInChanged) || seesPrivate && !strings.Contains(changed, privateSession) {
				t.Errorf("change %d = %s, want check_in.changed and the session in the member's answer", id, changed)
			}
		}
		if moved := string(byID[reassigned]); !strings.Contains(moved, publicSession) {
			t.Errorf("the reassignment does not name the public replacement: %s", moved)
		}
		actorOf := func(id int64, kind string) map[string]json.RawMessage {
			t.Helper()
			var event struct {
				Type  string
				Actor map[string]json.RawMessage
			}
			if err := json.Unmarshal(byID[id], &event); err != nil {
				t.Fatalf("decode %s %d: %v", kind, id, err)
			}
			if event.Type != kind || string(event.Actor["kind"]) != `"session"` || string(event.Actor["id"]) != strconv.Quote(privateSession) {
				t.Fatalf("event %d = %s, want %s by the same private agent", id, byID[id], kind)
			}
			return event.Actor
		}
		commentActor := actorOf(commented, "comment.created")
		if isIssueList {
			if row := byID[reminder]; row != nil {
				t.Errorf("the issue list shows the ownerless reminder %d: %s", reminder, row)
			}
			return
		}
		reminderActor := actorOf(reminder, model.CheckInReminded)
		if seesPrivate {
			for _, id := range []int64{commented, reminder} {
				for _, detail := range []string{apitest.PrivateTestProject, privateWriter, privateOrigin} {
					if !strings.Contains(string(byID[id]), detail) {
						t.Errorf("the member's event %d does not contain %q: %s", id, detail, byID[id])
					}
				}
			}
			return
		}
		for _, name := range slices.Sorted(maps.Keys(reminderActor)) {
			if _, ok := commentActor[name]; !ok {
				t.Errorf("the public reminder actor exposes %q, which the comment actor leaves out", name)
			}
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient, seesPrivate bool) {
		t.Helper()
		rows := map[int64]json.RawMessage{}
		var frames strings.Builder
		for range 64 {
			data := client.Take(t, "the check-in events through the public marker")
			frames.Write(data)
			frame, ok := testserver.DecodeSocketFrame(t, data).(core.LiveEventFrame)
			if !ok {
				continue
			}
			var row apitest.FeedEvent
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			rows[row.ID] = frame.Event
			if row.ID == marker {
				check(t, frames.String(), rows, seesPrivate, false)
				return
			}
		}
		t.Fatal("the socket did not reach the public marker")
	}
	t.Run("live", func(t *testing.T) {
		readSocket(t, member, true)
		readSocket(t, other, false)
	})
	for _, reader := range []struct {
		login string
		after int64
		sees  bool
	}{{apitest.BrokerTestPerson, memberAfter, true}, {outsider, otherAfter, false}} {
		t.Run("resumed/"+reader.login, func(t *testing.T) {
			client := dial(t, reader.login)
			if start := testserver.SubscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("the resumed socket did not replay: %+v", start)
			}
			readSocket(t, client, reader.sees)
		})
		for _, path := range []string{"/api/v1/events/log", "/api/v2/events", "/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events"} {
			t.Run(reader.login+path, func(t *testing.T) {
				isIssueList := strings.Contains(path, "/issues/")
				type page struct {
					body string
					rows map[int64]json.RawMessage
				}
				read := func() page {
					t.Helper()
					target := path + "?limit=100"
					if !isIssueList {
						target += fmt.Sprintf("&after=%d", reader.after)
					}
					response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, reader.login)
					requireStatus(t, target, response, http.StatusOK, "")
					var items []json.RawMessage
					if strings.HasPrefix(path, "/api/v1/") {
						items = apitest.DecodeBody[[]json.RawMessage](t, response)
					} else {
						items = apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, response).Items
					}
					rows := make(map[int64]json.RawMessage, len(items))
					for _, item := range items {
						var event apitest.FeedEvent
						if err := json.Unmarshal(item, &event); err != nil {
							t.Fatal(err)
						}
						rows[event.ID] = item
					}
					return page{response.Body.String(), rows}
				}
				shown := apitest.AwaitHorizonRead(t, rig.Database, path, read,
					func(page page) bool { return page.rows[marker] != nil }, func(page page) string { return page.body })
				check(t, shown.body, shown.rows, reader.sees, isIssueList)
			})
		}
	}
}
