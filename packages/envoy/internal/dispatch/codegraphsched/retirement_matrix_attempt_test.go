package codegraphsched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type retirementAttemptState int

const (
	attemptMatrixFresh retirementAttemptState = iota
	attemptMatrixInherited
	attemptMatrixIntent
	attemptMatrixAdmitted
	attemptMatrixMismatch
	attemptMatrixObserved
	attemptMatrixTerminal
	attemptMatrixLegacyPending
	attemptMatrixTerminalPending
	attemptMatrixClosedUnproved
	attemptMatrixClosedProved
)

var retirementAttemptStateNames = [...]string{
	"fresh-unsealed",
	"inherited-sealed-no-intent",
	"create-possibly-issued-result-unknown",
	"admitted-with-exact-uid",
	"mismatch-recorded-exact-uid-bound",
	"observed-terminal-stamp-unconfirmed",
	"terminal-no-pending-result",
	"legacy-pending-no-terminal-proof",
	"terminal-with-saved-pending-readback",
	"closed-for-retry-terminal-unproved",
	"closed-with-terminal-proof",
}

var retirementAttemptEventNames = [...]string{
	"create",
	"create-retry",
	"return-lost",
	"verified-running",
	"verified-terminal",
	"manager-missing",
	"manager-unavailable-or-uid-refused",
	"complete-strict-receipts",
	"provisional-receipts",
	"receipt-scan-error",
	"weaker-reread",
	"mismatch-deleted-while-active",
	"mismatch-deleted-while-retired",
	"stop",
	"restart",
	"source-path-change",
}

const attemptMatrixRenamedRepo = "github.com/example/renamed-attempt-matrix"

var (
	attemptMatrixScanFailed    = errors.New("regional receipt scan failed")
	attemptMatrixLostReturn    = errors.New("manager POST return lost")
	attemptMatrixStampRollback = errors.New("terminal stamp transaction rolled back")
	attemptMatrixStampLostAck  = errors.New("terminal stamp commit acknowledgement lost")
)

// TestRetirementLifecycleAttempt exercises each accepted initializer attempt coordinate.
func TestRetirementLifecycleAttempt(t *testing.T) {
	for row, state := range retirementAttemptStateNames {
		t.Run(state, func(t *testing.T) {
			for _, event := range retirementAttemptEventNames {
				t.Run(event, func(t *testing.T) {
					cell := newRetirementAttemptCell(t, retirementAttemptState(row))
					switch cell.state {
					case attemptMatrixObserved:
						cell.observeBeforeStamp(event)
					case attemptMatrixClosedUnproved, attemptMatrixClosedProved:
						cell.reconcileHistory(event)
					default:
						cell.reconcileOpen(event)
					}
				})
			}
		})
	}
}

type retirementAttemptRecord struct {
	request                       JobRequest
	result                        *Result
	terminal                      bool
	created, intent, finished     int64
	outcome, runState, runOutcome string
	runFinished, nextAttempt      int64
	attempts                      int
}

type retirementAttemptCell struct {
	t         *testing.T
	f         *fixture
	state     retirementAttemptState
	initial   retirementAttemptRecord
	ports     *retirementAttemptPorts
	scheduler *Scheduler
}

func newRetirementAttemptCell(t *testing.T, state retirementAttemptState) *retirementAttemptCell {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineA, true))
	chain, err := readChain(f.db.QueryRow(f.ctx, selectChains+` where c.test and c.repository_id = $1 and c.engine_hash = $2`, testRepositoryID, engineA))
	requireOK(t, err)
	tx, err := f.db.BeginTx(f.ctx, pgx.TxOptions{})
	requireOK(t, err)
	defer tx.Rollback(f.ctx)
	_, err = tx.Exec(f.ctx, `update codegraph_chains set covered_version = due_version where test and chain_id = $1`, chain.ID)
	requireOK(t, err)
	run, err := insertRun(f.ctx, tx, chain.request(KindInitializeIndex), "initialize-index:"+chain.ID, f.now)
	requireOK(t, err)
	attempt, err := insertAttempt(f.ctx, tx, run, 1, "", f.now)
	requireOK(t, err)
	request := attempt.request
	if state != attemptMatrixFresh {
		request.JobManifest = attemptMatrixManifest(request.Name, "builder:v1")
		request.JobNormalizationVersion = 1
	}
	var intent, created, finished *time.Time
	var result *Result
	var outcome string
	runState, runOutcome, next := "open", "", f.now
	var runFinished *time.Time
	terminal := state == attemptMatrixTerminal || state == attemptMatrixTerminalPending || state == attemptMatrixClosedProved
	if state >= attemptMatrixIntent {
		intent = &f.now
	}
	if state >= attemptMatrixAdmitted && state != attemptMatrixObserved {
		request.JobUID = request.Name + "-uid"
		created = &f.now
	}
	if state == attemptMatrixMismatch || state == attemptMatrixClosedUnproved {
		request.JobMismatch = attemptMatrixSpecMismatch(request.Name + "-uid")
	}
	if state == attemptMatrixLegacyPending || state == attemptMatrixTerminalPending {
		result, outcome = attemptMatrixPendingReceipt(), "initializer-readback"
	}
	switch state {
	case attemptMatrixClosedUnproved:
		finished = &f.now
		outcome, runOutcome, next = "job-spec-mismatch", "job-spec-mismatch", f.now.Add(time.Minute)
		result = &Result{Reason: request.JobMismatch.Error()}
	case attemptMatrixClosedProved:
		finished, runFinished = &f.now, &f.now
		outcome, runState, runOutcome = "ok", "done", "ok"
		result = attemptMatrixStrictReceipt()
	}
	_, err = tx.Exec(f.ctx, `update codegraph_attempts set request = case when $7 then $2::jsonb || '{"InitializerTerminalVerified":true}'::jsonb else $2::jsonb end,
		job_create_started_at = $3, job_created_at = $4, finished_at = $5, outcome = $6, result = $8 where job_name = $1`,
		request.Name, request, intent, created, finished, outcome, terminal, result)
	requireOK(t, err)
	_, err = tx.Exec(f.ctx, `update codegraph_runs set state = $2, outcome = $3, next_attempt_at = $4, finished_at = $5 where run_id = $1`,
		run.id, runState, runOutcome, next, runFinished)
	requireOK(t, err)
	requireOK(t, tx.Commit(f.ctx))

	cell := &retirementAttemptCell{t: t, f: f, state: state}
	cell.initial = cell.read(request.Name)
	cell.ports = &retirementAttemptPorts{fakePorts: f.ports, cell: cell, target: cell.initial.request}
	cell.scheduler = New(f.db, cell.ports, f.clock)
	epoch := func(value *time.Time) int64 {
		if value == nil {
			return 0
		}
		return value.Unix()
	}
	cell.assertRecord(retirementAttemptRecord{
		request: request, result: result, terminal: terminal,
		created: epoch(created), intent: epoch(intent), finished: epoch(finished), outcome: outcome,
		runState: runState, runOutcome: runOutcome, runFinished: epoch(runFinished), nextAttempt: next.Unix(), attempts: 1,
	})
	f.now = f.now.Add(time.Second)
	return cell
}

