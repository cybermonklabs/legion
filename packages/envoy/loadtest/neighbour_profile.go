package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// neighbourSizesMaxAge is how old the sizes read may be: the profile is made just before the
// campaign, and an older read may miss what the databases have grown or shrunk by since.
const neighbourSizesMaxAge = 7 * 24 * time.Hour

// neighbourSizesHeader is the header of -sizes, the controller's catalog read of every relation's
// size: a table's pg_table_size (its heap, TOAST and maps, without its indexes, which
// pg_total_relation_size would count a second time beside their own rows) and an index's
// pg_relation_size.
var neighbourSizesHeader = []string{"database", "relation", "kind", "bytes"}

// neighbourSizesRule says how the sizes are measured and how a database the file lacks is sized.
const neighbourSizesRule = "each table's pg_table_size and each index's pg_relation_size from -sizes, the controller's catalog read; " +
	"a database of Dispatch's schema the file lacks is an estimate: the instance's data bytes (disk/bytes_used_by_data_type, data, " +
	"the replayed hour's mean) less every size the file holds, spread over Dispatch's relations in proportion to the replay's database's own"

// neighbourSizes is -sizes: each database's relations, and when the controller read them.
type neighbourSizes struct {
	file   string
	readAt time.Time
	byDB   map[string][]neighbourRelation
}

func (s neighbourSizes) total() int64 {
	var t int64
	for _, rels := range s.byDB {
		for _, r := range rels {
			t += r.Bytes
		}
	}
	return t
}

// readNeighbourSizes reads -sizes, refusing, naming why, another header, a malformed row, a kind
// that is neither table nor index, a relation twice and a read more than neighbourSizesMaxAge
// before now.
func readNeighbourSizes(path string, readAt, now time.Time) (neighbourSizes, error) {
	out := neighbourSizes{file: path, readAt: readAt, byDB: map[string][]neighbourRelation{}}
	f, err := os.Open(path)
	if err != nil {
		return out, fmt.Errorf("-sizes: %w", err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil && !errors.Is(err, io.EOF) {
		return out, fmt.Errorf("-sizes %s: %w", path, err)
	}
	if !slices.Equal(header, neighbourSizesHeader) {
		return out, fmt.Errorf("-sizes %s has header %q, want %q", path, strings.Join(header, ","), strings.Join(neighbourSizesHeader, ","))
	}
	seen := map[[2]string]bool{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("-sizes %s: %w", path, err)
		}
		line, _ := r.FieldPos(0)
		if len(rec) != len(neighbourSizesHeader) {
			return out, fmt.Errorf("-sizes %s line %d holds %d fields, want database,relation,kind,bytes", path, line, len(rec))
		}
		bytes, err := strconv.ParseInt(rec[3], 10, 64)
		switch {
		case rec[0] == "" || rec[1] == "":
			return out, fmt.Errorf("-sizes %s line %d names no database or relation", path, line)
		case rec[2] != "table" && rec[2] != "index":
			return out, fmt.Errorf("-sizes %s line %d: kind %q is neither table nor index", path, line, rec[2])
		case err != nil || bytes < 0:
			return out, fmt.Errorf("-sizes %s line %d: bytes %q is not a count of bytes", path, line, rec[3])
		case seen[[2]string{rec[0], rec[1]}]:
			return out, fmt.Errorf("-sizes %s line %d names %s.%s twice", path, line, rec[0], rec[1])
		}
		seen[[2]string{rec[0], rec[1]}] = true
		out.byDB[rec[0]] = append(out.byDB[rec[0]], neighbourRelation{Name: rec[1], Kind: rec[2], Bytes: bytes})
	}
	if len(out.byDB) == 0 {
		return out, fmt.Errorf("-sizes %s holds no row: want one a relation, as the controller's read prints them", path)
	}
	if age := now.Sub(readAt); age > neighbourSizesMaxAge {
		return out, fmt.Errorf("-sizes was read at %s, %s before now, more than 7 days: read the sizes again just before the campaign",
			readAt.Format(time.RFC3339), age.Round(time.Minute))
	}
	return out, nil
}

// readNeighbourSources reads -sources, a CSV of database,source naming each database's source where
// the stand-in rule's is not to stand: own, borrowed:<database>, fitted or idle.
func readNeighbourSources(path string) (map[string]string, error) {
	out := map[string]string{}
	if path == "" {
		return out, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-sources: %w", err)
	}
	defer f.Close()
	recs, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("-sources %s: %w", path, err)
	}
	if len(recs) == 0 || !slices.Equal(recs[0], []string{"database", "source"}) {
		return nil, fmt.Errorf("-sources %s: want the header database,source", path)
	}
	for i, rec := range recs[1:] {
		kind, lender, _ := strings.Cut(rec[1], ":")
		switch {
		case kind == neighbourSourceBorrowed && lender != "":
		case lender == "" && (kind == neighbourSourceOwn || kind == neighbourSourceFitted || kind == neighbourSourceIdle):
		default:
			return nil, fmt.Errorf("-sources %s line %d: source %q is none of own, borrowed:<database>, fitted, idle", path, i+2, rec[1])
		}
		out[rec[0]] = rec[1]
	}
	return out, nil
}

// neighbourDistributions is -distribution, repeated: DATABASE=RATIO:SKEW, * for every database.
type neighbourDistributions map[string]neighbourDistribution

func (d neighbourDistributions) String() string { return "" }

func (d neighbourDistributions) Set(v string) error {
	db, spec, ok := strings.Cut(v, "=")
	r, s, ok2 := strings.Cut(spec, ":")
	ratio, err1 := strconv.ParseFloat(r, 64)
	skew, err2 := strconv.ParseFloat(s, 64)
	if !ok || !ok2 || db == "" || err1 != nil || err2 != nil || ratio <= 0 || ratio > 1 || skew < 0 {
		return fmt.Errorf("%q is not DATABASE=RATIO:SKEW with 0 < RATIO <= 1 and SKEW >= 0", v)
	}
	d[db] = neighbourDistribution{DistinctRatio: ratio, DrawSkew: skew}
	return nil
}

func (d neighbourDistributions) of(database string) neighbourDistribution {
	if v, ok := d[database]; ok {
		return v
	}
	if v, ok := d["*"]; ok {
		return v
	}
	return neighbourDefaultDistribution
}

