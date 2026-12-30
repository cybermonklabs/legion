package codegraphsched

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var (
	errCrashBeforeSeal     = errors.New("stopped before the initializer manifest was sealed")
	errCrashBeforePermit   = errors.New("stopped before the initializer writer permit")
	errCrashBeforePost     = errors.New("stopped after the permit and before the initializer POST")
	errCrashPostUnknown    = errors.New("initializer POST response lost")
	errCrashBeforeReceipt  = errors.New("stopped before reading the initializer receipt")
	errCrashBeforeReadback = errors.New("stopped before reading the saved index results")
	errCrashCommitAck      = errors.New("acknowledgement lost after PostgreSQL commit")
)

const (
	crashSealWrite        = "update codegraph_attempts a set request = case when a.request ? 'JobManifest'"
	crashPermitWrite      = "update codegraph_attempts a set job_create_started_at = $2"
	crashObservationWrite = "update codegraph_attempts a set job_created_at = case when $5"
	crashPendingWrite     = "update codegraph_attempts a set outcome = $2, result = $3"
	crashClosureWrite     = "update codegraph_attempts set finished_at = $2, outcome = case when $3"
)

type crashMatrixMode int

const (
	crashStop crashMatrixMode = iota
	crashRollback
	crashLostAck
	crashRestart
)

func TestRetirementLifecycleCrash(t *testing.T) {
	rows := []struct {
		name string
		run  func(*crashMatrixFixture, crashMatrixMode)
	}{
		{"before-seal", (*crashMatrixFixture).beforeSeal},
		{"after-seal-before-permit", (*crashMatrixFixture).afterSeal},
		{"after-permit-before-first-post", (*crashMatrixFixture).afterPermit},
		{"post-outcome-unknown", (*crashMatrixFixture).postUnknown},
		{"verified-terminal-before-database-stamp", (*crashMatrixFixture).beforeStamp},
		{"terminal-stamp-committed-before-receipt-i-o", (*crashMatrixFixture).afterStamp},
		{"pending-result-committed-before-strict-readback", (*crashMatrixFixture).afterPending},
	}
	columns := []struct {
		name string
		mode crashMatrixMode
	}{
		{"stop-with-no-next-commit", crashStop},
		{"mark-transaction-rolls-back", crashRollback},
		{"mark-commits-and-acknowledgement-is-lost", crashLostAck},
		{"restart-after-a-confirmed-commit", crashRestart},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, column := range columns {
				t.Run(column.name, func(t *testing.T) {
					row.run(newCrashMatrixFixture(t), column.mode)
				})
			}
		})
	}
}

type crashMatrixDB struct {
	DB
	t                  *testing.T
	jobName, statement string
	mode               crashMatrixMode
	writes, commits    int
	inspect            func(pgx.Tx)
}

func (db *crashMatrixDB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &crashMatrixTx{Tx: tx, fault: db}, nil
}

type crashMatrixTx struct {
	pgx.Tx
	fault    *crashMatrixDB
	targeted bool
}

func (tx *crashMatrixTx) target(sql string, args []any) bool {
	if tx.fault.statement == "" || len(args) == 0 || args[0] != tx.fault.jobName ||
		!strings.HasPrefix(strings.Join(strings.Fields(sql), " "), tx.fault.statement) {
		return false
	}
	tx.fault.writes++
	tx.targeted = true
	return true
}

func (tx *crashMatrixTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.target(sql, args)
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *crashMatrixTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	targeted := tx.target(sql, args)
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if targeted && (err != nil || tag.RowsAffected() != 1) {
		tx.fault.t.Fatalf("target statement did not update exactly one row: %s, %v", tag, err)
	}
	return tag, err
}

