package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/loadtest/signin"
)

// copyOptions configures copyDatabase.
type copyOptions struct {
	CopyID string
	// Multiple is the multiple the run gives; 0 chooses the smallest that brings every kind to its
	// floor (chooseCopyMultiple), which Baselines completes.
	Multiple  int
	Baselines copyBaselines
	// MaxMultiple is the largest multiple the target's disk was sized for; 0 holds none.
	MaxMultiple      int
	PrivateProjects  []string
	OutDir           string
	RecoveryPoint    time.Time
	BuildStart       time.Time
	WriteTargetsFrom time.Time
	WriteTargetsTo   time.Time
	Candidates       int
	ScrubSeed        uint64
	CheckTargetOnly  bool
	CheckComplete    bool
	MakeRankCopy     bool
	DropRankCopy     bool
	ProbeProjects    bool
	ProbeNonce       string
	Rank             bool
	RankSide         string
	// DeferReady leaves ready_at to MarkReady, a mode of its own that writes it once at the end of
	// a build that goes on past the copy's ranking.
	DeferReady  bool
	MarkReady   time.Time
	ServerURL   string
	TokenFile   string
	ServiceUser string
	HTTPClient  *http.Client
	SkipMigrate bool
	// Probe overrides pgCopyProbe{database.Pool} in unit tests that check guard rules without
	// dropping databases on the shared test Postgres server.
	Probe copyTargetProbe
	// StopAfterSteps, in tests only, stops the copy with errCopyStopped once it has written that
	// many replicate steps (one table of one replica each), so a test can resume it.
	StopAfterSteps int
}

