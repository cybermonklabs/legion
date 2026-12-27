package architecture

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	importerOwnerPreviousRelease    = "5d31354332e46caf706d01c6787d93132781d175"
	importerOwnerPreviousReleaseTag = "legion-envoy-v45.0.3"
)

type importerBeforeOwnerFirst struct {
	*Importer
}

type importerRollTrace struct {
	gate      *storetest.StatementGate
	deadlocks atomic.Int32
}

func (trace *importerRollTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return trace.gate.TraceQueryStart(ctx, conn, data)
}

func (trace *importerRollTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.gate.TraceQueryEnd(ctx, conn, data)
	trace.record(data.Err)
}

func (trace *importerRollTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (trace *importerRollTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	trace.record(data.Err)
}

func (trace *importerRollTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	trace.record(data.Err)
}

func (trace *importerRollTrace) record(err error) {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		trace.deadlocks.Add(1)
	}
}

func holdImporterRollStatement(t *testing.T, trace *importerRollTrace, match func(pgx.TraceQueryStartData) bool) (<-chan struct{}, func()) {
	t.Helper()
	arrived, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	trace.gate.Arm(match, func(ctx context.Context, _ *pgx.Conn) {
		close(arrived)
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	return arrived, release
}

type importerRollOperation struct {
	repo    string
	commit  string
	failure bool
}

func TestArchitectureProjectsAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, arrival := range []string{"preceding-first", "successor-first"} {
		t.Run(arrival, func(t *testing.T) {
			t.Parallel()
			runImporterOwnerRoll(t, arrival, false, false)
		})
	}
}

func TestArchitectureFailureRecordsAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		name             string
		precedingFailure bool
		successorFailure bool
	}{
		{name: "successor-records-its-failure", successorFailure: true},
		{name: "preceding-records-its-failure", precedingFailure: true},
		{name: "both-record-their-failure", precedingFailure: true, successorFailure: true},
	} {
		for _, arrival := range []string{"preceding-first", "successor-first"} {
			t.Run(pair.name+"/"+arrival, func(t *testing.T) {
				t.Parallel()
				runImporterOwnerRoll(t, arrival, pair.precedingFailure, pair.successorFailure)
			})
		}
	}
}