func runNeighbourProfile(args []string) error {
	fs := newCommandFlagSet("neighbour-profile", "-series <dir> -hour <time> ((-sizes <file> -sizes-read-at <time> | -seed-sizes <file>) -out <file> | -check <profile>) [-table-writes <file>] [-writes-work <file>] [flags]",
		`Reads, from the stored Cloud Monitoring pages in -series (one .jsonl file of raw timeSeries.list
pages per metric and fetch.json, as read in the issue pod), and from no database and no live read,
the replayed hour -hour of production's instance, and writes the profile of the neighbour load: the
other databases than -dispatch-database and the system databases (postgres, template0, template1,
cloudsqladmin), each at -multiple of its own figures in each minute of the hour, minute by minute,
never the hour's mean. A database's work is its Query Insights execution - I/O - lock time.
Stored and live series assign each increment to the minute holding its interval's midpoint.
Query Insights' 60-second increments ending at :38 are assigned at :08 to the minute holding
38 of their 60 seconds; the increment still includes 22 seconds of the preceding minute.
For each group (broker, the broker's database; daemons, every other):
  - its CPU target in each minute: its databases' share of the instance's work (Query Insights'
    aggregate series) times the instance's CPU seconds a second (cpu/usage_time), times
    -multiple, the target a calibration is judged by; and beside it its own work target, its
    databases' own work a second times -multiple;
  - its block target in each minute: its databases' blocks read from disk and from the buffer
    cache (blocks_read_count, by database and source), times -multiple;
  - the clock hour of the stored window in which its CPU was highest, times -multiple.
For each database: its target in each minute, its own series times -multiple (Query Insights'
aggregate calls and execution, I/O and lock time, blocks_read_count by source, transactions);
the share of its work its own statements (Query Insights' perquery series) hold; its source and
why, by the stand-in rule unless -sources names it:
  idle      its own series (transaction_count, statements_executed_count) show no load in the
            hour, so it carries data only;
  own       its own statements hold at least `+fmt.Sprint(neighbourOwnMixFloor)+` of its work, and it replays them;
  borrowed  it has load and no such statements, and replays the mix of the database of its schema
            with the most statements whose own hold `+fmt.Sprint(neighbourOwnMixFloor)+` of their work (every legion
            database takes legion_infra's);
  fitted    it has load and no lender (broker, ledger), and runs reads at its own
            statements_executed_count of SELECT, each fetching its tuples fetched a read;
each mix scaled by one rule on work: in minute m each statement runs at -multiple x its base calls
in m x factor(m). Its base calls are its measured calls in m, or, in a minute in which the mix's
statements together measured under `+fmt.Sprint(neighbourSparseMixShare)+` of their mean work a minute over the hour
(or none), its mean calls a minute over the hour. factor(m) = max(0, the database's work in m -
W10(m) / -multiple) / the work of the base calls in m (the mix's measured work, or in such a minute
its mean work a minute), W10 being the work its writes did in m of a run of the writes alone at
-multiple (-writes-work's, posted per minute; none without it, which the profile says), so that
the mix and the writes at -multiple make -multiple times the database's work;
its writes: `+neighbourWritesRule+`;
each source's share of every database's work; and its relations' sizes, with their source:
`+neighbourSizesRule+`; where neither gives them, a dry run's -seed-sizes (seed), else none,
and the database is named.
-table-writes FILE: the controller's two reads of each database's pg_stat_user_tables, a CSV of
one row a table, header
  `+strings.Join(neighbourTableWritesHeader, ",")+`
datname the database; schemaname and relname the table (outside public it is named
schema.table); read1_at and read2_at the two reads (Postgres's text of a timestamptz, or RFC 3339),
the same for every table of a database and at least `+neighbourTableWritesMinGap.String()+` apart; read1_* and read2_*
its n_tup_ins, n_tup_upd and n_tup_del at each read, none of which may fall; and d_ins, d_upd and
d_del each read2 less read1 (d_hot_upd and d_writes are not read).
The series must cover each minute of the hour: the instance's CPU, Query Insights' aggregate
execution time and blocks_read_count each hold every minute, or the profile is refused.
With -check, nothing is written: the profile -check names is recomputed from -series for -hour at
-multiple with the same -table-writes, each factor from the W10 the profile posts, and refused,
naming each difference, where its hour, its multiple, a group's target, a database's share of its
work its own statements hold, its source, target, factor or writes (each operation's measured
statements, synthetic statements and tuples, each table's share and synthetic statements),
or a statement's calls differ in any minute; with -tier, the
neighbour-cpu.json that posts the neighbours' instance tier is refused where its tier is not the
one the profile's target and the CPU measured at each of its tier runs give.
The profile's log names the tier its targets give (`+neighbourTierRule+`).
loadgen neighbour-schema, neighbour-seed and neighbour-drive read the profile.`)
	dir := fs.String("series", "", "the directory of stored pages and fetch.json (required)")
	hourFlag := fs.String("hour", "", "the replayed hour's start, RFC 3339, such as 2026-11-30T22:00:00Z (required)")
	multiple := fs.Float64("multiple", 10, "the multiple of each database's measured load the run carries")
	dispatchDB := fs.String("dispatch-database", "dispatch", "the database the replay carries, which the load does not")
	sizesPath := fs.String("sizes", "", "the controller's catalog read of each relation's size, CSV database,relation,kind,bytes (required to write, but in a dry run of -seed-sizes alone)")
	sizesReadAt := fs.String("sizes-read-at", "", "when the controller read -sizes, RFC 3339, at most 7 days before now (required with -sizes)")
	seedSizesPath := fs.String("seed-sizes", "", "a dry run's sizes, CSV database,relation,kind,bytes, for each database -sizes holds none of")
	sourcesPath := fs.String("sources", "", "CSV database,source naming a database's source where the stand-in rule's does not stand")
	databases := fs.String("databases", "", "comma-separated databases of production's instance, as the controller's pg_database listing gives them, so a database no series and no size names is still carried (idle)")
	tableWritesPath := fs.String("table-writes", "", "the controller's two reads of each writing database's pg_stat_user_tables an hour apart, one CSV of every database by datname, which divide each database's writes across its tables")
	writesWorkPath := fs.String("writes-work", "", "the "+neighbourCPUFileName+" of a run of the writes alone (neighbour-drive -writes-only) of this profile's hour and multiple, whose work each factor leaves out")
	dists := neighbourDistributions{}
	fs.Var(dists, "distribution", "a database's value distribution, DATABASE=RATIO:SKEW (* for every database), repeated: the distinct values of a column that is no key as a share of its rows, and the Zipf exponent of the parameters' draws (default "+
		fmt.Sprintf("%g:%g", neighbourDefaultDistribution.DistinctRatio, neighbourDefaultDistribution.DrawSkew)+"); the only setting a calibration tunes")
	check := fs.String("check", "", "a stored profile to recompute from -series instead of writing one")
	tierPath := fs.String("tier", "", "with -check, the "+neighbourCPUFileName+" that posts the neighbours' instance tier, whose tier is recomputed from the profile's target and its tier runs' CPU")
	out := fs.String("out", "", "where the profile is written (required to write)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	hour, hourErr := time.Parse(time.RFC3339, *hourFlag)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *dir == "":
		return errors.New("-series is required: the directory of stored pages")
	case hourErr != nil:
		return fmt.Errorf("-hour %q is not an RFC 3339 time", *hourFlag)
	case !hour.Equal(hour.Truncate(time.Hour)):
		return fmt.Errorf("-hour %s is not the start of an hour", *hourFlag)
	case *multiple <= 0:
		return fmt.Errorf("-multiple must be above 0, not %g", *multiple)
	case *check == "" && *out == "":
		return errors.New("-out is required to write a profile; -check recomputes one")
	case *check == "" && *sizesPath == "" && *seedSizesPath == "":
		return errors.New("-sizes, the controller's read, is required to write a profile, or a dry run's -seed-sizes")
	case *check != "" && *writesWorkPath != "":
		return errors.New("-writes-work is refused with -check, which recomputes each factor from the W10 the profile posts")
	case *check == "" && *tierPath != "":
		return errors.New("-tier goes with -check")
	}
	sources, err := readNeighbourSources(*sourcesPath)
	if err != nil {
		return err
	}
	in := neighbourProfileInputs{dir: *dir, hour: hour.UTC(), multiple: *multiple, dispatchDB: *dispatchDB, sources: sources, distributions: dists,
		databases: splitList(*databases), tableWrites: map[string]*neighbourTableWrites{}}
	if *tableWritesPath != "" {
		if in.tableWrites, err = readNeighbourTableWrites(*tableWritesPath); err != nil {
			return err
		}
	}
	if *check != "" {
		stored, sum, err := readNeighbourProfile(*check)
		if err != nil {
			return err
		}
		in.writesWork, in.writesWorkSource = map[string]neighbourMinutes{}, stored.WritesWork
		for _, d := range stored.Databases {
			if d.Mix != nil {
				in.writesWork[d.Name] = d.Mix.WritesWorkAtMultipleUs
			}
		}
		recomputed, err := computeNeighbourProfile(in)
		if err != nil {
			return err
		}
		diffs := checkNeighbourProfile(stored, recomputed)
		if *tierPath != "" {
			tierDiffs, err := checkNeighbourTier(*tierPath, stored, sum)
			if err != nil {
				return err
			}
			diffs = append(diffs, tierDiffs...)
		}
		if len(diffs) > 0 {
			return fmt.Errorf("-check %s does not hold against the series of %s at multiple %g:\n  %s", *check, hour.Format(time.RFC3339), *multiple, strings.Join(diffs, "\n  "))
		}
		newLogger("neighbour-profile").Printf("%s holds: its targets, factors, writes and schedule are the series' of %s at multiple %g", *check, hour.Format(time.RFC3339), *multiple)
		return nil
	}
	if in.writesWork, in.writesWorkSource, err = readNeighbourWritesWork(*writesWorkPath, in.hour, in.multiple); err != nil {
		return err
	}
	in.sizes = &neighbourSizes{byDB: map[string][]neighbourRelation{}}
	if *sizesPath != "" {
		readAt, err := time.Parse(time.RFC3339, *sizesReadAt)
		if err != nil {
			return fmt.Errorf("-sizes-read-at %q is not an RFC 3339 time: when the controller read -sizes", *sizesReadAt)
		}
		sizes, err := readNeighbourSizes(*sizesPath, readAt.UTC(), time.Now())
		if err != nil {
			return err
		}
		in.sizes = &sizes
	}
	if *seedSizesPath != "" {
		seed, err := readNeighbourSizes(*seedSizesPath, time.Now(), time.Now())
		if err != nil {
			return fmt.Errorf("-seed-sizes: %w", err)
		}
		in.seedSizes = &seed
	}
	p, err := computeNeighbourProfile(in)
	if err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	logger := newLogger("neighbour-profile")
	for _, g := range p.Groups {
		peak, at := g.cpuPeak()
		ownPeak, _ := g.OwnWorkTarget.peak()
		logger.Printf("%s: CPU target %.3f s/s over the hour, %.3f at its highest minute (%d); own work %.3f, %.3f at its highest; blocks target %.0f/s; busiest stored hour %s at %.3f",
			g.Name, g.cpuHour(), peak, at, g.OwnWorkTarget.sum()/60, ownPeak, g.blocksHour(), g.Busiest.Hour.Format("15:04Z"), g.Busiest.TargetCPUSPerS)
	}
	cpu, own := neighbourGroupsTotal(p.Groups)
	logger.Printf("the CPU target gives %s; the own work target gives %s", neighbourTierOf(cpu, nil).Why, neighbourTierOf(own, nil).Why)
	for _, d := range p.Databases {
		factor := ""
		if d.Mix != nil {
			lo, hi := math.Inf(1), 0.0
			for _, f := range d.Mix.Factor {
				lo, hi = min(lo, f), max(hi, f)
			}
			factor = fmt.Sprintf(", factor %.3f to %.3f", lo, hi)
		}
		logger.Printf("%s: %s (%s), %d statements holding %.4f of its work%s%s, %d relations%s", d.Name, d.Source, d.SourceWhy, len(d.Statements), d.OwnMixWorkShare,
			factor, neighbourWritesNote(d.Writes), len(d.Relations), gapsNote(d.Gaps))
	}
	logger.Printf("writes' work: %s%s", p.WritesWork.File, p.WritesWork.Note)
	logger.Printf("wrote %s", *out)
	return nil
}