// copyDatabase is the copy's one core (Part B step 1). It ALWAYS runs target.guard before any
// write, migration, or mutation. Under opts.CheckTargetOnly (-check-target) it returns right
// after the guard passes without writing anything, and under opts.CheckComplete (-check-complete)
// it returns the completeness check of opts.CopyID's public.loadtest_copy_progress rows, writing
// nothing either.
func copyDatabase(ctx context.Context, target copyTarget, opts copyOptions) (*copyRecord, error) {
	if target == nil {
		return nil, errors.New("copyDatabase requires a non-nil target")
	}
	logger := newLogger("copy")

	var database *store.Store
	if existing := target.existingStore(); existing != nil {
		database = existing
	} else if opts.Probe == nil {
		opened, err := store.Open(ctx, target.targetDSN())
		if err != nil {
			return nil, fmt.Errorf("open target database: %w", err)
		}
		database = opened
		defer opened.Pool.Close()
	}

	probe := opts.Probe
	if probe == nil {
		probe = pgCopyProbe{pool: database.Pool}
	}

	// Step 1: Guard — always runs first, before any read-for-mutation, migration, or write.
	targetInfo, err := target.guard(ctx, probe)
	if err != nil {
		return nil, err
	}
	logger.Printf("target guard passed: kind=%s instance=%s db=%s pg=%s",
		target.targetKind(), targetInfo.Instance, targetInfo.DatabaseName, targetInfo.PostgresVersion)

	if opts.CheckTargetOnly {
		return nil, nil
	}
	if database == nil {
		return nil, errors.New("copyDatabase cannot run past the guard without a database connection")
	}
	if opts.CheckComplete {
		return nil, checkCopyComplete(ctx, database, opts.CopyID, logger)
	}
	if opts.ProbeProjects {
		return runCopyProbeProjects(ctx, database, opts, logger)
	}
	if opts.Rank {
		return runCopyRank(ctx, database, opts, logger)
	}
	if !opts.MarkReady.IsZero() {
		return runCopyMarkReady(opts, logger)
	}
	if opts.MakeRankCopy || opts.DropRankCopy {
		// The ranking copy is made from the target and dropped beside it, on connections to the
		// server's postgres database: Postgres copies a database no session is connected to.
		database.Pool.Close()
		return nil, rankCopyDatabase(ctx, target.targetDSN(), targetInfo.DatabaseName, opts.MakeRankCopy, logger)
	}

	seed := opts.ScrubSeed
	if seed == 0 {
		seed = copyDefaultScrubSeed
	}
	source, err := readCopySource(ctx, database, target, opts.RecoveryPoint, opts.BuildStart)
	if err != nil {
		return nil, err
	}

	// The copy is resumable: a copy that stopped is run again under the same copy id and finds its
	// census in public.loadtest_copy_progress rather than counting a half-made copy again.
	progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
	if progress.copyID == "" {
		progress.copyID = copyIDFor(source.SnapshotTime, opts.Multiple)
	}
	if err := progress.ensure(ctx); err != nil {
		return nil, err
	}
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		return nil, err
	}
	if rec != nil {
		logger.Printf("resuming copy %s from its saved census", rec.CopyID)
	} else {
		// Step 2: Census — a pure SQL read of the clone before any migration or mutation of its own
		// data (progress.ensure above has already created public.loadtest_copy_progress).
		rec, err = runCopyCensus(ctx, database.Pool, source.SnapshotTime, opts.WriteTargetsFrom, opts.WriteTargetsTo, targetInfo)
		if err != nil {
			return nil, fmt.Errorf("census: %w", err)
		}
		rec.Source = source
		openChecks, err := countOpenChecks(ctx, database.Pool)
		if err != nil {
			return nil, err
		}
		rec.MultipleRule = copyMultipleRule{
			Rule:         copyRuleGivenMultiple,
			Floors:       copyFloors(opts.Baselines),
			SourceCounts: copySourceCounts(rec, func(k copyKindCount) int64 { return k.Clone }, openChecks),
		}
		rec.Multiple = opts.Multiple
		if rec.Multiple <= 0 {
			if rec.Multiple, err = chooseCopyMultiple(rec.MultipleRule.Floors, rec.MultipleRule.SourceCounts); err != nil {
				return nil, fmt.Errorf("choose the multiple: %w", err)
			}
			rec.MultipleRule.Rule = copyRuleSmallestMultiple
		}
		if opts.MaxMultiple > 0 && rec.Multiple > opts.MaxMultiple {
			return nil, fmt.Errorf("the copy needs multiple %d (%s), above the %d the database's disk was sized for (-max-multiple): give the Postgres pod a claim for multiple %d",
				rec.Multiple, rec.MultipleRule.Rule, opts.MaxMultiple, rec.Multiple)
		}
		rec.CopyID = progress.copyID
		rec.TimeShiftSeconds = rec.StartedAt.Sub(rec.Clone.RecoveryPoint).Seconds()
		if rec.ProjectSpans, err = readProjectSpans(ctx, database.Pool); err != nil {
			return nil, err
		}
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
	}
	logCopyMultiple(logger, rec)

	// Apply head migrations with no server loop (Part B step 7 order: guard -> census -> migrate).
	if !opts.SkipMigrate {
		if err := database.Migrate(ctx); err != nil {
			return nil, fmt.Errorf("migrate target database to head: %w", err)
		}
	}
	unruled, err := copyTablesWithNoRule(ctx, database.Pool)
	if err != nil {
		return nil, err
	}
	if len(unruled) > 0 {
		return nil, fmt.Errorf("no copy rule names %s: the copy keeps, multiplies or empties a table only as its rule says (copyRules), so it copies nothing until each has one", strings.Join(unruled, ", "))
	}

	// Step 3: Replace private project text and author-visibility text, reseed their Yjs rooms
	// through docs.CopySeedUpdate, replace private embeddings with seeded vectors, and empty all
	// omit/derived/cache tables (including text_trees).
	scrubbed, err := progress.done(ctx, copyStepScrub, "", 0)
	if err != nil {
		return nil, err
	}
	if !scrubbed {
		scrubbedProjects, ids, err := scrubPrivateData(ctx, database, opts.PrivateProjects, seed)
		if err != nil {
			return nil, fmt.Errorf("scrub private text: %w", err)
		}
		rec.PrivateProjects = scrubbedProjects
		ids.renameRecord(rec)
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
		if err := progress.mark(ctx, database.Pool, copyStepScrub, "", 0, nil); err != nil {
			return nil, err
		}
		logger.Printf("scrubbed private text for projects=%v", rec.PrivateProjects)
	}
	// The census names the private projects and their statuses as the scrub left them, so it is
	// written once the scrub has run.
	if opts.OutDir != "" {
		censusPath, err := writeCensusMarkdownFile(opts.OutDir, rec)
		if err != nil {
			return nil, err
		}
		logger.Printf("wrote census markdown: %s", censusPath)
	}

	// Step 4: multiply within each project, then rebuild what the server derives.
	if err := multiplyCopy(ctx, database, rec, opts, progress); err != nil {
		return nil, fmt.Errorf("multiply: %w", err)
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

	// Steps 6 and 7 (probe projects, largest-issue rankings) run as their own commands
	// (-probe-projects and -rank), each updating copy.json; this core writes the record they build on.

	rec.FinishedAt = time.Now().UTC()
	if err := database.Pool.QueryRow(ctx, `select pg_database_size(current_database())::bigint`).Scan(&rec.Disk.DatabaseBytes); err != nil {
		return nil, fmt.Errorf("read final database size: %w", err)
	}

	if existing, err := readCopyRecordFile(opts.OutDir); err == nil && existing != nil {
		rec.Largest, rec.Probe, rec.Checks, rec.ReadyAt = existing.Largest, existing.Probe, existing.Checks, existing.ReadyAt
	}
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

// copyOwnTables are the tables the load test makes in public itself, which no migration makes and
// so no rule names: the copy's progress, and the commit-time table seed-finish installs
// (commit-trigger.sql), which a seed's copy holds and whose rows are the markers of a run's writes,
// none of them the source's. The copy leaves each as it is.
var copyOwnTables = []string{"loadtest_copy_progress", "loadtest_event_commits"}

// copyTablesWithNoRule answers each base table of public that no copy rule names, sorted. A
// partition the server makes at run time (a project's partition of meaning_vectors) takes the rule
// of the partitioned table it is part of.
func copyTablesWithNoRule(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, `
		select c.relname::text, coalesce(root.relname::text, '')
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_class root on c.relispartition and root.oid = pg_partition_root(c.oid)
		where n.nspname = 'public' and c.relkind in ('r', 'p') and c.relname <> all($1::text[])
		order by 1`, copyOwnTables)
	if err != nil {
		return nil, fmt.Errorf("list the tables of public: %w", err)
	}
	var unruled []string
	var table, root string
	if _, err := pgx.ForEachRow(rows, []any{&table, &root}, func() error {
		_, own := copyRules[table]
		_, inherited := copyRules[root]
		if !own && !inherited {
			unruled = append(unruled, table)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the tables of public: %w", err)
	}
	return unruled, nil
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
			// The copy's ranking is the last step of its build, so the copy is ready once it has ranked.
			rec.markReady(time.Now().UTC())
		}
		logCopyTimes(logger, rec)
	default:
		return nil, fmt.Errorf("unsupported -rank-side %q: must be auto, clone, or copy", opts.RankSide)
	}
	if err := saveCopyRecord(opts.OutDir, rec, logger); err != nil {
		return nil, err
	}
	return rec, nil
}