func runImporterOwnerRoll(t *testing.T, arrival string, precedingFailure, successorFailure bool) {
	t.Helper()
	ctx := t.Context()
	fake := &fakeSource{t: t, files: validFiles()}
	successor, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	if _, err := successor.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("seed the architecture source's projection: %v", err)
	}
	if _, err := successor.Sync(ctx, "CORE", infraRepo); err != nil {
		t.Fatalf("seed the second source's projection: %v", err)
	}
	precedingOp := importerRollOperation{repo: archRepo, commit: commitTwo, failure: precedingFailure}
	successorOp := importerRollOperation{repo: infraRepo, commit: commitInfraTwo, failure: successorFailure}
	if precedingFailure && successorFailure {
		successorOp = precedingOp
	}
	untouchedInfra := importerRollOperation{repo: infraRepo, commit: commitInfraOne}
	envelopeOperations := []importerRollOperation{precedingOp, successorOp}
	if successorOp.repo == precedingOp.repo {
		envelopeOperations = []importerRollOperation{precedingOp, untouchedInfra}
	}
	fake.commit, fake.files = precedingOp.commit, importerRollFiles(validFiles(), "server.md", "Changed server", precedingFailure)
	if successorOp.repo == infraRepo {
		fake.repos[infraRepo].commit = successorOp.commit
		fake.repos[infraRepo].files = importerRollFiles(infraFiles(), "infra.md", "Changed infrastructure", successorFailure)
	}

	preceding := &importerBeforeOwnerFirst{NewImporter(database, successor.github, events.NewBroker())}
	t.Cleanup(preceding.Close)
	precedingTrace := &importerRollTrace{gate: storetest.NewStatementGate()}
	successorTrace := &importerRollTrace{gate: storetest.NewStatementGate()}
	precedingPID := pinImporterOwnerBackend(t, preceding.Importer, database, precedingTrace)
	successorPID := pinImporterOwnerBackend(t, successor, database, successorTrace)
	t.Logf("preceding release %s at %s on backend %d, successor source under test on backend %d, arrival %s",
		importerOwnerPreviousReleaseTag, importerOwnerPreviousRelease, precedingPID, successorPID, arrival)

	precedingAtRows, releasePreceding := holdImporterRollStatement(t, precedingTrace, importerRollFirstWrite(precedingFailure))
	successorAtOwner, releaseSuccessor := holdImporterRollStatement(t, successorTrace, importerRollRowLock)

	state := importerRollState(t, successor, precedingOp, successorOp)
	want := sourceEvents(t, database)
	precedingAnswer, successorAnswer := make(chan syncAnswer, 1), make(chan syncAnswer, 1)
	callPreceding := func() {
		source, err := preceding.Sync(ctx, "CORE", precedingOp.repo)
		precedingAnswer <- syncAnswer{source: source, err: err}
	}
	callSuccessor := func() {
		source, err := successor.Sync(ctx, "CORE", successorOp.repo)
		successorAnswer <- syncAnswer{source: source, err: err}
	}
	if arrival == "preceding-first" {
		releaseSuccessor()
		go callPreceding()
		testwait.Receive(t, "the preceding release to hold the source rows it locked before its event owner", precedingAtRows)
		go callSuccessor()
		if answer, early := storetest.WaitForQueuedBehindBackend(t, database, precedingPID, successorPID, successorAnswer); early {
			t.Fatalf("the successor answered before it waited for the preceding release's source rows: %+v", answer)
		}
		releasePreceding()
	} else {
		go callSuccessor()
		testwait.Receive(t, "the successor to hold its project owner before the source rows", successorAtOwner)
		go callPreceding()
		testwait.Receive(t, "the preceding release to hold the source rows it locked before its event owner", precedingAtRows)
		releasePreceding()
		if answer, early := storetest.WaitForQueuedBehindBackend(t, database, successorPID, precedingPID, precedingAnswer); early {
			t.Fatalf("the preceding release answered before it waited for the successor's project owner: %+v", answer)
		}
		releaseSuccessor()
	}
	oldAnswer := waitForSync(t, precedingAnswer, "the preceding release's sync")
	newAnswer := waitForSync(t, successorAnswer, "the successor's sync")
	observedDeadlock := precedingTrace.deadlocks.Load()+successorTrace.deadlocks.Load() > 0 ||
		store.ReadSQLState(oldAnswer.err).Is(pgerrcode.DeadlockDetected) ||
		store.ReadSQLState(newAnswer.err).Is(pgerrcode.DeadlockDetected)
	if !observedDeadlock {
		t.Fatalf("the staged row-before-owner against owner-before-row overlap raised no 40P01: preceding %v, successor %v", oldAnswer.err, newAnswer.err)
	}

	want = append(want, requireImporterRollOutcome(t, successor, state, precedingOp, oldAnswer)...)
	want = append(want, requireImporterRollOutcome(t, successor, state, successorOp, newAnswer)...)
	requireImporterRollEvents(t, database, want)

	for _, pass := range []struct {
		operation importerRollOperation
		again     func() (model.ArchitectureSource, error)
	}{
		{precedingOp, func() (model.ArchitectureSource, error) { return preceding.Sync(ctx, "CORE", precedingOp.repo) }},
		{successorOp, func() (model.ArchitectureSource, error) { return successor.Sync(ctx, "CORE", successorOp.repo) }},
	} {
		source, err := pass.again()
		answer := syncAnswer{source: source, err: err}
		if pass.operation.failure {
			if err == nil || !strings.Contains(err.Error(), "duplicate component id") {
				t.Fatalf("the existing next pass of %s answered %v, want its unchanged parse failure", pass.operation.repo, err)
			}
		} else if err != nil {
			t.Fatalf("the existing next pass of %s did not complete the intended operation: %v", pass.operation.repo, err)
		}
		want = append(want, requireImporterRollOutcome(t, successor, state, pass.operation, answer)...)
		requireImporterRollEvents(t, database, want)
	}

	requireImporterRollEnvelope(t, ctx, preceding.SyncProject, envelopeOperations...)
	requireImporterRollEnvelope(t, ctx, successor.SyncProject, envelopeOperations...)
	requireImporterRollEvents(t, database, want)

	fake.files = importerRollFiles(validFiles(), "server.md", "Changed server", false)
	if successorOp.repo == infraRepo {
		fake.repos[infraRepo].files = importerRollFiles(infraFiles(), "infra.md", "Changed infrastructure", false)
	}
	for _, operation := range []importerRollOperation{precedingOp, successorOp} {
		source, err := successor.Sync(ctx, "CORE", operation.repo)
		if err != nil {
			t.Fatalf("the repaired source's next pass of %s: %v", operation.repo, err)
		}
		want = append(want, requireImporterRollOutcome(t, successor, state, importerRollOperation{repo: operation.repo, commit: operation.commit}, syncAnswer{source: source})...)
	}
	requireImporterRollEvents(t, database, want)
	for _, operation := range []importerRollOperation{precedingOp, successorOp} {
		stored := importerRollSource(t, successor, operation.repo)
		if stored.LastError != nil || stored.LastCommit == nil || *stored.LastCommit != operation.commit {
			t.Fatalf("the final source %s = %+v, want %s recorded with last_error cleared", operation.repo, stored, operation.commit)
		}
		requireImporterRollProjection(t, successor.store, stored.ID, operation.commit)
	}
}

