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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var neighbourSizesHeader = []string{"database", "relation", "kind", "bytes"}

const neighbourSizesRule = "each table's, partitioned table's and materialized view's size and each index's from the newer catalog snapshot of the pair, " +
	"a materialized view sized as a table; a database that snapshot names as not readable for want of CONNECT (no_connect) and that is idle takes none, " +
	"built as an empty database; every other database it names as not readable takes none too, built empty, and is held, which holds every counted run " +
	"until INFRA-7170's architect rules on it, a dry run's -seed-sizes standing for its sizes where they hold it"

const neighbourSeedSizesRule = "the dry run's -seed-sizes, with no catalog snapshot pair: a database they hold takes their sizes, every other none"

func readNeighbourStatBlocks(path string) (map[string]neighbourStatBlocks, error) {
	out := map[string]neighbourStatBlocks{}
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("-stat-blocks: %w", err)
	}
	for db, s := range out {
		if s.MeanBlocks <= 0 || s.ReadAt.IsZero() || s.Source == "" {
			return nil, fmt.Errorf("-stat-blocks %s gives %s no mean_blocks above 0, no read_at or no source", path, db)
		}
	}
	return out, nil
}

func readNeighbourSeedSizes(path string) (map[string][]neighbourRelation, error) {
	out := map[string][]neighbourRelation{}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-seed-sizes: %w", err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("-seed-sizes %s: %w", path, err)
	}
	if !slices.Equal(header, neighbourSizesHeader) {
		return nil, fmt.Errorf("-seed-sizes %s has header %q, want %q", path, strings.Join(header, ","), strings.Join(neighbourSizesHeader, ","))
	}
	seen := map[[2]string]bool{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("-seed-sizes %s: %w", path, err)
		}
		line, _ := r.FieldPos(0)
		if len(rec) != len(neighbourSizesHeader) {
			return nil, fmt.Errorf("-seed-sizes %s line %d holds %d fields, want database,relation,kind,bytes", path, line, len(rec))
		}
		bytes, err := strconv.ParseInt(rec[3], 10, 64)
		switch {
		case rec[0] == "" || rec[1] == "":
			return nil, fmt.Errorf("-seed-sizes %s line %d names no database or relation", path, line)
		case rec[2] != "table" && rec[2] != "index":
			return nil, fmt.Errorf("-seed-sizes %s line %d: kind %q is neither table nor index", path, line, rec[2])
		case err != nil || bytes < 0:
			return nil, fmt.Errorf("-seed-sizes %s line %d: bytes %q is not a count of bytes", path, line, rec[3])
		case seen[[2]string{rec[0], rec[1]}]:
			return nil, fmt.Errorf("-seed-sizes %s line %d names %s.%s twice", path, line, rec[0], rec[1])
		}
		seen[[2]string{rec[0], rec[1]}] = true
		out[rec[0]] = append(out[rec[0]], neighbourRelation{Name: rec[1], Kind: rec[2], Bytes: bytes})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("-seed-sizes %s holds no row: want one a relation", path)
	}
	return out, nil
}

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
	fs := newCommandFlagSet("neighbour-profile", "-series <dir> -hour <time> ((-catalog-snapshots <dir> | -seed-sizes <file>) -out <file> | -check <profile>) [-trial <file> [-factor-ruling <database>=<reference>]...] [-stat-blocks <file>] [flags]",
		`Reads, from the stored Cloud Monitoring pages in -series (one .jsonl file of raw timeSeries.list
pages per metric and fetch.json, as read in the issue pod), and from no database and no live read,
the replayed hour -hour of production's instance, and from -catalog-snapshots the catalog snapshot
pair, and writes the profile of the neighbour load: the databases of the pair's newer snapshot but
-dispatch-database and the system databases (postgres, template0, template1, cloudsqladmin), each
at -multiple of its own figures in each minute of the hour, minute by minute, never the hour's
mean. A database the series name and that snapshot does not hold is excluded, as not in the
catalog snapshot. With -seed-sizes and no -catalog-snapshots, a dry run's, the databases are those
the series and the seed sizes name. A database's work is its Query Insights execution - I/O - lock
time.
A stored series' increments are split over the clock minutes that their intervals cover, by the
seconds in each: a Query Insights increment of the 60 seconds to :38 gives 38 parts of 60 to that
minute and 22 to the one before.
A database is idle in the hour when its tuples_processed_count of INSERT, UPDATE and DELETE sums
to 0 and its statements_executed_count sums to at most `+fmt.Sprint(neighbourIdleStatementRatio)+` times `+neighbourIdleBaseline+`'s over the hour;
series that hold no statement of `+neighbourIdleBaseline+` in the hour are refused. An idle database carries no
load and no target: no mix, statements, fitted reads, writes or factor, no part of any group's
targets or of any source's share, and its own transactions, statements and blocks read by source
in each minute at one times beside it (idle_series). Each database records whether its
transaction_count or statements_executed_count series exist in the hour at all (replayed_series).
For each group (broker, the broker's database; daemons, every other) of the databases not idle:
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
  idle      idle by the rule above, said as "no series in the replayed hour" where it has none
            there, or with its statements beside `+neighbourIdleBaseline+`'s;
  own       its own statements hold at least `+fmt.Sprint(neighbourOwnMixFloor)+` of its work, and it replays them;
  borrowed  it is not idle and has no such statements, and replays the mix of the database of its
            schema, not idle, with the most statements whose own hold `+fmt.Sprint(neighbourOwnMixFloor)+` of their work
            (every legion database takes legion_infra's);
  fitted    it is not idle and has no lender (broker), and runs reads at its own
            statements_executed_count of SELECT, each fetching its tuples fetched a read;
each mix scaled by one rule on work: in minute m each statement runs at -multiple x its base calls
in m x factor(m). Its base calls are its measured calls in m, or, in a minute in which the mix's
statements together measured under `+fmt.Sprint(neighbourSparseMixShare)+` of their mean work a minute over the hour
(or none), its mean calls a minute over the hour. factor(m) = the database's work in m / the work of
the base calls in m (the mix's measured work, or in such a minute its mean work a minute);
its writes: `+neighbourWritesRule+`;
each source's share of the work of every database not idle; and its relations' sizes, with their
source (measured, empty, unreadable, seed or none): `+neighbourSizesRule+`; with seed
sizes alone, `+neighbourSeedSizesRule+`. A held database records why in held: the snapshot's
reason and whether it is idle; the profile is never refused for one. The profile records the pair:
each snapshot's start (started_at) and SHA-256 (sizes.older, sizes.newer), beside the rule.
With -trial FILE, the `+neighbourCPUFileName+` of a calibration's trial (the first minutes of the whole load on
this profile made without it), each database's reads take one factor more, since a call on synthetic
data does not cost what production's call costs. Over the trial's minutes after the tables were in
memory, with T the database's work target, C the work it did and W the part of C that its writes and
its unnamed calls (loadgen neighbour-drive) took,
  k = max(0, `+fmt.Sprint(neighbourTrialAim)+` x T - W) / (C - W),
and each minute's reads take k moved to what the minute's writes leave of its own target
(minute_factors): (`+fmt.Sprint(neighbourTrialAim)+` x the minute's target - its writes' work) over what its reads would do without
a factor, at least 0, its writes' work following the statements they send. The reads then run at
another number of calls than -multiple times production's. The writes keep theirs. `+fmt.Sprint(neighbourTrialAim)+` is the middle
of the band the hour's CPU is judged by. C is `+neighbourCPUFileName+`'s work_us, and W is C times the share of the server's
time in the database's statements that its writes and unnamed calls took (writes_server_ms beside reads_server_ms). The
minutes are the trial's from the first one from which on every minute's blocks from disk are at most
`+fmt.Sprintf("%g%%", 100*neighbourInMemoryDiskShare)+` of the block accesses of all the neighbour databases together. A database with no read scheduled
takes no factor; one whose reads are scheduled and took nothing in those minutes is refused by name.
A trial is refused where it is of another hour or multiple, where its databases' CPU targets are not
this profile's (it ran another profile than this one without a factor), where the profile it ran
carries a trial's factors already, and where one of its minutes holds no CPU or no block accesses,
which a later neighbour-cpu may read.
-idle and -alone give the trial's `+neighbourCPUFileName+` of its idle minute and of each large database's run
alone, which a factor above `+fmt.Sprint(neighbourFactorMost)+` needs. Each run's CPU less the idle minute's is set beside its work
and the calls it sent, writes included, over its minutes in memory (but one in which all of the server
was slow, by -slow-minute-ruling), and the least squares of the
`+fmt.Sprint(neighbourFitRuns)+` or more runs' relative error give the CPU of a second of work and of a call (fit). It is no fit
where a cost is negative or a run is over `+fmt.Sprintf("%.0f%%", 100*neighbourFitTolerance)+` from its fitted cost, `+fmt.Sprintf("%.0f%%", 100*neighbourFitToleranceSmall)+` for a database with under
`+fmt.Sprint(neighbourFactorWorkShare)+` of the work: past `+fmt.Sprintf("%.0f%%", 100*neighbourFitTolerance)+` the hour runs only with every larger one's factor from `+fmt.Sprint(neighbourFactorLeast)+` to `+fmt.Sprint(neighbourFactorMost)+` and
the forecast within its limits by the costs of the trial's minutes too. By the fit, production_cost is
what -multiple times production's own work and calls would cost each group beside its CPU target: all
the work and calls of its databases, those of statements that the load does not drive too, since the
target is their share of the instance's whole CPU.
The forecast is each group's CPU with those factors: by a fit where the runs alone give one, times
what the trial cost beside its own fitted cost, with production's calls whatever the factors; else at
the CPU that a second of work cost in the trial. Where it falls short of a target, each database's
work goes to production's own, and the hour's reads then rise by one common share, at most `+fmt.Sprint(neighbourCommonShareMost)+`, that
puts the lowest and the highest figure of the forecasts by both costs below equally far from `+fmt.Sprint(neighbourTrialAim)+`. The share is no part of a
factor; raised records it and the forecast without it. A minute's calls do not rise with its CPU, so
its work takes what its calls leave of its target: by the costs that set the minutes, all the groups
together come to one share of every minute's target. The runs alone give one cost of a call and the
trial's own minutes another, where their mix differs: the minutes are set by the costs between the two
that keep the forecast nearest its aim whichever is right, and raised records each with its forecast
(under).
The outcome, for the factors of databases that do `+fmt.Sprint(neighbourFactorWorkShare)+` or more of the neighbours' work:
  `+neighbourOutcomeBounds+`  each is from `+fmt.Sprint(neighbourFactorLeast)+` to `+fmt.Sprint(neighbourFactorMost)+`; neither -idle nor -alone is needed;
  `+neighbourOutcomeStands+`          one is above that and at most `+fmt.Sprint(neighbourFactorMostFitted)+`, the runs alone give a fit, and the forecast of
                         each group's CPU (forecast) is within its limits;
  `+neighbourOutcomeLowered+`        such a one, with a forecast above a limit in a group whose production_cost over the
                         hour is from its target to `+fmt.Sprintf("%.0f%%", 100*neighbourCPUTolerance)+` above it: every factor above `+fmt.Sprint(neighbourFactorMost)+` is lowered by the
                         largest one share that brings the forecast within the limits, and lowered
                         records the share and the work then missing, for each database and in all;
  `+neighbourOutcomeRuled+`                  -factor-ruling DATABASE=REFERENCE names INFRA-7170's architect's ruling on each
                         factor outside `+fmt.Sprint(neighbourFactorLeast)+` to `+fmt.Sprint(neighbourFactorMost)+`, which stands as it is;
  `+neighbourOutcomeStop+`                   anything else, and whatever the factors: fewer than `+fmt.Sprint(neighbourInMemoryMinutes)+` minutes in memory, a
                         database whose blocks for each call are over `+fmt.Sprintf("%.0f%%", 100*neighbourBlockTolerance)+` from production's or not
                         known, one with under `+fmt.Sprintf("%.0f%%", 100*neighbourMinuteSentFloor)+` of its calls sent and answered, or a forecast below its target that no common share lifts, by the costs
                         of the runs alone or of the trial's minutes, none of which a factor's ruling lifts.
-out then holds the profile, whose trial records the trial's file, its sha256, the sha256 of the
profile it ran, its minutes, each one's share of blocks from disk (disk_shares), the minutes the
factors come from (factor_start_minute, factor_minutes), the aim, for each database its factor, its
share of the neighbours' work over the hour, T, C, W, the length of each of its lists (list_values,
which the hour's calls keep), its blocks for each call beside production's
(`+neighbourCPUFileName+`'s call_blocks) and its ruling, and the outcome with the figures above; or, at a stop,
no profile but stop, the reason that the calibration stops before its hour with its numbers, beside
the same trial, and the command ends 1.
-catalog-snapshots DIR: the catalog snapshots agent-infra's tenancy CronJob publishes, each a .json
file of one JSON object in INFRA-9516's form (started, ended, complete, statement_ms; databases,
each with its name, its state read, not_readable or missed, its reason (cloud_sql_own, private or
no_connect where not readable; read_failed where missed), size, statement_ms,
sqlstate and exit_status, and where read its relations (each a table, partitioned table or
materialized view with its size, inserts, updates, deletes, columns and partition key, parent and
bound), indexes and constraints), a field the run did not read absent. A snapshot that does not
decode, holds any other field or value, or breaks the form is not usable; nor is one that is not
complete, misses a database, or holds a relation of a database read with no size or counter, or
an index with no size. Each is named with why. The pair is the newest usable snapshot with a
usable one started `+catalogPairWindow()+` before it and no counter (inserts, updates or deletes of a
relation both read) fallen between them, as a restart or a statistics reset makes one fall, and
the newest such one; each pair passed over is named with the counter. A profile is written only
where both are at most 7 days old.
The series must cover each minute of the hour: the instance's CPU, Query Insights' aggregate
execution time and blocks_read_count each hold every minute, or the profile is refused.
With -check, nothing is written: the profile -check names is recomputed from -series for -hour at
-multiple with the same -catalog-snapshots and -seed-sizes, each reads' factor from the target they
give and the CPU, the writes' CPU and the disk shares the profile's trial records,
and refused where the pair -catalog-snapshots gives is not the one the profile records,
naming both hashes, or naming each difference, where its hour, its multiple, a group's target, a
database's share of its work its own statements hold, its hold, its source, target, idle series, factor, reads' factor or
writes (each operation's measured statements, synthetic statements and tuples, each table's
share and synthetic statements), or a statement's calls differ in any minute; with -tier, the
neighbour-cpu.json that posts the neighbours' instance tier is refused where its tier is not the
one the profile's target and the CPU measured at each of its tier runs give.
The profile's log names the tier its targets give (`+neighbourTierRule+`).
loadgen neighbour-schema, neighbour-seed and neighbour-drive read the profile.`)
	dir := fs.String("series", "", "the directory of stored pages and fetch.json (required)")
	hourFlag := fs.String("hour", "", "the replayed hour's start, RFC 3339, such as 2026-11-30T22:00:00Z (required)")
	multiple := fs.Float64("multiple", 10, "the multiple of each database's measured load the run carries")
	dispatchDB := fs.String("dispatch-database", "dispatch", "the database the replay carries, which the load does not")
	snapshotsDir := fs.String("catalog-snapshots", "", "the directory of catalog snapshots, one .json file a CronJob run, from which the pair is chosen (required to write, but in a dry run of -seed-sizes alone)")
	seedSizesPath := fs.String("seed-sizes", "", "a dry run's sizes, CSV database,relation,kind,bytes: alone, every database's; beside a pair, a held database's: one the pair names as not readable, except one that is idle and not readable for want of CONNECT (no_connect)")
	sourcesPath := fs.String("sources", "", "CSV database,source naming a database's source where the stand-in rule's does not stand")
	textsPath := fs.String("statement-texts", "", "a JSON object of whole statement texts by query hash, for those Query Insights holds the first 4,500 bytes of alone, which no server runs")
	statBlocksPath := fs.String("stat-blocks", "", "a JSON object of production's mean blocks a call by database, each as mean_blocks, read_at and source, from its pg_stat_statements: posted beside the run's for a database that runs another's statements, whose blocks are not judged")
	trialPath := fs.String("trial", "", "the "+neighbourCPUFileName+" of a calibration's trial of this profile made without it, from which each database's reads take their factor")
	idlePath := fs.String("idle", "", "with -trial, the "+neighbourCPUFileName+" of the minute with no load after it")
	alonePaths := fs.String("alone", "", "with -trial, comma-separated "+neighbourCPUFileName+" files of each large database's run alone after it")
	secondPath := fs.String("second-trial", "", "with -trial, the "+neighbourCPUFileName+" of a run of the profile that -for-second-trial wrote: each minute's reads are set by how both trials' cost grows with the CPU")
	forSecond := fs.Bool("for-second-trial", false, "with -trial, write the load of a second trial, the factors and the reads raised as far as they may be, also where the forecast stops the calibration; no hour runs it")
	rulings := neighbourRulings{}
	fs.Var(rulings, "factor-ruling", "with -trial, the reference to INFRA-7170's architect's ruling on a database's factor outside "+
		fmt.Sprintf("%g to %g", neighbourFactorLeast, neighbourFactorMost)+", as DATABASE=REFERENCE (repeated, one a database)")
	slowRuling := fs.String("slow-minute-ruling", "", "with -trial, the reference to INFRA-7170's architect's ruling that the fit may leave out one minute of the runs alone in which all of the server was slow")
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
	case *check == "" && *snapshotsDir == "" && *seedSizesPath == "":
		return errors.New("-catalog-snapshots, the catalog snapshots the pair is chosen from, is required to write a profile, or a dry run's -seed-sizes")
	case *check != "" && *trialPath != "":
		return errors.New("-trial is refused with -check, which recomputes each factor from the trial the profile records")
	case *trialPath == "" && len(rulings) > 0:
		return errors.New("-factor-ruling goes with -trial, whose factors it rules on")
	case *trialPath == "" && *slowRuling != "":
		return errors.New("-slow-minute-ruling goes with -trial, whose runs alone it rules on")
	case *trialPath == "" && (*secondPath != "" || *forSecond):
		return errors.New("-second-trial and -for-second-trial go with -trial, the first one")
	case *secondPath != "" && *forSecond:
		return errors.New("-for-second-trial writes the load that -second-trial is a run of: give one of them")
	case *trialPath == "" && (*idlePath != "" || *alonePaths != ""):
		return errors.New("-idle and -alone go with -trial, after which they ran")
	case *check == "" && *tierPath != "":
		return errors.New("-tier goes with -check")
	}
	sources, err := readNeighbourSources(*sourcesPath)
	if err != nil {
		return err
	}
	in := neighbourProfileInputs{dir: *dir, hour: hour.UTC(), multiple: *multiple, dispatchDB: *dispatchDB, sources: sources, distributions: dists}
	if *textsPath != "" {
		b, err := os.ReadFile(*textsPath)
		if err == nil {
			err = json.Unmarshal(b, &in.wholeTexts)
		}
		if err != nil {
			return fmt.Errorf("-statement-texts: %w", err)
		}
	}
	if *statBlocksPath != "" {
		if in.statBlocks, err = readNeighbourStatBlocks(*statBlocksPath); err != nil {
			return err
		}
	}
	if *seedSizesPath != "" {
		if in.seedSizes, err = readNeighbourSeedSizes(*seedSizesPath); err != nil {
			return err
		}
	}
	if *snapshotsDir != "" {
		now := time.Now()
		if in.pair, err = chooseCatalogPair(*snapshotsDir, now); err != nil {
			return err
		}
		if *check == "" {
			if err := in.pair.checkAge(now); err != nil {
				return err
			}
		}
	}
	if *check != "" {
		stored, sum, err := readNeighbourProfile(*check)
		if err != nil {
			return err
		}
		if err := checkNeighbourPair(*check, stored.Sizes, in.pair); err != nil {
			return err
		}
		recomputed, err := computeNeighbourProfile(in)
		if err != nil {
			return err
		}
		var stop string
		if stored.Trial != nil {
			trial, why, err := stored.Trial.recomputed(recomputed)
			if err != nil {
				return fmt.Errorf("-check %s: %w", *check, err)
			}
			recomputed.carry(trial)
			stop = why
		}
		diffs := checkNeighbourProfile(stored, recomputed)
		if stop != "" {
			diffs = append(diffs, "the trial lets no profile be written: "+stop)
		}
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
	logger := newLogger("neighbour-profile")
	p, err := computeNeighbourProfile(in)
	if err != nil {
		return err
	}
	if *trialPath != "" {
		if err := takeNeighbourTrial(*trialPath, *idlePath, splitList(*alonePaths), *secondPath, *forSecond, *out, &p, rulings, *slowRuling, logger); err != nil {
			return err
		}
	}
	if err := writeCompactJSON(*out, p); err != nil {
		return err
	}
	if in.pair != nil {
		logger.Printf("catalog snapshot pair: %s", in.pair.reason())
		for line := range strings.SplitSeq(in.pair.summary(), "\n") {
			logger.Print(line)
		}
	} else {
		logger.Printf("sizes: %s", neighbourSeedSizesRule)
	}
	for _, g := range p.Groups {
		ownPeak, _ := g.OwnWorkTarget.peak()
		logger.Printf("%s: CPU target %s; own work %.3f, %.3f at its highest; blocks target %.0f/s; busiest stored hour %s at %.3f",
			g.Name, neighbourTargetLine(g.CPUTarget), g.OwnWorkTarget.sum()/60, ownPeak, g.blocksHour(), g.Busiest.Hour.Format("15:04Z"), g.Busiest.TargetCPUSPerS)
	}
	cpu, own := neighbourGroupsTotal(p.Groups)
	logger.Printf("every group: CPU target %s", neighbourTargetLine(cpu))
	change := neighbourReadsChange(p)
	logger.Printf("to follow production's CPU, a minute's reads change by %+.1f%% to %+.1f%%", 100*change[0], 100*change[1])
	logger.Printf("the trial's window: %s", p.TrialWindow)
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
		if t := p.Trial.of(d.Name); t != nil {
			factor += fmt.Sprintf(", reads' factor %.3f", t.Factor)
		}
		logger.Printf("%s: %s (%s), %d statements holding %.4f of its work%s%s, %d relations (%s)%s", d.Name, d.Source, d.SourceWhy, len(d.Statements), d.OwnMixWorkShare,
			factor, neighbourWritesNote(d.Writes), len(d.Relations), d.SizeSource, gapsNote(d.Gaps))
	}
	for _, e := range p.Excluded {
		logger.Printf("%s: excluded, %s", e.Name, e.Reason)
	}
	if p.Trial == nil {
		logger.Print("no -trial: the reads carry no factor for what their calls cost, so the profile is a trial's, not a calibrated run's")
	}
	logger.Printf("wrote %s", *out)
	return nil
}

