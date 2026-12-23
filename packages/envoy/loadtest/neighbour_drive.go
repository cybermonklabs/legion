package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	mrand "math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// neighbourDrainBound is how long the calls in flight when the schedule ends may take to return
// before they are cancelled.
const neighbourDrainBound = 30 * time.Second

// neighbourDefaultLimit is the rows a statement's limit parameter takes.
const neighbourDefaultLimit = 100

type neighbourDriveOptions struct {
	dsn           string
	profile       neighbourProfile
	profileSHA256 string
	only          []string
	// writesOnly drives each database's writes alone, the calibration's first run.
	writesOnly bool
	// warmup is the longest time from the schedule's start to the measured hour's minute 0, the
	// replay's warm-up, and warmupMin, warmupEndFile and warmupPoll end it early as the replay's
	// (newWarmupGate); duration is how long the schedule runs in all.
	warmup        time.Duration
	warmupMin     time.Duration
	warmupEndFile string
	warmupPoll    time.Duration
	duration      time.Duration
	// minute is the length of one minute of the schedule: time.Minute, shorter only in a test.
	minute   time.Duration
	conns    int32
	inFlight int64
	seed     uint64
	logger   *log.Logger
	// readings reads pg_stat_statements: readNeighbourReadings, on a server that loads the
	// extension in the -dsn-file database.
	readings func(ctx context.Context, conn *pgx.Conn) (neighbourReadings, error)
}