// neighbourWritesNote is a log's note of a database's writes: each operation's statements,
// synthetic statements and tuples over the hour at the multiple, and the tables they divide across.
func neighbourWritesNote(w *neighbourWrites) string {
	if w == nil {
		return ""
	}
	var parts []string
	for _, op := range w.Operations {
		parts = append(parts, fmt.Sprintf("%s %.0f measured statements, %.0f additional synthetic statements, %.0f tuples over %d tables",
			op.Operation, op.Statements.sum(), op.SyntheticStatements.sum(), op.Tuples.sum(), len(op.Tables)))
	}
	return "; writes " + strings.Join(parts, ", ")
}

// gapsNote is a log's note of a database's named gaps.
func gapsNote(gaps []string) string {
	if len(gaps) == 0 {
		return ""
	}
	return "; " + strings.Join(gaps, "; ")
}

// neighbourProfileInputs are one profile's inputs. sizes is nil for a -check, which compares
// nothing the sizes give. writesWork is each database's writes' work at production's rate, nil
// where no run of the writes alone gave it.
type neighbourProfileInputs struct {
	dir              string
	hour             time.Time
	multiple         float64
	dispatchDB       string
	sizes            *neighbourSizes
	seedSizes        *neighbourSizes
	sources          map[string]string
	distributions    neighbourDistributions
	databases        []string
	tableWrites      map[string]*neighbourTableWrites
	writesWork       map[string]neighbourMinutes
	writesWorkSource neighbourWritesWork
}

