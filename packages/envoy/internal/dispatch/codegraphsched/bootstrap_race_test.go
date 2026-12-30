package codegraphsched

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestBootstrapSeedFloorSurvivesRenameBeforeFirstBuild(t *testing.T) {
	f, chainID := seededBootstrapRace(t)
	rejectFirstHistoryAllocation(t, f)
	err := f.scheduler().Tick(f.ctx)
	if err == nil {
		err = f.scheduler().Tick(f.ctx)
	}
	if err == nil || !strings.Contains(err.Error(), "fixture rejected first normal allocation") {
		t.Fatalf("the first ordinary run insert did not hit the injected fault: %v", err)
	}
	want := initializerHistoryState{initialized: true, floor: 57, west: 41, central: 57, watermarks: 2, sameTransaction: true}
	if got := readInitializerHistory(t, f, chainID); got != want || len(f.ports.builds()) != 0 {
		t.Fatalf("the rejected allocation must leave the bootstrap committed and no build: history=%+v jobs=%+v", got, f.ports.builds())
	}
	_, err = f.db.Exec(f.ctx, `drop trigger reject_first_allocation on codegraph_runs`)
	requireOK(t, err)

	const renamed = "github.com/example/renamed-bootstrap"
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: renamed, RepositoryID: testRepositoryID, DefaultBranch: "main", Test: true}))
	if got := readInitializerHistory(t, f, chainID); got.initialized || got.floor != 57 || got.builds != 0 {
		t.Fatalf("rename must preserve the sequence floor and invalidate the old path's initialization: %+v", got)
	}
	ports := &bootstrapRenamePorts{fakePorts: f.ports, repo: renamed, missing: [2]bool{true, true}}
	f.current = New(f.db, ports, f.clock)
	err = f.scheduler().Tick(f.ctx)
	initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(initializers) != 1 || len(f.ports.builds()) != 0 {
		t.Fatalf("the renamed path needs one initializer and no build while both indexes return 404: initializers=%+v builds=%+v error=%v",
			initializers, f.ports.builds(), err)
	}
	requireOK(t, err)
	initializer := initializers[0]
	if initializer.ChainID != chainID || initializer.Source.Repo != renamed || initializer.Source.RepositoryID != testRepositoryID || initializer.RunSequence != 0 {
		t.Fatalf("initializer must address the new path of the original chain without consuming a sequence: %+v", initializer)
	}

	ports.missing[0] = false
	f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
		"us-west1":    {Result: "ok", ObservedIndex: &IndexObservation{Bucket: "fixture-us-west1"}},
		"us-central1": {Result: "unresolved", InitializerReportedOK: true},
	}})
	err = f.scheduler().Tick(f.ctx)
	open, state := bootstrapInitializerState(t, f, initializer)
	if got := readInitializerHistory(t, f, chainID); !open || state != "open" || got.initialized || got.floor != 57 || got.builds != 0 || len(f.ports.builds()) != 0 {
		t.Fatalf("West alone must leave the new initializer open at floor 57: history=%+v attemptOpen=%v run=%q jobs=%+v error=%v",
			got, open, state, f.ports.builds(), err)
	}

	ports.missing[1] = false
	f.current = New(f.db, ports, f.clock)
	f.tick()
	if len(f.ports.builds()) == 0 {
		f.tick()
	}
	open, state = bootstrapInitializerState(t, f, initializer)
	var newWatermarks int
	requireOK(t, f.db.QueryRow(f.ctx, `select count(*) from codegraph_index_watermarks
		where test and chain_id = $1 and repo = $2 and verified_sequence = 0
		and ((region = 'us-west1' and bucket = 'fixture-us-west1') or (region = 'us-central1' and bucket = 'fixture-us-central1'))`,
		chainID, renamed).Scan(&newWatermarks))
	got, builds := readInitializerHistory(t, f, chainID), f.ports.builds()
	if open || state != "done" || newWatermarks != 2 || !got.initialized || got.floor != 58 || got.west != 41 || got.central != 57 || got.builds != 1 || len(builds) != 1 {
		t.Fatalf("both new indexes must settle the same initializer and start one build above floor 57: history=%+v newWatermarks=%d attemptOpen=%v run=%q jobs=%+v",
			got, newWatermarks, open, state, builds)
	}
	build := builds[0]
	if build.ChainID != chainID || build.Source.Repo != renamed || build.Source.RepositoryID != testRepositoryID || build.RunSequence != 58 || build.Kind != KindFull || build.Predecessor != "" {
		t.Fatalf("first build must be full at sequence 58 on the empty renamed path: %+v", build)
	}
}