func (tx *crashMatrixTx) Commit(ctx context.Context) error {
	if !tx.targeted {
		return tx.Tx.Commit(ctx)
	}
	tx.fault.commits++
	if tx.fault.inspect != nil {
		tx.fault.inspect(tx.Tx)
	}
	if tx.fault.mode == crashRollback {
		_, err := tx.Tx.Exec(ctx, `select 1 / 0`)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			tx.fault.t.Fatalf("PostgreSQL did not abort the marked transaction: %v", err)
		}
		err = tx.Tx.Commit(ctx)
		if !errors.Is(err, pgx.ErrTxCommitRollback) {
			tx.fault.t.Fatalf("marked transaction did not roll back on COMMIT: %v", err)
		}
		return err
	}
	if err := tx.Tx.Commit(ctx); err != nil {
		tx.fault.t.Fatalf("real commit failed before the injected acknowledgement loss: %v", err)
	}
	return errCrashCommitAck
}

type crashMatrixAttempt struct {
	request                     JobRequest
	intent                      time.Time
	created, terminal, finished bool
	outcome, runState           string
	result                      *Result
}

type crashMatrixFixture struct {
	*fixture
	dbFault   crashMatrixDB
	ports     *crashMatrixPorts
	scheduler *Scheduler
	request   JobRequest
	uid       string
}

type crashMatrixPorts struct {
	*fakePorts
	matrix                                                                     *crashMatrixFixture
	renderStop, permitStop, postStop, losePost                                 bool
	readReceipt, watchReadback                                                 bool
	readbackErr                                                                error
	stopOnTerminal                                                             context.CancelFunc
	renders, createCalls, permits, adopts, terminalAdopts, receipts, readbacks int
}

func newCrashMatrixFixture(t *testing.T) *crashMatrixFixture {
	t.Helper()
	f := setup(t)
	h := &crashMatrixFixture{fixture: f, dbFault: crashMatrixDB{DB: f.db, t: t}}
	h.ports = &crashMatrixPorts{fakePorts: f.ports, matrix: h, renderStop: true}
	h.restartScheduler()
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	h.tickWithError(errCrashBeforeSeal)
	requireOK(t, f.db.QueryRow(f.ctx, `select a.request from codegraph_attempts a
		join codegraph_runs r using (run_id) where r.test and r.kind = 'initialize-index'`).Scan(&h.request))
	if h.request.Name == "" || h.request.RunID == "" || h.request.ChainID == "" ||
		h.request.Source.Repo != testRepo || h.request.Source.RepositoryID != testRepositoryID ||
		h.request.Engine.Hash != engineA || !h.request.Test || h.request.Attempt != 1 || h.ports.renders != 1 {
		t.Fatalf("did not reach the first initializer's seal boundary: %+v, renders=%d", h.request, h.ports.renders)
	}
	h.dbFault.jobName = h.request.Name
	h.uid = h.request.Name + "-uid"
	h.ports.renderStop = false
	h.requireOpen(false, time.Time{}, "", false)
	h.requireIO(0, 0, 0)
	return h
}

func (h *crashMatrixFixture) restartScheduler() {
	h.scheduler = NewTestOnly(&h.dbFault, h.ports, h.clock)
}

func (h *crashMatrixFixture) tickWithError(want error) {
	h.t.Helper()
	if err := h.scheduler.Tick(h.ctx); !errors.Is(err, want) {
		h.t.Fatalf("scheduler error = %v, want %v", err, want)
	}
}

func (h *crashMatrixFixture) readAttempt(db queries) crashMatrixAttempt {
	h.t.Helper()
	var a crashMatrixAttempt
	var intent *time.Time
	err := db.QueryRow(h.ctx, `select a.request, a.job_create_started_at, a.job_created_at is not null,
		coalesce((a.request->>'InitializerTerminalVerified')::boolean, false), a.finished_at is not null,
		a.outcome, r.state, a.result from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and r.test and r.kind = 'initialize-index'`, h.request.Name).
		Scan(&a.request, &intent, &a.created, &a.terminal, &a.finished, &a.outcome, &a.runState, &a.result)
	requireOK(h.t, err)
	if intent != nil {
		a.intent = *intent
	}
	h.requireIdentity(a.request)
	return a
}

func (h *crashMatrixFixture) requireIdentity(request JobRequest) {
	h.t.Helper()
	if request.Name != h.request.Name || request.RunID != h.request.RunID || request.ChainID != h.request.ChainID ||
		request.Attempt != 1 || request.Kind != KindInitializeIndex || !request.Test ||
		request.Source != h.request.Source || request.Engine.Hash != engineA || request.Engine.Release != h.request.Engine.Release {
		h.t.Fatalf("initializer changed its identity: got %+v, original %+v", request, h.request)
	}
}

