//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// crossIssueServes counts the serves tuples that stand from a check node to a requirement node of
// another issue (each node's issue its newest of_issue tuple), and, as the control, those that
// stand between two nodes of one issue.
const crossIssueServes = `
	with serve as (
		select (select o.to_id from graph_tuples o where o.from_kind = s.from_kind and o.from_id = s.from_id
		          and o.kind = '` + graphstore.TupleOfIssue + `' and o.asserted order by o.seq desc limit 1) as check_issue,
		       (select o.to_id from graph_tuples o where o.from_kind = s.to_kind and o.from_id = s.to_id
		          and o.kind = '` + graphstore.TupleOfIssue + `' and o.asserted order by o.seq desc limit 1) as requirement_issue
		from graph_tuples s
		where s.from_kind = '` + graphstore.KindCheck + `' and s.kind = '` + graphstore.TupleServes + `'
		  and s.to_kind = '` + graphstore.KindRequirement + `' and s.asserted
		  and s.seq = (select max(t.seq) from graph_tuples t where t.from_kind = s.from_kind and t.from_id = s.from_id
		               and t.kind = s.kind and t.to_kind = s.to_kind and t.to_id = s.to_id)
	)
	select count(*) filter (where check_issue is distinct from requirement_issue),
	       count(*) filter (where check_issue = requirement_issue)
	from serve`

// A check node serves only requirements of its own issue, so the coverage read, which counts the
// checks serving a requirement, counts no check of an issue its reader may not see: an issue of
// another project, a child issue included, can hold no check that serves the issue's requirement.
// Every path of the public API that would make a check serve a requirement of another issue is
// refused, and no such serve is stored: a create, a set of serves, a text op that carries serves,
// an address with a version pin, a move of the check under the other issue's requirement, and a
// move of the served requirement to the other issue after the check was written. The same set that
// names a second requirement of the check's own issue is taken.
func TestACheckNodeServesOnlyARequirementOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	rig := newCheckNodeRig(t, "CNSCP", testserver.TestServerOptions{})
	own := rig.requirement(rig.issue)
	check := rig.check(rig.issue, afterMergeWords, own, map[string]string{"when": "after_merge"})
	other := apitest.CreateInteractionIssue(t, rig.handler, "CNOTH", "Another project's issue", "A spec\n").Key
	theirs := rig.requirement(other)
	child := apitest.CreateIssue(t, rig.handler, map[string]any{
		"project": "CNOTH", "title": "A child in another project", "spec": "A spec\n", "parent": rig.issue, "force": true,
	}, "alice").Key
	afterMerge := map[string]string{"when": "after_merge"}

	rows := []struct {
		name  string
		issue string
		op    map[string]any
	}{
		{"a create in another project's issue serving this issue's requirement", other,
			map[string]any{"op": "create", "kind": "check", "text": "Theirs.", "serves": []string{own.Address}, "fields": afterMerge}},
		{"a create in a child of another project serving the parent's requirement", child,
			map[string]any{"op": "create", "kind": "check", "text": "The child's.", "serves": []string{own.Address}, "fields": afterMerge}},
		{"a create serving another project's requirement", rig.issue,
			map[string]any{"op": "create", "kind": "check", "text": "Ours.", "serves": []string{theirs.Address}, "fields": afterMerge}},
		{"a create under this issue's message serving another project's requirement", rig.issue,
			map[string]any{"op": "create", "kind": "check", "text": "Placed.", "under": rig.message(rig.issue), "serves": []string{theirs.Address}, "fields": afterMerge}},
		{"a create serving a pinned address of another project's requirement", rig.issue,
			map[string]any{"op": "create", "kind": "check", "text": "Pinned.", "serves": []string{theirs.Address + "@v1"}, "fields": afterMerge}},
		{"a set of serves to another project's requirement", rig.issue,
			map[string]any{"op": "set", "node": check.Address, "serves": []string{own.Address, theirs.Address}}},
		{"a text op that carries serves", rig.issue,
			map[string]any{"op": "text", "node": check.Address, "text": "Reworded.", "serves": []string{theirs.Address}}},
		{"a move of the check under another project's requirement", rig.issue,
			map[string]any{"op": "move", "node": check.Address, "under": theirs.Address}},
		{"a move of the check through the other issue's route", other,
			map[string]any{"op": "move", "node": check.Address, "under": theirs.Address}},
		{"a move of the served requirement under another project's message", rig.issue,
			map[string]any{"op": "move", "node": own.Address, "under": rig.message(other)}},
		{"a move of the served requirement through the other issue's route", other,
			map[string]any{"op": "move", "node": own.Address, "under": rig.message(other)}},
	}
	for _, row := range rows {
		response := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+row.issue+"/node-operations",
			map[string]any{"ops": []map[string]any{row.op}}, "alice")
		if response.Code == http.StatusOK {
			t.Errorf("%s: 200 %s, want a refusal", row.name, response.Body.String())
		} else {
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			t.Logf("%s: %d %s %s", row.name, response.Code, refusal.Code, refusal.Error)
		}
	}
	// The control: the same set, naming a second requirement of the check's own issue, is taken.
	second := rig.requirement(rig.issue)
	rig.ops(rig.issue, false, map[string]any{"op": "set", "node": check.Address, "serves": []string{own.Address, second.Address}})
	var across, within int64
	if err := rig.database.Pool.QueryRow(t.Context(), crossIssueServes).Scan(&across, &within); err != nil {
		t.Fatal(err)
	}
	if across != 0 || within != 2 {
		t.Errorf("the store holds %d serves from a check to a requirement of another issue and %d within one issue, want none and the check's two", across, within)
	}
}
