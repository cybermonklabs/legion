//go:build testhooks

package graph_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type nodeAddressTarget struct {
	Ref   string `json:"ref"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Gone  bool   `json:"gone"`
	Issue string `json:"issue"`
}

func nodeAddressTargets(t *testing.T, handler http.Handler, login string, addresses ...string) []nodeAddressTarget {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.ReferenceTargetsOf(addresses...), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/reference-targets of %v as %s: status=%d body=%s", addresses, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Targets []nodeAddressTarget `json:"targets"`
	}](t, response).Targets
}

func nodeAddressEdges(t *testing.T, handler http.Handler, direction, address, login string) model.GraphReferences {
	t.Helper()
	response := apitest.ReferencesAt(t, handler, direction, address, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?%s=%s as %s: status=%d body=%s", direction, address, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.GraphReferences](t, response)
}

func nodeAddressID(address string) string {
	return address[strings.LastIndex(address, "/")+1:]
}

// If this test fails because it is brittle, delete it.
func TestAPostThatCitesARequirementOrACheckNodeIsAnEdgeIntoIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	comment := rig.comment("alice", map[string]any{"body": "Bob checks " + requirement.Address + " and " + check.Address + " against the page."})

	for _, node := range []struct {
		kind, address, name string
	}{
		{"requirement", requirement.Address, "Writes keep their order."},
		{"check", check.Address, "Two writes read back in order."},
	} {
		if stored := apitest.CountRows(t, rig.database, `select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind = $2 and to_id = $3`,
			nodeAddressID(comment), node.kind, nodeAddressID(node.address)); stored != 1 {
			t.Errorf("the comment that cites %s holds %d references to it, want 1", node.address, stored)
		}
		read := nodeAddressEdges(t, rig.handler, "to", node.address, "alice")
		if read.Node.Kind != node.kind || read.Node.Ref != node.address || read.Node.IssueKey == nil || *read.Node.IssueKey != rig.issue {
			t.Errorf("GET /api/v1/references?to=%s answers the node %+v, want the %s of %s", node.address, read.Node, node.kind, rig.issue)
		}
		if got, want := apitest.EdgeEnds(read.Edges), []string{"in mentions " + comment + "#b-b1"}; !slices.Equal(got, want) {
			t.Errorf("GET /api/v1/references?to=%s answers the edges %q, want %q", node.address, got, want)
		}
	}

	targets := nodeAddressTargets(t, rig.handler, "alice", requirement.Address, check.Address)
	for index, want := range []nodeAddressTarget{
		{Ref: requirement.Address, Kind: "requirement", Name: "Writes keep their order.", Issue: rig.issue},
		{Ref: check.Address, Kind: "check", Name: "Two writes read back in order.", Issue: rig.issue},
	} {
		if index >= len(targets) || targets[index] != want {
			t.Errorf("the reference targets are %+v, want %+v at %d", targets, want, index)
		}
	}
	if out := nodeAddressEdges(t, rig.handler, "from", comment, "alice"); !slices.Contains(apitest.EdgeEnds(out.Edges), "out mentions "+requirement.Address) ||
		!slices.Contains(apitest.EdgeEnds(out.Edges), "out mentions "+check.Address) {
		t.Errorf("GET /api/v1/references?from=%s answers the edges %q, want the requirement and the check among them", comment, apitest.EdgeEnds(out.Edges))
	}
}

// If this test fails because it is brittle, delete it.
func TestADeletedRequirementOrCheckNodeAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	comment := rig.comment("alice", map[string]any{"body": "Bob checks " + requirement.Address + " and " + check.Address + " against the page."})
	rig.write("delete the check", "alice", nodeOp("delete", check))
	rig.write("delete the requirement", "alice", nodeOp("delete", requirement))

	for _, node := range []struct{ kind, address string }{{"requirement", requirement.Address}, {"check", check.Address}} {
		nobody := "dispatch://" + node.kind + "/" + uuid.NewString()
		deleted, absent := apitest.ReferencesAt(t, rig.handler, "to", node.address, "alice"), apitest.ReferencesAt(t, rig.handler, "to", nobody, "alice")
		if absent.Code != http.StatusNotFound {
			t.Errorf("GET /api/v1/references?to=%s, which nobody holds: status=%d body=%s, want 404", nobody, absent.Code, absent.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(deleted, absent, strings.NewReplacer(nodeAddressID(nobody), nodeAddressID(node.address))) {
			t.Errorf("the deleted %s: %s", node.kind, difference)
		}
		targets := nodeAddressTargets(t, rig.handler, "alice", node.address)
		if want := (nodeAddressTarget{Ref: node.address, Kind: node.kind, Gone: true}); len(targets) != 1 || targets[0] != want {
			t.Errorf("the reference target of the deleted %s is %+v, want %+v", node.kind, targets, want)
		}
	}
	out := nodeAddressEdges(t, rig.handler, "from", comment, "alice")
	for _, end := range apitest.EdgeEnds(out.Edges) {
		if strings.Contains(end, nodeAddressID(requirement.Address)) || strings.Contains(end, nodeAddressID(check.Address)) {
			t.Errorf("GET /api/v1/references?from=%s answers %q, an edge to a deleted node", comment, end)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARequirementOrCheckNodeOfAPrivateProjectAnswersAnOutsiderAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	private := apitest.CreateInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	public := apitest.CreateInteractionIssue(t, handler, "OPEN", "An open issue", "Its spec.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: private.Key}
	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	body := map[string]any{"body": "Bob checks " + requirement.Address + " and " + check.Address + " against the page."}
	cites := "dispatch://" + public.Key + "/comment/" + rig.item("comment", "/api/v1/issues/"+public.Key+"/comments", body, "alice")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	testserver.SeedMember(t, database, deps, "carol@example.com", "full", "TREE")
	testserver.MakeProjectPrivate(t, database, deps, "TREE")

	for _, mode := range []string{"row security is off", "row security is on"} {
		if mode == "row security is on" {
			storetest.TurnRowSecurityOn(t, database)
		}
		for _, node := range []struct{ kind, address string }{{"requirement", requirement.Address}, {"check", check.Address}} {
			if member := nodeAddressEdges(t, handler, "to", node.address, "carol@example.com"); len(member.Edges) != 1 {
				t.Errorf("%s, a member's read of the %s answers the edges %q, want the comment that cites it", mode, node.kind, apitest.EdgeEnds(member.Edges))
			}
			nobody := "dispatch://" + node.kind + "/" + uuid.NewString()
			outsider, absent := apitest.ReferencesAt(t, handler, "to", node.address, "bob"), apitest.ReferencesAt(t, handler, "to", nobody, "bob")
			if absent.Code != http.StatusNotFound {
				t.Errorf("%s, GET /api/v1/references?to=%s, which nobody holds: status=%d body=%s, want 404", mode, nobody, absent.Code, absent.Body.String())
			}
			for _, difference := range apitest.AnswerDifferences(outsider, absent, strings.NewReplacer(nodeAddressID(nobody), nodeAddressID(node.address))) {
				t.Errorf("%s, the private %s: %s", mode, node.kind, difference)
			}
			hidden, missing := nodeAddressTargets(t, handler, "bob", node.address), nodeAddressTargets(t, handler, "bob", nobody)
			if len(hidden) != 1 || len(missing) != 1 || hidden[0] != (nodeAddressTarget{Ref: node.address, Kind: node.kind, Gone: true}) ||
				missing[0] != (nodeAddressTarget{Ref: nobody, Kind: node.kind, Gone: true}) {
				t.Errorf("%s, the reference target of the private %s is %+v and of one nobody holds %+v, want both gone with no name and no issue", mode, node.kind, hidden, missing)
			}
		}
		if ends := apitest.EdgeEnds(nodeAddressEdges(t, handler, "from", cites, "carol@example.com").Edges); !slices.Contains(ends, "out mentions "+requirement.Address) {
			t.Errorf("%s, a member's read of the public comment answers %q, want the private requirement among them", mode, ends)
		}
		for _, end := range apitest.EdgeEnds(nodeAddressEdges(t, handler, "from", cites, "bob").Edges) {
			if strings.Contains(end, nodeAddressID(requirement.Address)) || strings.Contains(end, nodeAddressID(check.Address)) {
				t.Errorf("%s, an outsider's read of the public comment answers %q, an edge to a node of the private project", mode, end)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAPlanTaskThatServesARequirementNodeIsAnEdgeIntoIt(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("alice", rig.source())
	apitest.WantStatus(t, "a plan whose task serves the requirement node",
		rig.uploadDocument("v1", "alice", rig.issue, "work.md", apitest.PlanTaskServing("t1", requirement.Address)), http.StatusCreated)
	task := "dispatch://" + rig.issue + "/artifact/work-md#b-t1"
	if got, want := apitest.EdgeEnds(nodeAddressEdges(t, rig.handler, "to", requirement.Address, "alice").Edges), []string{"in serves " + task}; !slices.Equal(got, want) {
		t.Errorf("GET /api/v1/references?to=%s answers the edges %q, want %q", requirement.Address, got, want)
	}
	var stored int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from block_refs where to_kind = 'requirement' and to_id = $1 and kind = 'serves'`,
		nodeAddressID(requirement.Address)).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("block_refs holds %d serves into the requirement (%v), want 1", stored, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestALensOnARequirementOrCheckNodeAnswersAsAnAddressNobodyHolds(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("alice", rig.source())
	check := rig.check("alice", requirement.Address)
	for _, on := range []string{requirement.Address, check.Address} {
		refused := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/lenses", map[string]any{"on": on, "kind": "trade-off"}, "alice")
		apitest.RequireRefused(t, refused, http.StatusNotFound, "NOT_FOUND", on)
	}
	if lenses := apitest.CountRows(t, rig.database, `select count(*) from graph_nodes where kind = 'lens'`); lenses != 0 {
		t.Errorf("the refused invocations left %d lenses, want none", lenses)
	}
}