func (h *crashMatrixFixture) requireOpen(sealed bool, intent time.Time, uid string, terminal bool) crashMatrixAttempt {
	h.t.Helper()
	a := h.readAttempt(h.db)
	if (len(a.request.JobManifest) != 0) != sealed || !a.intent.Equal(intent) || a.request.JobUID != uid ||
		a.created != (uid != "") || a.terminal != terminal || a.finished || a.runState != "open" {
		h.t.Fatalf("durable initializer: seal=%s intent=%s UID=%q created=%t terminal=%t finished=%t run=%q; want seal=%t intent=%s UID=%q terminal=%t and an open attempt",
			a.request.JobManifest, a.intent, a.request.JobUID, a.created, a.terminal, a.finished, a.runState, sealed, intent, uid, terminal)
	}
	return a
}

func (h *crashMatrixFixture) requireNoResult(a crashMatrixAttempt) {
	h.t.Helper()
	if a.outcome != "" || a.result != nil {
		h.t.Fatalf("unexpected persisted receipt: outcome=%q result=%+v", a.outcome, a.result)
	}
}

func (h *crashMatrixFixture) requireIO(posts, receipts, readbacks int) {
	h.t.Helper()
	jobs := jobsOf(h.fixture.ports, KindInitializeIndex, engineA)
	if len(jobs) != posts || h.ports.receipts != receipts || h.ports.readbacks != readbacks {
		h.t.Fatalf("POSTs/receipt entries/strict readback entries = %d/%d/%d, want %d/%d/%d", len(jobs), h.ports.receipts, h.ports.readbacks, posts, receipts, readbacks)
	}
	for _, job := range jobs {
		h.requireIdentity(job)
		if len(job.JobManifest) == 0 {
			h.t.Fatal("submitted an unsealed initializer")
		}
	}
}

func (h *crashMatrixFixture) arm(statement string, mode crashMatrixMode, inspect func(pgx.Tx)) {
	h.dbFault.statement = statement
	h.dbFault.mode = mode
	h.dbFault.writes = 0
	h.dbFault.commits = 0
	h.dbFault.inspect = inspect
}

func (h *crashMatrixFixture) disarm(want int) {
	h.t.Helper()
	if h.dbFault.writes != want || h.dbFault.commits != want {
		h.t.Fatalf("%s reached %d writes and %d commit attempts, want %d of each", h.dbFault.statement, h.dbFault.writes, h.dbFault.commits, want)
	}
	h.dbFault.statement = ""
	h.dbFault.inspect = nil
}

func (h *crashMatrixFixture) tickWithFault() {
	h.t.Helper()
	if h.dbFault.mode == crashRollback {
		h.tickWithError(pgx.ErrTxCommitRollback)
	} else {
		h.tickWithError(errCrashCommitAck)
	}
	h.disarm(1)
}

func (p *crashMatrixPorts) RenderJob(request JobRequest) (json.RawMessage, error) {
	if request.Kind == KindInitializeIndex {
		p.renders++
		if p.renderStop {
			return nil, errCrashBeforeSeal
		}
	}
	return p.fakePorts.RenderJob(request)
}

func (p *crashMatrixPorts) CreateJob(ctx context.Context, request JobRequest, permit func() error) (Job, error) {
	if request.Kind != KindInitializeIndex {
		return p.fakePorts.CreateJob(ctx, request, permit)
	}
	h := p.matrix
	p.createCalls++
	h.requireIdentity(request)
	if stored := h.readAttempt(h.db); len(stored.request.JobManifest) == 0 ||
		!bytes.Equal(stored.request.JobManifest, request.JobManifest) {
		h.t.Fatal("manager create did not get the committed seal")
	}
	if p.permitStop {
		return Job{}, errCrashBeforePermit
	}
	job, err := p.fakePorts.CreateJob(ctx, request, func() error {
		if err := permit(); err != nil {
			return err
		}
		p.permits++
		h.requireOpen(true, h.now, "", false)
		if p.postStop {
			return errCrashBeforePost
		}
		return nil
	})
	if err == nil && p.losePost {
		return Job{}, errCrashPostUnknown
	}
	return job, err
}

