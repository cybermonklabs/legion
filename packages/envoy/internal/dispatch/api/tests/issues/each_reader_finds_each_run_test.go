//go:build testhooks

package issues_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/issuerecords"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type readRun struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Role       string     `json:"role"`
	Agent      string     `json:"agent"`
	Session    string     `json:"session"`
	Generation *int64     `json:"generation"`
	StartedAt  *time.Time `json:"started_at"`
	EndedAt    *time.Time `json:"ended_at"`
	Result     string     `json:"result"`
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
	runsRevision := func(t *testing.T) int64 {
		t.Helper()
		return apitest.DecodeLegionIssue(t, get(t, "/api/v1/issues/"+f.Issue.Key+"/legion", f.insider)).RunsRevision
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
			if len(workflow.Attempts) != 12 {
				t.Errorf("the workflow for the %s has %d attempts, want 12", reader.name, len(workflow.Attempts))
			}
			for _, name := range []string{"acceptance", "merge", "step"} {
				run := f.hidden[name]
				for field, word := range map[string]string{"agent": run.agent, "session": run.session(), "place": run.placeKey(), "commit": run.revision()} {
					if named := strings.Contains(response.Body.String(), word); named != (reader.name != "outsider") {
						t.Errorf("the workflow names the %s of the run \"restricted %s\" to the %s: %t", field, name, reader.name, named)
					}
				}
			}
			if reader.name != "daemon of the issue's project" {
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
			var first, last *time.Time
			want := f.seenBy(reader.TourCaller)
			for _, run := range want {
				if first == nil || run.start.Before(*first) {
					first = &run.start
				}
				if run.end != nil && (last == nil || run.end.After(*last)) {
					last = run.end
				}
			}
			got := plans.Issues[0]
			if got.Attempts != len(want) {
				t.Errorf("the list of plans counts %d runs for the %s, want %d without the run \"silent\"", got.Attempts, reader.name, len(want))
			}
			if !sameMoment(got.StartedAt, first) || !sameMoment(got.EndedAt, last) {
				t.Errorf("the list of plans has the runs from %v to %v for the %s, want %v to %v", moment(got.StartedAt), moment(got.EndedAt), reader.name, first, last)
			}
		}
	})

	t.Run("measures", func(t *testing.T) {
		population, err := metrics.ReadProject(t.Context(), f.Database.Pool, f.project(), apitest.DatabaseClock(t, f.Database))
		if err != nil {
			t.Fatal(err)
		}
		issue := population.Issues[f.Issue.Key]
		facts, measured := metrics.ProjectFactsClosed(population, nil)[f.Issue.Key]
		if issue == nil || issue.ClosedAt == nil || !measured || facts.WorkHours <= 0 {
			t.Fatalf("the measure has %+v of the closed issue, want its hours of work", facts)
		}
		steps := map[string]formRun{}
		for name, run := range f.seenBy(f.insider) {
			if run.kind == "step" && !slices.Contains([]string{"planner", "acceptance"}, run.role) {
				steps[name] = run
			}
		}
		if len(steps) != 6 {
			t.Fatalf("the fixture has %d steps of the plan's roles, want 6", len(steps))
		}
		order := slices.SortedFunc(maps.Keys(steps), func(a, b string) int { return steps[a].start.Compare(steps[b].start) })
		for at, name := range order {
			run := steps[name]
			until := *issue.ClosedAt
			if at+1 < len(order) {
				until = steps[order[at+1]].start
			}
			found := 0
			for _, one := range issue.Runs {
				if one.Role == run.role && one.Start.Equal(run.start) && sameMoment(one.End, run.end) {
					found++
				}
			}
			if found != 1 {
				t.Errorf("the measure has the run %q %d times, want once", name, found)
			}
			if got, want := facts.Bars[run.role].Hours, until.Sub(run.start).Hours(); got < want-0.01 || got > want+0.01 {
				t.Errorf("the measure gives the run %q %.2f hours, want %.2f", name, got, want)
			}
		}
		if len(issue.Runs) != len(steps) {
			t.Errorf("the measure has %d runs, want the %d of the plan's roles", len(issue.Runs), len(steps))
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
