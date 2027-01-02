//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

type holdReads struct{ asked atomic.Int64 }

func (r *holdReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select i.key, (with recursive ancestors") {
		r.asked.Add(1)
	}
	return ctx
}

func (r *holdReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAnIssueReadLeavesOutWhatRestsOnAnUnseenProject: a design gate of a visible issue can rest on a
// document, and its start can wait for an issue, of a project that the reader does not see. A hold is told only where the
// reader sees what it rests on: a blocker or a child that the daemon names, else an unmet blocker or an open child; or every
// issue above and every one that the daemon names, and for a design gate also the documents of the gates of these issues. The
// list of what the daemon reported tells the same holds, and names in them only issues that the reader sees.
func TestAnIssueReadLeavesOutWhatRestsOnAnUnseenProject(t *testing.T) {
	t.Parallel()
	holds := &holdReads{}
	serving := testserver.TestServerOptions{Tracer: holds}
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
	gateOfHidden := func(what, statement string, args ...any) {
		apitest.SeedExec(t, rig.Database, what, statement, append(args, hidden)...)
	}
	reported := func(reader string, from, to time.Time) []string {
		query := url.Values{"field": {legion.FieldAdmission}, "from": {from.UTC().Format(time.RFC3339Nano)}, "to": {to.UTC().Format(time.RFC3339Nano)}}
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/projects/"+apitest.SightSeen+"/legion/observations?"+query.Encode(), nil, reader)
		apitest.RequireTaken(t, "read what the daemon reported", response, http.StatusOK)
		var values []string
		for _, item := range apitest.DecodeBody[struct {
			Items []struct {
				Value any `json:"value"`
			} `json:"items"`
		}](t, response).Items {
			value, err := json.Marshal(item.Value)
			if err != nil {
				t.Fatal(err)
			}
			values = append(values, string(value))
		}
		return values
	}
	admission := func(reason string, heldBy []string) string {
		value, err := json.Marshal(map[string]any{"held": []legion.HeldIssue{{Issue: child, Reason: reason, HeldBy: heldBy}}})
		if err != nil {
			t.Fatal(err)
		}
		return string(value)
	}
	const (
		alone    = "task_stopped label_off close_waits at_work unclassified "
		gate     = "design_gate "
		above    = "tree_parked tree_closed ancestry root_awaiting_person "
		blocked  = "dispatch_blocker "
		children = "children_first awaiting_children "
		unknown  = "a_word_of_tomorrow"
	)
	reasons := strings.Fields(alone + gate + above + blocked + children + unknown)
	root := file(apitest.SightHidden, "Stands over the tree", map[string]any{})
	for _, round := range []struct {
		around       string
		change       func()
		unseen, seen []string
		told         string
	}{
		{"its blocker, the child it waits for and a document of its gate are of HIDDEN", func() {
			file(apitest.SightHidden, "Under a visible issue", map[string]any{"parent": child})
			patch(child, map[string]any{"needs_add": []string{fixture.Hidden.Issue}})
			patch(file(apitest.SightSeen, "A child in the icebox", map[string]any{"parent": child}), map[string]any{"status": "icebox"})
		}, nil, nil, alone + above},
		{"a document of the gate of its tree is of HIDDEN", func() {
			gateOfHidden("the gate of the tree on the unseen document", `update design_gates set issue = $1 where artifact_id = $2`, parent)
		}, nil, nil, alone + above},
		{"every document of both gates is visible", func() {
			gateOfHidden("no gate on the unseen document", `delete from design_gates where artifact_id = $1`)
		}, nil, nil, alone + gate + above},
		{"one blocker and one child are visible", func() {
			file(apitest.SightSeen, "Another child of the issue", map[string]any{"parent": child})
			patch(child, map[string]any{"needs_add": []string{file(apitest.SightSeen, "Holds the issue", map[string]any{})}})
		}, nil, nil, alone + gate + above + blocked + children},
		{"the daemon names one of HIDDEN alone", func() {}, []string{fixture.Hidden.Issue}, nil, alone},
		{"the daemon names one of HIDDEN and a visible one", func() {}, []string{fixture.Hidden.Issue}, []string{parent}, alone + blocked + children},
		{"the daemon names a visible one alone", func() {}, nil, []string{parent}, alone + gate + above + blocked + children},
		{"its tree stands under HIDDEN", func() {
			patch(parent, map[string]any{"parent": root})
		}, nil, nil, alone + blocked + children},
		{"its tree left HIDDEN, and the daemon names the root of before", func() {
			patch(parent, map[string]any{"parent": nil})
		}, []string{root}, nil, alone},
	} {
		round.change()
		heldBy := slices.Concat(round.unseen, round.seen)
		for phase, unheld := range map[string]string{"unrecorded": "awaiting_daemon", "held": "held"} {
			observe(child, legion.FieldPhase, fmt.Sprintf("%q", phase))
			from := observed.Add(500 * time.Millisecond)
			observe(legion.AdmissionKey, legion.FieldAdmission, `{}`)
			whole, held := []string{`{}`}, []string{`{}`}
			for _, reason := range reasons {
				observe(legion.AdmissionKey, legion.FieldAdmission, admission(reason, heldBy))
				told := slices.Contains(strings.Fields(round.told), reason)
				whole = append(whole, admission(reason, heldBy))
				if told {
					held = append(held, admission(reason, round.seen))
				} else {
					held = append(held, admission("", nil))
				}
				wait := "held " + reason
				if reason == legion.HoldDesignGate {
					wait = "approval " + reason
				}
				for _, reader := range []string{apitest.SightControl, apitest.SightOutsider} {
					want := wait
					if reader == apitest.SightOutsider && !told {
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
			for _, reader := range []struct {
				login string
				want  []string
				asked int64
			}{{apitest.SightControl, whole, 0}, {apitest.SightOutsider, slices.Compact(held), 2}} {
				before := holds.asked.Load()
				got := reported(reader.login, from, observed.Add(500*time.Millisecond))
				if !slices.Equal(got, reader.want) {
					t.Errorf("%s, phase %s, as %s: the daemon's holds are\n%s\nwant\n%s", round.around, phase, reader.login, strings.Join(got, "\n"), strings.Join(reader.want, "\n"))
				}
				if asked := holds.asked.Load() - before; asked != reader.asked {
					t.Errorf("%s, as %s: %d statements read the issues above for %d holds, want %d", round.around, reader.login, asked, len(reasons), reader.asked)
				}
			}
		}
	}

	observe(legion.AdmissionKey, legion.FieldAdmission, `{}`)
	from, before := observed.Add(500*time.Millisecond), holds.asked.Load()
	observe(legion.AdmissionKey, legion.FieldAdmission, strings.ReplaceAll(admission("tree_parked", nil), child, fixture.Hidden.Issue))
	if got := reported(apitest.SightOutsider, from, observed.Add(500*time.Millisecond)); len(got) != 0 {
		t.Errorf("a hold of an issue of HIDDEN alone is a change for a reader who does not see it:\n%s", strings.Join(got, "\n"))
	}
	if asked := holds.asked.Load() - before; asked != 0 {
		t.Errorf("%d statements read the issues above an issue of HIDDEN, want none", asked)
	}
}