func neighbourSnapshotRefOf(f catalogSnapshotFile) *neighbourSnapshotRef {
	return &neighbourSnapshotRef{StartedAt: f.snapshot.Started, SHA256: f.sha256}
}

func checkNeighbourPair(profile string, recorded neighbourSizesSource, pair *catalogSnapshotPair) error {
	switch {
	case recorded.Newer == nil && pair == nil:
		return nil
	case recorded.Newer == nil || recorded.Older == nil:
		return fmt.Errorf("-check %s records no catalog snapshot pair, its sizes the dry run's seed sizes, but -catalog-snapshots gives one", profile)
	case pair == nil:
		return fmt.Errorf("-check %s records the catalog snapshot pair of %s (sha256 %s) and %s (sha256 %s): give the -catalog-snapshots that holds it", profile,
			recorded.Older.StartedAt.Format(time.RFC3339), recorded.Older.SHA256, recorded.Newer.StartedAt.Format(time.RFC3339), recorded.Newer.SHA256)
	}
	given := []*neighbourSnapshotRef{neighbourSnapshotRefOf(pair.older), neighbourSnapshotRefOf(pair.newer)}
	for i, want := range []*neighbourSnapshotRef{recorded.Older, recorded.Newer} {
		if given[i].SHA256 != want.SHA256 || !given[i].StartedAt.Equal(want.StartedAt) {
			return fmt.Errorf("-check %s records the catalog snapshot pair of %s (sha256 %s) and %s (sha256 %s), and -catalog-snapshots gives %s (sha256 %s) and %s (sha256 %s)", profile,
				recorded.Older.StartedAt.Format(time.RFC3339), recorded.Older.SHA256, recorded.Newer.StartedAt.Format(time.RFC3339), recorded.Newer.SHA256,
				given[0].StartedAt.Format(time.RFC3339), given[0].SHA256, given[1].StartedAt.Format(time.RFC3339), given[1].SHA256)
		}
	}
	return nil
}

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

