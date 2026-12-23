package main

// The neighbour load: Dispatch's production instance also serves the secrets broker's database,
// the Legion daemons' and other databases, so a run of a candidate shape carries their load beside
// the replay. Each of those databases gets one test-owned database of its own under
// neighbourDatabasePrefix, holding its schema from its migrations in source and synthetic rows at
// its measured relation sizes, and the load replays its normalized statements, scaled to its work
// in each minute of the replayed hour at the multiple, beside synthetic writes at the multiple of
// its measured writes. No row of a production database is read: the inputs are Cloud Monitoring's
// stored series, the controller's catalog read of the relations' sizes and two reads of
// pg_stat_user_tables.
//
//   - loadgen neighbour-profile, in the issue pod, reads the stored series (neighbour_series.go)
//     into the profile: each database's statements and per-minute schedule, its writes
//     (neighbour_writes.go), its sizes, and each group's per-minute CPU and block targets
//     (neighbour_profile.go); with -check it recomputes a stored profile from the series, and the
//     neighbours' instance tier (neighbour_tier.go).
//   - loadgen neighbour-schema, in the issue pod, reads each schema's migrations at a commit
//     (neighbour_schema.go).
//   - loadgen neighbour-seed, on the prepared copy, makes and fills the databases
//     (neighbour_seed.go, neighbour_fill.go).
//   - loadgen neighbour-drive, beside the replay, runs the schedule and writes neighbour.json
//     (neighbour_drive.go, neighbour_params.go, neighbour_writes.go, neighbour_compare.go).
//   - loadgen neighbour-cpu, in the issue pod, reads the run's instance for each group's CPU and
//     block accesses by minute beside the targets and each database's work, judges a calibration
//     and posts the neighbours' instance tier (neighbour_cpu.go, neighbour_tier.go).

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// The two groups the targets and the price of a shape with Dispatch alone split the databases
// into: the broker's database, and the daemons' and every other database but Dispatch's.
const (
	neighbourGroupBroker  = "broker"
	neighbourGroupDaemons = "daemons"
)

// neighbourGroups are the groups in the order every file lists them.
var neighbourGroups = []string{neighbourGroupBroker, neighbourGroupDaemons}

// The limits a load meets its targets within, as shares of each target: its CPU over the hour and
// in the minutes its target is at its p95 and at its highest may run up to neighbourCPUTolerance
// above the target and never under it, since a shared run is judged on its instance's raw CPU,
// which a short load would understate; its block accesses over the hour come within
// neighbourBlockTolerance either side.
const (
	neighbourCPUTolerance   = 0.10
	neighbourBlockTolerance = 0.25
)

// neighbourMinuteSentFloor is the share of a measured minute's schedule the load must send for the
// run to carry its neighbours: under it in any minute, the run is void.
const neighbourMinuteSentFloor = 0.95

// neighbourSystemDatabases are an instance's databases that carry no workload of their own: every
// Cloud SQL instance, a run's scratch instance included, holds them and their load already.
var neighbourSystemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true, "cloudsqladmin": true}

// neighbourGroupOf is the group a production database belongs to, "" for the replay's database and
// the system databases.
func neighbourGroupOf(database, dispatchDB string) string {
	switch {
	case database == dispatchDB || neighbourSystemDatabases[database]:
		return ""
	case database == "broker":
		return neighbourGroupBroker
	}
	return neighbourGroupDaemons
}

// The migration sets a neighbour database's schema comes from, and the catalog a database takes
// where no repository holds its schema.
const (
	neighbourSchemaBroker   = "broker"
	neighbourSchemaDaemon   = "daemon"
	neighbourSchemaDispatch = "dispatch"
	neighbourSchemaCatalog  = "catalog"
)

// neighbourSchemaOf is the schema a production database runs: the broker's migrations, Dispatch's
// for the replay's database and its siblings (dispatch_stg), the daemon's for every legion*
// database, and the catalog read of any other.
func neighbourSchemaOf(database, dispatchDB string) string {
	switch {
	case database == "broker":
		return neighbourSchemaBroker
	case database == dispatchDB || strings.HasPrefix(database, dispatchDB+"_"):
		return neighbourSchemaDispatch
	case strings.HasPrefix(database, "legion"):
		return neighbourSchemaDaemon
	}
	return neighbourSchemaCatalog
}

