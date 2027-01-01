package telemetry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// deliveryLedgerObjects are the tables and views of the delivery ledger migration,
// 20270101020528_delivery_ledger. legion_dispatch_reader reads each; legion_reader reads none, and
// each reader's own view (delivery_coverage_<login>) is granted to its login by the part that
// makes the readers' logins.
var deliveryLedgerObjects = []string{"ci_job_deliveries", "ci_run_deliveries", "authoritative_reads", "delivery_reader_scopes",
	"authoritative_read_checks", "delivery_record_objects", "delivery_absent_objects", "delivery_windows", "delivery_coverage",
	"delivery_coverage_by_login", "delivery_coverage_spend_loader", "delivery_coverage_ci_lane_alert", "delivery_coverage_deploy_state",
	"delivery_coverage_trial_measure", "delivery_coverage_review_dates", "delivery_coverage_renovate", "delivery_coverage_memory_experiment",
	"delivery_coverage_board_audit", "delivery_coverage_ctx_context_dispatch"}

// ledgerLogins are the readers the tests record reads as: users named as the readers' logins
// are, each with INSERT on events.authoritative_reads alone.
var ledgerLogins = []string{"spend_loader", "renovate", "trial_measure", "ci_lane_alert"}

const illegalColumn = 44

func ledgerLogin(name string) telemetry.Login {
	return telemetry.Login{User: name, Password: "ledger"}
}

// ledgerStore is the migrated store with the readers' users of ledgerLogins.
func ledgerStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	for _, name := range ledgerLogins {
		ledgerUser(t, store, name, "", "GRANT INSERT ON events.authoritative_reads TO "+name)
	}
	return store
}

// ledgerUser makes the user name with settings and grants, and drops it when the test ends.
func ledgerUser(t *testing.T, store *telemetrytest.Store, name, settings string, grants ...string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	statements := append([]string{"DROP USER IF EXISTS " + name,
		"CREATE USER " + name + " IDENTIFIED WITH sha256_password BY 'ledger'" + settings}, grants...)
	for _, statement := range statements {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		if err := admin.Exec(t.Context(), "DROP USER IF EXISTS "+name); err != nil {
			t.Errorf("drop the user %s: %v", name, err)
		}
	})
}

// ledgerBase is 09:00 UTC yesterday: each range the tests record is closed, and the windows up to
// now are few.
func ledgerBase() time.Time {
	return time.Now().UTC().Truncate(24 * time.Hour).Add(-15 * time.Hour)
}

func chTime(at time.Time) string {
	return at.UTC().Format(time.DateTime)
}

type ledgerPage struct {
	page, status, total, objects int // total -1 is no total_count
}

type ledgerObject struct {
	page       int
	id         uint64
	attempt    int
	status     string
	conclusion string
	created    time.Time // zero for a job, which carries none
}

type ledgerRecord struct {
	repository, kind, readID string
	from, to                 time.Time // zero for none
	runID                    uint64
	runAttempt               int
	attemptStatus            string
	perPage, total           int // total -1 is no total_count
	started, finished        time.Time
	pages                    []ledgerPage
	objects                  []ledgerObject
}

func ledgerRun(id uint64, attempt int, created time.Time) ledgerObject {
	return ledgerObject{id: id, attempt: attempt, status: "completed", conclusion: "success", created: created}
}

func ledgerJob(id uint64, attempt int, conclusion string) ledgerObject {
	return ledgerObject{id: id, attempt: attempt, status: "completed", conclusion: conclusion}
}

// runsRead is a whole runs listing of the runs created in [from, to], as GitHub answers it in pages
// of 100, read an hour after to.
func runsRead(repository, readID string, from, to time.Time, runs ...ledgerObject) ledgerRecord {
	record := ledgerRecord{repository: repository, kind: "workflow_run", readID: readID, from: from, to: to, perPage: 100,
		total: len(runs), started: to.Add(time.Hour), finished: to.Add(time.Hour + time.Second), objects: runs}
	record.paginate()
	return record
}

// jobsRead is the whole jobs listing of a completed run attempt, in pages of 100.
func jobsRead(repository, readID string, runID uint64, attempt int, jobs ...ledgerObject) ledgerRecord {
	started := ledgerBase().Add(10 * time.Hour)
	record := ledgerRecord{repository: repository, kind: "workflow_job", readID: readID, runID: runID, runAttempt: attempt,
		attemptStatus: "completed", perPage: 100, total: len(jobs), started: started, finished: started.Add(time.Second), objects: jobs}
	record.paginate()
	return record
}

// paginate puts each object on the page GitHub answers it on and gives each page, all answered 200.
func (r *ledgerRecord) paginate() {
	pages := max(1, (len(r.objects)+r.perPage-1)/r.perPage)
	r.pages = nil
	for page := 1; page <= pages; page++ {
		r.pages = append(r.pages, ledgerPage{page: page, status: 200, total: r.total, objects: min(r.perPage, len(r.objects)-(page-1)*r.perPage)})
	}
	for index := range r.objects {
		r.objects[index].page = index/r.perPage + 1
	}
}

func nullable(value int) string {
	if value < 0 {
		return "NULL"
	}
	return fmt.Sprint(value)
}

