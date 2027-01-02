//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestAnIssueReadLeavesOutWhatRestsOnAnUnseenProject: a design gate of a visible issue can rest on a
// document, and its start can wait for an issue, of a project that the reader does not see. A hold is told only where the
// reader sees what it rests on: a blocker or a child that the daemon names, else an unmet blocker or an open child, or every
// issue above.
func TestAnIssueReadLeavesOutWhatRestsOnAnUnseenProject(t *testing.T) {
	t.Parallel()
	serving := testserver.TestServerOptions{}
	serving.ParentStatusRuleProjects = []string{apitest.SightSeen}
	rig := testserver.NewBrokerTokenRigOn(t, serving)
	var parent, child, own string
	fixture := routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		file := func(title string, body map[string]any) string {
			body["project"], body["title"], body["force"] = apitest.SightSeen, title, true
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		parent = file("Legion runs this tree", map[string]any{"labels": []string{"legion"}})
		child = file("Waits for its start", map[string]any{"parent": parent})
		apitest.RequireTaken(t, "set the child todo", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}), http.StatusOK)
		own = testserver.CreateIssueDocument(t, rig.Handler, child, "criteria.md", "What it must do.\n").ID
	})
	hidden := testserver.CreateIssueDocument(t, rig.Handler, fixture.Hidden.Issue, "planted79spec.md", "What its root must do.\n").ID
	apitest.SeedExec(t, rig.Database, "a gate on a visible and on an unseen document", `
		insert into design_gates (issue, step, artifact_id, holds) values ($1, 'criteria', $2, true), ($1, 'spec', $3, true)`, child, own, hidden)
	apitest.NameLegionDaemon(t, rig.Handler, apitest.SightSeen, "http://legion.example.invalid")
	apitest.SeedLegionObservation(t, rig.Database, apitest.SightSeen, legion.AdmissionKey, legion.FieldAdmission,
		fmt.Sprintf(`{"blocked":[{"issue":%q,"blockedBy":[%q]}]}`, child, fixture.Hidden.Issue), time.Now())
	type issueRead struct {
		DesignGates []struct {
			Step string `json:"step"`
		} `json:"design_gates"`
		StartWait       string `json:"start_wait"`
		StartHoldReason string `json:"start_hold_reason"`
	}
	for _, recorded := range []bool{false, true} {
		if recorded {
			apitest.SeedLegionObservation(t, rig.Database, apitest.SightSeen, child, legion.FieldPhase, `"unrecorded"`, time.Now())
		}
		for _, reader := range []struct{ login, steps, wait string }{
			{apitest.SightControl, "criteria spec", "dependency"},
			{apitest.SightOutsider, "criteria", "awaiting_daemon"},
		} {
			for _, path := range []string{"/api/v1/issues/" + child, "/api/v2/issues/" + child + "?include=design_gates,legion"} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader.login)
				apitest.RequireTaken(t, "read the issue", response, http.StatusOK)
				read := apitest.DecodeBody[issueRead](t, response)
				var steps []string
				for _, gate := range read.DesignGates {
					steps = append(steps, gate.Step)
				}
				if got := strings.Join(steps, " "); got != reader.steps {
					t.Errorf("%s as %s: the design gates are of %q, want %q", path, reader.login, got, reader.steps)
				}
				if strings.HasPrefix(path, "/api/v2/") && read.StartWait != reader.wait {
					t.Errorf("%s as %s, recorded %t: start_wait is %q, want %q", path, reader.login, recorded, read.StartWait, reader.wait)
				}
				if body := response.Body.String(); reader.login == apitest.SightOutsider && (strings.Contains(body, hidden) || strings.Contains(body, fixture.Hidden.Issue)) {
					t.Errorf("%s as %s names what rests on HIDDEN: %s", path, reader.login, body)
				}
			}
		}
	}

	observed := time.Now()
	observe := func(issue, field, value string) {
		observed = observed.Add(time.Second)
		apitest.SeedLegionObservation(t, rig.Database, apitest.SightSeen, issue, field, value, observed)
	}
	patch := func(issue string, body map[string]any) {
		apitest.RequireTaken(t, "patch "+issue, rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, body), http.StatusOK)
	}
	file := func(project, title string, body map[string]any) string {
		body["project"], body["title"], body["force"] = project, title, true
		return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
	}
	const (
		alone    = "task_stopped label_off close_waits at_work unclassified "
		above    = "design_gate tree_parked tree_closed ancestry root_awaiting_person "
		blocked  = "dispatch_blocker "
		children = "children_first awaiting_children "
		unknown  = "a_word_of_tomorrow"
	)
	reasons := strings.Fields(alone + above + blocked + children + unknown)
	for _, round := range []struct {
		around string
		change func()
		heldBy string
		told   string
	}{
		{"its blocker and the child it waits for are of HIDDEN", func() {
			file(apitest.SightHidden, "Under a visible issue", map[string]any{"parent": child})
			patch(child, map[string]any{"needs_add": []string{fixture.Hidden.Issue}})
			patch(file(apitest.SightSeen, "A child in the icebox", map[string]any{"parent": child}), map[string]any{"status": "icebox"})
		}, "", alone + above},
		{"one blocker and one child are visible", func() {
			file(apitest.SightSeen, "Another child of the issue", map[string]any{"parent": child})
			patch(child, map[string]any{"needs_add": []string{file(apitest.SightSeen, "Holds the issue", map[string]any{})}})
		}, "", alone + above + blocked + children},
		{"the daemon names one of HIDDEN alone", func() {}, fmt.Sprintf("%q", fixture.Hidden.Issue), alone + above},
		{"the daemon names one of HIDDEN and a visible one", func() {}, fmt.Sprintf("%q,%q", fixture.Hidden.Issue, parent), alone + above + blocked + children},
		{"its tree stands under HIDDEN", func() {
			patch(parent, map[string]any{"parent": file(apitest.SightHidden, "Stands over the tree", map[string]any{})})
		}, "", alone + blocked + children},
	} {
		round.change()
		for phase, unheld := range map[string]string{"unrecorded": "awaiting_daemon", "held": "held"} {
			observe(child, legion.FieldPhase, fmt.Sprintf("%q", phase))
			for _, reason := range reasons {
				observe(legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"held":[{"issue":%q,"reason":%q,"heldBy":[%s]}]}`, child, reason, round.heldBy))
				whole := "held " + reason
				if reason == legion.HoldDesignGate {
					whole = "approval " + reason
				}
				for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
					want := whole
					if reason == unknown || reader == apitest.SightOutsider && !slices.Contains(strings.Fields(round.told), reason) {
						want = unheld + " "
					}
					response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+child+"?include=legion", nil, reader)
					apitest.RequireTaken(t, "read the issue", response, http.StatusOK)
					read := apitest.DecodeBody[issueRead](t, response)
					if got := read.StartWait + " " + read.StartHoldReason; got != want {
						t.Errorf("%s, phase %s, held for %s, as %s: the wait is %q, want %q", round.around, phase, reason, reader, got, want)
					}
				}
			}
		}
	}
}
