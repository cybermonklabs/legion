package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

type ciState struct {
	run, attempt, job  int
	action, conclusion string
	workflow           string
	received           time.Duration
	delivery           int
}

func (s ciState) publish(t *testing.T, started time.Time) telemetrytest.Publish {
	t.Helper()
	at := func(after time.Duration) string { return started.Add(after).Format(time.RFC3339) }
	status, conclusion := s.action, any(nil)
	switch s.action {
	case "requested":
		status = "queued"
	case "completed":
		conclusion = s.conclusion
	}
	event, object := "workflow_run", map[string]any{"id": s.run, "run_attempt": s.attempt, "name": s.workflow,
		"path": ".github/workflows/" + s.workflow + ".yml", "event": "push", "status": status, "conclusion": conclusion,
		"head_branch": "work", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd", "pull_requests": []any{},
		"created_at": at(0), "run_started_at": at(0), "updated_at": at(5 * time.Minute)}
	if s.job != 0 {
		event, object = "workflow_job", map[string]any{"id": s.job, "run_id": s.run, "run_attempt": s.attempt, "name": "build",
			"workflow_name": s.workflow, "head_branch": "work", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
			"labels": []string{"ubuntu-24.04"}, "status": status, "conclusion": conclusion, "created_at": at(0), "steps": []any{}}
		if s.action != "queued" {
			object["started_at"], object["runner_name"], object["runner_group_name"] = at(time.Minute), "GitHub Actions 7", "GitHub Actions"
		}
		if s.action == "completed" {
			object["completed_at"] = at(4 * time.Minute)
		}
	}
	body, err := json.Marshal(map[string]any{"action": s.action, event: object,
		"repository": map[string]any{"full_name": "Acme/Widgets", "default_branch": "main"}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(fmt.Sprintf("%q", event)),
		Delivery: fmt.Sprintf("00000000-0000-4000-8000-%012d", s.delivery), Body: body}
}

func ciRowsReceived(t *testing.T, received time.Time, publish telemetrytest.Publish) string {
	t.Helper()
	messages, err := publish.Messages()
	if err != nil {
		t.Fatal(err)
	}
	var rows strings.Builder
	for _, message := range messages {
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if _, ok := envelope["issued_at"]; !ok {
			t.Fatal("the envelope holds no issued_at, the time events.bus's readers store as received_at")
		}
		envelope["issued_at"] = json.RawMessage(fmt.Sprint(received.UnixMilli()))
		if message.Data, err = json.Marshal(envelope); err != nil {
			t.Fatal(err)
		}
		rows.WriteString(busInRow(t, message))
	}
	return rows.String()
}

// A run attempt's or a job's current status is its row of the largest action_rank, whatever order
// the deliveries arrived in, and of two rows of one rank that are not yet merged the one received
// later (REFERENCE.md, "The current status of a run or a job"). The rows of one attempt or job are
// in two inserts and merges are stopped, so a read meets each action's row. Workflow late's first
// action arrives after its last; same's arrive in one millisecond; twice's completion is delivered
// twice; differs has two completions of unlike conclusions, and crossed two whose later one was
// inserted first; again has a second attempt, and attempt 1's start arrives after it; open's one
// job completed and its run did not, so the run reads in progress. A merge keeps the row of one
// rank inserted last, so after it crossed reads as failed, as a read with FINAL gives it before;
// and one insert of both of run 9108's completions stores the last alone. Controls: with arrival
// before rank, late reads as queued in REFERENCE.md's query, and events.project_ci_runs counts
// neither it nor again's first attempt; with the earlier of two rows of one rank, differs and
// crossed read as failed.
func TestTheCurrentStatusOfARunOrAJobIsItsRowOfTheLargestRank(t *testing.T) {
	store := migratedStoreNoReader(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "CSO", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatalf("store the snapshot of CSO: %v", err)
	}
	for _, table := range []string{"ci_runs", "ci_jobs"} {
		if err := admin.Exec(ctx, "SYSTEM STOP MERGES events."+table); err != nil {
			t.Fatalf("stop the merges of events.%s: %v", table, err)
		}
	}
	started := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Hour)
	runs := []ciState{
		{run: 9101, attempt: 1, workflow: "late", action: "completed", conclusion: "success", received: 5 * time.Minute},
		{run: 9101, attempt: 1, workflow: "late", action: "requested", received: 20 * time.Minute},
		{run: 9102, attempt: 1, workflow: "same", action: "completed", conclusion: "success", received: 5 * time.Minute},
		{run: 9102, attempt: 1, workflow: "same", action: "requested", received: 5 * time.Minute},
		{run: 9103, attempt: 1, workflow: "twice", action: "completed", conclusion: "success", received: 5 * time.Minute, delivery: 9103},
		{run: 9103, attempt: 1, workflow: "twice", action: "completed", conclusion: "success", received: 5 * time.Minute, delivery: 9103},
		{run: 9104, attempt: 1, workflow: "differs", action: "completed", conclusion: "failure", received: 5 * time.Minute},
		{run: 9104, attempt: 1, workflow: "differs", action: "completed", conclusion: "success", received: 6 * time.Minute},
		{run: 9105, attempt: 1, workflow: "again", action: "completed", conclusion: "failure", received: 5 * time.Minute},
		{run: 9105, attempt: 2, workflow: "again", action: "requested", received: 30 * time.Minute},
		{run: 9105, attempt: 1, workflow: "again", action: "in_progress", received: 40 * time.Minute},
		{run: 9106, attempt: 1, workflow: "open", action: "in_progress", received: 5 * time.Minute},
		{run: 9107, attempt: 1, workflow: "crossed", action: "completed", conclusion: "success", received: 6 * time.Minute},
		{run: 9107, attempt: 1, workflow: "crossed", action: "completed", conclusion: "failure", received: 5 * time.Minute},
	}
	var inserts [2]strings.Builder
	seen := map[[2]int]int{}
	for i, state := range runs {
		rows := &inserts[seen[[2]int{state.run, state.attempt}]]
		seen[[2]int{state.run, state.attempt}]++
		if state.delivery == 0 {
			state.delivery = 100 + i
		}
		rows.WriteString(ciRowsReceived(t, started.Add(state.received), state.publish(t, started)))
		if state.workflow == "open" {
			state.action, state.conclusion = "completed", "success"
		}
		if state.action == "requested" {
			state.action = "queued"
		}
		state.job, state.delivery = state.run*10+state.attempt, state.delivery+10000
		rows.WriteString(ciRowsReceived(t, started.Add(state.received), state.publish(t, started)))
	}
	for i := range inserts {
		insertBusRows(t, store, inserts[i].String())
	}
	for _, table := range []string{"ci_runs", "ci_jobs"} {
		if got := count(t, store, "SELECT count() FROM events."+table); got != len(runs) {
			t.Fatalf("events.%s holds %d rows, want one for each of the %d deliveries", table, got, len(runs))
		}
	}

	check := func(what, got string, want ...string) {
		t.Helper()
		if got != strings.Join(want, "\n") {
			t.Errorf("%s gives\n%s\nwant\n%s", what, got, strings.Join(want, "\n"))
		}
	}
	current := func(run int, edit ...string) string {
		t.Helper()
		statements := referenceSQL(t, "SELECT run_attempt, action, status, conclusion, updated_at, received_at, written_at")
		if len(statements) != 1 {
			t.Fatalf("REFERENCE.md's query of a run's current status is %d statements, want 1", len(statements))
		}
		query := strings.NewReplacer(append([]string{"1234567890", fmt.Sprint(run)}, edit...)...).Replace(statements[0])
		return store.Query(t, telemetrytest.Reader, "SELECT run_attempt, status, conclusion FROM ("+query+") ORDER BY run_attempt")
	}
	check("REFERENCE.md's query of run 9101, whose first action arrived last,", current(9101), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9102, whose actions arrived together,", current(9102), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9103, delivered twice,", current(9103), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9104, completed twice,", current(9104), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9107, whose later completion was inserted first,", current(9107), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9105's two attempts", current(9105), "1\tcompleted\tfailure", "2\tqueued\t")
	check("REFERENCE.md's query of run 9106, whose one job completed,", current(9106), "1\tin_progress\t")
	const byRank, byArrival = "action_rank DESC, received_at DESC", "received_at DESC, action_rank DESC"
	check("control: REFERENCE.md's query of run 9101 with arrival before rank", current(9101, byRank, byArrival), "1\tqueued\t")

	jobs := referenceSQL(t, "SELECT run_id, run_attempt, name, action, conclusion,")
	check("REFERENCE.md's query of a repository's jobs", store.Query(t, telemetrytest.Reader,
		"SELECT run_id, run_attempt, action, conclusion FROM ("+jobs[0]+") ORDER BY run_id, run_attempt"),
		"9101\t1\tcompleted\tsuccess", "9102\t1\tcompleted\tsuccess", "9103\t1\tcompleted\tsuccess", "9104\t1\tcompleted\tsuccess",
		"9105\t1\tcompleted\tfailure", "9105\t2\tqueued\t", "9106\t1\tcompleted\tsuccess", "9107\t1\tcompleted\tsuccess")
	open := referenceSQL(t, "SELECT repository, run_id, job_id, name, action, created_at")
	check("REFERENCE.md's query of the jobs queued or running", store.Query(t, telemetrytest.Reader, "SELECT job_id, action FROM ("+open[0]+")"), "91052\tqueued")

	window := fmt.Sprintf("since = '%s', until = '%s'", started.Add(-time.Hour).Format(time.DateTime), started.Add(time.Hour).Format(time.DateTime))
	projectRuns := func() string {
		t.Helper()
		return timelineRows(t, store, "SELECT workflow, runs, success, failure FROM events.project_ci_runs(project = 'CSO', "+window+") WHERE period = 'window' ORDER BY workflow")
	}
	projectJobs := func() string {
		t.Helper()
		return timelineRows(t, store, "SELECT workflow, results, success, failure FROM events.project_ci_jobs(project = 'CSO', "+window+") ORDER BY workflow")
	}
	counted := []string{"again\t1\t0\t1", "crossed\t1\t1\t0", "differs\t1\t1\t0", "late\t1\t1\t0", "same\t1\t1\t0", "twice\t1\t1\t0"}
	check("events.project_ci_runs, which counts completed runs,", projectRuns(), counted...)
	countedJobs := []string{"again\t1\t0\t1", "crossed\t1\t1\t0", "differs\t1\t1\t0", "late\t1\t1\t0", "open\t1\t1\t0", "same\t1\t1\t0", "twice\t1\t1\t0"}
	check("events.project_ci_jobs", projectJobs(), countedJobs...)
	restore := changedView(t, store, "project_ci_runs", byRank, byArrival)
	check("control: events.project_ci_runs with arrival before rank", projectRuns(), "crossed\t1\t1\t0", "differs\t1\t1\t0", "same\t1\t1\t0", "twice\t1\t1\t0")
	restore()
	restore = changedView(t, store, "project_ci_runs", byRank, "action_rank DESC, received_at")
	check("control: events.project_ci_runs with the earlier of two rows of one rank", projectRuns(),
		"again\t1\t0\t1", "crossed\t1\t0\t1", "differs\t1\t0\t1", "late\t1\t1\t0", "same\t1\t1\t0", "twice\t1\t1\t0")
	restore()

	final := []string{"9101\t1\tcompleted\tsuccess", "9102\t1\tcompleted\tsuccess", "9103\t1\tcompleted\tsuccess", "9104\t1\tcompleted\tsuccess",
		"9105\t1\tcompleted\tfailure", "9105\t2\tqueued\t"}
	repository := "(repository = 'acme/widgets', " + window + ")"
	check("events.repository_ci_runs, which keeps the last inserted of two rows of one rank,", timelineRows(t, store,
		"SELECT run_id, run_attempt, status, conclusion FROM events.repository_ci_runs"+repository+" ORDER BY run_id, run_attempt"),
		append(final, "9106\t1\tin_progress\t", "9107\t1\tcompleted\tfailure")...)
	check("events.repository_ci_jobs", timelineRows(t, store,
		"SELECT run_id, run_attempt, status, conclusion FROM events.repository_ci_jobs"+repository+" ORDER BY run_id, run_attempt"),
		append(final, "9106\t1\tcompleted\tsuccess", "9107\t1\tcompleted\tfailure")...)
	for _, table := range []string{"ci_runs", "ci_jobs"} {
		if err := admin.Exec(ctx, "SYSTEM START MERGES events."+table); err != nil {
			t.Fatal(err)
		}
		if err := admin.Exec(ctx, "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
			t.Fatalf("merge events.%s: %v", table, err)
		}
	}
	check("REFERENCE.md's query of run 9101 after a merge", current(9101), "1\tcompleted\tsuccess")
	check("REFERENCE.md's query of run 9105 after a merge", current(9105), "1\tcompleted\tfailure", "2\tqueued\t")
	check("REFERENCE.md's query of run 9107 after a merge, which keeps the completion inserted last,", current(9107), "1\tcompleted\tfailure")
	crossedFailed := func(rows []string) []string {
		return strings.Split(strings.Replace(strings.Join(rows, "\n"), "crossed\t1\t1\t0", "crossed\t1\t0\t1", 1), "\n")
	}
	check("events.project_ci_runs after a merge", projectRuns(), crossedFailed(counted)...)
	check("events.project_ci_jobs after a merge", projectJobs(), crossedFailed(countedJobs)...)

	both := ciState{run: 9108, attempt: 1, workflow: "together", action: "completed", conclusion: "success", delivery: 9108}
	later := ciRowsReceived(t, started.Add(6*time.Minute), both.publish(t, started))
	both.conclusion, both.delivery = "failure", 9109
	insertBusRows(t, store, later+ciRowsReceived(t, started.Add(5*time.Minute), both.publish(t, started)))
	if got := count(t, store, "SELECT count() FROM events.ci_runs WHERE run_id = 9108"); got != 1 {
		t.Errorf("one insert of two completions of run 9108 stored %d rows, want the last alone", got)
	}
	check("REFERENCE.md's query of run 9108, whose completions came in one insert,", current(9108), "1\tcompleted\tfailure")
}