// The sources of a database's statements.
const (
	neighbourSourceOwn      = "own"
	neighbourSourceBorrowed = "borrowed"
	neighbourSourceFitted   = "fitted"
	neighbourSourceIdle     = "idle"
)

// neighbourOwnMixFloor is the least share of a database's own work its own statements' series
// must hold for it to replay them: a mix holding less carries almost none of what its database
// does, so scaling it to the database's work runs a few statements far past their measured share.
const neighbourOwnMixFloor = 0.1

// neighbourFacts is what the stand-in rule reads of one database.
type neighbourFacts struct {
	name string
	// statements is how many statements of its own the per-query series hold, and ownShare their
	// share of its work in the hour.
	statements int
	ownShare   float64
	// load says its own Cloud SQL series show a transaction or a statement in the replayed hour.
	load   bool
	schema string
}

// neighbourDefaultSource is the stand-in rule, and why it gave its source: a database whose own
// series show no load is idle and carries data only; one whose own statements hold at least
// neighbourOwnMixFloor of its work replays them (own); any other with load takes the mix of the
// database of its schema with the most statements whose own statements hold that share of its own
// work (borrowed:<lender>), or, where its schema has no such database, statements fitted to its
// own series (fitted).
func neighbourDefaultSource(db neighbourFacts, all []neighbourFacts) (string, string) {
	switch {
	case !db.load:
		return neighbourSourceIdle, "its own series show no transaction and no statement in the hour"
	case db.statements > 0 && db.ownShare >= neighbourOwnMixFloor:
		return neighbourSourceOwn, fmt.Sprintf("its %d statements hold %.4f of its work, at least %g", db.statements, db.ownShare, neighbourOwnMixFloor)
	}
	why := "the series hold no statement of its own"
	if db.statements > 0 {
		why = fmt.Sprintf("its %d statements hold %.4f of its work, under %g", db.statements, db.ownShare, neighbourOwnMixFloor)
	}
	lender := ""
	most := 0
	for _, other := range all {
		if other.name == db.name || other.schema != db.schema || other.ownShare < neighbourOwnMixFloor {
			continue
		}
		if other.statements > most || other.statements == most && other.statements > 0 && other.name < lender {
			lender, most = other.name, other.statements
		}
	}
	if lender != "" {
		return neighbourSourceBorrowed + ":" + lender, fmt.Sprintf("%s, so it takes the mix of %s, the database of its schema with the most statements whose own hold at least %g of its work",
			why, lender, neighbourOwnMixFloor)
	}
	return neighbourSourceFitted, fmt.Sprintf("%s, and no database of its schema has statements that hold %g of its own work, so its reads are fitted to its own series", why, neighbourOwnMixFloor)
}

// neighbourSourceKind is a source without its lender.
func neighbourSourceKind(source string) string {
	kind, _, _ := strings.Cut(source, ":")
	return kind
}

// neighbourTestDatabase is the test-owned database that carries a production database's load.
func neighbourTestDatabase(database string) string { return neighbourDatabasePrefix + database }

