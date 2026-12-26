package api

import (
	"net/http"
	"testing"
	"time"
)

// A second, independent reading of the fail-open FEATURE-TREE measured at #14085's head: in a
// project the parent-status rule does NOT list, does a managing parent get to undo a stop that a
// PERSON placed?
//
// This matters because of how my own earlier measurement was built. Every case in
// TestWhatTheDispatchBoundaryDoesWithTheRetiredChildActions uses childStatusRigOn, whose first
// statement is `serving.parentStatusRuleProjects = []string{brokerTestProject}`, so it only ever
// ran the LISTED path. Those 403s are therefore evidence about a listed project and nothing more,
// and they must not be cited as evidence that a parent cannot undo a person's stop.
//
// The pair is the point: the same person's stop, the same parent write, in a listed project and an
// unlisted one. If the listed arm refuses and the unlisted arm accepts, the boundary holds only
// because listedProtected happens to cover it, which is incidental rather than enforced.
func TestWhetherAnUnlistedProjectLetsAParentUndoAPersonsStop(t *testing.T) {
	t.Parallel()
	for _, project := range []struct {
		name   string
		listed bool
	}{
		{"listed, the only path my earlier measurement ran", true},
		{"unlisted, the path it never ran", false},
	} {
		t.Run(project.name, func(t *testing.T) {
			t.Parallel()
			serving := testServerOptions{}
			rig := legionStatusRigForParentStopTest(t, serving, project.listed)
			parent := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			child := rig.issue(t, []string{"legion"}, parent, "todo")

			// A PERSON stops it. R35 gives releasing this stop to a person or the controller,
			// never to the managing parent.
			setChildStatusAsPerson(t, rig, child, "icebox")
			requireChildStatus(t, rig, child, "icebox")

			before := childStatusSnapshotOf(t, rig, child)
			architect := rig.provenSession(t, childStatusArchitect)
			answer := architect.send(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{
				"status": "todo",
				"actor": map[string]any{
					"kind": "session", "id": childStatusArchitect,
					"origin": map[string]any{"cwd": "/home/legion", "machine": "legion-pod", "host": "omp"},
				},
			})

			// INFRA-3570's owner ruled at 2026-12-26T10:38:33Z that both policies belong in one
			// scoped correction, "with permission only for the parent's own park and refusal
			// after a person or controller stop". So the unlisted path's correct behaviour is
			// decided: it must refuse here too, and the assertion below is sanctioned rather
			// than a guess. Until that correction lands the unlisted arm is RED, and that red is
			// the defect it documents, not a broken test.
			t.Logf("listed=%t: the parent's todo over a person's stop answered %d: %s",
				project.listed, answer.Code, answer.Body.String())
			if answer.Code == http.StatusOK {
				after := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
				t.Errorf("FAIL-OPEN with listed=%t: the managing parent's todo over a PERSON's stop was accepted (%d). "+
					"R35 gives that release to a person or the controller, and INFRA-3570's owner ruled on 2026-12-26 "+
					"that the unlisted path must refuse it too, permitting only the parent's own park. "+
					"The child now reads: %s",
					project.listed, answer.Code, after.Body.String())
				return
			}
			requireChildStatusUnchanged(t, rig, before, child)
		})
	}
}

// The one line that decides which path runs. childStatusRigOn always lists the project; this takes
// the same rig and lets the listing be chosen, so the two arms differ in exactly that and nothing
// else.
func legionStatusRigForParentStopTest(t *testing.T, serving testServerOptions, listed bool) *legionStatusRig {
	t.Helper()
	if listed {
		serving.parentStatusRuleProjects = []string{brokerTestProject}
	}
	serving.settle = time.Hour
	rig := newLegionStatusRigOn(t, serving)
	requireTaken(t, "bind the status controller without granting P0", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": nil, "status_session": childStatusController, "revision": 1}), http.StatusOK)
	requireTaken(t, "require proven sessions", rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+brokerTestProject+"/proven-sessions", map[string]any{}), http.StatusOK)
	return rig
}