func nullableTime(at time.Time) string {
	if at.IsZero() {
		return "NULL"
	}
	return "'" + chTime(at) + "'"
}

func (r ledgerRecord) values() string {
	pages := make([]string, len(r.pages))
	for index, page := range r.pages {
		pages[index] = fmt.Sprintf("(%d, %d, %s, %d)", page.page, page.status, nullable(page.total), page.objects)
	}
	objects := make([]string, len(r.objects))
	for index, object := range r.objects {
		objects[index] = fmt.Sprintf("(%d, %d, %d, '%s', '%s', %s)", object.page, object.id, object.attempt, object.status, object.conclusion, nullableTime(object.created))
	}
	return fmt.Sprintf("('%s', '%s', '%s', 'GET %s %s', %s, %s, %d, %d, '%s', %d, %s, '%s', '%s', [%s], [%s])",
		r.repository, r.kind, r.readID, r.kind, r.repository, nullableTime(r.from), nullableTime(r.to), r.runID, r.runAttempt,
		r.attemptStatus, r.perPage, nullable(r.total), chTime(r.started), chTime(r.finished), strings.Join(pages, ", "), strings.Join(objects, ", "))
}

const recordColumns = "repository, kind, read_id, request, created_from, created_to, run_id, run_attempt, attempt_status, per_page, total_count, started_at, finished_at, pages, objects"

// record inserts each read as login records it.
func record(t *testing.T, store *telemetrytest.Store, login string, records ...ledgerRecord) {
	t.Helper()
	values := make([]string, len(records))
	for index, each := range records {
		values[index] = each.values()
	}
	insert := "INSERT INTO events.authoritative_reads (" + recordColumns + ") VALUES " + strings.Join(values, ", ")
	if err := store.Client(ledgerLogin(login)).Exec(t.Context(), insert); err != nil {
		t.Fatalf("%s records %d reads: %v", login, len(records), err)
	}
}

func ledgerRunDelivery(t *testing.T, repository string, runID uint64, attempt int, action string, created time.Time, delivery int) telemetrytest.Publish {
	t.Helper()
	status, conclusion := map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action], any(nil)
	if action == "completed" {
		conclusion = "success"
	}
	body, err := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": repository, "default_branch": "main"},
		"workflow_run": map[string]any{"id": runID, "run_attempt": attempt, "name": "CI", "path": ".github/workflows/ci.yaml", "event": "push",
			"status": status, "conclusion": conclusion, "head_branch": "main", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
			"pull_requests": []any{}, "created_at": created.Format(time.RFC3339), "run_started_at": created.Format(time.RFC3339),
			"updated_at": created.Add(time.Minute).Format(time.RFC3339)}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_run"`), Delivery: ledgerGUID(delivery), Body: body}
}

func ledgerJobDelivery(t *testing.T, repository string, runID uint64, attempt int, jobID uint64, conclusion string, delivery int) telemetrytest.Publish {
	t.Helper()
	created := ledgerBase()
	body, err := json.Marshal(map[string]any{"action": "completed", "repository": map[string]any{"full_name": repository, "default_branch": "main"},
		"workflow_job": map[string]any{"id": jobID, "run_id": runID, "run_attempt": attempt, "name": fmt.Sprintf("job-%d", jobID), "workflow_name": "CI",
			"head_branch": "main", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd", "labels": []string{"ubuntu-24.04"},
			"status": "completed", "conclusion": conclusion, "runner_name": "GitHub Actions 1", "runner_group_name": "GitHub Actions",
			"created_at": created.Format(time.RFC3339), "started_at": created.Format(time.RFC3339),
			"completed_at": created.Add(time.Minute).Format(time.RFC3339), "steps": []any{}}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_job"`), Delivery: ledgerGUID(delivery), Body: body}
}

func ledgerGUID(delivery int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", delivery)
}

// runCoverage is a repository's workflow_run coverage rows as a reader reads them: the reconciled
// row (origin, reconciled_through, reason) and each hole before until (start, reason).
func runCoverage(t *testing.T, store *telemetrytest.Store, repository string, until time.Time) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, "SELECT row, origin, reconciled_through, window_start, reason FROM events.delivery_coverage "+
		"WHERE repository = '"+repository+"' AND kind = 'workflow_run' AND (row = 'reconciled' OR window_start < '"+chTime(until)+"') ORDER BY row, window_start")
}

func absentObjects(t *testing.T, store *telemetrytest.Store, repository string) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, "SELECT kind, run_id, run_attempt, job_id, reason, records FROM events.delivery_absent_objects "+
		"WHERE repository = '"+repository+"' ORDER BY kind, run_id, run_attempt, job_id")
}

func reconciled(origin, through time.Time) string {
	if origin.IsZero() {
		return "reconciled\t\\N\t\\N\t\\N\tno matched window"
	}
	return "reconciled\t" + chTime(origin) + "\t" + chTime(through) + "\t\\N\t"
}

func hole(start time.Time, reason string) string {
	return "hole\t\\N\t\\N\t" + chTime(start) + "\t" + reason
}