func gapsNote(gaps []string) string {
	if len(gaps) == 0 {
		return ""
	}
	return "; " + strings.Join(gaps, "; ")
}

type neighbourProfileInputs struct {
	dir           string
	hour          time.Time
	multiple      float64
	dispatchDB    string
	pair          *catalogSnapshotPair
	seedSizes     map[string][]neighbourRelation
	sources       map[string]string
	distributions neighbourDistributions
	wholeTexts    map[string]string
	statBlocks    map[string]neighbourStatBlocks
}

type neighbourStored struct {
	fetch                                       storedFetch
	cpu, blocks                                 []storedSeries
	aggExec, aggIO, aggLock, aggCalls, aggBlock []storedSeries
	qCalls, qExec, qIO, qLock, qBlock, qRow     []storedSeries
	transactions, statements, fetched           []storedSeries
	tuplesProcessed                             []storedSeries
}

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
		{neighbourSeriesCPUUsage, &s.cpu}, {neighbourSeriesBlocksRead, &s.blocks},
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
	if _, err := os.Stat(filepath.Join(dir, neighbourSeriesQueryRows+".jsonl")); err == nil {
		if s.qRow, err = readStoredSeries(dir, neighbourSeriesQueryRows); err != nil {
			return s, err
		}
	}
	return s, nil
}