func TestBootstrapFirstBuildRereadsIndexesAfterCommit(t *testing.T) {
	f, chainID := seededBootstrapRace(t)
	db := &bootstrapCommitDB{DB: f.db}
	want := initializerHistoryState{initialized: true, floor: 57, west: 41, central: 57, watermarks: 2, sameTransaction: true}
	var removed bool
	db.afterCommit = func() {
		got := readInitializerHistory(t, f, chainID)
		if !got.initialized {
			return
		}
		if got != want {
			t.Fatalf("expected the seed commit to precede allocation: got %+v, want %+v", got, want)
		}
		removed = true
		f.ports.indexMissing[1] = true
		db.afterCommit = nil
	}
	f.current = New(db, f.ports, f.clock)
	err := f.scheduler().Tick(f.ctx)
	if !removed {
		t.Fatalf("bootstrap never committed, so the Central 404 was never injected: %v", err)
	}
	if got := readInitializerHistory(t, f, chainID); got != want || len(f.ports.builds()) != 0 {
		t.Fatalf("Central returned 404 after bootstrap committed, but the pre-bootstrap read reached allocation: history=%+v jobs=%+v error=%v",
			got, f.ports.builds(), err)
	}

	f.restart()
	err = f.scheduler().Tick(f.ctx)
	if got := readInitializerHistory(t, f, chainID); err == nil || !strings.Contains(err.Error(), "initialized regional index missing in [us-central1]") || got != want || len(f.ports.builds()) != 0 {
		t.Fatalf("the committed floor must stay at 57 while Central still returns 404: history=%+v jobs=%+v error=%v", got, f.ports.builds(), err)
	}
	f.ports.indexMissing[1] = false
	f.tick()
	builds := f.ports.builds()
	if len(builds) != 1 || builds[0].ChainID != chainID || builds[0].RunSequence != 58 || builds[0].Kind != KindUpdate || builds[0].Predecessor != bootstrapWestParent {
		t.Fatalf("after Central returns, expected one update at sequence 58 from the verified West predecessor: %+v", builds)
	}
}

func TestBootstrapInitializerRejectsEntryAddedAfterEmptyReceiptReadback(t *testing.T) {
	f, initializer := startHistoryInitializer(t)
	f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
		"us-west1": {Result: "ok"}, "us-central1": {Result: "ok"},
	}})
	const generation = "7c333333-3333-4333-8333-333333333333"
	ports := &bootstrapReceiptPorts{fakePorts: f.ports, initializer: initializer.Name}
	var injected bool
	ports.afterReadback = func(state [2]BucketState) {
		for i, bucket := range state {
			if !bucket.Readable || bucket.IndexMissing || bucket.Index == nil || !bucket.Empty || len(bucket.RunSequences) != 0 {
				t.Fatalf("%s receipt must first join an independently readable empty index: %+v", indexRegions[i], bucket)
			}
		}
		injected = true
		f.ports.indexes[initializer.ChainID] = &[2][]Entry{nil, {{Generation: generation, Commit: commitB, RunSequence: 57}}}
		f.ports.indexRuns = map[string]string{generation: "7d444444-4444-4444-8444-444444444444"}
	}
	f.current = New(f.db, ports, f.clock)
	err := f.scheduler().Tick(f.ctx)
	if !injected || ports.centralSequence != 57 {
		t.Fatalf("expected successful empty receipt readbacks followed by an independent Central inventory of sequence 57: injected=%v sequence=%d error=%v",
			injected, ports.centralSequence, err)
	}
	open, state := bootstrapInitializerState(t, f, initializer)
	if got := readInitializerHistory(t, f, initializer.ChainID); !open || state != "open" || got != (initializerHistoryState{}) || len(f.ports.builds()) != 0 {
		t.Fatalf("Central's late unreceipted entry must leave the initializer open without committing a floor, watermark or build: history=%+v attemptOpen=%v run=%q jobs=%+v error=%v",
			got, open, state, f.ports.builds(), err)
	}
}

