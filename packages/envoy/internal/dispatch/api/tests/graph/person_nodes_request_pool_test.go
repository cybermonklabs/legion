//go:build testhooks

package graph_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePageOfAPersonNeedsNoRowThatTheServerAloneReads hides from the role of requests what the server decides a person's page
// by: the kept rows of the page, for a reader who sees every row, and the person's node and the proof of their sessions, for any
// other. Each reader gets the page that they get while those rows are not hidden, a limited member without what reached a session
// of somebody else. A person whose nodes the reader may not see is answered as one who has none.
func TestThePageOfAPersonNeedsNoRowThatTheServerAloneReads(t *testing.T) {
	t.Parallel()
	const (
		person, other = apitest.BrokerTestPerson, apitest.UnlistedPerson
		inPublic      = "dave@example.com"
		inPrivate     = "carol@example.com"
		nobody        = "erin@example.com"
		wrotePublic   = "A remark in the public project"
		wrotePrivate  = "A remark in the private project"
		reached       = "A remark that reached a session"
		session       = "s-of-the-person"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	public := rig.Issue(t, apitest.BrokerTestProject, "A public issue", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "A private issue", nil)
	apitest.CreateThreadComment(t, rig.Handler, public, map[string]any{"body": wrotePublic}, person)
	apitest.CreateThreadComment(t, rig.Handler, private, map[string]any{"body": wrotePrivate}, person)
	delivered := apitest.CreateThreadComment(t, rig.Handler, public, map[string]any{"body": reached}, other).ID
	apitest.SeedSession(t, rig.Database, session, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the person's session and what reached it", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('session', $1, 'alias_of', 'person', $2, now(), '{"kind":"user","id":"alice"}', 0, true),
		       ('comment', $3, 'delivered_to', 'session', $1, now(), '{"kind":"user","id":"alice"}', 0, true)`, session, person, delivered)
	testserver.AwaitSettledDocuments(t, rig.Database)

	type page struct{ reader, of string }
	read := func(asked page) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?person="+asked.of, nil, asked.reader)
		apitest.RequireTaken(t, asked.reader+" reads the nodes of "+asked.of, answer, http.StatusOK)
		return answer.Body.String()
	}
	requireHeld := func(when string, pages map[page][]string, hide func()) {
		t.Helper()
		before := map[page]string{}
		for asked, texts := range pages {
			before[asked] = read(asked)
			for _, text := range []string{wrotePublic, wrotePrivate, reached} {
				held := false
				for _, want := range texts {
					held = held || want == text
				}
				if strings.Contains(before[asked], text) != held {
					t.Errorf("%s, %s reads the nodes of %s, where %q has to be %t: %s", when, asked.reader, asked.of, text, held, before[asked])
				}
			}
		}
		hide()
		for asked := range pages {
			if after := read(asked); after != before[asked] {
				t.Errorf("%s, with the server's rows hidden from the role of requests, %s reads the nodes of %s: %s, want %s", when, asked.reader, asked.of, after, before[asked])
			}
		}
	}

	storetest.TurnRowSecurityOn(t, rig.Database)
	requireHeld("while no project is private", map[page][]string{{other, person}: {wrotePublic, wrotePrivate, reached}}, func() {
		storetest.HideFromRequests(t, rig.Database, "person_nodes", "true")
		storetest.HideFromRequests(t, rig.Database, "person_node_hours", "true")
	})

	testserver.SeedMember(t, rig.Database, rig.Deps, other, "full", "")
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", apitest.PrivateTestProject)
	requireHeld("while a project is private", map[page][]string{
		{person, person}:    {wrotePublic, wrotePrivate, reached},
		{other, person}:     {wrotePublic, reached},
		{inPublic, person}:  {wrotePublic},
		{inPrivate, person}: {wrotePrivate},
		{inPrivate, other}:  nil,
		{inPrivate, nobody}: nil,
	}, func() {
		storetest.HideFromRequests(t, rig.Database, "graph_nodes", "kind = 'person'")
		storetest.HideFromRequests(t, rig.Database, "graph_tuples", "to_kind = 'person' and kind = 'alias_of' and from_kind = 'session'")
	})
	if hidden, none := read(page{inPrivate, other}), read(page{inPrivate, nobody}); hidden != none {
		t.Errorf("a person whose nodes the reader may not see is answered %s, and one who has none %s", hidden, none)
	}
}