func runNeighbourDrive(args []string) error {
	fs := newCommandFlagSet("neighbour-drive", "-dsn-file <file> -profile <file> -duration <d> [-warmup <d> [-warmup-end-file <file> -warmup-min <d>]] [-writes-only] -out <file> [flags]",
		`Drives, beside the replay on each shared clone, and alone on the calibration's instance, the
neighbour load of the profile on the test-owned databases loadgen neighbour-seed made: each
database's statements (own, borrowed or fitted; an idle database runs none) and its writes, open
loop, each at its calls in each minute of the profile's replayed hour. Minute m of that hour runs
in minute m of the measured hour, which starts as the warm-up ends: -warmup after the schedule, or
with -warmup-end-file at the first look for that file, every `+endFilePoll.String()+` from -warmup-min on,
that finds it, at -warmup at the latest. The warm-up is the replay's, which looks for the same
file, so that the hour aligns with the replay's measured window. The warm-up, and any time after
the hour, offers the hour's mean. A minute's calls of a statement go out evenly spread over it, so
a minute sends its schedule whole. Each parameter is drawn from the synthetic data where the
statement's text shows the column it is compared with, inserted into or set to (one row of a
table for a call's parameters on it, uniformly or by the profile's draw_skew), and otherwise by
the type Postgres's description of the prepared statement gives it; a limit takes `+fmt.Sprint(neighbourDefaultLimit)+` rows, an
offset 0. A fitted database's reads are made from its largest table with a key of one column: a
range read from a key of its tuples a read.
Each database's writes run, for each operation and each table of its share, that share of the
operation's statements in each minute, each table rounding its own schedule independently.
Each call asks for the operation's tuples a statement in that minute, carrying fractional tuples
between calls. If an operation has tuples but no measured statement in a minute, tuples decide:
its rounded tuple target divides across the table shares by largest remainder, with one
additional synthetic statement per table receiving tuples. Each such statement asks for its
table's entire allocation in that minute, without carrying tuples to another minute; the measured
statement count stays zero. An insert makes
new rows as the seed's fill makes them (keys past every row there, each foreign key a row
its table holds, every check met); an update of existing rows' first column that is no key to
itself, and a delete of existing rows no foreign key that refuses a delete refers to, each
reading its rows from a key drawn from the table, along its primary key. An insert's foreign key
refers only to one half of its table's rows by a hash of the referred key, and a delete of that
table takes only the other half, so no insert and delete running at once fail on each other's
key. A table the schema lacks, or whose update or delete has no primary key to read rows by, is
named with its share.
With -writes-only, only the writes run: the calibration's first run, whose work
(neighbour-cpu's databases) the profile's factor takes as W10 (neighbour-profile -writes-work).
A statement that does not prepare on its schema runs no call and is named with its share of its
database's work. It drops and counts an arrival past -in-flight calls on a database.
It logs "driving <n> databases" as the schedule starts, runs for -duration or until SIGINT or
SIGTERM, and waits up to `+neighbourDrainBound.String()+` for the calls in flight. Where -dsn-file's database
holds pg_stat_statements, it reads it at each measured minute's edge for the server's calls and
time. `+neighbourFileName+` holds the warm-up (warmup: start, end, ended_by file or bound, min_s and
max_s), writes_only, for each measured minute the calls the schedule held and those sent, failed
and dropped, schedule_lowest_minute_share (the lowest minute's share sent, under which a run is
void), and each database beside production's figures: its mix's source and why (source,
source_why) and the share of its work its own statements cover (own_mix_work_share); its
relations' sizes; its mix's factor in each minute (factor); its CPU and block targets in each
minute at the multiple (cpu_target_s_per_s, its share of the instance's work times the
instance's CPU, as its group's; disk_target_per_s and buffer_cache_target_per_s); each
statement's calls and mean time in each minute at the multiple beside the run's, a write's tuples
too (the schedule's, those its calls asked for and those the server wrote); and each write
operation's statements and tuples in each minute at the multiple, every table's together, beside
the statements sent and the tuples the server wrote (writes: operation, production_statements,
production_tuples, synthetic_statements, sent, tuples_written). Synthetic statements are the
additional tuple-only calls, at table and operation levels, not measured production statements.`)
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote, the calibrated one in a run (required)")
	duration := fs.Duration("duration", 0, "how long the schedule runs, the warm-up at its longest, the measured hour and any time after (required)")
	warmup := fs.Duration("warmup", 0, "the time from the schedule's start to the measured hour's start, the replay's warm-up; with -warmup-end-file, the longest warm-up")
	warmupMin := fs.Duration("warmup-min", 0, "with -warmup-end-file, the shortest warm-up: the first look for the file is this long after the schedule's start; 0 to -warmup")
	warmupEndFile := fs.String("warmup-end-file", "", "a file whose appearance ends the warm-up: looked for every "+endFilePoll.String()+" from -warmup-min on, the measured hour starting at the first look that finds it, or at -warmup")
	conns := fs.Int("conns", 16, "connections to each test-owned database")
	inFlight := fs.Int("in-flight", 0, "calls in flight on each database past which an arrival is dropped and counted (default 4 times -conns)")
	seed := fs.Uint64("seed", 20261222, "the schedule's random seed")
	only := fs.String("databases", "", "comma-separated databases of the profile to drive (default: every one)")
	writesOnly := fs.Bool("writes-only", false, "drive each database's writes alone, the calibration's first run, whose work the profile's factor takes")
	out := fs.String("out", "", "where "+neighbourFileName+" is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *duration <= 0:
		return errors.New("-duration is required: how long the schedule runs")
	case *warmup < 0:
		return fmt.Errorf("-warmup must be 0 or more, not %s", *warmup)
	case *warmupMin < 0:
		return fmt.Errorf("-warmup-min must be 0 or more, not %s", *warmupMin)
	case *warmupMin > *warmup:
		return fmt.Errorf("-warmup-min %s is more than -warmup %s: -warmup is the longest warm-up", *warmupMin, *warmup)
	case *conns < 1:
		return errors.New("-conns must be at least 1")
	case *inFlight < 0:
		return fmt.Errorf("-in-flight must be 0 or more, not %d", *inFlight)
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
	profile, sum, err := readNeighbourProfile(*profilePath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: dsn, profile: profile, profileSHA256: sum, only: splitList(*only), writesOnly: *writesOnly,
		warmup: *warmup, warmupMin: *warmupMin, warmupEndFile: *warmupEndFile, warmupPoll: endFilePoll,
		duration: *duration, minute: time.Minute, conns: int32(*conns), inFlight: int64(*inFlight), seed: *seed,
		logger: newLogger("neighbour-drive"), readings: readNeighbourReadings})
	if err != nil {
		return err
	}
	return writeCompactJSON(*out, f)
}

// writeCompactJSON writes v as one line of JSON: a file of minute arrays, for a program to read.
func writeCompactJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// neighbourDriven is one database the drive carries: its pool, its statements and their counts.
type neighbourDriven struct {
	db         neighbourDatabase
	test       string
	pool       *pgxpool.Pool
	busy       atomic.Int64
	statements []*neighbourDrivenStatement
	run        neighbourDatabaseRun
}

// neighbourDrivenStatement is one statement the schedule sends, with its draws and its counts in
// each measured minute; write is a write's, which makes its own arguments.
type neighbourDrivenStatement struct {
	s       neighbourStatement
	draw    neighbourDraw
	write   *neighbourWrite
	calls   neighbourMinutes
	mu      sync.Mutex
	run     neighbourStatementRun
	latency neighbourMinutes
}