func TestPendingInitializerRejectsLateUnissuedEntryAfterRestart(t *testing.T) {
	t.Parallel()
	f, initializer := savePartialInitializerReceipt(t)
	const generation = "7e555555-5555-4555-8555-555555555555"
	f.ports.indexes[initializer.ChainID] = &[2][]Entry{{{Generation: generation, Commit: commitB, RunSequence: 57}}, nil}
	f.ports.indexRuns = map[string]string{generation: "7f666666-6666-4666-8666-666666666666"}
	err := f.scheduler().Tick(f.ctx)
	requireUninitialized(t, f, initializer)
	requireInitializerHalt(t, f, initializer, err)

	delete(f.ports.indexes, initializer.ChainID)
	f.restart()
	_ = f.scheduler().Tick(f.ctx)
	requireUninitialized(t, f, initializer)
}

func TestRetirementAfterInitializerHistoryHalt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		saved      bool
		indexBlind bool
	}{
		{name: "fresh receipt"},
		{name: "saved receipt", saved: true},
		{name: "saved receipt with unreadable index", saved: true, indexBlind: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f *fixture
			var initializer JobRequest
			if tc.saved {
				f, initializer = savePartialInitializerReceipt(t)
			} else {
				f, initializer = startHistoryInitializer(t)
			}
			const generation = "7e555555-5555-4555-8555-555555555555"
			f.ports.indexes[initializer.ChainID] = &[2][]Entry{{{Generation: generation, Commit: commitB, RunSequence: 57}}, nil}
			f.ports.indexRuns = map[string]string{generation: "7f666666-6666-4666-8666-666666666666"}
			if !tc.saved {
				finishHistoryInitializer(t, f, initializer)
			}
			err := f.scheduler().Tick(f.ctx)
			requireUninitialized(t, f, initializer)
			requireInitializerHalt(t, f, initializer, err)

			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.ports.blind[0] = tc.indexBlind
			f.restart()
			retirementErr := f.scheduler().Tick(f.ctx)
			open, state := bootstrapInitializerState(t, f, initializer)
			if open || state != "superseded" {
				t.Fatalf("retired engine kept a halted initializer: open=%t state=%q error=%v", open, state, retirementErr)
			}
			if tc.indexBlind {
				if jobs := jobsOf(f.ports, KindRetire, engineA); len(jobs) != 0 || retirementErr == nil {
					t.Fatalf("retirement bypassed the saved readback: jobs=%+v error=%v", jobs, retirementErr)
				}
				f.ports.blind[0] = false
				retirementErr = f.scheduler().Tick(f.ctx)
			}
			if jobs := jobsOf(f.ports, KindRetire, engineA); len(jobs) != 1 || jobs[0].ChainID != initializer.ChainID || retirementErr != nil {
				t.Fatalf("expected one retirement for the halted chain: jobs=%+v error=%v", jobs, retirementErr)
			}
			if history := readInitializerHistory(t, f, initializer.ChainID); history != (initializerHistoryState{}) ||
				len(f.ports.builds()) != 0 || !slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) {
				t.Fatalf("retirement must preserve the halt without bootstrap or a new alert: history=%+v builds=%+v alerts=%v",
					history, f.ports.builds(), f.ports.failures)
			}
		})
	}
}

