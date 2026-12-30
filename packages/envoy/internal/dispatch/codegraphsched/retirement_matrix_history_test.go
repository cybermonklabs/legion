package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	retirementHistoryUID            = "historical-original-uid"
	retirementHistoryReplacementUID = "historical-replacement-uid"
	retirementHistoryOtherPath      = "github.com/example/retirement-other-address"
	retirementHistoryPermitError    = "a closed writer lacks terminal evidence"
)

type retirementHistoryRow struct {
	name, state     string
	bound, verified bool
}

type retirementHistoryPorts struct {
	*fakePorts
	adoptions, receipts, posts []JobRequest
}

func (p *retirementHistoryPorts) AdoptJob(ctx context.Context, request JobRequest, owns func() error) (Job, error) {
	if request.Kind == KindRetire {
		p.adoptions = append(p.adoptions, request)
	}
	return p.fakePorts.AdoptJob(ctx, request, owns)
}

func (p *retirementHistoryPorts) RunResult(ctx context.Context, request JobRequest) (*Result, error) {
	if request.Kind == KindRetire {
		p.receipts = append(p.receipts, request)
	}
	return p.fakePorts.RunResult(ctx, request)
}

type retirementHistoryRecord struct {
	attempt, run string
	terminal     bool
}

type retirementHistoryFixture struct {
	*fixture
	row      retirementHistoryRow
	original attemptRow
	ports    *retirementHistoryPorts
	before   retirementHistoryRecord
}

func retirementHistoryOwns() error { return nil }

func TestRetirementLifecycleHistory(t *testing.T) {
	rows := []retirementHistoryRow{
		{name: "closed-while-run-remains-open-for-retry-with-uid", state: "open", bound: true},
		{name: "closed-while-run-remains-open-for-retry-without-uid", state: "open"},
		{name: "closed-and-run-superseded-with-uid", state: "superseded", bound: true},
		{name: "closed-and-run-superseded-without-uid", state: "superseded"},
		{name: "closed-and-run-failed-or-otherwise-ended-with-uid", state: "failed", bound: true},
		{name: "closed-and-run-failed-or-otherwise-ended-without-uid", state: "failed"},
		{name: "closed-with-verified-terminal-proof", state: "superseded", bound: true, verified: true},
	}
	events := []struct {
		name  string
		drive func(*retirementHistoryFixture)
	}{
		{"enqueue-same-address", (*retirementHistoryFixture).enqueueSame},
		{"retry-same-address", (*retirementHistoryFixture).retrySame},
		{"enqueue-different-address", (*retirementHistoryFixture).enqueueDifferent},
		{"manager-confirms-original-uid-terminal", (*retirementHistoryFixture).originalTerminal},
		{"manager-missing-or-refused", (*retirementHistoryFixture).missingOrRefused},
		{"foreign-uid-or-no-recorded-uid", (*retirementHistoryFixture).foreignUID},
		{"return-to-original-address", (*retirementHistoryFixture).returnToOriginal},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, event := range events {
				t.Run(event.name, func(t *testing.T) {
					h := newRetirementHistoryFixture(t, row)
					event.drive(h)
					if len(h.ports.receipts) != 0 {
						t.Fatalf("history reconciliation or new running work read receipts: %+v", h.ports.receipts)
					}
					var retired, marked, collected bool
					requireOK(t, h.db.QueryRow(h.ctx, `select retired_at is not null, retirement_run_id is not null, gc_stopped
						from codegraph_chains where test and chain_id = $1`, h.original.request.ChainID).Scan(&retired, &marked, &collected))
					if retired || marked || collected {
						t.Fatalf("writer evidence or a running Job was credited as retirement or collection: retired=%t marked=%t collected=%t", retired, marked, collected)
					}
				})
			}
		})
	}
}