func importerRollFiles(files map[string]string, name, title string, broken bool) map[string]string {
	if broken {
		return map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	}
	files[name] = "---\ntitle: " + title + "\n---\nThe changed note.\n"
	return files
}

func importerRollRowLock(data pgx.TraceQueryStartData) bool {
	return strings.Contains(data.SQL, "from architecture_sources where project_key = $1") && strings.Contains(data.SQL, "for update")
}

func importerRollFirstWrite(failure bool) func(pgx.TraceQueryStartData) bool {
	return func(data pgx.TraceQueryStartData) bool {
		if failure {
			return strings.Contains(data.SQL, "set last_sync_at = now(), last_error = $3")
		}
		return strings.Contains(data.SQL, "insert into architecture_snapshots")
	}
}

func importerRollSource(t *testing.T, importer *Importer, repo string) model.ArchitectureSource {
	t.Helper()
	source, err := importer.loadSourceByRepo(t.Context(), "CORE", repo)
	if err != nil {
		t.Fatalf("read the stored source of %s: %v", repo, err)
	}
	return source.ArchitectureSource
}

func importerRollState(t *testing.T, importer *Importer, operations ...importerRollOperation) map[string]model.ArchitectureSource {
	t.Helper()
	state := map[string]model.ArchitectureSource{}
	for _, operation := range operations {
		state[operation.repo] = importerRollSource(t, importer, operation.repo)
	}
	return state
}

