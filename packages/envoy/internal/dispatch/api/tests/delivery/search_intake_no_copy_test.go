//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSearchIntakeCommentGetsNoRouteCopy: a search intake is a comment with one session mention
// (the comment carrier). Its event is quiet (events.Quiet reads model.CommentEventPayload.SearchIntake),
// so it notifies nobody: its one session gets it through its delivery intent, and no copy goes to
// the issue's route, whether that is a controller role or an ordinary one, nor to a session that
// holds either role. A person's ordinary comment posted after it on the same issue does reach the
// ordinary route: that control shows the recorder sees route copies.
func TestSearchIntakeCommentGetsNoRouteCopy(t *testing.T) {
	const session = "s-intake-no-copy"
	const controllerHolder = "s-no-copy-controller"
	const ordinaryRole = "intake-reviewer"
	const ordinaryHolder = "s-no-copy-reviewer"
	controllerRole := contracts.ControllerRoleToken("nocopy")
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		session:          {Title: "Intake session", Capabilities: []string{"aside"}},
		controllerHolder: {Title: "Controller", Capabilities: []string{"aside"}},
		ordinaryHolder:   {Title: "Reviewer", Capabilities: []string{"aside"}},
	}, map[string]string{controllerRole: controllerHolder, ordinaryRole: ordinaryHolder})
	rig := testserver.NewIntentRig(t, "NOCOPY", listener, nil, testserver.TestServerOptions{
		IssuesTestOptions: apitest.IssuesTestOptions{NewIssueSession: session},
	})
	testserver.RequireRelay(t, rig.Served)
	published := testserver.RunRelayBeside(t, rig.Served)
	awaitSearchIntakeReader(t, rig)
	issue := "/api/v1/issues/" + rig.Issue
	copied := func(topics []string, names ...string) []string {
		return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
			return !slices.ContainsFunc(names, func(name string) bool { return strings.Contains(topic, name) })
		})
	}
	for _, row := range []struct {
		route   string
		control bool
	}{
		{route: "role:" + controllerRole},
		{route: "role:" + ordinaryRole, control: true},
	} {
		if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, issue, map[string]string{"route": row.route}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("route the issue to %s: %d %s", row.route, response.Code, response.Body.String())
		}
		intake := "Search capture while the issue routes to " + row.route
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, searchIntakePath(rig.Issue),
			map[string]string{"session": session, "body": intake}, "alice")
		post := rig.CreatedMessage(t, intake, response)
		if intents := testserver.AwaitIntentsSettled(t, rig.Database, post); len(intents) != 1 ||
			intents[0].Reason != model.IntentReasonSearchIntake || intents[0].State != model.IntentSent {
			t.Fatalf("intents of the intake under %s = %+v, want one sent search-intake intent", row.route, intents)
		}
		if sends := rig.Listened.SendsOf(intake); len(sends) != 1 || sends[0].Session != session {
			t.Fatalf("the intake under %s reached %v, want exactly one send to %s", row.route, sends, session)
		}
		var notify bool
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select notify from events where type = 'comment.created' and payload->>'id' = $1`, post).Scan(&notify); err != nil || notify {
			t.Fatalf("the intake's comment.created under %s has notify %v (%v), want false", row.route, notify, err)
		}
		if row.control {
			control := "An ordinary comment while the issue routes to " + row.route
			commented := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, issue+"/comments", map[string]string{"body": control}, "alice")
			if commented.Code != http.StatusCreated {
				t.Fatalf("post the control comment: %d %s", commented.Code, commented.Body.String())
			}
			controlID := apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, commented).ID
			testwait.Until(t, "the control comment's copy to "+row.route, func() (string, bool) {
				topics := published.TopicsAbout(t, controlID)
				return strings.Join(topics, " "), len(copied(topics, ordinaryRole)) > 0
			})
		}
		testwait.Until(t, "the intake's event published under "+row.route, func() (string, bool) {
			var done int
			err := rig.Database.Pool.QueryRow(t.Context(), `
				select count(*) from event_delivery e
				where e.type = 'comment.created' and e.payload->>'id' = $1
				  and (e.published_at is not null or exists (select 1 from event_delivery_published p where p.id = e.id))`,
				post).Scan(&done)
			return fmt.Sprint(done, err), err == nil && done == 1
		})
		if leaked := copied(published.TopicsAbout(t, post), controllerRole, ordinaryRole, controllerHolder, ordinaryHolder); len(leaked) != 0 {
			t.Errorf("the intake under %s was copied to %v: a search intake reaches its one session alone", row.route, leaked)
		}
	}
}
