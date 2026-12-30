//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// A pointer to a constraint on another issue is refused, whether the writer may see that issue or not, and in the words
// that a constraint which does not exist gets. A refusal leaves the pointers as they were.
//
// If this test fails because it is brittle, delete it.
func TestAPointerToAConstraintOfAnotherIssueIsRefusedAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	private := apitest.CreateInteractionIssue(t, rig.Handler, "PRIV", "Private issue", "Private text.")
	other := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]string{"project": "RSN", "title": "Another issue", "spec": "Other text."}, "alice")
	if other.Code != http.StatusCreated {
		t.Fatalf("create the other issue: %d %s", other.Code, other.Body.String())
	}
	otherKey := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, other).Key
	seed := func(project, issue string) string {
		id := uuid.NewString()
		apitest.SeedExec(t, rig.Database, "make a constraint", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, project_key, made_at, made_by, source_event)
			values ('constraint', $1, 'constraint', 'project', 'live', '{"standard":"A rule","reference":"The source"}', $2, now(), '{"kind":"user","id":"alice"}', 0)`, id, project)
		if issue != "" {
			apitest.SeedExec(t, rig.Database, "place it", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('constraint', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"alice"}', 0, true)`, id, issue)
		}
		return id
	}
	here, second, unplaced := seed("RSN", rig.Issue), seed("RSN", rig.Issue), seed("RSN", "")
	refused := map[string]string{
		"a constraint on another issue":    seed("RSN", otherKey),
		"a constraint on a hidden issue":   seed("RSN", private.Key),
		"a constraint of a hidden project": seed("PRIV", ""),
	}
	apitest.SeedExec(t, rig.Database, "make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	testserver.SeedMember(t, rig.Database, rig.Deps, "pointer-full@example.com", "full", "RSN")
	testserver.SeedMember(t, rig.Database, rig.Deps, "pointer-limited@example.com", "restricted", "RSN")
	address := func(id string) string { return "dispatch://constraint/" + id }
	for _, login := range []string{"pointer-full@example.com", "pointer-limited@example.com"} {
		t.Run(login, func(t *testing.T) {
			send := func(action, from, to string) *httptest.ResponseRecorder {
				body := map[string]any{"kind": graphstore.TupleConstrainedBy, "action": action, "to": address(to)}
				if from != "" {
					body["from"] = address(from)
				}
				return rig.Post(apitest.NodePath(rig.RequirementNode, "pointers"), body, login)
			}
			write := func(action, from, to string) {
				t.Helper()
				if answer := send(action, from, to); answer.Code != http.StatusOK {
					t.Fatalf("%s from %q to %q: %d %s", action, from, to, answer.Code, answer.Body.String())
				}
			}
			held := func() []string {
				return rig.Current(refs.BlockNodeKind, rig.RequirementNode, graphstore.TupleConstrainedBy)
			}
			write("append", "", here)
			write("append", "", unplaced)
			before := held()
			for name, id := range refused {
				for _, test := range []struct{ action, from, to string }{
					{"append", "", id}, {"retract", "", id}, {"retarget", here, id}, {"retarget", id, second},
				} {
					absent := uuid.NewString()
					answer, missing := send(test.action, test.from, test.to),
						send(test.action, strings.ReplaceAll(test.from, id, absent), strings.ReplaceAll(test.to, id, absent))
					got := strings.ReplaceAll(answer.Body.String(), id, "<id>")
					want := strings.ReplaceAll(missing.Body.String(), absent, "<id>")
					if answer.Code != http.StatusNotFound || missing.Code != http.StatusNotFound || got != want {
						t.Errorf("%s of %s: %d %s, want the 404 of a constraint that does not exist: %d %s",
							test.action, name, answer.Code, got, missing.Code, want)
					}
				}
			}
			if after := held(); !slices.Equal(before, after) {
				t.Errorf("the refusals changed the pointers from %v to %v", before, after)
			}
			write("retarget", here, second)
			write("retract", "", second)
			write("retract", "", unplaced)
			if left := held(); len(left) != 0 {
				t.Errorf("the pointers left are %v, want none", left)
			}
		})
	}
}