// driveNeighbours prepares each database's statements and draws, runs the schedule for the
// duration or until ctx ends, and answers neighbour.json.
func driveNeighbours(ctx context.Context, opt neighbourDriveOptions) (neighbourFile, error) {
	dbs, err := neighbourChosenDatabases(opt.profile, opt.only)
	if err != nil {
		return neighbourFile{}, err
	}
	admin, err := pgx.Connect(ctx, opt.dsn)
	if err != nil {
		return neighbourFile{}, fmt.Errorf("connect to the instance: %w", err)
	}
	defer admin.Close(context.Background())
	file := neighbourFile{ProfileSHA256: opt.profileSHA256, Hour: opt.profile.Hour, Multiple: opt.profile.Multiple, WritesOnly: opt.writesOnly,
		Groups: opt.profile.Groups, Sources: opt.profile.Sources}
	var ioTiming string
	if err := admin.QueryRow(ctx, "show track_io_timing").Scan(&ioTiming); err != nil {
		return neighbourFile{}, err
	}
	file.IOTiming = ioTiming == "on"

	var driven []*neighbourDriven
	defer func() {
		for _, d := range driven {
			d.pool.Close()
		}
	}()
	writeBase := neighbourWriteBase(time.Now())
	for _, db := range dbs {
		var exists bool
		if err := admin.QueryRow(ctx, "select exists (select 1 from pg_database where datname = $1)", neighbourTestDatabase(db.Name)).Scan(&exists); err != nil {
			return neighbourFile{}, err
		}
		if !exists {
			run := neighbourDatabaseRunOf(db, opt.profile.Instance)
			run.Gaps = append(slices.Clone(db.Gaps), "no test database: the seed made none, so it carries no load")
			file.Databases = append(file.Databases, run)
			continue
		}
		d, err := openNeighbourDriven(ctx, opt, db, writeBase)
		if err != nil {
			return neighbourFile{}, fmt.Errorf("%s: %w", neighbourTestDatabase(db.Name), err)
		}
		driven = append(driven, d)
		opt.logger.Printf("%s: %s, %d statements run on its schema, %d do not (%.3f of its time), %d writes cannot be made",
			d.test, db.Source, len(d.statements), len(d.run.NotRun), d.run.NotRunShare, len(d.run.WritesNotRun))
	}

	begin := time.Now()
	file.DriveStart = begin
	warm := newWarmupGate(begin, opt.warmupMin, opt.warmup, opt.warmupEndFile, opt.warmupPoll)
	// The warm-up's watcher and the reads at the measured minutes' edges end with the schedule.
	sideCtx, stopSide := context.WithCancel(ctx)
	var sideWG sync.WaitGroup
	sideWG.Go(func() { warm.watch(sideCtx) })
	readings := make([]neighbourReadings, 61)
	var serverNote string
	if opt.readings == nil {
		serverNote = "no pg_stat_statements reader"
	} else if _, err := opt.readings(ctx, admin); err != nil {
		serverNote = err.Error()
	}
	opt.logger.Printf("driving %d databases", len(driven))
	if serverNote == "" {
		sideWG.Go(func() {
			windowStart, ok := warm.wait(sideCtx)
			for m := range readings {
				if !ok || !sleepUntil(sideCtx, windowStart.Add(time.Duration(m)*opt.minute)) {
					serverNote = "the drive stopped before the measured hour's end"
					return
				}
				r, err := opt.readings(context.WithoutCancel(ctx), admin)
				if err != nil {
					serverNote = err.Error()
					return
				}
				readings[m] = r
			}
		})
	}
	runNeighbourSchedule(ctx, opt, driven, warm, begin.Add(opt.duration))
	stopSide()
	sideWG.Wait()
	file.DriveEnd = time.Now()
	file.Warmup = warm.record()
	if windowStart, ok := warm.ended(); ok {
		file.WindowStart, file.WindowEnd = windowStart, windowStart.Add(60*opt.minute)
	}

	for _, d := range driven {
		for _, s := range d.statements {
			for m := range s.run.RunMeanMs {
				if sent := s.run.Sent[m] + s.run.Errors[m]; sent > 0 {
					s.run.RunMeanMs[m] = s.latency[m] / float64(sent)
				}
			}
			d.run.Statements = append(d.run.Statements, s.run)
			if s.write != nil {
				d.run.countWrite(s.write.op, s.run)
			}
		}
		file.Databases = append(file.Databases, d.run)
	}
	file.ServerNote = serverNote
	if serverNote == "" {
		file.ServerStatements = true
		serverMinutes(file.Databases, readings)
	}
	file.ScheduleMinutes, file.ScheduleLowestMinuteShare, file.ScheduleSentShare = scheduleMinutes(file.Databases)
	return file, nil
}