// Every workflow_job and workflow_run delivery the listener sends, through events.bus_in as the
// reader inserts it, is a row of its own by GUID: two deliveries of one job attempt with different
// conclusions both stay, and the same GUID delivered twice is one row. Control: events.ci_jobs,
// which keeps one row per job attempt, holds one of the two; events.ci_runs one row per attempt.
func TestTheLedgerKeepsEveryDeliveryOfAJobAndARun(t *testing.T) {
	store := migratedStore(t)
	const repository = "cybermonklabs/ledger-deliveries"
	created := ledgerBase()
	insertBusIn(t, store,
		ledgerJobDelivery(t, repository, 91, 1, 911, "failure", 9111),
		ledgerJobDelivery(t, repository, 91, 1, 911, "cancelled", 9112),
		ledgerJobDelivery(t, repository, 91, 1, 911, "failure", 9111),
		ledgerRunDelivery(t, repository, 91, 1, "requested", created, 9101),
		ledgerRunDelivery(t, repository, 91, 1, "in_progress", created, 9102),
		ledgerRunDelivery(t, repository, 91, 1, "completed", created, 9103),
		ledgerRunDelivery(t, repository, 91, 2, "completed", created, 9104))
	jobs := store.Query(t, telemetrytest.DispatchRows, "SELECT run_attempt, job_id, delivery_id, conclusion FROM events.ci_job_deliveries FINAL "+
		"WHERE repository = '"+repository+"' ORDER BY delivery_id")
	if want := fmt.Sprintf("1\t911\t%s\tfailure\n1\t911\t%s\tcancelled", ledgerGUID(9111), ledgerGUID(9112)); jobs != want {
		t.Errorf("events.ci_job_deliveries holds\n%s\nwant both conclusions of job 911, each GUID once:\n%s", jobs, want)
	}
	if kept := count(t, store, "SELECT count() FROM events.ci_jobs FINAL WHERE repository = '"+repository+"'"); kept != 1 {
		t.Errorf("control: events.ci_jobs holds %d rows of job 911's attempt, want 1, the row the ledger's table keeps beside the other", kept)
	}
	runs := store.Query(t, telemetrytest.DispatchRows, "SELECT run_attempt, action, delivery_id FROM events.ci_run_deliveries FINAL "+
		"WHERE repository = '"+repository+"' ORDER BY delivery_id")
	want := fmt.Sprintf("1\trequested\t%s\n1\tin_progress\t%s\n1\tcompleted\t%s\n2\tcompleted\t%s", ledgerGUID(9101), ledgerGUID(9102), ledgerGUID(9103), ledgerGUID(9104))
	if runs != want {
		t.Errorf("events.ci_run_deliveries holds\n%s\nwant each delivery of each attempt:\n%s", runs, want)
	}
	if kept := count(t, store, "SELECT count() FROM events.ci_runs FINAL WHERE repository = '"+repository+"'"); kept != 2 {
		t.Errorf("control: events.ci_runs holds %d rows of run 91, want 2, one per attempt", kept)
	}
}

// A record covers nothing unless it is complete: every page answered 200 and numbered 1 to N for
// its total_count, one total on every page, no identity twice, as many objects as total_count and
// fewer than 1,000 runs, full pages but the last, a closed interval, and a login, repository and kind
// in the reader's scope. Each record below fails one check and names it; the first two pass.
func TestARecordIsCompleteOnlyWhenEveryCheckPasses(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-checks"
	base := ledgerBase()
	from, to := base, base.Add(time.Hour-time.Second)
	runs := func(n int, first uint64) []ledgerObject {
		objects := make([]ledgerObject, n)
		for index := range objects {
			objects[index] = ledgerRun(first+uint64(index), 1, from.Add(time.Duration(index)*time.Second))
		}
		return objects
	}
	complete := runsRead(repository, "a-complete", from, to, runs(150, 1000)...)
	empty := runsRead(repository, "b-empty", from, to)
	short := runsRead(repository, "c-short", from, to, runs(2, 2000)...)
	short.total, short.pages[0].total = 3, 3
	thousand := runsRead(repository, "d-thousand", from, to, runs(1000, 3000)...)
	refused := runsRead(repository, "e-refused-page", from, to, runs(150, 4000)...)
	refused.pages[1].status = 403
	missing := runsRead(repository, "f-missing-page", from, to, runs(150, 5000)...)
	missing.pages, missing.objects = missing.pages[:1], missing.objects[:100]
	repeated := runsRead(repository, "g-repeated-page", from, to, runs(150, 6000)...)
	repeated.objects[149].id = repeated.objects[99].id // page 2 repeats the last run of page 1 where GitHub's last run was
	totals := runsRead(repository, "h-inconsistent-totals", from, to, runs(150, 7000)...)
	totals.pages[1].total = 151
	open := runsRead(repository, "i-open-interval", from, to, runs(2, 8000)...)
	open.started = to.Add(time.Minute) // the range's end is less than 5 minutes before the read
	outside := runsRead(repository, "j-created-outside-the-range", from, to, runs(2, 9000)...)
	outside.objects[1].created = to.Add(time.Second)
	attempt := jobsRead(repository, "k-attempt-not-completed", 91, 1, ledgerJob(91001, 1, "success"))
	attempt.attemptStatus = "in_progress"
	kind := runsRead(repository, "l-unknown-kind", from, to)
	kind.kind = "pull_request"
	sizes := runsRead(repository, "m-page-sizes", from, to, runs(150, 10000)...)
	sizes.objects[10].page = 2
	record(t, store, "spend_loader", complete, empty, short, thousand, refused, missing, repeated, totals, open, outside, attempt, kind, sizes)
	record(t, store, "renovate", runsRead(repository, "n-another-readers-scope", from, to))
	record(t, store, "spend_loader", runsRead("outside-owner/ledger-checks", "o-another-owner", from, to))

	got := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, reason, complete FROM events.authoritative_read_checks "+
		"WHERE repository IN ('"+repository+"', 'outside-owner/ledger-checks') ORDER BY read_id")
	want := strings.Join([]string{
		"a-complete\t\t1",
		"b-empty\t\t1",
		"c-short\tshort record\t0",
		"d-thousand\tshort record\t0",
		"e-refused-page\trefused page\t0",
		"f-missing-page\tmissing pages\t0",
		"g-repeated-page\tduplicate identities\t0",
		"h-inconsistent-totals\tinconsistent totals\t0",
		"i-open-interval\topen interval\t0",
		"j-created-outside-the-range\topen interval\t0",
		"k-attempt-not-completed\topen interval\t0",
		"l-unknown-kind\tunknown kind\t0",
		"m-page-sizes\tpage sizes\t0",
		"n-another-readers-scope\tout of scope\t0",
		"o-another-owner\tout of scope\t0",
	}, "\n")
	if got != want {
		t.Errorf("events.authoritative_read_checks:\n%s\nwant:\n%s", got, want)
	}
}

