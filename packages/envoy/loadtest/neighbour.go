package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

const (
	neighbourGroupBroker  = "broker"
	neighbourGroupDaemons = "daemons"
)

var neighbourGroups = []string{neighbourGroupBroker, neighbourGroupDaemons}

const (
	neighbourCPUTolerance   = 0.10
	neighbourBlockTolerance = 0.25
	// neighbourBorrowedMost is the most of the neighbours' work that databases running another's
	// statements may hold together and stay out of the blocks a call is judged by.
	neighbourBorrowedMost = 0.05
)

const neighbourMinuteSentFloor = 0.95

var neighbourSystemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true, "cloudsqladmin": true}

func neighbourGroupOf(database, dispatchDB string) string {
	switch {
	case database == dispatchDB || neighbourSystemDatabases[database]:
		return ""
	case database == "broker":
		return neighbourGroupBroker
	}
	return neighbourGroupDaemons
}

const (
	neighbourSchemaBroker   = "broker"
	neighbourSchemaDaemon   = "daemon"
	neighbourSchemaDispatch = "dispatch"
	neighbourSchemaCatalog  = "catalog"
)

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

const (
	neighbourSourceOwn      = "own"
	neighbourSourceBorrowed = "borrowed"
	neighbourSourceFitted   = "fitted"
	neighbourSourceIdle     = "idle"
)

const neighbourOwnMixFloor = 0.1

const (
	neighbourIdleBaseline       = "postgres"
	neighbourIdleStatementRatio = 1.1
)

func neighbourIdle(tuples, statements, baseline float64) bool {
	return tuples == 0 && statements <= neighbourIdleStatementRatio*baseline
}

type neighbourFacts struct {
	name       string
	statements int
	ownShare   float64
	idle       bool
	idleWhy    string
	schema     string
}

