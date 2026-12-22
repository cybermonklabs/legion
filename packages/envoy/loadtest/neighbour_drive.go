package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	mrand "math/rand/v2"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// neighbourDrainBound is how long the calls in flight when the schedule ends may take to return
// before they are cancelled and the window's end is read.
const neighbourDrainBound = 30 * time.Second

// The harness's two scripts, after pgbench's custom scripts: a CPU-heavy one that reads no table,
// and a read-heavy one that looks up $3 keys of the group's table scattered over its hot range of
// $2 rows from a random offset $1, each lookup a few index and heap blocks for little CPU, so the
// two take CPU and blocks in different proportions and a pair of rates meets both targets. The
// stride between keys, a prime, puts each key on its own heap page and mostly its own index leaf.
const (
	neighbourScriptCPU  = "cpu"
	neighbourScriptRead = "read"
)

// neighbourScriptText is each script's one statement.
var neighbourScriptText = map[string]string{
	neighbourScriptCPU:  "select count(*) from generate_series(1, 20000) as g where (g * 2654435761 + $1::int8) % 1000 < 7",
	neighbourScriptRead: "select sum(abalance) from neighbour_accounts where aid = any (array(select 1 + ($1::int8 + g * 7919) % $2::int8 from generate_series(1, $3::int8) as g))",
}

// neighbourScripts are the scripts in the order every file lists them.
var neighbourScripts = []string{neighbourScriptCPU, neighbourScriptRead}

// neighbourCalibration is what one script took a call on the run's instance in its calibration,
// from pg_stat_statements: its CPU, execution less I/O time, and its block accesses by source.
type neighbourCalibration struct {
	Script             string  `json:"script"`
	Text               string  `json:"text"`
	Seconds            float64 `json:"seconds"`
	Conns              int     `json:"conns"`
	Calls              int64   `json:"calls"`
	CPUMsPerCall       float64 `json:"cpu_ms_per_call"`
	DiskPerCall        float64 `json:"disk_blocks_per_call"`
	BufferCachePerCall float64 `json:"buffer_cache_blocks_per_call"`
}

// blocks is the script's block accesses a call, both sources.
func (c neighbourCalibration) blocks() float64 { return c.DiskPerCall + c.BufferCachePerCall }

// microsPerBlock is the script's CPU a block access, in µs, or 0 for a script that reads none.
func (c neighbourCalibration) microsPerBlock() float64 {
	if c.blocks() == 0 {
		return 0
	}
	return 1e3 * c.CPUMsPerCall / c.blocks()
}

// neighbourCalibrationOf is a script's calibration from the two readings around it.
func neighbourCalibrationOf(script, database string, start, end neighbourReadings, conns int) (neighbourCalibration, error) {
	text := neighbourScriptText[script]
	c := neighbourCalibration{Script: script, Text: text, Seconds: end.At.Sub(start.At).Seconds(), Conns: conns}
	got, _ := neighbourStatementDelta(neighbourWindowDelta(start, end), database, text)
	if got.Calls == 0 {
		return c, fmt.Errorf("the %s script's calibration on %s counted no call in pg_stat_statements", script, database)
	}
	c.Calls = got.Calls
	c.CPUMsPerCall = max(0, got.ExecMs-got.IOMs) / float64(got.Calls)
	c.DiskPerCall = float64(got.BlocksRead) / float64(got.Calls)
	c.BufferCachePerCall = float64(got.BlocksHit) / float64(got.Calls)
	return c, nil
}

// neighbourRates are a group's two scripts' calls a second.
type neighbourRates map[string]float64