// reconciled_through is the end of the unbroken run of matched windows from origin: an interior
// short record holds it at the short window's start, a later matched window does not move it, and
// every unmatched window after it is a hole with its reason. A complete record of the hole, with
// each run it lists stored, moves it to the end of the new unbroken run.
func TestReconciledThroughStopsAtTheFirstHole(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-holes"
	base := ledgerBase()
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 501, 1, "completed", at(5), 5011))
	short := runsRead(repository, "r2-short", at(30), at(45).Add(-time.Second), ledgerRun(502, 1, at(31)))
	short.total, short.pages[0].total = 2, 2
	refused := runsRead(repository, "r4-refused", at(60), at(75).Add(-time.Second))
	refused.total, refused.pages = 150, []ledgerPage{{page: 1, status: 200, total: 150, objects: 0}, {page: 2, status: 502, total: -1, objects: 0}}
	record(t, store, "spend_loader",
		runsRead(repository, "r1", at(0), at(30).Add(-time.Second), ledgerRun(501, 1, at(5))),
		short,
		runsRead(repository, "r3", at(45), at(60).Add(-time.Second)),
		refused)
	want := strings.Join([]string{hole(at(30), "short record"), hole(at(60), "refused page"), hole(at(75), "no record yet"), reconciled(at(0), at(30))}, "\n")
	if got := runCoverage(t, store, repository, at(90)); got != want {
		t.Errorf("coverage with an interior short record:\n%s\nwant:\n%s", got, want)
	}
	if matched := store.Query(t, telemetrytest.DispatchRows, "SELECT matched FROM events.delivery_windows WHERE repository = '"+repository+"' AND window_start = '"+chTime(at(45))+"'"); matched != "1" {
		t.Errorf("the window after the hole, which r3 covers, is matched %q, want 1: reconciled_through stays at the hole though a later window matched", matched)
	}

	insertBusIn(t, store, ledgerRunDelivery(t, repository, 502, 1, "completed", at(31), 5021), ledgerRunDelivery(t, repository, 503, 1, "completed", at(40), 5031))
	record(t, store, "spend_loader", runsRead(repository, "r5-fills-the-hole", at(30), at(45).Add(-time.Second), ledgerRun(502, 1, at(31)), ledgerRun(503, 1, at(40))))
	want = strings.Join([]string{hole(at(60), "refused page"), hole(at(75), "no record yet"), reconciled(at(0), at(60))}, "\n")
	if got := runCoverage(t, store, repository, at(90)); got != want {
		t.Errorf("coverage once a complete record covers the hole:\n%s\nwant:\n%s", got, want)
	}
}