// runCopyMarkReady writes opts.MarkReady into -out's copy.json as the time the copy is ready, once
// (setReady).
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

// copyServiceHeader is the credential the probe and rank commands read -server at serverURL with:
// the bearer of tokenFile, else the person serviceUser (setPerson), with the server's origin, since
// the probe projects' writes carry it.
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

// copyServer is the service header and HTTP client the probe and rank commands read -server with:
// the credential copyServiceHeader builds and opts.HTTPClient, or a 60s default.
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

// saveCopyRecord writes rec to outDir's copy.json and logs the path, unless outDir is empty.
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

// copyCLIConfig holds the parsed flags of `loadgen copy`.
type copyCLIConfig struct {
	dsnFile           string
	target            string
	checkTarget       bool
	restoreCreate     bool
	checkComplete     bool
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
	outDir            string
	recoveryPoint     string
	buildStart        string
	writeTargetsDay   string
	writeTargetsFrom  string
	writeTargetsTo    string
	copyID            string
	candidates        int
	scrubSeed         uint64
	probeProjects     bool
	probeNonce        string
	rank              bool
	rankSide          string
	deferReady        bool
	markReady         string
	serverURL         string
	tokenFile         string
	serviceUser       string
}

// newCopyFlagSet constructs the FlagSet for `loadgen copy`. No flag can build a test target.
func newCopyFlagSet(cfg *copyCLIConfig) *flag.FlagSet {
	fs := newCommandFlagSet("copy", "-dsn-file <file> -target cloudsql|incluster [flags]", `Prepares a scratch Dispatch database, never production. Each mode runs the target guard:
  -check-target    Verify the target without writing.
  -check-complete  Check the progress records for -copy-id without writing.
  -make-rank-copy  Make the ranking copy, dispatch_rank, a file copy of the target on its server.
  -drop-rank-copy  Drop the ranking copy.
  Default          Multiply the source by -multiple, or by the smallest whole multiple at which
                   every kind reaches ten times its count of 2026-12-01 (-multiple 0), and
                   replace text in -private-projects. Print the source's snapshot time, the
                   start of the copy's build, each kind's count in the source and the copy
                   beside its floor, and the multiple. Write copy.json and a
                   census-<recovery point>.md under -out.
  -probe-projects  Create the probe projects through Dispatch and record expected counts in copy.json.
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
The copy refuses a build that starts more than 24 hours after its source's snapshot, a table no
copy rule names, and a copy whose chosen multiple leaves a kind below its floor.

Use -dsn-file for the database credential. The in-cluster guard reads the Postgres Service's run
label and the lock's run id through the pod's ServiceAccount (KUBERNETES_SERVICE_HOST and
KUBERNETES_SERVICE_PORT), or takes them from -service-run and -lock-run in a pod that mounts no
token, as the run's runner pod does.
copy.json records the copy's identity, source, multiple and its rule, size and preparation results.
`)
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	fs.StringVar(&cfg.target, "target", "cloudsql", "target kind: cloudsql or incluster")
	fs.BoolVar(&cfg.checkTarget, "check-target", false, "run only the target guard and exit without writing")
	fs.BoolVar(&cfg.restoreCreate, "restore-create", false, "the restore's create step on a new scratch instance, with -check-target and -target cloudsql alone: the guard also takes postgres as the current database, on an instance that holds no dispatch database")
	fs.BoolVar(&cfg.checkComplete, "check-complete", false, "run only the completeness check of -copy-id's public.loadtest_copy_progress rows and exit without writing")
	fs.BoolVar(&cfg.makeRankCopy, "make-rank-copy", false, "make the ranking copy dispatch_rank from the target, after dropping any left there")
	fs.BoolVar(&cfg.dropRankCopy, "drop-rank-copy", false, "drop the ranking copy dispatch_rank")
	fs.StringVar(&cfg.instance, "instance", "", "Cloud SQL instance name (required for -target cloudsql)")
	fs.StringVar(&cfg.prodAddress, "prod-address", "", "production Cloud SQL IP address the guard must refuse as the DSN host (required for -target cloudsql)")
	fs.StringVar(&cfg.instancePrefix, "instance-prefix", "", "required Cloud SQL instance name prefix (required for -target cloudsql)")
	fs.StringVar(&cfg.namespace, "namespace", "", "Kubernetes namespace of the copy's Postgres Service (required for -target incluster)")
	fs.StringVar(&cfg.pgService, "pg-service", copyDefaultPGService, "Postgres Service name in -namespace (for -target incluster)")
	fs.StringVar(&cfg.serviceRun, "service-run", "", "the dispatch-loadtest/run label of -pg-service, as the caller read it from Kubernetes, with -lock-run (for -target incluster from a pod that mounts no ServiceAccount token; with neither, the guard reads both through the pod's own token)")
	fs.StringVar(&cfg.lockRun, "lock-run", "", "the run id of ConfigMap dispatch-loadtest-lock in -namespace, as the caller read it from Kubernetes, with -service-run")
	fs.IntVar(&cfg.multiple, "multiple", 0, "corpus multiple m (>= 1), or 0 for the smallest at which every kind reaches its floor, which needs the three -baseline- flags")
	fs.Int64Var(&cfg.baselineDocuments, "baseline-documents", 0, "documents created on or before 2026-12-01, read from production (130089 in dispatch://INFRA-7159/comment/e1bbd56e-5abe-4fe7-809a-47fd737d8dab); the floor of documents is ten times it (required with -multiple 0)")
	fs.Int64Var(&cfg.baselineComments, "baseline-comments", 0, "comments created on or before 2026-12-01, read from production (268870 in that read); the floor of comments is ten times it (required with -multiple 0)")
	fs.Int64Var(&cfg.baselineAsks, "baseline-asks", 0, "asks created on or before 2026-12-01, read from production (13293 in that read); the floor of asks is ten times it (required with -multiple 0)")
	fs.IntVar(&cfg.maxMultiple, "max-multiple", 0, "the largest multiple the target's disk was sized for; a larger chosen multiple is refused before anything is written (0: no bound)")
	fs.StringVar(&cfg.privateProjects, "private-projects", "", "comma-separated private project keys to scrub, or 'none' (required)")
	fs.StringVar(&cfg.outDir, "out", "", "output directory for copy.json and census-<recovery point>.md (required)")
	fs.StringVar(&cfg.recoveryPoint, "recovery-point", "", "snapshot time of a source no restore loaded, RFC3339 UTC (required there); a restored dump's own snapshot otherwise")
	fs.StringVar(&cfg.buildStart, "build-start", "", "start of the copy's build on a source no restore loaded, the database's creation, RFC3339 UTC (required for -target cloudsql; a seed's snapshot by default); a restored dump's restore start otherwise")
	fs.StringVar(&cfg.writeTargetsDay, "write-targets-day", "", "UTC day (YYYY-MM-DD) for census write_targets")
	fs.StringVar(&cfg.writeTargetsFrom, "write-targets-from", "", "start of write_targets window in RFC3339 UTC (inclusive)")
	fs.StringVar(&cfg.writeTargetsTo, "write-targets-to", "", "end of write_targets window in RFC3339 UTC (exclusive)")
	fs.StringVar(&cfg.copyID, "copy-id", "", "identifier recorded in copy.json and public.loadtest_copy_progress")
	fs.IntVar(&cfg.candidates, "candidates", copyDefaultCandidates, "candidate list size per ranking arm for largest issues")
	fs.Uint64Var(&cfg.scrubSeed, "scrub-seed", copyDefaultScrubSeed, "deterministic seed for private-text replacement")
	fs.BoolVar(&cfg.probeProjects, "probe-projects", false, "write the PROBEA and PROBEB probe projects through -server and update copy.json")
	fs.StringVar(&cfg.probeNonce, "probe-nonce", "", "optional fixed nonce for probeb<nonce> and probepop<nonce>")
	fs.BoolVar(&cfg.rank, "rank", false, "rank the largest issues through -server and update copy.json")
	fs.StringVar(&cfg.rankSide, "rank-side", "auto", "ranking side for -rank: auto, clone, or copy")
	fs.BoolVar(&cfg.deferReady, "defer-ready", false, "with -rank: leave copy.json's ready_at unwritten, for a copy whose build goes on past its ranking; -mark-ready writes it at the build's end")
	fs.StringVar(&cfg.markReady, "mark-ready", "", "write this RFC3339 time into -out's copy.json as the time the copy is ready, once: a ready_at already written is refused")
	fs.StringVar(&cfg.serverURL, "server", "", "Dispatch server base URL (required for -probe-projects and -rank)")
	fs.StringVar(&cfg.tokenFile, "token-file", "", "optional file holding the service bearer token for -server")
	fs.StringVar(&cfg.serviceUser, "service-user", copyDefaultServiceUser, "the person -server is read and written as when -token-file is empty: the X-Dispatch-User header's value, or the person signed in with "+signin.IssuerEnv+" set")
	return fs
}

