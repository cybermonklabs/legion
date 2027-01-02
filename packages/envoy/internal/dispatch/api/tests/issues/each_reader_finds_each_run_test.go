//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/issuerecords"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type readRun struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Role       string     `json:"role"`
	Type       string     `json:"type"`
	Agent      string     `json:"agent"`
	Session    string     `json:"session"`
	Generation *int64     `json:"generation"`
	StartedAt  *time.Time `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	Result     string     `json:"result"`
	EndCommit  string     `json:"end_commit"`
	Report     string     `json:"report"`

	Model       string `json:"model"`
	StartCommit string `json:"start_commit"`
}

func (f *runsOfBothForms) requireRuns(t *testing.T, where string, read []readRun, want map[string]formRun) {
	t.Helper()
	names := map[string]string{}
	for name, run := range f.every() {
		names[run.id] = name
	}
	for _, run := range read {
		if name := names[run.ID]; want[name].id != run.ID {
			t.Errorf("%s shows the run %q (%s), which is not for this reader", where, name, run.ID)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		run := want[name]
		var found []readRun
		for _, one := range read {
			if one.ID == run.id {
				found = append(found, one)
			}
		}
		if len(found) != 1 {
			t.Errorf("%s shows the run %q %d times, want once", where, name, len(found))
			continue
		}
		got := found[0]
		if got.Kind != run.kind || got.Role != run.role || got.Result != run.result || !sameMoment(got.StartedAt, &run.start) || !sameMoment(got.EndedAt, run.end) {
			t.Errorf("%s shows the run %q as %s/%s from %v to %v with the result %q, want %s/%s from %v to %v with %q", where, name,
				got.Kind, got.Role, moment(got.StartedAt), moment(got.EndedAt), got.Result, run.kind, run.role, run.start, moment(run.end), run.result)
		}
		if got.EndCommit != run.commit || got.Report != run.report {
			t.Errorf("%s shows the run %q ended at the commit %q with the report %q, want %q and %q", where, name, got.EndCommit, got.Report, run.commit, run.report)
		}
		if got.Model != run.model || got.StartCommit != run.startCommit {
			t.Errorf("%s shows the run %q on the model %q from the commit %q, want %q and %q", where, name, got.Model, got.StartCommit, run.model, run.startCommit)
		}
		if got.Type != run.roleType {
			t.Errorf("%s shows the run %q of the type %q, want %q", where, name, got.Type, run.roleType)
		}
		if name != "silent" && got.Session != "dispatch" && (got.Agent != run.agent || got.Session != run.session()) {
			t.Errorf("%s shows the run %q by the agent %q in the session %q, want %q and %q", where, name, got.Agent, got.Session, run.agent, run.session())
		}
		if run.generation == 0 && got.Generation != nil || run.generation != 0 && (got.Generation == nil || *got.Generation != run.generation) {
			t.Errorf("%s shows the run %q of the generation %v, want %d, and none for 0", where, name, apitest.AsJSON(t, got.Generation), run.generation)
		}
	}
}

func sameMoment(got, want *time.Time) bool {
	return got == nil && want == nil || got != nil && want != nil && got.Equal(*want)
}

func moment(at *time.Time) any {
	if at == nil {
		return "none"
	}
	return at.UTC()
}

func TestEachReaderFindsEachRunOnce(t *testing.T) {
	t.Parallel()
	f := newRunsOfBothForms(t)
	readers := []struct {
		name string
		testserver.TourCaller
	}{{"insider", f.insider}, {"outsider", f.outsider}}
	get := func(t *testing.T, path string, reader testserver.TourCaller) []byte {
		t.Helper()
		return apitest.WantStatus(t, reader.Login+" reads "+path,
			apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, reader.Login), http.StatusOK).Body.Bytes()
	}
	decode := func(t *testing.T, raw []byte, into any) {
		t.Helper()
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	page := func(t *testing.T, reader testserver.TourCaller) []readRun {
		t.Helper()
		var steps struct {
			Items []readRun `json:"items"`
		}
		decode(t, get(t, "/api/v2/issues/"+f.Issue.Key+"/steps?limit=200", reader), &steps)
		return steps.Items
	}
	export := func(t *testing.T, options issuerecords.Options) []readRun {
		t.Helper()
		var lines bytes.Buffer
		if _, err := issuerecords.Write(t.Context(), f.Database, options, &lines); err != nil {
			t.Fatalf("export %v: %v", options, err)
		}
		var runs []readRun
		for line := range bytes.Lines(lines.Bytes()) {
			var kind struct {
				Record string `json:"record"`
			}
			decode(t, line, &kind)
			if kind.Record != "step" {
				continue
			}
			var run readRun
			decode(t, line, &run)
			runs = append(runs, run)
		}
		return runs
	}
	taken := func(t *testing.T, reader testserver.TourCaller) []readRun {
		t.Helper()
		var read struct {
			Runs []readRun `json:"runs"`
		}
		decode(t, get(t, "/api/v2/issues/"+f.Issue.Key+"/runs", reader), &read)
		return read.Runs
	}
	runsRevision := func(t *testing.T) int64 {
		t.Helper()
		path := "/api/v2/issues/" + f.Issue.Key + "?include=legion&exclude=artifacts"
		return apitest.DecodeLegionIssue(t, apitest.LegionOfIssue(t, path, get(t, path, f.insider))).RunsRevision
	}

	t.Run("page and list", func(t *testing.T) {
		for _, reader := range readers {
			want := f.seenBy(reader.TourCaller)
			f.requireRuns(t, "the page for the "+reader.name, page(t, reader.TourCaller), want)
			for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + f.project() + "/issues"} {
				var listed struct {
					Items []struct {
						Steps []readRun `json:"steps"`
						Count int       `json:"step_count"`
					} `json:"items"`
				}
				decode(t, get(t, path+"?include=steps&key="+f.Issue.Key, reader.TourCaller), &listed)
				if len(listed.Items) != 1 {
					t.Fatalf("%s lists %d issues for the %s, want the one that holds the runs", path, len(listed.Items), reader.name)
				}
				f.requireRuns(t, "the list "+path+" for the "+reader.name, listed.Items[0].Steps, want)
				if got := listed.Items[0].Count; got != len(want) {
					t.Errorf("the list %s counts %d runs for the %s, want %d", path, got, reader.name, len(want))
				}
			}
		}
	})

	t.Run("runs", func(t *testing.T) {
		for _, reader := range readers {
			want := f.seenBy(reader.TourCaller)
			want["silent"] = f.silent
			f.requireRuns(t, "the runs for the "+reader.name, taken(t, reader.TourCaller), want)
		}
	})

	t.Run("export", func(t *testing.T) {
		every := f.seenBy(f.insider)
		whole := export(t, issuerecords.Options{Projects: []string{f.project(), f.teamProject()}})
		f.requireRuns(t, "the export with both projects", whole, every)
		part := export(t, issuerecords.Options{Projects: []string{f.project()}})
		f.requireRuns(t, "the export without the restricted project", part, every)
		for _, test := range []struct {
			name       string
			read       []readRun
			restricted bool
		}{{"with both projects", whole, false}, {"without the restricted project", part, true}} {
			for name, run := range every {
				agent, session := run.agent, run.session()
				if test.restricted && strings.HasPrefix(name, "restricted ") {
					agent, session = "dispatch", "dispatch"
				}
				for _, got := range test.read {
					if got.ID == run.id && (got.Agent != agent || got.Session != session) {
						t.Errorf("the export %s names the agent %q and the session %q of the run %q, want %q and %q",
							test.name, got.Agent, got.Session, name, agent, session)
					}
				}
			}
		}
	})

	t.Run("blocker evidence", func(t *testing.T) {
		for _, reader := range readers {
			var read struct {
				Evidence struct {
					Generations []struct {
						Generation int64 `json:"generation"`
					} `json:"generations"`
					Merges []struct {
						Number int `json:"number"`
					} `json:"merges"`
				} `json:"blocker_evidence"`
			}
			decode(t, get(t, "/api/v2/issues/"+f.Issue.Key+"?include=blocker_evidence", reader.TourCaller), &read)
			want := f.seenBy(reader.TourCaller)
			for _, name := range slices.Sorted(maps.Keys(want)) {
				if want[name].kind != "merge" {
					continue
				}
				found := 0
				for _, merge := range read.Evidence.Merges {
					if merge.Number == want[name].pull {
						found++
					}
				}
				if found != 1 {
					t.Errorf("the evidence for the %s shows the run %q %d times, want once", reader.name, name, found)
				}
			}
			if got, merges := len(read.Evidence.Merges), map[string]int{"insider": 5, "outsider": 4}[reader.name]; got != merges {
				t.Errorf("the evidence for the %s shows %d merges, want %d", reader.name, got, merges)
			}
			for _, generation := range read.Evidence.Generations {
				if generation.Generation == 0 {
					t.Errorf("the evidence for the %s names the generation 0", reader.name)
				}
			}
		}
	})

	t.Run("day changes", func(t *testing.T) {
		for _, reader := range readers {
			var day struct {
				Changes []struct {
					Node string `json:"node"`
					Kind string `json:"kind"`
				} `json:"changes"`
			}
			decode(t, get(t, "/api/v2/workflow-changes?day="+formDay.Format(time.DateOnly), reader.TourCaller), &day)
			got := map[string]bool{}
			for _, change := range day.Changes {
				if change.Kind == "acceptance" {
					got[change.Node] = true
				}
			}
			want := map[string]string{f.shown["acceptance"].id: "acceptance"}
			if reader.TourCaller == f.insider {
				want[f.hidden["acceptance"].id] = "restricted acceptance"
			}
			for id, name := range want {
				if !got[id] {
					t.Errorf("the changes of the day miss the run %q for the %s", name, reader.name)
				}
			}
			if len(got) > len(want) {
				t.Errorf("the changes of the day name %d acceptances to the %s, want %d", len(got), reader.name, len(want))
			}
		}
	})

	t.Run("CI rule", func(t *testing.T) {
		for _, reader := range readers {
			var results apitest.IssueResults
			decode(t, get(t, "/api/v1/issues/"+f.Issue.Key+"/results", reader.TourCaller), &results)
			recorded := apitest.CheckOf(t, results, formCheck).Results
			if len(recorded) != 1 || recorded[0].Role != f.shown["ended step"].role {
				t.Fatalf("the %s reads the results %+v, want the one of the run \"ended step\"", reader.name, recorded)
			}
			if reason := recorded[0].NotCounted; reason != "" {
				t.Errorf("the rule misses the run \"ended step\" for the %s: its result does not count, because %q", reader.name, reason)
			}
		}
	})

	t.Run("workflow", func(t *testing.T) {
		attempts := map[string]formRun{"silent": f.silent}
		for name, run := range f.seenBy(f.insider) {
			if !strings.Contains(name, "older") {
				attempts[name] = run
			}
		}
		type place struct {
			Key      string `json:"place_key"`
			Revision string `json:"revision"`
		}
		type attempt struct {
			ID       string `json:"id"`
			Launches []struct {
				Session   string `json:"session"`
				Agent     string `json:"agent_key"`
				Placement *place `json:"placement"`
			} `json:"launches"`
			Report *struct {
				Session string `json:"session"`
			} `json:"report"`
			Step *readRun `json:"step"`
		}
		path := "/workflow"
		for _, reader := range append(readers, struct {
			name string
			testserver.TourCaller
		}{"daemon of the issue's project", f.Daemon}) {
			response := apitest.WantStatus(t, reader.name+" reads the workflow", f.Call(t, http.MethodGet, path, reader.TourCaller, nil), http.StatusOK)
			var workflow struct {
				Attempts []attempt `json:"attempts"`
			}
			decode(t, response.Body.Bytes(), &workflow)
			for _, name := range slices.Sorted(maps.Keys(attempts)) {
				if found := len(slices.DeleteFunc(slices.Clone(workflow.Attempts), func(a attempt) bool { return a.ID != attempts[name].id })); found != 1 {
					t.Errorf("the workflow for the %s shows the run %q %d times, want once", reader.name, name, found)
				}
			}
			if len(workflow.Attempts) != 14 {
				t.Errorf("the workflow for the %s has %d attempts, want 14", reader.name, len(workflow.Attempts))
			}
			for _, name := range []string{"acceptance", "merge", "step"} {
				run := f.hidden[name]
				for field, word := range map[string]string{"agent": run.agent, "session": run.session(), "place": run.placeKey()} {
					if named := strings.Contains(response.Body.String(), word); named != (reader.name != "outsider") {
						t.Errorf("the workflow names the %s of the run \"restricted %s\" to the %s: %t", field, name, reader.name, named)
					}
				}
			}
			if reader.name != "daemon of the issue's project" {
				var runs []readRun
				for _, one := range workflow.Attempts {
					if one.Step != nil {
						runs = append(runs, *one.Step)
					}
				}
				want := f.seenBy(reader.TourCaller)
				maps.DeleteFunc(want, func(name string, _ formRun) bool { return strings.Contains(name, "older") })
				f.requireRuns(t, "the workflow for the "+reader.name, runs, want)
				continue
			}
			for _, one := range workflow.Attempts {
				for name, run := range f.hidden {
					if one.ID == run.id && (len(one.Launches) != 1 || one.Launches[0].Session != run.session() || one.Launches[0].Agent != run.agent ||
						one.Launches[0].Placement == nil || one.Launches[0].Placement.Key != run.placeKey() || one.Report == nil || one.Report.Session != run.session()) {
						t.Errorf("the daemon of the issue's project reads the run \"restricted %s\" as %+v, want its agent, session and place", name, one)
					}
				}
			}
		}
	})

	t.Run("timeline", func(t *testing.T) {
		type timelineRun struct {
			Session   string     `json:"session_id"`
			Agent     string     `json:"agent"`
			StartedAt *time.Time `json:"started_at"`
			EndedAt   *time.Time `json:"ended_at"`
			Result    string     `json:"result"`
		}
		parent := apitest.CreateIssue(t, f.Handler, map[string]string{"project": f.project(), "title": "The issue above the runs"}, f.insider.Login).Key
		apitest.SeedExec(t, f.Database, "the issue as a started child", `update issues set parent_key = $2, status = 'in_progress' where key = $1`, f.Issue.Key, parent)
		for _, reader := range readers {
			for _, issue := range []string{f.Issue.Key, parent} {
				var read struct {
					Timeline struct {
						Tasks []struct {
							Runs []timelineRun `json:"runs"`
						} `json:"tasks"`
						Children []struct {
							Runs []timelineRun `json:"runs"`
						} `json:"child_issues"`
					} `json:"timeline"`
				}
				decode(t, get(t, "/api/v2/issues/"+issue+"?exclude=artifacts&include=timeline", reader.TourCaller), &read)
				var runs []timelineRun
				for _, task := range read.Timeline.Tasks {
					runs = append(runs, task.Runs...)
				}
				for _, child := range read.Timeline.Children {
					runs = append(runs, child.Runs...)
				}
				where := "the timeline of " + map[string]string{f.Issue.Key: "the issue", parent: "the issue above it"}[issue] + " for the " + reader.name
				want := f.seenBy(reader.TourCaller)
				if len(runs) != len(want) {
					t.Errorf("%s shows %d runs, want %d", where, len(runs), len(want))
				}
				for _, name := range slices.Sorted(maps.Keys(want)) {
					run, found := want[name], 0
					for _, got := range runs {
						if !sameMoment(got.StartedAt, &run.start) {
							continue
						}
						found++
						if got.Session != run.session() || got.Agent != run.agent || got.Result != run.result || !sameMoment(got.EndedAt, run.end) {
							t.Errorf("%s shows the run %q by %q in %q, ended at %v with %q, want %q in %q, %v and %q", where, name,
								got.Agent, got.Session, moment(got.EndedAt), got.Result, run.agent, run.session(), moment(run.end), run.result)
						}
					}
					if found != 1 {
						t.Errorf("%s shows the run %q %d times, want once", where, name, found)
					}
				}
			}
		}
		apitest.SeedExec(t, f.Database, "the issue without an issue above it", `update issues set parent_key = null where key = $1`, f.Issue.Key)
	})

	open := runsRevision(t)
	f.endRunning(t, "running merge")
	afterMerge := runsRevision(t)
	f.endRunning(t, "running step")
	afterStep := runsRevision(t)
	t.Run("a run ends", func(t *testing.T) {
		if afterMerge <= open {
			t.Errorf("the live view misses the end of the run \"running merge\": runs_revision stays at %d", open)
		}
		if afterStep <= afterMerge {
			t.Errorf("the live view misses the end of the run \"running step\": runs_revision stays at %d", afterMerge)
		}
		f.requireRuns(t, "the page after both ends", page(t, f.insider), f.seenBy(f.insider))
	})

	f.closeDone(t)
	t.Run("list of plans", func(t *testing.T) {
		for _, reader := range readers {
			var plans struct {
				Issues []model.FinishedIssue `json:"issues"`
			}
			decode(t, get(t, "/api/v1/projects/"+f.project()+"/plans", reader.TourCaller), &plans)
			if len(plans.Issues) != 1 || plans.Issues[0].Issue != f.Issue.Key {
				t.Fatalf("the %s reads the plans of %+v, want those of %s", reader.name, plans.Issues, f.Issue.Key)
			}
			var listed struct {
				Items []struct {
					PlanFacts model.PlanFacts `json:"plan_facts"`
				} `json:"items"`
			}
			decode(t, get(t, "/api/v2/issues?include=plan_facts&key="+f.Issue.Key, reader.TourCaller), &listed)
			if len(listed.Items) != 1 {
				t.Fatalf("the %s reads the plan facts of %d issues, want those of %s", reader.name, len(listed.Items), f.Issue.Key)
			}
			var first, last *time.Time
			failed := 0
			want := f.seenBy(reader.TourCaller)
			for _, run := range want {
				if run.kind == "step" && run.result == "failed" {
					failed++
				}
				if first == nil || run.start.Before(*first) {
					first = &run.start
				}
				if run.end != nil && (last == nil || run.end.After(*last)) {
					last = run.end
				}
			}
			for where, got := range map[string]model.PlanFacts{"list of plans": plans.Issues[0].PlanFacts, "list of issues with plan_facts": listed.Items[0].PlanFacts} {
				if got.Attempts != len(want) {
					t.Errorf("the %s counts %d runs for the %s, want %d without the run \"silent\"", where, got.Attempts, reader.name, len(want))
				}
				if got.Failures != failed {
					t.Errorf("the %s counts %d failed steps for the %s, want %d", where, got.Failures, reader.name, failed)
				}
				if models := got.SetModelSteps; models.On+models.Off+models.Unknown != len(want) {
					t.Errorf("the %s has %+v of the runs that name an agent for the %s, want %d in all", where, models, reader.name, len(want))
				}
				if !sameMoment(got.StartedAt, first) || !sameMoment(got.EndedAt, last) {
					t.Errorf("the %s has the runs from %v to %v for the %s, want %v to %v", where, moment(got.StartedAt), moment(got.EndedAt), reader.name, first, last)
				}
			}
		}
	})

	f.reopen(t)
	bot := mergebotstore.New(f.Database.Pool)
	botRevision := func(t *testing.T) string {
		t.Helper()
		revisions, err := bot.IssueRevisions(t.Context(), formRepo, []string{f.Issue.Key})
		if err != nil {
			t.Fatal(err)
		}
		return revisions[f.Issue.Key]
	}
	ofLegion := func(t *testing.T) bool {
		t.Helper()
		legion, err := bot.IsLegionPR(t.Context(), f.Issue.Key, formRepo, personPull, personBranch)
		if err != nil {
			t.Fatal(err)
		}
		return legion
	}
	legionBefore, botBefore, liveBefore := ofLegion(t), botRevision(t), runsRevision(t)
	before := apitest.DatabaseClock(t, f.Database)
	f.bindSilent(t)
	t.Run("a start gets its session", func(t *testing.T) {
		if legionBefore {
			t.Error("the merge bot takes the pull request of a person for Legion's before the run \"silent\" has a session")
		}
		if !ofLegion(t) {
			t.Error("the merge bot misses the run \"silent\": its pull request is not Legion's")
		}
		if taskForm, ready, err := bot.TaskDesignReady(t.Context(), f.Issue.Key); err != nil || !taskForm || ready {
			t.Errorf("the design of the issue is ready without the approval of its spec: %t, %t, %v", taskForm, ready, err)
		}
		if botRevision(t) == botBefore {
			t.Errorf("the merge bot keeps its answer about the issue when the run \"silent\" begins: %s", botBefore)
		}
		if runsRevision(t) <= liveBefore {
			t.Errorf("the live view misses the start of the run \"silent\": runs_revision stays at %d", liveBefore)
		}
		want := f.seenBy(f.insider)
		want["silent"] = f.silent
		f.requireRuns(t, "the page with the run that just began", page(t, f.insider), want)
		f.requireRuns(t, "the export since the run began", export(t, issuerecords.Options{Projects: []string{f.project(), f.teamProject()}, Since: before}), want)
	})
}

func TestTheEvidenceOfABlockerNamesThePullRequestOfAMergesNewestStart(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	run := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a merge", `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt) values ($1, $3, 'work', $2::uuid)
		)
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, $3, 'work', gen_random_uuid(), $4, '', 0, '{"id": "work", "role": "merger"}', now())`,
		rig.Issue.Key, run, "generated/merger/1/default/work", rig.Project(t))
	pulls := []int{7, 8, 7, 0}
	for i, pull := range pulls {
		placement := report.Placement{Workspace: "issue", PlaceKey: "place", Repository: apitest.SettlementRepo, Revision: apitest.HeadCommit, PullRequest: pull}
		apitest.SeedExec(t, rig.Database, "a start of the merge", `
			insert into workflow_run_launches
				(issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, agent_key, placement, retired)
			values ($1, $2::uuid, $3, $2, 'task', 0, $3, 'session-of-the-merge', gen_random_uuid(), 'merger', $4, $5)`,
			rig.Issue.Key, run, i+1, placement, i+1 < len(pulls))
	}
	read := apitest.DecodeBody[struct {
		Evidence struct {
			Merges []struct {
				Number int `json:"number"`
			} `json:"merges"`
		} `json:"blocker_evidence"`
	}](t, apitest.WantStatus(t, "read the evidence", rig.Call(t, http.MethodGet, "?include=blocker_evidence", rig.Daemon, nil), http.StatusOK))
	if merges := read.Evidence.Merges; len(merges) != 1 || merges[0].Number != 7 {
		t.Errorf("the merge started for the pull requests %v, and the evidence names %+v, want 7", pulls, merges)
	}
}

func TestTheEvidenceOfABlockerShowsTheAttemptOfAMergeWithoutItsHiddenRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	run, started := uuid.NewString(), apitest.StepStart.Add(time.Hour)
	apitest.WantStatus(t, "store the record of the merge", rig.Call(t, http.MethodPut, "/steps/"+run, rig.Daemon, map[string]any{
		"task": "recorded", "step": 0, "kind": "merge", "role": "merger", "generation": 3,
		"started_at": apitest.StepStart, "session": "private-merger", "repo": apitest.SettlementRepo, "pull_request": 12,
	}), http.StatusOK)
	apitest.SeedTaskRun(t, rig.Database, apitest.TaskRun{ID: run, Issue: rig.Issue.Key, TaskKey: "generated/merger/1/default/work", Role: "merger",
		Started: started, Starts: []apitest.TaskRunStart{{Session: "merger", Place: report.Placement{
			Workspace: "issue", PlaceKey: "place", Repository: apitest.SettlementRepo, Revision: apitest.HeadCommit, PullRequest: 7}}}})
	apitest.CreateTestProject(t, rig.Handler, "HID")
	apitest.SeedExec(t, rig.Database, "a private project wrote the record", `
		with hidden as (update projects set visibility = 'private' where key = 'HID')
		update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:HID"}' where kind = 'step' and id = $1`, run)
	for login, want := range map[string]string{
		"alice": fmt.Sprintf("generations [3], merges [3 recorded 12 %s]", apitest.StepStart.UTC().Format(time.RFC3339)),
		"bob":   fmt.Sprintf("generations [1], merges [1 generated/merger/1/default/work 7 %s]", started.UTC().Format(time.RFC3339)),
	} {
		read := apitest.DecodeBody[struct {
			Evidence struct {
				Generations []struct {
					Generation int64 `json:"generation"`
				} `json:"generations"`
				Merges []struct {
					Generation int64     `json:"generation"`
					Task       string    `json:"task"`
					Number     int       `json:"number"`
					StartedAt  time.Time `json:"started_at"`
				} `json:"merges"`
			} `json:"blocker_evidence"`
		}](t, apitest.WantStatus(t, login+" reads the evidence", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/issues/"+rig.Issue.Key+"?include=blocker_evidence", nil, login), http.StatusOK))
		var generations []int64
		for _, generation := range read.Evidence.Generations {
			generations = append(generations, generation.Generation)
		}
		var merges []string
		for _, merge := range read.Evidence.Merges {
			merges = append(merges, fmt.Sprintf("%d %s %d %s", merge.Generation, merge.Task, merge.Number, merge.StartedAt.UTC().Format(time.RFC3339)))
		}
		if got := fmt.Sprintf("generations %v, merges %v", generations, merges); got != want {
			t.Errorf("the evidence for %s holds %s, want %s", login, got, want)
		}
	}
}