// Lag and gap: a window whose complete record lists a run the store does not hold yet, or holds at
// an earlier status, is a hole (absent objects) that shows the run, until the store holds it at the
// listed status; a delivery the store then loses makes it a hole again, the lost run shown.
func TestAWindowWithAnAbsentRunIsAHoleUntilTheStoreHoldsIt(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-lag"
	base := ledgerBase()
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 601, 1, "completed", base.Add(2*time.Minute), 6011))
	record(t, store, "spend_loader", runsRead(repository, "r1", base, base.Add(15*time.Minute-time.Second),
		ledgerRun(601, 1, base.Add(2*time.Minute)), ledgerRun(602, 1, base.Add(7*time.Minute))))
	unmatched := strings.Join([]string{hole(base, "absent objects"), hole(base.Add(15*time.Minute), "no record yet"), reconciled(time.Time{}, time.Time{})}, "\n")
	until := base.Add(30 * time.Minute)
	if got := runCoverage(t, store, repository, until); got != unmatched {
		t.Errorf("coverage before run 602's delivery is stored (lag):\n%s\nwant:\n%s", got, unmatched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t602\t1\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects before run 602's delivery:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 602, 1, "requested", base.Add(7*time.Minute), 6021))
	if got, want := absentObjects(t, store, repository), "workflow_run\t602\t1\t0\tbehind the record\t1"; got != want {
		t.Errorf("absent objects with run 602 stored as requested, the record listing it completed:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 602, 1, "completed", base.Add(7*time.Minute), 6022))
	matched := strings.Join([]string{hole(base.Add(15*time.Minute), "no record yet"), reconciled(base, base.Add(15*time.Minute))}, "\n")
	if got := runCoverage(t, store, repository, until); got != matched {
		t.Errorf("coverage once run 602's delivery is stored:\n%s\nwant:\n%s", got, matched)
	}
	if got := absentObjects(t, store, repository); got != "" {
		t.Errorf("absent objects once each listed run is stored: %q, want none", got)
	}

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events.ci_runs DELETE WHERE repository = '"+repository+"' AND run_id = 601 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatalf("lose run 601's stored delivery: %v", err)
	}
	if got := runCoverage(t, store, repository, until); got != unmatched {
		t.Errorf("coverage once run 601's stored delivery is lost (gap):\n%s\nwant:\n%s", got, unmatched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t601\t1\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects once run 601's stored delivery is lost:\n%s\nwant:\n%s", got, want)
	}
}

// An attempt's job set is covered only by a complete jobs record of that attempt whose every job
// the store holds. A rerun of a failed job copies each passed job into the new attempt under a new
// id, and GitHub sends no delivery for a copy: the attempt stays uncovered, each copy shown absent,
// found in the recorded jobs read alone. An attempt no record names has no row, and the runs window
// certifies that the run was created, not its newest attempt: a later listing of attempt 3, which no
// delivery stored, shows that attempt absent.
func TestAnAttemptsJobSetIsCoveredOnlyByItsOwnCompleteRecord(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-attempts"
	base := ledgerBase()
	insertBusIn(t, store,
		ledgerRunDelivery(t, repository, 701, 1, "completed", base.Add(time.Minute), 7001),
		ledgerJobDelivery(t, repository, 701, 1, 7011, "success", 7011),
		ledgerJobDelivery(t, repository, 701, 1, 7012, "success", 7012),
		ledgerJobDelivery(t, repository, 701, 1, 7013, "failure", 7013),
		ledgerJobDelivery(t, repository, 701, 2, 7023, "success", 7023))
	record(t, store, "trial_measure",
		jobsRead(repository, "attempt-1", 701, 1, ledgerJob(7011, 1, "success"), ledgerJob(7012, 1, "success"), ledgerJob(7013, 1, "failure")),
		jobsRead(repository, "attempt-2", 701, 2, ledgerJob(7021, 2, "success"), ledgerJob(7022, 2, "success"), ledgerJob(7023, 2, "success")))
	attempts := store.Query(t, telemetrytest.DispatchRows, "SELECT run_attempt, covered, reason, certifies FROM events.delivery_coverage "+
		"WHERE repository = '"+repository+"' AND kind = 'workflow_job' ORDER BY run_attempt")
	want := "1\t1\t\tthe job set of this completed attempt, and not that no newer attempt exists\n" +
		"2\t0\tabsent objects\tnothing: a consumer of this attempt makes its own read"
	if attempts != want {
		t.Errorf("attempt coverage of run 701:\n%s\nwant attempt 1 covered, attempt 2 not and attempt 3 absent:\n%s", attempts, want)
	}
	if got, want := absentObjects(t, store, repository), "workflow_job\t701\t2\t7021\tno delivery\t1\nworkflow_job\t701\t2\t7022\tno delivery\t1"; got != want {
		t.Errorf("absent objects of run 701:\n%s\nwant the two copies of attempt 2:\n%s", got, want)
	}

	window := base.Add(15*time.Minute - time.Second)
	record(t, store, "spend_loader", runsRead(repository, "runs-then", base, window, ledgerRun(701, 1, base.Add(time.Minute))))
	certifies := store.Query(t, telemetrytest.DispatchRows, "SELECT certifies FROM events.delivery_coverage WHERE repository = '"+repository+"' AND row = 'reconciled'")
	if !strings.Contains(certifies, "not the newest attempt or current status") {
		t.Errorf("the workflow_run coverage certifies %q, want which runs were created and not the newest attempt", certifies)
	}
	record(t, store, "spend_loader", runsRead(repository, "runs-later", base, window, ledgerRun(701, 3, base.Add(time.Minute))))
	if matched := store.Query(t, telemetrytest.DispatchRows, "SELECT matched FROM events.delivery_windows WHERE repository = '"+repository+"' AND window_start = '"+chTime(base)+"'"); matched != "1" {
		t.Errorf("the window in which run 701 was created is matched %q, want 1: the earlier record listed every run created in it", matched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_job\t701\t2\t7021\tno delivery\t1\nworkflow_job\t701\t2\t7022\tno delivery\t1\nworkflow_run\t701\t3\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects once a listing names attempt 3:\n%s\nwant attempt 3 of run 701 too:\n%s", got, want)
	}
}

// A record is the inserting login's: login and recorded_at are the server's, an insert that names
// either is refused, so no reader records a read as another's, and the same read recorded again is
// one row. A record of a repository or kind outside the login's scope advances nothing, where the
// same record in its scope covers the windows. The readers' logins get INSERT in a later part, which
// must pin insert_allow_materialized_columns = 0 CONST: the control is a login without it, which
// names another reader.
func TestARecordIsTheInsertingLoginsAndCountsOnlyInItsScope(t *testing.T) {
	store := ledgerStore(t)
	const repository, outside, inside = "cybermonklabs/ledger-logins", "cybermonklabs/ledger-scope", "cybermonklabs/ledger-scope-control"
	base := ledgerBase()
	read := runsRead(repository, "r1", base, base.Add(15*time.Minute-time.Second))
	for _, column := range []string{"login", "recorded_at"} {
		value := map[string]string{"login": "'renovate'", "recorded_at": "'" + chTime(base) + "'"}[column]
		insert := "INSERT INTO events.authoritative_reads (" + recordColumns + ", " + column + ") VALUES " + strings.TrimSuffix(read.values(), ")") + ", " + value + ")"
		if err := store.Client(ledgerLogin("spend_loader")).Exec(t.Context(), insert); !telemetry.IsCode(err, illegalColumn) {
			t.Errorf("spend_loader's insert that names %s = %v, want exception %d", column, err, illegalColumn)
		}
	}
	record(t, store, "spend_loader", read)
	record(t, store, "spend_loader", read)
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT login, count() FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' GROUP BY login"); got != "spend_loader\t1" {
		t.Errorf("the read spend_loader recorded twice is %q, want one row of login spend_loader", got)
	}

	record(t, store, "renovate", runsRead(outside, "runs", base, base.Add(time.Hour-time.Second)),
		jobsRead(outside, "jobs", 92, 1))
	record(t, store, "spend_loader", runsRead(inside, "runs", base, base.Add(time.Hour-time.Second)))
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT DISTINCT reason FROM events.authoritative_read_checks WHERE repository = '"+outside+"'"); got != "out of scope" {
		t.Errorf("renovate's records of workflow runs and jobs read %q, want out of scope", got)
	}
	if rows := count(t, store, "SELECT count() FROM events.delivery_coverage WHERE repository = '"+outside+"'"); rows != 0 {
		t.Errorf("renovate's records give %d coverage rows, want none", rows)
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT row, origin, reconciled_through FROM events.delivery_coverage WHERE repository = '"+inside+"' AND row = 'reconciled'"); got != "reconciled\t"+chTime(base)+"\t"+chTime(base.Add(time.Hour)) {
		t.Errorf("control: spend_loader's same record in its scope gives %q, want the hour reconciled", got)
	}

	ledgerUser(t, store, "ledger_pinned", " SETTINGS insert_allow_materialized_columns = 0 CONST", "GRANT INSERT ON events.authoritative_reads TO ledger_pinned")
	forged := "INSERT INTO events.authoritative_reads (" + recordColumns + ", login) SETTINGS insert_allow_materialized_columns = 1 VALUES " +
		strings.TrimSuffix(runsRead(repository, "forged", base, base.Add(15*time.Minute-time.Second)).values(), ")") + ", 'renovate')"
	if err := store.Client(ledgerLogin("ledger_pinned")).Exec(t.Context(), forged); !telemetry.IsCode(err, constraintViolation) {
		t.Errorf("a login pinned to insert_allow_materialized_columns = 0 naming renovate = %v, want exception %d", err, constraintViolation)
	}
	if err := store.Client(ledgerLogin("spend_loader")).Exec(t.Context(), forged); err != nil {
		t.Fatalf("control: spend_loader, which no setting pins, naming renovate: %v", err)
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT login FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' AND read_id = 'forged'"); got != "renovate" {
		t.Errorf("control: the login spend_loader named is %q, want renovate, so the pin is what stops it", got)
	}
}

type scopeRow struct{ repository, kind string }

// inScope reports whether repository and kind are of scope, as the coverage views match them.
func inScope(scope []scopeRow, repository, kind string) bool {
	return slices.ContainsFunc(scope, func(row scopeRow) bool {
		if row.kind != kind {
			return false
		}
		if row.repository == "*" {
			return true
		}
		if prefix, ok := strings.CutSuffix(row.repository, "*"); ok && strings.HasSuffix(prefix, "/") {
			return strings.HasPrefix(repository, prefix)
		}
		return row.repository == repository
	})
}

// Each reader's view holds the coverage rows of its scope's repositories and kinds alone, and one
// scope row for each of its scope's rows, which says what the store certifies for that kind. A
// login granted its own view alone reads it, as the view runs as its definer, and is refused the
// coverage of every reader. Control: the coverage of every reader holds rows that renovate's scope
// does not, so the scope check can fail.
func TestEachReaderViewHoldsItsOwnScopeAlone(t *testing.T) {
	store := ledgerStore(t)
	const mine, lane = "cybermonklabs/ledger-views", "theorem-labs/agent-infra"
	base := ledgerBase()
	insertBusIn(t, store, ledgerJobDelivery(t, mine, 801, 1, 8011, "success", 8011), ledgerJobDelivery(t, lane, 802, 1, 8021, "success", 8021))
	record(t, store, "spend_loader", runsRead(mine, "runs", base, base.Add(time.Hour-time.Second)))
	record(t, store, "trial_measure", jobsRead(mine, "jobs", 801, 1, ledgerJob(8011, 1, "success")))
	record(t, store, "ci_lane_alert", jobsRead(lane, "jobs", 802, 1, ledgerJob(8021, 1, "success")))

	scopes := map[string][]scopeRow{}
	for line := range strings.Lines(store.Query(t, telemetrytest.DispatchRows, "SELECT login, repository, kind FROM events.delivery_reader_scopes ORDER BY ALL")) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		scopes[fields[0]] = append(scopes[fields[0]], scopeRow{fields[1], fields[2]})
	}
	if logins := slices.Sorted(maps.Keys(scopes)); !slices.Equal(logins, []string{"board_audit", "ci_lane_alert", "ctx_context_dispatch", "deploy_state", "memory_experiment", "renovate", "review_dates", "spend_loader", "trial_measure"}) {
		t.Fatalf("events.delivery_reader_scopes names the logins %v, want one per reader view", logins)
	}
	held := map[string]string{}
	for login, scope := range scopes {
		rows := store.Query(t, telemetrytest.DispatchRows, "SELECT row, repository, kind, run_id, certifies FROM events.delivery_coverage_"+login+
			" WHERE row = 'scope' OR repository IN ('"+mine+"', '"+lane+"') ORDER BY ALL")
		var scopeRows []scopeRow
		var covered []string
		for line := range strings.Lines(rows) {
			fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if fields[0] == "scope" {
				scopeRows = append(scopeRows, scopeRow{fields[1], fields[2]})
				if fields[2] != "workflow_run" && fields[2] != "workflow_job" && fields[4] != "no recorded read covers this kind, so the store certifies nothing for it" {
					t.Errorf("%s's scope row of %s certifies %q, want nothing", login, fields[2], fields[4])
				}
				continue
			}
			if !inScope(scope, fields[1], fields[2]) {
				t.Errorf("events.delivery_coverage_%s holds a %s row of %s, which its scope does not name", login, fields[2], fields[1])
			}
			covered = append(covered, fields[0]+" "+fields[1]+" "+fields[3])
		}
		slices.SortFunc(scopeRows, func(a, b scopeRow) int { return strings.Compare(a.repository+a.kind, b.repository+b.kind) })
		slices.SortFunc(scope, func(a, b scopeRow) int { return strings.Compare(a.repository+a.kind, b.repository+b.kind) })
		if !slices.Equal(scopeRows, scope) {
			t.Errorf("events.delivery_coverage_%s's scope rows are %v, want its scope %v", login, scopeRows, scope)
		}
		slices.Sort(covered)
		held[login] = strings.Join(slices.Compact(covered), ", ")
	}
	for login, want := range map[string]string{
		"spend_loader":  "attempt " + mine + " 801, attempt " + lane + " 802, hole " + mine + " 0, reconciled " + mine + " 0",
		"trial_measure": "attempt " + mine + " 801, attempt " + lane + " 802",
		"ci_lane_alert": "attempt " + lane + " 802",
		"deploy_state":  "attempt " + lane + " 802",
		"renovate":      "",
	} {
		if held[login] != want {
			t.Errorf("events.delivery_coverage_%s holds %q of the test's repositories, want %q", login, held[login], want)
		}
	}

	everyone := store.Query(t, telemetrytest.DispatchRows, "SELECT DISTINCT repository, kind FROM events.delivery_coverage WHERE repository IN ('"+mine+"', '"+lane+"')")
	outside := 0
	for line := range strings.Lines(everyone) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if !inScope(scopes["renovate"], fields[0], fields[1]) {
			outside++
		}
	}
	if outside == 0 {
		t.Errorf("control: the coverage of every reader holds no row outside renovate's scope (%q), so the check above cannot fail", everyone)
	}

	ledgerUser(t, store, "ledger_view_probe", "", "GRANT SELECT ON events.delivery_coverage_renovate TO ledger_view_probe")
	probe := ledgerLogin("ledger_view_probe")
	if got := store.Query(t, probe, "SELECT count() FROM events.delivery_coverage_renovate"); got != "3" {
		t.Errorf("a login granted events.delivery_coverage_renovate alone reads %s rows of it, want renovate's 3 scope rows", got)
	}
	if _, err := store.Client(probe).Query(t.Context(), "SELECT count() FROM events.delivery_coverage"); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("that login reading events.delivery_coverage = %v, want ACCESS_DENIED", err)
	}
}

