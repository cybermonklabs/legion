//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestACountOfReferencesIsTheListOfItsReader counts what refers to a question and to an issue of the public project, which one
// comment of that project and two of the private project name. In each state of row security, and wherever the count is
// answered, a member of the private project gets all three, and a full member outside it and a limited member get the one
// that their list holds.
//
// Somebody who links a question that they may not see raises its count for the people who do see it.
func TestACountOfReferencesIsTheListOfItsReader(t *testing.T) {
	t.Parallel()
	const member, outside, limited = apitest.BrokerTestPerson, "bob@example.com", "carol@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	for _, person := range []string{outside, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", apitest.BrokerTestProject)
	}
	public, private := rig.Issue(t, apitest.BrokerTestProject, "The release plan", nil), rig.Issue(t, apitest.PrivateTestProject, "The concealed plan", nil)
	ask, hiddenAsk := rig.OpenAsk(t, public), rig.OpenAsk(t, private)
	comment := func(person, issue, body string) {
		t.Helper()
		apitest.RequireTaken(t, person+"'s comment on "+issue, apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, person), http.StatusCreated)
	}
	cites := fmt.Sprintf("See dispatch://%[1]s/ask/%[2]s and dispatch://%[1]s.", public, ask)
	comment(member, public, cites)
	comment(member, private, cites)
	comment(member, private, "Again: "+cites)
	rig.MakePrivate(t)

	answer := func(person, path string) *json.Decoder {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		apitest.RequireTaken(t, person+" at "+path, response, http.StatusOK)
		return json.NewDecoder(response.Body)
	}
	type counted struct {
		ID    string `json:"id"`
		Count *int   `json:"referenced_by_count"`
	}
	countAt := func(person, path string) int {
		t.Helper()
		var node counted
		if err := answer(person, path).Decode(&node); err != nil || node.Count == nil {
			t.Fatalf("%s at %s: no count, %v", person, path, err)
		}
		return *node.Count
	}
	inList := func(person, path, id string) int {
		t.Helper()
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := answer(person, path).Decode(&page); err != nil {
			t.Fatalf("%s at %s: %v", person, path, err)
		}
		for _, item := range page.Items {
			var entry struct {
				Ask counted `json:"ask"`
			}
			if err := json.Unmarshal(item, &entry); err != nil {
				t.Fatalf("%s at %s: %v", person, path, err)
			}
			if entry.Ask.ID == id && entry.Ask.Count != nil {
				return *entry.Ask.Count
			}
		}
		t.Fatalf("%s at %s: %d items and none is the ask %s with its count", person, path, len(page.Items), id)
		return 0
	}
	linked := func(viewer model.Viewer, kind, id string, excluded []string) int {
		t.Helper()
		edges, err := refs.Edges(t.Context(), rig.Database.Pool, model.Actor{Viewer: &viewer}, refs.Query{Direction: "in", Kind: kind, ID: id, ExcludeKinds: excluded})
		if err != nil {
			t.Fatalf("read the links into the %s %s: %v", kind, id, err)
		}
		return len(edges)
	}
	inEvent := func(viewer model.Viewer) int {
		t.Helper()
		events, err := rig.Served.Server.ReadEventRowsFor(t.Context(), viewer, core.EventSelect+` where e.issue_key = $1 and e.type = $2`, public, model.AskOpened.Type())
		if err != nil || len(events) != 1 {
			t.Fatalf("read the event that opened the ask: %d events, %v", len(events), err)
		}
		raw, _ := events[0].Payload.(json.RawMessage)
		var payload counted
		if err := json.Unmarshal(raw, &payload); err != nil || payload.Count == nil {
			t.Fatalf("the event that opened the ask carries no count, %v: %s", err, raw)
		}
		return *payload.Count
	}

	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, reader := range []struct {
			person string
			want   int
		}{{member, 3}, {outside, 1}, {limited, 1}} {
			viewer, err := access.Resolve(t.Context(), rig.Database.Pool, model.Actor{Kind: "user", ID: reader.person, Proven: true})
			if err != nil {
				t.Fatal(err)
			}
			for where, got := range map[string]int{
				"the list of the question":           linked(viewer, "ask", ask, refs.AskBacklinkExclusions),
				"the question's page":                countAt(reader.person, "/api/v1/asks/"+ask),
				"the Inbox":                          inList(reader.person, "/api/v2/me/inbox?waiting_on=anyone", ask),
				"the event that opened the question": inEvent(viewer),
				"the list of the issue":              linked(viewer, "issue", public, nil),
				"the issue's page":                   countAt(reader.person, "/api/v1/issues/"+url.PathEscape(public)),
			} {
				if got != reader.want {
					t.Errorf("while %s, %s holds %d for %s, want %d", state.Name, where, got, reader.person, reader.want)
				}
			}
		}
	})

	before := countAt(member, "/api/v1/asks/"+hiddenAsk)
	comment(limited, public, fmt.Sprintf("I was told of dispatch://%s/ask/%s.", private, hiddenAsk))
	if after := countAt(member, "/api/v1/asks/"+hiddenAsk); after != before+1 {
		t.Errorf("after a limited member linked the hidden question, it counts %d for its project's member, want %d", after, before+1)
	}
}