func newRetirementHistoryFixture(t *testing.T, row retirementHistoryRow) *retirementHistoryFixture {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
	ports := &retirementHistoryPorts{fakePorts: f.ports}
	beforePost := f.ports.beforeCreate
	f.ports.beforeCreate = func(request JobRequest) {
		beforePost(request)
		if request.Kind == KindRetire {
			ports.posts = append(ports.posts, request)
		}
	}
	f.current = New(f.db, ports, f.clock)
	h := &retirementHistoryFixture{fixture: f, row: row, ports: ports}
	chain := h.currentChain()
	requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		run, err := insertRun(f.ctx, tx, chain.request(KindRetire), "retire:"+chain.ID, f.now)
		if err != nil {
			return err
		}
		h.original, err = insertAttempt(f.ctx, tx, run, 1, "", f.now)
		return err
	}))
	sealed, err := f.scheduler().sealJobManifest(f.ctx, &h.original, retirementHistoryOwns)
	requireOK(t, err)
	if !sealed {
		t.Fatal("fixture did not seal the inherited attempt")
	}
	request := h.original.request
	hasIntent := row.bound || row.state == "failed"
	if hasIntent {
		requireOK(t, f.scheduler().permitWriter(f.ctx, request, retirementHistoryOwns, nil)())
	}
	if row.bound {
		marked, err := f.scheduler().recordJobObservation(f.ctx, request, Job{UID: retirementHistoryUID}, f.now, false, retirementHistoryOwns)
		requireOK(t, err)
		if !marked {
			t.Fatal("fixture did not persist the original Job UID")
		}
	}
	closedAt := f.now.Add(time.Minute)
	attemptOutcome, runOutcome := "no result", "no result"
	var result *Result
	var runFinished *time.Time
	switch row.state {
	case "superseded":
		runFinished, runOutcome = &closedAt, "index storage identity changed"
	case "failed":
		runFinished, attemptOutcome, runOutcome = &closedAt, "refused", "refused"
		result = &Result{Reason: fmt.Errorf("%w: manager refused the original Job", ErrJobRefused).Error()}
	}
	requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		if _, err := tx.Exec(f.ctx, `update codegraph_attempts set finished_at = $2, outcome = $3, result = $4
			where job_name = $1`, request.Name, closedAt, attemptOutcome, result); err != nil {
			return err
		}
		_, err := tx.Exec(f.ctx, `update codegraph_runs set state = $2, outcome = $3, finished_at = $4,
			next_attempt_at = $5 where run_id = $1`, request.RunID, row.state, runOutcome, runFinished, closedAt.Add(time.Minute))
		return err
	}))
	f.now = closedAt.Add(time.Minute)
	var state, savedRunOutcome, savedAttemptOutcome, reason string
	var finished, ended, created, intent bool
	requireOK(t, f.db.QueryRow(f.ctx, `select r.state, r.outcome, a.outcome, coalesce(a.result->>'reason', ''),
		a.finished_at is not null, r.finished_at is not null, a.job_created_at is not null, a.job_create_started_at is not null
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1`, request.Name).
		Scan(&state, &savedRunOutcome, &savedAttemptOutcome, &reason, &finished, &ended, &created, &intent))
	wantReason := ""
	if result != nil {
		wantReason = result.Reason
	}
	if state != row.state || savedRunOutcome != runOutcome || savedAttemptOutcome != attemptOutcome || reason != wantReason ||
		!finished || ended != (runFinished != nil) || created != row.bound || intent != hasIntent {
		t.Fatalf("wrong inherited closure: run=%s/%s attempt=%s reason=%q closed=%t ended=%t created=%t intent=%t",
			state, savedRunOutcome, savedAttemptOutcome, reason, finished, ended, created, intent)
	}
	stored := f.storedRequest(request.Name)
	if len(stored.JobManifest) == 0 || stored.Source.Repo != testRepo || stored.Source.RepositoryID != testRepositoryID ||
		(row.bound && stored.JobUID != retirementHistoryUID) || (!row.bound && stored.JobUID != "") {
		t.Fatalf("wrong inherited storage or issuance evidence: %+v", stored)
	}
	h.original.request = stored
	if row.verified {
		f.ports.jobs[request.Name] = Job{UID: retirementHistoryUID, Finished: true}
		requireOK(t, f.scheduler().confirmClosedMaintenance(f.ctx, chain.Chain, retirementHistoryOwns))
		delete(f.ports.jobs, request.Name)
		ports.adoptions = nil
	}
	h.before = h.readRecord()
	if h.before.terminal != row.verified {
		t.Fatalf("starting retirement terminal mark = %t, want %t", h.before.terminal, row.verified)
	}
	return h
}