// requestSource matches what lets a ClickHouse query reach another host or run a program: a table
// function or engine that reads a URL, an object store, a remote server, a database, a dictionary
// or a program, and a refreshable view, which runs on a schedule.
var requestSource = regexp.MustCompile(`(?i)\b(url|urlCluster|s3|s3Cluster|gcs|azureBlobStorage|azureBlobStorageCluster|hdfs|hdfsCluster|remote|remoteSecure|cluster|clusterAllReplicas|mysql|postgresql|mongodb|redis|jdbc|odbc|executable|dictionary|dictGet\w*|iceberg\w*|deltaLake\w*|hudi\w*)\s*\(|\bREFRESH\b`)

// ledgerRequestSources names each of objects whose engine is none of the store's own or whose
// definition can send a request, and each object it could not read, as UNKNOWN.
func ledgerRequestSources(t *testing.T, store *telemetrytest.Store, objects []string) []string {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, "SELECT name, engine, replaceAll(create_table_query, '\\n', ' ') FROM system.tables "+
		"WHERE database = 'events' AND name IN ('"+strings.Join(objects, "', '")+"') ORDER BY name")
	var found, read []string
	for line := range strings.Lines(answer) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		if len(fields) != 3 {
			found = append(found, "UNKNOWN: unreadable row "+line)
			continue
		}
		read = append(read, fields[0])
		if !slices.Contains([]string{"ReplicatedReplacingMergeTree", "View", "MaterializedView"}, fields[1]) {
			found = append(found, fields[0]+" (engine "+fields[1]+")")
		}
		if match := requestSource.FindString(fields[2]); match != "" {
			found = append(found, fields[0]+" ("+match+")")
		}
	}
	for _, object := range objects {
		if !slices.Contains(read, object) {
			found = append(found, "UNKNOWN: events."+object+" is not in system.tables")
		}
	}
	return found
}