// solveNeighbourRates is the pair of rates at which the CPU script and the read script together
// take cpuTarget CPU-s/s and blocksTarget block accesses a second, by their calibrations: the one
// solution of two linear equations, refused, naming why, where it is not one pair of rates of 0
// or more.
func solveNeighbourRates(cpu, read neighbourCalibration, cpuTarget, blocksTarget float64) (neighbourRates, error) {
	cA, bA := cpu.CPUMsPerCall/1e3, cpu.blocks()
	cB, bB := read.CPUMsPerCall/1e3, read.blocks()
	det := cA*bB - cB*bA
	if math.Abs(det) <= 1e-12*math.Max(cA*bB, cB*bA) || det == 0 {
		return nil, fmt.Errorf("the two scripts take CPU and blocks in one proportion (cpu: %.4f ms and %.1f blocks a call; read: %.4f ms and %.1f blocks), so no pair of rates meets two targets",
			cpu.CPUMsPerCall, bA, read.CPUMsPerCall, bB)
	}
	rCPU := (cpuTarget*bB - cB*blocksTarget) / det
	rRead := (cA*blocksTarget - bA*cpuTarget) / det
	switch {
	case rCPU < 0:
		return nil, fmt.Errorf("the read script alone at the block target of %.0f a second takes %.3f CPU-s/s, above the CPU target of %.3f, so no pair of rates of 0 or more meets both",
			blocksTarget, blocksTarget/bB*cB, cpuTarget)
	case rRead < 0:
		return nil, fmt.Errorf("the CPU script alone at the CPU target of %.3f CPU-s/s reads %.0f blocks a second, above the block target of %.0f, so no pair of rates of 0 or more meets both",
			cpuTarget, cpuTarget/cA*bA, blocksTarget)
	}
	return neighbourRates{neighbourScriptCPU: rCPU, neighbourScriptRead: rRead}, nil
}

// neighbourDriveOptions are one drive's inputs.
type neighbourDriveOptions struct {
	dsn              string
	profile          neighbourProfile
	only             []string
	duration         time.Duration
	calibration      time.Duration
	calibrationConns int
	conns            int32
	inFlight         int64
	seed             uint64
	// lookups is the keys each call of the read script looks up, and hotBytes the bytes of table
	// and index at the start of each group's table it draws them from.
	lookups  int64
	hotBytes int64
	logger   *log.Logger
	// readings reads pg_stat_statements: readNeighbourReadings, on a server that loads the
	// extension.
	readings func(ctx context.Context, conn *pgx.Conn) (neighbourReadings, error)
	// calibrate measures one script of one group on its database: calibrateNeighbourScript.
	calibrate func(ctx context.Context, opt neighbourDriveOptions, admin *pgx.Conn, pool *pgxpool.Pool, group *neighbourGroupSetup, script string) (neighbourCalibration, error)
}

// neighbourGroupSetup is one group's database as the drive found it: its pool, its table's rows,
// its hot range's rows and bytes, and the database's size.
type neighbourGroupSetup struct {
	group    neighbourGroup
	pool     *pgxpool.Pool
	rows     int64
	hotRows  int64
	hotBytes int64
	bytes    int64
}

// neighbourHotRows is how many of a table's first rows its first hotBytes of table and index hold,
// at the table's mean bytes a row: every row where the table is no larger than that.
func neighbourHotRows(rows, relationBytes, hotBytes int64) int64 {
	if relationBytes <= hotBytes {
		return rows
	}
	return max(1, int64(float64(rows)*float64(hotBytes)/float64(relationBytes)))
}

// neighbourParams are one call's parameters: for the read script a random offset within the hot
// range, the hot range's rows and the lookups; for the CPU script any number.
func neighbourParams(script string, setup *neighbourGroupSetup, lookups int64, r *mrand.Rand) []any {
	if script == neighbourScriptRead {
		return []any{r.Int64N(setup.hotRows), setup.hotRows, lookups}
	}
	return []any{r.Int64N(1 << 40)}
}