func attemptMatrixManifest(name, image string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"name":%q,"image":%q}`, name, image))
}

func attemptMatrixSpecMismatch(uid string) *JobSpecMismatch {
	return &JobSpecMismatch{UID: uid, ExpectedHash: engineA, ObservedHash: engineB, ObservedAnnotation: engineA}
}

func attemptMatrixStrictReceipt() *Result {
	result := regionalSuccess()
	const receipt = "gs://example-west/attempt/pod.json"
	result.Receipts = map[string]int64{receipt: 17}
	result.Pods = []string{"071ea8d3-71fc-438b-b147-9957635b9c80"}
	result.Buckets["us-west1"] = BucketResult{Result: "ok", Receipt: receipt}
	result.Buckets["us-central1"] = BucketResult{Result: "ok", Receipt: receipt}
	return result
}

func attemptMatrixPendingReceipt() *Result {
	result := attemptMatrixStrictReceipt()
	central := result.Buckets["us-central1"]
	central.Result = "unresolved"
	central.Reason = "Central index missing"
	result.Buckets["us-central1"] = central
	return result
}

func (c *retirementAttemptCell) read(name string) retirementAttemptRecord {
	c.t.Helper()
	var got retirementAttemptRecord
	requireOK(c.t, c.f.db.QueryRow(c.f.ctx, `select a.request, a.result,
		coalesce(a.request->>'InitializerTerminalVerified' = 'true', false),
		coalesce(extract(epoch from a.job_created_at)::bigint, 0),
		coalesce(extract(epoch from a.job_create_started_at)::bigint, 0),
		coalesce(extract(epoch from a.finished_at)::bigint, 0),
		coalesce(a.outcome, ''), r.state, coalesce(r.outcome, ''),
		coalesce(extract(epoch from r.finished_at)::bigint, 0), extract(epoch from r.next_attempt_at)::bigint,
		(select count(*) from codegraph_attempts sibling where sibling.run_id = r.run_id)
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1 and r.test and r.kind = 'initialize-index'`, name).Scan(
		&got.request, &got.result, &got.terminal, &got.created, &got.intent, &got.finished,
		&got.outcome, &got.runState, &got.runOutcome, &got.runFinished, &got.nextAttempt, &got.attempts))
	return got
}

func (c *retirementAttemptCell) assertRecord(want retirementAttemptRecord) {
	c.t.Helper()
	got := c.read(c.initial.request.Name)
	c.assertManifest(got.request.JobManifest, want.request.JobManifest)
	c.assertJSON("engine", got.request.Engine.JSON, want.request.Engine.JSON)
	got.request.Engine.JSON, want.request.Engine.JSON = nil, nil
	if got.request.Engine.ActivatedAt != nil && want.request.Engine.ActivatedAt != nil &&
		got.request.Engine.ActivatedAt.Equal(*want.request.Engine.ActivatedAt) {
		got.request.Engine.ActivatedAt, want.request.Engine.ActivatedAt = nil, nil
	}
	got.request.JobManifest, want.request.JobManifest = nil, nil
	if !reflect.DeepEqual(got, want) {
		actual, _ := json.Marshal(got.request)
		expected, _ := json.Marshal(want.request)
		c.t.Errorf("durable initializer differs\ngot  %+v request=%s result=%+v\nwant %+v request=%s result=%+v",
			got, actual, got.result, want, expected, want.result)
	}
}

func (c *retirementAttemptCell) assertManifest(got, want json.RawMessage) {
	c.t.Helper()
	c.assertJSON("Job manifest", got, want)
}

func (c *retirementAttemptCell) assertJSON(field string, got, want json.RawMessage) {
	c.t.Helper()
	var actual, expected map[string]any
	if len(got) > 0 {
		requireOK(c.t, json.Unmarshal(got, &actual))
	}
	if len(want) > 0 {
		requireOK(c.t, json.Unmarshal(want, &expected))
	}
	if !reflect.DeepEqual(actual, expected) {
		c.t.Errorf("%s = %s, want %s", field, got, want)
	}
}

func (c *retirementAttemptCell) assertScope(got JobRequest) {
	c.t.Helper()
	want := c.initial.request
	if got.Kind != KindInitializeIndex || got.Name != want.Name || got.RunID != want.RunID || got.Attempt != 1 ||
		got.ChainID != want.ChainID || !got.Test || got.Source != want.Source ||
		!reflect.DeepEqual(got.Engine, want.Engine) {
		c.t.Fatalf("initializer boundary changed sealed identity: got %+v, want %+v", got, want)
	}
}

func (c *retirementAttemptCell) assertReadback(chain Chain) {
	c.t.Helper()
	want := c.initial.request
	if chain.ID != want.ChainID || chain.Source != want.Source || !reflect.DeepEqual(chain.Engine, want.Engine) {
		c.t.Fatalf("readback used %+v, want the sealed storage of %+v", chain, want)
	}
}

func (c *retirementAttemptCell) assertRenamed() {
	c.t.Helper()
	var current string
	requireOK(c.t, c.f.db.QueryRow(c.f.ctx, `select repo from codegraph_sources where test and repository_id = $1`, testRepositoryID).Scan(&current))
	if current != attemptMatrixRenamedRepo {
		c.t.Errorf("current repository path = %q, want %q", current, attemptMatrixRenamedRepo)
	}
}

func (c *retirementAttemptCell) assertInitializationMarked(want bool) {
	c.t.Helper()
	var initialized bool
	requireOK(c.t, c.f.db.QueryRow(c.f.ctx, `select indexes_initialized_at is not null from codegraph_chains where test and chain_id = $1`, c.initial.request.ChainID).Scan(&initialized))
	if initialized != want {
		c.t.Errorf("current storage initialized = %t, want %t", initialized, want)
	}
}

func (c *retirementAttemptCell) expectBound(want *retirementAttemptRecord, terminal bool) {
	want.request.JobUID = want.request.Name + "-uid"
	if want.created == 0 {
		want.created = c.f.now.Unix()
	}
	want.terminal = terminal
}

func (c *retirementAttemptCell) expectRetry(want *retirementAttemptRecord, outcome string, result *Result) {
	want.finished, want.runOutcome = c.f.now.Unix(), outcome
	want.outcome, want.result, want.nextAttempt = outcome, result, c.f.now.Add(time.Minute).Unix()
}

func (c *retirementAttemptCell) expectDone(want *retirementAttemptRecord, result *Result) {
	want.finished, want.runFinished = c.f.now.Unix(), c.f.now.Unix()
	want.outcome, want.runOutcome, want.runState, want.result = "ok", "ok", "done", result
}

func (c *retirementAttemptCell) expectSuperseded(want *retirementAttemptRecord, attemptOutcome string) {
	want.finished, want.runFinished = c.f.now.Unix(), c.f.now.Unix()
	want.outcome, want.runOutcome, want.runState = attemptOutcome, "index storage identity changed", "superseded"
}

func (c *retirementAttemptCell) running() {
	name := c.initial.request.Name
	c.f.ports.jobs[name] = Job{UID: name + "-uid"}
}

func (c *retirementAttemptCell) terminal() {
	name := c.initial.request.Name
	c.f.ports.jobs[name] = Job{UID: name + "-uid", Finished: true}
}

func (c *retirementAttemptCell) expire() {
	c.f.now = c.f.now.Add(uncreatedLimit + time.Second)
}

func (c *retirementAttemptCell) retire() {
	c.t.Helper()
	requireOK(c.t, c.f.admin.RetireEngine(c.f.ctx, engineA, true))
}

func (c *retirementAttemptCell) rename() {
	c.t.Helper()
	source := c.initial.request.Source
	source.Repo = attemptMatrixRenamedRepo
	requireOK(c.t, c.f.admin.AddSource(c.f.ctx, source))
}

func (c *retirementAttemptCell) restart() {
	c.scheduler = New(c.f.db, c.ports, c.f.clock)
}

func (c *retirementAttemptCell) assertError(err, cause error, text string) {
	c.t.Helper()
	if cause == nil && text == "" {
		requireOK(c.t, err)
		return
	}
	if err == nil || (cause != nil && !errors.Is(err, cause)) || (text != "" && !strings.Contains(err.Error(), text)) {
		c.t.Errorf("scheduler error = %v, want cause %v and text %q", err, cause, text)
	}
}

func (c *retirementAttemptCell) assertCalls(posts, adopts, scans, readbacks, rechecks, deletes int) {
	c.t.Helper()
	got := [6]int{len(c.ports.posts), c.ports.adopts, c.ports.scans, c.ports.readbacks, c.ports.rechecks, c.ports.deletes}
	want := [6]int{posts, adopts, scans, readbacks, rechecks, deletes}
	if got != want {
		c.t.Errorf("initializer calls (POST, manager GET, receipt scan, strict readback, mismatch recheck, DELETE) = %v, want %v", got, want)
	}
}

func (c *retirementAttemptCell) assertRetirements(count int, path string) {
	c.t.Helper()
	jobs := jobsOf(c.f.ports, KindRetire, engineA)
	if len(jobs) != count {
		c.t.Fatalf("retirement POST count = %d, want %d (%+v)", len(jobs), count, jobs)
	}
	for _, job := range jobs {
		if job.Source.Repo != path || job.Source.RepositoryID != testRepositoryID || !job.Test ||
			job.ChainID != c.initial.request.ChainID || job.Engine.Hash != engineA || job.Engine.Release != c.initial.request.Engine.Release ||
			job.JobManifest == nil {
			c.t.Errorf("retirement POST has wrong sealed storage: %+v", job)
		}
	}
}

func (c *retirementAttemptCell) assertReplacementInitializer(want int) {
	c.t.Helper()
	jobs := jobsOf(c.f.ports, KindInitializeIndex, engineA)
	if len(jobs) != want {
		c.t.Fatalf("renamed-storage initializer POST count = %d, want %d (%+v)", len(jobs), want, jobs)
	}
	for _, job := range jobs {
		original := c.initial.request
		if job.Name == original.Name || job.RunID == original.RunID || job.Attempt != 1 ||
			job.Source.Repo != attemptMatrixRenamedRepo || job.Source.RepositoryID != testRepositoryID ||
			!job.Test || job.ChainID != original.ChainID || job.Engine.Hash != original.Engine.Hash {
			c.t.Errorf("replacement initializer POST has wrong storage: %+v", job)
		}
		c.assertManifest(job.JobManifest, attemptMatrixManifest(job.Name, "builder:v2"))
	}
}

type retirementAttemptPorts struct {
	*fakePorts
	cell                                                                 *retirementAttemptCell
	target                                                               JobRequest
	posts                                                                []JobRequest
	createCalls                                                          int
	adopts, scans, readbacks, rechecks, deletes                          int
	managerErr, receiptErr, inventoryErr                                 error
	mismatch, restored, conflict, lost, stopBeforePermit, createTerminal bool
	receipt                                                              *Result
	needsTerminalForScan, needsTerminalForReadback                       bool
	missingCentral                                                       bool
	onTerminalObservation                                                func()
}

func (p *retirementAttemptPorts) CreateJob(ctx context.Context, request JobRequest, permit func() error) (Job, error) {
	if request.Kind != KindInitializeIndex {
		return p.fakePorts.CreateJob(ctx, request, permit)
	}
	if request.Name != p.target.Name && request.Source.Repo == attemptMatrixRenamedRepo {
		return p.fakePorts.CreateJob(ctx, request, permit)
	}
	p.createCalls++
	p.cell.assertScope(request)
	if p.stopBeforePermit {
		return Job{}, errStop
	}
	if err := permit(); err != nil {
		return Job{}, err
	}
	p.posts = append(p.posts, request)
	persisted := p.cell.read(request.Name)
	image := "builder:v1"
	if len(p.target.JobManifest) == 0 {
		image = p.builderImage
	}
	p.cell.assertManifest(request.JobManifest, attemptMatrixManifest(p.target.Name, image))
	p.cell.assertManifest(persisted.request.JobManifest, request.JobManifest)
	if persisted.intent != p.cell.f.now.Unix() || persisted.created != 0 || persisted.request.JobUID != "" || persisted.terminal {
		p.cell.t.Fatalf("POST crossed the permit without a committed seal and intent on the unadmitted attempt: %+v", persisted)
	}
	job := Job{UID: p.target.Name + "-uid", Finished: p.createTerminal}
	p.jobs[request.Name] = job
	if p.lost {
		return Job{}, attemptMatrixLostReturn
	}
	if p.conflict {
		return p.AdoptJob(ctx, request, permit)
	}
	return job, nil
}

func (p *retirementAttemptPorts) AdoptJob(ctx context.Context, request JobRequest, owns func() error) (Job, error) {
	if request.Name != p.target.Name {
		return p.fakePorts.AdoptJob(ctx, request, owns)
	}
	p.cell.assertScope(request)
	p.adopts++
	job, found := p.jobs[request.Name]
	if p.managerErr != nil {
		return Job{}, p.managerErr
	}
	if !found {
		return Job{}, ErrJobMissing
	}
	if p.mismatch {
		return Job{}, attemptMatrixSpecMismatch(job.UID)
	}
	if job.Finished && p.onTerminalObservation != nil {
		p.onTerminalObservation()
	}
	return job, nil
}

func (p *retirementAttemptPorts) DeleteMismatchedJob(_ context.Context, request JobRequest, owns func() error) (MismatchRecheck, error) {
	p.cell.assertScope(request)
	p.rechecks++
	job, found := p.jobs[request.Name]
	wantUID := p.target.Name + "-uid"
	if !found || job.UID != wantUID || request.JobUID != wantUID ||
		!reflect.DeepEqual(request.JobMismatch, attemptMatrixSpecMismatch(wantUID)) {
		p.cell.t.Fatalf("mismatch recheck has no exact Job and persisted audit: job=%+v request=%+v", job, request)
	}
	if p.restored {
		return MismatchRecheck{Restored: &job}, nil
	}
	if err := owns(); err != nil {
		return MismatchRecheck{}, err
	}
	p.deletes++
	delete(p.jobs, request.Name)
	return MismatchRecheck{Deleted: true}, nil
}

func (p *retirementAttemptPorts) RunResult(ctx context.Context, request JobRequest) (*Result, error) {
	if request.Name != p.target.Name {
		return p.fakePorts.RunResult(ctx, request)
	}
	p.cell.assertScope(request)
	p.scans++
	if p.needsTerminalForScan {
		persisted := p.cell.read(request.Name)
		if !persisted.terminal || persisted.request.JobUID != p.target.Name+"-uid" {
			p.cell.t.Fatalf("receipt read preceded the exact terminal stamp: %+v", persisted)
		}
	}
	return emptyInitializerReceipt(p.receipt), p.receiptErr
}

func (p *retirementAttemptPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	if chain.ID == p.target.ChainID && chain.Source.Repo == attemptMatrixRenamedRepo {
		return [2]BucketState{
			{Readable: true, Empty: true},
			{Readable: true, IndexMissing: true},
		}, nil
	}
	if chain.ID != p.target.ChainID || chain.Source.Repo != p.target.Source.Repo {
		return p.fakePorts.ReadState(ctx, chain)
	}
	p.cell.assertReadback(chain)
	p.readbacks++
	if p.needsTerminalForReadback {
		persisted := p.cell.read(p.target.Name)
		if !persisted.terminal || persisted.result == nil || persisted.request.JobUID != p.target.Name+"-uid" {
			p.cell.t.Fatalf("strict readback preceded the exact terminal stamp or saved result: %+v", persisted)
		}
	}
	west := BucketState{Readable: true, Empty: true, Index: &IndexObservation{Bucket: "fixture-us-west1"}}
	central := BucketState{Readable: p.inventoryErr == nil, Empty: true, IndexMissing: p.missingCentral}
	if central.Readable && !central.IndexMissing {
		central.Index = &IndexObservation{Bucket: "fixture-us-central1"}
	}
	return [2]BucketState{west, central}, p.inventoryErr
}

func (c *retirementAttemptCell) reconcileOpen(event string) {
	want := c.initial
	p := c.ports
	p.builderImage = "builder:v2"
	var posts, adopts, scans, readbacks, rechecks, deletes int
	var cause error
	var errorText string
	var owner func(context.Context) error
	var initialized bool
	const unconfirmed = "has no confirmed terminal evidence"
	const missingIndex = "awaiting initializer index readback"
	saved := c.state == attemptMatrixTerminalPending
	durable := c.state == attemptMatrixTerminal || saved
	unbound := c.state == attemptMatrixFresh || c.state == attemptMatrixInherited || c.state == attemptMatrixIntent
	mismatch := c.state == attemptMatrixMismatch
	legacy := c.state == attemptMatrixLegacyPending
	p.needsTerminalForScan = durable
	p.needsTerminalForReadback = saved

	switch event {
	case "create", "create-retry":
		switch {
		case unbound:
			if event == "create-retry" && c.state == attemptMatrixFresh {
				c.assertError(c.scheduler.TickOwned(c.f.ctx, func(context.Context) error { return errStop }), errStop, "")
				c.assertRecord(want)
				c.assertCalls(0, 1, 0, 0, 0, 0)
				c.restart()
				adopts++
			}
			adopts++
			p.conflict = event == "create-retry" && c.state != attemptMatrixFresh
			if p.conflict {
				adopts++
			}
			posts = 1
			want.intent = c.f.now.Unix()
			if c.state == attemptMatrixFresh {
				want.request.JobManifest = attemptMatrixManifest(want.request.Name, "builder:v2")
				want.request.JobNormalizationVersion = 1
			}
			c.expectBound(&want, false)
		case c.state == attemptMatrixAdmitted && event == "create":
			c.assertSubmissionGuard()
			return
		case mismatch:
			c.running()
			adopts = 1
			if event == "create-retry" {
				p.mismatch, p.restored = true, true
				rechecks = 1
			}
		case saved:
			p.missingCentral = true
			readbacks, errorText = 1, missingIndex
		case durable:
			scans = 1
			c.expectRetry(&want, "no result", nil)
		default:
			c.running()
			adopts = 1
		}
	case "return-lost":
		switch {
		case c.state == attemptMatrixInherited || c.state == attemptMatrixIntent:
			p.lost = true
			posts, adopts, cause = 1, 1, attemptMatrixLostReturn
			want.intent = c.f.now.Unix()
		case c.state == attemptMatrixFresh:
			// The seal guard must reject an apparent Job before its UID can bind.
			c.running()
			adopts, errorText = 1, unconfirmed
		case saved:
			p.managerErr, p.inventoryErr = attemptMatrixLostReturn, attemptMatrixScanFailed
			readbacks, cause = 1, attemptMatrixScanFailed
		case durable:
			p.managerErr, p.receiptErr = attemptMatrixLostReturn, attemptMatrixScanFailed
			scans, cause = 1, attemptMatrixScanFailed
		default:
			c.assertSubmissionGuard()
			return
		}
	case "verified-running", "verified-terminal":
		c.running()
		if event == "verified-terminal" {
			c.terminal()
		}
		switch {
		case saved:
			p.missingCentral = true
			readbacks, errorText = 1, missingIndex
		case durable:
			p.receiptErr = attemptMatrixScanFailed
			scans, cause = 1, attemptMatrixScanFailed
		case c.state == attemptMatrixFresh:
			adopts, errorText = 1, unconfirmed
		case event == "verified-running":
			adopts = 1
			c.expectBound(&want, false)
		case legacy:
			p.missingCentral = true
			p.needsTerminalForReadback = true
			adopts, readbacks, errorText = 1, 1, missingIndex
			c.expectBound(&want, true)
		default:
			p.receiptErr, p.needsTerminalForScan = attemptMatrixScanFailed, true
			adopts, scans, cause = 1, 1, attemptMatrixScanFailed
			c.expectBound(&want, true)
		}
	case "manager-missing":
		c.expire()
		switch {
		case saved:
			p.missingCentral = true
			readbacks, errorText = 1, missingIndex
		case durable:
			scans = 1
			c.expectRetry(&want, "no result", nil)
		case c.state == attemptMatrixFresh:
			adopts = 1
			c.expectRetry(&want, "no result", nil)
		case mismatch:
			adopts = 1
			c.expectRetry(&want, "job-spec-mismatch", &Result{Reason: want.request.JobMismatch.Error()})
		default:
			adopts, scans, errorText = 1, 1, unconfirmed
		}
	case "manager-unavailable-or-uid-refused":
		switch {
		case saved:
			p.managerErr, p.missingCentral = ErrJobRefused, true
			readbacks, errorText = 1, missingIndex
		case durable:
			p.managerErr, p.receiptErr = ErrJobRefused, attemptMatrixScanFailed
			scans, cause = 1, attemptMatrixScanFailed
		case unbound || mismatch:
			p.managerErr = ErrJobRefused
			adopts, cause = 1, ErrJobRefused
		default:
			p.jobs[want.request.Name] = Job{UID: "replacement-uid", Finished: true}
			adopts, cause = 1, ErrJobRefused
		}
	case "complete-strict-receipts", "provisional-receipts", "receipt-scan-error", "weaker-reread":
		switch event {
		case "complete-strict-receipts":
			p.receipt = attemptMatrixStrictReceipt()
		case "provisional-receipts":
			p.receipt = attemptMatrixPendingReceipt()
			central := p.receipt.Buckets["us-central1"]
			central.InitializerReportedOK = true
			p.receipt.Buckets["us-central1"] = central
			p.missingCentral = true
		case "receipt-scan-error":
			p.receiptErr, p.inventoryErr = attemptMatrixScanFailed, attemptMatrixScanFailed
		case "weaker-reread":
			p.missingCentral = true
		}
		c.expire()
		switch {
		case c.state == attemptMatrixFresh:
			// A purported terminal observation for an unsealed attempt cannot reach RunResult.
			c.terminal()
			adopts, errorText = 1, unconfirmed
		case mismatch:
			// A verified, still-running Job on the mismatch recheck prevents any scan.
			c.running()
			adopts = 1
		case saved:
			readbacks = 1
			switch event {
			case "complete-strict-receipts":
				c.expectDone(&want, attemptMatrixStrictReceipt())
				initialized = true
			case "receipt-scan-error":
				cause = attemptMatrixScanFailed
			default:
				errorText = missingIndex
			}
		default:
			scans = 1
			if !durable {
				adopts = 1
			}
			switch event {
			case "complete-strict-receipts":
				readbacks = 1
				want.terminal = true
				c.expectDone(&want, attemptMatrixStrictReceipt())
				initialized = true
			case "provisional-receipts":
				if durable {
					want.outcome, want.result = "initializer-readback", attemptMatrixPendingReceipt()
					p.needsTerminalForReadback = true
					readbacks, errorText = 1, missingIndex
				} else {
					errorText = unconfirmed
				}
			case "receipt-scan-error":
				cause = attemptMatrixScanFailed
			case "weaker-reread":
				if durable {
					c.expectRetry(&want, "no result", nil)
				} else {
					errorText = unconfirmed
				}
			}
		}
	case "mismatch-deleted-while-active", "mismatch-deleted-while-retired":
		retired := event == "mismatch-deleted-while-retired"
		if retired {
			c.retire()
		}
		c.running()
		switch {
		case c.state == attemptMatrixFresh:
			adopts, errorText = 1, unconfirmed
		case saved:
			p.mismatch, p.missingCentral = true, true
			readbacks, errorText = 1, missingIndex
		case durable:
			p.mismatch, p.receiptErr = true, attemptMatrixScanFailed
			scans, cause = 1, attemptMatrixScanFailed
		default:
			p.mismatch = true
			adopts, rechecks, deletes = 1, 1, 1
			if !mismatch {
				adopts++
				want.request.JobMismatch = attemptMatrixSpecMismatch(want.request.Name + "-uid")
				want.request.JobUID = want.request.Name + "-uid"
				errorText = "job-spec-mismatch"
			}
			if retired {
				errorText = unconfirmed
			} else if legacy {
				c.expectRetry(&want, "job-spec-mismatch", want.result)
				want.outcome = "initializer-readback"
			} else {
				c.expectRetry(&want, "job-spec-mismatch", &Result{Reason: want.request.JobMismatch.Error()})
			}
		}
	case "stop":
		switch {
		case c.state == attemptMatrixFresh:
			owner = func(context.Context) error { return errStop }
			adopts, cause = 1, errStop
		case unbound:
			p.stopBeforePermit = true
			adopts, cause = 1, errStop
		case saved:
			p.inventoryErr = errStop
			readbacks, cause = 1, errStop
		case durable:
			p.receiptErr = errStop
			scans, cause = 1, errStop
		default:
			c.running()
			owner = func(context.Context) error { return errStop }
			adopts, cause = 1, errStop
		}
	case "restart":
		c.restart()
		switch {
		case c.state == attemptMatrixFresh:
			owner = func(context.Context) error { return errStop }
			adopts, cause = 1, errStop
		case unbound:
			c.expire()
			adopts, scans, errorText = 1, 1, unconfirmed
		case saved:
			p.missingCentral = true
			readbacks, errorText = 1, missingIndex
		case durable:
			scans = 1
			c.expectRetry(&want, "no result", nil)
		default:
			c.running()
			adopts = 1
		}
	case "source-path-change":
		c.rename()
		c.assertInitializationMarked(false)
		switch {
		case c.state == attemptMatrixFresh:
			adopts = 1
			c.expectSuperseded(&want, "disabled")
		case c.state == attemptMatrixInherited:
			adopts, errorText = 1, unconfirmed
		case c.state == attemptMatrixIntent:
			adopts = 1
		case saved:
			p.missingCentral = true
			readbacks = 1
			c.expectSuperseded(&want, "initializer-readback")
		case durable:
			p.receipt = attemptMatrixStrictReceipt()
			scans = 1
			c.expectSuperseded(&want, "ok")
			want.result = attemptMatrixStrictReceipt()
		default:
			c.running()
			adopts = 1
		}
	default:
		c.t.Fatalf("unhandled initializer event %q", event)
	}
	err := c.scheduler.TickOwned(c.f.ctx, owner)
	c.assertError(err, cause, errorText)
	c.assertRecord(want)
	c.assertCalls(posts, adopts, scans, readbacks, rechecks, deletes)
	c.assertRetirements(0, "")
	if event == "source-path-change" {
		c.assertRenamed()
		replacements := 0
		if c.state == attemptMatrixFresh || durable {
			replacements = 1
		}
		c.assertReplacementInitializer(replacements)
	}
	c.assertInitializationMarked(initialized)
	if p.lost {
		if job, exists := p.jobs[want.request.Name]; !exists || job.UID != want.request.Name+"-uid" {
			c.t.Errorf("lost return did not leave the submitted Job discoverable: %+v", job)
		}
	}
}

func (c *retirementAttemptCell) assertSubmissionGuard() {
	c.t.Helper()
	attempts, err := c.scheduler.openAttempts(c.f.ctx)
	requireOK(c.t, err)
	if len(attempts) != 1 || attempts[0].request.Name != c.initial.request.Name {
		c.t.Fatalf("submission guard did not have the exact admitted or mismatched attempt as input: %+v", attempts)
	}
	requireOK(c.t, c.scheduler.submit(c.f.ctx, attempts[0], c.f.now, func() error { return nil }))
	if c.ports.createCalls != 0 {
		c.t.Errorf("a previously admitted initializer reached the POST adapter %d times", c.ports.createCalls)
	}
	c.assertCalls(0, 0, 0, 0, 0, 0)
	c.assertRecord(c.initial)
	c.assertRetirements(0, "")
}

func (c *retirementAttemptCell) reconcileHistory(event string) {
	want := c.initial
	p := c.ports
	switch event {
	case "create", "create-retry", "return-lost", "mismatch-deleted-while-active":
		c.assertClosedDispatchGuard(event)
		if event == "mismatch-deleted-while-active" {
			return
		}
	}
	c.retire()
	c.running()
	var cause error
	var errorText string
	var owner func(context.Context) error
	path := testRepo
	mismatch := c.state == attemptMatrixClosedUnproved
	switch event {
	case "create", "create-retry":
	case "return-lost":
		p.managerErr = attemptMatrixLostReturn
	case "verified-running":
	case "verified-terminal":
		c.terminal()
	case "manager-missing":
		delete(p.jobs, want.request.Name)
	case "manager-unavailable-or-uid-refused":
		p.managerErr = ErrJobRefused
	case "complete-strict-receipts":
		p.receipt = attemptMatrixStrictReceipt()
	case "provisional-receipts":
		p.receipt = attemptMatrixPendingReceipt()
	case "receipt-scan-error":
		p.receiptErr = attemptMatrixScanFailed
	case "weaker-reread":
		p.missingCentral = true
	case "mismatch-deleted-while-retired":
		p.mismatch = true
	case "stop":
		c.terminal()
		owner = func(context.Context) error { return errStop }
	case "restart":
		c.restart()
	case "source-path-change":
		c.rename()
		path = attemptMatrixRenamedRepo
	default:
		c.t.Fatalf("unhandled historical initializer event %q", event)
	}
	retirements, adopts := 1, 0
	if mismatch {
		want.runState, want.runOutcome, want.runFinished = "superseded", "source or engine disabled", c.f.now.Unix()
		retirements, adopts = 0, 1
		errorText = "has no confirmed terminal evidence"
		switch event {
		case "verified-terminal":
			want.terminal = true
			retirements, errorText = 1, ""
		case "return-lost":
			cause, errorText = attemptMatrixLostReturn, "recheck closed"
		case "manager-missing":
			cause, errorText = ErrJobMissing, "recheck closed"
		case "manager-unavailable-or-uid-refused":
			cause, errorText = ErrJobRefused, "recheck closed"
		case "mismatch-deleted-while-retired":
			errorText = "recheck closed"
		case "stop":
			cause, errorText = errStop, ""
		}
	}
	if event == "stop" {
		retirements, cause = 0, errStop
	}
	err := c.scheduler.TickOwned(c.f.ctx, owner)
	c.assertError(err, cause, errorText)
	c.assertRecord(want)
	c.assertCalls(0, adopts, 0, 0, 0, 0)
	c.assertRetirements(retirements, path)
	if event == "source-path-change" {
		c.assertRenamed()
	}
}

func (c *retirementAttemptCell) assertClosedDispatchGuard(event string) {
	c.t.Helper()
	p := c.ports
	if event == "mismatch-deleted-while-active" {
		c.running()
		p.mismatch = true
		requireOK(c.t, c.scheduler.Tick(c.f.ctx))
	} else {
		// A stale submission invocation still goes through submissionPending.
		request := c.initial.request
		requireOK(c.t, c.scheduler.submit(c.f.ctx, attemptRow{request: request, runID: request.RunID}, c.f.now, func() error { return nil }))
	}
	if p.createCalls != 0 {
		c.t.Errorf("closed initializer reached the POST adapter %d times", p.createCalls)
	}
	c.assertRecord(c.initial)
	c.assertCalls(0, 0, 0, 0, 0, 0)
	c.assertRetirements(0, "")
}

func (c *retirementAttemptCell) observeBeforeStamp(event string) {
	want := c.initial
	p := c.ports
	p.needsTerminalForScan = true
	db := &retirementAttemptStampDB{DB: c.f.db, cell: c}
	c.scheduler = New(db, p, c.f.clock)
	var posts, readbacks int
	adopts, scans := 1, 1
	var wantInitialized bool
	var cause error = attemptMatrixScanFailed
	var errorText string
	p.receiptErr = attemptMatrixScanFailed
	c.expectBound(&want, true)
	switch event {
	case "create", "create-retry":
		p.createTerminal = true
		p.conflict = event == "create-retry"
		if p.conflict {
			adopts++
		}
		posts = 1
		want.intent = c.f.now.Unix()
	default:
		c.terminal()
	}
	switch event {
	case "create", "create-retry":
	case "return-lost":
		db.rollBack = true
		want, cause, scans = c.initial, attemptMatrixStampRollback, 0
	case "verified-running":
		db.beforeWrite = c.running
	case "verified-terminal":
		db.beforeWrite = c.terminal
	case "manager-missing":
		db.beforeWrite = func() { delete(p.jobs, p.target.Name) }
	case "manager-unavailable-or-uid-refused":
		db.beforeWrite = func() { p.managerErr = ErrJobRefused }
	case "complete-strict-receipts":
		p.receipt, p.receiptErr = attemptMatrixStrictReceipt(), nil
		readbacks = 1
		c.expectDone(&want, attemptMatrixStrictReceipt())
		wantInitialized, cause = true, nil
	case "provisional-receipts":
		p.receipt, p.receiptErr = attemptMatrixPendingReceipt(), nil
		central := p.receipt.Buckets["us-central1"]
		central.InitializerReportedOK = true
		p.receipt.Buckets["us-central1"] = central
		p.missingCentral, p.needsTerminalForReadback = true, true
		want.outcome, want.result = "initializer-readback", attemptMatrixPendingReceipt()
		readbacks, cause, errorText = 1, nil, "awaiting initializer index readback"
	case "receipt-scan-error":
	case "weaker-reread":
		p.receiptErr = nil
		c.expectRetry(&want, "no result", nil)
		cause = nil
	case "mismatch-deleted-while-active", "mismatch-deleted-while-retired":
		if event == "mismatch-deleted-while-retired" {
			c.retire()
		}
		db.beforeWrite = func() {
			p.mismatch = true
			delete(p.jobs, p.target.Name)
		}
	case "stop", "restart":
		db.loseAck = true
		cause, scans = attemptMatrixStampLostAck, 0
	case "source-path-change":
		p.onTerminalObservation = func() { db.beforeBegin = c.rename }
	default:
		c.t.Fatalf("unhandled observed initializer event %q", event)
	}

	err := c.scheduler.Tick(c.f.ctx)
	c.assertError(err, cause, errorText)
	if db.writes != 1 {
		c.t.Errorf("transactions writing the original Job UID and terminal marker = %d, want 1", db.writes)
	}
	c.assertRecord(want)
	c.assertCalls(posts, adopts, scans, readbacks, 0, 0)
	c.assertRetirements(0, "")
	if event == "source-path-change" {
		c.assertRenamed()
	} else {
		c.assertInitializationMarked(wantInitialized)
	}
	if event == "restart" {
		c.restart()
		delete(p.jobs, p.target.Name)
		p.receiptErr = nil
		c.expectRetry(&want, "no result", nil)
		requireOK(c.t, c.scheduler.Tick(c.f.ctx))
		c.assertRecord(want)
		c.assertCalls(0, 1, 1, 0, 0, 0)
		c.assertRetirements(0, "")
	}
}

type retirementAttemptStampDB struct {
	DB
	cell                     *retirementAttemptCell
	beforeBegin, beforeWrite func()
	writes                   int
	rollBack, loseAck        bool
}

func (d *retirementAttemptStampDB) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if d.beforeBegin != nil {
		before := d.beforeBegin
		d.beforeBegin = nil
		before()
	}
	tx, err := d.DB.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &retirementAttemptStampTx{Tx: tx, db: d}, nil
}

type retirementAttemptStampTx struct {
	pgx.Tx
	db         *retirementAttemptStampDB
	wroteStamp bool
}

func (tx *retirementAttemptStampTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	d := tx.db
	request := d.cell.initial.request
	if !strings.Contains(sql, "InitializerTerminalVerified") || len(args) != 9 || args[0] != request.Name {
		return tx.Tx.Exec(ctx, sql, args...)
	}
	if args[2] != request.Name+"-uid" || args[4] != false || args[5] != true ||
		args[6] != request.RunID || args[7] != true || args[8] != KindInitializeIndex {
		d.cell.t.Fatalf("wrong terminal stamp identity: %v", args)
	}
	seal, ok := args[3].(json.RawMessage)
	if !ok {
		d.cell.t.Fatalf("terminal stamp did not carry a sealed manifest: %T", args[3])
	}
	d.cell.assertManifest(seal, request.JobManifest)
	before := d.cell.read(request.Name)
	if before.terminal || before.request.JobUID != "" || before.created != 0 || before.finished != 0 || d.cell.ports.scans != 0 {
		d.cell.t.Fatalf("expected an observed terminal Job before its first database stamp and receipt scan: %+v", before)
	}
	if d.beforeWrite != nil {
		d.beforeWrite()
	}
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err != nil {
		return tag, err
	}
	if tag.RowsAffected() != 1 {
		d.cell.t.Fatalf("expected one exact initializer stamp, updated %d", tag.RowsAffected())
	}
	tx.wroteStamp = true
	d.writes++
	if d.rollBack {
		return tag, attemptMatrixStampRollback
	}
	return tag, nil
}

func (tx *retirementAttemptStampTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	if tx.wroteStamp && tx.db.loseAck {
		return attemptMatrixStampLostAck
	}
	return nil
}