// neighbourStored is every stored series a profile reads.
type neighbourStored struct {
	fetch                                       storedFetch
	cpu, blocks, dataBytes                      []storedSeries
	aggExec, aggIO, aggLock, aggCalls, aggBlock []storedSeries
	qCalls, qExec, qIO, qLock, qBlock           []storedSeries
	transactions, statements, fetched           []storedSeries
	tuplesProcessed                             []storedSeries
}

// readNeighbourStored reads every file a profile needs from dir.
func readNeighbourStored(dir string) (neighbourStored, error) {
	var s neighbourStored
	var err error
	if s.fetch, err = readStoredFetch(dir); err != nil {
		return s, err
	}
	for _, f := range []struct {
		name string
		into *[]storedSeries
	}{
		{neighbourSeriesCPUUsage, &s.cpu}, {neighbourSeriesBlocksRead, &s.blocks}, {neighbourSeriesDataBytes, &s.dataBytes},
		{neighbourSeriesAggExec, &s.aggExec}, {neighbourSeriesAggIO, &s.aggIO}, {neighbourSeriesAggLock, &s.aggLock},
		{neighbourSeriesAggCalls, &s.aggCalls}, {neighbourSeriesAggBlocks, &s.aggBlock},
		{neighbourSeriesQueryCalls, &s.qCalls}, {neighbourSeriesQueryExec, &s.qExec}, {neighbourSeriesQueryIO, &s.qIO},
		{neighbourSeriesQueryLock, &s.qLock}, {neighbourSeriesQueryBlocks, &s.qBlock},
		{neighbourSeriesTransactions, &s.transactions}, {neighbourSeriesStatements, &s.statements}, {neighbourSeriesTuplesFetched, &s.fetched},
		{neighbourSeriesTuplesProcessed, &s.tuplesProcessed},
	} {
		if *f.into, err = readStoredSeries(dir, f.name); err != nil {
			return s, err
		}
	}
	return s, nil
}

// neighbourHourFigures is every database's figures in each minute of one hour.
type neighbourHourFigures struct {
	cpu                      neighbourMinutes
	exec, io, lock           map[string]neighbourMinutes
	calls, sharedBlocks      map[string]neighbourMinutes
	disk, bufferCache        map[string]neighbourMinutes
	transactions, statements map[string]neighbourMinutes
	fetched                  map[string]neighbourMinutes
	// byOperation and tuplesByOperation are each database's statements and tuples processed by
	// operation type, upper case, which tuples_processed_count's label is not.
	byOperation, tuplesByOperation map[string]map[string]neighbourMinutes
	qCalls, qExec, qIO, qLock      map[string]map[string]neighbourMinutes
	qBlocks                        map[string]map[string]neighbourMinutes
	cpuSeen, execSeen, blkSeen     [60]bool
}

// figuresAt reads every series in each minute of the hour from hourStart.
func (s neighbourStored) figuresAt(hourStart time.Time) neighbourHourFigures {
	f := neighbourHourFigures{}
	for _, c := range s.cpu {
		v, have := c.minutes(hourStart)
		for m := range v {
			f.cpu[m] += v[m] / 60
			f.cpuSeen[m] = f.cpuSeen[m] || have[m]
		}
	}
	total := func(series []storedSeries) (map[string]neighbourMinutes, [60]bool) {
		byDB, seen := storedByDatabase(series, hourStart, "")
		out := map[string]neighbourMinutes{}
		for db, byKey := range byDB {
			out[db] = totalOf(byKey)
		}
		return out, seen
	}
	f.exec, f.execSeen = total(s.aggExec)
	f.io, _ = total(s.aggIO)
	f.lock, _ = total(s.aggLock)
	f.calls, _ = total(s.aggCalls)
	f.sharedBlocks, _ = total(s.aggBlock)
	f.transactions, _ = total(s.transactions)
	f.statements, _ = total(s.statements)
	f.fetched, _ = total(s.fetched)
	f.byOperation = byOperationOf(storedByDatabase(s.statements, hourStart, "operation_type"))
	f.tuplesByOperation = byOperationOf(storedByDatabase(s.tuplesProcessed, hourStart, "operation_type"))
	blocks, seen := storedByDatabase(s.blocks, hourStart, "source")
	f.blkSeen = seen
	f.disk, f.bufferCache = map[string]neighbourMinutes{}, map[string]neighbourMinutes{}
	for db, bySource := range blocks {
		f.disk[db], f.bufferCache[db] = bySource["disk"], bySource["buffer_cache"]
	}
	f.qCalls, _ = storedByDatabase(s.qCalls, hourStart, "query_hash")
	f.qExec, _ = storedByDatabase(s.qExec, hourStart, "query_hash")
	f.qIO, _ = storedByDatabase(s.qIO, hourStart, "query_hash")
	f.qLock, _ = storedByDatabase(s.qLock, hourStart, "query_hash")
	f.qBlocks, _ = storedByDatabase(s.qBlock, hourStart, "query_hash")
	return f
}