// The defaults of loadgen copy's flags, which copyDatabase and the target's guard apply too when a
// caller leaves an option unset.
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
		return nil, copyOptions{}, fmt.Errorf("unexpected positional arguments: %v", fs.Args())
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
		CopyID:          strings.TrimSpace(cfg.copyID),
		Multiple:        cfg.multiple,
		OutDir:          strings.TrimSpace(cfg.outDir),
		Candidates:      cfg.candidates,
		ScrubSeed:       cfg.scrubSeed,
		CheckTargetOnly: cfg.checkTarget,
		CheckComplete:   cfg.checkComplete,
		MakeRankCopy:    cfg.makeRankCopy,
		DropRankCopy:    cfg.dropRankCopy,
		ProbeProjects:   cfg.probeProjects,
		ProbeNonce:      strings.TrimSpace(cfg.probeNonce),
		Rank:            cfg.rank,
		RankSide:        strings.TrimSpace(cfg.rankSide),
		DeferReady:      cfg.deferReady,
		ServerURL:       strings.TrimSpace(cfg.serverURL),
		TokenFile:       strings.TrimSpace(cfg.tokenFile),
		ServiceUser:     strings.TrimSpace(cfg.serviceUser),
		Baselines:       copyBaselines{Documents: cfg.baselineDocuments, Comments: cfg.baselineComments, Asks: cfg.baselineAsks},
		MaxMultiple:     cfg.maxMultiple,
	}

	markReady := strings.TrimSpace(cfg.markReady) != ""
	modeCount := 0
	for _, mode := range []bool{cfg.checkTarget, cfg.checkComplete, cfg.makeRankCopy, cfg.dropRankCopy, cfg.probeProjects, cfg.rank, markReady} {
		if mode {
			modeCount++
		}
	}
	if modeCount > 1 {
		return nil, copyOptions{}, errors.New("pass at most one of -check-target, -check-complete, -make-rank-copy, -drop-rank-copy, -probe-projects, -rank, or -mark-ready")
	}
	if cfg.deferReady && !cfg.rank {
		return nil, copyOptions{}, errors.New("-defer-ready goes with -rank: it leaves ready_at unwritten at the copy's ranking")
	}

	if cfg.restoreCreate && !cfg.checkTarget {
		return nil, copyOptions{}, errors.New("-restore-create goes with -check-target alone: it is the guard of the restore's create step, which writes nothing through loadgen copy")
	}

	if cfg.checkTarget || cfg.makeRankCopy || cfg.dropRankCopy {
		return target, opts, nil
	}
	if cfg.checkComplete {
		if opts.CopyID == "" {
			return nil, copyOptions{}, errors.New("-copy-id is required for -check-complete")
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
	if cfg.multiple == 0 {
		for _, b := range []struct {
			flag string
			n    int64
		}{{"-baseline-documents", cfg.baselineDocuments}, {"-baseline-comments", cfg.baselineComments}, {"-baseline-asks", cfg.baselineAsks}} {
			if b.n <= 0 {
				return nil, copyOptions{}, fmt.Errorf("%s is required: -multiple 0 chooses the multiple from every kind's floor, and that kind's count of 2026-12-01 is read from production, so it has no default", b.flag)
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

	wtFrom, wtTo, err := parseWriteTargetsWindow(cfg.writeTargetsDay, cfg.writeTargetsFrom, cfg.writeTargetsTo)
	if err != nil {
		return nil, copyOptions{}, err
	}
	opts.WriteTargetsFrom = wtFrom
	opts.WriteTargetsTo = wtTo

	return target, opts, nil
}

// buildCopyTargetFromConfig builds ONLY cloudsql or incluster targets from CLI flags.
// There is intentionally no flag value that constructs a test target.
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
		// Name and host checks run here, before copyDatabase opens the DSN.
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
	if strings.EqualFold(trimmed, "none") {
		return []string{}, nil
	}
	parts := strings.Split(trimmed, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.EqualFold(p, "none") {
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

func runCopy(args []string) error {
	target, opts, err := parseCopyCLI(args)
	if err != nil {
		return err
	}
	_, err = copyDatabase(context.Background(), target, opts)
	return err
}