func requireImporterRollOutcome(t *testing.T, importer *Importer, state map[string]model.ArchitectureSource, operation importerRollOperation, answer syncAnswer) []string {
	t.Helper()
	before := state[operation.repo]
	stored := importerRollSource(t, importer, operation.repo)
	deadlock := store.ReadSQLState(answer.err).Is(pgerrcode.DeadlockDetected)
	if before.LastCommit == nil {
		t.Fatalf("source %s has no preceding projection", operation.repo)
	}
	switch {
	case answer.err == nil:
		if operation.failure {
			t.Fatalf("the broken note set of %s was accepted: %+v", operation.repo, answer.source)
		}
		if stored.LastError != nil || stored.LastCommit == nil || *stored.LastCommit != operation.commit {
			t.Fatalf("the completed projection of %s stored %+v, want %s with no last_error", operation.repo, stored, operation.commit)
		}
		requireImporterRollProjection(t, importer.store, stored.ID, operation.commit)
	case deadlock, operation.failure && answer.err != nil && strings.Contains(answer.err.Error(), "duplicate component id"):
		if stored.LastCommit == nil || *stored.LastCommit != *before.LastCommit {
			t.Fatalf("the failed principal operation of %s moved its commit to %v, want %s", operation.repo, stored.LastCommit, *before.LastCommit)
		}
		requireImporterRollProjection(t, importer.store, stored.ID, *before.LastCommit)
		var snapshots int
		if err := importer.store.Pool.QueryRow(t.Context(),
			`select count(*) from architecture_snapshots where project_key = 'CORE' and commit = $1`, operation.commit).Scan(&snapshots); err != nil || snapshots != 0 {
			t.Fatalf("the failed principal operation of %s left %d snapshot(s) of %s, error %v", operation.repo, snapshots, operation.commit, err)
		}
	default:
		t.Fatalf("the rolling overlap of %s answered an unsupported error: %v", operation.repo, answer.err)
	}
	if answer.source.Project == "" {
		if !operation.failure || !deadlock {
			t.Fatalf("source %s returned no source without a deadlocked diagnostic transaction: %v", operation.repo, answer.err)
		}
		return nil
	}
	if answer.source.Project != stored.Project || answer.source.Repo != stored.Repo ||
		!reflect.DeepEqual(answer.source.LastCommit, stored.LastCommit) || !reflect.DeepEqual(answer.source.LastError, stored.LastError) {
		t.Fatalf("the returned source of %s differs from its stored outcome: answer %+v, stored %+v", operation.repo, answer.source, stored)
	}
	state[operation.repo] = stored
	if answer.err != nil {
		message := capFailureMessage(answer.err)
		if stored.LastError == nil || *stored.LastError != message {
			t.Fatalf("the separate diagnostic transaction of %s lost its failure message: error %v, stored %+v", operation.repo, answer.err, stored)
		}
		if before.LastError != nil && *before.LastError == message {
			return nil
		}
		return []string{importerRollFailureEvent(operation.repo, message)}
	}
	if *before.LastCommit == operation.commit && before.LastError == nil {
		return nil
	}
	return []string{importerRollSyncedEvent(operation.repo, operation.commit)}
}

func requireImporterRollEnvelope(t *testing.T, ctx context.Context, syncProject func(context.Context, string) ([]SyncResult, error), operations ...importerRollOperation) {
	t.Helper()
	results, err := syncProject(ctx, "CORE")
	if err != nil {
		t.Fatalf("the project sync envelope failed whole: %v", err)
	}
	if len(results) != len(operations) {
		t.Fatalf("the project sync envelope answered %d sources, want %d", len(results), len(operations))
	}
	wanted := map[string]importerRollOperation{}
	for _, operation := range operations {
		wanted[operation.repo] = operation
	}
	for _, result := range results {
		operation, named := wanted[result.Source.Repo]
		if !named {
			t.Fatalf("the project sync envelope answered an unexpected source: %+v", result.Source)
		}
		if operation.failure {
			if result.Err == nil || result.Source.LastError == nil || *result.Source.LastError != capFailureMessage(result.Err) {
				t.Fatalf("the envelope of the failing source %s lost its last_error: %+v (err %v)", operation.repo, result.Source, result.Err)
			}
			continue
		}
		if result.Err != nil || result.Source.LastError != nil || result.Source.LastCommit == nil || *result.Source.LastCommit != operation.commit {
			t.Fatalf("the envelope of %s lost its completed projection: %+v (err %v)", operation.repo, result.Source, result.Err)
		}
	}
}

