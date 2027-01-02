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

const neighbourEveryOther = "*"

type neighbourCPUPerWork map[string]float64

func (c neighbourCPUPerWork) String() string { return "" }

func (c neighbourCPUPerWork) Set(v string) error {
	db, text, ok := strings.Cut(v, "=")
	of, err := strconv.ParseFloat(text, 64)
	if !ok || db == "" || err != nil || !(of > 0) || math.IsInf(of, 0) {
		return fmt.Errorf("%q is not DATABASE=SECONDS with SECONDS a finite number above 0", v)
	}
	if _, twice := c[db]; twice {
		return fmt.Errorf("%s is given twice", db)
	}
	c[db] = of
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
  - its CPU target in each minute: with -cpu-per-work, each database's work times its coefficient,
    summed and multiplied by -multiple. Without coefficients, its databases' share of the
    instance's work times the instance's CPU seconds a second (cpu/usage_time), times -multiple.
    Its own work target is its databases' work a second times -multiple;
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
Without -trials, each read runs at the multiple of production's calls: a trial of such a profile shows
what those calls cost on synthetic data, and is judged against no target.
With -trials FILE,..., each the `+neighbourCPUFileName+` of a trial of the whole load of this hour, the reads are set
for each minute, so that each database costs `+fmt.Sprint(neighbourSetAim)+` times its CPU target,
its writes included (setting). The load of a minute is the time that the server's
statements take in it: each call at the mean time of its statement in the newest trial that ran it, and
where an older trial alone ran it, longer by as much as the calls of the statements that both ran took
longer in the newest. What a second of load costs the server is the line through the minutes of the
newest trial (cpu_rise), flat above the highest of them, and below the lowest falling to the mean of the
trial of the lowest load. The minutes are those from the first one from which on every minute's blocks from disk
are at most `+fmt.Sprintf("%g%%", 100*neighbourInMemoryDiskShare)+` of the block accesses of all the neighbour databases together, `+fmt.Sprint(neighbourInMemoryMinutes)+` or more. A minute in which a
database's writes alone cost its target runs none of its reads (no_read_minutes). A statement that no
trial ran keeps the multiple of production's calls, and no_trial names it.
Up to production's calls (production_calls) a read sends its rows. -read-forms gives what a call of each
read sends, costs and touches in both forms: a read of more than `+fmt.Sprint(neighbourSerializeRowBytes>>10)+` kB of rows that touches the same blocks
in both, within `+fmt.Sprintf("%.0f%%", 100*neighbourSerializeBlocksApart)+`, has serialize, and its calls above
production's run on the server without sending a row (loadgen neighbour-drive).
The setting holds the forecast of the hour, its p95 minute and its highest minute beside the target; the
forecast with the multiple of production's calls alone (ten_times_calls) and with the multiple of its work
(ten_times_work); the work of all together over the multiple of production's (work_of_production); and for
each database what its reads cost over what the multiple of production's reads cost there (reads_cost),
their calls (reads_calls) and its CPU beside its own target (cpu_of_target).
With -ran PROFILE, the profile that the newest trial ran, -out is that profile, byte for byte, where the
trials forecast its reads from the target to `+fmt.Sprintf("%.0f%%", 100*neighbourCPUTolerance)+` above it over the hour, in its p95 minute and in its highest,
or where a ruling on forecast allows each of the three that misses: then the hour runs them. Otherwise -out is a profile with reads set again, which a trial runs first.
INFRA-7170's architect rules where the new reads' forecast is outside those limits (forecast), where
the newest trial's reads miss a second time (second-miss), where the work of all together is above `+fmt.Sprint(neighbourWorkMost)+` times
the multiple of production's (work), where databases that run another's statements hold over `+fmt.Sprintf("%.0f%%", 100*neighbourBorrowedMost)+` of the
work (borrowed), where a database's reads cost under `+fmt.Sprint(neighbourReadsCostLeast)+` times those of production there, or above `+fmt.Sprint(neighbourReadsCostMost)+` with `+fmt.Sprint(neighbourRuledWorkShare)+` or
more of the work (reads:DATABASE), and where a call of a database is forecast to touch over
`+fmt.Sprintf("%.0f%%", 100*neighbourBlockTolerance)+` more or fewer blocks than production's over the hour (blocks:DATABASE).
-setting-ruling LIMIT=VALUE,REFERENCE records such a ruling: how far that one limit may be passed, and where
it is written. Where a limit is passed with no ruling, or further than its ruling lets it, -out holds stop,
those reasons, beside the setting and no profile, and the command ends 1.
A trial is refused where it is of another hour or multiple, where its databases' CPU targets are not this
profile's, where it holds no figures of a database or a statement, and where one of its minutes holds no
CPU or no block accesses, which a later neighbour-cpu may read.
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
-multiple with the same -catalog-snapshots and -seed-sizes, and its reads from the trials that its setting
records,
and refused where the pair -catalog-snapshots gives is not the one the profile records,
naming both hashes, or naming each difference, where its hour, its multiple, a group's target, a
database's share of its work its own statements hold, its hold, its source, target, idle series, factor or
writes (each operation's measured statements, synthetic statements and tuples, each table's
share and synthetic statements), a statement's calls or production's of them, or the setting's
forecasts differ; with -tier, the
neighbour-cpu.json that posts the neighbours' instance tier is refused where its tier is not the
one the profile's target and the CPU measured at each of its tier runs give.
The profile's log names the tier its targets give (`+neighbourTierRule+`).
loadgen neighbour-schema, neighbour-seed and neighbour-drive read the profile.`)
	dir := fs.String("series", "", "the directory of stored pages and fetch.json (required)")
	hourFlag := fs.String("hour", "", "the replayed hour's start, RFC 3339, such as 2026-11-30T22:00:00Z (required)")
	multiple := fs.Float64("multiple", 10, "the multiple of each database's measured load the run carries")
	dispatchDB := fs.String("dispatch-database", "dispatch", "the database the replay carries, which the load does not")
	cpuPerWork := neighbourCPUPerWork{}
	fs.Var(cpuPerWork, "cpu-per-work", "CPU seconds for one second of database work, DATABASE=SECONDS, repeated; *=SECONDS supplies every database not named; -check uses the recorded coefficients when omitted")
	snapshotsDir := fs.String("catalog-snapshots", "", "the directory of catalog snapshots, one .json file a CronJob run, from which the pair is chosen (required to write, but in a dry run of -seed-sizes alone)")
	seedSizesPath := fs.String("seed-sizes", "", "a dry run's sizes, CSV database,relation,kind,bytes: alone, every database's; beside a pair, a held database's: one the pair names as not readable, except one that is idle and not readable for want of CONNECT (no_connect)")
	sourcesPath := fs.String("sources", "", "CSV database,source naming a database's source where the stand-in rule's does not stand")
	textsPath := fs.String("statement-texts", "", "a JSON object of whole statement texts by query hash, for those Query Insights holds the first 4,500 bytes of alone, which no server runs")
	statBlocksPath := fs.String("stat-blocks", "", "a JSON object of production's mean blocks a call by database, each as mean_blocks, read_at and source, from its pg_stat_statements: posted beside the run's for a database that runs another's statements, whose blocks are not judged")
	trialPaths := fs.String("trials", "", "comma-separated "+neighbourCPUFileName+" files of trials of the whole load of this hour, from which the reads of each minute are set")
	formsPath := fs.String("read-forms", "", "with -trials, a JSON object of what a call of each read sends and costs, plain and in the serialize form: source, and databases, each read's row_bytes, plain_ms, serialize_ms, plain_blocks and serialize_blocks by its hash")
	ranPath := fs.String("ran", "", "with -trials, the profile that the newest trial ran: where its reads are forecast to meet the limits of the hour, -out is that profile, byte for byte")
	var rulings []neighbourRuling
	fs.Func("setting-ruling", "with -trials, INFRA-7170's architect's ruling on one limit of the setting, LIMIT=VALUE,REFERENCE, repeated: how far the reads may pass it (LIMIT is forecast, second-miss, work, borrowed, reads:DATABASE or blocks:DATABASE)", func(text string) error {
		r, err := parseNeighbourRuling(text)
		rulings = append(rulings, r)
		return err
	})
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
	case *check != "" && *trialPaths != "":
		return errors.New("-trials is refused with -check, which recomputes each minute's reads from the trials the profile records")
	case *trialPaths == "" && (*formsPath != "" || len(rulings) > 0 || *ranPath != ""):
		return errors.New("-read-forms, -ran and -setting-ruling go with -trials, from which the reads are set")
	case *check == "" && *tierPath != "":
		return errors.New("-tier goes with -check")
	}
	if len(cpuPerWork) > 0 && cpuPerWork[neighbourEveryOther] == 0 {
		return fmt.Errorf("-cpu-per-work requires %s=SECONDS for every database not named", neighbourEveryOther)
	}
	sources, err := readNeighbourSources(*sourcesPath)
	if err != nil {
		return err
	}
	in := neighbourProfileInputs{dir: *dir, hour: hour.UTC(), multiple: *multiple, dispatchDB: *dispatchDB, cpuPerWork: cpuPerWork, sources: sources, distributions: dists}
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
		if len(cpuPerWork) == 0 {
			in.cpuPerWork = stored.Instance.CPUPerWork
		}
		recomputed, err := computeNeighbourProfile(in)
		if err != nil {
			return err
		}
		if s := stored.Setting; s != nil {
			if _, _, err := setNeighbourReads(&recomputed, s.Trials, s.ReadForms, s.Rulings); err != nil {
				return fmt.Errorf("-check %s: %w", *check, err)
			}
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
		newLogger("neighbour-profile").Printf("%s holds: its targets, reads, writes and schedule are the series' of %s at multiple %g", *check, hour.Format(time.RFC3339), *multiple)
		return nil
	}
	logger := newLogger("neighbour-profile")
	p, err := computeNeighbourProfile(in)
	if err != nil {
		return err
	}
	if *trialPaths != "" {
		stands, err := takeNeighbourTrials(neighbourTrialsInput{paths: splitList(*trialPaths), forms: *formsPath, ran: *ranPath, rulings: rulings}, &p)
		if err != nil {
			return err
		}
		if stands != nil {
			for _, line := range p.Setting.lines() {
				logger.Print(line)
			}
			logger.Printf("the newest trial's reads stand: its forecast is %s; wrote %s, the profile it ran", p.Setting.RanForecast, *out)
			return os.WriteFile(*out, stands, 0o644)
		}
		if beyond := p.Setting.unruled(); len(beyond) > 0 {
			s := p.Setting
			for _, line := range s.lines() {
				logger.Print(line)
			}
			stop := neighbourStop{Stop: strings.Join(beyond, "; "), Setting: s.posted()}
			if err := writeCompactJSON(*out, stop); err != nil {
				return err
			}
			return fmt.Errorf("no profile is written, and the calibration stops before its hour until INFRA-7170's architect rules (-setting-ruling): %s; %s holds the setting", stop.Stop, *out)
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
	logger.Printf("the trial runs %s", neighbourWindowSpan(p.TrialWindow.StartMinute, p.TrialWindow.Minutes))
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
		logger.Printf("%s: %s (%s), %d statements holding %.4f of its work%s%s, %d relations (%s)%s", d.Name, d.Source, d.SourceWhy, len(d.Statements), d.OwnMixWorkShare,
			factor, neighbourWritesNote(d.Writes), len(d.Relations), d.SizeSource, gapsNote(d.Gaps))
	}
	for _, e := range p.Excluded {
		logger.Printf("%s: excluded, %s", e.Name, e.Reason)
	}
	if p.Setting == nil {
		logger.Print("no -trials: each read runs at the multiple of production's calls, whatever its calls cost, so no run of this profile is judged")
	} else {
		for _, line := range p.Setting.lines() {
			logger.Print(line)
		}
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
	cpuPerWork    neighbourCPUPerWork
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

func (p neighbourProfile) groupCPU(f neighbourHourFigures, dbs []string) neighbourMinutes {
	inst := neighbourInstance{CPUSecondsPerSecond: f.cpu, StatementSPerS: f.instanceStatementS(), CPUPerWork: p.Instance.CPUPerWork}
	var out neighbourMinutes
	for _, db := range dbs {
		out = out.plus(inst.cpuTarget(db, f.statementS(db)))
	}
	return out.scaled(p.Multiple)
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
		Instance:   neighbourInstance{CPUSecondsPerSecond: f.cpu, StatementSPerS: f.instanceStatementS(), CPUPerWork: in.cpuPerWork, DispatchDatabase: in.dispatchDB},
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
				d.Mix, d.Statements = neighbourMixSchedule(f, db, db, hashes, texts, in.multiple)
			case neighbourSourceBorrowed:
				hashes := ownStatements(lender)
				if len(hashes) == 0 {
					return neighbourProfile{}, fmt.Errorf("%s borrows %s's statements, but the series hold none of %s's", db, lender, lender)
				}
				d.Mix, d.Statements = neighbourMixSchedule(f, db, lender, hashes, texts, in.multiple)
				if d.Mix.WorkUs.sum() == 0 {
					d.Gaps = append(d.Gaps, "no work in Query Insights' series, so the borrowed mix runs no call")
				}
			case neighbourSourceFitted:
				d.Fitted = fittedSchedule(f, db, in.multiple)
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

	for db := range in.cpuPerWork {
		if db != neighbourEveryOther && !slices.ContainsFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == db }) {
			return neighbourProfile{}, fmt.Errorf("-cpu-per-work names %s, which the profile does not hold", db)
		}
	}
	for _, name := range neighbourGroups {
		g := neighbourGroup{Name: name}
		for _, d := range p.Databases {
			if d.Group == name && d.IdleSeries == nil {
				g.Databases = append(g.Databases, d.Name)
			}
		}
		g.CPUTarget = p.groupCPU(f, g.Databases)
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
			cpu := p.groupCPU(stored.figuresAt(h), g.Databases).sum() / 60
			if g.Busiest.Hour.IsZero() || cpu > g.Busiest.TargetCPUSPerS {
				g.Busiest = neighbourBusiestHour{Hour: h, TargetCPUSPerS: cpu}
			}
		}
		p.Groups = append(p.Groups, g)
	}
	all, _ := neighbourGroupsTotal(p.Groups)
	p.TrialWindow = neighbourTrialWindowOf(all)
	return p, nil
}

func neighbourTargetOf(f neighbourHourFigures, db string, multiple float64) neighbourDatabaseTarget {
	return neighbourDatabaseTarget{Calls: f.calls[db].scaled(multiple), Utility: f.byOperation[db]["UTILITY"].scaled(multiple), ExecMs: f.exec[db].scaled(multiple / 1e3),
		IOMs: f.io[db].scaled(multiple / 1e3), LockMs: f.lock[db].scaled(multiple / 1e3),
		Disk: f.disk[db].scaled(multiple), BufferCache: f.bufferCache[db].scaled(multiple), Transactions: f.transactions[db].scaled(multiple)}
}

const neighbourSparseMixShare = 0.1

func neighbourMixSchedule(f neighbourHourFigures, db, mixDB string, hashes []string, texts map[[2]string]string, multiple float64) (*neighbourMixScale, []neighbourStatement) {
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
		scale.Factor[m] = ratio(scale.WorkUs[m], scale.BaseWorkUs[m])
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
	if !maps.Equal(stored.Instance.CPUPerWork, recomputed.Instance.CPUPerWork) {
		diffs = append(diffs, fmt.Sprintf("the CPU-per-work coefficients are %v, recomputed with %v", stored.Instance.CPUPerWork, recomputed.Instance.CPUPerWork))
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
	if stored.TrialWindow != recomputed.TrialWindow {
		diffs = append(diffs, fmt.Sprintf("the trial's window is %+v, recomputed %+v", stored.TrialWindow, recomputed.TrialWindow))
	}
	diffs = append(diffs, checkNeighbourSetting(stored.Setting, recomputed.Setting)...)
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
			if g.Serialize != s.Serialize {
				diffs = append(diffs, fmt.Sprintf("%s's statement %s has serialize %t, recomputed %t", want.Name, s.Hash, g.Serialize, s.Serialize))
			}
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