// byOperationOf is each database's minutes by operation type in upper case.
func byOperationOf(byDB map[string]map[string]neighbourMinutes, _ [60]bool) map[string]map[string]neighbourMinutes {
	out := map[string]map[string]neighbourMinutes{}
	for db, byOp := range byDB {
		out[db] = map[string]neighbourMinutes{}
		for op, v := range byOp {
			sum := out[db][strings.ToUpper(op)]
			for m := range sum {
				sum[m] += v[m]
			}
			out[db][strings.ToUpper(op)] = sum
		}
	}
	return out
}

// workUs is a database's work in each minute: its execution less I/O and lock time, µs, at least 0.
func (f neighbourHourFigures) workUs(db string) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = max(0, f.exec[db][m]-f.io[db][m]-f.lock[db][m])
	}
	return out
}

// statementWorkUs is one statement's work in each minute, as workUs is its database's.
func (f neighbourHourFigures) statementWorkUs(db, hash string) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = max(0, f.qExec[db][hash][m]-f.qIO[db][hash][m]-f.qLock[db][hash][m])
	}
	return out
}

// statementS is a database's work in each minute, in seconds a second.
func (f neighbourHourFigures) statementS(db string) neighbourMinutes {
	return f.workUs(db).scaled(1 / 1e6 / 60)
}

// instanceStatementS is every database's statement time in each minute, in seconds a second.
func (f neighbourHourFigures) instanceStatementS() neighbourMinutes {
	var out neighbourMinutes
	for db := range f.exec {
		s := f.statementS(db)
		for m := range out {
			out[m] += s[m]
		}
	}
	return out
}

// groupCPU is the CPU estimate of databases in each minute: their share of the instance's
// statement time times its CPU.
func (f neighbourHourFigures) groupCPU(dbs []string) neighbourMinutes {
	inst := f.instanceStatementS()
	var out neighbourMinutes
	for _, db := range dbs {
		s := f.statementS(db)
		for m := range out {
			if inst[m] > 0 {
				out[m] += s[m] / inst[m] * f.cpu[m]
			}
		}
	}
	return out
}

// roundMinutes keeps a schedule's minutes to a thousandth of a call, which is all a minute's
// arrivals can tell apart and keeps the profile small.
func roundMinutes(m neighbourMinutes) neighbourMinutes {
	for i := range m {
		m[i] = math.Round(m[i]*1000) / 1000
	}
	return m
}

