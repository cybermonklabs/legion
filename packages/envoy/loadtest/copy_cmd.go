package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/loadtest/signin"
)

type copyOptions struct {
	CopyID            string
	ScrubOnly         bool
	FillSource        bool
	Multiple          int
	Baselines         copyBaselines
	MaxMultiple       int
	PrivateProjects   []string
	PublicProjects    string
	AcceptPrivate     *acceptedPrivateProjects
	OutDir            string
	RecoveryPoint     time.Time
	BuildStart        time.Time
	Accept            *acceptedDump
	WriteTargetsFrom  time.Time
	WriteTargetsTo    time.Time
	Candidates        int
	ScrubSeed         uint64
	CheckTargetOnly   bool
	ProxyAddress      string
	DeadlockTimeout   time.Duration
	WorkerProcesses   int
	CheckComplete     bool
	UpkeepCounted     bool
	MakeRankCopy      bool
	DropRankCopy      bool
	ProbeProjects     bool
	ProbeNonce        string
	ProbeVisibility   string
	CheckVisibility   string
	Rank              bool
	RankSide          string
	DeferReady        bool
	MarkReady         time.Time
	ServerURL         string
	TokenFile         string
	ServiceUser       string
	HTTPClient        *http.Client
	SkipMigrate       bool
	ImageMigrated     bool
	WriteDisplayTrees bool
	FileSearch        string
	StoredKeys        string
	AfterCopyFills    []string
	Probe             copyTargetProbe
	StopAfterSteps    int
	CountDump         bool
	SearchShardRows   int
	FillWorkers       int
	FillGraphs        bool
	TextShardBlocks   int64
	RowShardBlocks    int64
	VacuumFrom        int64
	TitleCheckAccept  []string
	EndBy             time.Time
	IndexAllowance    time.Duration
	WriteWorkers      int
	SetsAtOnce        int
	ServerCommit      string
	BuiltFrom         string

	TupleIndexMemoryGiB  int
	TupleIndexWorkers    int
	VectorIndexMemoryGiB int
	IndexBuilds          int
	InstanceTier         string
}