type neighbourHourFigures struct {
	cpu                            neighbourMinutes
	exec, io, lock                 map[string]neighbourMinutes
	calls, sharedBlocks            map[string]neighbourMinutes
	disk, bufferCache              map[string]neighbourMinutes
	transactions, statements       map[string]neighbourMinutes
	fetched                        map[string]neighbourMinutes
	byOperation, tuplesByOperation map[string]map[string]neighbourMinutes
	qCalls, qExec, qIO, qLock      map[string]map[string]neighbourMinutes
	qBlocks, qRows                 map[string]map[string]neighbourMinutes
	replayed                       map[string]bool
	cpuSeen, execSeen, blkSeen     [60]bool
}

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
	f.qRows, _ = storedByDatabase(s.qRow, hourStart, "query_hash")
	f.replayed = map[string]bool{}
	for _, series := range [][]storedSeries{s.transactions, s.statements} {
		for _, one := range series {
			if _, have := one.minutes(hourStart); slices.Contains(have[:], true) {
				f.replayed[one.labels["database"]] = true
			}
		}
	}
	return f
}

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

func (f neighbourHourFigures) workUs(db string) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = max(0, f.exec[db][m]-f.io[db][m]-f.lock[db][m])
	}
	return out
}

func (f neighbourHourFigures) statementWorkUs(db, hash string) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = max(0, f.qExec[db][hash][m]-f.qIO[db][hash][m]-f.qLock[db][hash][m])
	}
	return out
}

