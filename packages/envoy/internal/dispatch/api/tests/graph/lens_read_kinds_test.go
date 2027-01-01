//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

func TestALensReadOnAKindNoLensStandsOnAnswersWhatANodeNobodyHoldsAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	ctx := context.Background()
	rig.Invoke(rig.Spec, "trade-off", "alice", nil)
	const session, role = "ses_lens_read_kinds_01", "lens-read-kinds"
	page := graphstore.RolePageID(role)
	apitest.WriteAgentNodes(t, rig.Database, "alice", role, session)
	for _, held := range []struct{ kind, id string }{
		{graphstore.KindPerson, "alice"}, {graphstore.KindSession, session},
		{graphstore.KindRole, role}, {graphstore.KindPage, page},
	} {
		node, found, err := graphstore.ReadAnyNode(ctx, rig.Database.Pool, held.kind, held.id)
		if err != nil || !found || node.Visibility != graphstore.VisibilityProject || node.State != graphstore.StateLive {
			t.Fatalf("the store holds %s %s as %+v (found %t, %v), want a live project-visible node: the test's premise",
				held.kind, held.id, node, found, err)
		}
	}

	nobodys := "dispatch://lens/" + uuid.NewString()
	addresses := []string{
		graphstore.KindPerson + "/alice",
		graphstore.KindPerson + "/nobody-holds-this-login@example.com",
		graphstore.KindSession + "/" + session,
		graphstore.KindSession + "/ses_nobody_holds_this_one",
		graphstore.KindRole + "/" + role,
		graphstore.KindRole + "/nobody-holds-this-role",
		graphstore.KindPage + "/" + page,
	}
	for _, reader := range []struct {
		name string
		read func(on string) (int, string)
	}{
		{"bob", func(on string) (int, string) {
			response := rig.LensesResponse(on, "bob")
			return response.Code, response.Body.String()
		}},
		{"the shared bearer", func(on string) (int, string) {
			response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(on), nil, "agent-token")
			return response.Code, response.Body.String()
		}},
	} {
		code, body := reader.read(nobodys)
		if code != http.StatusNotFound {
			t.Fatalf("%s's read on a lens nobody holds answers %d %s, want 404", reader.name, code, body)
		}
		want := strings.ReplaceAll(body, nobodys, "<on>")
		for _, on := range addresses {
			code, body := reader.read(on)
			t.Logf("%s's read on %s: status=%d body=%s", reader.name, on, code, body)
			if got := strings.ReplaceAll(body, on, "<on>"); code != http.StatusNotFound || got != want {
				t.Errorf("%s's read on %s answers %d %s, want the 404 a lens nobody holds answers: %s",
					reader.name, on, code, body, want)
			}
		}
	}
	if read := rig.Lenses("dispatch://"+rig.Issue, "bob"); read.On.Address != "dispatch://"+rig.Issue {
		t.Errorf("bob's read on the issue answers the node %+v, want the issue", read.On)
	}
}