func copyDatabase(ctx context.Context, target copyTarget, opts copyOptions) (_ *copyRecord, err error) {
	if target == nil {
		return nil, errors.New("copyDatabase requires a non-nil target")
	}
	logger := newLogger("copy")

	var database *store.Store
	if existing := target.existingStore(); existing != nil {
		database, err = quietSearchWrites(ctx, existing)
	} else if opts.Probe == nil {
		if opts.WorkerProcesses != 0 {
			config, err := pgx.ParseConfig(target.targetDSN())
			if err != nil {
				return nil, fmt.Errorf("read the target's DSN: %w", err)
			}
			if err := awaitMaxWorkerProcesses(ctx, config, opts.WorkerProcesses, serverRestartWait); err != nil {
				return nil, err
			}
		}
		database, err = openCopyStore(ctx, target.targetDSN())
	}
	if err != nil {
		return nil, fmt.Errorf("open target database: %w", err)
	}
	if database != nil {
		defer database.Pool.Close()
	}

	probe := opts.Probe
	if probe == nil {
		probe = pgCopyProbe{pool: database.Pool}
	}

	targetInfo, err := target.guard(ctx, probe)
	if err != nil {
		return nil, err
	}
	logger.Printf("target guard passed: kind=%s instance=%s db=%s pg=%s",
		target.targetKind(), targetInfo.Instance, targetInfo.DatabaseName, targetInfo.PostgresVersion)

	if opts.CheckTargetOnly {
		if opts.DeadlockTimeout != 0 {
			if err := requireDeadlockTimeout(ctx, database.Pool, opts.DeadlockTimeout, deadlockTimeoutWait); err != nil {
				return nil, err
			}
		}
		if opts.ProxyAddress != "" {
			return nil, proveProxyInstance(ctx, target.targetDSN(), opts.ProxyAddress, logger)
		}
		return nil, nil
	}
	if database == nil {
		return nil, errors.New("copyDatabase cannot run past the guard without a database connection")
	}
	if err := requireEveryRow(ctx, database.Pool); err != nil {
		return nil, err
	}
	if opts.ImageMigrated && (opts.CheckComplete || opts.ProbeProjects || opts.ProbeVisibility != "" || opts.CheckVisibility != "" || opts.MakeRankCopy || opts.DropRankCopy) {
		if err := checkImageMigratedCopySchema(ctx, database.Pool, opts.AfterCopyFills); err != nil {
			return nil, err
		}
	}
	if opts.CheckComplete {
		if err := checkCopyComplete(ctx, database, opts.CopyID, logger); err != nil {
			return nil, err
		}
		progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
		if err := progress.requireOnlyCopy(ctx); err != nil {
			return nil, err
		}
		if err := progress.requireScrubIdentity(ctx, opts); err != nil {
			return nil, err
		}
		if opts.UpkeepCounted {
			if err := requireUpkeepCounted(ctx, database.Pool); err != nil {
				return nil, err
			}
		}
		_, err := requirePublicProjects(ctx, database, target, opts, time.Now(), logger)
		return nil, err
	}
	if opts.ProbeProjects {
		return runCopyProbeProjects(ctx, database, opts, logger)
	}
	if opts.ProbeVisibility != "" {
		return nil, switchProbeProjects(ctx, database.Pool, opts.ProbeVisibility, logger)
	}
	if opts.CheckVisibility != "" {
		return nil, checkCopyVisibility(ctx, database.Pool, opts.CheckVisibility)
	}
	if opts.Rank {
		return runCopyRank(ctx, database, opts, logger)
	}
	if !opts.MarkReady.IsZero() {
		rec, err := readCopyRecordFile(opts.OutDir)
		if err != nil {
			return nil, err
		}
		if opts.ImageMigrated || rec.ImageMigrated {
			if err := checkImageMigratedCopyLedger(ctx, database.Pool); err != nil {
				return nil, err
			}
			if err := requireCopyReadyBehavior(ctx, database.Pool, rec.CopyID); err != nil {
				return nil, err
			}
		}
		return runCopyMarkReady(opts, logger)
	}
	if opts.MakeRankCopy {
		if _, err := requirePublicProjects(ctx, database, target, opts, time.Now(), logger); err != nil {
			return nil, err
		}
	}
	if opts.MakeRankCopy || opts.DropRankCopy {
		database.Pool.Close()
		return nil, rankCopyDatabase(ctx, target.targetDSN(), targetInfo.DatabaseName, opts.MakeRankCopy, logger)
	}

	if err := requireIndexSessions(ctx, database.Pool, opts); err != nil {
		return nil, err
	}
	seed := opts.scrubSeed()
	source, err := readCopySource(ctx, database, target, opts.RecoveryPoint, opts.BuildStart, opts.Accept)
	if err != nil {
		return nil, err
	}
	if source.AcceptedPrivateProjects, err = requirePublicProjects(ctx, database, target, opts, time.Now(), logger); err != nil {
		return nil, err
	}

	progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
	if progress.copyID == "" {
		if progress.copyID, err = progress.defaultCopyID(ctx, source.SnapshotTime, opts); err != nil {
			return nil, err
		}
	}
	ctx, release, err := progress.holdDatabase(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { err = release(err) }()
	if err := refuseNewTables(ctx, database.Pool, target); err != nil {
		return nil, err
	}
	if err := progress.endMeaningVectorMoves(ctx, database, opts); err != nil {
		return nil, err
	}
	if opts.ImageMigrated {
		if err := checkImageMigratedCopyRun(ctx, progress, opts); err != nil {
			return nil, err
		}
		logger.Print("the image-migrated schema passed compatibility; the compiled migrations will not run")
	}
	if err := progress.ensure(ctx); err != nil {
		return nil, err
	}
	if err := progress.requireOnlyCopy(ctx); err != nil {
		return nil, err
	}
	if err := progress.requireScrubIdentity(ctx, opts); err != nil {
		return nil, err
	}
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		if rec.ImageMigrated != opts.ImageMigrated {
			return nil, errors.New("the saved copy's image_migrated mode differs from this invocation")
		}
		if rec.ImageMigrated && rec.WriteDisplayTrees != opts.WriteDisplayTrees {
			return nil, errors.New("the saved copy's write_display_trees mode differs from this invocation")
		}
		if err := rec.requireMultiple(opts); err != nil {
			return nil, err
		}
		if err := progress.refuseServedSinceScrub(ctx); err != nil {
			return nil, err
		}
		rec.Source.AcceptedPrivateProjects = source.AcceptedPrivateProjects
		logger.Printf("resuming copy %s from its saved census", rec.CopyID)
	}
	if !opts.SkipMigrate && !opts.ImageMigrated {
		if err := database.Migrate(ctx); err != nil {
			return nil, fmt.Errorf("migrate target database to head: %w", err)
		}
	}
	if !opts.ImageMigrated {
		failures, err := copyCatalogRuleFailures(ctx, database.Pool, false)
		if err != nil {
			return nil, err
		}
		names, err := copyTriggerNameFailures(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		failures = append(failures, names...)
		if len(failures) > 0 {
			return nil, fmt.Errorf("copy schema refused before writing:\n%s", strings.Join(failures, "\n"))
		}
	}
	fileSearch, err := copyFileSearch(ctx, database.Pool, opts.FileSearch)
	if err != nil {
		return nil, err
	}
	if rec != nil && rec.FileSearch != fileSearch {
		return nil, fmt.Errorf("the saved copy's file_search is %q and this invocation's is %q: go on with the saved one (-file-search)", rec.FileSearch, fileSearch)
	}
	logger.Printf("the rows of uploaded text files in search_items: %s", fileSearch)
	storedKeys, err := copyStoredKeys(ctx, database.Pool, opts.StoredKeys)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		// Only the multiply uses the value, so a copy that ended after its scrub takes the one of this run.
		if saved := cmp.Or(rec.StoredKeys, copyStoredKeysEmpty); rec.Multiple > 0 && saved != storedKeys {
			return nil, fmt.Errorf("the saved copy's stored_keys is %q and this invocation's is %q: go on with the saved one (-stored-keys)", saved, storedKeys)
		}
		rec.StoredKeys = storedKeys
		begun, err := progress.done(ctx, copyStepKeyFill, "", 0)
		if err != nil {
			return nil, err
		}
		if begun && !rec.carriesKeys() {
			return nil, fmt.Errorf("-fill-source has begun to write the stored keys of copy %q, so each replica takes its source's: go on with -stored-keys %s", rec.CopyID, copyStoredKeysCarry)
		}
		if !opts.ScrubOnly {
			if err := (&copyMultiplier{db: database, progress: progress, rec: rec}).refuseUnfilledRestore(ctx); err != nil {
				return nil, err
			}
		}
	}
	logger.Printf("the stored keys of row security: %s", storedKeys)
	counts, err := progress.requireDumpCounts(ctx, opts, rec, logger)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		amiss, err := keyTriggersAmiss(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		if amiss != "" {
			return nil, fmt.Errorf("the source has the key triggers %s off or in another mode than the normal one: the copy turns those triggers off and ends with each on in the normal mode, "+
				"so it copies nothing until each is in that mode (alter table ... enable trigger ...)", amiss)
		}
		keyed, err := keyTriggerTables(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		// A table with a key trigger passes whole, though none sets error_author of comment_deliveries and
		// message_deliveries, suggested_project_key of write_suggestions, or source_rule_required and
		// words_unread of events: the scrub empties a value there as well.
		filled, err := copyFilledColumns(ctx, database.Pool, keyed)
		if err != nil {
			return nil, err
		}
		if len(filled) > 0 {
			return nil, fmt.Errorf("the source holds values in %s, columns that the copy expects no server to fill (copyEmptyColumns): it reads none of them, "+
				"so it copies nothing until each has a class in its table's rule", strings.Join(filled, ", "))
		}
		direct, err := copyDirectComments(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		if direct > 0 {
			return nil, fmt.Errorf("the source holds %d comments with a direct_session_id or a broadcast_id: the copy expects no server to write one, and its rules would keep the text of a private conversation, "+
				"so it copies nothing until they say who may read such a comment", direct)
		}
		end, err := copyDataEnd(ctx, database.Pool, source)
		if err != nil {
			return nil, err
		}
		rec, err = runCopyCensus(ctx, database.Pool, end, opts.WriteTargetsFrom, opts.WriteTargetsTo, targetInfo)
		if err != nil {
			return nil, fmt.Errorf("census: %w", err)
		}
		rec.Source = source
		rec.DumpCounts = counts
		rec.ImageMigrated = opts.ImageMigrated
		rec.WriteDisplayTrees = opts.ImageMigrated && opts.WriteDisplayTrees
		rec.FileSearch = fileSearch
		rec.StoredKeys = storedKeys
		openChecks, err := countOpenChecks(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		rec.MultipleRule = copyMultipleRule{
			SourceCounts: copySourceCounts(rec, func(k copyKindCount) int64 { return k.Clone }, openChecks),
		}
		if err := rec.chooseMultiple(opts); err != nil {
			return nil, err
		}
		rec.CopyID = progress.copyID
		rec.TimeShiftSeconds = rec.StartedAt.Sub(rec.Clone.RecoveryPoint).Seconds()
		if rec.ProjectSpans, err = readProjectSpans(ctx, database.Pool); err != nil {
			return nil, err
		}
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
	} else if rec.Multiple == 0 && !opts.ScrubOnly {
		if err := rec.multiplyScrubbed(opts, targetInfo); err != nil {
			return nil, err
		}
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
	}
	logCopyMultiple(logger, rec)

	if err := setServerRoleLimit(ctx, database.Pool); err != nil {
		return nil, err
	}
	reserved, err := copyNodesReservedAmiss(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	if len(reserved) > 0 {
		return nil, fmt.Errorf("the source holds author-only graph nodes of kinds that the server reserves for no author: %s; "+
			"the copy's rules do not find their words in every table, so it copies nothing while one is held", strings.Join(reserved, ", "))
	}

	scrubbed, err := progress.done(ctx, copyStepScrub, "", 0)
	if err != nil {
		return nil, err
	}
	if err := saveOwedQueues(ctx, database.Pool, progress, scrubbed); err != nil {
		return nil, err
	}
	if !scrubbed {
		if err := checkCopyJSON(ctx, database.Pool); err != nil {
			return nil, err
		}
		if err := progress.recordBuild(ctx, rec, &rec.Builds.Scrub, opts.BuiltFrom); err != nil {
			return nil, err
		}
		checkpoint := &copyScrubCheckpoint{progress: progress, record: rec}
		pending, err := checkpoint.pending(ctx)
		if err != nil {
			return nil, err
		}
		if pending == nil {
			if existing, err := readCopyRecordFile(opts.OutDir); err == nil {
				rec.Largest = existing.Largest
			}
		}
		if err := progress.saveScrubIdentity(ctx, opts); err != nil {
			return nil, err
		}
		if _, _, err := scrubPrivateData(ctx, database, opts.PrivateProjects, seed, checkpoint); err != nil {
			return nil, fmt.Errorf("scrub private text: %w", err)
		}
		if err := checkpoint.complete(ctx); err != nil {
			return nil, err
		}
		logger.Printf("scrubbed private text for projects=%v", rec.PrivateProjects)
		lines, err := privateCodeOwnerLines(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		logger.Printf("the private repositories' code owners files hold these numbers of lines: %v", lines)
	}
	if opts.ImageMigrated && rec.SearchSources == nil {
		started, err := progress.done(ctx, copyStepMaps, "", 0)
		if err != nil {
			return nil, err
		}
		if started {
			return nil, errors.New("the image-migrated copy has started multiplying without a saved five-kind search source snapshot")
		}
		rec.SearchSources, err = copySearchExpectedCounts(ctx, database.Pool, rec.FileSearch == copyFileSearchAll)
		if err != nil {
			return nil, fmt.Errorf("count eligible search source rows: %w", err)
		}
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
	}
	if scrubbed && len(rec.Largest.Clone) == 0 {
		// A ranking from before the scrub still names private keys, and stands in a file with no copy id.
		if existing, err := readCopyRecordFile(opts.OutDir); err == nil && existing.CopyID == rec.CopyID {
			rec.Largest = existing.Largest
		}
	}
	if opts.ImageMigrated {
		if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
			return nil, err
		}
	}
	if opts.OutDir != "" {
		censusPath, err := writeCensusMarkdownFile(opts.OutDir, rec)
		if err != nil {
			return nil, err
		}
		logger.Printf("wrote census markdown: %s", censusPath)
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	masking := &copyMultiplier{db: database, progress: progress, rec: rec, meta: meta, writeWorkers: cmp.Or(opts.WriteWorkers, copyWriteWorkers)}
	if err := masking.maskSessions(ctx, logger, opts.TitleCheckAccept); err != nil {
		return nil, err
	}
	if opts.ScrubOnly {
		if err := masking.renewStatistics(ctx, copyStepScrubStatistics, logger); err != nil {
			return nil, err
		}
		if err := progress.recordScrubServer(ctx); err != nil {
			return nil, err
		}
		if opts.FillSource {
			if opts.StopAfterSteps > 0 {
				masking.stopper = &copyStopper{left: opts.StopAfterSteps}
			}
			if err := masking.fillScrubbed(ctx, logger, opts); err != nil {
				return nil, fmt.Errorf("fill the scrubbed source (the same command goes on from there): %w", err)
			}
			if err := masking.renewStatistics(ctx, copyStepScrubStatistics, logger); err != nil {
				return nil, err
			}
		}
		logCopyBuilds(logger, rec)
		if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
			return nil, err
		}
		if err := refuseDatabasesBeside(ctx, probe, targetInfo.DatabaseName); err != nil {
			return nil, err
		}
		logger.Printf("copy %s ended after its scrub; %s. Go on with it, on this database, on a copy of its disk or on a restore of its dump, with -copy-id %s and -multiple N; no server runs on it before that multiply ends",
			rec.CopyID, copyScrubOnlyPrivacy, rec.CopyID)
		return rec, nil
	}

	multiplied, err := progress.done(ctx, copyStepStatistics, "", 0)
	if err != nil {
		return nil, err
	}
	if !multiplied {
		if err := progress.recordBuild(ctx, rec, &rec.Builds.Multiply, opts.BuiltFrom); err != nil {
			return nil, err
		}
	}
	logCopyBuilds(logger, rec)
	if err := multiplyCopy(ctx, database, rec, opts, progress); err != nil {
		return nil, fmt.Errorf("multiply: %w", err)
	}
	if opts.ImageMigrated {
		if err := checkCopyRequiredBehavior(ctx, database.Pool); err != nil {
			return nil, fmt.Errorf("the multiply ended: %w", err)
		}
	}
	if err := countCopySide(ctx, database.Pool, rec); err != nil {
		return nil, err
	}
	if err := countCopySearchWindows(ctx, database.Pool, rec); err != nil {
		return nil, err
	}
	openChecks, err := countOpenChecks(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	rec.MultipleRule.CopyCounts = copySourceCounts(rec, func(k copyKindCount) int64 { return k.Copy }, openChecks)
	logger.Printf("multiplied the clone by %d", rec.Multiple)
	logCopyMultiple(logger, rec)
	if err := checkCopyFloors(rec.MultipleRule); err != nil {
		return nil, err
	}

	rec.FinishedAt = time.Now().UTC()
	if err := database.Pool.QueryRow(ctx, `select pg_database_size(current_database())::bigint`).Scan(&rec.Disk.DatabaseBytes); err != nil {
		return nil, fmt.Errorf("read final database size: %w", err)
	}

	if existing, err := readCopyRecordFile(opts.OutDir); err == nil && existing != nil {
		rec.Probe, rec.Checks, rec.ReadyAt = existing.Probe, existing.Checks, existing.ReadyAt
	}
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

// copyDatabaseLock is the advisory lock that a copy holds on its database. No copy waits for it, so it
// closes no cycle with the locks that the copy's own steps wait for.
const copyDatabaseLock int64 = 0x4C4F4144434F5059

// holdDatabase takes the database for this copy alone, or refuses at once and names the session that
// holds it. A copy saves its census long after it has looked for another's, so of two that run
// together each could find none.
//
// The lock is on a session of its own that runs nothing else: Postgres finds the end of a killed
// process there at once and that of a lost machine by the keepalives, and the server's idle timeout
// does not end it. A copy whose session ends before its release is cancelled, since from then on
// another could start. The release gives the lock back itself, since Postgres can end a session
// after its Close has returned.
func (p copyProgress) holdDatabase(ctx context.Context) (held context.Context, release func(error) error, err error) {
	conn, err := p.pool.Dedicated(ctx, "loadgen-copy "+p.copyID)
	if err != nil {
		return nil, nil, fmt.Errorf("open the session that holds the database for copy %q: %w", p.copyID, err)
	}
	leave := func() {
		leaving, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_, _ = conn.Exec(leaving, `select pg_advisory_unlock_all()`)
		_ = conn.Close(leaving)
	}
	var taken bool
	_, err = conn.Exec(ctx, `set idle_session_timeout = 0; set tcp_keepalives_idle = 60; set tcp_keepalives_interval = 10; set tcp_keepalives_count = 6`)
	if err == nil {
		err = conn.QueryRow(ctx, `select pg_try_advisory_lock($1)`, copyDatabaseLock).Scan(&taken)
	}
	if err == nil && !taken {
		err = p.heldByAnother(ctx)
	}
	if err != nil {
		leave()
		return nil, nil, fmt.Errorf("hold the database for copy %q: %w", p.copyID, err)
	}
	held, cancel := context.WithCancel(ctx)
	watched := make(chan struct{})
	var lost error
	go func() {
		defer close(watched)
		if _, err := conn.WaitForNotification(held); conn.IsClosed() {
			lost = fmt.Errorf("copy %q stopped, since the session that held its database ended and another copy could start: go on with the same -copy-id: %w", p.copyID, err)
			cancel()
		}
	}()
	return held, func(err error) error {
		cancel()
		<-watched
		leave()
		if lost != nil {
			return errors.Join(lost, err)
		}
		return err
	}, nil
}

func (p copyProgress) heldByAnother(ctx context.Context) error {
	var holder string
	if err := p.pool.QueryRow(ctx, `select coalesce(max(concat_ws(', ', a.application_name, 'session ' || a.pid,
			'since ' || to_char(a.backend_start at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'))), 'its session has just ended')
		from pg_locks l join pg_stat_activity a using (pid)
		where l.locktype = 'advisory' and l.granted and a.datname = current_database()
			and l.objsubid = 1 and (l.classid::bigint << 32 | l.objid::bigint) = $1`, copyDatabaseLock).Scan(&holder); err != nil {
		return fmt.Errorf("another copy command holds it; read which: %w", err)
	}
	return fmt.Errorf("another copy command holds it (%s), and only one at a time may work on a database: wait until that one ends, or stop it, then start again", holder)
}

// requireOnlyCopy refuses a database that holds the census of another copy id. Up to the scrub's
// first saved step the rows are still the source's: a second id could count and scrub them, and the
// first could then not go on. After that step no second id can go on (requireScrubIdentity).
func (p copyProgress) requireOnlyCopy(ctx context.Context) error {
	var held []string
	if err := p.pool.QueryRow(ctx, `select coalesce(array_agg(copy_id order by copy_id), '{}')
		from public.loadtest_copy_progress where step = $1`, copyStepCensus).Scan(&held); err != nil {
		return fmt.Errorf("read which copies the database holds: %w", err)
	}
	if len(held) == 0 || len(held) == 1 && held[0] == p.copyID {
		return nil
	}
	next := "restore the dump afresh and copy it under a new copy id"
	if len(held) == 1 {
		next = fmt.Sprintf("go on with -copy-id %q, or %s", held[0], next)
	}
	return fmt.Errorf("copy %q: this database already holds the census of copy %s, and one copy id alone can count and scrub a database, since the names that a scrub replaced cannot be classified again: %s",
		p.copyID, strings.Join(held, " and of copy "), next)
}

func setServerRoleLimit(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, fmt.Sprintf(`do $$
	begin
		if exists (select from public.schema_migrations where version = 20261224031500) then
			execute format('alter role %%I in database %%I set statement_timeout = %%L', current_user, current_database(), '%dms');
		end if;
	end
	$$`, store.RoleStatementTimeout.Milliseconds()))
	if err != nil {
		return fmt.Errorf("give the server's role its statement_timeout: %w", err)
	}
	return nil
}

var copyOwnTables = []string{"loadtest_copy_progress", "loadtest_doc_update_commits", "loadtest_event_commits", "loadtest_mix_edit_sources", "loadtest_replay_anchors", "loadtest_replay_ids"}

// copyDirectComments counts the comments of a direct conversation with a session and those that a
// broadcast made. The schema admits them one release before a server writes one. Such a comment can name no
// issue and no document, and each rule that reads who may see a comment takes that one for public.
func copyDirectComments(ctx context.Context, pool *store.Pool) (int64, error) {
	var admitted bool
	if err := pool.QueryRow(ctx, `select exists (select from pg_attribute
		where attrelid = 'public.comments'::regclass and attname = 'direct_session_id' and not attisdropped)`).Scan(&admitted); err != nil {
		return 0, fmt.Errorf("read whether a comment can belong to a session: %w", err)
	}
	if !admitted {
		return 0, nil
	}
	var direct int64
	if err := pool.QueryRow(ctx, `select count(*) from comments where direct_session_id is not null or broadcast_id is not null`).Scan(&direct); err != nil {
		return 0, fmt.Errorf("count the comments of direct conversations and broadcasts: %w", err)
	}
	return direct, nil
}

func copyNodesReservedAmiss(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `select kind, id from graph_nodes where visibility = '`+graphstore.VisibilityAuthor+`'`)
	if err != nil {
		return nil, fmt.Errorf("read the author-only graph nodes: %w", err)
	}
	counts := map[string]int{}
	var kind, id string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id}, func() error {
		var refused *graphstore.VisibilityNotAdmittedError
		if errors.As(graphstore.CheckVisibilityAdmitted(kind, id, graphstore.VisibilityAuthor), &refused) {
			counts[refused.Kind]++
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the author-only graph nodes: %w", err)
	}
	var reserved []string
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		reserved = append(reserved, fmt.Sprintf("%s (%d)", kind, counts[kind]))
	}
	return reserved, nil
}

func runCopyProbeProjects(ctx context.Context, database *store.Store, opts copyOptions, logger *log.Logger) (*copyRecord, error) {
	rec, err := loadOrNewCopyRecord(opts.OutDir)
	if err != nil {
		return nil, err
	}
	header, client, err := copyServer(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := writeProbeProjects(ctx, database, rec, client, opts.ServerURL, header, opts.ProbeNonce); err != nil {
		return nil, fmt.Errorf("probe projects: %w", err)
	}
	logger.Printf("wrote probe projects %v (nonce=%s, expectations=%d)", rec.Probe.Projects, rec.Probe.Nonce, len(rec.Probe.Expected))
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

func runCopyRank(ctx context.Context, database *store.Store, opts copyOptions, logger *log.Logger) (*copyRecord, error) {
	rec, err := loadOrNewCopyRecord(opts.OutDir)
	if err != nil {
		return nil, err
	}
	if opts.ImageMigrated || rec.ImageMigrated {
		if err := checkImageMigratedCopyLedger(ctx, database.Pool); err != nil {
			return nil, err
		}
	}
	header, client, err := copyServer(ctx, opts)
	if err != nil {
		return nil, err
	}
	candidates := opts.Candidates
	if candidates <= 0 {
		candidates = copyDefaultCandidates
	}
	read := httpAnswerReader(client, opts.ServerURL, header)
	side := strings.ToLower(strings.TrimSpace(opts.RankSide))
	if side == "" || side == "auto" {
		if rec.Multiple > 0 && len(rec.ProjectSpans) > 0 && (len(rec.Largest.Clone) > 0 || (len(rec.Kinds) > 0 && rec.Kinds[0].Copy > 0)) {
			side = "copy"
		} else {
			side = "clone"
		}
	}
	switch side {
	case "clone":
		if err := rankCloneLargest(ctx, database.Pool, rec, candidates, read); err != nil {
			return nil, fmt.Errorf("rank clone largest: %w", err)
		}
		logger.Printf("ranked %d clone largest issues (candidates=%d)", len(rec.Largest.Clone), candidates)
	case "copy":
		if opts.ImageMigrated || rec.ImageMigrated {
			if err := requireCopyReadyBehavior(ctx, database.Pool, rec.CopyID); err != nil {
				return nil, err
			}
		}
		if len(rec.ProjectSpans) == 0 {
			return nil, errors.New("rank copy requires project_spans in copy.json (run loadgen copy first)")
		}
		if err := rankCopyLargest(ctx, database.Pool, rec, candidates, read); err != nil {
			return nil, fmt.Errorf("rank copy largest: %w", err)
		}
		logger.Printf("ranked %d copy largest issues (candidates=%d)", len(rec.Largest.Copy), candidates)
		largest := copyCheckResultOf(checkCopyLargest(rec))
		sizes := copyCheckResultOf(checkCopySizes(rec))
		rec.Checks = &copyChecks{Largest: largest, Sizes: sizes}
		logger.Printf("c-copy largest verdict: %s", largest.verdict())
		logger.Printf("c-copy sizes verdict: %s", sizes.verdict())
		if !opts.DeferReady {
			rec.markReady(time.Now().UTC())
		}
		logCopyTimes(logger, rec)
	default:
		return nil, fmt.Errorf("unsupported -rank-side %q: must be auto, clone, or copy", opts.RankSide)
	}
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	if err := writeCopySteps(ctx, database.Pool, opts.OutDir, rec.CopyID, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

func runCopyMarkReady(opts copyOptions, logger *log.Logger) (*copyRecord, error) {
	rec, err := readCopyRecordFile(opts.OutDir)
	if err != nil {
		return nil, fmt.Errorf("-mark-ready reads the copy's copy.json: %w", err)
	}
	if err := rec.setReady(opts.MarkReady); err != nil {
		return nil, err
	}
	logCopyTimes(logger, rec)
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

func copyServiceHeader(ctx context.Context, tokenFile, serviceUser, serverURL string) (http.Header, error) {
	h := http.Header{}
	if strings.TrimSpace(tokenFile) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(tokenFile))
		if err != nil {
			return nil, fmt.Errorf("read -token-file %s: %w", tokenFile, err)
		}
		tok := strings.TrimSpace(string(raw))
		if tok == "" {
			return nil, fmt.Errorf("-token-file %s is empty", tokenFile)
		}
		h.Set("Authorization", "Bearer "+tok)
		return h, nil
	}
	user := strings.TrimSpace(serviceUser)
	if user == "" {
		user = copyDefaultServiceUser
	}
	return personHeader(ctx, serverURL, user)
}

func copyServer(ctx context.Context, opts copyOptions) (http.Header, *http.Client, error) {
	header, err := copyServiceHeader(ctx, opts.TokenFile, opts.ServiceUser, opts.ServerURL)
	if err != nil {
		return nil, nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return header, client, nil
}

func saveCopyRecord(outDir string, rec *copyRecord, logger *log.Logger) error {
	if strings.TrimSpace(outDir) == "" {
		return nil
	}
	if err := writeCopyRecordFile(outDir, rec); err != nil {
		return err
	}
	logger.Printf("wrote %s", filepath.Join(outDir, copyRecordFile))
	return nil
}

func readCopyRecordFile(outDir string) (*copyRecord, error) {
	if strings.TrimSpace(outDir) == "" {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(outDir, copyRecordFile))
	if err != nil {
		return nil, err
	}
	var rec copyRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode %s: %w", filepath.Join(outDir, copyRecordFile), err)
	}
	return &rec, nil
}

func loadOrNewCopyRecord(outDir string) (*copyRecord, error) {
	rec, err := readCopyRecordFile(outDir)
	if err == nil {
		if rec.Schema == 0 {
			rec.Schema = copySchema
		}
		return rec, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return &copyRecord{Schema: copySchema}, nil
}

func writeCopyRecordFile(outDir string, rec *copyRecord) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("create output dir %s: %w", outDir, err)
	}
	encoded, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal %s: %w", copyRecordFile, err)
	}
	encoded = append(encoded, '\n')
	path := filepath.Join(outDir, copyRecordFile)
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

type copyCLIConfig struct {
	dsnFile           string
	target            string
	checkTarget       bool
	restoreCreate     bool
	proxyAddress      string
	deadlockTimeout   time.Duration
	workerProcesses   int
	checkComplete     bool
	upkeepCounted     bool
	makeRankCopy      bool
	dropRankCopy      bool
	instance          string
	prodAddress       string
	instancePrefix    string
	namespace         string
	pgService         string
	serviceRun        string
	lockRun           string
	multiple          int
	baselineDocuments int64
	baselineComments  int64
	baselineAsks      int64
	maxMultiple       int
	privateProjects   string
	publicProjects    string
	outDir            string
	recoveryPoint     string
	buildStart        string
	writeTargetsDay   string
	writeTargetsFrom  string
	writeTargetsTo    string
	copyID            string
	scrubOnly         bool
	fillSource        bool
	candidates        int
	scrubSeed         uint64
	probeProjects     bool
	probeNonce        string
	probeVisibility   string
	checkVisibility   string
	rank              bool
	rankSide          string
	deferReady        bool
	markReady         string
	serverURL         string
	tokenFile         string
	serviceUser       string
	imageMigrated     bool
	writeDisplayTrees bool
	fileSearch        string
	storedKeys        string
	afterCopyFills    []string
	titleCheckAccept  string
	endBy             string
	indexAllowance    time.Duration
	writeWorkers      int
	setsAtOnce        int
	serverCommit      string
	tupleIndexMemory  int
	tupleIndexWorkers int
	vectorIndexMemory int
	indexBuilds       int
	instanceTier      string
}

func copyTargetFlags(fs *flag.FlagSet, cfg *copyCLIConfig, target string) {
	required := ""
	if target == "" {
		required = " (required)"
	}
	fs.StringVar(&cfg.target, "target", target, "guarded copy target: cloudsql or incluster"+required)
	fs.StringVar(&cfg.instance, "instance", "", "Cloud SQL instance name (required for -target cloudsql)")
	fs.StringVar(&cfg.prodAddress, "prod-address", "", "production Cloud SQL IP address the guard must refuse as the DSN host (required for -target cloudsql)")
	fs.StringVar(&cfg.instancePrefix, "instance-prefix", "", "required Cloud SQL instance name prefix (required for -target cloudsql)")
	fs.StringVar(&cfg.namespace, "namespace", "", "Kubernetes namespace of the copy's Postgres Service (required for -target incluster)")
	fs.StringVar(&cfg.pgService, "pg-service", copyDefaultPGService, "Postgres Service name in -namespace (for -target incluster)")
	fs.StringVar(&cfg.serviceRun, "service-run", "", "the dispatch-loadtest/run label of -pg-service, as the caller read it from Kubernetes, with -lock-run (for -target incluster from a pod that mounts no ServiceAccount token; with neither, the guard reads both through the pod's own token)")
	fs.StringVar(&cfg.lockRun, "lock-run", "", "the run id of ConfigMap dispatch-loadtest-lock in -namespace, as the caller read it from Kubernetes, with -service-run")
}

func newCopyFlagSet(cfg *copyCLIConfig) *flag.FlagSet {
	fs := newCommandFlagSet("copy", "-dsn-file <file> -target cloudsql|incluster [flags]", `Prepares a scratch Dispatch database, never production. Each mode runs the target guard:
  -check-target    Verify the target without writing.
  -check-complete  Check without writing the progress records for -copy-id, that the database holds
                   no other copy's census, and that this build's privacy rules, -scrub-seed and,
                   where given, -private-projects scrubbed it. On production's data it also checks
                   -public-projects, as -make-rank-copy and the multiply do; each of them lets the
                   projects that -accept-private-projects lists pass, and takes the same list. With
                   -upkeep-counted it also refuses a database that still owes the search upkeep's
                   first count.
  -make-rank-copy  Make the ranking copy, dispatch_rank, a file copy of the target on its server.
  -drop-rank-copy  Drop the ranking copy.
  Default          Multiply the source by -multiple, or by the smallest whole multiple at which
                   every kind reaches ten times its count of 2026-12-01 (-multiple 0), and
                   replace text in -private-projects. Print the source's snapshot time, the
                   start of the copy's build, each kind's count in the source and the copy
                   beside its floor, and the multiple. Write copy.json and a
                   census-<recovery point>.md under -out. At the end of the scrub, sample the
                   source's session titles and origin directories, mask the sessions' titles and
                   places and the names of groups and tokens in every project's rows, count the
                   sample in every column, and stop at a column holding one, unless
                   -title-check-accept names it. Then fill the keys of row security in the
                   source's rows, unless -stored-keys is empty. The HNSW indexes of embeddings and, at a
                   multiple above 1, those of the partitions of meaning_vectors, the secondary
                   indexes of graph_tuples and the text index of search_text_versions are dropped
                   before the shift and built after the last replica, -index-builds at once, from the
                   definitions the drop recorded; the copy refuses to end where one differs or is not
                   valid. Log each
                   replica's time and each index build's; with -end-by, stop before the next
                   replica once the replicas left, each as long as the last or, with
                   -sets-at-once above 1, at the pace of all that is written, and
                   -index-allowance would end the multiply after that time, and log before each
                   index build when the builds left, judged by their sizes, end. After the
                   last replica, rebuild each key that holds a row's number, write the display tree
                   of every text, the rows of search_items and its indexes, and vacuum each large
                   table; -index-allowance covers these too. A copy run again under its -copy-id
                   repeats no replica table and no index build that ended.
  -scrub-only      Do the default's work up to the end of the scrub and its checks, and stop before a
                   multiple is chosen. Then each copy of the database's disk, and each restore of
                   its dump, can take its own: run the copy again there with the same -copy-id and
                   -multiple N, 1 or more, once. That run counts the time shift from its own start.
                   Finish every copy this way before a server runs on it. The scrub's last step masks
                   the sessions' words and runs the title check, so give -title-check-accept to this
                   run. The disk still holds old row versions, index pages and log from before the
                   scrub, so keep it and each copy of it as closed as the source's dump. A dump of the
                   scrubbed database carries none of them.
  -scrub-only -fill-source
                   After the scrub, end the source's fills of meaning_vectors and, unless -stored-keys
                   is empty, of the keys of row security, so that a dump taken then carries them. Run
                   on a copy that -scrub-only ended, it does only what is missing. A restore of the
                   dump of a scrubbed copy whose fills have not ended is refused with -multiple.
  -probe-projects  Create the probe projects, public, through Dispatch and record expected counts in
                   copy.json.
  -probe-visibility private|public
                   Make both probe projects private, for a window with the access probe, or public,
                   for every other, and print what each is. A copy that lacks either is refused, and
                   no other project changes. Dispatch reads it on every request, so it needs no
                   restart.
  -check-visibility private|public
                   Refuse, without writing, a copy unfit for a window: private, one whose probe
                   projects are not both private; public, one that holds any private project or any whose
                   switch to private stands, each of which it names, or any limited member
                   (people.member_kind restricted), whom it counts.
  -rank            Rank the largest issues through Dispatch and update copy.json. The copy's
                   ranking (-rank-side copy) ends the copy's build: it records the time the copy
                   is ready in copy.json's ready_at, once, and prints it with the other two times;
                   with -defer-ready, for a build that goes on past it, it leaves ready_at unwritten.
  -mark-ready      Write T into copy.json's ready_at under -out as the time the copy is ready, at the
                   end of a build that went on past its ranking; a ready_at already written is
                   refused, naming it.

The source is the dump loadgen restore loaded into the target, whose snapshot and build start (the
restore's start) the restore recorded; a target no restore loaded is a seed, or a database outside
the pod for -target cloudsql, whose snapshot -recovery-point gives (required there) and whose build
start, its creation, -build-start gives (required for -target cloudsql; a seed's is its snapshot).
The copy refuses a build that starts more than 24 hours after its source's snapshot, unless
-accept-dump names that snapshot or the restore that loaded the dump took it so; a table without a copy
rule or a column its rule does not classify; and a copy whose chosen multiple leaves a kind below
its floor. The live catalog is checked after migrations and before the census on every run.

No message quotes a row: sha256: and 8 digits stand for a text, the start of its SHA-256. The database
finds it with left(encode(sha256(convert_to(<column>, 'UTF8')), 'hex'), 8) = '<the 8 digits>'.

Use -dsn-file for the database credential. The in-cluster guard reads the Postgres Service's run
label and the lock's run id through the pod's ServiceAccount (KUBERNETES_SERVICE_HOST and
KUBERNETES_SERVICE_PORT), or takes them from -service-run and -lock-run in a pod that mounts no
token, as the run's runner pod does.
copy.json records the copy's identity, source, multiple and its rule, size and preparation results.
`)
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	copyTargetFlags(fs, cfg, "cloudsql")
	fs.BoolVar(&cfg.checkTarget, "check-target", false, "run only the target guard and exit without writing")
	fs.BoolVar(&cfg.restoreCreate, "restore-create", false, "the restore's create step on a new scratch instance, with -check-target and -target cloudsql alone: the guard also takes postgres as the current database, on an instance that holds no dispatch database")
	fs.StringVar(&cfg.proxyAddress, "proxy-address", "", "with -check-target and -target cloudsql alone: the HOST:PORT where Google's Cloud SQL Auth Proxy listens for the run's load, which the guard refuses, naming both, unless the DSN's login reaches there the server that the DSN's own address reaches: the same postmaster's start time, and the direct session among its own")
	fs.IntVar(&cfg.workerProcesses, "max-worker-processes", 0, "with -check-target and -target cloudsql alone: the max_worker_processes that the server must run with. Its change restarts the server, so the guard waits up to five minutes for a server that answers with it")
	fs.DurationVar(&cfg.deadlockTimeout, "deadlock-timeout", 0, "with -check-target and -target cloudsql alone: the deadlock_timeout that the server must run with, for which the guard waits up to a minute")
	fs.BoolVar(&cfg.checkComplete, "check-complete", false, "run only the completeness check of -copy-id's public.loadtest_copy_progress rows and exit without writing")
	fs.BoolVar(&cfg.upkeepCounted, "upkeep-counted", false, "with -check-complete: also refuse a database on which the search upkeep's first count has not ended, for a copy that was made ready before")
	fs.BoolVar(&cfg.makeRankCopy, "make-rank-copy", false, "make the ranking copy dispatch_rank from the target, after dropping any left there")
	fs.BoolVar(&cfg.dropRankCopy, "drop-rank-copy", false, "drop the ranking copy dispatch_rank")
	fs.BoolVar(&cfg.imageMigrated, "image-migrated", false, "the Dispatch image already migrated this database: check its supported schema without running the load generator's compiled migrations")
	fs.BoolVar(&cfg.writeDisplayTrees, "write-display-trees", false, "with -image-migrated: opt in to building display trees with the load generator's parser; ordinary copies always build them")
	fs.StringVar(&cfg.fileSearch, "file-search", copyFileSearchAll, "the rows of uploaded text files in search_items, as a server with that DISPATCH_FILE_SEARCH writes them: all, or off for none; a schema whose server cannot search files gets none")
	fs.StringVar(&cfg.storedKeys, "stored-keys", copyStoredKeysCarry, "the keys of row security in the copy's rows: carry to have the server's own fill write them once, before the first replica, and give each replica its source's, or empty to leave them to a server; a schema without key_fills gets none")
	fs.Func("after-copy-fill", "a harness fill preparation will run after the multiply; search_items is required with -image-migrated", func(name string) error {
		if name != "search_items" {
			return fmt.Errorf("-after-copy-fill %q is unknown; the supported fill is search_items", name)
		}
		if slices.Contains(cfg.afterCopyFills, name) {
			return fmt.Errorf("-after-copy-fill %s was given twice", name)
		}
		cfg.afterCopyFills = append(cfg.afterCopyFills, name)
		return nil
	})
	fs.BoolVar(&cfg.scrubOnly, "scrub-only", false, "end the copy after its scrub, before its multiple is chosen; a later run with the same -copy-id and -multiple N goes on with it")
	fs.BoolVar(&cfg.fillSource, "fill-source", false, "with -scrub-only, end the fills of the source's meaning vectors and stored keys after the scrub, so that a dump of the scrubbed copy carries them")
	fs.IntVar(&cfg.multiple, "multiple", 0, "corpus multiple m (>= 1), or 0 for the smallest at which every kind reaches its floor, which needs the three -baseline- flags")
	fs.Int64Var(&cfg.baselineDocuments, "baseline-documents", 0, "documents created on or before 2026-12-01, read from production (130089 in dispatch://INFRA-7159/comment/e1bbd56e-5abe-4fe7-809a-47fd737d8dab); the floor of documents is ten times it (required with -multiple 0)")
	fs.Int64Var(&cfg.baselineComments, "baseline-comments", 0, "comments created on or before 2026-12-01, read from production (268870 in that read); the floor of comments is ten times it (required with -multiple 0)")
	fs.Int64Var(&cfg.baselineAsks, "baseline-asks", 0, "asks created on or before 2026-12-01, read from production (13293 in that read); the floor of asks is ten times it (required with -multiple 0)")
	fs.IntVar(&cfg.maxMultiple, "max-multiple", 0, "the largest multiple the target's disk was sized for; a larger chosen multiple is refused before anything is written (0: no bound)")
	fs.StringVar(&cfg.privateProjects, "private-projects", "", "comma-separated keys of the projects to scrub beside those that are private in the database or whose switch to private stands there, or 'none' for no other (required), which alone is taken on production's data")
	fs.StringVar(&cfg.publicProjects, "public-projects", "", "the projects that are public in production, as public-projects.sql prints them, read in the last 24 hours (required for the multiply, -make-rank-copy and -check-complete on production's data: a dump, or a database outside the pod that no restore loaded). A project of the copy that is missing from it is refused, by number alone. A copy of a made-up seed needs none")
	acceptPrivateFlags(fs)
	fs.StringVar(&cfg.outDir, "out", "", "output directory for copy.json and census-<recovery point>.md (required)")
	fs.StringVar(&cfg.recoveryPoint, "recovery-point", "", "snapshot time of a source no restore loaded, RFC3339 UTC (required there); a restored dump's own snapshot otherwise")
	fs.StringVar(&cfg.buildStart, "build-start", "", "start of the copy's build on a source no restore loaded, the database's creation, RFC3339 UTC (required for -target cloudsql; a seed's snapshot by default); a restored dump's restore start otherwise")
	acceptDumpFlags(fs)
	fs.StringVar(&cfg.writeTargetsDay, "write-targets-day", "", "UTC day (YYYY-MM-DD) for census write_targets")
	fs.StringVar(&cfg.writeTargetsFrom, "write-targets-from", "", "start of write_targets window in RFC3339 UTC (inclusive)")
	fs.StringVar(&cfg.writeTargetsTo, "write-targets-to", "", "end of write_targets window in RFC3339 UTC (exclusive)")
	fs.StringVar(&cfg.copyID, "copy-id", "", "identifier recorded in copy.json and public.loadtest_copy_progress")
	fs.IntVar(&cfg.candidates, "candidates", copyDefaultCandidates, "candidate list size per ranking arm for largest issues")
	fs.Uint64Var(&cfg.scrubSeed, "scrub-seed", copyDefaultScrubSeed, "deterministic seed for private-text replacement")
	fs.BoolVar(&cfg.probeProjects, "probe-projects", false, "write the PROBEA and PROBEB probe projects through -server and update copy.json")
	fs.StringVar(&cfg.probeNonce, "probe-nonce", "", "optional fixed nonce for probeb<nonce> and probepop<nonce>")
	fs.StringVar(&cfg.probeVisibility, "probe-visibility", "", "make PROBEA and PROBEB private or public and print what each is")
	fs.StringVar(&cfg.checkVisibility, "check-visibility", "", "refuse, without writing, a copy unfit for a window: private needs PROBEA and PROBEB private, as the access probe does; public needs no private project, no standing switch to private and no limited member")
	fs.BoolVar(&cfg.rank, "rank", false, "rank the largest issues through -server and update copy.json")
	fs.StringVar(&cfg.rankSide, "rank-side", "auto", "ranking side for -rank: auto, clone, or copy")
	fs.BoolVar(&cfg.deferReady, "defer-ready", false, "with -rank: leave copy.json's ready_at unwritten, for a copy whose build goes on past its ranking; -mark-ready writes it at the build's end")
	fs.StringVar(&cfg.markReady, "mark-ready", "", "write this RFC3339 time into -out's copy.json as the time the copy is ready, once: a ready_at already written is refused")
	fs.StringVar(&cfg.serverURL, "server", "", "Dispatch server base URL (required for -probe-projects and -rank)")
	fs.StringVar(&cfg.tokenFile, "token-file", "", "optional file holding the service bearer token for -server")
	fs.StringVar(&cfg.serviceUser, "service-user", copyDefaultServiceUser, "the person -server is read and written as when -token-file is empty: the X-Dispatch-User header's value, or the person signed in with "+signin.IssuerEnv+" set")
	fs.StringVar(&cfg.titleCheckAccept, "title-check-accept", "", "comma-separated table.column or schema.table.column entries, each a column the title check named, holding a person's own public text, that the copy then goes on past; no pattern is taken")
	fs.StringVar(&cfg.endBy, "end-by", "", "RFC3339 UTC time the multiply must end by: after each replica, the copy stops before the next one when the replicas left, each as long as that one, and -index-allowance would end it later; with -sets-at-once above 1 the replicas left are forecast from the pace of all that this run has written of them, and those under way stop there too; before each index build, the copy only logs when the builds left end, each forecast from its index's size at the slowest pace of this run and at most as long as the longest (default: no bound)")
	fs.DurationVar(&cfg.indexAllowance, "index-allowance", 0, "time the work after the last replica, the rebuild of the keys that hold a row's number, the index builds of embeddings, meaning_vectors and graph_tuples, the display trees, the write of search_items with its indexes and the vacuum of the large tables, may take together, a Go duration, which -end-by's check after each replica adds to the replicas left until every index is built (default 0: none stated, and the log says the index builds are not in the forecast)")
	fs.IntVar(&cfg.tupleIndexMemory, "tuple-index-memory-gib", copyDefaultTupleIndexMemoryGiB, "maintenance_work_mem, in GiB, of the session that builds graph_tuples' secondary indexes, which a build's workers share; 1 to 2047")
	fs.IntVar(&cfg.writeWorkers, "write-connections", copyWriteWorkers, "how many connections write at once the shards of one table, or with -sets-at-once above 1 all that is written of those sets, 1 to "+strconv.Itoa(copyWriteWorkers))
	fs.IntVar(&cfg.setsAtOnce, "sets-at-once", 1, "how many replicas to write at once, each table of one only once the same table of the replica before is written; 1 to "+strconv.Itoa(copyWriteWorkers))
	fs.StringVar(&cfg.serverCommit, "server-commit", "", "full commit id of the server the copy is for, which the Legion facts then name as the build that computed them; without it, a server of another build than the clone's reads every project whole again (default: the clone's)")
	fs.IntVar(&cfg.tupleIndexWorkers, "tuple-index-workers", copyDefaultTupleIndexWorkers, "max_parallel_maintenance_workers of that session, 0 to 1024; the server starts no more than its max_worker_processes and max_parallel_workers leave")
	fs.IntVar(&cfg.vectorIndexMemory, "vector-index-memory-gib", copyDefaultVectorIndexMemoryGiB, "maintenance_work_mem, in GiB, of the session that builds the HNSW indexes of embeddings and of the partitions of meaning_vectors, one that holds the largest index whole; that session takes no parallel worker, whose memory would come from /dev/shm; 1 to 2047")
	fs.IntVar(&cfg.indexBuilds, "index-builds", 1, "how many indexes to build at once, the longest first, each on a session of its own with the memory and workers above, which the instance and its max_worker_processes must hold together; 1 to "+strconv.Itoa(copyWriteWorkers)+"; more than 1 needs -instance-tier")
	fs.StringVar(&cfg.instanceTier, "instance-tier", "", "the Cloud SQL tier of the database's instance, or the one that a server elsewhere is sized as, for its memory, which the server does not tell: the copy refuses at its start an -index-builds whose builds, with shared_buffers, would hold more")
	return fs
}

const (
	copyDefaultScrubSeed   uint64 = 20261201
	copyDefaultCandidates         = 500
	copyDefaultServiceUser        = "dispatch-copy"
	copyDefaultPGService          = "postgres"
)

func parseCopyCLI(args []string) (copyTarget, copyOptions, error) {
	var cfg copyCLIConfig
	fs := newCopyFlagSet(&cfg)
	if err := parseCommandFlags(fs, args); err != nil {
		return nil, copyOptions{}, err
	}
	if fs.NArg() > 0 {
		return nil, copyOptions{}, fmt.Errorf("unexpected positional arguments, which are not printed: %d", fs.NArg())
	}
	if strings.TrimSpace(cfg.dsnFile) == "" {
		return nil, copyOptions{}, errors.New("-dsn-file is required")
	}
	dsnBytes, err := os.ReadFile(cfg.dsnFile)
	if err != nil {
		return nil, copyOptions{}, fmt.Errorf("read -dsn-file %s: %w", cfg.dsnFile, err)
	}
	dsn := strings.TrimSpace(string(dsnBytes))
	if dsn == "" {
		return nil, copyOptions{}, fmt.Errorf("-dsn-file %s is empty", cfg.dsnFile)
	}

	target, err := buildCopyTargetFromConfig(cfg, dsn)
	if err != nil {
		return nil, copyOptions{}, err
	}

	opts := copyOptions{
		CountDump:         true,
		CopyID:            strings.TrimSpace(cfg.copyID),
		ScrubOnly:         cfg.scrubOnly,
		FillSource:        cfg.fillSource,
		Multiple:          cfg.multiple,
		PublicProjects:    strings.TrimSpace(cfg.publicProjects),
		OutDir:            strings.TrimSpace(cfg.outDir),
		Candidates:        cfg.candidates,
		ScrubSeed:         cfg.scrubSeed,
		CheckTargetOnly:   cfg.checkTarget,
		ImageMigrated:     cfg.imageMigrated,
		WriteDisplayTrees: cfg.writeDisplayTrees,
		FileSearch:        cfg.fileSearch,
		StoredKeys:        cfg.storedKeys,
		AfterCopyFills:    cfg.afterCopyFills,
		ProxyAddress:      strings.TrimSpace(cfg.proxyAddress),
		DeadlockTimeout:   cfg.deadlockTimeout,
		WorkerProcesses:   cfg.workerProcesses,
		CheckComplete:     cfg.checkComplete,
		UpkeepCounted:     cfg.upkeepCounted,
		MakeRankCopy:      cfg.makeRankCopy,
		DropRankCopy:      cfg.dropRankCopy,
		ProbeProjects:     cfg.probeProjects,
		ProbeNonce:        strings.TrimSpace(cfg.probeNonce),
		ProbeVisibility:   cfg.probeVisibility,
		CheckVisibility:   cfg.checkVisibility,
		Rank:              cfg.rank,
		RankSide:          strings.TrimSpace(cfg.rankSide),
		DeferReady:        cfg.deferReady,
		ServerURL:         strings.TrimSpace(cfg.serverURL),
		TokenFile:         strings.TrimSpace(cfg.tokenFile),
		ServiceUser:       strings.TrimSpace(cfg.serviceUser),
		Baselines:         copyBaselines{Documents: cfg.baselineDocuments, Comments: cfg.baselineComments, Asks: cfg.baselineAsks},
		MaxMultiple:       cfg.maxMultiple,
	}
	if len(opts.AfterCopyFills) > 0 && !opts.ImageMigrated {
		return nil, copyOptions{}, errors.New("-after-copy-fill requires -image-migrated")
	}
	if cfg.fileSearch != copyFileSearchAll && cfg.fileSearch != copyFileSearchOff {
		return nil, copyOptions{}, fmt.Errorf("-file-search %q is neither all nor off", cfg.fileSearch)
	}
	if cfg.storedKeys != copyStoredKeysCarry && cfg.storedKeys != copyStoredKeysEmpty {
		return nil, copyOptions{}, fmt.Errorf("-stored-keys %q is neither carry nor empty", cfg.storedKeys)
	}

	for _, v := range []struct{ flag, value string }{{"-probe-visibility", cfg.probeVisibility}, {"-check-visibility", cfg.checkVisibility}} {
		if v.value != "" && !slices.Contains(model.ProjectVisibilities, v.value) {
			return nil, copyOptions{}, fmt.Errorf("%s %q is neither private nor public", v.flag, v.value)
		}
	}

	markReady := strings.TrimSpace(cfg.markReady) != ""
	visibility := cfg.probeVisibility != "" || cfg.checkVisibility != ""
	modeCount := 0
	for _, mode := range []bool{cfg.checkTarget, cfg.checkComplete, cfg.makeRankCopy, cfg.dropRankCopy, cfg.probeProjects, cfg.probeVisibility != "", cfg.checkVisibility != "", cfg.rank, markReady} {
		if mode {
			modeCount++
		}
	}
	if modeCount > 1 {
		return nil, copyOptions{}, errors.New("pass at most one of -check-target, -check-complete, -make-rank-copy, -drop-rank-copy, -probe-projects, -probe-visibility, -check-visibility, -rank, or -mark-ready")
	}
	if cfg.scrubOnly && modeCount > 0 {
		return nil, copyOptions{}, errors.New("-scrub-only goes with the multiply alone: it ends that run after its scrub")
	}
	if cfg.upkeepCounted && !cfg.checkComplete {
		return nil, copyOptions{}, errors.New("-upkeep-counted goes with -check-complete")
	}
	if opts.AcceptPrivate, err = acceptedPrivateOf(fs); err != nil {
		return nil, copyOptions{}, err
	}
	if (opts.PublicProjects != "" || opts.AcceptPrivate != nil) && modeCount > 0 && !cfg.checkComplete && !cfg.makeRankCopy {
		return nil, copyOptions{}, errors.New("-public-projects goes with the multiply, -make-rank-copy and -check-complete, and so does -" + acceptPrivateFlag)
	}
	if cfg.deferReady && !cfg.rank {
		return nil, copyOptions{}, errors.New("-defer-ready goes with -rank: it leaves ready_at unwritten at the copy's ranking")
	}

	if cfg.restoreCreate && !cfg.checkTarget {
		return nil, copyOptions{}, errors.New("-restore-create goes with -check-target alone: it is the guard of the restore's create step, which writes nothing through loadgen copy")
	}

	if opts.WorkerProcesses < 0 || opts.WorkerProcesses != 0 && (!cfg.checkTarget || target.targetKind() != "cloudsql") {
		return nil, copyOptions{}, errors.New("-max-worker-processes is a number above 0 and goes with -check-target and -target cloudsql alone: it reads the server's max_worker_processes around a prepared copy's multiply")
	}
	if opts.DeadlockTimeout != 0 && (!cfg.checkTarget || target.targetKind() != "cloudsql") {
		return nil, copyOptions{}, errors.New("-deadlock-timeout goes with -check-target and -target cloudsql alone: it reads the server's deadlock_timeout around a prepared copy's multiply")
	}

	if opts.ProxyAddress != "" {
		if !cfg.checkTarget || target.targetKind() != "cloudsql" {
			return nil, copyOptions{}, errors.New("-proxy-address goes with -check-target and -target cloudsql alone: it proves that the Auth Proxy reaches the target's instance")
		}
		if _, err := proxyConfig(dsn, opts.ProxyAddress); err != nil {
			return nil, copyOptions{}, err
		}
	}

	if _, known := tierMemoryMiB(cfg.instanceTier); !known && cfg.instanceTier != "" {
		return nil, copyOptions{}, fmt.Errorf("-instance-tier %q is no Cloud SQL tier whose memory is known, for example db-custom-32-212992", cfg.instanceTier)
	}
	opts.InstanceTier = cfg.instanceTier

	if cfg.checkTarget || cfg.makeRankCopy || cfg.dropRankCopy || visibility {
		return target, opts, nil
	}
	if cfg.checkComplete {
		if opts.CopyID == "" {
			return nil, copyOptions{}, errors.New("-copy-id is required for -check-complete")
		}
		if cfg.privateProjects != "" {
			private, err := parsePrivateProjectsFlag(cfg.privateProjects)
			if err != nil {
				return nil, copyOptions{}, err
			}
			opts.PrivateProjects = private
		}
		return target, opts, nil
	}
	if markReady {
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(cfg.markReady))
		if err != nil {
			return nil, copyOptions{}, fmt.Errorf("-mark-ready %q: %w", cfg.markReady, err)
		}
		if opts.OutDir == "" {
			return nil, copyOptions{}, errors.New("-out is required for -mark-ready: the directory of the copy's copy.json")
		}
		opts.MarkReady = at.UTC()
		return target, opts, nil
	}
	if cfg.probeProjects || cfg.rank {
		if opts.ServerURL == "" {
			return nil, copyOptions{}, errors.New("-server is required for -probe-projects and -rank")
		}
		if opts.OutDir == "" {
			return nil, copyOptions{}, errors.New("-out is required")
		}
		if cfg.rank {
			if opts.Candidates < 1 {
				return nil, copyOptions{}, fmt.Errorf("-candidates must be >= 1, got %d", opts.Candidates)
			}
			switch strings.ToLower(opts.RankSide) {
			case "", "auto", "clone", "copy":
			default:
				return nil, copyOptions{}, fmt.Errorf("unsupported -rank-side %q: must be auto, clone, or copy", opts.RankSide)
			}
		}
		return target, opts, nil
	}
	if cfg.multiple < 0 {
		return nil, copyOptions{}, fmt.Errorf("-multiple must be 0 (choose) or >= 1, got %d", cfg.multiple)
	}
	if cfg.scrubOnly && (cfg.multiple != 0 || cfg.maxMultiple != 0 || opts.Baselines != copyBaselines{}) {
		return nil, copyOptions{}, errors.New("-scrub-only ends the copy before its multiple is chosen: give -multiple, -max-multiple and the -baseline- flags to the run that goes on with it")
	}
	if cfg.fillSource && !cfg.scrubOnly {
		return nil, copyOptions{}, errors.New("-fill-source goes with -scrub-only alone: a run that multiplies fills its source by itself")
	}
	if cfg.multiple == 0 && !cfg.scrubOnly {
		for _, b := range []struct {
			flag string
			n    int64
		}{{"-baseline-documents", cfg.baselineDocuments}, {"-baseline-comments", cfg.baselineComments}, {"-baseline-asks", cfg.baselineAsks}} {
			if b.n <= 0 {
				return nil, copyOptions{}, fmt.Errorf("%s is required: -multiple 0 chooses the multiple from every kind's floor, and that kind's count of 2026-12-01 is read from production, so it has no default; a copy that -scrub-only ended takes -multiple N instead", b.flag)
			}
		}
	}
	if opts.OutDir == "" {
		return nil, copyOptions{}, errors.New("-out is required")
	}
	priv, err := parsePrivateProjectsFlag(cfg.privateProjects)
	if err != nil {
		return nil, copyOptions{}, err
	}
	opts.PrivateProjects = priv
	if opts.TitleCheckAccept, err = parseTitleCheckAccept(cfg.titleCheckAccept); err != nil {
		return nil, copyOptions{}, err
	}

	if strings.TrimSpace(cfg.recoveryPoint) != "" {
		rp, err := time.Parse(time.RFC3339, strings.TrimSpace(cfg.recoveryPoint))
		if err != nil {
			return nil, copyOptions{}, fmt.Errorf("-recovery-point %q: %w", cfg.recoveryPoint, err)
		}
		opts.RecoveryPoint = rp.UTC()
	}
	if strings.TrimSpace(cfg.buildStart) != "" {
		bs, err := time.Parse(time.RFC3339, strings.TrimSpace(cfg.buildStart))
		if err != nil {
			return nil, copyOptions{}, fmt.Errorf("-build-start %q: %w", cfg.buildStart, err)
		}
		opts.BuildStart = bs.UTC()
	}
	if opts.Accept, err = acceptedDumpOf(fs); err != nil {
		return nil, copyOptions{}, err
	}
	if strings.TrimSpace(cfg.endBy) != "" {
		eb, err := time.Parse(time.RFC3339, strings.TrimSpace(cfg.endBy))
		if err != nil {
			return nil, copyOptions{}, fmt.Errorf("-end-by %q: %w", cfg.endBy, err)
		}
		opts.EndBy = eb.UTC()
	}
	if cfg.indexAllowance < 0 {
		return nil, copyOptions{}, fmt.Errorf("-index-allowance must be >= 0, got %s", cfg.indexAllowance)
	}
	opts.IndexAllowance = cfg.indexAllowance
	opts.BuiltFrom = builtCommit()
	if opts.ServerCommit = strings.TrimSpace(cfg.serverCommit); opts.ServerCommit != "" && !copyServerCommit.MatchString(opts.ServerCommit) {
		return nil, copyOptions{}, fmt.Errorf("-server-commit %q is not a full commit id of 40 lower-case hexadecimal characters", cfg.serverCommit)
	}
	for _, b := range []struct {
		flag           string
		n, least, most int
	}{
		{"-write-connections", cfg.writeWorkers, 1, copyWriteWorkers},
		{"-sets-at-once", cfg.setsAtOnce, 1, copyWriteWorkers},
		{"-tuple-index-memory-gib", cfg.tupleIndexMemory, 1, 2047},
		{"-tuple-index-workers", cfg.tupleIndexWorkers, 0, 1024},
		{"-vector-index-memory-gib", cfg.vectorIndexMemory, 1, 2047},
		{"-index-builds", cfg.indexBuilds, 1, copyWriteWorkers},
	} {
		if b.n < b.least || b.n > b.most {
			return nil, copyOptions{}, fmt.Errorf("%s must be %d to %d, got %d", b.flag, b.least, b.most, b.n)
		}
	}
	opts.WriteWorkers, opts.SetsAtOnce = cfg.writeWorkers, cfg.setsAtOnce
	opts.TupleIndexMemoryGiB, opts.TupleIndexWorkers, opts.VectorIndexMemoryGiB = cfg.tupleIndexMemory, cfg.tupleIndexWorkers, cfg.vectorIndexMemory
	if cfg.indexBuilds > 1 && cfg.instanceTier == "" {
		return nil, copyOptions{}, fmt.Errorf("-index-builds %d needs -instance-tier, the Cloud SQL tier of the database's instance", cfg.indexBuilds)
	}
	opts.IndexBuilds = cfg.indexBuilds

	wtFrom, wtTo, err := parseWriteTargetsWindow(cfg.writeTargetsDay, cfg.writeTargetsFrom, cfg.writeTargetsTo)
	if err != nil {
		return nil, copyOptions{}, err
	}
	opts.WriteTargetsFrom = wtFrom
	opts.WriteTargetsTo = wtTo

	return target, opts, nil
}

func buildCopyTargetFromConfig(cfg copyCLIConfig, dsn string) (copyTarget, error) {
	serviceRun, lockRun := strings.TrimSpace(cfg.serviceRun), strings.TrimSpace(cfg.lockRun)
	switch strings.ToLower(strings.TrimSpace(cfg.target)) {
	case "cloudsql":
		if serviceRun != "" || lockRun != "" {
			return nil, errors.New("-service-run and -lock-run are for -target incluster")
		}
		if strings.TrimSpace(cfg.instance) == "" {
			return nil, errors.New("-instance is required for -target cloudsql")
		}
		if strings.TrimSpace(cfg.prodAddress) == "" {
			return nil, errors.New("-prod-address is required for -target cloudsql")
		}
		if strings.TrimSpace(cfg.instancePrefix) == "" {
			return nil, errors.New("-instance-prefix is required for -target cloudsql")
		}
		target := cloudSQLCopyTarget{
			DSN:            dsn,
			Instance:       strings.TrimSpace(cfg.instance),
			ProdAddress:    strings.TrimSpace(cfg.prodAddress),
			InstancePrefix: strings.TrimSpace(cfg.instancePrefix),
			RestoreCreate:  cfg.restoreCreate,
		}
		if _, err := target.hostAddr(); err != nil {
			return nil, err
		}
		return target, nil
	case "incluster":
		if cfg.restoreCreate {
			return nil, errors.New("-restore-create is for -target cloudsql alone: a copy pod's Postgres holds its dispatch from the start")
		}
		if strings.TrimSpace(cfg.namespace) == "" {
			return nil, errors.New("-namespace is required for -target incluster")
		}
		target := inClusterCopyTarget{
			DSN:         dsn,
			Namespace:   strings.TrimSpace(cfg.namespace),
			ServiceName: strings.TrimSpace(cfg.pgService),
		}
		switch {
		case serviceRun == "" && lockRun == "":
		case serviceRun == "" || lockRun == "":
			return nil, errors.New("-service-run and -lock-run come together: the guard compares the Service's run label with the lock's run id")
		default:
			target.LookupRunLabels = func(context.Context, string, string) (inClusterRunLabels, error) {
				return inClusterRunLabels{ServiceRun: serviceRun, LockRun: lockRun}, nil
			}
		}
		return target, nil
	default:
		return nil, fmt.Errorf("unsupported -target %q: must be \"cloudsql\" or \"incluster\"", cfg.target)
	}
}

func parsePrivateProjectsFlag(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("-private-projects is required (comma-separated keys, or literal \"none\")")
	}
	if trimmed == "none" {
		return []string{}, nil
	}
	parts := strings.Split(trimmed, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if p == "none" {
			return nil, errors.New("-private-projects cannot mix \"none\" with project keys")
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil, errors.New("-private-projects must name at least one project key or literal \"none\"")
	}
	return out, nil
}

func parseWriteTargetsWindow(day, fromRaw, toRaw string) (time.Time, time.Time, error) {
	day = strings.TrimSpace(day)
	fromRaw = strings.TrimSpace(fromRaw)
	toRaw = strings.TrimSpace(toRaw)
	if day != "" && (fromRaw != "" || toRaw != "") {
		return time.Time{}, time.Time{}, errors.New("pass either -write-targets-day or -write-targets-from/-write-targets-to, not both")
	}
	if day != "" {
		d, err := time.Parse("2006-01-02", day)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("-write-targets-day %q (want YYYY-MM-DD): %w", day, err)
		}
		from := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		return from, from.Add(24 * time.Hour), nil
	}
	if fromRaw == "" && toRaw == "" {
		return time.Time{}, time.Time{}, nil
	}
	if fromRaw == "" || toRaw == "" {
		return time.Time{}, time.Time{}, errors.New("-write-targets-from and -write-targets-to must be given together")
	}
	from, err := time.Parse(time.RFC3339, fromRaw)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("-write-targets-from %q: %w", fromRaw, err)
	}
	to, err := time.Parse(time.RFC3339, toRaw)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("-write-targets-to %q: %w", toRaw, err)
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, errors.New("-write-targets-to must be after -write-targets-from")
	}
	return from.UTC(), to.UTC(), nil
}

// copyLogHandler writes the lines of the server's own packages. Where the parser panics they hold the
// panic's value, which can quote a document, and a Job's log is kept, so it writes that value's type.
func copyLogHandler(w io.Writer) slog.Handler {
	return slog.NewTextHandler(w, &slog.HandlerOptions{ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == "panic" {
			attr.Value = slog.StringValue(fmt.Sprintf("%T", attr.Value.Any()))
		}
		return attr
	}})
}

func runCopy(args []string) error {
	target, opts, err := parseCopyCLI(args)
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(copyLogHandler(os.Stderr)))
	_, err = copyDatabase(context.Background(), target, opts)
	return err
}
