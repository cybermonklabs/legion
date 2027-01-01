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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const neighbourDrainBound = 30 * time.Second

const neighbourDefaultLimit = 100

type neighbourDriveOptions struct {
	dsn           string
	profile       neighbourProfile
	profileSHA256 string
	only          []string
	warmup        time.Duration
	warmupMin     time.Duration
	warmupEndFile string
	warmupPoll    time.Duration
	fullMinute    bool
	sqlProxy      bool
	duration      time.Duration
	startMinute   int
	minutes       int
	minute        time.Duration
	conns         int32
	inFlight      int64
	seed          uint64
	logger        *log.Logger
	readings      func(ctx context.Context, conn *pgx.Conn) (neighbourReadings, error)
	speedMinutes  []int
}

func runNeighbourDrive(args []string) error {
	fs := newCommandFlagSet("neighbour-drive", "-dsn-file <file> -profile <file> -duration <d> [-warmup <d> [-warmup-end-file <file> -warmup-min <d>]] [-start-minute <n> -minutes <n>] -out <file> [flags]",
		`Drives, beside the replay on each shared clone, and alone on the calibration's instance, the
neighbour load of the profile on the test-owned databases loadgen neighbour-seed made: each
database's statements (own, borrowed or fitted; an idle database runs none) and its writes, open
loop, each at its calls in each selected minute of the profile's replayed hour, a read's as trials
set them where the profile holds a setting (neighbour-profile -trials), and the calls that
production makes of the database beyond those (unnamed): half of its utility calls are
transactions, each a start and an end around reads of one row by its key, and for each transaction
that production has beyond these and the statements one such read runs alone. With -start-minute S
and -minutes W, profile minute m runs in window minute m-S; 0 minutes means the rest of the hour.
The measured window starts as the warm-up ends: -warmup after the schedule's start, or
with -warmup-end-file at the first look for that file, every `+endFilePoll.String()+` from -warmup-min on,
that finds it, at -warmup at the latest. The warm-up is the replay's, which looks for the same
file, so that the window aligns with the replay's measured window. The warm-up, and any time after
the window, offers the hour's mean. A minute's calls go out evenly spread over it, so
each minute sends its schedule whole. Each parameter is drawn from the synthetic data where the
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
its table holds, one that no row refers to yet where the table takes one row for each), and makes
as many as it takes for its tuples to meet every check; an update of existing rows' first column
that is no key to itself, and a delete of existing rows no foreign key that refuses a delete
refers to, each reading its rows from a key drawn from the table, along its primary key and on
from its first row past the last, and passing over the rows that another write holds. Where the
profile deletes from a table and inserts rows that refer to it, the inserts refer only to one half
of its rows by a hash of the referred key and the deletes take only the other half, so no insert
and delete running at once fail on each other's key. A table that the profile gives upserts takes
those calls, each an insert of one row it holds, chosen by its key, that updates the row on
conflict, and the operation's other tables share its other statements and tuples. A table the
schema lacks, or whose update or delete has no primary key to read rows by, is named with its
share.
A statement that does not prepare on its schema runs no call and is named with its share of its
database's work. It drops and counts an arrival past -in-flight calls on a database.
It logs "driving <n> databases" as the schedule starts, runs for -duration or until SIGINT or
SIGTERM, and waits up to `+neighbourDrainBound.String()+` for the calls in flight. Where -dsn-file's database
holds pg_stat_statements, it reads it at each measured minute's edge for the server's calls and
time. `+neighbourFileName+` holds start_minute and minutes, the selected span with arrays still indexed
by hour minute; the warm-up (warmup: start, end, ended_by file or bound, min_s and max_s); how
trials set the profile's reads (setting, none where the profile holds none); in each minute the mean
number of the instance's sessions that wait for their client to take their rows (sending_sessions, null
where no count was read); the
fixed computation of server-speed, timed three times before the load and once in minutes 45, 46 and 49
where they run (server_speed); why such a reading failed (load_note); for each
selected minute the calls held and those sent, failed and dropped; schedule_lowest_minute_share (the
lowest selected minute's share sent, under which a run is
void), and each database beside production's figures: its mix's source and why (source,
source_why) and the share of its work its own statements cover (own_mix_work_share); its
relations' sizes; its mix's factor in each minute (factor); its CPU and block targets in each
minute at the multiple (cpu_target_s_per_s, its share of the instance's work times the
instance's CPU, as its group's; disk_target_per_s and buffer_cache_target_per_s); each
statement's calls in each minute as the profile holds them (profile_calls: a read's are not ten
times production's where trials set them) and its mean time in production,
beside the run's calls and mean time, a write's tuples
too (the schedule's, those its calls asked for and those the server wrote); and each write
operation's statements and tuples in each minute at the multiple, every table's together, beside
the statements sent and the tuples the server wrote (writes: operation, production_statements,
production_tuples, synthetic_statements, sent, tuples_written). Synthetic statements are the
additional tuple-only calls, at table and operation levels, not measured production statements.
A read that the profile has
serialize runs above production's own calls (production_calls) as explain (analyze, serialize binary,
buffers), whose rows the server makes and does not send: each minute's added_calls, their mean time,
the I/O in it and the planning beside it (added_mean_ms, added_io_mean_ms, added_plan_mean_ms), their
blocks, rows and output bytes (added_blocks, added_plan_blocks, added_rows, added_bytes) come from the
explains' answers, and server_calls and the other server figures are the plain calls' alone. The
warmup_ figures are the same of the warm-up.`)
	dsnFile := fs.String("dsn-file", "", "file holding the run instance's login as a Postgres DSN (required)")
	profilePath := fs.String("profile", "", "the profile loadgen neighbour-profile wrote, the calibrated one in a run (required)")
	duration := fs.Duration("duration", 0, "how long the schedule runs, including warm-up, the measured window and any time after (required)")
	warmup := fs.Duration("warmup", 0, "the time from the schedule's start to the measured window's start, the replay's warm-up; with -warmup-end-file, the longest warm-up")
	warmupMin := fs.Duration("warmup-min", 0, "with -warmup-end-file, the shortest warm-up: the first look for the file is this long after the schedule's start; 0 to -warmup")
	warmupEndFile := fs.String("warmup-end-file", "", "a file whose appearance ends the warm-up: looked for every "+endFilePoll.String()+" from -warmup-min on, the measured window starting at the first look that finds it, or at -warmup")
	fullMinute := fs.Bool("full-minute", false, fullMinuteUsage+". The log's \"driving\" line gives the time that the warm-up counts from, for loadgen run -warmup-from")
	sqlProxy := fs.Bool("sql-proxy", false, "record that the load connects through the Auth Proxy; neighbour-cpu requires its cgroup samples beside the output")
	startMinute := fs.Int("start-minute", 0, "first measured minute of the profile's replayed hour, 0 to 59; begins as warm-up ends")
	minutes := fs.Int("minutes", 0, "consecutive measured minutes from -start-minute; 0 means the rest of the hour, otherwise positive with start + minutes at most 60")
	conns := fs.Int("conns", 16, "connections to each test-owned database")
	inFlight := fs.Int("in-flight", 0, "calls in flight on each database past which an arrival is dropped and counted (default 4 times -conns)")
	seed := fs.Uint64("seed", 20261222, "the schedule's random seed")
	only := fs.String("databases", "", "comma-separated databases of the profile to drive (default: every one)")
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
	if err := checkNeighbourWindow(*startMinute, *minutes); err != nil {
		return err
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
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: dsn, profile: profile, profileSHA256: sum, only: splitList(*only),
		warmup: *warmup, warmupMin: *warmupMin, warmupEndFile: *warmupEndFile, warmupPoll: endFilePoll, fullMinute: *fullMinute, sqlProxy: *sqlProxy,
		duration: *duration, startMinute: *startMinute, minutes: *minutes, minute: time.Minute, conns: int32(*conns), inFlight: int64(*inFlight), seed: *seed,
		logger: newLogger("neighbour-drive"), readings: readNeighbourReadings, speedMinutes: neighbourSpeedMinutes})
	if err != nil {
		return err
	}
	return writeCompactJSON(*out, f)
}

func writeCompactJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

type neighbourDriven struct {
	db         neighbourDatabase
	test       string
	pool       *pgxpool.Pool
	ioTiming   bool
	busy       atomic.Int64
	statements []*neighbourDrivenStatement
	run        neighbourDatabaseRun
}

// neighbourDrivenStatement sends s as often as calls says in each minute, or, of the unnamed calls, as
// many units. Of those calls, the server runs as many as added says as addedText, and sends none of their
// rows.
type neighbourDrivenStatement struct {
	s           neighbourStatement
	draw        neighbourDraw
	write       *neighbourWrite
	unnamed     *neighbourUnnamed
	calls       neighbourMinutes
	added       neighbourMinutes
	addedText   string
	mu          sync.Mutex
	run         neighbourStatementRun
	latency     neighbourMinutes
	addedReads  [60]neighbourAddedReads
	addedWarmup neighbourAddedReads
}

func driveNeighbours(ctx context.Context, opt neighbourDriveOptions) (neighbourFile, error) {
	if err := checkNeighbourWindow(opt.startMinute, opt.minutes); err != nil {
		return neighbourFile{}, err
	}
	opt.minutes = neighbourWindowMinutes(opt.startMinute, opt.minutes)
	dbs, err := neighbourChosenDatabases(opt.profile, opt.only)
	if err != nil {
		return neighbourFile{}, err
	}
	admin, err := pgx.Connect(ctx, opt.dsn)
	if err != nil {
		return neighbourFile{}, fmt.Errorf("connect to the instance: %w", err)
	}
	defer admin.Close(context.Background())
	file := neighbourFile{ProfileSHA256: opt.profileSHA256, Hour: opt.profile.Hour, Multiple: opt.profile.Multiple, Setting: opt.profile.Setting.posted(),
		StartMinute: opt.startMinute, Minutes: opt.minutes, Only: opt.only, Groups: opt.profile.Groups, Sources: opt.profile.Sources, SQLProxy: opt.sqlProxy}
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
		if !exists && (len(db.Statements) > 0 || db.Fitted != nil || db.Writes != nil) {
			return neighbourFile{}, fmt.Errorf("the profile gives %s a load and the instance holds no test database %s: neighbour-seed made none", db.Name, neighbourTestDatabase(db.Name))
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
		d.ioTiming = file.IOTiming
		driven = append(driven, d)
		opt.logger.Printf("%s: %s, %d statements run on its schema, %d do not (%.3f of its time), %d writes cannot be made",
			d.test, db.Source, len(d.statements), len(d.run.NotRun), d.run.NotRunShare, len(d.run.WritesNotRun))
	}

	var load neighbourLoadReadings
	var idle []neighbourSpeedMinute
	if len(opt.speedMinutes) > 0 {
		if idle, err = timeServerSpeed(ctx, opt.dsn, neighbourIdleSpeeds); err != nil {
			load.failed(fmt.Errorf("time the fixed computation before the load: %w", err))
		}
	}
	begin := time.Now()
	file.DriveStart = begin
	warm := newWarmupGate(begin, opt.warmupMin, opt.warmup, opt.warmupEndFile, opt.warmupPoll, opt.fullMinute)
	sideCtx, stopSide := context.WithCancel(ctx)
	var sideWG sync.WaitGroup
	sideWG.Go(func() { warm.watch(sideCtx) })
	readings := make([]neighbourReadings, opt.minutes+1)
	var atStart neighbourReadings
	var serverNote string
	if opt.readings == nil {
		serverNote = "no pg_stat_statements reader"
	} else if atStart, err = opt.readServer(ctx, admin); err != nil {
		serverNote = err.Error()
	}
	opt.logger.Printf("driving %d databases, the warm-up from %s", len(driven), begin.UTC().Format(time.RFC3339Nano))
	if serverNote == "" {
		sideWG.Go(func() {
			windowStart, ok := warm.wait(sideCtx)
			for m := range readings {
				if !ok || !sleepUntil(sideCtx, windowStart.Add(time.Duration(m)*opt.minute)) {
					serverNote = "the drive stopped before the measured window's end"
					return
				}
				r, err := opt.readServer(context.WithoutCancel(ctx), admin)
				if err != nil {
					serverNote = err.Error()
					return
				}
				readings[m] = r
			}
		})
	}
	sideWG.Go(func() { load.take(sideCtx, opt, warm) })
	runNeighbourSchedule(ctx, opt, driven, warm, begin.Add(opt.duration))
	stopSide()
	sideWG.Wait()
	file.SendingSessions, file.ServerSpeed, file.LoadNote = load.sending(), append(idle, load.speed...), load.note
	file.DriveEnd = time.Now()
	file.Warmup = warm.record()
	if windowStart, ok := warm.ended(); ok {
		file.WindowStart, file.WindowEnd = windowStart, windowStart.Add(time.Duration(opt.minutes)*opt.minute)
	}

	for _, d := range driven {
		for _, s := range d.statements {
			for m := range s.run.RunMeanMs {
				if sent := s.run.Sent[m] + s.run.Errors[m]; sent > 0 {
					s.run.RunMeanMs[m] = s.latency[m] / float64(sent)
				}
			}
			s.recordAdded()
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
		serverMinutes(file.Databases, readings, opt.startMinute)
		serverWarmup(file.Databases, atStart, readings[0])
	}
	file.ScheduleMinutes, file.ScheduleLowestMinuteShare, file.ScheduleSentShare = scheduleMinutes(file.Databases, opt.startMinute, opt.minutes)
	return file, nil
}

// readServer reads the counters once more on a connection of its own where the first read fails: a
// minute without them leaves the whole window without the server's figures.
func (opt neighbourDriveOptions) readServer(ctx context.Context, conn *pgx.Conn) (neighbourReadings, error) {
	r, err := opt.readings(ctx, conn)
	if err == nil {
		return r, nil
	}
	again, connErr := pgx.Connect(ctx, opt.dsn)
	if connErr != nil {
		return r, errors.Join(err, connErr)
	}
	defer func() { _ = again.Close(ctx) }()
	return opt.readings(ctx, again)
}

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
	// pgx closes a connection after an hour, which would open and prepare every one of them again at once
	// inside the measured hour.
	cfg.MaxConnLifetime = 24 * time.Hour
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
		rr := neighbourRelationRun{Name: r.Name, Kind: r.Kind, ProductionBytes: r.Bytes, Rows: r.Rows, Churn: r.Churn}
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
	if db.Fitted != nil {
		if statements, err = neighbourFittedStatements(ctx, conn.Conn(), db); err != nil {
			return d, err
		}
		limit = int64(min(1000, math.Round(db.Fitted.TuplesPerRead)))
	}
	pools := map[string]neighbourPool{}
	needs := map[string][]string{}
	for _, s := range statements {
		ds := &neighbourDrivenStatement{s: s, calls: s.Calls}
		ds.run = neighbourStatementRun{Hash: s.Hash, Text: s.Text, Origin: s.Origin, Serialize: s.Serialize, Share: s.Share,
			ProfileCalls: s.Calls, ProductionMeanMs: productionMeanMs(s)}
		text, desc, err := prepareNeighbourStatement(ctx, conn.Conn(), s.Text)
		if err != nil {
			d.run.NotRun = append(d.run.NotRun, neighbourNotRun{Hash: s.Hash, Text: s.Text, Error: truncText(err.Error(), 300), Share: s.Share})
			d.run.NotRunShare += s.Share
			continue
		}
		if ds.added, err = neighbourAddedCalls(db, s, opt.profile.Multiple); err != nil {
			return d, err
		}
		ds.s.Text, ds.run.Text, ds.addedText = text, text, neighbourAddedPrefix+text
		ds.run.Params = inferNeighbourParams(text, desc.ParamOIDs, cols)
		for _, p := range ds.run.Params {
			if p.Kind == paramColumn {
				needs[p.Table] = append(needs[p.Table], p.Column)
			}
		}
		ds.draw = neighbourDraw{params: ds.run.Params, skew: db.Distribution.DrawSkew, limit: limit, list: neighbourArrayValues}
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
		if err := s.fitLists(ctx, conn.Conn(), mrand.New(mrand.NewPCG(opt.seed, 0))); err != nil {
			return d, err
		}
	}
	writes, notRun, err := neighbourWriteStatements(ctx, conn.Conn(), db, writeBase)
	if err != nil {
		return d, err
	}
	d.statements = append(d.statements, writes...)
	d.run.WritesNotRun = notRun
	unnamed, err := neighbourUnnamedCalls(ctx, conn, d, opt.profile.Multiple)
	if err != nil {
		return d, err
	}
	if unnamed != nil {
		d.statements = append(d.statements, unnamed)
	}
	return d, nil
}