func neighbourDefaultSource(db neighbourFacts, all []neighbourFacts) (string, string) {
	switch {
	case db.idle:
		return neighbourSourceIdle, db.idleWhy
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
		if other.name == db.name || other.idle || other.schema != db.schema || other.ownShare < neighbourOwnMixFloor {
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
	return neighbourSourceFitted, fmt.Sprintf("%s, and no database of its schema that is not idle has statements that hold %g of its own work, so its reads are fitted to its own series", why, neighbourOwnMixFloor)
}

func neighbourSourceKind(source string) string {
	kind, _, _ := strings.Cut(source, ":")
	return kind
}

func neighbourTestDatabase(database string) string { return neighbourDatabasePrefix + database }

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

func (m neighbourMinutes) times(by neighbourMinutes) neighbourMinutes {
	for i := range m {
		m[i] *= by[i]
	}
	return m
}

func (m neighbourMinutes) plus(with neighbourMinutes) neighbourMinutes {
	for i := range m {
		m[i] += with[i]
	}
	return m
}

func (m neighbourMinutes) scaled(f float64) neighbourMinutes {
	for i := range m {
		m[i] *= f
	}
	return m
}

func neighbourDatabaseRunOf(db neighbourDatabase, inst neighbourInstance) neighbourDatabaseRun {
	d := neighbourDatabaseRun{Name: db.Name, TestDatabase: neighbourTestDatabase(db.Name), Group: db.Group, Source: db.Source, SourceWhy: db.SourceWhy,
		OwnMixWorkShare: db.OwnMixWorkShare, StatBlocks: db.StatBlocks, Gaps: db.Gaps, CallsTarget: db.Target.Calls, TransactionsTarget: db.Target.Transactions, DiskTarget: db.Target.Disk.scaled(1.0 / 60), BufferCacheTarget: db.Target.BufferCache.scaled(1.0 / 60)}
	if db.Mix != nil {
		factor := db.Mix.Factor
		d.Factor = &factor
	}
	work := db.Target.workMs().scaled(1.0 / 60e3)
	d.WorkTarget = db.workTarget()
	d.CPUTarget = inst.cpuTarget(db.Name, work)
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

// workTarget is production's work at the multiple, in seconds a second.
func (d neighbourDatabase) workTarget() neighbourMinutes {
	return d.Target.workMs().scaled(1.0 / 60e3)
}

type neighbourProfile struct {
	Hour        time.Time              `json:"hour"`
	Multiple    float64                `json:"multiple"`
	Series      neighbourSeriesSource  `json:"series"`
	Instance    neighbourInstance      `json:"instance"`
	Groups      []neighbourGroup       `json:"groups"`
	Sources     []neighbourSourceShare `json:"sources"`
	WritesRule  string                 `json:"writes_rule"`
	TrialWindow neighbourTrialWindow   `json:"trial_window"`
	Setting     *neighbourSetting      `json:"setting,omitempty"`
	Sizes       neighbourSizesSource   `json:"sizes"`
	Databases   []neighbourDatabase    `json:"databases"`
	Excluded    []neighbourExcluded    `json:"excluded"`
}

type neighbourSeriesSource struct {
	Dir         string    `json:"dir"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
}

type neighbourInstance struct {
	CPUSecondsPerSecond neighbourMinutes    `json:"cpu_s_per_s"`
	StatementSPerS      neighbourMinutes    `json:"statement_s_per_s"`
	DispatchDatabase    string              `json:"dispatch_database"`
	CPUPerWork          neighbourCPUPerWork `json:"cpu_per_work,omitempty"`
}

func (i neighbourInstance) cpuTarget(database string, work neighbourMinutes) neighbourMinutes {
	if len(i.CPUPerWork) > 0 {
		of, ok := i.CPUPerWork[database]
		if !ok {
			of = i.CPUPerWork[neighbourEveryOther]
		}
		return work.scaled(of)
	}
	var out neighbourMinutes
	for m := range out {
		if i.StatementSPerS[m] > 0 {
			out[m] = work[m] / i.StatementSPerS[m] * i.CPUSecondsPerSecond[m]
		}
	}
	return out
}

type neighbourGroup struct {
	Name              string               `json:"name"`
	Databases         []string             `json:"databases"`
	CPUTarget         neighbourMinutes     `json:"cpu_target_s_per_s"`
	OwnWorkTarget     neighbourMinutes     `json:"own_work_target_s_per_s"`
	DiskTarget        neighbourMinutes     `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes     `json:"buffer_cache_target_per_s"`
	Busiest           neighbourBusiestHour `json:"busiest"`
}

func (g neighbourGroup) cpuHour() float64 { return g.CPUTarget.sum() / 60 }

func (g neighbourGroup) blocksHour() float64 {
	return (g.DiskTarget.sum() + g.BufferCacheTarget.sum()) / 60
}

type neighbourBusiestHour struct {
	Hour           time.Time `json:"hour"`
	TargetCPUSPerS float64   `json:"target_cpu_s_per_s"`
}

type neighbourSourceShare struct {
	Source    string   `json:"source"`
	WorkShare float64  `json:"work_share"`
	Databases []string `json:"databases"`
}

type neighbourSizesSource struct {
	Older *neighbourSnapshotRef `json:"older,omitempty"`
	Newer *neighbourSnapshotRef `json:"newer,omitempty"`
	Rule  string                `json:"rule"`
}

type neighbourSnapshotRef struct {
	StartedAt time.Time `json:"started_at"`
	SHA256    string    `json:"sha256"`
}

type neighbourDatabase struct {
	Name            string                  `json:"name"`
	Group           string                  `json:"group"`
	Schema          string                  `json:"schema"`
	Source          string                  `json:"source"`
	SourceWhy       string                  `json:"source_why"`
	Load            bool                    `json:"load"`
	ReplayedSeries  bool                    `json:"replayed_series"`
	OwnMixWorkShare float64                 `json:"own_mix_work_share"`
	Target          neighbourDatabaseTarget `json:"target"`
	IdleSeries      *neighbourIdleSeries    `json:"idle_series,omitempty"`
	Mix             *neighbourMixScale      `json:"mix,omitempty"`
	Statements      []neighbourStatement    `json:"statements,omitempty"`
	Fitted          *neighbourFitted        `json:"fitted,omitempty"`
	Writes          *neighbourWrites        `json:"writes,omitempty"`
	SizeSource      string                  `json:"size_source"`
	Relations       []neighbourRelation     `json:"relations"`
	StatBlocks      *neighbourStatBlocks    `json:"stat_blocks,omitempty"`
	Held            string                  `json:"held,omitempty"`
	Distribution    neighbourDistribution   `json:"distribution"`
	Gaps            []string                `json:"gaps,omitempty"`
}

// neighbourStatBlocks is what a call of a database touches on average in production by its
// pg_stat_statements, which counts every statement, those whose text no record holds too.
type neighbourStatBlocks struct {
	MeanBlocks float64   `json:"mean_blocks"`
	ReadAt     time.Time `json:"read_at"`
	Source     string    `json:"source"`
}

type neighbourIdleSeries struct {
	Transactions neighbourMinutes `json:"transactions"`
	Statements   neighbourMinutes `json:"statements"`
	Disk         neighbourMinutes `json:"disk_blocks"`
	BufferCache  neighbourMinutes `json:"buffer_cache_blocks"`
}

type neighbourMixScale struct {
	WorkUs        neighbourMinutes `json:"work_us"`
	MixWorkUs     neighbourMinutes `json:"mix_work_us"`
	BaseWorkUs    neighbourMinutes `json:"base_work_us"`
	Factor        neighbourMinutes `json:"factor"`
	SparseMinutes []int            `json:"sparse_minutes,omitempty"`
}

// neighbourDatabaseTarget holds what production did in each minute, at the multiple. Utility is the part
// of Calls that are no query, nearly all of them the start or the end of a transaction.
type neighbourDatabaseTarget struct {
	Calls        neighbourMinutes `json:"calls"`
	Utility      neighbourMinutes `json:"utility_calls"`
	ExecMs       neighbourMinutes `json:"exec_ms"`
	IOMs         neighbourMinutes `json:"io_ms"`
	LockMs       neighbourMinutes `json:"lock_ms"`
	Disk         neighbourMinutes `json:"disk_blocks"`
	BufferCache  neighbourMinutes `json:"buffer_cache_blocks"`
	Transactions neighbourMinutes `json:"transactions"`
}

func (t neighbourDatabaseTarget) workMs() neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = max(0, t.ExecMs[m]-t.IOMs[m]-t.LockMs[m])
	}
	return out
}

type neighbourStatement struct {
	Hash   string           `json:"hash"`
	Text   string           `json:"text"`
	Origin string           `json:"origin"`
	Calls  neighbourMinutes `json:"calls"`
	// ProductionCalls is what production itself makes of Calls: the series' calls at the multiple, before
	// the mix's factor and the trials' setting. Production's records name no call of a borrowed
	// mix, so there it is the calls that bring the lender's mix to the borrower's work.
	ProductionCalls *neighbourMinutes `json:"production_calls,omitempty"`
	// Serialize has the calls above ProductionCalls run on the server without sending their rows. It is for
	// a read whose rows, sent as often as Calls, are more than the server's network carries. Every other
	// call is sent as production sends it, since Postgres plans a read inside an explain at each call.
	Serialize  bool             `json:"serialize,omitempty"`
	BaseCalls  neighbourMinutes `json:"base_calls"`
	MeanExecMs float64          `json:"mean_exec_ms"`
	MeanBlocks float64          `json:"mean_blocks"`
	MeanRows   float64          `json:"mean_rows,omitempty"`
	Share      float64          `json:"share"`
	// ListValues is the length of the statement's list in the newest trial that ran it, which the hour's
	// calls keep.
	ListValues     int               `json:"list_values,omitempty"`
	MeasuredCalls  *neighbourMinutes `json:"measured_calls,omitempty"`
	MeasuredExecMs *neighbourMinutes `json:"measured_exec_ms,omitempty"`
}

type neighbourFitted struct {
	Selects       neighbourMinutes   `json:"selects"`
	TuplesPerRead float64            `json:"tuples_per_read"`
	Unfitted      map[string]float64 `json:"unfitted,omitempty"`
}

type neighbourWrites struct {
	FirstRead  time.Time          `json:"first_read,omitzero"`
	SecondRead time.Time          `json:"second_read,omitzero"`
	Operations []neighbourWriteOp `json:"operations"`
}

type neighbourWriteOp struct {
	Operation           string                `json:"operation"`
	Statements          neighbourMinutes      `json:"statements"`
	Tuples              neighbourMinutes      `json:"tuples"`
	SyntheticStatements neighbourMinutes      `json:"synthetic_statements"`
	Tables              []neighbourTableShare `json:"tables,omitempty"`
}

type neighbourTableShare struct {
	Table               string           `json:"table"`
	Tuples              int64            `json:"tuples"`
	Share               float64          `json:"share"`
	SyntheticStatements neighbourMinutes `json:"synthetic_statements"`
	// Upserts are the calls of a table of neighbourUpserted, each of one row. Such a table has no Share,
	// which divides the operation's other statements and tuples.
	Upserts *neighbourMinutes `json:"upserts,omitempty"`
}

type neighbourRelation struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Bytes int64  `json:"bytes"`
	Rows  int64  `json:"rows,omitempty"`
	// Churn is the updates and deletes the table took for each of its rows.
	Churn float64 `json:"churn,omitempty"`
}

type neighbourDistribution struct {
	DistinctRatio float64 `json:"distinct_ratio"`
	DrawSkew      float64 `json:"draw_skew"`
}

var neighbourDefaultDistribution = neighbourDistribution{DistinctRatio: 0.01, DrawSkew: 0}

type neighbourExcluded struct {
	Name          string  `json:"name"`
	Reason        string  `json:"reason"`
	InstanceShare float64 `json:"instance_share"`
}

// neighbourProfileBytes reads the profile's JSON, gzipped or plain, and its sha256, which is the same
// for both, so a profile the campaign gzips for its Jobs stays the profile its calibration ran.
func neighbourProfileBytes(path string) ([]byte, string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	if bytes.HasPrefix(b, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, "", err
		}
		if b, err = io.ReadAll(zr); err != nil {
			return nil, "", err
		}
	}
	sum := sha256.Sum256(b)
	return b, hex.EncodeToString(sum[:]), nil
}

func readNeighbourProfile(path string) (neighbourProfile, string, error) {
	var p neighbourProfile
	if path == "" {
		return p, "", fmt.Errorf("-profile is required: the profile loadgen neighbour-profile wrote")
	}
	b, sum, err := neighbourProfileBytes(path)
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
	return p, sum, nil
}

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