func (h *retirementHistoryFixture) currentChain() chainState {
	h.t.Helper()
	chain, err := readChain(h.db.QueryRow(h.ctx, selectChains+` where c.test and c.repository_id = $1 and c.engine_hash = $2`, testRepositoryID, engineA))
	requireOK(h.t, err)
	return chain
}

func (h *retirementHistoryFixture) readRecord() retirementHistoryRecord {
	h.t.Helper()
	var row retirementHistoryRecord
	requireOK(h.t, h.db.QueryRow(h.ctx, `select (to_jsonb(a) #- '{request,RetirementTerminalVerified}')::text,
		to_jsonb(r)::text, coalesce(a.request->>'RetirementTerminalVerified' = 'true', false)
		from codegraph_attempts a join codegraph_runs r using (run_id) where a.job_name = $1`, h.original.request.Name).
		Scan(&row.attempt, &row.run, &row.terminal))
	return row
}

func (h *retirementHistoryFixture) requireHistory(terminal, sameRun bool) {
	h.t.Helper()
	after := h.readRecord()
	if after.attempt != h.before.attempt || after.terminal != terminal || (sameRun && after.run != h.before.run) {
		h.t.Fatalf("historical evidence changed: terminal=%t want %t\nattempt before=%s\nattempt after=%s\nrun before=%s\nrun after=%s",
			after.terminal, terminal, h.before.attempt, after.attempt, h.before.run, after.run)
	}
}

func (h *retirementHistoryFixture) requireCounts(wantRuns, wantAttempts, wantPosts int) {
	h.t.Helper()
	var runs, attempts int
	requireOK(h.t, h.db.QueryRow(h.ctx, `select count(distinct r.run_id), count(a.job_name)
		from codegraph_runs r left join codegraph_attempts a using (run_id)
		where r.test and r.chain_id = $1 and r.kind = 'retire'`, h.original.request.ChainID).Scan(&runs, &attempts))
	if runs != wantRuns || attempts != wantAttempts || len(h.ports.posts) != wantPosts {
		h.t.Fatalf("retirement runs/attempts/POSTs = %d/%d/%d, want %d/%d/%d", runs, attempts, len(h.ports.posts), wantRuns, wantAttempts, wantPosts)
	}
}

func (h *retirementHistoryFixture) requirePost(path string, position int, sameRun bool) JobRequest {
	h.t.Helper()
	jobs := jobsOf(h.fixture.ports, KindRetire, engineA)
	if len(jobs) <= position || len(h.ports.posts) <= position {
		h.t.Fatalf("missing retirement POST %d for %s: %+v", position+1, path, jobs)
	}
	job := jobs[position]
	original := h.original.request
	wantAttempt := 1
	if sameRun {
		wantAttempt = 2
	}
	if job.Name == original.Name || job.Name != h.ports.posts[position].Name || job.ChainID != original.ChainID ||
		!job.Test || !job.Source.Test || job.Source.RepositoryID != testRepositoryID || job.Source.Repo != path ||
		(job.RunID == original.RunID) != sameRun || job.Attempt != wantAttempt {
		h.t.Fatalf("wrong admitted Job for %s: %+v", path, job)
	}
	var key, runPath, uid string
	var repositoryID int64
	var intent, created, running bool
	requireOK(h.t, h.db.QueryRow(h.ctx, `select r.work_key, r.request->'Source'->>'repo', (r.request->'Source'->>'repositoryId')::bigint,
		a.request->>'JobUID', a.job_create_started_at is not null, a.job_created_at is not null, a.finished_at is null
		from codegraph_runs r join codegraph_attempts a using (run_id) where r.run_id = $1 and a.job_name = $2`, job.RunID, job.Name).
		Scan(&key, &runPath, &repositoryID, &uid, &intent, &created, &running))
	wantKey := fmt.Sprintf("retire:%s:%d:%s", original.ChainID, testRepositoryID, path)
	if sameRun {
		wantKey = "retire:" + original.ChainID
	}
	if key != wantKey || runPath != path || repositoryID != testRepositoryID || uid != job.Name+"-uid" ||
		!intent || !created || !running || h.runState(job.Name) != "open" {
		h.t.Fatalf("wrong durable admission: key=%q path=%q repository=%d uid=%q intent=%t created=%t running=%t",
			key, runPath, repositoryID, uid, intent, created, running)
	}
	return job
}