const neighbourOriginUnnamed = "unnamed"

// neighbourUnnamed is, in each minute, the calls that production makes of a database beyond those of
// its statements: the transactions, each with a start and an end that are calls of their own, the reads
// inside them, and the reads that run alone.
type neighbourUnnamed struct{ transactions, inside, alone neighbourMinutes }

// unit is the i-th thing sent in a minute, or in a mean minute of the hour outside the measured window:
// one read, or a transaction and the reads inside it, each spread evenly over the minute.
func (u neighbourUnnamed) unit(measured bool, m, i int) (reads int, transaction bool) {
	at := func(v neighbourMinutes) float64 {
		if measured {
			return v[m]
		}
		return v.sum() / 60
	}
	transactions := at(u.transactions)
	upTo := func(i int, share float64) int { return int(math.Floor(float64(i) * share)) }
	share := ratio(transactions, transactions+at(u.alone))
	n := upTo(i, share)
	if upTo(i+1, share) == n {
		return 1, false
	}
	each := at(u.inside) / transactions
	return upTo(n+1, each) - upTo(n, each), true
}

// neighbourUnnamedCalls brings d to production's calls: Query Insights counts every call and names few
// of the short ones, and each costs the server CPU whatever it reads. A program's transaction sends a
// start and an end, which production counts as utility calls, so half of those is its transactions. The
// transactions that production has beyond these and d's own statements are one statement each. The rest
// reads one row by its key. Reads that trials set above production's calls take none of these away. It is
// nil where d's statements make production's calls already.
func neighbourUnnamedCalls(ctx context.Context, conn *pgxpool.Conn, d *neighbourDriven, multiple float64) (*neighbourDrivenStatement, error) {
	production := make([]neighbourMinutes, len(d.statements))
	for i, s := range d.statements {
		production[i] = s.calls
		if s.write == nil {
			production[i] = d.db.namedCalls(s.s, multiple)
		}
	}
	var u neighbourUnnamed
	var calls, units neighbourMinutes
	for m := range calls {
		named := 0.0
		for i, s := range d.statements {
			named += production[i][m] + float64(s.run.SyntheticStatements[m])
		}
		target := d.db.Target
		calls[m] = max(0, target.Calls[m]-named)
		u.transactions[m] = min(target.Utility[m], calls[m]) / 2
		u.inside[m] = calls[m] - 2*u.transactions[m]
		if u.transactions[m] == 0 {
			u.alone[m] = u.inside[m]
		} else {
			u.alone[m] = min(u.inside[m], max(0, target.Transactions[m]-u.transactions[m]-named))
		}
		u.inside[m] -= u.alone[m]
		units[m] = u.transactions[m] + u.alone[m]
	}
	if calls.sum() == 0 {
		return nil, nil
	}
	table, key, err := neighbourKeyedTable(ctx, conn.Conn())
	if err != nil {
		return nil, fmt.Errorf("its unnamed calls: %w", err)
	}
	k := pgx.Identifier{key}.Sanitize()
	text := fmt.Sprintf("select %s from %s where %s = $1", k, table, k)
	desc, err := conn.Conn().Prepare(ctx, "", text)
	if err != nil {
		return nil, err
	}
	params := []neighbourParam{{N: 1, Kind: paramColumn, Table: table, Column: key, oid: desc.ParamOIDs[0]}}
	pool, err := readNeighbourPool(ctx, conn, table, []string{key})
	if err != nil {
		return nil, err
	}
	return &neighbourDrivenStatement{calls: units, unnamed: &u, s: neighbourStatement{Hash: neighbourOriginUnnamed, Origin: neighbourOriginUnnamed, Calls: calls, Text: text},
		run:  neighbourStatementRun{Hash: neighbourOriginUnnamed, Text: text, Origin: neighbourOriginUnnamed, Params: params, ProfileCalls: calls, Transactions: new([60]int64)},
		draw: neighbourDraw{params: params, pools: map[string]neighbourPool{table: pool}}}, nil
}