// computeNeighbourProfile reads the stored series and computes the profile of in.hour.
func computeNeighbourProfile(in neighbourProfileInputs) (neighbourProfile, error) {
	stored, err := readNeighbourStored(in.dir)
	if err != nil {
		return neighbourProfile{}, err
	}
	hourEnd := in.hour.Add(time.Hour)
	if in.hour.Before(stored.fetch.Start) || hourEnd.After(stored.fetch.End) {
		return neighbourProfile{}, fmt.Errorf("the stored series cover %s to %s, which does not hold the hour from %s",
			stored.fetch.Start.Format(time.RFC3339), stored.fetch.End.Format(time.RFC3339), in.hour.Format(time.RFC3339))
	}
	f := stored.figuresAt(in.hour)
	for _, c := range []struct {
		name string
		seen [60]bool
	}{{neighbourSeriesCPUUsage, f.cpuSeen}, {neighbourSeriesAggExec, f.execSeen}, {neighbourSeriesBlocksRead, f.blkSeen}} {
		if missing := missingMinutes(c.seen); len(missing) > 0 {
			return neighbourProfile{}, fmt.Errorf("%s does not cover the hour from %s: it holds no value for minutes %v", c.name, in.hour.Format(time.RFC3339), missing)
		}
	}

	p := neighbourProfile{Hour: in.hour, Multiple: in.multiple,
		Series:     neighbourSeriesSource{Dir: in.dir, WindowStart: stored.fetch.Start, WindowEnd: stored.fetch.End},
		Instance:   neighbourInstance{CPUSecondsPerSecond: f.cpu, StatementSPerS: f.instanceStatementS(), DispatchDatabase: in.dispatchDB},
		WritesRule: neighbourWritesRule, WritesWork: in.writesWorkSource}

	texts := map[[2]string]string{}
	for _, s := range stored.qCalls {
		texts[[2]string{s.labels["database"], s.labels["query_hash"]}] = s.labels["querystring"]
	}
	ownStatements := func(db string) []string {
		var hashes []string
		for hash, calls := range f.qCalls[db] {
			if calls.sum() > 0 {
				hashes = append(hashes, hash)
			}
		}
		slices.Sort(hashes)
		return hashes
	}

	names := map[string]bool{}
	for _, m := range []map[string]neighbourMinutes{f.exec, f.disk, f.transactions} {
		for db := range m {
			names[db] = true
		}
	}
	if in.sizes != nil {
		for db := range in.sizes.byDB {
			names[db] = true
		}
	}
	for _, db := range in.databases {
		names[db] = true
	}
	for db := range in.sources {
		names[db] = true
	}
	delete(names, "")
	instStatement := p.Instance.StatementSPerS.sum()
	ownShare := func(db string) float64 {
		var own float64
		for _, hash := range ownStatements(db) {
			own += f.statementWorkUs(db, hash).sum()
		}
		return min(1, ratio(own, f.workUs(db).sum()))
	}
	var facts []neighbourFacts
	for _, db := range slices.Sorted(maps.Keys(names)) {
		if neighbourGroupOf(db, in.dispatchDB) == "" {
			reason := "a system database, which every Cloud SQL instance, the run's included, holds and loads already"
			if db == in.dispatchDB {
				reason = "the replay's database, which the replay carries"
			}
			p.Excluded = append(p.Excluded, neighbourExcluded{Name: db, Reason: reason, InstanceShare: ratio(f.statementS(db).sum(), instStatement)})
			continue
		}
		facts = append(facts, neighbourFacts{name: db, statements: len(ownStatements(db)), ownShare: ownShare(db),
			load: f.transactions[db].sum()+f.statements[db].sum() > 0, schema: neighbourSchemaOf(db, in.dispatchDB)})
	}
	for db := range in.tableWrites {
		if !slices.ContainsFunc(facts, func(fact neighbourFacts) bool { return fact.name == db }) {
			return neighbourProfile{}, fmt.Errorf("-table-writes names %s, which the profile does not carry", db)
		}
	}
	// A lender of Dispatch's schema is the replay's database, whose statements the series hold.
	lenders := append(slices.Clone(facts), neighbourFacts{name: in.dispatchDB, statements: len(ownStatements(in.dispatchDB)),
		ownShare: ownShare(in.dispatchDB), load: true, schema: neighbourSchemaDispatch})

	var workAll float64
	workBySource := map[string]float64{}
	dbsBySource := map[string][]string{}
	for _, fact := range facts {
		db := fact.name
		source, why := in.sources[db], "-sources names it"
		if source == "" {
			source, why = neighbourDefaultSource(fact, lenders)
		}
		d := neighbourDatabase{Name: db, Group: neighbourGroupOf(db, in.dispatchDB), Schema: fact.schema, Source: source, SourceWhy: why, Load: fact.load,
			OwnMixWorkShare: fact.ownShare, Distribution: in.distributions.of(db), Target: neighbourTargetOf(f, db, in.multiple)}
		var gaps []string
		d.Writes, gaps = neighbourWritesOf(f, db, in.multiple, in.tableWrites[db])
		d.Gaps = append(d.Gaps, gaps...)
		writesWork, ok := in.writesWork[db]
		if in.writesWork != nil && !ok && d.Writes != nil {
			d.Gaps = append(d.Gaps, "the run of the writes alone holds no work of it, so its factor leaves none out")
		}
		switch kind, lender, _ := strings.Cut(source, ":"); kind {
		case neighbourSourceOwn:
			hashes := ownStatements(db)
			if len(hashes) == 0 {
				return neighbourProfile{}, fmt.Errorf("-sources names %s own, but the series hold no statement of its own", db)
			}
			d.Mix, d.Statements = neighbourMixSchedule(f, db, db, hashes, texts, writesWork, in.multiple)
		case neighbourSourceBorrowed:
			hashes := ownStatements(lender)
			if len(hashes) == 0 {
				return neighbourProfile{}, fmt.Errorf("%s borrows %s's statements, but the series hold none of %s's", db, lender, lender)
			}
			d.Mix, d.Statements = neighbourMixSchedule(f, db, lender, hashes, texts, writesWork, in.multiple)
			if d.Mix.WorkUs.sum() == 0 {
				d.Gaps = append(d.Gaps, "no work in Query Insights' series, so the borrowed mix runs no call")
			}
		case neighbourSourceFitted:
			d.Fitted = fittedSchedule(f, db, in.multiple)
			if len(d.Fitted.Unfitted) > 0 {
				d.Gaps = append(d.Gaps, fmt.Sprintf("statements of no fitted kind: %v", d.Fitted.Unfitted))
			}
		case neighbourSourceIdle:
			d.Gaps = append(d.Gaps, "idle: its own series show no load in the hour, so it carries data only")
		}
		if in.sizes != nil {
			d.SizeSource, d.Relations, d.Gaps = neighbourRelationsOf(db, fact.schema, in, stored, d.Gaps)
		}
		work := f.workUs(db).sum()
		workAll += work
		kind := neighbourSourceKind(source)
		workBySource[kind] += work
		dbsBySource[kind] = append(dbsBySource[kind], db)
		p.Databases = append(p.Databases, d)
	}
	for _, kind := range []string{neighbourSourceOwn, neighbourSourceBorrowed, neighbourSourceFitted, neighbourSourceIdle} {
		p.Sources = append(p.Sources, neighbourSourceShare{Source: kind, WorkShare: ratio(workBySource[kind], workAll), Databases: dbsBySource[kind]})
	}
	if in.sizes != nil {
		p.Sizes = neighbourSizesSource{File: in.sizes.file, ReadAt: in.sizes.readAt, Rule: neighbourSizesRule}
	}

	for _, name := range neighbourGroups {
		g := neighbourGroup{Name: name}
		for _, d := range p.Databases {
			if d.Group == name {
				g.Databases = append(g.Databases, d.Name)
			}
		}
		g.CPUTarget = f.groupCPU(g.Databases).scaled(in.multiple)
		for _, db := range g.Databases {
			s := f.statementS(db)
			for m := range g.OwnWorkTarget {
				g.OwnWorkTarget[m] += s[m] * in.multiple
			}
		}
		for _, db := range g.Databases {
			for m := range g.DiskTarget {
				g.DiskTarget[m] += f.disk[db][m] / 60 * in.multiple
				g.BufferCacheTarget[m] += f.bufferCache[db][m] / 60 * in.multiple
			}
		}
		for h := stored.fetch.Start.Truncate(time.Hour); !h.Add(time.Hour).After(stored.fetch.End); h = h.Add(time.Hour) {
			if h.Before(stored.fetch.Start) {
				continue
			}
			cpu := stored.figuresAt(h).groupCPU(g.Databases).sum() / 60 * in.multiple
			if g.Busiest.Hour.IsZero() || cpu > g.Busiest.TargetCPUSPerS {
				g.Busiest = neighbourBusiestHour{Hour: h, TargetCPUSPerS: cpu}
			}
		}
		p.Groups = append(p.Groups, g)
	}
	return p, nil
}

// neighbourTargetOf is a database's own series in each minute at the multiple.
func neighbourTargetOf(f neighbourHourFigures, db string, multiple float64) neighbourDatabaseTarget {
	return neighbourDatabaseTarget{Calls: f.calls[db].scaled(multiple), ExecMs: f.exec[db].scaled(multiple / 1e3),
		IOMs: f.io[db].scaled(multiple / 1e3), LockMs: f.lock[db].scaled(multiple / 1e3),
		Disk: f.disk[db].scaled(multiple), BufferCache: f.bufferCache[db].scaled(multiple), Transactions: f.transactions[db].scaled(multiple)}
}

// neighbourSparseMixShare is the share of the mix's mean work a minute under which a minute's
// measured calls are too few to stand for the mix: scaling a handful of cheap calls to the
// database's work runs them thousands of times at a cost a call they did not have.
const neighbourSparseMixShare = 0.1