func (p *crashMatrixPorts) AdoptJob(ctx context.Context, request JobRequest, ownsLease func() error) (Job, error) {
	job, err := p.fakePorts.AdoptJob(ctx, request, ownsLease)
	if request.Kind == KindInitializeIndex {
		p.adopts++
		p.matrix.requireIdentity(request)
		if err == nil && job.Finished {
			p.terminalAdopts++
			if p.stopOnTerminal != nil {
				p.stopOnTerminal()
			}
		}
	}
	return job, err
}

func (p *crashMatrixPorts) RunResult(ctx context.Context, request JobRequest) (*Result, error) {
	if request.Kind != KindInitializeIndex {
		return p.fakePorts.RunResult(ctx, request)
	}
	p.receipts++
	h := p.matrix
	h.requireIdentity(request)
	a := h.requireOpen(true, h.now, h.uid, true)
	if request.JobUID != h.uid || !bytes.Equal(request.JobManifest, a.request.JobManifest) {
		h.t.Fatalf("receipt scan used a different Job or manifest: %+v", request)
	}
	if !p.readReceipt {
		return nil, errCrashBeforeReceipt
	}
	return p.fakePorts.RunResult(ctx, request)
}

func (p *crashMatrixPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	if p.watchReadback {
		h := p.matrix
		a := h.readAttempt(h.db)
		if !a.finished {
			p.readbacks++
			h.requireSaved(a, false)
			if !a.terminal || a.request.JobUID != h.uid || chain.ID != h.request.ChainID ||
				chain.Source != h.request.Source || chain.Engine.Hash != engineA || chain.Engine.Release != h.request.Engine.Release {
				h.t.Fatalf("strict readback did not use the confirmed attempt's storage: %+v, attempt=%+v", chain, a)
			}
			if p.readbackErr != nil {
				return [2]BucketState{}, p.readbackErr
			}
		}
	}
	return p.fakePorts.ReadState(ctx, chain)
}

func (h *crashMatrixFixture) beforeSeal(mode crashMatrixMode) {
	h.t.Helper()
	var noIntent time.Time
	switch mode {
	case crashStop:
		if h.ports.createCalls != 0 {
			h.t.Fatal("stop before seal reached the create adapter")
		}
	case crashRollback, crashLostAck:
		h.arm(crashSealWrite, mode, func(tx pgx.Tx) {
			if a := h.readAttempt(tx); len(a.request.JobManifest) == 0 || !a.intent.IsZero() {
				h.t.Fatalf("seal write did not seal the unissued attempt: %+v", a)
			}
			h.requireOpen(false, noIntent, "", false)
		})
		h.tickWithFault()
		h.requireNoResult(h.requireOpen(mode == crashLostAck, noIntent, "", false))
		if h.ports.createCalls != 0 {
			h.t.Fatal("unconfirmed seal reached the create adapter")
		}
		if mode == crashLostAck {
			h.restartBeforePermit()
		}
	case crashRestart:
		h.stopAtSeal()
		h.restartBeforePermit()
	}
	h.requireIO(0, 0, 0)
}

func (h *crashMatrixFixture) stopAtSeal() {
	h.t.Helper()
	h.ports.permitStop = true
	h.tickWithError(errCrashBeforePermit)
	h.ports.permitStop = false
	h.requireNoResult(h.requireOpen(true, time.Time{}, "", false))
	if h.ports.createCalls != 1 || h.ports.permits != 0 {
		h.t.Fatal("scheduler did not stop between sealing and acquiring the permit")
	}
	h.requireIO(0, 0, 0)
}