// neighbourDSN is base, a Postgres URL or keyword DSN read from a -dsn-file, naming database in
// place of the one it names. A keyword DSN takes a last dbname, which pgx reads over an earlier
// one.
func neighbourDSN(base, database string) (string, error) {
	if strings.HasPrefix(base, "postgres://") || strings.HasPrefix(base, "postgresql://") {
		u, err := url.Parse(base)
		if err != nil {
			return "", fmt.Errorf("the DSN does not parse as a URL")
		}
		u.Path, u.RawPath = "/"+database, ""
		return u.String(), nil
	}
	quoted := strings.ReplaceAll(strings.ReplaceAll(database, `\`, `\\`), `'`, `\'`)
	return base + " dbname='" + quoted + "'", nil
}

// readNeighbourDSN reads -dsn-file through the package's one credential reader.
func readNeighbourDSN(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("-dsn-file is required: the file holding the run instance's login as a Postgres DSN")
	}
	var dsn string
	if err := readCredentials(credentialFile{"-dsn", "-dsn-file", path, &dsn}); err != nil {
		return "", err
	}
	return dsn, nil
}

// neighbourMinutes is one figure in each minute of the replayed hour, index 0 for its first.
type neighbourMinutes [60]float64

func (m neighbourMinutes) sum() float64 {
	s := 0.0
	for _, v := range m {
		s += v
	}
	return s
}

func (m neighbourMinutes) peak() (float64, int) {
	at := 0
	for i, v := range m {
		if v > m[at] {
			at = i
		}
	}
	return m[at], at
}

func (m neighbourMinutes) scaled(f float64) neighbourMinutes {
	for i := range m {
		m[i] *= f
	}
	return m
}

// neighbourDatabaseRunOf is db as a run starts carrying it, beside production's figures at the
// multiple from the profile: its source, the share of its work its own statements cover, its
// mix's factor, its CPU and block targets in each minute, and each write operation's statements
// and tuples. Its CPU target is its group's rule for it alone: its share of the instance's work
// times the instance's CPU, so a group's databases' targets sum to the group's.
func neighbourDatabaseRunOf(db neighbourDatabase, inst neighbourInstance) neighbourDatabaseRun {
	d := neighbourDatabaseRun{Name: db.Name, TestDatabase: neighbourTestDatabase(db.Name), Group: db.Group, Source: db.Source, SourceWhy: db.SourceWhy,
		OwnMixWorkShare: db.OwnMixWorkShare, Gaps: db.Gaps, DiskTarget: db.Target.Disk.scaled(1.0 / 60), BufferCacheTarget: db.Target.BufferCache.scaled(1.0 / 60)}
	if db.Mix != nil {
		factor := db.Mix.Factor
		d.Factor = &factor
	}
	for m := range d.CPUTarget {
		// The target's work is at the multiple and the instance's at production's rate, so their
		// ratio is the share at the multiple, as the group's target takes it.
		workS := max(0, db.Target.ExecMs[m]-db.Target.IOMs[m]-db.Target.LockMs[m]) / 1e3 / 60
		if inst.StatementSPerS[m] > 0 {
			d.CPUTarget[m] = workS / inst.StatementSPerS[m] * inst.CPUSecondsPerSecond[m]
		}
	}
	if db.Writes != nil {
		for _, op := range db.Writes.Operations {
			w := neighbourWriteRun{Operation: op.Operation, ProductionStatements: op.Statements, ProductionTuples: op.Tuples}
			for _, tuples := range neighbourTupleOnlyTuples(op) {
				for m, n := range tuples {
					if n > 0 {
						w.SyntheticStatements[m]++
					}
				}
			}
			d.Writes = append(d.Writes, w)
		}
	}
	return d
}

// neighbourProfile is the file loadgen neighbour-profile writes from the stored series: the
// replayed hour, the multiple, each group's per-minute targets, each database's source, schedule,
// writes and sizes. It holds numbers, database and table names and statement texts, and nothing
// that names the instance or its project.
type neighbourProfile struct {
	Hour     time.Time `json:"hour"`
	Multiple float64   `json:"multiple"`
	// Series is the stored window the profile was read from and the files that gave it.
	Series   neighbourSeriesSource `json:"series"`
	Instance neighbourInstance     `json:"instance"`
	Groups   []neighbourGroup      `json:"groups"`
	// Sources is each source's share of every neighbour database's work in the hour.
	Sources []neighbourSourceShare `json:"sources"`
	// WritesRule says where each database's writes come from, and WritesWork the writes' work each
	// mix's factor leaves out.
	WritesRule string               `json:"writes_rule"`
	WritesWork neighbourWritesWork  `json:"writes_work"`
	Sizes      neighbourSizesSource `json:"sizes"`
	Databases  []neighbourDatabase  `json:"databases"`
	// Excluded are the replay's database and the system databases, whose load the run carries
	// already, with each one's share of the instance's statement time.
	Excluded []neighbourExcluded `json:"excluded"`
}

// neighbourWritesWork is the run of the writes alone whose work each mix's factor leaves out:
// its neighbour-cpu.json, that file's SHA-256 and the profile it drove; none where Note says so.
type neighbourWritesWork struct {
	File          string `json:"file,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	ProfileSHA256 string `json:"profile_sha256,omitempty"`
	Note          string `json:"note,omitempty"`
}

// neighbourSeriesSource is where a profile's series came from.
type neighbourSeriesSource struct {
	Dir         string    `json:"dir"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
}

// neighbourInstance is production's instance in each minute of the hour: its CPU seconds a second
// (cpu/usage_time) and every database's statement time a second (Query Insights' execution less
// I/O and lock time).
type neighbourInstance struct {
	CPUSecondsPerSecond neighbourMinutes `json:"cpu_s_per_s"`
	StatementSPerS      neighbourMinutes `json:"statement_s_per_s"`
	DispatchDatabase    string           `json:"dispatch_database"`
}

// neighbourGroup is one group's targets in each minute of the hour, at the multiple: its CPU (its
// databases' share of the instance's statement time times the instance's CPU) and its block
// accesses by source (blocks_read_count), the busiest stored hour's CPU, and its databases' own
// work beside them.
type neighbourGroup struct {
	Name      string   `json:"name"`
	Databases []string `json:"databases"`
	// CPUTarget is CPU seconds a second, at the multiple.
	CPUTarget neighbourMinutes `json:"cpu_target_s_per_s"`
	// OwnWorkTarget is its databases' own work (execution − I/O − lock time) in seconds a second,
	// at the multiple: what Query Insights counts of them, without the instance's CPU it leaves out.
	OwnWorkTarget neighbourMinutes `json:"own_work_target_s_per_s"`
	// DiskTarget and BufferCacheTarget are blocks a second, at the multiple.
	DiskTarget        neighbourMinutes     `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes     `json:"buffer_cache_target_per_s"`
	Busiest           neighbourBusiestHour `json:"busiest"`
}

// cpuHour and cpuPeak are the CPU target's mean over the hour and its highest minute.
func (g neighbourGroup) cpuHour() float64 { return g.CPUTarget.sum() / 60 }

func (g neighbourGroup) cpuPeak() (float64, int) { return g.CPUTarget.peak() }

// blocksHour is the block target's mean over the hour, both sources.
func (g neighbourGroup) blocksHour() float64 {
	return (g.DiskTarget.sum() + g.BufferCacheTarget.sum()) / 60
}

// neighbourBusiestHour is the clock hour of the stored window in which the group's CPU estimate
// was highest, at the multiple: the stored series cover only that window, not the whole day.
type neighbourBusiestHour struct {
	Hour           time.Time `json:"hour"`
	TargetCPUSPerS float64   `json:"target_cpu_s_per_s"`
}

// neighbourSourceShare is one source's share of every neighbour database's work.
type neighbourSourceShare struct {
	Source    string   `json:"source"`
	WorkShare float64  `json:"work_share"`
	Databases []string `json:"databases"`
}

// neighbourSizesSource is where the relation sizes came from and when they were read.
type neighbourSizesSource struct {
	File   string    `json:"file"`
	ReadAt time.Time `json:"read_at"`
	Rule   string    `json:"rule"`
}

// neighbourDatabase is one production database the load stands for.
type neighbourDatabase struct {
	Name   string `json:"name"`
	Group  string `json:"group"`
	Schema string `json:"schema"`
	// Source is own, borrowed:<lender>, fitted or idle, and SourceWhy why; Load says its own series
	// show load in the hour, which decides whether it carries any.
	Source    string `json:"source"`
	SourceWhy string `json:"source_why"`
	Load      bool   `json:"load"`
	// OwnMixWorkShare is the share of its work in the hour its own statements' series hold.
	OwnMixWorkShare float64 `json:"own_mix_work_share"`
	// Target is its own series in each minute at the multiple.
	Target     neighbourDatabaseTarget `json:"target"`
	Mix        *neighbourMixScale      `json:"mix,omitempty"`
	Statements []neighbourStatement    `json:"statements,omitempty"`
	Fitted     *neighbourFitted        `json:"fitted,omitempty"`
	Writes     *neighbourWrites        `json:"writes,omitempty"`
	// SizeSource says where Relations come from: measured (the controller's read), estimate
	// (neighbourSizesRule's), seed (a dry run's -seed-sizes) or none.
	SizeSource   string                `json:"size_source"`
	Relations    []neighbourRelation   `json:"relations"`
	Distribution neighbourDistribution `json:"distribution"`
	Gaps         []string              `json:"gaps,omitempty"`
}

// neighbourMixScale is how a database's mix is scaled in each minute: its work at production's
// rate (Query Insights' aggregate execution − I/O − lock time, µs), W10, the work its writes did
// in the run of the writes alone at the multiple (µs), the mix's measured work, the work of its
// base calls (the measured work, or in a sparse minute the mix's mean work a minute), and the
// factor each statement's base calls take: max(0, work − W10 / multiple) over the base calls'
// work, so the mix and the writes at the multiple make the multiple of the database's work.
// SparseMinutes are the minutes whose base calls are each statement's mean calls a minute.
type neighbourMixScale struct {
	WorkUs                 neighbourMinutes `json:"work_us"`
	WritesWorkAtMultipleUs neighbourMinutes `json:"writes_work_at_multiple_us"`
	MixWorkUs              neighbourMinutes `json:"mix_work_us"`
	BaseWorkUs             neighbourMinutes `json:"base_work_us"`
	Factor                 neighbourMinutes `json:"factor"`
	SparseMinutes          []int            `json:"sparse_minutes,omitempty"`
}

// neighbourDatabaseTarget is a database's figures in each minute at the multiple: Query Insights'
// aggregate calls and execution, I/O and lock time (ms), its blocks read by source
// (blocks_read_count), and its own Cloud SQL series' transactions.
type neighbourDatabaseTarget struct {
	Calls        neighbourMinutes `json:"calls"`
	ExecMs       neighbourMinutes `json:"exec_ms"`
	IOMs         neighbourMinutes `json:"io_ms"`
	LockMs       neighbourMinutes `json:"lock_ms"`
	Disk         neighbourMinutes `json:"disk_blocks"`
	BufferCache  neighbourMinutes `json:"buffer_cache_blocks"`
	Transactions neighbourMinutes `json:"transactions"`
}

// neighbourStatement is one statement a database runs: its normalized text, where it comes from,
// and its calls in each minute at the multiple, its base calls times its database's factor times
// the multiple. Measured holds its own calls and execution time in each minute at production's
// rate, for a statement of the database's own.
type neighbourStatement struct {
	Hash   string           `json:"hash"`
	Text   string           `json:"text"`
	Origin string           `json:"origin"`
	Calls  neighbourMinutes `json:"calls"`
	// BaseCalls is its measured calls in each minute, or in a sparse minute its mean calls a
	// minute over the hour, at production's rate.
	BaseCalls neighbourMinutes `json:"base_calls"`
	// MeanExecMs is its measured execution time a call over the hour, and Share its part of its
	// database's (or, borrowed, its lender's) work.
	MeanExecMs float64 `json:"mean_exec_ms"`
	Share      float64 `json:"share"`
	// MeasuredCalls and MeasuredExecMs are its own series at production's rate, for own statements.
	MeasuredCalls  *neighbourMinutes `json:"measured_calls,omitempty"`
	MeasuredExecMs *neighbourMinutes `json:"measured_exec_ms,omitempty"`
}

// neighbourFitted is a fitted database's reads in each minute at the multiple, its own
// statements_executed_count of SELECT, and the tuples a read fetches (tuples_fetched_count over
// those reads in the hour). Its writes are its Writes, as every database's are.
type neighbourFitted struct {
	Selects       neighbourMinutes `json:"selects"`
	TuplesPerRead float64          `json:"tuples_per_read"`
	// Unfitted is each operation type's count in the hour that is neither a read nor a write the
	// load runs (UTILITY, MERGE and the like).
	Unfitted map[string]float64 `json:"unfitted,omitempty"`
}

// neighbourWrites is a database's synthetic writes: for each operation, its statements and tuples
// in each minute at the multiple, from its own Cloud SQL series, and how they divide across its
// tables, each table's share of that operation's tuples between two reads of pg_stat_user_tables
// (File, read at FirstRead and SecondRead).
type neighbourWrites struct {
	File       string             `json:"file,omitempty"`
	FirstRead  time.Time          `json:"first_read,omitzero"`
	SecondRead time.Time          `json:"second_read,omitzero"`
	Operations []neighbourWriteOp `json:"operations"`
}

// neighbourWriteOp is one operation's writes: INSERT, UPDATE or DELETE. SyntheticStatements are the
// statements its tuple-only minutes add, one for each table that takes tuples there.
type neighbourWriteOp struct {
	Operation           string                `json:"operation"`
	Statements          neighbourMinutes      `json:"statements"`
	Tuples              neighbourMinutes      `json:"tuples"`
	SyntheticStatements neighbourMinutes      `json:"synthetic_statements"`
	Tables              []neighbourTableShare `json:"tables,omitempty"`
}

// neighbourTableShare is one table's part of an operation: its count of the operation's tuples
// between the two reads (n_tup_ins, n_tup_upd or n_tup_del), that count's share of every table's,
// and the statement it takes in each tuple-only minute in which it takes tuples.
type neighbourTableShare struct {
	Table               string           `json:"table"`
	Tuples              int64            `json:"tuples"`
	Share               float64          `json:"share"`
	SyntheticStatements neighbourMinutes `json:"synthetic_statements"`
}

// neighbourRelation is one relation's measured size: a table's pg_table_size (its heap, TOAST and
// maps, no index) or an index's pg_relation_size.
type neighbourRelation struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
}

// neighbourDistribution is the synthetic data's value distribution, the one thing a calibration
// may tune: the distinct values of a column that is no key, as a share of its table's rows, and
// the Zipf exponent the draws of a statement's parameters take over the rows they sample (0 is
// uniform).
type neighbourDistribution struct {
	DistinctRatio float64 `json:"distinct_ratio"`
	DrawSkew      float64 `json:"draw_skew"`
}

// neighbourDefaultDistribution is a database's distribution until a calibration tunes it.
var neighbourDefaultDistribution = neighbourDistribution{DistinctRatio: 0.01, DrawSkew: 0}

// neighbourExcluded is a database no group holds, with why and its share of the instance's
// statement time in the hour.
type neighbourExcluded struct {
	Name          string  `json:"name"`
	Reason        string  `json:"reason"`
	InstanceShare float64 `json:"instance_share"`
}

// readNeighbourProfile reads -profile and refuses one that holds no database or no multiple, and
// answers its SHA-256, which every file a run makes from it records.
func readNeighbourProfile(path string) (neighbourProfile, string, error) {
	var p neighbourProfile
	if path == "" {
		return p, "", fmt.Errorf("-profile is required: the profile loadgen neighbour-profile wrote")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return p, "", fmt.Errorf("-profile: %w", err)
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, "", fmt.Errorf("-profile %s does not decode: %w", path, err)
	}
	if len(p.Databases) == 0 {
		return p, "", fmt.Errorf("-profile %s holds no database to carry", path)
	}
	if p.Multiple <= 0 {
		return p, "", fmt.Errorf("-profile %s holds no multiple", path)
	}
	sum := sha256.Sum256(b)
	return p, hex.EncodeToString(sum[:]), nil
}

// neighbourChosenDatabases is the profile's databases, or those of only where it names any,
// refusing a name the profile does not hold.
func neighbourChosenDatabases(p neighbourProfile, only []string) ([]neighbourDatabase, error) {
	var out []neighbourDatabase
	for _, d := range p.Databases {
		if len(only) == 0 || slices.Contains(only, d.Name) {
			out = append(out, d)
		}
	}
	for _, name := range only {
		if !slices.ContainsFunc(out, func(d neighbourDatabase) bool { return d.Name == name }) {
			return nil, fmt.Errorf("-databases names %s, which the profile does not hold", name)
		}
	}
	return out, nil
}

func splitList(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
