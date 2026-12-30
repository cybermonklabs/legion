//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *shownRosterRig) contextOf(t *testing.T, login string) context.Context {
	t.Helper()
	ctx := rig.Served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor(login)))
	if _, err := rig.Served.RequestViewer(ctx); err != nil {
		t.Fatalf("read what %s sees: %v", login, err)
	}
	return ctx
}

func TestAPublicProjectsHiddenControllerReadsAsNone(t *testing.T) {
	t.Parallel()
	const daemon = "a-daemon-token-of-the-public-project"
	rig := newShownRosterRig(t)
	rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	paths := []string{apitest.ControllerAPIPath(apitest.BrokerTestProject), "/api/v2/projects/" + apitest.BrokerTestProject + "/controller"}
	publish := func(path, session string, revision int) string {
		t.Helper()
		response := rig.Send(t, daemon, http.MethodPut, path, map[string]any{"session": session, "revision": revision})
		apitest.RequireTaken(t, "publish the controller "+session, response, http.StatusOK)
		return response.Body.String()
	}
	stored := publish(paths[0], hiddenHolder, 5)
	if strings.Count(stored, `"`+hiddenHolder+`"`) != 2 {
		t.Fatalf("while everything is public the daemon's own controller reads %s, want it in both fields", stored)
	}
	withoutHidden := func(body string) string { return strings.ReplaceAll(body, `"`+hiddenHolder+`"`, "null") }
	read, kept := map[string]string{}, map[string]string{}
	for _, path := range paths {
		read[path], kept[path] = rig.read(t, path, apitest.BrokerTestPerson), publish(path, visibleHolder, 4)
		for what, body := range map[string]string{"the read": read[path], "an older publication": kept[path]} {
			if strings.Count(body, `"`+hiddenHolder+`"`) != 2 {
				t.Errorf("while everything is public, %s on %s answers %s, want the stored controller in both fields", what, path, body)
			}
		}
		if body := rig.read(t, path, fullOutsider); body != read[path] {
			t.Errorf("while everything is public, two full members read %s apart: %s / %s", path, read[path], body)
		}
	}
	rig.MakePrivate(t)

	for _, path := range paths {
		for login, want := range map[string]string{
			apitest.BrokerTestPerson: read[path], fullOutsider: withoutHidden(read[path]), limitedOutsider: withoutHidden(read[path]),
		} {
			if body := rig.read(t, path, login); body != want {
				t.Errorf("with a private project, %s answers %s %s, want %s", path, login, body, want)
			}
		}
		if body := publish(path, visibleHolder, 4); body != withoutHidden(kept[path]) {
			t.Errorf("an older publication on %s answers the daemon %s, want the stored record without its hidden controller, %s", path, body, withoutHidden(kept[path]))
		}
		if body := publish(path, hiddenHolder, 4); body != kept[path] {
			t.Errorf("an older publication on %s of the stored controller itself answers the daemon %s, want %s", path, body, kept[path])
		}
	}

	t.Run("the kept answer of a repeated publication", func(t *testing.T) {
		project := func(ctx context.Context, want string) {
			t.Helper()
			body, changed, err := rig.Served.ProjectKeyedController(ctx, []byte(stored))
			if err != nil {
				t.Fatalf("project the kept answer: %v", err)
			}
			if got := strings.TrimSpace(string(body)); got != strings.TrimSpace(want) || changed != (want != stored) {
				t.Errorf("the kept answer reads %s, changed: %t, want %s", got, changed, want)
			}
		}
		project(rig.contextOf(t, apitest.BrokerTestPerson), stored)
		project(rig.contextOf(t, fullOutsider), withoutHidden(stored))
		sent, err := json.Marshal(hiddenHolder)
		if err != nil {
			t.Fatalf("encode the session: %v", err)
		}
		repeated := &core.V2Request{Body: core.ProjectControllerInput{Session: sent, StatusSession: sent}}
		project(context.WithValue(rig.contextOf(t, fullOutsider), core.V2RequestKey{}, repeated), stored)
	})
}