func runNeighbourDrive(args []string) error {
	fs := newCommandFlagSet("neighbour-drive", "-dsn-file <file> -profile <file> -duration <d> -out <file> [flags]",
		`Drives, on each shared clone beside the replay, the neighbour load of the profile's groups on the
test-owned databases loadgen neighbour-seed made, with two scripts of the harness's own:
  cpu:  `+neighbourScriptText[neighbourScriptCPU]+`
  read: `+neighbourScriptText[neighbourScriptRead]+`
The read script looks up -lookups keys ($3) a call, scattered over the hot range: the first rows of
the group's table that its first -hot-mb of table and index hold ($2 rows), from a random offset
($1). The hot range is what makes its block accesses mostly buffer-cache hits, as production's
neighbours' are; neighbour.json gives them by source beside the target's total.
It first calibrates each script on each group's database for -calibration, closed loop on
-calibration-conns connections, reading each one's CPU (execution − I/O time; track_io_timing must
be on) and block accesses (shared blocks hit and read) a call from pg_stat_statements, then solves
for the two rates at which the group's CPU and block accesses meet its CPU target and block target
in the profile, refusing, naming why, where no pair of rates of 0 or more does. It logs "driving
<n> groups" as the schedule starts, then drives both scripts of every group at those rates, an
open-loop Poisson schedule each, for -duration or until SIGINT or SIGTERM, whichever comes first,
dropping and counting an arrival past -in-flight calls on a database, and waits up to `+neighbourDrainBound.String()+` for
the calls in flight. pg_stat_statements is read on -dsn-file's database, which must hold the
extension, at the schedule's start and after the drain. `+neighbourFileName+` holds, for each group,
the calibration, the hot range, the rates, the targets, and the CPU and block accesses by source the
window gave its database beside them; loadgen neighbour-cpu reads the run's instance for the same
in the issue pod.`)
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN of a database that holds pg_stat_statements (required)")
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote (required)")
	duration := fs.Duration("duration", 0, "how long the schedule runs, as the replay's window (required)")
	calibration := fs.Duration("calibration", 15*time.Second, "how long each script is calibrated on each group's database before the schedule")
	calibrationConns := fs.Int("calibration-conns", 4, "connections each calibration runs its script on, back to back")
	conns := fs.Int("conns", 32, "connections to each test-owned database during the schedule")
	inFlight := fs.Int("in-flight", 0, "calls in flight on each database past which an arrival is dropped and counted (default 4 times -conns)")
	lookups := fs.Int64("lookups", 500, "keys each call of the read script looks up, scattered over the hot range")
	hotMB := fs.Int64("hot-mb", 4096, "megabytes of table and index at the start of each group's table from which the read script draws its keys, the whole table where it is smaller")
	seed := fs.Uint64("seed", 20261222, "the schedule's random seed")
	only := fs.String("groups", "", "comma-separated groups of the profile to drive, broker and daemons (default: both)")
	out := fs.String("out", "", "where "+neighbourFileName+" is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *duration <= 0:
		return errors.New("-duration is required: how long the schedule runs")
	case *calibration <= 0:
		return fmt.Errorf("-calibration must be above 0, not %s", *calibration)
	case *calibrationConns < 1 || *conns < 1:
		return errors.New("-calibration-conns and -conns must be at least 1")
	case *inFlight < 0:
		return fmt.Errorf("-in-flight must be 0 or more, not %d", *inFlight)
	case *lookups < 1:
		return fmt.Errorf("-lookups must be at least 1, not %d", *lookups)
	case *hotMB < 1:
		return fmt.Errorf("-hot-mb must be at least 1, not %d", *hotMB)
	case *out == "":
		return errors.New("-out is required: where " + neighbourFileName + " is written")
	}
	if *inFlight == 0 {
		*inFlight = 4 * *conns
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	profile, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: dsn, profile: profile, only: splitList(*only), duration: *duration,
		calibration: *calibration, calibrationConns: *calibrationConns, conns: int32(*conns), inFlight: int64(*inFlight), seed: *seed,
		lookups: *lookups, hotBytes: *hotMB << 20,
		logger: newLogger("neighbour-drive"), readings: readNeighbourReadings, calibrate: calibrateNeighbourScript})
	if err != nil {
		return err
	}
	return writeIndentedJSON(*out, f)
}