// usedTableFunctions reads each of views with the log comment, then answers the table functions
// system.query_log records for those reads, and how many of the reads it records.
func usedTableFunctions(t *testing.T, store *telemetrytest.Store, comment string, views []string) (string, int) {
	t.Helper()
	for _, view := range views {
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), "SELECT count() FROM events."+view+" SETTINGS log_comment = '"+comment+"'"); err != nil {
			t.Errorf("read events.%s: %v", view, err)
		}
	}
	store.FlushLogs(t)
	answer := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupUniqArrayArray(used_table_functions)), count() FROM system.query_log "+
		"WHERE log_comment = '"+comment+"' AND type = 'QueryFinish'")
	functions, reads, _ := strings.Cut(answer, "\t")
	n, err := strconv.Atoi(reads)
	if err != nil {
		t.Fatalf("system.query_log's count of the reads: %q: %v", answer, err)
	}
	return functions, n
}

// The ledger sends no GitHub request, nor any other: its tables are the store's own engine, no
// definition of its tables and views names a table function, engine or dictionary that reaches
// another host or runs a program, and none is refreshed on a schedule. Reading every view uses no
// table function but values, the readers' scopes. Control: a view planted beside them that reads a
// URL is named by the same check, and a view planted over a table function is seen in the reads.
func TestTheDeliveryLedgerSendsNoRequest(t *testing.T) {
	store := migratedStore(t)
	objects := slices.Concat(deliveryLedgerObjects, []string{"ci_job_deliveries_mv", "ci_run_deliveries_mv"})
	if found := ledgerRequestSources(t, store, objects); len(found) > 0 {
		t.Errorf("the ledger's objects that could send a request: %v", found)
	}
	views := slices.DeleteFunc(slices.Clone(deliveryLedgerObjects), func(name string) bool {
		return slices.Contains([]string{"ci_job_deliveries", "ci_run_deliveries", "authoritative_reads"}, name)
	})
	comment := fmt.Sprintf("ledger-requests-%d", time.Now().UnixNano())
	if functions, reads := usedTableFunctions(t, store, comment, views); functions != "['values']" || reads != len(views) {
		t.Errorf("the reads of the ledger's %d views used the table functions %s in %d logged reads, want ['values'] in %d", len(views), functions, reads, len(views))
	}

	admin := store.Client(telemetrytest.Admin)
	planted := []string{"CREATE VIEW events.ledger_planted_request AS SELECT * FROM url('http://127.0.0.1:9/ledger', 'CSV', 'x String')",
		"CREATE VIEW events.ledger_planted_function AS SELECT * FROM numbers(1)"}
	for _, statement := range planted {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		for _, view := range []string{"ledger_planted_request", "ledger_planted_function"} {
			if err := admin.Exec(t.Context(), "DROP VIEW IF EXISTS events."+view); err != nil {
				t.Errorf("drop events.%s: %v", view, err)
			}
		}
	})
	if found := ledgerRequestSources(t, store, slices.Concat(objects, []string{"ledger_planted_request"})); !slices.ContainsFunc(found, func(name string) bool { return strings.HasPrefix(name, "ledger_planted_request (url(") }) {
		t.Errorf("control: the check names %v, not the planted view that reads a URL", found)
	}
	if found := ledgerRequestSources(t, store, slices.Concat(objects, []string{"ledger_missing"})); !slices.Contains(found, "UNKNOWN: events.ledger_missing is not in system.tables") {
		t.Errorf("control: the check names %v, not the object it could not read as UNKNOWN", found)
	}
	control := fmt.Sprintf("ledger-requests-control-%d", time.Now().UnixNano())
	if functions, reads := usedTableFunctions(t, store, control, slices.Concat(views, []string{"ledger_planted_function"})); functions != "['numbers','values']" || reads != len(views)+1 {
		t.Errorf("control: the reads with a view over numbers() used %s in %d logged reads, want ['numbers','values'] in %d", functions, reads, len(views)+1)
	}
}
