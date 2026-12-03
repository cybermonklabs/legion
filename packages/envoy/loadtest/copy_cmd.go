package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// copyOptions configures copyDatabase.
type copyOptions struct {
	CopyID           string
	Multiple         int
	PrivateProjects  []string
	OutDir           string
	RecoveryPoint    time.Time
	WriteTargetsFrom time.Time
	WriteTargetsTo   time.Time
	Candidates       int
	ScrubSeed        uint64
	CheckTargetOnly  bool
	CheckComplete    bool
	ProbeProjects    bool
	ProbeNonce       string
	Rank             bool
	RankSide         string
	ServerURL        string
	TokenFile        string
	ServiceUser      string
	HTTPClient       *http.Client
	SkipMigrate      bool
	Logger           *log.Logger
	// Probe overrides pgCopyProbe{database.Pool} in unit tests that check guard rules without
	// dropping databases on the shared test Postgres server.
	Probe copyTargetProbe
	// AfterScrub is the seam of the steps after the multiply (probe projects, step 6, and the
	// largest-issue rankings, step 7). Nil invokes copyAfterScrubHook.
	AfterScrub func(ctx context.Context, database *store.Store, rec *copyRecord, opts copyOptions) error
	// StopAfterSteps, in tests only, stops the copy with errCopyStopped once it has written that
	// many replicate steps (one table of one replica each), so a test can resume it.
	StopAfterSteps int
}

// copyAfterScrubHook is the package-level seam of the steps after the multiply.
var copyAfterScrubHook func(ctx context.Context, database *store.Store, rec *copyRecord, opts copyOptions) error