func (h *crashMatrixFixture) restartBeforePermit() {
	h.t.Helper()
	sealed := h.requireOpen(true, time.Time{}, "", false)
	h.restartScheduler()
	adopts, creates, renders := h.ports.adopts, h.ports.createCalls, h.ports.renders
	h.ports.permitStop = true
	h.tickWithError(errCrashBeforePermit)
	h.ports.permitStop = false
	if h.ports.adopts != adopts+1 || h.ports.createCalls != creates+1 || h.ports.renders != renders || h.ports.permits != 0 {
		h.t.Fatalf("restart did not reload the sealed initializer before issuing a permit: lookups=%d creates=%d renders=%d permits=%d",
			h.ports.adopts-adopts, h.ports.createCalls-creates, h.ports.renders-renders, h.ports.permits)
	}
	reloaded := h.requireOpen(true, time.Time{}, "", false)
	h.requireNoResult(reloaded)
	if !bytes.Equal(reloaded.request.JobManifest, sealed.request.JobManifest) {
		h.t.Fatalf("restart changed the seal from %s to %s", sealed.request.JobManifest, reloaded.request.JobManifest)
	}
}

func (h *crashMatrixFixture) afterSeal(mode crashMatrixMode) {
	h.t.Helper()
	h.stopAtSeal()
	switch mode {
	case crashStop:
		h.restartBeforePermit()
	case crashRollback, crashLostAck:
		h.faultPermit(mode, time.Time{})
		if h.ports.permits != 0 {
			h.t.Fatal("the create adapter proceeded without receiving its permit acknowledgement")
		}
	case crashRestart:
		h.stopAtPermit()
		h.restartScheduler()
		h.ports.permitStop = true
		before := h.ports.adopts
		h.tickWithError(errCrashBeforePermit)
		if h.ports.adopts != before+1 {
			h.t.Fatal("restart did not reload the initializer with committed create intent")
		}
		h.requireNoResult(h.requireOpen(true, h.now, "", false))
	}
	h.requireIO(0, 0, 0)
}

func (h *crashMatrixFixture) stopAtPermit() {
	h.t.Helper()
	h.ports.postStop = true
	before := h.ports.permits
	h.tickWithError(errCrashBeforePost)
	h.ports.postStop = false
	if h.ports.permits != before+1 {
		h.t.Fatal("scheduler did not stop after a confirmed writer permit")
	}
	h.requireNoResult(h.requireOpen(true, h.now, "", false))
	h.requireIO(0, 0, 0)
}

func (h *crashMatrixFixture) faultPermit(mode crashMatrixMode, previous time.Time) {
	h.t.Helper()
	h.arm(crashPermitWrite, mode, func(tx pgx.Tx) {
		if a := h.readAttempt(tx); !a.intent.Equal(h.now) || a.request.JobUID != "" || a.terminal {
			h.t.Fatalf("writer permit did not record create intent alone: %+v", a)
		}
		h.requireOpen(true, previous, "", false)
	})
	h.tickWithFault()
	if mode == crashLostAck {
		previous = h.now
	}
	h.requireNoResult(h.requireOpen(true, previous, "", false))
}

func (h *crashMatrixFixture) afterPermit(mode crashMatrixMode) {
	h.t.Helper()
	h.stopAtPermit()
	switch mode {
	case crashRollback, crashLostAck:
		previous := h.now
		h.now = h.now.Add(time.Minute)
		h.restartScheduler()
		h.faultPermit(mode, previous)
		if h.ports.permits != 1 {
			h.t.Fatal("the unconfirmed retry permit leaked to the first POST")
		}
	case crashRestart:
		h.restartScheduler()
		before := h.ports.adopts
		h.tickWithError(nil)
		if h.ports.adopts != before+1 || h.ports.permits != 2 {
			h.t.Fatal("restart did not look up the original attempt before obtaining a fresh permit")
		}
		h.requireNoResult(h.requireOpen(true, h.now, h.uid, false))
		h.requireIO(1, 0, 0)
		return
	}
	h.requireIO(0, 0, 0)
}

func (h *crashMatrixFixture) losePostResponse() {
	h.t.Helper()
	h.ports.losePost = true
	h.tickWithError(errCrashPostUnknown)
	h.ports.losePost = false
	if job := h.fixture.ports.jobs[h.request.Name]; job.UID != h.uid || job.Finished || h.ports.permits != 1 {
		h.t.Fatalf("manager did not accept exactly one running initializer POST: job=%+v permits=%d", job, h.ports.permits)
	}
	h.requireNoResult(h.requireOpen(true, h.now, "", false))
	h.requireIO(1, 0, 0)
}