// neighbourMixSchedule is the one scaling rule of a database's mix, on work: in each minute m,
// each statement s of the mix (the database's own statements, or a lender's) runs at
// multiple x base_s(m) x factor(m). base_s(m) is its measured calls in m, or, in a sparse minute,
// one in which the mix's statements together measured under neighbourSparseMixShare of their mean
// work a minute over the hour (or none), its mean calls a minute over the hour. factor(m) =
// max(0, work(m) - w10(m) / multiple) / the base calls' work in m (the mix's measured work, or in a
// sparse minute its mean work a minute), w10 being its writes' work in the run of the writes alone
// at the multiple, so that the mix and the writes at the multiple make the multiple of the
// database's work. Calls scale, and each statement keeps its measured cost a call.
func neighbourMixSchedule(f neighbourHourFigures, db, mixDB string, hashes []string, texts map[[2]string]string, w10 neighbourMinutes, multiple float64) (*neighbourMixScale, []neighbourStatement) {
	scale := &neighbourMixScale{WorkUs: f.workUs(db), WritesWorkAtMultipleUs: w10}
	work := map[string]neighbourMinutes{}
	for _, hash := range hashes {
		work[hash] = f.statementWorkUs(mixDB, hash)
		for m := range scale.MixWorkUs {
			scale.MixWorkUs[m] += work[hash][m]
		}
	}
	mixMean := scale.MixWorkUs.sum() / 60
	sparse := func(m int) bool {
		return scale.MixWorkUs[m] < neighbourSparseMixShare*mixMean || scale.MixWorkUs[m] == 0
	}
	for m := range scale.Factor {
		scale.BaseWorkUs[m] = scale.MixWorkUs[m]
		if sparse(m) {
			scale.BaseWorkUs[m] = mixMean
			scale.SparseMinutes = append(scale.SparseMinutes, m)
		}
		scale.Factor[m] = ratio(max(0, scale.WorkUs[m]-w10[m]/multiple), scale.BaseWorkUs[m])
	}
	origin := neighbourSourceOwn
	if mixDB != db {
		origin = neighbourSourceBorrowed + ":" + mixDB
	}
	var out []neighbourStatement
	for _, hash := range hashes {
		calls, exec := f.qCalls[mixDB][hash], f.qExec[mixDB][hash]
		s := neighbourStatement{Hash: hash, Text: texts[[2]string{mixDB, hash}], Origin: origin, BaseCalls: calls, MeanExecMs: ratio(exec.sum()/1e3, calls.sum())}
		var sched neighbourMinutes
		for m := range sched {
			if sparse(m) {
				s.BaseCalls[m] = calls.sum() / 60
			}
			sched[m] = s.BaseCalls[m] * scale.Factor[m]
		}
		s.Calls, s.BaseCalls = roundMinutes(sched.scaled(multiple)), roundMinutes(s.BaseCalls)
		if mixDB == db {
			measuredCalls, measuredExec := calls, exec.scaled(1e-3)
			s.MeasuredCalls, s.MeasuredExecMs, s.Share = &measuredCalls, &measuredExec, ratio(work[hash].sum(), scale.WorkUs.sum())
		} else {
			s.Share = ratio(work[hash].sum(), scale.MixWorkUs.sum())
		}
		out = append(out, s)
	}
	return scale, out
}

// fittedSchedule is a fitted database's reads in each minute at the multiple, its own
// statements_executed_count of SELECT, the tuples a read fetches, and each operation type it
// neither reads nor writes with.
func fittedSchedule(f neighbourHourFigures, db string, multiple float64) *neighbourFitted {
	ops := f.byOperation[db]
	out := &neighbourFitted{Selects: roundMinutes(ops["SELECT"].scaled(multiple)), TuplesPerRead: max(1, ratio(f.fetched[db].sum(), ops["SELECT"].sum()))}
	for op, v := range ops {
		run := op == "SELECT" || slices.ContainsFunc(neighbourWriteOperations, func(w struct{ op, column string }) bool { return w.op == op })
		if !run && v.sum() > 0 {
			if out.Unfitted == nil {
				out.Unfitted = map[string]float64{}
			}
			out.Unfitted[op] = v.sum()
		}
	}
	return out
}

// The sources of a database's relation sizes.
const (
	neighbourSizeMeasured = "measured"
	neighbourSizeEstimate = "estimate"
	neighbourSizeSeed     = "seed"
	neighbourSizeNone     = "none"
)

// neighbourRelationsOf is a database's relation sizes and where they come from: the sizes file's;
// for a database of Dispatch's schema the file lacks, the estimate neighbourSizesRule gives; a dry
// run's -seed-sizes; or none, each named in gaps.
func neighbourRelationsOf(db, schema string, in neighbourProfileInputs, stored neighbourStored, gaps []string) (string, []neighbourRelation, []string) {
	if rels, ok := in.sizes.byDB[db]; ok {
		return neighbourSizeMeasured, rels, gaps
	}
	if schema == neighbourSchemaDispatch {
		rels, why := neighbourEstimate(in, stored)
		if why == "" {
			var total int64
			for _, r := range rels {
				total += r.Bytes
			}
			return neighbourSizeEstimate, rels, append(gaps, fmt.Sprintf("sizes estimated: %d bytes, the instance's data bytes less the sizes file's, spread as %s's relations", total, in.dispatchDB))
		}
		gaps = append(gaps, "no size estimate: "+why)
	}
	if in.seedSizes != nil {
		if rels, ok := in.seedSizes.byDB[db]; ok {
			return neighbourSizeSeed, rels, append(gaps, "seed sizes: the measured sizes hold none of its relations, so the dry run's -seed-sizes stand for them")
		}
	}
	return neighbourSizeNone, nil, append(gaps, "no sizes: the sizes file holds none of its relations, so each table takes the least size its statements need")
}

