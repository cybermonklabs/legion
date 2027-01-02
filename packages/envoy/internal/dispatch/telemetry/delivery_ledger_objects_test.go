package telemetry_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const ledgerObjectsMigration = "schema/20270102000552_authoritative_read_objects.up.sql"

// ledgerObjectsViews are the views 20270102000552_authoritative_read_objects makes anew:
// legion_dispatch_reader reads each, and legion_reader none (readerWithheld).
var ledgerObjectsViews = []string{"delivery_reader_fields", "delivery_record_answers"}

// githubStep is one step of a job as GitHub's jobs listing returns it.
type githubStep struct {
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  any    `json:"conclusion"`
	Number      int    `json:"number"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

// githubJobObject is a job as GitHub's jobs listing of an attempt returns it: each field of GitHub's
// job, in GitHub's order (https://docs.github.com/en/rest/actions/workflow-jobs).
type githubJobObject struct {
	ID              uint64       `json:"id"`
	RunID           uint64       `json:"run_id"`
	WorkflowName    string       `json:"workflow_name"`
	HeadBranch      string       `json:"head_branch"`
	RunURL          string       `json:"run_url"`
	RunAttempt      int          `json:"run_attempt"`
	NodeID          string       `json:"node_id"`
	HeadSHA         string       `json:"head_sha"`
	URL             string       `json:"url"`
	HTMLURL         string       `json:"html_url"`
	Status          string       `json:"status"`
	Conclusion      any          `json:"conclusion"`
	CreatedAt       string       `json:"created_at"`
	StartedAt       string       `json:"started_at"`
	CompletedAt     any          `json:"completed_at"`
	Name            string       `json:"name"`
	Steps           []githubStep `json:"steps"`
	CheckRunURL     string       `json:"check_run_url"`
	Labels          []string     `json:"labels"`
	RunnerID        int          `json:"runner_id"`
	RunnerName      string       `json:"runner_name"`
	RunnerGroupID   int          `json:"runner_group_id"`
	RunnerGroupName string       `json:"runner_group_name"`
}

// githubRunObject is a run as GitHub's runs listing returns it, each field in GitHub's order, its
// nested objects cut to a few of their fields.
type githubRunObject struct {
	ID                  uint64           `json:"id"`
	Name                string           `json:"name"`
	NodeID              string           `json:"node_id"`
	HeadBranch          string           `json:"head_branch"`
	HeadSHA             string           `json:"head_sha"`
	Path                string           `json:"path"`
	DisplayTitle        string           `json:"display_title"`
	RunNumber           int              `json:"run_number"`
	Event               string           `json:"event"`
	Status              string           `json:"status"`
	Conclusion          any              `json:"conclusion"`
	WorkflowID          int              `json:"workflow_id"`
	CheckSuiteID        int              `json:"check_suite_id"`
	CheckSuiteNodeID    string           `json:"check_suite_node_id"`
	URL                 string           `json:"url"`
	HTMLURL             string           `json:"html_url"`
	PullRequests        []map[string]any `json:"pull_requests"`
	CreatedAt           any              `json:"created_at"`
	UpdatedAt           string           `json:"updated_at"`
	Actor               map[string]any   `json:"actor"`
	RunAttempt          int              `json:"run_attempt"`
	ReferencedWorkflows []map[string]any `json:"referenced_workflows"`
	RunStartedAt        string           `json:"run_started_at"`
	TriggeringActor     map[string]any   `json:"triggering_actor"`
	JobsURL             string           `json:"jobs_url"`
	HeadCommit          map[string]any   `json:"head_commit"`
	Repository          map[string]any   `json:"repository"`
	HeadRepository      map[string]any   `json:"head_repository"`
}

const githubTime = "2006-01-02T15:04:05Z"

// orNull is text, or JSON's null where it is empty, as GitHub gives a conclusion a run or job has not got.
func orNull(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// newGitHubJob is job jobID of the attempt as GitHub lists it, with a step name that JSON and SQL
// both escape.
func newGitHubJob(repository string, runID uint64, attempt int, jobID uint64, status, conclusion string) githubJobObject {
	at := ledgerBase()
	api := "https://api.github.com/repos/" + repository
	var completed any
	if status == "completed" {
		completed = at.Add(3 * time.Minute).Format(githubTime)
	}
	return githubJobObject{ID: jobID, RunID: runID, WorkflowName: "CI", HeadBranch: "main", RunURL: fmt.Sprintf("%s/actions/runs/%d", api, runID),
		RunAttempt: attempt, NodeID: fmt.Sprintf("CR_kwDOLedger%d", jobID), HeadSHA: "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
		URL: fmt.Sprintf("%s/actions/jobs/%d", api, jobID), HTMLURL: fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", repository, runID, jobID),
		Status: status, Conclusion: orNull(conclusion), CreatedAt: at.Format(githubTime), StartedAt: at.Add(time.Minute).Format(githubTime),
		CompletedAt: completed, Name: fmt.Sprintf("test (%d)", jobID),
		Steps: []githubStep{
			{Name: "Set up job", Status: "completed", Conclusion: "success", Number: 1, StartedAt: at.Add(time.Minute).Format(githubTime), CompletedAt: at.Add(time.Minute).Format(githubTime)},
			{Name: "Run \"bazel test\" \\ it's ✓", Status: "completed", Conclusion: orNull(conclusion), Number: 2, StartedAt: at.Add(time.Minute).Format(githubTime), CompletedAt: at.Add(3 * time.Minute).Format(githubTime)},
		},
		CheckRunURL: fmt.Sprintf("%s/check-runs/%d", api, jobID), Labels: []string{"ubuntu-24.04"}, RunnerID: 7, RunnerName: "GitHub Actions 7",
		RunnerGroupID: 2, RunnerGroupName: "GitHub Actions"}
}

// newGitHubRun is run runID at attempt as GitHub's runs listing returns it; a zero created is null.
func newGitHubRun(repository string, runID uint64, attempt int, status, conclusion string, created time.Time) githubRunObject {
	api := "https://api.github.com/repos/" + repository
	var createdAt any
	if !created.IsZero() {
		createdAt = created.UTC().Format(githubTime)
	}
	owner, name, _ := strings.Cut(repository, "/")
	repo := map[string]any{"id": 91, "node_id": "R_kgDOLedger", "name": name, "full_name": repository, "private": false,
		"owner": map[string]any{"login": owner, "id": 5}, "html_url": "https://github.com/" + repository, "url": api}
	actor := map[string]any{"login": "github-actions[bot]", "id": 41898282, "type": "Bot"}
	return githubRunObject{ID: runID, Name: "CI", NodeID: fmt.Sprintf("WFR_kwLOLedger%d", runID), HeadBranch: "main",
		HeadSHA: "abcdefabcdefabcdefabcdefabcdefabcdefabcd", Path: ".github/workflows/ci.yaml", DisplayTitle: "ledger 'objects' \"as returned\"",
		RunNumber: int(runID % 1000), Event: "push", Status: status, Conclusion: orNull(conclusion), WorkflowID: 7, CheckSuiteID: 8, CheckSuiteNodeID: "CS_kwDOLedger",
		URL: fmt.Sprintf("%s/actions/runs/%d", api, runID), HTMLURL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", repository, runID),
		PullRequests: []map[string]any{}, CreatedAt: createdAt, UpdatedAt: ledgerBase().Add(time.Hour).Format(githubTime), Actor: actor, RunAttempt: attempt,
		ReferencedWorkflows: []map[string]any{}, RunStartedAt: ledgerBase().Format(githubTime), TriggeringActor: actor,
		JobsURL:    fmt.Sprintf("%s/actions/runs/%d/jobs", api, runID),
		HeadCommit: map[string]any{"id": "abcdefabcdefabcdefabcdefabcdefabcdefabcd", "message": "ledger\n\nwith a newline", "author": map[string]any{"name": "Ledger"}},
		Repository: repo, HeadRepository: repo}
}

// jsonText is value as the JSON text a reader stores.
func jsonText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// returnedObjects are the objects GitHub returned for each listed object of read, each at its place.
func returnedObjects(t *testing.T, read ledgerRecord) []string {
	t.Helper()
	objects := make([]string, len(read.objects))
	for index, object := range read.objects {
		if read.kind == "workflow_job" {
			objects[index] = jsonText(t, newGitHubJob(read.repository, read.runID, object.attempt, object.id, object.status, object.conclusion))
		} else {
			objects[index] = jsonText(t, newGitHubRun(read.repository, object.id, object.attempt, object.status, object.conclusion, object.created))
		}
	}
	return objects
}

// withoutField is object's JSON text without its top-level field.
func withoutField(t *testing.T, object, field string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(object), &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields[field]; !ok {
		t.Fatalf("the object has no field %s to take out: %s", field, object)
	}
	delete(fields, field)
	return jsonText(t, fields)
}

// negative is object's JSON text with its top-level integer field, 0 there, given as -1.
func negative(t *testing.T, object, field string) string {
	t.Helper()
	zero, minus := `"`+field+`":0,`, `"`+field+`":-1,`
	if field == "id" {
		zero, minus = "{"+zero, "{"+minus
	}
	if strings.Count(object, zero) != 1 {
		t.Fatalf("control: the object does not hold %s once: %s", zero, object)
	}
	return strings.Replace(object, zero, minus, 1)
}

// chString is text as a ClickHouse string literal.
func chString(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}

// returnedRead is a read with the objects GitHub returned for it.
type returnedRead struct {
	read     ledgerRecord
	returned []string
}

// returnedInsert is the insert of each read with its returned objects.
func returnedInsert(reads ...returnedRead) string {
	values := make([]string, len(reads))
	for index, each := range reads {
		objects := make([]string, len(each.returned))
		for at, object := range each.returned {
			objects[at] = chString(object)
		}
		values[index] = strings.TrimSuffix(each.read.values(), ")") + ", [" + strings.Join(objects, ", ") + "])"
	}
	return "INSERT INTO events.authoritative_reads (" + recordColumns + ", returned) VALUES " + strings.Join(values, ", ")
}

// recordReturned inserts each read with its returned objects as login records it.
func recordReturned(t *testing.T, store *telemetrytest.Store, login string, reads ...returnedRead) {
	t.Helper()
	if err := store.Client(ledgerLogin(login)).Exec(t.Context(), returnedInsert(reads...)); err != nil {
		t.Fatalf("%s records %d reads with their objects: %v", login, len(reads), err)
	}
}

// objectHops are the ledger's tables and views that carry an object as GitHub returned it, each as
// the query of kind, run id, job id (0 for a run) and the object's bytes in hex, for repository.
func objectHops(repository string) map[string]string {
	args := ledgerArgs(repository, ledgerSince())
	perObject := " ARRAY JOIN objects AS o, arrayEnumerate(objects) AS i"
	listed := "SELECT kind, if(kind = 'workflow_run', o.id, run_id), if(kind = 'workflow_job', o.id, 0), hex(returned[i]) FROM "
	return map[string]string{
		"authoritative_reads":       listed + "events.authoritative_reads FINAL" + perObject + " WHERE repository = '" + repository + "'",
		"authoritative_read_checks": listed + "events.authoritative_read_checks" + args + perObject,
		"delivery_record_objects":   "SELECT kind, run_id, job_id, hex(object) FROM events.delivery_record_objects" + args,
		"delivery_absent_objects":   "SELECT kind, run_id, job_id, hex(newest_listed_object) FROM events.delivery_absent_objects" + args,
		"delivery_record_answers": "SELECT kind, run_id, job_id, hex(object) FROM events.delivery_record_answers" +
			"(login = 'trial_measure', repository = '" + repository + "', since = '" + chTime(ledgerSince()) + "')",
	}
}

// lostFields reads each hop of objectHops and names, for each object of want (by "kind run job"),
// each hop that lacks the object and each top-level field the hop lost or changed, as
// "hop kind run job: field". It names an object a hop holds with other bytes though no field
// differs as "hop kind run job: bytes".
func lostFields(t *testing.T, store *telemetrytest.Store, repository string, want map[string]string) []string {
	t.Helper()
	var lost []string
	for hop, query := range objectHops(repository) {
		held := map[string][]byte{}
		for line := range strings.Lines(store.Query(t, telemetrytest.DispatchRows, query)) {
			fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if len(fields) != 4 {
				t.Fatalf("%s row %q: want kind, run, job and the object", hop, line)
			}
			object, err := hex.DecodeString(fields[3])
			if err != nil {
				t.Fatalf("%s row %q: %v", hop, line, err)
			}
			held[strings.Join(fields[:3], " ")] = object
		}
		for key, object := range want {
			got, ok := held[key]
			switch {
			case !ok:
				lost = append(lost, hop+" "+key+": no object")
			case !bytes.Equal(got, []byte(object)):
				before := len(lost)
				var wanted, kept map[string]json.RawMessage
				if err := json.Unmarshal([]byte(object), &wanted); err != nil {
					t.Fatal(err)
				}
				_ = json.Unmarshal(got, &kept)
				for field, value := range wanted {
					if !bytes.Equal(kept[field], value) {
						lost = append(lost, hop+" "+key+": "+field)
					}
				}
				if len(lost) == before {
					lost = append(lost, hop+" "+key+": bytes")
				}
			}
		}
	}
	slices.Sort(lost)
	return lost
}

// A record keeps each object its listing returned as GitHub returned it. A jobs read whose jobs
// carry every field of GitHub's job (id, name, run_id, run_attempt, head_sha, check_run_url, status,
// conclusion, steps and each other one), and a runs read of a whole run, inserted as the readers'
// logins insert them, read back byte for byte from events.authoritative_reads, from
// authoritative_read_checks, from delivery_record_objects, from delivery_absent_objects (no
// delivery stored them) and from delivery_record_answers, and both records stay complete. Control:
// a planted delivery_record_objects that drops each job's check_run_url is named at that view and
// at each view that reads it, and nowhere else; once the migration's view is back, nothing is lost.
func TestARecordKeepsEachObjectAsGitHubReturnedIt(t *testing.T) {
	store := ledgerStore(t)
	const repository = "theorem-labs/agent-infra"
	base := ledgerBase()
	jobs := jobsRead(repository, "jobs", 1201, 1, ledgerJob(12011, 1, "success"), ledgerJob(12012, 1, "failure"))
	runs := runsRead(repository, "runs", base, base.Add(15*time.Minute-time.Second), ledgerRun(1201, 1, base.Add(2*time.Minute)))
	jobObjects, runObjects := returnedObjects(t, jobs), returnedObjects(t, runs)
	recordReturned(t, store, "trial_measure", returnedRead{jobs, jobObjects})
	recordReturned(t, store, "spend_loader", returnedRead{runs, runObjects})
	want := map[string]string{"workflow_job 1201 12011": jobObjects[0], "workflow_job 1201 12012": jobObjects[1], "workflow_run 1201 0": runObjects[0]}
	for _, field := range []string{"id", "name", "run_id", "run_attempt", "head_sha", "check_run_url", "status", "conclusion", "steps"} {
		if !strings.Contains(jobObjects[0], `"`+field+`":`) {
			t.Fatalf("the job the test records has no field %s: %s", field, jobObjects[0])
		}
	}

	if lost := lostFields(t, store, repository, want); len(lost) > 0 {
		t.Errorf("the ledger lost or changed what GitHub returned:\n%s", strings.Join(lost, "\n"))
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, reason FROM events.authoritative_read_checks"+ledgerArgs(repository, ledgerSince())+
		" ORDER BY read_id"); got != "jobs\t\nruns\t" {
		t.Errorf("the records read %q, want both complete", got)
	}

	original := migrationStatement(t, strings.TrimPrefix(ledgerObjectsMigration, "schema/"), "CREATE OR REPLACE VIEW events.delivery_record_objects")
	planted := strings.Replace(original, "returned[i] AS object", `replaceRegexpOne(returned[i], ',"check_run_url":"[^"]*"', '') AS object`, 1)
	if planted == original {
		t.Fatal("control: the migration's delivery_record_objects has no returned[i] AS object to plant a dropped field in")
	}
	schema := store.Client(telemetrytest.Schema)
	restore := func(ctx context.Context) error { return schema.Exec(ctx, original) }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := restore(ctx); err != nil {
			t.Errorf("put delivery_record_objects back: %v", err)
		}
	})
	if err := schema.Exec(t.Context(), planted); err != nil {
		t.Fatalf("control: plant a delivery_record_objects that drops check_run_url: %v", err)
	}
	var wantLost []string
	for _, hop := range []string{"delivery_absent_objects", "delivery_record_answers", "delivery_record_objects"} {
		for _, job := range []string{"12011", "12012"} {
			wantLost = append(wantLost, hop+" workflow_job 1201 "+job+": check_run_url")
		}
	}
	slices.Sort(wantLost)
	if lost := lostFields(t, store, repository, want); !slices.Equal(lost, wantLost) {
		t.Errorf("control: with check_run_url dropped by delivery_record_objects, the check names\n%s\nwant\n%s", strings.Join(lost, "\n"), strings.Join(wantLost, "\n"))
	}
	if err := restore(t.Context()); err != nil {
		t.Fatalf("put delivery_record_objects back: %v", err)
	}
	if lost := lostFields(t, store, repository, want); len(lost) > 0 {
		t.Errorf("control: with the migration's delivery_record_objects back, the check names\n%s", strings.Join(lost, "\n"))
	}
}

// A record whose object lacks a field its reader's code reads is no answer for that reader. Of one
// complete jobs record, a job without check_run_url is no answer for trial_measure, whose code
// compares it (missing names it), and answers for deploy_state, whose code does not read it; a job
// with every field answers for both; each job of a record that returned no objects, as main's
// records are, answers for neither, missing each field the reader reads. A run without
// check_suite_node_id is no answer for spend_loader, whose run rows carry it, and answers for
// deploy_state. The view fails closed, so the reader sends its main read: a job with every field of
// an incomplete record (short, total_count 2 for one job) answers no reader; every object answers 0
// for renovate, whose scope names no workflow kind, and for a login no scope names; and once a
// planted delivery_reader_fields lists no field of deploy_state's jobs, no job answers for
// deploy_state until the migration's view is back. delivery_reader_fields holds each reader's
// fields, ci_lane_alert's runs created_at among them (its one run's read, ci-lane-state.sh at
// agent-infra 0859dd6a).
func TestAnObjectThatLacksAFieldItsReaderReadsIsNoAnswerForThatReader(t *testing.T) {
	store := ledgerStore(t)
	const repository = "theorem-labs/agent-infra"
	base := ledgerBase()
	jobs := jobsRead(repository, "returned", 1301, 1, ledgerJob(13011, 1, "success"), ledgerJob(13012, 1, "success"))
	jobObjects := returnedObjects(t, jobs)
	jobObjects[1] = withoutField(t, jobObjects[1], "check_run_url")
	runs := runsRead(repository, "runs", base, base.Add(15*time.Minute-time.Second), ledgerRun(1301, 1, base.Add(time.Minute)), ledgerRun(1302, 1, base.Add(2*time.Minute)))
	runObjects := returnedObjects(t, runs)
	runObjects[1] = withoutField(t, runObjects[1], "check_suite_node_id")
	short := jobsRead(repository, "short", 1304, 1, ledgerJob(13041, 1, "success"))
	short.total, short.pages[0].total = 2, 2
	recordReturned(t, store, "ci_lane_alert", returnedRead{jobs, jobObjects}, returnedRead{runs, runObjects}, returnedRead{short, returnedObjects(t, short)})
	record(t, store, "spend_loader", jobsRead(repository, "typed-only", 1303, 1, ledgerJob(13031, 1, "success")))
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, reason FROM events.authoritative_read_checks"+ledgerArgs(repository, ledgerSince())+
		" ORDER BY read_id"); got != ledgerLines("returned\t", "runs\t", "short\tshort record", "typed-only\t") {
		t.Fatalf("control: the records read\n%s\nwant short alone incomplete", got)
	}

	answers := func(login string) string {
		return store.Query(t, telemetrytest.DispatchRows, "SELECT kind, run_id, job_id, complete, answers, arrayStringConcat(missing, ',') FROM events.delivery_record_answers"+
			"(login = '"+login+"', repository = '"+repository+"', since = '"+chTime(ledgerSince())+"') ORDER BY kind, run_id, job_id")
	}
	noReader := ledgerLines("workflow_job\t1301\t13011\t1\t0\t", "workflow_job\t1301\t13012\t1\t0\t", "workflow_job\t1303\t13031\t1\t0\t",
		"workflow_job\t1304\t13041\t0\t0\t", "workflow_run\t1301\t0\t1\t0\t", "workflow_run\t1302\t0\t1\t0\t")
	for _, reader := range []struct{ login, want string }{
		{"trial_measure", ledgerLines("workflow_job\t1301\t13011\t1\t1\t", "workflow_job\t1301\t13012\t1\t0\tcheck_run_url",
			"workflow_job\t1303\t13031\t1\t0\tcheck_run_url,conclusion,head_sha,id,name,run_attempt,run_id,status",
			"workflow_job\t1304\t13041\t0\t0\t", "workflow_run\t1301\t0\t1\t1\t", "workflow_run\t1302\t0\t1\t1\t")},
		{"deploy_state", ledgerLines("workflow_job\t1301\t13011\t1\t1\t", "workflow_job\t1301\t13012\t1\t1\t",
			"workflow_job\t1303\t13031\t1\t0\tconclusion,id,name,run_attempt,runner_name,status,steps",
			"workflow_job\t1304\t13041\t0\t0\t", "workflow_run\t1301\t0\t1\t1\t", "workflow_run\t1302\t0\t1\t1\t")},
		{"spend_loader", ledgerLines("workflow_job\t1301\t13011\t1\t1\t", "workflow_job\t1301\t13012\t1\t1\t",
			"workflow_job\t1303\t13031\t1\t0\tcompleted_at,conclusion,created_at,id,labels,name,runner_group_name,runner_name,started_at,status",
			"workflow_job\t1304\t13041\t0\t0\t", "workflow_run\t1301\t0\t1\t1\t", "workflow_run\t1302\t0\t1\t0\tcheck_suite_node_id")},
		{"renovate", noReader},
		{"no-such-login", noReader},
	} {
		if got := answers(reader.login); got != reader.want {
			t.Errorf("the record's objects for %s:\n%s\nwant:\n%s", reader.login, got, reader.want)
		}
	}

	if got, want := store.Query(t, telemetrytest.DispatchRows, "SELECT login, kind, arrayStringConcat(arraySort(groupArray(field)), ',') FROM events.delivery_reader_fields "+
		"GROUP BY login, kind ORDER BY login, kind"), ledgerLines(
		"ci_lane_alert\tworkflow_job\tcompleted_at,conclusion,id,name,run_attempt,run_id,status,steps",
		"ci_lane_alert\tworkflow_run\tactor,check_suite_node_id,conclusion,created_at,display_title,event,head_branch,head_repository,head_sha,id,node_id,path,run_attempt,status",
		"deploy_state\tworkflow_job\tconclusion,id,name,run_attempt,runner_name,status,steps",
		"deploy_state\tworkflow_run\tactor,conclusion,display_title,event,head_branch,head_sha,id,run_attempt,status",
		"spend_loader\tworkflow_job\tcompleted_at,conclusion,created_at,id,labels,name,runner_group_name,runner_name,started_at,status",
		"spend_loader\tworkflow_run\tactor,check_suite_node_id,conclusion,created_at,event,head_branch,head_repository,head_sha,id,name,path,pull_requests,"+
			"referenced_workflows,repository,run_attempt,status,triggering_actor,updated_at,workflow_id",
		"trial_measure\tworkflow_job\tcheck_run_url,conclusion,head_sha,id,name,run_attempt,run_id,status",
		"trial_measure\tworkflow_run\tcheck_suite_id,conclusion,created_at,event,head_sha,id,path,pull_requests,run_attempt,run_number,status,workflow_id"); got != want {
		t.Errorf("the readers' fields are\n%s\nwant\n%s", got, want)
	}

	original := migrationStatement(t, strings.TrimPrefix(ledgerObjectsMigration, "schema/"), "CREATE OR REPLACE VIEW events.delivery_reader_fields")
	planted := strings.Replace(original, "('deploy_state', 'workflow_job',", "('deploy_state', 'no_kind',", 1)
	if planted == original {
		t.Fatal("control: the migration's delivery_reader_fields has no row of deploy_state's jobs to plant")
	}
	schema := store.Client(telemetrytest.Schema)
	restore := func(ctx context.Context) error { return schema.Exec(ctx, original) }
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := restore(ctx); err != nil {
			t.Errorf("put delivery_reader_fields back: %v", err)
		}
	})
	if err := schema.Exec(t.Context(), planted); err != nil {
		t.Fatalf("plant a delivery_reader_fields that lists no field of deploy_state's jobs: %v", err)
	}
	if got, want := answers("deploy_state"), ledgerLines("workflow_job\t1301\t13011\t1\t0\t", "workflow_job\t1301\t13012\t1\t0\t", "workflow_job\t1303\t13031\t1\t0\t",
		"workflow_job\t1304\t13041\t0\t0\t", "workflow_run\t1301\t0\t1\t1\t", "workflow_run\t1302\t0\t1\t1\t"); got != want {
		t.Errorf("with no field of deploy_state's jobs listed, its objects are\n%s\nwant no job to answer:\n%s", got, want)
	}
	if err := restore(t.Context()); err != nil {
		t.Fatalf("put delivery_reader_fields back: %v", err)
	}
	if got := answers("deploy_state"); !strings.HasPrefix(got, "workflow_job\t1301\t13011\t1\t1\t\n") {
		t.Errorf("control: with the migration's delivery_reader_fields back, deploy_state's objects are\n%s\nwant its whole job to answer", got)
	}
}

// Recording the objects GitHub returned changes no check and no coverage. The records of
// TestARecordIsCompleteOnlyWhenEveryCheckPasses (main's fixtures, copied here), each failing one
// check or none, are recorded with no returned objects for one repository and with the objects
// GitHub returned for another, with the same deliveries stored. Both read main's reasons, and the
// same coverage, the same listed objects (less the objects themselves) and the same absent objects
// (less the newest listed object). A read that answers nothing is UNKNOWN, not agreement.
func TestReturnedObjectsChangeNoCheckAndNoCoverage(t *testing.T) {
	store := ledgerStore(t)
	const typedOnly, whole = "cybermonklabs/ledger-typed-only", "cybermonklabs/ledger-returned"
	base := ledgerBase()
	from, to := base, base.Add(time.Hour-time.Second)
	runs := func(n int, first uint64) []ledgerObject {
		objects := make([]ledgerObject, n)
		for index := range objects {
			objects[index] = ledgerRun(first+uint64(index), 1, from.Add(time.Duration(index)*time.Second))
		}
		return objects
	}
	read := func(readID string, n int, change func(*ledgerRecord)) ledgerRecord {
		record := runsRead(typedOnly, readID, from, to, runs(n, uint64(1000*(len(readID)+int(readID[0]))))...)
		if change != nil {
			change(&record)
		}
		return record
	}
	jobs := func(readID string, change func(*ledgerRecord)) ledgerRecord {
		record := jobsRead(typedOnly, readID, 91, 1, ledgerJob(91001, 1, "success"))
		change(&record)
		return record
	}
	cases := []struct {
		record ledgerRecord
		want   string
	}{
		{read("complete", 150, nil), ""},
		{read("empty", 0, nil), ""},
		{read("filtered", 2, func(r *ledgerRecord) { r.request = r.listing() + "&status=completed" }), "other request"},
		{read("one-workflow", 2, func(r *ledgerRecord) {
			r.request = strings.Replace(r.listing(), "/actions/runs?", "/actions/workflows/7/runs?", 1)
		}), "other request"},
		{read("another-range", 2, func(r *ledgerRecord) { r.request = strings.Replace(r.listing(), to.Format("15:04:05"), "23:59:59", 1) }), "other request"},
		{read("no-range-end", 2, func(r *ledgerRecord) { r.to = time.Time{} }), "other request"},
		{read("refused-page", 150, func(r *ledgerRecord) { r.pages[1].status = 403 }), "refused page"},
		{read("no-total", 2, func(r *ledgerRecord) { r.total, r.pages[0].total = -1, -1 }), "no total count"},
		{read("missing-page", 150, func(r *ledgerRecord) { r.pages, r.objects = r.pages[:1], r.objects[:100] }), "missing pages"},
		{read("huge-total", 0, func(r *ledgerRecord) { r.total, r.pages[0].total = 50_000_000_100, 50_000_000_100 }), "missing pages"},
		{read("inconsistent-totals", 150, func(r *ledgerRecord) { r.pages[1].total = 151 }), "inconsistent totals"},
		{read("repeated-page", 150, func(r *ledgerRecord) { r.objects[149].id = r.objects[99].id }), "duplicate identities"},
		{read("short", 2, func(r *ledgerRecord) { r.total, r.pages[0].total = 3, 3 }), "short record"},
		{read("thousand", 1000, nil), "short record"},
		{read("moved-object", 150, func(r *ledgerRecord) { r.objects[10].page = 2 }), "page sizes"},
		{read("page-not-full", 150, func(r *ledgerRecord) {
			r.objects[99].page = 2
			r.pages[0].objects, r.pages[1].objects = 99, 51
		}), "page sizes"},
		{read("started-after-finished", 2, func(r *ledgerRecord) { r.started = r.finished.Add(time.Second) }), "open interval"},
		{read("finished-after-recorded", 2, func(r *ledgerRecord) {
			r.started, r.finished = time.Now().Add(time.Hour), time.Now().Add(time.Hour+time.Second)
		}), "open interval"},
		{read("read-too-soon", 2, func(r *ledgerRecord) { r.started = to.Add(time.Minute) }), "open interval"},
		{read("reversed-range", 2, func(r *ledgerRecord) { r.from, r.to = to, from }), "open interval"},
		{read("created-outside-the-range", 2, func(r *ledgerRecord) { r.objects[1].created = to.Add(time.Second) }), "open interval"},
		{read("run-at-attempt-0", 2, func(r *ledgerRecord) { r.objects[1].attempt = 0 }), "open interval"},
		{jobs("jobs-attempt-not-completed", func(r *ledgerRecord) { r.attemptStatus = "in_progress" }), "open interval"},
		{jobs("jobs-of-another-attempt", func(r *ledgerRecord) { r.objects[0].attempt = 2 }), "open interval"},
		{jobs("jobs-not-completed", func(r *ledgerRecord) { r.objects[0].status = "in_progress" }), "open interval"},
		{jobs("jobs-other-request", func(r *ledgerRecord) { r.request = strings.Replace(r.listing(), "/attempts/1/", "/attempts/2/", 1) }), "other request"},
		{jobs("jobs-short", func(r *ledgerRecord) { r.total, r.pages[0].total = 2, 2 }), "short record"},
		{jobs("jobs-duplicate", func(r *ledgerRecord) {
			r.objects = append(r.objects, r.objects[0])
			r.total, r.pages[0].total, r.pages[0].objects = 2, 2, 2
		}), "duplicate identities"},
		{read("pages-repeated", 150, func(r *ledgerRecord) { r.pages[1].page = 1 }), "missing pages"},
		{read("pages-gap", 150, func(r *ledgerRecord) {
			r.pages[1].page = 3
			for index := 100; index < 150; index++ {
				r.objects[index].page = 3
			}
		}), "missing pages"},
		{read("runs-naming-an-attempt", 2, func(r *ledgerRecord) { r.runID, r.runAttempt = 91, 1 }), "open interval"},
		{jobs("jobs-naming-a-range", func(r *ledgerRecord) { r.from, r.to = from, to }), "open interval"},
		{read("unknown-kind", 0, func(r *ledgerRecord) { r.kind = "pull_request" }), "unknown kind"},
	}
	// in repository, each record is the same read, its request naming that repository
	in := func(repository string, records ...ledgerRecord) []ledgerRecord {
		moved := make([]ledgerRecord, len(records))
		for index, each := range records {
			each.request = strings.Replace(each.request, "/repos/"+each.repository+"/", "/repos/"+repository+"/", 1)
			each.repository = repository
			moved[index] = each
		}
		return moved
	}
	var records []ledgerRecord
	var wantReasons []string
	for _, each := range cases {
		records = append(records, each.record)
		wantReasons = append(wantReasons, each.record.readID+"\t"+each.want)
	}
	wantReasons = append(wantReasons, "another-readers-scope\tout of scope")
	slices.Sort(wantReasons)
	for index, repository := range []string{typedOnly, whole} {
		delivery := 1_000_000 * (index + 1)
		insertBusIn(t, store, ledgerRunDelivery(t, repository, 107000, 1, "completed", from, delivery+1), ledgerRunDelivery(t, repository, 107001, 1, "completed", from.Add(time.Second), delivery+2),
			ledgerJobDelivery(t, repository, 91, 1, 91001, "success", delivery+3))
	}
	record(t, store, "spend_loader", in(typedOnly, records...)...)
	record(t, store, "renovate", runsRead(typedOnly, "another-readers-scope", from, to))
	var withObjects []returnedRead
	for _, each := range in(whole, records...) {
		withObjects = append(withObjects, returnedRead{each, returnedObjects(t, each)})
	}
	recordReturned(t, store, "spend_loader", withObjects...)
	recordReturned(t, store, "renovate", returnedRead{runsRead(whole, "another-readers-scope", from, to), nil})
	if got := count(t, store, "SELECT count() FROM events.authoritative_reads FINAL WHERE repository = '"+whole+"' AND length(returned) = length(objects) AND notEmpty(returned)"); got != len(cases)-3 {
		t.Errorf("%d records of %s hold the objects GitHub returned, want each of the %d that lists objects", got, whole, len(cases)-3)
	}

	for _, view := range []struct{ name, query string }{
		{"reasons", "SELECT read_id, reason FROM events.authoritative_read_checks%s ORDER BY read_id"},
		{"coverage", "SELECT kind, row, origin, reconciled_through, window_start, window_end, run_id, run_attempt, covered, reason, certifies FROM events.delivery_coverage%s ORDER BY ALL"},
		{"listed objects", "SELECT kind, login, read_id, complete, started_at, run_id, run_attempt, job_id, listed_status, listed_conclusion, created_at, window_start, " +
			"listed_rank, stored, stored_rank FROM events.delivery_record_objects%s ORDER BY ALL"},
		{"absent objects", "SELECT kind, run_id, run_attempt, job_id, reason, highest_listed_rank, store_rank, newest_listed_status, newest_listed_conclusion, " +
			"run_window_start, records, newest_login, newest_read_id, newest_started_at FROM events.delivery_absent_objects%s ORDER BY ALL"},
	} {
		without := store.Query(t, telemetrytest.DispatchRows, fmt.Sprintf(view.query, ledgerArgs(typedOnly, ledgerSince())))
		with := store.Query(t, telemetrytest.DispatchRows, fmt.Sprintf(view.query, ledgerArgs(whole, ledgerSince())))
		if with != without {
			t.Errorf("the %s with the objects GitHub returned:\n%s\nwant the %s without them:\n%s", view.name, with, view.name, without)
		}
		if without == "" {
			t.Errorf("UNKNOWN: the %s of the records read nothing, so their agreement proves nothing", view.name)
		}
		if want := strings.Join(wantReasons, "\n"); view.name == "reasons" && without != want {
			t.Errorf("the records read\n%s\nwant main's reasons\n%s", without, want)
		}
	}
}

// An insert whose returned objects are not the listed objects at their places is refused
// (VIOLATED_CONSTRAINT): fewer or more objects than listed, two swapped, a job of another attempt,
// status, conclusion or run, or without its run_id, an in-progress job without its conclusion key, an
// id given as text, a run created at another time, a run without its created_at, a job whose id,
// run_id or run_attempt is -1 and a run whose id or run_attempt is -1 where 0 is listed
// (JSONExtractUInt reads -1 as 0), and text that is no JSON object, or JSON's null. Controls: the
// same reads with the objects GitHub returned are taken, once each, and so are an in-progress job
// whose conclusion is null and whose id is past 2^53, a queued run whose conclusion and created_at
// are null, and a job and a run whose listed and returned integers are all 0.
func TestAReturnedObjectIsTheListedObjectAtItsPlace(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-returned-places"
	base := ledgerBase()
	jobs := jobsRead(repository, "jobs", 1501, 1, ledgerJob(15011, 1, "success"), ledgerJob(15012, 1, "failure"))
	runs := runsRead(repository, "runs", base, base.Add(15*time.Minute-time.Second), ledgerRun(1501, 1, base.Add(time.Minute)))
	inProgress := jobsRead(repository, "jobs-in-progress", 1502, 1, ledgerObject{id: 9007199254740993, attempt: 1, status: "in_progress"})
	queued := runsRead(repository, "runs-created-null", base.Add(15*time.Minute), base.Add(30*time.Minute-time.Second), ledgerObject{id: 1503, attempt: 1, status: "queued"})
	zeroJobs := jobsRead(repository, "jobs-zero", 0, 0, ledgerJob(0, 0, "success"))
	zeroRuns := runsRead(repository, "runs-zero", base.Add(30*time.Minute), base.Add(45*time.Minute-time.Second), ledgerRun(0, 0, base.Add(31*time.Minute)))
	jobObjects, runObjects := returnedObjects(t, jobs), returnedObjects(t, runs)
	inProgressObjects, queuedObjects := returnedObjects(t, inProgress), returnedObjects(t, queued)
	zeroJobObjects, zeroRunObjects := returnedObjects(t, zeroJobs), returnedObjects(t, zeroRuns)
	for _, want := range []struct{ object, field string }{{inProgressObjects[0], `"conclusion":null`}, {inProgressObjects[0], `"id":9007199254740993,`},
		{queuedObjects[0], `"conclusion":null`}, {queuedObjects[0], `"created_at":null`}} {
		if !strings.Contains(want.object, want.field) {
			t.Fatalf("control: the object the test records has no %s: %s", want.field, want.object)
		}
	}
	changedJob := func(change func(*githubJobObject)) string {
		job := newGitHubJob(repository, 1501, 1, 15011, "completed", "success")
		change(&job)
		return jsonText(t, job)
	}
	idAsText := strings.Replace(jobObjects[0], `{"id":15011,`, `{"id":"15011",`, 1)
	if idAsText == jobObjects[0] {
		t.Fatalf("control: the job the test records does not start with its id: %s", jobObjects[0])
	}
	laterRun := jsonText(t, newGitHubRun(repository, 1501, 1, "completed", "success", base.Add(2*time.Minute)))
	spendLoader := store.Client(ledgerLogin("spend_loader"))
	for _, refused := range []struct {
		name string
		read returnedRead
	}{
		{"fewer objects than listed", returnedRead{jobs, jobObjects[:1]}},
		{"more objects than listed", returnedRead{jobs, []string{jobObjects[0], jobObjects[1], jobObjects[1]}}},
		{"two objects swapped", returnedRead{jobs, []string{jobObjects[1], jobObjects[0]}}},
		{"a job of another attempt", returnedRead{jobs, []string{changedJob(func(j *githubJobObject) { j.RunAttempt = 2 }), jobObjects[1]}}},
		{"a job of another status", returnedRead{jobs, []string{changedJob(func(j *githubJobObject) { j.Status = "in_progress" }), jobObjects[1]}}},
		{"a job with no conclusion where one is listed", returnedRead{jobs, []string{changedJob(func(j *githubJobObject) { j.Conclusion = nil }), jobObjects[1]}}},
		{"a job of another run", returnedRead{jobs, []string{changedJob(func(j *githubJobObject) { j.RunID = 1599 }), jobObjects[1]}}},
		{"a job without its run_id", returnedRead{jobs, []string{withoutField(t, jobObjects[0], "run_id"), jobObjects[1]}}},
		{"an in-progress job without its conclusion", returnedRead{inProgress, []string{withoutField(t, inProgressObjects[0], "conclusion")}}},
		{"an id given as text", returnedRead{jobs, []string{idAsText, jobObjects[1]}}},
		{"a run created at another time", returnedRead{runs, []string{laterRun}}},
		{"a run without its created_at", returnedRead{queued, []string{withoutField(t, queuedObjects[0], "created_at")}}},
		{"an array", returnedRead{jobs, []string{"[15011]", jobObjects[1]}}},
		{"text that is no JSON", returnedRead{jobs, []string{"id 15011", jobObjects[1]}}},
		{"null", returnedRead{jobs, []string{"null", jobObjects[1]}}},
		{"a job whose id is -1 where 0 is listed", returnedRead{zeroJobs, []string{negative(t, zeroJobObjects[0], "id")}}},
		{"a job whose run_id is -1 where the record's is 0", returnedRead{zeroJobs, []string{negative(t, zeroJobObjects[0], "run_id")}}},
		{"a job whose run_attempt is -1 where 0 is listed", returnedRead{zeroJobs, []string{negative(t, zeroJobObjects[0], "run_attempt")}}},
		{"a run whose id is -1 where 0 is listed", returnedRead{zeroRuns, []string{negative(t, zeroRunObjects[0], "id")}}},
		{"a run whose run_attempt is -1 where 0 is listed", returnedRead{zeroRuns, []string{negative(t, zeroRunObjects[0], "run_attempt")}}},
	} {
		if err := spendLoader.Exec(t.Context(), returnedInsert(refused.read)); !eventstoreaccess.IsCode(err, violatedConstraint) {
			t.Errorf("spend_loader's record with %s = %v, want exception %d", refused.name, err, violatedConstraint)
		}
	}
	recordReturned(t, store, "spend_loader", returnedRead{jobs, jobObjects}, returnedRead{runs, runObjects},
		returnedRead{inProgress, inProgressObjects}, returnedRead{queued, queuedObjects}, returnedRead{zeroJobs, zeroJobObjects}, returnedRead{zeroRuns, zeroRunObjects})
	if got, want := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, length(returned) FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' ORDER BY read_id"),
		ledgerLines("jobs\t2", "jobs-in-progress\t1", "jobs-zero\t1", "runs\t1", "runs-created-null\t1", "runs-zero\t1"); got != want {
		t.Errorf("the records of %s are\n%s\nwant the six the controls recorded, each with its objects, and no refused one:\n%s", repository, got, want)
	}
}

// The object-fields migration sends no request: each object it makes is of the store's own engine,
// no definition of them names a table function, engine or dictionary that reaches another host or
// runs a program, none is refreshed on a schedule, and reading each uses no table function but
// values. legion_dispatch_reader reads each view it makes anew; legion_reader reads none of them,
// with the analyzer or with the former planner (TestEachReaderViewHoldsItsOwnScopeAlone says why the
// former planner is read too), and is refused events.authoritative_reads' new column with the table.
func TestTheObjectFieldsMigrationSendsNoRequestAndLegionReaderReadsNone(t *testing.T) {
	store := migratedStore(t)
	text, err := telemetry.SchemaFiles.ReadFile(ledgerObjectsMigration)
	if err != nil {
		t.Fatal(err)
	}
	made, creates := madeObjects(string(text))
	want := slices.Concat([]string{"authoritative_read_checks", "delivery_absent_objects", "delivery_record_objects"}, ledgerObjectsViews)
	slices.Sort(made)
	slices.Sort(want)
	if creates != len(made) || !slices.Equal(made, want) {
		t.Fatalf("UNKNOWN: %s holds %d CREATE statements and makes %v, want %v, each read below", ledgerObjectsMigration, creates, made, want)
	}
	if found := ledgerRequestSources(t, store, made); len(found) > 0 {
		t.Errorf("the migration's objects that could send a request: %v", found)
	}
	arguments, problems := sampleArguments(t, store)
	for _, problem := range problems {
		t.Error(problem)
	}
	comment := fmt.Sprintf("ledger-objects-requests-%d", time.Now().UnixNano())
	if functions, reads := usedTableFunctions(t, store, comment, made, arguments); functions != "['values']" || reads != len(made) {
		t.Errorf("the reads of the migration's %d views used the table functions %s in %d logged reads, want ['values'] in %d", len(made), functions, reads, len(made))
	}

	const former = " SETTINGS enable_analyzer = 0"
	code := func(err error) int {
		var refused *eventstoreaccess.Error
		if errors.As(err, &refused) {
			return refused.Code
		}
		return 0
	}
	for _, view := range ledgerObjectsViews {
		query := "SELECT count() FROM events." + view + arguments[view]
		store.Query(t, telemetrytest.DispatchRows, query)
		if got, err := store.Client(telemetrytest.Reader).Query(t.Context(), query); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("%s as %s gave %q (%v), want ACCESS_DENIED", query, telemetrytest.Reader.User, strings.TrimSpace(got), err)
		}
		got, err := store.Client(telemetrytest.ReaderPlans).Query(t.Context(), query+former)
		if eventstoreaccess.IsCode(err, accessDenied) {
			continue
		}
		if _, granted := store.Client(telemetrytest.DispatchRows).Query(t.Context(), query+former); code(err) == 0 || code(err) != code(granted) {
			t.Errorf("%s as %s%s gave %q (%v), and as %s (%v): want ACCESS_DENIED, or the error the former planner gives the login that holds the grant",
				query, telemetrytest.ReaderPlans.User, former, strings.TrimSpace(got), err, telemetrytest.DispatchRows.User, granted)
		}
	}
	if got, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.authoritative_reads WHERE notEmpty(returned)"); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading events.authoritative_reads' returned objects gave %q (%v), want ACCESS_DENIED", strings.TrimSpace(got), err)
	}
}