func (h *crashMatrixFixture) postUnknown(mode crashMatrixMode) {
	h.t.Helper()
	if mode == crashRollback || mode == crashLostAck {
		h.arm(crashObservationWrite, mode, nil)
	}
	h.losePostResponse()
	if mode == crashRollback || mode == crashLostAck {
		h.disarm(0)
	}
	if mode == crashRestart {
		h.restartScheduler()
		before := h.ports.adopts
		h.tickWithError(nil)
		if h.ports.adopts != before+1 || h.ports.permits != 1 {
			h.t.Fatal("restart did not adopt the original POST without a second permit")
		}
		h.requireNoResult(h.requireOpen(true, h.now, h.uid, false))
	}
	h.requireIO(1, 0, 0)
}

func (h *crashMatrixFixture) beforeStamp(mode crashMatrixMode) {
	h.t.Helper()
	h.losePostResponse()
	h.fixture.ports.finish(h.t, h.request, nil)
	switch mode {
	case crashStop:
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		h.ports.stopOnTerminal = cancel
		if err := h.scheduler.Tick(ctx); !errors.Is(err, context.Canceled) {
			h.t.Fatalf("the scheduler did not stop after observing the terminal Job: %v", err)
		}
		h.requireNoResult(h.requireOpen(true, h.now, "", false))
		h.requireIO(1, 0, 0)
	case crashRollback, crashLostAck:
		h.arm(crashObservationWrite, mode, func(tx pgx.Tx) {
			if a := h.readAttempt(tx); a.request.JobUID != h.uid || !a.created || !a.terminal {
				h.t.Fatalf("the same transaction did not stamp UID and terminal proof: %+v", a)
			}
			h.requireOpen(true, h.now, "", false)
		})
		h.tickWithFault()
		h.requireIO(1, 0, 0)
		if mode == crashLostAck {
			h.requireNoResult(h.requireOpen(true, h.now, h.uid, true))
			h.recoverTerminalResult(1)
		} else {
			h.requireNoResult(h.requireOpen(true, h.now, "", false))
		}
	case crashRestart:
		h.tickWithError(errCrashBeforeReceipt)
		h.requireIO(1, 1, 0)
		h.requireNoResult(h.requireOpen(true, h.now, h.uid, true))
		h.recoverTerminalResult(2)
	}
	if h.ports.terminalAdopts != 1 {
		h.t.Fatalf("terminal manager observations = %d, want 1", h.ports.terminalAdopts)
	}
}

func (h *crashMatrixFixture) recoverTerminalResult(receipts int) {
	h.t.Helper()
	delete(h.fixture.ports.jobs, h.request.Name)
	h.restartScheduler()
	h.ports.readReceipt = true
	before := h.ports.adopts
	h.tickWithError(nil)
	a := h.readAttempt(h.db)
	if h.ports.adopts != before || !a.finished || !a.terminal || a.request.JobUID != h.uid ||
		a.runState != "open" || a.outcome != "no result" || a.result != nil {
		h.t.Fatalf("restart did not settle proven receipt absence from the saved UID and terminal mark: %+v", a)
	}
	h.requireIO(1, receipts, 0)
}

func (h *crashMatrixFixture) stopAtReceipt() {
	h.t.Helper()
	h.losePostResponse()
	h.fixture.ports.finish(h.t, h.request, nil)
	h.tickWithError(errCrashBeforeReceipt)
	h.requireNoResult(h.requireOpen(true, h.now, h.uid, true))
	h.requireIO(1, 1, 0)
}

func (h *crashMatrixFixture) afterStamp(mode crashMatrixMode) {
	h.t.Helper()
	h.stopAtReceipt()
	switch mode {
	case crashRollback, crashLostAck:
		h.offerPendingReceipt()
		h.faultPendingResult(mode)
		a := h.requireOpen(true, h.now, h.uid, true)
		if mode == crashRollback {
			h.requireNoResult(a)
		} else {
			h.requireSaved(a, false)
		}
		h.requireIO(1, 2, 0)
	case crashRestart:
		h.recoverTerminalResult(2)
	}
}