func neighbourKeyedTable(ctx context.Context, conn *pgx.Conn) (table, key string, err error) {
	err = conn.QueryRow(ctx, `select format('%I.%I', n.nspname, c.relname), a.attname from pg_index i
		join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum = i.indkey[0]
		where i.indisprimary and i.indnatts = 1 and n.nspname not in ('pg_catalog', 'information_schema')
		order by pg_table_size(c.oid) desc, 1 limit 1`).Scan(&table, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		err = errors.New("its schema holds no table with a key of one column to fit a read to")
	}
	return table, key, err
}

func neighbourFittedStatements(ctx context.Context, conn *pgx.Conn, db neighbourDatabase) ([]neighbourStatement, error) {
	table, key, err := neighbourKeyedTable(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("it is fitted: %w", err)
	}
	k := pgx.Identifier{key}.Sanitize()
	tuples := max(1, int64(min(1000, math.Round(db.Fitted.TuplesPerRead))))
	return []neighbourStatement{
		{Hash: neighbourFittedReadHash, Text: fmt.Sprintf("select * from %s where %s >= $1 order by %s limit %d", table, k, k, tuples), Origin: neighbourSourceFitted, Calls: db.Fitted.Selects},
	}, nil
}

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
			mean, addedMean := s.calls.sum()/60, s.added.sum()/60
			var hour, hourAdded [60]int
			carry := 0.0
			var addedCarry neighbourCarry
			for m := range hour {
				hour[m] = int(math.Floor(carry + s.calls[m]))
				carry += s.calls[m] - float64(hour[m])
				hourAdded[m] = addedCarry.take(s.added[m], hour[m])
				hour[m] += int(s.run.SyntheticStatements[m])
				mean += float64(s.run.SyntheticStatements[m]) / 60
				if m >= opt.startMinute && m < opt.startMinute+opt.minutes {
					for i := range hour[m] {
						_, _, n := s.unit(true, m, i)
						s.run.Scheduled[m] += n
					}
				}
			}
			spread := func(slot time.Time, i, n int) time.Time {
				return slot.Add(time.Duration((float64(i) + phase) / float64(n) * float64(opt.minute)))
			}
			send := func(measured bool, m, i int, added bool, into *neighbourAddedReads) {
				statements, transaction, calls := s.unit(measured, m, i)
				if d.busy.Load() >= opt.inFlight {
					s.count(measured, m, func(run *neighbourStatementRun) { run.Dropped[m] += calls })
					return
				}
				d.busy.Add(1)
				args := make([][]any, statements)
				var tuples int64
				for i := range args {
					if s.write != nil {
						args[i], tuples = s.write.args(r, measured, m)
					} else {
						args[i] = s.draw.args(r)
					}
				}
				sent.Go(func() {
					defer d.busy.Add(-1)
					started := time.Now()
					var tag pgconn.CommandTag
					var err error
					if added {
						var read neighbourAddedRead
						if read, err = explainNeighbourRead(callCtx, d.pool, s.addedText, args[0], d.ioTiming); err == nil {
							s.countAdded(into, read)
						}
					} else {
						tag, err = sendNeighbourUnit(callCtx, d.pool, s.s.Text, args, transaction)
					}
					took := float64(time.Since(started).Microseconds()) / 1e3
					s.count(measured, m, func(run *neighbourStatementRun) {
						s.latency[m] += took
						if err != nil {
							run.Errors[m] += calls
							if run.FirstError == "" {
								run.FirstError = truncText(err.Error(), 300)
							}
							return
						}
						run.Sent[m] += calls
						if run.Transactions != nil {
							run.Transactions[m]++
						}
						if s.write != nil {
							run.Tuples[m] += tuples
							run.TuplesWritten[m] += tag.RowsAffected()
						}
					})
				})
			}
			schedules.Go(func() {
				warmCarry := 0.0
				var warmAdded neighbourCarry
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
					added := warmAdded.take(addedMean, n)
					for i := range n {
						at := spread(slot, i, n)
						if !at.Before(end) {
							return
						}
						if !warm.waitBefore(ctx, at) {
							break warmup
						}
						send(false, 0, i, neighbourAddedAt(i, n, added), &s.addedWarmup)
					}
				}
				windowStart, ok := warm.wait(ctx)
				if !ok {
					return
				}
				var after neighbourAddedReads
				for k := 0; ; k++ {
					slot := windowStart.Add(time.Duration(k) * opt.minute)
					if !slot.Before(end) {
						return
					}
					measured, n, m, added, into := k < opt.minutes, 0, 0, 0, &after
					if measured {
						m = opt.startMinute + k
						n, added, into = hour[m], hourAdded[m], &s.addedReads[m]
					} else {
						n = int(math.Floor(carry + mean))
						carry += mean - float64(n)
						added = addedCarry.take(addedMean, n)
					}
					for i := range n {
						at := spread(slot, i, n)
						if !at.Before(end) || !sleepUntil(ctx, at) {
							return
						}
						send(measured, m, i, neighbourAddedAt(i, n, added), into)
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

// unit is what the i-th sending of a minute holds: its statements, whether they run in a transaction of
// their own, and the calls that makes.
func (s *neighbourDrivenStatement) unit(measured bool, m, i int) (statements int, transaction bool, calls int64) {
	if s.unnamed == nil {
		return 1, false, 1
	}
	statements, transaction = s.unnamed.unit(measured, m, i)
	calls = int64(statements)
	if transaction {
		calls += 2
	}
	return statements, transaction, calls
}

func sendNeighbourUnit(ctx context.Context, pool *pgxpool.Pool, text string, args [][]any, transaction bool) (pgconn.CommandTag, error) {
	if !transaction {
		return discardRows(ctx, pool, text, args[0])
	}
	return pgconn.CommandTag{}, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, a := range args {
			if _, err := discardRows(ctx, tx, text, a); err != nil {
				return err
			}
		}
		return nil
	})
}

type neighbourQuerier interface {
	Query(ctx context.Context, text string, args ...any) (pgx.Rows, error)
}

// discardRows runs a statement and drops each row as it arrives: Exec keeps the whole result.
func discardRows(ctx context.Context, conn neighbourQuerier, text string, args []any) (pgconn.CommandTag, error) {
	rows, err := conn.Query(ctx, text, args...)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	return rows.CommandTag(), rows.Err()
}

func (s *neighbourDrivenStatement) count(measured bool, m int, record func(run *neighbourStatementRun)) {
	if !measured {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record(&s.run)
}