func (f neighbourHourFigures) statementS(db string) neighbourMinutes {
	return f.workUs(db).scaled(1 / 1e6 / 60)
}

// instanceStatementS sums in one order: a reads' factor comes from it and multiplies calls that are
// then rounded, so a last bit that moved with the order would change a call that -check recomputes.
func (f neighbourHourFigures) instanceStatementS() neighbourMinutes {
	var out neighbourMinutes
	for _, db := range slices.Sorted(maps.Keys(f.exec)) {
		s := f.statementS(db)
		for m := range out {
			out[m] += s[m]
		}
	}
	return out
}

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

func roundMinutes(m neighbourMinutes) neighbourMinutes {
	for i := range m {
		m[i] = math.Round(m[i]*1000) / 1000
	}
	return m
}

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
	baseline := f.statements[neighbourIdleBaseline].sum()
	if baseline == 0 {
		return neighbourProfile{}, fmt.Errorf("%s holds no statement of %s in the hour from %s, which the idle rule weighs each database's statements against",
			neighbourSeriesStatements, neighbourIdleBaseline, in.hour.Format(time.RFC3339))
	}

	p := neighbourProfile{Hour: in.hour, Multiple: in.multiple,
		Series:     neighbourSeriesSource{Dir: in.dir, WindowStart: stored.fetch.Start, WindowEnd: stored.fetch.End},
		Instance:   neighbourInstance{CPUSecondsPerSecond: f.cpu, StatementSPerS: f.instanceStatementS(), DispatchDatabase: in.dispatchDB},
		WritesRule: neighbourWritesRule}
	switch {
	case in.pair != nil:
		p.Sizes = neighbourSizesSource{Older: neighbourSnapshotRefOf(in.pair.older), Newer: neighbourSnapshotRefOf(in.pair.newer), Rule: neighbourSizesRule}
	case in.seedSizes != nil:
		p.Sizes = neighbourSizesSource{Rule: neighbourSeedSizesRule}
	}

	texts := map[[2]string]string{}
	for _, s := range stored.qCalls {
		hash, text := s.labels["query_hash"], s.labels["querystring"]
		if whole, ok := in.wholeTexts[hash]; ok {
			if !strings.HasPrefix(neighbourStatementShape(whole), neighbourStatementShape(text)) {
				return neighbourProfile{}, fmt.Errorf("-statement-texts gives %s a text that does not start with the one Query Insights holds", hash)
			}
			text = whole
		}
		texts[[2]string{s.labels["database"], hash}] = text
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

	inSeries := map[string]bool{}
	for _, m := range []map[string]neighbourMinutes{f.exec, f.disk, f.transactions, f.statements} {
		for db := range m {
			inSeries[db] = true
		}
	}
	delete(inSeries, "")
	names, outside := map[string]bool{}, map[string]bool{}
	if in.pair != nil {
		for _, d := range in.pair.newer.snapshot.Databases {
			names[d.Name] = true
		}
		for db := range inSeries {
			if !names[db] {
				outside[db] = true
			}
		}
		for db := range in.sources {
			if !names[db] {
				return neighbourProfile{}, fmt.Errorf("-sources names %s, which the newer catalog snapshot %s does not hold", db, in.pair.newer.name())
			}
		}
	} else {
		maps.Copy(names, inSeries)
		for db := range in.seedSizes {
			names[db] = true
		}
		for db := range in.sources {
			names[db] = true
		}
	}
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
		var tuples float64
		for _, w := range neighbourWriteOperations {
			tuples += f.tuplesByOperation[db][w.op].sum()
		}
		statements := f.statements[db].sum()
		fact := neighbourFacts{name: db, statements: len(ownStatements(db)), ownShare: ownShare(db), schema: neighbourSchemaOf(db, in.dispatchDB),
			idle: neighbourIdle(tuples, statements, baseline)}
		switch {
		case fact.idle && !f.replayed[db]:
			fact.idleWhy = "no series in the replayed hour, so it carries its data and no load"
		case fact.idle:
			fact.idleWhy = fmt.Sprintf("idle: no tuple written and %.0f statements, at most %g times %s's %.0f", statements, neighbourIdleStatementRatio, neighbourIdleBaseline, baseline)
		}
		facts = append(facts, fact)
	}
	for _, db := range slices.Sorted(maps.Keys(outside)) {
		p.Excluded = append(p.Excluded, neighbourExcluded{Name: db, Reason: "not in the catalog snapshot", InstanceShare: ratio(f.statementS(db).sum(), instStatement)})
	}
	lenders := append(slices.Clone(facts), neighbourFacts{name: in.dispatchDB, statements: len(ownStatements(in.dispatchDB)),
		ownShare: ownShare(in.dispatchDB), schema: neighbourSchemaDispatch})

	var workAll float64
	workBySource := map[string]float64{}
	dbsBySource := map[string][]string{}
	for _, fact := range facts {
		db := fact.name
		source, why := in.sources[db], "-sources names it"
		if source == "" {
			source, why = neighbourDefaultSource(fact, lenders)
		}
		kind, lender, _ := strings.Cut(source, ":")
		d := neighbourDatabase{Name: db, Group: neighbourGroupOf(db, in.dispatchDB), Schema: fact.schema, Source: source, SourceWhy: why, Load: kind != neighbourSourceIdle,
			ReplayedSeries: f.replayed[db], OwnMixWorkShare: fact.ownShare, Distribution: in.distributions.of(db)}
		if s, ok := in.statBlocks[db]; ok {
			d.StatBlocks = &s
		}
		if kind == neighbourSourceIdle {
			d.IdleSeries = &neighbourIdleSeries{Transactions: f.transactions[db], Statements: f.statements[db], Disk: f.disk[db], BufferCache: f.bufferCache[db]}
		} else {
			d.Target = neighbourTargetOf(f, db, in.multiple)
			reads := f.readsScale(db)
			d.ReadsScale = &reads
			tw, missing := (*neighbourTableWrites)(nil), "no catalog snapshot pair: nothing divides its writes across its tables, so none runs"
			if in.pair != nil {
				tw, missing = in.pair.tableWrites(db)
			}
			var gaps []string
			d.Writes, gaps = neighbourWritesOf(f, db, in.multiple, tw, missing)
			d.Gaps = append(d.Gaps, gaps...)
			switch kind {
			case neighbourSourceOwn:
				hashes := ownStatements(db)
				if len(hashes) == 0 {
					return neighbourProfile{}, fmt.Errorf("-sources names %s own, but the series hold no statement of its own", db)
				}
				d.Mix, d.Statements = neighbourMixSchedule(f, db, db, hashes, texts, reads, in.multiple)
			case neighbourSourceBorrowed:
				hashes := ownStatements(lender)
				if len(hashes) == 0 {
					return neighbourProfile{}, fmt.Errorf("%s borrows %s's statements, but the series hold none of %s's", db, lender, lender)
				}
				d.Mix, d.Statements = neighbourMixSchedule(f, db, lender, hashes, texts, reads, in.multiple)
				if d.Mix.WorkUs.sum() == 0 {
					d.Gaps = append(d.Gaps, "no work in Query Insights' series, so the borrowed mix runs no call")
				}
			case neighbourSourceFitted:
				d.Fitted = fittedSchedule(f, db, reads, in.multiple)
				if len(d.Fitted.Unfitted) > 0 {
					d.Gaps = append(d.Gaps, fmt.Sprintf("statements of no fitted kind: %v", d.Fitted.Unfitted))
				}
			}
			work := f.workUs(db).sum()
			workAll += work
			workBySource[kind] += work
		}
		d.SizeSource, d.Relations, d.Gaps, d.Held = neighbourRelationsOf(db, fact.idle, in, d.Gaps)
		dbsBySource[kind] = append(dbsBySource[kind], db)
		p.Databases = append(p.Databases, d)
	}
	for db := range in.statBlocks {
		if !slices.ContainsFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == db }) {
			return neighbourProfile{}, fmt.Errorf("-stat-blocks names %s, which the profile does not hold", db)
		}
	}
	for _, kind := range []string{neighbourSourceOwn, neighbourSourceBorrowed, neighbourSourceFitted, neighbourSourceIdle} {
		p.Sources = append(p.Sources, neighbourSourceShare{Source: kind, WorkShare: ratio(workBySource[kind], workAll), Databases: dbsBySource[kind]})
	}

	for _, name := range neighbourGroups {
		g := neighbourGroup{Name: name}
		for _, d := range p.Databases {
			if d.Group == name && d.IdleSeries == nil {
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
	p.TrialWindow = neighbourTrialWindowOf(p.Databases)
	return p, nil
}

func neighbourTargetOf(f neighbourHourFigures, db string, multiple float64) neighbourDatabaseTarget {
	return neighbourDatabaseTarget{Calls: f.calls[db].scaled(multiple), Utility: f.byOperation[db]["UTILITY"].scaled(multiple), ExecMs: f.exec[db].scaled(multiple / 1e3),
		IOMs: f.io[db].scaled(multiple / 1e3), LockMs: f.lock[db].scaled(multiple / 1e3),
		Disk: f.disk[db].scaled(multiple), BufferCache: f.bufferCache[db].scaled(multiple), Transactions: f.transactions[db].scaled(multiple)}
}

const neighbourSparseMixShare = 0.1

// readsScale moves a database's reads between the minutes of the hour, its work over the hour
// unchanged, so that each minute costs its share of production's CPU there: the CPU for each second of
// statement work changes from minute to minute in production, and a load that followed the work alone
// would fall short in the minutes the CPU limits read.
func (f neighbourHourFigures) readsScale(db string) neighbourMinutes {
	work, inst := f.statementS(db), f.instanceStatementS()
	var perWork neighbourMinutes
	var cpu float64
	for m := range perWork {
		perWork[m] = ratio(f.cpu[m], inst[m])
		cpu += perWork[m] * work[m]
	}
	mean := ratio(cpu, work.sum())
	for m := range perWork {
		if perWork[m] = ratio(perWork[m], mean); mean == 0 || inst[m] == 0 {
			perWork[m] = 1
		}
	}
	return perWork
}

func neighbourMixSchedule(f neighbourHourFigures, db, mixDB string, hashes []string, texts map[[2]string]string, reads neighbourMinutes, multiple float64) (*neighbourMixScale, []neighbourStatement) {
	scale := &neighbourMixScale{WorkUs: f.workUs(db)}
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
		scale.Factor[m] = ratio(scale.WorkUs[m], scale.BaseWorkUs[m]) * reads[m]
	}
	origin := neighbourSourceOwn
	if mixDB != db {
		origin = neighbourSourceBorrowed + ":" + mixDB
	}
	var out []neighbourStatement
	for _, hash := range hashes {
		calls, exec := f.qCalls[mixDB][hash], f.qExec[mixDB][hash]
		s := neighbourStatement{Hash: hash, Text: texts[[2]string{mixDB, hash}], Origin: origin, BaseCalls: calls, MeanExecMs: ratio(exec.sum()/1e3, calls.sum()),
			MeanBlocks: ratio(f.qBlocks[mixDB][hash].sum(), calls.sum()), MeanRows: ratio(f.qRows[mixDB][hash].sum(), calls.sum())}
		var sched neighbourMinutes
		for m := range sched {
			if sparse(m) {
				s.BaseCalls[m] = calls.sum() / 60
			}
			sched[m] = s.BaseCalls[m] * scale.Factor[m]
		}
		s.Calls, s.BaseCalls = roundMinutes(sched.scaled(multiple)), roundMinutes(s.BaseCalls)
		var production neighbourMinutes
		if mixDB == db {
			measuredCalls, measuredExec := calls, exec.scaled(1e-3)
			s.MeasuredCalls, s.MeasuredExecMs, s.Share = &measuredCalls, &measuredExec, ratio(work[hash].sum(), scale.WorkUs.sum())
			production = roundMinutes(calls.scaled(multiple))
		} else {
			s.Share = ratio(work[hash].sum(), scale.MixWorkUs.sum())
			production = scale.borrowedCalls(s.BaseCalls, multiple)
		}
		s.ProductionCalls = &production
		out = append(out, s)
	}
	return scale, out
}

func fittedSchedule(f neighbourHourFigures, db string, reads neighbourMinutes, multiple float64) *neighbourFitted {
	ops := f.byOperation[db]
	selects := ops["SELECT"].scaled(multiple)
	for m := range selects {
		selects[m] *= reads[m]
	}
	out := &neighbourFitted{Selects: roundMinutes(selects), TuplesPerRead: max(1, ratio(f.fetched[db].sum(), ops["SELECT"].sum()))}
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

const (
	neighbourSizeMeasured   = "measured"
	neighbourSizeEmpty      = "empty"
	neighbourSizeUnreadable = "unreadable"
	neighbourSizeSeed       = "seed"
	neighbourSizeNone       = "none"
)

func neighbourRelationsOf(db string, idle bool, in neighbourProfileInputs, gaps []string) (string, []neighbourRelation, []string, string) {
	if in.pair != nil {
		d, _ := in.pair.newer.snapshot.database(db)
		switch {
		case d.State == catalogStateRead:
			return neighbourSizeMeasured, in.pair.relations(db), gaps, ""
		case idle && d.Reason == catalogReasonNoConnect:
			return neighbourSizeEmpty, nil, append(gaps, fmt.Sprintf("not readable in the catalog snapshot (%s): built as an empty database", d.Reason)), ""
		}
		idleness := "and idle"
		if !idle {
			idleness = "and not idle"
		}
		held := fmt.Sprintf("not readable in the newer catalog snapshot %s (%s) %s in the replayed hour, so no size of it is known: "+
			"every counted run waits for INFRA-7170's architect's ruling on it", in.pair.newer.name(), d.Reason, idleness)
		if rels, ok := in.seedSizes[db]; ok {
			return neighbourSizeSeed, rels, append(gaps, "held, and the dry run's -seed-sizes stand for its sizes"), held
		}
		return neighbourSizeUnreadable, nil, append(gaps, "held, and built as an empty database"), held
	}
	if rels, ok := in.seedSizes[db]; ok {
		return neighbourSizeSeed, rels, append(gaps, "seed sizes: no catalog snapshot pair, so the dry run's -seed-sizes stand for its sizes"), ""
	}
	return neighbourSizeNone, nil, append(gaps, "no sizes: neither a catalog snapshot pair nor -seed-sizes holds its relations, so each table takes the least size its statements need"), ""
}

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
	if stored.TrialWindow.StartMinute != recomputed.TrialWindow.StartMinute || stored.TrialWindow.Minutes != recomputed.TrialWindow.Minutes {
		diffs = append(diffs, fmt.Sprintf("the trial's window is %s, recomputed %s", stored.TrialWindow, recomputed.TrialWindow))
	}
	diffs = append(diffs, checkNeighbourTrial(stored.Trial, recomputed.Trial)...)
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
		if got.Held != want.Held {
			diffs = append(diffs, fmt.Sprintf("%s is held %q, recomputed %q", want.Name, got.Held, want.Held))
		}
		if got.Source != want.Source {
			diffs = append(diffs, fmt.Sprintf("%s's source is %s, recomputed %s (%s)", want.Name, got.Source, want.Source, want.SourceWhy))
			continue
		}
		minutes(want.Name+"'s calls target", got.Target.Calls, want.Target.Calls)
		minutes(want.Name+"'s utility calls target", got.Target.Utility, want.Target.Utility)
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
		switch {
		case want.IdleSeries != nil && got.IdleSeries == nil:
			diffs = append(diffs, want.Name+" holds no idle series")
		case want.IdleSeries != nil:
			minutes(want.Name+"'s idle transactions", got.IdleSeries.Transactions, want.IdleSeries.Transactions)
			minutes(want.Name+"'s idle statements", got.IdleSeries.Statements, want.IdleSeries.Statements)
			minutes(want.Name+"'s idle disk blocks", got.IdleSeries.Disk, want.IdleSeries.Disk)
			minutes(want.Name+"'s idle buffer cache blocks", got.IdleSeries.BufferCache, want.IdleSeries.BufferCache)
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
			production, err := got.productionCalls(g, stored.Multiple)
			if err != nil {
				diffs = append(diffs, err.Error())
				continue
			}
			minutes(fmt.Sprintf("%s's statement %s's production calls", want.Name, s.Hash), production, *s.ProductionCalls)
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