func savePartialInitializerReceipt(t *testing.T) (*fixture, JobRequest) {
	t.Helper()
	f, initializer := startHistoryInitializer(t)
	address := Chain{ID: initializer.ChainID, Source: initializer.Source, Engine: initializer.Engine}
	f.ports.indexMissing[1] = true
	receiptState, err := f.ports.ReadState(f.ctx, address)
	requireOK(t, err)
	if receiptState[0].Index == nil || !receiptState[0].Empty || !receiptState[1].IndexMissing {
		t.Fatalf("expected an empty West receipt observation and missing Central index: %+v", receiptState)
	}
	f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
		"us-west1":    {Result: "ok", ObservedIndex: receiptState[0].Index},
		"us-central1": {Result: "unresolved", InitializerReportedOK: true},
	}})
	err = f.scheduler().Tick(f.ctx)
	var pending string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1 and finished_at is null`,
		initializer.Name).Scan(&pending))
	if pending != "initializer-readback" || readInitializerHistory(t, f, initializer.ChainID) != (initializerHistoryState{}) {
		t.Fatalf("the partial receipt must persist while Central is missing, outcome=%q error=%v", pending, err)
	}

	f.ports.indexMissing[1] = false
	delete(f.ports.results, initializer.Name)
	f.restart()
	return f, initializer
}

func TestPendingInitializerRejectsLateSeedAfterRestart(t *testing.T) {
	t.Parallel()
	f, initializer := savePartialInitializerReceipt(t)
	const lateGeneration = "7e555555-5555-4555-8555-555555555555"
	f.ports.indexes[initializer.ChainID] = &[2][]Entry{{{Generation: lateGeneration, Commit: commitB, RunSequence: 57}}, nil}
	f.ports.indexRuns = map[string]string{lateGeneration: "fixture-" + lateGeneration}
	f.ports.seedReceipts[0] = map[string]string{"gs://fixture-us-west1/seed-receipts/" + lateGeneration + ".json": lateGeneration}
	err := f.scheduler().Tick(f.ctx)
	requireUninitialized(t, f, initializer)
	if err == nil || !strings.Contains(err.Error(), "us-west1 initializer index changed after receipt verification") || len(f.ports.failures) != 0 {
		t.Fatalf("a seed receipt must not bypass the saved West observation: alerts=%v error=%v", f.ports.failures, err)
	}
	f.ports.seedReceipts[0] = nil

	delete(f.ports.indexes, initializer.ChainID)
	f.tick()
	got := readInitializerHistory(t, f, initializer.ChainID)
	builds := f.ports.builds()
	if !got.initialized || got.floor != 1 || got.watermarks != 2 || got.west != 0 || got.central != 0 ||
		len(builds) != 1 || builds[0].Kind != KindFull || builds[0].RunSequence != 1 || builds[0].Predecessor != "" {
		t.Fatalf("both empty indexes must settle the saved initializer and let the first full build run: history=%+v jobs=%+v", got, builds)
	}
}

func TestFreshInitializerRequiresVerifiedRegionalHistory(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unissued-entry", "missing-observation"} {
		t.Run(name, func(t *testing.T) {
			f, initializer := startHistoryInitializer(t)
			ports := &bootstrapReceiptPorts{fakePorts: f.ports, initializer: initializer.Name}
			switch name {
			case "unissued-entry":
				const generation = "7a123333-3333-4333-8333-333333333333"
				f.ports.indexes[initializer.ChainID] = &[2][]Entry{
					{{Generation: generation, Commit: commitB, RunSequence: 57}}, nil,
				}
				f.ports.indexRuns = map[string]string{generation: "7b124444-4444-4444-8444-444444444444"}
			case "missing-observation":
				ports.omitWestObservation = true
			}
			finishHistoryInitializer(t, f, initializer)
			f.current = New(f.db, ports, f.clock)
			err := f.scheduler().Tick(f.ctx)
			requireUninitialized(t, f, initializer)
			if name == "unissued-entry" {
				requireInitializerHalt(t, f, initializer, err)
			} else if err == nil || errors.Is(err, errIndexHistoryMismatch) || len(f.ports.failures) != 0 {
				t.Fatalf("missing observation must stay unknown: alerts=%v error=%v", f.ports.failures, err)
			}
		})
	}
}

func requireUninitialized(t *testing.T, f *fixture, initializer JobRequest) {
	t.Helper()
	open, run := bootstrapInitializerState(t, f, initializer)
	history := readInitializerHistory(t, f, initializer.ChainID)
	if !open || run != "open" || history != (initializerHistoryState{}) || len(f.ports.builds()) != 0 {
		t.Fatalf("unverified history escaped the initializer: history=%+v attemptOpen=%v run=%q jobs=%+v",
			history, open, run, f.ports.builds())
	}
}

func requireInitializerHalt(t *testing.T, f *fixture, initializer JobRequest, err error) {
	t.Helper()
	var state, reason string
	requireOK(t, f.db.QueryRow(f.ctx, `select state, last_error from codegraph_chains where test and chain_id = $1`,
		initializer.ChainID).Scan(&state, &reason))
	if !errors.Is(err, errIndexHistoryMismatch) || state != "failing" || reason != "sequence-history-lost" ||
		!slices.Equal(f.ports.failures, []string{"sequence-history-lost"}) {
		t.Fatalf("unissued history must halt and alert: state=%q reason=%q alerts=%v error=%v", state, reason, f.ports.failures, err)
	}
}

func seededBootstrapRace(t *testing.T) (*fixture, string) {
	t.Helper()
	f := setup(t)
	f.add(true, engineA)
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test and repository_id = $1 and engine_hash = $2`,
		testRepositoryID, engineA).Scan(&chainID))
	seedInitializationHistory(f, chainID)
	return f, chainID
}