func requireImporterRollProjection(t *testing.T, database *store.Store, sourceID int64, commit string) {
	t.Helper()
	var components, commits int
	var projected string
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*), count(distinct s.commit), coalesce(min(s.commit), '')
		from components c join architecture_snapshots s on s.id = c.snapshot_id
		where c.project_key = 'CORE' and c.source_id = $1
	`, sourceID).Scan(&components, &commits, &projected); err != nil {
		t.Fatalf("read the projection of source %d: %v", sourceID, err)
	}
	if components != 3 || commits != 1 || projected != commit {
		t.Fatalf("source %d holds %d component(s) of %d commit(s) at %q, want three of %s", sourceID, components, commits, projected, commit)
	}
}

func requireImporterRollEvents(t *testing.T, database *store.Store, want []string) {
	t.Helper()
	got := sourceEvents(t, database)
	wanted := append([]string(nil), want...)
	sort.Strings(got)
	sort.Strings(wanted)
	if !reflect.DeepEqual(got, wanted) {
		t.Fatalf("the architecture events are %#v, want exactly %#v", got, wanted)
	}
}

func importerRollSyncedEvent(repo, commit string) string {
	return "architecture.synced " + repo + "@main " + commit + " 3"
}

func importerRollFailureEvent(repo, message string) string {
	return "architecture.sync_failed " + repo + "@main " + message
}

func (i *importerBeforeOwnerFirst) SyncProject(ctx context.Context, project string) ([]SyncResult, error) {
	rows, err := i.store.Pool.Query(ctx,
		`select repo from architecture_sources where project_key = $1 order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("list architecture sources of %s: %w", project, err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list architecture sources of %s: %w", project, err)
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("%w for %s", ErrNoSource, project)
	}
	results := make([]SyncResult, 0, len(repos))
	for _, repo := range repos {
		source, err := i.Sync(ctx, project, repo)
		if errors.Is(err, ErrNoSource) {
			continue
		}
		results = append(results, SyncResult{Source: source, Err: err})
	}
	return results, nil
}

func (i *importerBeforeOwnerFirst) Sync(ctx context.Context, project, repo string) (model.ArchitectureSource, error) {
	source, _, err := i.syncAfter(ctx, project, repo, time.Time{})
	return source, err
}

func (i *importerBeforeOwnerFirst) syncAfter(ctx context.Context, project, repo string, after time.Time) (model.ArchitectureSource, time.Time, error) {
	if err := ctx.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	if err := i.owner.Err(); err != nil {
		return model.ArchitectureSource{}, time.Time{}, err
	}
	key := syncKey(project, repo)
	i.ended.enter(key)
	defer i.ended.leave(key)
	calledAt := after
	if calledAt.IsZero() {
		calledAt = time.Now()
	}
	if i.afterCalledAt != nil {
		i.afterCalledAt()
	}
	for {
		answered := i.syncs.DoChan(key, func() (any, error) {
			if ended := i.ended.fresh(key, calledAt); ended != nil {
				return ended, ended.err
			}
			flight, err := i.flight(ctx, project, repo)
			flight.err = err
			i.ended.record(key, flight)
			return flight, err
		})
		if i.afterFlightTaken != nil {
			i.afterFlightTaken()
		}
		select {
		case <-ctx.Done():
			return model.ArchitectureSource{}, time.Time{}, ctx.Err()
		case result := <-answered:
			flight := result.Val.(*syncFlight)
			if served := flight.servedAt(); !served.Before(calledAt) {
				events.ObserveCommittedID(ctx, flight.eventID)
				return flight.source, served, result.Err
			}
			if i.afterSyncRefusal != nil {
				i.afterSyncRefusal()
			}
		}
	}
}