// openNeighbourDriven opens a database's pool, reads its sizes, prepares its statements (made
// from its schema where it is fitted; none with writesOnly) and their draws, and its writes, whose
// inserts number their rows from writeBase.
func openNeighbourDriven(ctx context.Context, opt neighbourDriveOptions, db neighbourDatabase, writeBase int64) (*neighbourDriven, error) {
	d := &neighbourDriven{db: db, test: neighbourTestDatabase(db.Name)}
	d.run = neighbourDatabaseRunOf(db, opt.profile.Instance)
	dsn, err := neighbourDSN(opt.dsn, d.test)
	if err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("the DSN does not parse")
	}
	cfg.MaxConns = opt.conns
	if d.pool, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		return nil, err
	}
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		d.pool.Close()
		return nil, fmt.Errorf("connect: %w (loadgen neighbour-seed makes the database)", err)
	}
	defer conn.Release()
	if err := conn.QueryRow(ctx, "select pg_database_size(current_database())").Scan(&d.run.RunBytes); err != nil {
		return d, err
	}
	for _, r := range db.Relations {
		d.run.ProductionBytes += r.Bytes
		rr := neighbourRelationRun{Name: r.Name, Kind: r.Kind, ProductionBytes: r.Bytes}
		size := "pg_table_size"
		if r.Kind == "index" {
			size = "pg_relation_size"
		}
		if err := conn.QueryRow(ctx, "select "+size+"(to_regclass($1)) ", r.Name).Scan(&rr.RunBytes); err != nil {
			return d, fmt.Errorf("read %s's size: %w", r.Name, err)
		}
		d.run.Relations = append(d.run.Relations, rr)
	}
	cols, err := readNeighbourColumns(ctx, conn.Conn())
	if err != nil {
		return d, err
	}
	statements := db.Statements
	limit := int64(neighbourDefaultLimit)
	switch {
	case opt.writesOnly:
		statements = nil
	case db.Fitted != nil:
		if statements, err = neighbourFittedStatements(ctx, conn.Conn(), db); err != nil {
			return d, err
		}
		limit = int64(min(1000, math.Round(db.Fitted.TuplesPerRead)))
	}
	pools := map[string]neighbourPool{}
	needs := map[string][]string{}
	for _, s := range statements {
		ds := &neighbourDrivenStatement{s: s, calls: s.Calls}
		ds.run = neighbourStatementRun{Hash: s.Hash, Text: s.Text, Origin: s.Origin, Share: s.Share,
			ProductionCalls: s.Calls, ProductionMeanMs: productionMeanMs(s)}
		desc, err := conn.Conn().Prepare(ctx, "", s.Text)
		if err != nil {
			d.run.NotRun = append(d.run.NotRun, neighbourNotRun{Hash: s.Hash, Text: s.Text, Error: truncText(err.Error(), 300), Share: s.Share})
			d.run.NotRunShare += s.Share
			continue
		}
		ds.run.Params = inferNeighbourParams(s.Text, desc.ParamOIDs, cols)
		for _, p := range ds.run.Params {
			if p.Kind == paramColumn {
				needs[p.Table] = append(needs[p.Table], p.Column)
			}
		}
		ds.draw = neighbourDraw{params: ds.run.Params, skew: db.Distribution.DrawSkew, limit: limit}
		d.statements = append(d.statements, ds)
	}
	for table, columns := range needs {
		pool, err := readNeighbourPool(ctx, conn, table, columns)
		if err != nil {
			return d, err
		}
		pool.skewed(db.Distribution.DrawSkew)
		pools[table] = pool
	}
	for _, s := range d.statements {
		s.draw.pools = pools
	}
	writes, notRun, err := neighbourWriteStatements(ctx, conn.Conn(), db, writeBase)
	if err != nil {
		return d, err
	}
	d.statements = append(d.statements, writes...)
	d.run.WritesNotRun = notRun
	return d, nil
}

// neighbourFittedStatements is a fitted database's read, made from its largest table with a key
// of one column, at its reads' calls in each minute: a range read from a key that fetches the
// tuples a read fetched.
func neighbourFittedStatements(ctx context.Context, conn *pgx.Conn, db neighbourDatabase) ([]neighbourStatement, error) {
	var table, key string
	err := conn.QueryRow(ctx, `select format('%I.%I', n.nspname, c.relname), a.attname from pg_index i
		join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum = i.indkey[0]
		where i.indisprimary and i.indnatts = 1 and n.nspname not in ('pg_catalog', 'information_schema')
		order by pg_table_size(c.oid) desc, 1 limit 1`).Scan(&table, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.New("it is fitted, and its schema holds no table with a key of one column to fit its reads to")
	}
	if err != nil {
		return nil, err
	}
	k := pgx.Identifier{key}.Sanitize()
	tuples := max(1, int64(min(1000, math.Round(db.Fitted.TuplesPerRead))))
	return []neighbourStatement{
		{Hash: "fitted-read", Text: fmt.Sprintf("select * from %s where %s >= $1 order by %s limit %d", table, k, k, tuples), Origin: neighbourSourceFitted, Calls: db.Fitted.Selects},
	}, nil
}