func bootstrapInitializerState(t *testing.T, f *fixture, initializer JobRequest) (open bool, state string) {
	t.Helper()
	requireOK(t, f.db.QueryRow(f.ctx, `select a.finished_at is null, r.state
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where r.test and r.run_id = $1 and a.job_name = $2`, initializer.RunID, initializer.Name).Scan(&open, &state))
	return open, state
}

type bootstrapRenamePorts struct {
	*fakePorts
	repo    string
	missing [2]bool
}

func (p *bootstrapRenamePorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	if chain.Source.Repo != p.repo {
		return p.fakePorts.ReadState(ctx, chain)
	}
	var states [2]BucketState
	for i, region := range indexRegions {
		states[i] = BucketState{Readable: true, IndexMissing: p.missing[i]}
		if !p.missing[i] {
			states[i].Empty = true
			states[i].RunSequences = map[string]int64{}
			states[i].Index = &IndexObservation{Bucket: "fixture-" + region}
		}
	}
	return states, nil
}

func (p *bootstrapRenamePorts) ReadSeedReceipts(ctx context.Context, chain Chain) (SeedReceipts, error) {
	if chain.Source.Repo != p.repo {
		return p.fakePorts.ReadSeedReceipts(ctx, chain)
	}
	return SeedReceipts{{}, {}}, nil
}

type bootstrapCommitDB struct {
	DB
	afterCommit func()
}

func (db *bootstrapCommitDB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.DB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &bootstrapCommitTx{Tx: tx, db: db}, nil
}

type bootstrapCommitTx struct {
	pgx.Tx
	db *bootstrapCommitDB
}

func (tx *bootstrapCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	if tx.db.afterCommit != nil {
		tx.db.afterCommit()
	}
	return nil
}

type bootstrapReceiptPorts struct {
	*fakePorts
	initializer         string
	afterReadback       func([2]BucketState)
	centralSequence     int64
	omitWestObservation bool
}

func (p *bootstrapReceiptPorts) RunResult(ctx context.Context, job JobRequest) (*Result, error) {
	receipt, err := p.fakePorts.RunResult(ctx, job)
	if err != nil || receipt == nil || job.Name != p.initializer {
		return receipt, err
	}
	state, err := p.fakePorts.ReadState(ctx, Chain{ID: job.ChainID, Source: job.Source, Engine: job.Engine})
	if err != nil {
		return nil, err
	}
	joined := *receipt
	joined.Buckets = make(map[string]BucketResult, len(indexRegions))
	for i, region := range indexRegions {
		bucket := receipt.Buckets[region]
		bucket.ObservedIndex = state[i].Index
		if i == 0 && p.omitWestObservation {
			bucket.ObservedIndex = nil
		}
		joined.Buckets[region] = bucket
	}
	if p.afterReadback != nil {
		p.afterReadback(state)
	}
	return &joined, nil
}

func (p *bootstrapReceiptPorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	state, err := p.fakePorts.ReadState(ctx, chain)
	if chain.InitializerReadback != nil && chain.InitializerReadback.Name == p.initializer {
		p.centralSequence = state[1].HighestRunSequence
	}
	return state, err
}