// driveNeighbours calibrates each group's scripts, solves its rates, drives them for the duration
// or until ctx ends, and answers neighbour.json.
func driveNeighbours(ctx context.Context, opt neighbourDriveOptions) (neighbourFile, error) {
	groups, err := neighbourChosenGroups(opt.profile, opt.only)
	if err != nil {
		return neighbourFile{}, err
	}
	admin, err := pgx.Connect(ctx, opt.dsn)
	if err != nil {
		return neighbourFile{}, fmt.Errorf("connect to the instance: %w", err)
	}
	defer admin.Close(context.Background())
	var ioTiming string
	if err := admin.QueryRow(ctx, "show track_io_timing").Scan(&ioTiming); err != nil {
		return neighbourFile{}, err
	}

	var setups []*neighbourGroupSetup
	defer func() {
		for _, s := range setups {
			s.pool.Close()
		}
	}()
	drives := make([]neighbourGroupDrive, len(groups))
	calls := map[*neighbourGroupSetup]map[string]*neighbourCall{}
	for i, g := range groups {
		setup, err := openNeighbourGroup(ctx, opt, g)
		if err != nil {
			return neighbourFile{}, fmt.Errorf("%s: %w", neighbourTestDatabase(g.Name), err)
		}
		setups = append(setups, setup)
		drives[i] = neighbourGroupDrive{Group: g, SeededBytes: setup.bytes, HotRows: setup.hotRows, HotBytes: setup.hotBytes, Lookups: opt.lookups}
		cal := map[string]neighbourCalibration{}
		for _, script := range neighbourScripts {
			c, err := opt.calibrate(ctx, opt, admin, setup.pool, setup, script)
			if err != nil {
				return neighbourFile{}, fmt.Errorf("%s: %w", neighbourTestDatabase(g.Name), err)
			}
			cal[script] = c
			drives[i].Calibration = append(drives[i].Calibration, c)
		}
		rates, err := solveNeighbourRates(cal[neighbourScriptCPU], cal[neighbourScriptRead], g.Target.TargetCPUSPerS, g.Blocks.TargetTotalPerS)
		if err != nil {
			return neighbourFile{}, fmt.Errorf("%s: %w", neighbourTestDatabase(g.Name), err)
		}
		calls[setup] = map[string]*neighbourCall{}
		for _, script := range neighbourScripts {
			calls[setup][script] = &neighbourCall{script: script, rate: rates[script]}
		}
		opt.logger.Printf("%s: cpu script %.3f ms and %.1f blocks a call, read script %.3f ms and %.1f blocks (%.2f µs a block, %.1f%% from the buffer cache) over %d hot rows; rates %.1f/s and %.1f/s",
			neighbourTestDatabase(g.Name), cal[neighbourScriptCPU].CPUMsPerCall, cal[neighbourScriptCPU].blocks(),
			cal[neighbourScriptRead].CPUMsPerCall, cal[neighbourScriptRead].blocks(), cal[neighbourScriptRead].microsPerBlock(),
			100*cal[neighbourScriptRead].BufferCachePerCall/max(cal[neighbourScriptRead].blocks(), 1e-9), setup.hotRows,
			rates[neighbourScriptCPU], rates[neighbourScriptRead])
	}

	start, err := opt.readings(ctx, admin)
	if err != nil {
		return neighbourFile{}, err
	}
	opt.logger.Printf("driving %d groups", len(setups))
	runNeighbourSchedule(ctx, opt, setups, calls)
	end, err := opt.readings(context.WithoutCancel(ctx), admin)
	if err != nil {
		return neighbourFile{}, err
	}
	for i, setup := range setups {
		for _, script := range neighbourScripts {
			c := calls[setup][script]
			d := neighbourDriven{Group: setup.group.Name, Script: script, Text: neighbourScriptText[script], RatePerS: c.rate,
				Fired: c.fired.Load(), Done: c.done.Load(), Errors: c.errs.Load(), Dropped: c.dropped.Load()}
			if e, ok := c.errText.Load().(string); ok {
				d.FirstError = e
			}
			drives[i].Scripts = append(drives[i].Scripts, d)
		}
	}
	return neighbourCompare(opt.profile, drives, start, end, ioTiming == "on"), nil
}

// openNeighbourGroup opens a pool on group's database and reads its table's rows, its hot range
// and the database's size, refusing a database neighbour-seed has not made.
func openNeighbourGroup(ctx context.Context, opt neighbourDriveOptions, g neighbourGroup) (*neighbourGroupSetup, error) {
	dsn, err := neighbourDSN(opt.dsn, neighbourTestDatabase(g.Name))
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("the DSN does not parse")
	}
	cfg.MaxConns = max(opt.conns, int32(opt.calibrationConns))
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	setup := &neighbourGroupSetup{group: g, pool: pool}
	var relationBytes int64
	if err := pool.QueryRow(ctx, "select coalesce(max(aid), 0), pg_total_relation_size('neighbour_accounts'), pg_database_size(current_database()) from neighbour_accounts").
		Scan(&setup.rows, &relationBytes, &setup.bytes); err != nil {
		pool.Close()
		return nil, fmt.Errorf("read its table, which loadgen neighbour-seed makes: %w", err)
	}
	if setup.rows < 1 {
		pool.Close()
		return nil, errors.New("its table holds no rows: loadgen neighbour-seed fills it")
	}
	setup.hotRows = neighbourHotRows(setup.rows, relationBytes, opt.hotBytes)
	setup.hotBytes = min(relationBytes, opt.hotBytes)
	return setup, nil
}