func (h *retirementHistoryFixture) requireClosureRefusal(err, cause error) {
	h.t.Helper()
	if err == nil || !strings.Contains(err.Error(), h.original.request.Name) {
		h.t.Fatalf("expected refusal for historical Job %s, got %v", h.original.request.Name, err)
	}
	if !h.row.bound {
		if !strings.Contains(err.Error(), "has no recorded UID or seal") {
			h.t.Fatalf("expected the historical UID guard, got %v", err)
		}
	} else if cause == nil || !errors.Is(err, cause) {
		h.t.Fatalf("expected historical refusal %v, got %v", cause, err)
	}
}

func (h *retirementHistoryFixture) enqueueSame() {
	err := h.scheduler().scheduleMaintenance(h.ctx, h.now, retirementHistoryOwns)
	if !h.row.verified {
		h.requireClosureRefusal(err, ErrJobMissing)
		h.requireCounts(1, 1, 0)
	} else {
		requireOK(h.t, err)
		h.requireCounts(2, 1, 0)
		var key, path string
		var repositoryID int64
		requireOK(h.t, h.db.QueryRow(h.ctx, `select work_key, request->'Source'->>'repo', (request->'Source'->>'repositoryId')::bigint
			from codegraph_runs where test and chain_id = $1 and kind = 'retire' and state = 'open'`, h.original.request.ChainID).
			Scan(&key, &path, &repositoryID))
		if key != fmt.Sprintf("retire:%s:%d:%s", h.original.request.ChainID, testRepositoryID, testRepo) ||
			path != testRepo || repositoryID != testRepositoryID {
			h.t.Fatalf("enqueued wrong retirement storage: key=%q path=%q repository=%d", key, path, repositoryID)
		}
	}
	h.requireHistory(h.row.verified, true)
}

func (h *retirementHistoryFixture) retrySame() {
	if h.row.verified {
		h.retryPreparedWithProof()
		return
	}
	run := runRow{id: h.original.runID, request: h.currentChain().request(KindRetire)}
	wantRuns, number := 1, 2
	if h.row.state != "open" {
		wantRuns, number = 2, 1
		requireOK(h.t, writeTenant(h.ctx, h.db, true, func(tx pgx.Tx) error {
			var err error
			run, err = insertRun(h.ctx, tx, run.request, "retire:"+run.request.ChainID, h.now)
			return err
		}))
	}
	attempts, err := h.queuedRetirementAttempts()
	if err == nil || !strings.Contains(err.Error(), retirementHistoryPermitError) || len(attempts) != 0 {
		h.t.Fatalf("retry allocation failed to reject the historical writer: attempts=%+v err=%v", attempts, err)
	}
	h.requireCounts(wantRuns, 1, 0)
	h.requireHistory(false, true)

	var prepared attemptRow
	requireOK(h.t, writeTenant(h.ctx, h.db, true, func(tx pgx.Tx) error {
		var err error
		prepared, err = insertAttempt(h.ctx, tx, run, number, "", h.now)
		return err
	}))
	sealed, err := h.scheduler().sealJobManifest(h.ctx, &prepared, retirementHistoryOwns)
	requireOK(h.t, err)
	if !sealed {
		h.t.Fatal("fixture did not seal the previously prepared retry")
	}
	h.requireClosureRefusal(h.scheduler().submit(h.ctx, prepared, h.now, retirementHistoryOwns), ErrJobMissing)
	_, err = h.ports.CreateJob(h.ctx, prepared.request, h.scheduler().permitWriter(h.ctx, prepared.request, retirementHistoryOwns, nil))
	if err == nil || !strings.Contains(err.Error(), retirementHistoryPermitError) {
		h.t.Fatalf("locked permit failed to reject the already prepared retry: %v", err)
	}
	var untouched bool
	requireOK(h.t, h.db.QueryRow(h.ctx, `select job_create_started_at is null and job_created_at is null and finished_at is null
		and not (request ? 'JobUID') from codegraph_attempts where job_name = $1`, prepared.request.Name).Scan(&untouched))
	if !untouched {
		h.t.Fatal("refused permit changed the prepared retry")
	}
	h.requireCounts(wantRuns, 2, 0)
	h.requireHistory(false, true)
}