func (h *crashMatrixFixture) offerPendingReceipt() {
	h.fixture.ports.results[h.request.Name] = &Result{Buckets: map[string]BucketResult{
		"us-west1":    {Result: "unresolved", Receipt: "west-initializer-receipt", InitializerReportedOK: true},
		"us-central1": {Result: "unresolved", Receipt: "central-initializer-receipt", InitializerReportedOK: true},
	}}
	h.ports.readReceipt = true
	h.ports.watchReadback = true
}

func (h *crashMatrixFixture) requireSaved(a crashMatrixAttempt, strict bool) {
	h.t.Helper()
	outcome, status := "initializer-readback", "unresolved"
	if strict {
		outcome, status = "ok", "ok"
	}
	if a.outcome != outcome || a.result == nil || len(a.result.Buckets) != 2 {
		h.t.Fatalf("durable regional report has outcome %q and result %+v, want %s with both regions", a.outcome, a.result, outcome)
	}
	west, central := a.result.Buckets["us-west1"], a.result.Buckets["us-central1"]
	if west.Result != status || west.Receipt != "west-initializer-receipt" ||
		central.Result != status || central.Receipt != "central-initializer-receipt" {
		h.t.Fatalf("durable regional report was lost or weakened: West=%+v Central=%+v", west, central)
	}
}

func (h *crashMatrixFixture) faultPendingResult(mode crashMatrixMode) {
	h.t.Helper()
	h.arm(crashPendingWrite, mode, func(tx pgx.Tx) {
		h.requireSaved(h.readAttempt(tx), false)
		h.requireNoResult(h.requireOpen(true, h.now, h.uid, true))
	})
	h.tickWithFault()
}

func (h *crashMatrixFixture) afterPending(mode crashMatrixMode) {
	h.t.Helper()
	h.stopAtReceipt()
	h.offerPendingReceipt()
	if mode == crashLostAck {
		h.faultPendingResult(crashLostAck)
		h.requireIO(1, 2, 0)
	} else {
		h.ports.readbackErr = errCrashBeforeReadback
		h.tickWithError(errCrashBeforeReadback)
		h.ports.readbackErr = nil
		h.requireIO(1, 2, 1)
	}
	h.requireSaved(h.requireOpen(true, h.now, h.uid, true), false)
	if mode == crashStop {
		return
	}

	delete(h.fixture.ports.jobs, h.request.Name)
	delete(h.fixture.ports.results, h.request.Name)
	h.restartScheduler()
	reads := h.ports.readbacks
	if mode == crashRollback {
		h.fixture.ports.indexMissing = [2]bool{}
		h.arm(crashClosureWrite, mode, func(tx pgx.Tx) {
			a := h.readAttempt(tx)
			if !a.finished || a.runState != "done" || !a.terminal || a.request.JobUID != h.uid {
				h.t.Fatalf("strict readback did not finish the confirmed initializer in the transaction: %+v", a)
			}
			h.requireSaved(a, true)
			h.requireSaved(h.requireOpen(true, h.now, h.uid, true), false)
		})
		h.tickWithFault()
		h.requireSaved(h.requireOpen(true, h.now, h.uid, true), false)
		h.requireIO(1, 2, reads+1)
		return
	}
	for i, region := range []string{"us-west1", "us-central1"} {
		h.fixture.ports.indexMissing = [2]bool{}
		h.fixture.ports.indexMissing[i] = true
		if err := h.scheduler.Tick(h.ctx); err == nil || !strings.Contains(err.Error(), region) {
			h.t.Fatalf("restart did not report the saved readback requirement in %s: %v", region, err)
		}
		h.requireSaved(h.requireOpen(true, h.now, h.uid, true), false)
		h.requireIO(1, 2, reads+i+1)
	}
	h.fixture.ports.indexMissing = [2]bool{}
	h.tickWithError(nil)
	a := h.readAttempt(h.db)
	if !a.finished || a.runState != "done" || !a.terminal || a.request.JobUID != h.uid {
		h.t.Fatalf("strict readback did not settle the original initializer: %+v", a)
	}
	h.requireSaved(a, true)
	h.requireIO(1, 2, reads+3)
}