// calibrateNeighbourScript runs script back to back on the calibration's connections for its
// length, between two readings of pg_stat_statements, and answers what it took a call.
func calibrateNeighbourScript(ctx context.Context, opt neighbourDriveOptions, admin *pgx.Conn, pool *pgxpool.Pool, group *neighbourGroupSetup, script string) (neighbourCalibration, error) {
	var ioTiming string
	if err := admin.QueryRow(ctx, "show track_io_timing").Scan(&ioTiming); err != nil {
		return neighbourCalibration{}, err
	}
	if ioTiming != "on" {
		return neighbourCalibration{}, errors.New("track_io_timing is off on the instance, so pg_stat_statements' execution time holds the I/O time the CPU calibration must leave out")
	}
	start, err := opt.readings(ctx, admin)
	if err != nil {
		return neighbourCalibration{}, err
	}
	deadline := time.Now().Add(opt.calibration)
	var wg sync.WaitGroup
	var failed atomic.Value
	for i := range opt.calibrationConns {
		r := mrand.New(mrand.NewPCG(opt.seed, uint64(1000+i)))
		wg.Go(func() {
			for time.Now().Before(deadline) && ctx.Err() == nil {
				if _, err := pool.Exec(ctx, neighbourScriptText[script], neighbourParams(script, group, opt.lookups, r)...); err != nil {
					failed.Store(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if err, ok := failed.Load().(error); ok {
		return neighbourCalibration{}, fmt.Errorf("the %s script's calibration: %w", script, err)
	}
	end, err := opt.readings(ctx, admin)
	if err != nil {
		return neighbourCalibration{}, err
	}
	return neighbourCalibrationOf(script, neighbourTestDatabase(group.group.Name), start, end, opt.calibrationConns)
}

// neighbourCall is one script of one group the schedule sends, and its counts.
type neighbourCall struct {
	script  string
	rate    float64
	fired   atomic.Int64
	done    atomic.Int64
	errs    atomic.Int64
	dropped atomic.Int64
	errOnce sync.Once
	errText atomic.Value
}

// runNeighbourSchedule sends every call on its own open-loop schedule until the duration is over
// or ctx ends, then waits for the calls in flight, cancelling those still running after
// neighbourDrainBound.
func runNeighbourSchedule(ctx context.Context, opt neighbourDriveOptions, setups []*neighbourGroupSetup, calls map[*neighbourGroupSetup]map[string]*neighbourCall) {
	callCtx, cancelCalls := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCalls()
	begin := time.Now()
	end := begin.Add(opt.duration)
	var schedules, sent sync.WaitGroup
	stream := uint64(0)
	for _, setup := range setups {
		scripts := calls[setup]
		busy := &atomic.Int64{}
		for _, script := range neighbourScripts {
			c := scripts[script]
			stream++
			if c.rate <= 0 {
				continue
			}
			schedules.Go(func() {
				openLoop(ctx, opt.seed, stream, []rateSegment{{from: begin, rate: c.rate}}, begin, end, func(r *mrand.Rand, _ time.Time, _ bool) {
					c.fired.Add(1)
					if busy.Load() >= opt.inFlight {
						c.dropped.Add(1)
						return
					}
					busy.Add(1)
					params := neighbourParams(script, setup, opt.lookups, r)
					sent.Go(func() {
						defer busy.Add(-1)
						if _, err := setup.pool.Exec(callCtx, neighbourScriptText[script], params...); err != nil {
							c.errs.Add(1)
							c.errOnce.Do(func() { c.errText.Store(truncText(err.Error(), 300)) })
							return
						}
						c.done.Add(1)
					})
				})
			})
		}
	}
	schedules.Wait()
	drained := make(chan struct{})
	go func() {
		sent.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(neighbourDrainBound):
		cancelCalls()
		<-drained
	}
}

// truncText is text cut to n bytes, for a record that quotes it.
func truncText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[:n] + "…"
}