func (h *retirementHistoryFixture) retryPreparedWithProof() {
	h.t.Helper()
	s := h.scheduler()
	requireOK(h.t, s.scheduleMaintenance(h.ctx, h.now, retirementHistoryOwns))
	attempts, err := h.queuedRetirementAttempts()
	requireOK(h.t, err)
	if len(attempts) != 1 || attempts[0].request.Kind != KindRetire {
		h.t.Fatalf("durable historical proof did not allow a new candidate: %+v", attempts)
	}
	prepared := attempts[0]
	sealed, err := s.sealJobManifest(h.ctx, &prepared, retirementHistoryOwns)
	requireOK(h.t, err)
	if !sealed {
		h.t.Fatal("fixture did not seal the new candidate")
	}
	requireOK(h.t, s.permitWriter(h.ctx, prepared.request, retirementHistoryOwns, nil)())
	h.requireCounts(2, 2, 0)

	h.now = h.now.Add(time.Second)
	requireOK(h.t, s.Tick(h.ctx))
	h.requireCounts(2, 2, 1)
	posted := h.requirePost(testRepo, 0, false)
	if posted.RunID != prepared.runID || posted.Name != prepared.request.Name ||
		string(posted.JobManifest) != string(prepared.request.JobManifest) {
		h.t.Fatalf("retry changed the prepared attempt or seal: prepared=%+v posted=%+v", prepared.request, posted)
	}
	if len(h.ports.adoptions) != 1 || h.ports.adoptions[0].Name != prepared.request.Name {
		h.t.Fatalf("retry did not reconcile the prepared attempt alone: %+v", h.ports.adoptions)
	}
	h.requireHistory(true, true)
}

func (h *retirementHistoryFixture) queuedRetirementAttempts() ([]attemptRow, error) {
	attempts, err := h.scheduler().queuedAttempts(h.ctx, h.now)
	return slices.DeleteFunc(attempts, func(attempt attemptRow) bool {
		return attempt.request.Kind != KindRetire
	}), err
}

func (h *retirementHistoryFixture) rename(path string) {
	h.t.Helper()
	source := h.original.request.Source
	source.Repo = path
	requireOK(h.t, h.admin.AddSource(h.ctx, source))
	current := h.currentChain()
	if current.ID != h.original.request.ChainID || current.Source.Repo != path || current.Source.RepositoryID != testRepositoryID {
		h.t.Fatalf("rename changed the chain or missed the requested path: %+v", current.Chain)
	}
}

func (h *retirementHistoryFixture) enqueueDifferent() {
	h.rename(retirementHistoryOtherPath)
	requireOK(h.t, h.scheduler().Tick(h.ctx))
	h.requireCounts(2, 2, 1)
	h.requirePost(retirementHistoryOtherPath, 0, false)
	if len(h.ports.adoptions) != 0 {
		h.t.Fatalf("a separate address rechecked the original closure: %+v", h.ports.adoptions)
	}
	if h.row.state == "open" && h.runState(h.original.request.Name) != "superseded" {
		h.t.Fatal("the stale open retry was not superseded on rename")
	}
	h.requireHistory(h.row.verified, h.row.state != "open")
}

