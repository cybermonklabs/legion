//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestWriteAudienceHidesControllerFeedFromAnAllRowsViewer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with a controller feed copy", nil)
	ordinary := model.Event{IssueKey: &issue, Project: apitest.BrokerTestProject, Type: "issue.created"}
	var stored []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id, payload from events where issue_key = $1 and type = 'issue.created'`, issue).Scan(&ordinary.ID, &stored); err != nil {
		t.Fatalf("read the issue creation: %v", err)
	}
	payload, err := model.DecodeEventPayload(ordinary.Type, stored)
	if err != nil {
		t.Fatalf("decode the issue creation: %v", err)
	}
	ordinary.Payload = payload
	feed := appendPrivateControllerCursor(t, rig.Database, rig.Served, apitest.BrokerTestProject, apitest.EventHead(t, rig.Database))
	viewer := *model.ServerViewer
	if !access.SeesEveryRow(viewer) {
		t.Fatal("the test viewer must be able to read every row")
	}
	const ordinaryRecipient = "ses_issue_subscriber"
	for _, row := range []struct {
		name    string
		partial bool
	}{
		{name: "resolved selection"},
		{name: "feed omitted from partial selection", partial: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(context.Context, func() context.Context, []int64) ([]model.WriteEventDestinations, error) {
				selected := []model.WriteEventDestinations{
					{Event: ordinary, Items: []model.WriteRecipient{{Kind: "session", ID: ordinaryRecipient, State: "routed"}}},
				}
				if row.partial {
					return selected, errors.New("recipient resolution incomplete")
				}
				return append(selected, model.WriteEventDestinations{
					Event: feed,
					Items: []model.WriteRecipient{{Kind: "role", ID: "project-controller", State: "routed"}},
				}), nil
			}
			answer := rig.Served.WriteRecipients(core.WithHeldViewerForTest(t.Context(), viewer), []int64{ordinary.ID, feed.ID})
			if !slices.Equal(answer.EventIDs, []int64{ordinary.ID}) {
				t.Errorf("event IDs %v, want issue event %d present and controller feed %d absent", answer.EventIDs, ordinary.ID, feed.ID)
			}
			if len(answer.Items) != 1 || answer.Items[0].Kind != "session" || answer.Items[0].ID != ordinaryRecipient {
				t.Errorf("recipients %v, want only %s", answer.Items, ordinaryRecipient)
			}
			if want := !row.partial; answer.Known != want {
				t.Errorf("write audience known = %v, want %v", answer.Known, want)
			}
		})
	}
}

const controllerCursorSecret = "private controller cursor fixture body"

func appendPrivateControllerCursor(t *testing.T, database *store.Store, served *api.ServerForTest, project string, predecessor int64) model.Event {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	feed, err := api.ServerDepsForTest(served).Events.Append(ctx, tx, model.Event{
		ProjectKey: &project,
		Type:       model.ControllerFeedEventType,
		Actor:      model.ControllerFeedActor,
		Payload:    model.ControllerFeedEventPayload{Project: project, Text: controllerCursorSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if newest := apitest.EventHead(t, database); predecessor <= 0 || feed.ID <= predecessor || newest != feed.ID {
		t.Fatalf("public predecessor %d, controller copy %d, raw head %d, want a private copy at the raw head", predecessor, feed.ID, newest)
	}
	return feed
}

func TestAFreshEventsStartNamesThePublicPredecessor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	const project = "CURSOR"
	issue := testserver.CreatePlainIssue(t, rig.Handler, project)
	public := apitest.EventHead(t, rig.Database)
	private := appendPrivateControllerCursor(t, rig.Database, rig.Served, project, public).ID
	if starts := relayStartsRead(*api.ServerEventRelayForTest(rig.Served)); starts != 0 {
		t.Fatalf("the relay has already read its starting position %d times, want its first start on the next subscription", starts)
	}

	fresh := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	if start := testserver.SubscribeEventsStart(t, fresh, "fresh", nil); start.Since != strconv.FormatInt(public, 10) || start.ReplayComplete {
		t.Errorf("fresh events_start = %+v, want public predecessor %d and incomplete replay with private feed %d at the head", start, public, private)
	}
	if raw := testserver.RelayPublished(*api.ServerEventRelayForTest(rig.Served)); raw != private {
		t.Errorf("the relay's raw position = %d, want the committed private feed id %d", raw, private)
	}
	resume := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	if start := testserver.SubscribeEventsStart(t, resume, "resume", &public); start.Since != strconv.FormatInt(public, 10) || !start.ReplayComplete {
		t.Errorf("events_start from a known public cursor = %+v, want %d and complete replay", start, public)
	}
	guessed := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	if start := testserver.SubscribeEventsStart(t, guessed, "guessed", &private); start.Since != strconv.FormatInt(private, 10) || !start.ReplayComplete {
		t.Errorf("events_start from a controller feed cursor = %+v, want that cursor %d and complete replay", start, private)
	}

	apitest.RenameIssue(t, rig.Handler, issue, "Public event after the private feed")
	next := apitest.EventHead(t, rig.Database)
	for _, reader := range []struct {
		client *testserver.SocketClient
		sub    string
	}{{fresh, "fresh"}, {resume, "resume"}, {guessed, "guessed"}} {
		frame, event := testserver.NextEvent(t, reader.client, reader.sub)
		if event.ID != next || event.Type != "issue.updated" || strings.Contains(string(frame.Event), controllerCursorSecret) {
			t.Errorf("%s first event after events_start = %s, want public issue update %d", reader.sub, frame.Event, next)
		}
	}
}

// A resume from a controller.feed event's id, a cursor an older reader may hold, is replayed in full from
// that id, and no controller.feed event written after the cursor reaches the reader, in the replay or live.
func TestAResumeFromAControllerFeedCursorSendsNoLaterControllerFeed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	const project = "CURSOR"
	testserver.CreatePlainIssue(t, rig.Handler, project)
	publishController(t, rig.Database, project)
	_, _, cursor := fileIssueItsControllerHears(t, rig.Handler, rig.Database, project, "alice")
	issue, created, replayedFeed := fileIssueItsControllerHears(t, rig.Handler, rig.Database, project, "alice")
	apitest.RenameIssue(t, rig.Handler, issue, "Renamed after a feed the replay owes")
	renamed := lastUpdate(t, rig.Database, issue)
	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	if start := testserver.SubscribeEventsStart(t, client, "events", &cursor); start.Since != strconv.FormatInt(cursor, 10) || !start.ReplayComplete {
		t.Fatalf("events_start from the controller feed %d = %+v, want that cursor and complete replay", cursor, start)
	}
	requireNext := func(part string, feed int64, want ...int64) {
		t.Helper()
		for _, id := range want {
			if frame, event := testserver.NextEvent(t, client, "events"); event.ID != id || event.Type == model.ControllerFeedEventType {
				t.Fatalf("the %s after the controller feed cursor %d sent %s, want event %d and never the feed %d", part, cursor, frame.Event, id, feed)
			}
		}
	}
	requireNext("replay", replayedFeed, created, renamed)
	liveIssue, liveCreated, liveFeed := fileIssueItsControllerHears(t, rig.Handler, rig.Database, project, "alice")
	apitest.RenameIssue(t, rig.Handler, liveIssue, "Renamed after a feed written live")
	requireNext("live stream", liveFeed, liveCreated, lastUpdate(t, rig.Database, liveIssue))
}

func TestAV2PositionRefusalNamesThePublicPredecessor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	const project = "CURSOR"
	issue := testserver.CreatePlainIssue(t, rig.Handler, project)
	public := apitest.EventHead(t, rig.Database)
	private := appendPrivateControllerCursor(t, rig.Database, rig.Served, project, public).ID

	for _, route := range []struct {
		name, path, parameter, field string
	}{
		{"events", "/api/v2/events", "?", "id"},
		{"references", "/api/v2/references?to=dispatch://" + issue, "&", "source_seq"},
	} {
		t.Run(route.name, func(t *testing.T) {
			at := func(t *testing.T, after int64) *httptest.ResponseRecorder {
				t.Helper()
				path := route.path + route.parameter + "after=" + strconv.FormatInt(after, 10)
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
				if strings.Contains(response.Body.String(), controllerCursorSecret) {
					t.Errorf("GET %s exposed the private feed body", path)
				}
				return response
			}
			for _, position := range []struct {
				name  string
				after int64
			}{{"above raw maximum", private + 1}, {"at the private id", private}} {
				t.Run(position.name, func(t *testing.T) {
					response := at(t, position.after)
					apitest.RequireRefused(t, response, http.StatusBadRequest, "POSITION_INVALID")
					want := fmt.Sprintf("above this log's last %s, %d:", route.field, public)
					if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); !strings.Contains(refusal.Error, want) {
						t.Errorf("GET %s after %d: %q, want %q with private feed %d at the head", route.name, position.after, refusal.Error, want, private)
					}
				})
			}
			response := at(t, public)
			apitest.RequireTaken(t, "read after the public predecessor", response, http.StatusOK)
			if page := apitest.DecodeBody[core.LogPage[apitest.FeedEvent]](t, response); len(page.Items) != 0 {
				t.Errorf("%s after public event %d returned %+v, want an empty page", route.name, public, page.Items)
			}
		})
	}
}