// copyDatabase is the copy's one core (Part B step 1). It ALWAYS runs target.guard before any
// write, migration, or mutation. Under opts.CheckTargetOnly (-check-target) it returns right
// after the guard passes without writing anything, and under opts.CheckComplete (-check-complete)
// it returns the completeness check of opts.CopyID's public.loadtest_copy_progress rows, writing
// nothing either.
func copyDatabase(ctx context.Context, target copyTarget, opts copyOptions) (*copyRecord, error) {
	if target == nil {
		return nil, errors.New("copyDatabase requires a non-nil target")
	}
	logger := opts.Logger
	if logger == nil {
		logger = newLogger("copy")
	}

	var database *store.Store
	var closeStore bool
	if existing := target.existingStore(); existing != nil {
		database = existing
	} else if opts.Probe == nil {
		opened, err := store.Open(ctx, target.targetDSN())
		if err != nil {
			return nil, fmt.Errorf("open target database: %w", err)
		}
		database = opened
		closeStore = true
	}
	if closeStore {
		defer database.Pool.Close()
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

	multiple := opts.Multiple
	if multiple <= 0 {
		multiple = 1
	}
	seed := opts.ScrubSeed
	if seed == 0 {
		seed = 20261201
	}

	// The copy is resumable: a copy that stopped is run again under the same copy id and finds its
	// census in public.loadtest_copy_progress rather than counting a half-made copy again.
	progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
	if progress.copyID == "" && !opts.RecoveryPoint.IsZero() {
		progress.copyID = copyIDFor(opts.RecoveryPoint, multiple)
	}
	if err := progress.ensure(ctx); err != nil {
		return nil, err
	}
	var rec *copyRecord
	if progress.copyID != "" {
		if rec, err = progress.savedRecord(ctx); err != nil {
			return nil, err
		}
	}
	if rec != nil {
		logger.Printf("resuming copy %s from its saved census", rec.CopyID)
	} else {
		// Step 2: Census — pure SQL read before any migration or mutation runs.
		rec, err = runCopyCensus(ctx, database.Pool, opts.RecoveryPoint, opts.WriteTargetsFrom, opts.WriteTargetsTo, targetInfo)
		if err != nil {
			return nil, fmt.Errorf("census: %w", err)
		}
		rec.Multiple = multiple
		rec.CopyID = progress.copyID
		if rec.CopyID == "" {
			rec.CopyID = copyIDFor(rec.Clone.RecoveryPoint, multiple)
		}
		rec.TimeShiftSeconds = rec.StartedAt.Sub(rec.Clone.RecoveryPoint).Seconds()
		if rec.ProjectSpans, err = readProjectSpans(ctx, database.Pool); err != nil {
			return nil, err
		}
		progress.copyID = rec.CopyID
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
		if opts.OutDir != "" {
			censusPath, err := writeCensusMarkdownFile(opts.OutDir, rec)
			if err != nil {
				return nil, err
			}
			logger.Printf("wrote census markdown: %s", censusPath)
		}
	}

	// Apply head migrations with no server loop (Part B step 7 order: guard -> census -> migrate).
	if !opts.SkipMigrate {
		if err := database.Migrate(ctx); err != nil {
			return nil, fmt.Errorf("migrate target database to head: %w", err)
		}
	}

	// Step 3: Replace private project text and author-visibility text, reseed their Yjs rooms
	// through docs.CopySeedUpdate, replace private embeddings with seeded vectors, and empty all
	// omit/derived/cache tables (including text_trees).
	scrubbed, err := progress.done(ctx, copyStepScrub, "", 0)
	if err != nil {
		return nil, err
	}
	if !scrubbed {
		scrubbedProjects, err := scrubPrivateData(ctx, database, opts.PrivateProjects, seed)
		if err != nil {
			return nil, fmt.Errorf("scrub private text: %w", err)
		}
		rec.PrivateProjects = scrubbedProjects
		if err := progress.mark(ctx, database.Pool, copyStepCensus, "", 0, rec); err != nil {
			return nil, err
		}
		if err := progress.mark(ctx, database.Pool, copyStepScrub, "", 0, nil); err != nil {
			return nil, err
		}
		logger.Printf("scrubbed private text for projects=%v", scrubbedProjects)
	}

	// Step 4: multiply within each project, then rebuild what the server derives.
	if err := multiplyCopy(ctx, database, rec, opts, progress, logger); err != nil {
		return nil, fmt.Errorf("multiply: %w", err)
	}
	if err := countCopySide(ctx, database.Pool, rec); err != nil {
		return nil, err
	}
	logger.Printf("multiplied the clone by %d", multiple)

	// Steps 6 and 7 (probe projects, largest-issue rankings).
	afterScrub := opts.AfterScrub
	if afterScrub == nil {
		afterScrub = copyAfterScrubHook
	}
	if afterScrub != nil {
		if err := afterScrub(ctx, database, rec, opts); err != nil {
			return nil, err
		}
	}

	rec.FinishedAt = time.Now().UTC()
	if err := database.Pool.QueryRow(ctx, `select pg_database_size(current_database())::bigint`).Scan(&rec.Disk.DatabaseBytes); err != nil {
		return nil, fmt.Errorf("read final database size: %w", err)
	}
	if targetInfo.DataDiskBytes > rec.Disk.DatabaseBytes {
		rec.Disk.InstanceFreeBytes = targetInfo.DataDiskBytes - rec.Disk.DatabaseBytes
	}

	if opts.OutDir != "" {
		if existing, err := readCopyRecordFile(opts.OutDir); err == nil && existing != nil {
			if len(rec.Largest.Clone) == 0 && len(rec.Largest.Copy) == 0 {
				rec.Largest = existing.Largest
			}
			if len(rec.Probe.Projects) == 0 {
				rec.Probe = existing.Probe
			}
		}
		if err := writeCopyRecordFile(opts.OutDir, rec); err != nil {
			return nil, err
		}
		logger.Printf("wrote %s", filepath.Join(opts.OutDir, copyRecordFile))
	}
	return rec, nil
}

func runCopyProbeProjects(ctx context.Context, database *store.Store, opts copyOptions, logger *log.Logger) (*copyRecord, error) {
	rec, err := loadOrNewCopyRecord(opts.OutDir)
	if err != nil {
		return nil, err
	}
	header, err := copyServiceHeader(opts.TokenFile, opts.ServiceUser)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	if err := writeProbeProjects(ctx, database, rec, client, opts.ServerURL, header, opts.ProbeNonce); err != nil {
		return nil, fmt.Errorf("probe projects: %w", err)
	}
	logger.Printf("wrote probe projects %v (nonce=%s, expectations=%d)", rec.Probe.Projects, rec.Probe.Nonce, len(rec.Probe.Expected))
	if opts.OutDir != "" {
		if err := writeCopyRecordFile(opts.OutDir, rec); err != nil {
			return nil, err
		}
		logger.Printf("wrote %s", filepath.Join(opts.OutDir, copyRecordFile))
	}
	return rec, nil
}

func runCopyRank(ctx context.Context, database *store.Store, opts copyOptions, logger *log.Logger) (*copyRecord, error) {
	rec, err := loadOrNewCopyRecord(opts.OutDir)
	if err != nil {
		return nil, err
	}
	header, err := copyServiceHeader(opts.TokenFile, opts.ServiceUser)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	candidates := opts.Candidates
	if candidates <= 0 {
		candidates = 500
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
	default:
		return nil, fmt.Errorf("unsupported -rank-side %q: must be auto, clone, or copy", opts.RankSide)
	}
	if opts.OutDir != "" {
		if err := writeCopyRecordFile(opts.OutDir, rec); err != nil {
			return nil, err
		}
		logger.Printf("wrote %s", filepath.Join(opts.OutDir, copyRecordFile))
	}
	return rec, nil
}

func copyServiceHeader(tokenFile, serviceUser string) (http.Header, error) {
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
		user = "dispatch-copy"
	}
	h.Set("X-Dispatch-User", user)
	return h, nil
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

// copyFlagSet constructs the FlagSet for `loadgen copy`. No flag can build a test target.
type copyCLIConfig struct {
	dsnFile          string
	target           string
	checkTarget      bool
	checkComplete    bool
	instance         string
	prodAddress      string
	instancePrefix   string
	namespace        string
	pgService        string
	multiple         int
	privateProjects  string
	outDir           string
	recoveryPoint    string
	writeTargetsDay  string
	writeTargetsFrom string
	writeTargetsTo   string
	copyID           string
	candidates       int
	scrubSeed        uint64
	probeProjects    bool
	probeNonce       string
	rank             bool
	rankSide         string
	serverURL        string
	tokenFile        string
	serviceUser      string
}

func newCopyFlagSet(cfg *copyCLIConfig) *flag.FlagSet {
	fs := flag.NewFlagSet("copy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.dsnFile, "dsn-file", "", "file holding the target Postgres DSN (required)")
	fs.StringVar(&cfg.target, "target", "cloudsql", "target kind: cloudsql or incluster")
	fs.BoolVar(&cfg.checkTarget, "check-target", false, "run only the target guard and exit without writing")
	fs.BoolVar(&cfg.checkComplete, "check-complete", false, "run only the completeness check of -copy-id's public.loadtest_copy_progress rows and exit without writing")
	fs.StringVar(&cfg.instance, "instance", "", "Cloud SQL clone instance name (required for -target cloudsql)")
	fs.StringVar(&cfg.prodAddress, "prod-address", "", "production Cloud SQL IP address the guard must refuse as the DSN host (required for -target cloudsql)")
	fs.StringVar(&cfg.instancePrefix, "instance-prefix", "", "required Cloud SQL clone instance name prefix (required for -target cloudsql)")
	fs.StringVar(&cfg.namespace, "namespace", "", "Kubernetes namespace of the copy's Postgres Service (required for -target incluster)")
	fs.StringVar(&cfg.pgService, "pg-service", "postgres", "Postgres Service name in -namespace (for -target incluster)")
	fs.IntVar(&cfg.multiple, "multiple", 1, "corpus multiple m (>= 1)")
	fs.StringVar(&cfg.privateProjects, "private-projects", "", "comma-separated private project keys to scrub, or 'none' (required)")
	fs.StringVar(&cfg.outDir, "out", "", "output directory for copy.json and census-<recovery point>.md (required)")
	fs.StringVar(&cfg.recoveryPoint, "recovery-point", "", "clone recovery point in RFC3339 UTC (default: now)")
	fs.StringVar(&cfg.writeTargetsDay, "write-targets-day", "", "UTC day (YYYY-MM-DD) for census write_targets")
	fs.StringVar(&cfg.writeTargetsFrom, "write-targets-from", "", "start of write_targets window in RFC3339 UTC (inclusive)")
	fs.StringVar(&cfg.writeTargetsTo, "write-targets-to", "", "end of write_targets window in RFC3339 UTC (exclusive)")
	fs.StringVar(&cfg.copyID, "copy-id", "", "identifier recorded in copy.json and public.loadtest_copy_progress")
	fs.IntVar(&cfg.candidates, "candidates", 500, "candidate list size per ranking arm for largest issues")
	fs.Uint64Var(&cfg.scrubSeed, "scrub-seed", 20261201, "deterministic seed for private-text replacement")
	fs.BoolVar(&cfg.probeProjects, "probe-projects", false, "write the PROBEA and PROBEB probe projects through -server and update copy.json")
	fs.StringVar(&cfg.probeNonce, "probe-nonce", "", "optional fixed nonce for probeb<nonce> and probepop<nonce>")
	fs.BoolVar(&cfg.rank, "rank", false, "rank the largest issues through -server and update copy.json")
	fs.StringVar(&cfg.rankSide, "rank-side", "auto", "ranking side for -rank: auto, clone, or copy")
	fs.StringVar(&cfg.serverURL, "server", "", "Dispatch server base URL (required for -probe-projects and -rank)")
	fs.StringVar(&cfg.tokenFile, "token-file", "", "optional file holding the service bearer token for -server")
	fs.StringVar(&cfg.serviceUser, "service-user", "dispatch-copy", "X-Dispatch-User value for -server when -token-file is empty")
	return fs
}

func parseCopyCLI(args []string) (copyTarget, copyOptions, error) {
	var cfg copyCLIConfig
	fs := newCopyFlagSet(&cfg)
	if err := fs.Parse(args); err != nil {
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
		ProbeProjects:   cfg.probeProjects,
		ProbeNonce:      strings.TrimSpace(cfg.probeNonce),
		Rank:            cfg.rank,
		RankSide:        strings.TrimSpace(cfg.rankSide),
		ServerURL:       strings.TrimSpace(cfg.serverURL),
		TokenFile:       strings.TrimSpace(cfg.tokenFile),
		ServiceUser:     strings.TrimSpace(cfg.serviceUser),
	}

	modeCount := 0
	if cfg.checkTarget {
		modeCount++
	}
	if cfg.checkComplete {
		modeCount++
	}
	if cfg.probeProjects {
		modeCount++
	}
	if cfg.rank {
		modeCount++
	}
	if modeCount > 1 {
		return nil, copyOptions{}, errors.New("pass at most one of -check-target, -check-complete, -probe-projects, or -rank")
	}

	if cfg.checkTarget {
		return target, opts, nil
	}
	if cfg.checkComplete {
		if opts.CopyID == "" {
			return nil, copyOptions{}, errors.New("-copy-id is required for -check-complete")
		}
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
	if cfg.multiple < 1 {
		return nil, copyOptions{}, fmt.Errorf("-multiple must be >= 1, got %d", cfg.multiple)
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
	switch strings.ToLower(strings.TrimSpace(cfg.target)) {
	case "cloudsql":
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
		}
		// Name and host checks run here, before copyDatabase opens the DSN.
		if _, err := target.hostAddr(); err != nil {
			return nil, err
		}
		return target, nil
	case "incluster":
		if strings.TrimSpace(cfg.namespace) == "" {
			return nil, errors.New("-namespace is required for -target incluster")
		}
		return inClusterCopyTarget{
			DSN:         dsn,
			Namespace:   strings.TrimSpace(cfg.namespace),
			ServiceName: strings.TrimSpace(cfg.pgService),
		}, nil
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
	opts.Logger = newLogger("copy")
	_, err = copyDatabase(context.Background(), target, opts)
	return err
}