// neighbourEstimate is the size estimate of neighbourSizesRule, or why none can be made.
func neighbourEstimate(in neighbourProfileInputs, stored neighbourStored) ([]neighbourRelation, string) {
	model := in.sizes.byDB[in.dispatchDB]
	var modelTotal int64
	for _, r := range model {
		modelTotal += r.Bytes
	}
	var data, n float64
	for _, s := range stored.dataBytes {
		if s.labels["data_type"] != "data" {
			continue
		}
		v, have := s.minutes(in.hour)
		for m := range v {
			if have[m] {
				data += v[m]
				n++
			}
		}
	}
	switch {
	case modelTotal == 0:
		return nil, "the sizes file holds no relation of " + in.dispatchDB + " to spread it over"
	case n == 0:
		return nil, neighbourSeriesDataBytes + " holds no data bytes in the hour"
	}
	rest := data/n - float64(in.sizes.total())
	if rest <= 0 {
		return nil, fmt.Sprintf("the instance's %.0f data bytes are no more than the sizes file's %d", data/n, in.sizes.total())
	}
	out := make([]neighbourRelation, 0, len(model))
	for _, r := range model {
		out = append(out, neighbourRelation{Name: r.Name, Kind: r.Kind, Bytes: int64(rest * float64(r.Bytes) / float64(modelTotal))})
	}
	return out, ""
}

// checkNeighbourProfile names each way stored differs from recomputed: its hour, its multiple,
// a group's targets in any minute, a database's share of its work its own statements hold, its
// source, its own target (calls, execution time, blocks, transactions), its base calls' work, its
// sparse minutes and its factor in any minute, its writes (each operation's statements and tuples
// in any minute, each table's share), and a statement's base calls and calls in any minute.
func checkNeighbourProfile(stored, recomputed neighbourProfile) []string {
	var diffs []string
	if !stored.Hour.Equal(recomputed.Hour) {
		diffs = append(diffs, fmt.Sprintf("the profile is of the hour from %s, not the replayed hour from %s", stored.Hour.Format(time.RFC3339), recomputed.Hour.Format(time.RFC3339)))
	}
	if stored.Multiple != recomputed.Multiple {
		diffs = append(diffs, fmt.Sprintf("the profile is at multiple %g, not %g", stored.Multiple, recomputed.Multiple))
	}
	minutes := func(what string, got, want neighbourMinutes) {
		var off []int
		for m := range got {
			if math.Abs(got[m]-want[m]) > 1e-6*max(1, math.Abs(want[m])) {
				off = append(off, m)
			}
		}
		if len(off) > 0 {
			diffs = append(diffs, fmt.Sprintf("%s differs in %d minutes, first minute %d: %g, recomputed %g", what, len(off), off[0], got[off[0]], want[off[0]]))
		}
	}
	groups := map[string]neighbourGroup{}
	for _, g := range stored.Groups {
		groups[g.Name] = g
	}
	for _, want := range recomputed.Groups {
		got, ok := groups[want.Name]
		if !ok {
			diffs = append(diffs, "the profile holds no group "+want.Name)
			continue
		}
		minutes(want.Name+"'s CPU target", got.CPUTarget, want.CPUTarget)
		minutes(want.Name+"'s disk block target", got.DiskTarget, want.DiskTarget)
		minutes(want.Name+"'s buffer cache block target", got.BufferCacheTarget, want.BufferCacheTarget)
		minutes(want.Name+"'s own work target", got.OwnWorkTarget, want.OwnWorkTarget)
	}
	dbs := map[string]neighbourDatabase{}
	for _, d := range stored.Databases {
		dbs[d.Name] = d
	}
	for _, want := range recomputed.Databases {
		got, ok := dbs[want.Name]
		if !ok {
			diffs = append(diffs, "the profile holds no database "+want.Name)
			continue
		}
		if math.Abs(got.OwnMixWorkShare-want.OwnMixWorkShare) > 1e-9 {
			diffs = append(diffs, fmt.Sprintf("%s's own statements hold %g of its work, recomputed %g", want.Name, got.OwnMixWorkShare, want.OwnMixWorkShare))
		}
		if got.Source != want.Source {
			diffs = append(diffs, fmt.Sprintf("%s's source is %s, recomputed %s (%s)", want.Name, got.Source, want.Source, want.SourceWhy))
			continue
		}
		minutes(want.Name+"'s calls target", got.Target.Calls, want.Target.Calls)
		minutes(want.Name+"'s execution time target", got.Target.ExecMs, want.Target.ExecMs)
		minutes(want.Name+"'s disk block target", got.Target.Disk, want.Target.Disk)
		minutes(want.Name+"'s buffer cache block target", got.Target.BufferCache, want.Target.BufferCache)
		minutes(want.Name+"'s transactions target", got.Target.Transactions, want.Target.Transactions)
		switch {
		case want.Mix != nil && got.Mix == nil:
			diffs = append(diffs, want.Name+" holds no factor")
		case want.Mix != nil:
			minutes(want.Name+"'s mix work", got.Mix.MixWorkUs, want.Mix.MixWorkUs)
			minutes(want.Name+"'s base calls' work", got.Mix.BaseWorkUs, want.Mix.BaseWorkUs)
			minutes(want.Name+"'s factor", got.Mix.Factor, want.Mix.Factor)
			if !slices.Equal(got.Mix.SparseMinutes, want.Mix.SparseMinutes) {
				diffs = append(diffs, fmt.Sprintf("%s's base calls are the hour's mean in minutes %v, recomputed %v", want.Name, got.Mix.SparseMinutes, want.Mix.SparseMinutes))
			}
		}
		checkNeighbourWrites(want.Name, got.Writes, want.Writes, minutes, func(d string) { diffs = append(diffs, d) })
		statements := map[string]neighbourStatement{}
		for _, s := range got.Statements {
			statements[s.Hash] = s
		}
		for _, s := range want.Statements {
			g, ok := statements[s.Hash]
			if !ok {
				diffs = append(diffs, fmt.Sprintf("%s holds no statement %s", want.Name, s.Hash))
				continue
			}
			minutes(fmt.Sprintf("%s's statement %s's base calls", want.Name, s.Hash), g.BaseCalls, s.BaseCalls)
			minutes(fmt.Sprintf("%s's statement %s's calls", want.Name, s.Hash), g.Calls, s.Calls)
		}
		if len(got.Statements) != len(want.Statements) {
			diffs = append(diffs, fmt.Sprintf("%s holds %d statements, recomputed %d", want.Name, len(got.Statements), len(want.Statements)))
		}
		if want.Fitted != nil && got.Fitted != nil {
			minutes(want.Name+"'s fitted reads", got.Fitted.Selects, want.Fitted.Selects)
		}
	}
	return diffs
}