func (h *retirementHistoryFixture) observe(job *Job, managerErr, wantErr error, terminal bool) {
	h.t.Helper()
	request := h.original.request
	delete(h.fixture.ports.jobs, request.Name)
	if job != nil {
		h.fixture.ports.jobs[request.Name] = *job
	}
	h.fixture.ports.adoptErr = managerErr
	before := len(h.ports.adoptions)
	err := h.scheduler().confirmClosedMaintenance(h.ctx, h.currentChain().Chain, retirementHistoryOwns)
	if h.row.verified || (h.row.bound && wantErr == nil) {
		requireOK(h.t, err)
	} else {
		h.requireClosureRefusal(err, wantErr)
	}
	adoptions := h.ports.adoptions[before:]
	if !h.row.bound || h.row.verified {
		if len(adoptions) != 0 {
			h.t.Fatalf("historical UID or durable terminal guard allowed a manager read: %+v", adoptions)
		}
	} else if len(adoptions) != 1 || adoptions[0].Name != request.Name || adoptions[0].RunID != request.RunID ||
		adoptions[0].JobUID != retirementHistoryUID || adoptions[0].Source.Repo != testRepo ||
		adoptions[0].Source.RepositoryID != testRepositoryID || string(adoptions[0].JobManifest) != string(request.JobManifest) {
		h.t.Fatalf("historical reconciliation did not read the exact sealed Job: %+v", adoptions)
	}
	h.requireCounts(1, 1, 0)
	h.requireHistory(terminal, true)
}

func (h *retirementHistoryFixture) requireNextRetirement() {
	h.t.Helper()
	adoptions := len(h.ports.adoptions)
	requireOK(h.t, h.scheduler().Tick(h.ctx))
	sameRun := h.row.state == "open"
	wantRuns := 2
	if sameRun {
		wantRuns = 1
	}
	h.requireCounts(wantRuns, 2, 1)
	h.requirePost(testRepo, 0, sameRun)
	if len(h.ports.adoptions) != adoptions {
		h.t.Fatalf("a durable proof still required another manager read: %+v", h.ports.adoptions[adoptions:])
	}
	h.requireHistory(true, true)
}

func (h *retirementHistoryFixture) originalTerminal() {
	h.observe(&Job{UID: retirementHistoryUID, Finished: true}, nil, nil, h.row.bound)
	if h.row.bound {
		delete(h.fixture.ports.jobs, h.original.request.Name)
		h.requireNextRetirement()
	}
}

func (h *retirementHistoryFixture) missingOrRefused() {
	h.observe(nil, nil, ErrJobMissing, h.row.verified)
	refused := fmt.Errorf("%w: manager could not verify Job ownership", ErrJobRefused)
	h.observe(&Job{UID: retirementHistoryUID, Finished: true}, refused, refused, h.row.verified)
}

func (h *retirementHistoryFixture) foreignUID() {
	h.observe(&Job{UID: retirementHistoryReplacementUID, Finished: true}, nil, ErrJobRefused, h.row.verified)
	if h.row.verified {
		h.requireNextRetirement()
		return
	}
	h.requireClosureRefusal(h.scheduler().Tick(h.ctx), ErrJobRefused)
	h.requireCounts(1, 1, 0)
	h.requireHistory(false, true)
}

func (h *retirementHistoryFixture) returnToOriginal() {
	h.enqueueDifferent()
	other := h.ports.posts[0]
	h.rename(testRepo)
	err := h.scheduler().Tick(h.ctx)
	if h.row.verified {
		requireOK(h.t, err)
		h.requireCounts(3, 3, 2)
		if returned := h.requirePost(testRepo, 1, false); returned.RunID == other.RunID {
			h.t.Fatalf("return used the other address's run: %+v", returned)
		}
	} else {
		h.requireClosureRefusal(err, ErrJobMissing)
		h.requireCounts(2, 2, 1)
	}
	if h.runState(other.Name) != "open" {
		h.t.Fatalf("return to original storage closed the admitted Job at %s", retirementHistoryOtherPath)
	}
	h.requireHistory(h.row.verified, h.row.state != "open")
}