func (i *importerBeforeOwnerFirst) flight(ctx context.Context, project, repo string) (*syncFlight, error) {
	flight := &syncFlight{startedAt: time.Now()}
	if !i.running.Begin(1) {
		return flight, i.owner.Err()
	}
	defer i.running.Done()
	detached := context.WithoutCancel(ctx)
	marked, err := poolguard.ForConcurrentRead(detached)
	if err != nil {
		return flight, err
	}
	base, abandon := context.WithCancel(marked)
	defer abandon()
	stop := context.AfterFunc(i.owner, abandon)
	defer stop()
	syncCtx, cancel := cmp.Or[clock.Clock](i.Clock, clock.Real()).WithTimeout(base, syncTimeout)
	defer cancel()
	var standing *githubreads.Held
	for {
		try, held := githubreads.Hold(syncCtx)
		source, err := i.syncOnce(try, base, project, repo, flight)
		if held.Reached() {
			standing.Drop()
			standing = held
		} else {
			held.Drop()
		}
		if errors.Is(err, errSuperseded) {
			continue
		}
		standing.Keep()
		flight.source = source
		return flight, err
	}
}

func (i *importerBeforeOwnerFirst) syncOnce(ctx, parent context.Context, project, repo string, flight *syncFlight) (model.ArchitectureSource, error) {
	source, err := i.loadSourceByRepo(ctx, project, repo)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	owner, name, token, importErr := i.resolve(ctx, &source)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, nil)
	}
	mapRepo := refs.RepoKey(source.Repo)
	defaultBranch, authority := i.mapAuthority(ctx, token, owner, name, mapRepo, source.Branch)
	orphaned := false
	if !authority && defaultBranch != "" {
		imported, err := i.sourceImports(ctx, mapRepo, defaultBranch)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		orphaned = !imported
	}
	var readSeq int64
	var headMap *ciChecksMapHead
	if authority || orphaned {
		if readSeq, headMap, err = i.ciChecksMapRead(ctx, mapRepo); err != nil {
			return model.ArchitectureSource{}, err
		}
	}
	var retirement *ciChecksMapWrite
	if orphaned {
		retirement = &ciChecksMapWrite{repo: mapRepo, readSeq: readSeq, retiredFor: defaultBranch}
	}
	flight.headAt = time.Now()
	commit, importErr := i.github.Ref(ctx, token, owner, name, source.Branch)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement)
	}
	current := source.LastError == nil && !source.edgesWithoutKind
	if current && source.LastCommit != nil && *source.LastCommit == commit {
		switch {
		case !authority:
			return i.touch(ctx, source, commit, retirement)
		case headMap != nil && headMap.commit == commit:
			write := headMap.write(mapRepo, commit)
			write.readSeq = readSeq
			return i.touch(ctx, source, commit, write)
		case i.refusedAtCommit(mapRepo, commit):
			return i.touch(ctx, source, commit, nil)
		}
	}
	dispatchListing, importErr := i.github.Dir(ctx, token, owner, name, commit, dispatchDir, isDispatchEntry)
	if importErr != nil {
		githubreads.NoteFailure(ctx, importErr)
		return i.failed(ctx, parent, source, importErr, flight, retirement)
	}
	var archEntry, mapEntry *githubapp.DirFile
	for index := range dispatchListing.Files {
		entry := &dispatchListing.Files[index]
		switch entry.Name {
		case archSubdirName:
			archEntry = entry
		case cichecks.FileName:
			mapEntry = entry
		}
	}
	archTreeSHA := ""
	if archEntry != nil {
		archTreeSHA = archEntry.SHA
	}
	mapBlob := ""
	if mapEntry != nil {
		mapBlob = mapEntry.SHA
	}
	var mapWrite *ciChecksMapWrite
	switch {
	case !authority:
		mapWrite = retirement
	case headMap != nil && headMap.blob == mapBlob:
		mapWrite = headMap.write(mapRepo, commit)
	default:
		mapWrite, err = i.storedCIChecksMap(ctx, mapRepo, commit, mapBlob)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		if mapWrite == nil {
			mapWrite, importErr = i.readCIChecksMap(ctx, token, owner, name, mapRepo, commit, mapEntry)
			if importErr != nil {
				githubreads.NoteFailure(ctx, importErr)
				return i.failed(ctx, parent, source, importErr, flight, nil)
			}
		}
	}
	if mapWrite != nil {
		mapWrite.readSeq = readSeq
	}
	if current && source.LastTreeSha != nil && *source.LastTreeSha == archTreeSHA {
		return i.touch(ctx, source, commit, mapWrite)
	}
	files := map[string][]byte{}
	if archEntry != nil {
		listing, importErr := i.github.Dir(ctx, token, owner, name, commit, SourceDir, notes.IsNote)
		if importErr != nil {
			githubreads.NoteFailure(ctx, importErr)
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
		files, importErr = i.github.DirFiles(ctx, token, owner, name, listing)
		if importErr != nil {
			if !errors.Is(importErr, notes.ErrFileTooLarge) && !errors.Is(importErr, notes.ErrSetTooLarge) {
				githubreads.NoteFailure(ctx, importErr)
			}
			return i.failed(ctx, parent, source, importErr, flight, mapWrite)
		}
	}
	parsed, importErr := notes.Parse(files)
	if importErr != nil {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	updated, importErr := i.project(ctx, source, commit, archTreeSHA, files, parsed, flight, mapWrite)
	if importErr != nil && !errors.Is(importErr, errSourceMoved) && !errors.Is(importErr, ErrNoSource) &&
		!errors.Is(importErr, errSuperseded) {
		return i.failed(ctx, parent, source, importErr, flight, mapWrite)
	}
	return updated, importErr
}

func (i *importerBeforeOwnerFirst) failed(ctx, parent context.Context, source loadedSource, importErr error, flight *syncFlight, mapWrite *ciChecksMapWrite) (model.ArchitectureSource, error) {
	recordCtx := ctx
	if ctx.Err() != nil {
		recordCtx = parent
	}
	updated, err := i.recordFailure(recordCtx, source, importErr, flight, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	return updated, importErr
}

func (i *importerBeforeOwnerFirst) project(
	ctx context.Context,
	source loadedSource,
	commit string,
	treeSHA string,
	files map[string][]byte,
	parsed notes.Model,
	flight *syncFlight,
	mapWrite *ciChecksMapWrite,
) (model.ArchitectureSource, error) {
	parsed.Components = proseLineFeeds(parsed.Components)
	encoded, err := json.Marshal(snapshotFiles(files))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("encode architecture snapshot: %w", err)
	}
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("begin architecture import: %w", err)
	}
	defer tx.Rollback(ctx)
	locked, repos, moved, err := lockProjectSources(ctx, tx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if i.afterSourcesLocked != nil {
		i.afterSourcesLocked(tx)
	}
	if moved {
		return i.abortMoved(ctx, tx, source.ArchitectureSource)
	}
	if locked.superseded {
		return model.ArchitectureSource{}, errSuperseded
	}
	if err := heldElsewhere(ctx, tx, source.ArchitectureSource, repos, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

	var snapshotID int64
	err = tx.QueryRow(ctx, `
		insert into architecture_snapshots (project_key, commit, files)
		values ($1, $2, $3)
		on conflict (project_key, commit) do nothing
		returning id
	`, source.Project, commit, encoded).Scan(&snapshotID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx,
			`select id from architecture_snapshots where project_key = $1 and commit = $2`,
			source.Project, commit).Scan(&snapshotID)
	}
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture snapshot: %w", err)
	}

	if _, err := tx.Exec(ctx, `delete from components where project_key = $1 and source_id = $2`, source.Project, source.ID); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("retire previous components: %w", err)
	}
	components := &pgx.Batch{}
	for _, component := range parsed.Components {
		var parent *string
		if component.Parent != "" {
			parent = &component.Parent
		}
		paths := component.Paths
		if paths == nil {
			paths = []string{}
		}
		components.Queue(`
			insert into components (project_key, id, title, prose, parent, external, paths, snapshot_id, source_id)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		`, source.Project, component.ID, component.Title, component.Prose, parent, component.External, paths, snapshotID, source.ID)
	}
	if err := execBatch(ctx, tx, components, func(index int) string {
		return "project component " + parsed.Components[index].ID
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	dependencies := &pgx.Batch{}
	var edges [][2]string
	for _, component := range parsed.Components {
		for _, dependency := range component.DependsOn {
			dependencies.Queue(`
				insert into component_depends (project_key, from_id, to_id, kind)
				values ($1, $2, $3, $4)
				on conflict do nothing
			`, source.Project, component.ID, dependency.ID, string(dependency.Kind))
			edges = append(edges, [2]string{component.ID, dependency.ID})
		}
	}
	if err := execBatch(ctx, tx, dependencies, func(index int) string {
		return "project dependency " + edges[index][0] + " -> " + edges[index][1]
	}); err != nil {
		return model.ArchitectureSource{}, err
	}
	if err := recordComponentFacts(ctx, tx, source.Project, parsed); err != nil {
		return model.ArchitectureSource{}, err
	}

	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_commit = $3, last_error = null, last_tree_sha = $4, succeeded_at = now()
		where project_key = $1 and id = $2
		returning `+SourceColumns, source.Project, source.ID, commit, treeSHA))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync: %w", err)
	}
	mapMoved, mapAdded, err := writeCIChecksMap(ctx, tx, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}

	changed := locked.lastCommit == nil || *locked.lastCommit != commit || locked.lastError != nil
	var event model.Event
	if changed {
		event, err = i.events.Append(ctx, tx, model.Event{
			ProjectKey: &source.Project,
			Type:       "architecture.synced",
			Actor:      SystemActor,
			Payload: map[string]any{
				"repo": source.Repo, "branch": source.Branch, "commit": commit, "components": len(parsed.Components),
			},
		})
		if err != nil {
			return model.ArchitectureSource{}, fmt.Errorf("append architecture.synced: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("commit architecture import: %w", err)
	}
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.Publish(event)
		flight.eventID = event.ID
	}
	i.storeComponentTrees(ctx, source.Project, parsed)
	return updated, nil
}

func (i *importerBeforeOwnerFirst) recordFailure(ctx context.Context, source loadedSource, failure error, flight *syncFlight, mapWrite *ciChecksMapWrite) (model.ArchitectureSource, error) {
	message := capFailureMessage(failure)
	tx, err := i.store.Pool.Begin(ctx)
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("begin architecture failure record: %w", err)
	}
	defer tx.Rollback(ctx)
	locked, moved, err := lockSourceRow(ctx, tx, source)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if moved {
		return i.abortMoved(ctx, tx, source.ArchitectureSource)
	}
	if locked.superseded {
		if i.afterFailureSuperseded != nil {
			i.afterFailureSuperseded()
		}
		return model.ArchitectureSource{}, errSuperseded
	}

	updated, err := ScanSource(tx.QueryRow(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_error = $3
		where project_key = $1 and id = $2
		returning `+SourceColumns, source.Project, source.ID, message))
	if err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("record architecture sync failure: %w", err)
	}
	mapMoved, mapAdded, err := writeCIChecksMap(ctx, tx, mapWrite)
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	changed := locked.lastError == nil || *locked.lastError != message
	var event model.Event
	if changed {
		event, err = i.events.Append(ctx, tx, model.Event{
			ProjectKey: &source.Project,
			Type:       "architecture.sync_failed",
			Actor:      SystemActor,
			Payload:    map[string]any{"repo": source.Repo, "branch": source.Branch, "error": message},
		})
		if err != nil {
			return model.ArchitectureSource{}, fmt.Errorf("append architecture.sync_failed: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return model.ArchitectureSource{}, fmt.Errorf("commit architecture failure record: %w", err)
	}
	logStoredCIChecksMap(mapWrite, mapMoved, mapAdded)
	if changed {
		i.events.Publish(event)
		flight.eventID = event.ID
	}
	return updated, nil
}