// runNeighbourSchedule sends each statement's calls until end: through the warm-up (warm) the
// hour's mean in each minute from its start, then from the warm-up's end its calls of minute m of
// the profile's hour in minute m of the measured hour, and the hour's mean in every minute after
// it. Each minute's calls go out evenly spread over it from a phase of the statement's own, the
// fraction of a call a minute carried to the next. The measured hour's calls are planned before
// any is sent, so a minute the drive stopped before still counts what it held. It waits for the
// calls in flight, cancelling those still running after neighbourDrainBound.
func runNeighbourSchedule(ctx context.Context, opt neighbourDriveOptions, driven []*neighbourDriven, warm *spanEnd, end time.Time) {
	callCtx, cancelCalls := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelCalls()
	var schedules, sent sync.WaitGroup
	stream := uint64(0)
	for _, d := range driven {
		for _, s := range d.statements {
			stream++
			r := mrand.New(mrand.NewPCG(opt.seed, stream))
			phase := r.Float64()
			mean := s.calls.sum() / 60
			var hour [60]int
			carry := 0.0
			for m := range hour {
				hour[m] = int(math.Floor(carry + s.calls[m]))
				carry += s.calls[m] - float64(hour[m])
				hour[m] += int(s.run.SyntheticStatements[m])
				mean += float64(s.run.SyntheticStatements[m]) / 60
				s.run.Scheduled[m] = int64(hour[m])
			}
			spread := func(slot time.Time, i, n int) time.Time {
				return slot.Add(time.Duration((float64(i) + phase) / float64(n) * float64(opt.minute)))
			}
			send := func(measured bool, m int) {
				if d.busy.Load() >= opt.inFlight {
					s.count(measured, m, func(run *neighbourStatementRun) { run.Dropped[m]++ })
					return
				}
				d.busy.Add(1)
				var args []any
				var tuples int64
				if s.write != nil {
					args, tuples = s.write.args(r, measured, m)
				} else {
					args = s.draw.args(r)
				}
				sent.Go(func() {
					defer d.busy.Add(-1)
					started := time.Now()
					tag, err := d.pool.Exec(callCtx, s.s.Text, args...)
					took := float64(time.Since(started).Microseconds()) / 1e3
					s.count(measured, m, func(run *neighbourStatementRun) {
						s.latency[m] += took
						if err != nil {
							run.Errors[m]++
							if run.FirstError == "" {
								run.FirstError = truncText(err.Error(), 300)
							}
							return
						}
						run.Sent[m]++
						if s.write != nil {
							run.Tuples[m] += tuples
							run.TuplesWritten[m] += tag.RowsAffected()
						}
					})
				})
			}
			schedules.Go(func() {
				warmCarry := 0.0
			warmup:
				for slot := warm.start; ; slot = slot.Add(opt.minute) {
					if !slot.Before(end) {
						return
					}
					if !warm.waitBefore(ctx, slot) {
						break
					}
					n := int(math.Floor(warmCarry + mean))
					warmCarry += mean - float64(n)
					for i := range n {
						at := spread(slot, i, n)
						if !at.Before(end) {
							return
						}
						if !warm.waitBefore(ctx, at) {
							break warmup
						}
						send(false, 0)
					}
				}
				windowStart, ok := warm.wait(ctx)
				if !ok {
					return
				}
				for k := 0; ; k++ {
					slot := windowStart.Add(time.Duration(k) * opt.minute)
					if !slot.Before(end) {
						return
					}
					measured, n := k < 60, 0
					if measured {
						n = hour[k]
					} else {
						n = int(math.Floor(carry + mean))
						carry += mean - float64(n)
					}
					for i := range n {
						at := spread(slot, i, n)
						if !at.Before(end) || !sleepUntil(ctx, at) {
							return
						}
						send(measured, k)
					}
				}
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

// count records an outcome of a call that arrived in measured minute m; one outside the measured
// hour counts in no minute.
func (s *neighbourDrivenStatement) count(measured bool, m int, record func(run *neighbourStatementRun)) {
	if !measured {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record(&s.run)
}
