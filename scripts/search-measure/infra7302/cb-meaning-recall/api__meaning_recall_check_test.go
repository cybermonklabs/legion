//go:build measure

package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The 4 h safety guard bounds the isolated diagnostic only; counted queries and required exact
// cases must remain on production allowances and deadlines.
const mrSafetyGuard = 4 * time.Hour

const mrDiagnosticWorkMemCapKB = 262144

// File order defines the version digest across the check files; staged Go files must match these bytes.
var mrFiles = []string{
	"meaning-recall-check.md",
	"meaning-recall-check.sh",
	"api__meaning_recall_check_test.go",
	"meaning_recall_contract_test.go.txt",
}

var mrStaged = map[string]string{
	"api__meaning_recall_check_test.go":   "meaning_recall_check_test.go",
	"meaning_recall_contract_test.go.txt": "meaning_recall_contract_test.go",
}

type mrConfig struct {
	DSN, Host, Production string
	Head, Main, Multiple  string
	Neighbour, Instance   string
	Output, Files         string
	BinarySHA             string
	Frozen                time.Time
	Sessions, Workers     int
	Share                 float64
	Guard                 time.Duration
}

func mrTime(value string) (time.Time, bool) {
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999-07",
		"2006-01-02 15:04:05.999999999-0700",
	} {
		if at, err := time.Parse(layout, value); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

func mrValidInet(v string) bool {
	addr, err := netip.ParseAddr(v)
	return err == nil && addr.Zone() == ""
}

func mrInputs(lookup func(string) (string, bool)) (mrConfig, string) {
	c := mrConfig{Sessions: 16, Workers: 8, Share: 0.05, Guard: mrSafetyGuard}
	sha := regexp.MustCompile(`^[0-9a-f]{40}$`)
	digits := regexp.MustCompile(`^[0-9]+$`)
	req := func(name string) (string, bool) {
		v, ok := lookup(name)
		return v, ok && v != ""
	}
	for _, entry := range []struct {
		name   string
		target *string
		valid  func(string) bool
	}{
		{"COPY_DSN", &c.DSN, func(v string) bool { _, err := pgx.ParseConfig(v); return err == nil }},
		{"COPY_HOST", &c.Host, mrValidInet},
		{"PROD_ADDRESS", &c.Production, mrValidInet},
		{"HEAD_SHA", &c.Head, sha.MatchString},
		{"MAIN_SHA", &c.Main, sha.MatchString},
		{"COPY_MULTIPLE", &c.Multiple, func(v string) bool {
			n, err := strconv.ParseFloat(v, 64)
			return err == nil && n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n)
		}},
		{"NEIGHBOUR_PREFIX", &c.Neighbour, func(v string) bool { return v != "" }},
		{"INSTANCE_PREFIX", &c.Instance, func(v string) bool { return v != "" }},
	} {
		full := "CB_RECALL_" + entry.name
		value, ok := req(full)
		if !ok || !entry.valid(value) {
			return c, full
		}
		*entry.target = value
	}
	frozenRaw, ok := req("CB_RECALL_FROZEN_AT")
	if !ok {
		return c, "CB_RECALL_FROZEN_AT"
	}
	if c.Frozen, ok = mrTime(frozenRaw); !ok {
		return c, "CB_RECALL_FROZEN_AT"
	}
	// Explicit inputs must match the compiled production constants so a run cannot silently test another head.
	for _, kind := range store.MeaningGraphKinds {
		for _, part := range []struct {
			name  string
			value int64
		}{
			{"L", int64(kind.L)},
			{"D", int64(kind.D)},
			{"ONE", int64(kind.OneProjectDepth)},
			{"X", int64(kind.ExactBound)},
		} {
			full := "CB_RECALL_" + strings.ToUpper(kind.Key) + "_" + part.name
			raw, present := req(full)
			n, err := strconv.ParseInt(raw, 10, 64)
			if !present || !digits.MatchString(raw) || err != nil || n != part.value {
				return c, full
			}
		}
	}
	for _, key := range []string{"document", "comment"} {
		kind, _ := store.MeaningGraphKindOf(key)
		for _, part := range []struct {
			name  string
			value int64
		}{
			{"T", kind.FilteredExactWindows},
			{"CAP", int64(kind.FilteredScanTuples)},
			{"R", kind.FilteredPassRows},
		} {
			full := "CB_RECALL_" + strings.ToUpper(key) + "_" + part.name
			raw, present := req(full)
			n, err := strconv.ParseInt(raw, 10, 64)
			if !present || !digits.MatchString(raw) || err != nil || n != part.value {
				return c, full
			}
		}
	}
	for _, option := range []struct {
		name      string
		target    *int
		low, high int
	}{{"SESSIONS", &c.Sessions, 1, 16}, {"WORKERS", &c.Workers, 0, 8}} {
		full := "CB_RECALL_" + option.name
		if raw, set := lookup(full); set {
			n, err := strconv.Atoi(raw)
			if !digits.MatchString(raw) || err != nil || n < option.low || n > option.high {
				return c, full
			}
			*option.target = n
		}
	}
	if raw, set := lookup("CB_RECALL_FILTER_SHARE"); set {
		n, err := strconv.ParseFloat(raw, 64)
		if raw == "" || err != nil || !(n > 0 && n < 1) {
			return c, "CB_RECALL_FILTER_SHARE"
		}
		c.Share = n
	}
	if raw, set := lookup("CB_RECALL_RAISE_GUARD"); set {
		n, err := strconv.ParseFloat(raw, 64)
		if raw == "" || err != nil || !(n > 0 && n <= mrSafetyGuard.Seconds()) {
			return c, "CB_RECALL_RAISE_GUARD"
		}
		c.Guard = time.Duration(n * float64(time.Second))
	}
	for _, entry := range []struct {
		name   string
		target *string
	}{{"OUT", &c.Output}, {"FILES", &c.Files}} {
		full := "CB_RECALL_" + entry.name
		value, present := req(full)
		if !present || !filepath.IsAbs(value) {
			return c, full
		}
		*entry.target = value
	}
	if raw, set := lookup("CB_RECALL_BINARY_SHA256"); set {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(raw) {
			return c, "CB_RECALL_BINARY_SHA256"
		}
		c.BinarySHA = raw
	}
	return c, ""
}

func mrVersion(dir string) (string, map[string]string, error) {
	hash := sha256.New()
	files := map[string]string{}
	for _, name := range mrFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", nil, err
		}
		if staged, ok := mrStaged[name]; ok {
			placed, err := os.ReadFile(staged)
			if err != nil || string(placed) != string(data) {
				return "", nil, errors.New("staged file differs from versioned bytes")
			}
		}
		sum := sha256.Sum256(data)
		files[name] = hex.EncodeToString(sum[:])
		_, _ = hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil)), files, nil
}

type mrRow struct {
	Project  string  `json:"project"`
	ID       string  `json:"id"`
	Distance float64 `json:"distance"`
}

func mrOrder(a, b mrRow) int {
	return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.Project, b.Project), cmp.Compare(a.ID, b.ID))
}

func mrKeep(rows []mrRow, row mrRow, limit int) []mrRow {
	at, _ := slices.BinarySearchFunc(rows, row, mrOrder)
	if at >= limit {
		return rows
	}
	rows = slices.Insert(rows, at, row)
	return rows[:min(len(rows), limit)]
}

func mrHalf(l, d int) (int, int) { return min(l, max(10, l/2)), min(d, max(10, d/2)) }

func mrFloor(values []float64) (float64, float64, bool) {
	if len(values) == 0 {
		return 0, 0, false
	}
	mean, low := 0.0, 1.0
	for _, value := range values {
		mean += value
		low = min(low, value)
	}
	mean /= float64(len(values))
	return mean, low, mean >= 0.99 && low >= 0.94
}

type mrSliceResult struct {
	Project         string       `json:"project"`
	Copies          int64        `json:"copies"`
	Pass            string       `json:"pass,omitempty"`
	Count           int64        `json:"count"`
	T               int64        `json:"t"`
	Path            string       `json:"path"`
	Completed       bool         `json:"completed"`
	Ready           bool         `json:"ready"`
	Admitted        bool         `json:"admitted"`
	Marked          bool         `json:"marked"`
	Short           bool         `json:"short,omitempty"`
	ShortReplaced   bool         `json:"short_replaced,omitempty"`
	AllowanceNS     int64        `json:"allowance_ns,omitempty"`
	ElapsedNS       int64        `json:"elapsed_ns,omitempty"`
	PassAllowanceNS int64        `json:"pass_allowance_ns,omitempty"`
	PreparationNS   int64        `json:"preparation_ns,omitempty"`
	Walk            []meaningRow `json:"walk,omitempty"`
	Passing         []string     `json:"passing,omitempty"`
	Omitted         []string     `json:"omitted,omitempty"`
}

func mrRequiredExact(results []mrSliceResult) bool {
	large := false
	for _, slice := range results {
		if slice.Copies <= 10000 {
			continue
		}
		large = true
		if !slice.Ready || !slice.Admitted || slice.Pass != searchOutcomeOK || slice.Path != "read_codes" ||
			!slice.Completed || slice.Count < 0 || slice.Count > slice.T ||
			slice.AllowanceNS <= 0 || slice.ElapsedNS > slice.AllowanceNS ||
			slice.PassAllowanceNS <= 0 || slice.PreparationNS > slice.PassAllowanceNS {
			return false
		}
	}
	return large
}

type mrBounds struct {
	Search, Allowance time.Duration
	R                 int64
	Scan              int64
	MemoryMultiplier  int64
	WorkMemKB         int64
	ActualCopies      int64
}

func mrRaisedBounds(remaining time.Duration, actualCopies, live int64, items int) mrBounds {
	// PostgreSQL accepts at most MaxInt32 milliseconds, including derived statement timeouts.
	wide := min(remaining*time.Duration(4*(items+2)), time.Duration(math.MaxInt32-1000)*time.Millisecond)
	return mrBounds{
		Search:           wide + meaningShareReserve,
		Allowance:        wide,
		R:                max(live+1, meaningFilteredBudgets["comment"].passRows+1),
		Scan:             max(actualCopies, 20000),
		MemoryMultiplier: min(max(actualCopies, 1), 1000),
		WorkMemKB:        mrDiagnosticWorkMemCapKB,
		ActualCopies:     actualCopies,
	}
}

func mrApplyDiagnostic(s *server, bounds mrBounds, settings mrServerSettings) func() {
	// Filtered-arm membership uses pointer identity, so copying the arm would bypass its pass.
	doc, comment := meaningVectorDocumentArm.graph.FilteredScanTuples, meaningVectorCommentArm.graph.FilteredScanTuples
	tuning, walkSettings := s.meaningFilteredTuning, s.meaningWalkSettings
	meaningVectorDocumentArm.graph.FilteredScanTuples = int(min(bounds.Scan, math.MaxInt32))
	meaningVectorCommentArm.graph.FilteredScanTuples = int(min(bounds.Scan, math.MaxInt32))
	s.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		budget.allowance, budget.passRows = bounds.Allowance, bounds.R
		return budget
	}
	s.meaningWalkSettings = []meaningSetting{
		{name: "hnsw.scan_mem_multiplier", value: strconv.FormatInt(bounds.MemoryMultiplier, 10), restore: settings.ScanMemMultiplier},
		{name: "work_mem", value: strconv.FormatInt(bounds.WorkMemKB, 10) + "kB", restore: settings.WorkMemRaw},
	}
	return func() {
		meaningVectorDocumentArm.graph.FilteredScanTuples = doc
		meaningVectorCommentArm.graph.FilteredScanTuples = comment
		s.meaningFilteredTuning, s.meaningWalkSettings = tuning, walkSettings
	}
}

type mrDiagnosticSlice struct {
	Project     string       `json:"project"`
	Rank        int          `json:"rank"`
	Copies      int64        `json:"copies"`
	Pass        string       `json:"pass"`
	Path        string       `json:"path"`
	WalkRows    int          `json:"walk_rows"`
	PassingRows int          `json:"passing_rows"`
	OmittedRows int          `json:"omitted_rows"`
	MarkStayed  bool         `json:"mark_stayed"`
	Walk        []meaningRow `json:"walk,omitempty"`
	Passing     []string     `json:"passing,omitempty"`
	Omitted     []string     `json:"omitted,omitempty"`
}

type mrDiagnostic struct {
	Complete    bool                `json:"complete"`
	BoundStop   bool                `json:"bound_stop"`
	TimedOut    bool                `json:"timed_out"`
	GuardStop   bool                `json:"guard_stop"`
	Marked      bool                `json:"marked"`
	Missing     int                 `json:"missing"`
	StopReasons []string            `json:"stop_reasons,omitempty"`
	Slices      []mrDiagnosticSlice `json:"slices,omitempty"`
}

func (d mrDiagnostic) passes() bool {
	return d.Complete && !d.BoundStop && !d.TimedOut && !d.GuardStop && !d.Marked && d.Missing == 0 && len(d.StopReasons) == 0
}

func mrDiagnosticShort(rows, depth int) string {
	if rows < depth {
		return "short_walk_bound_not_observable"
	}
	return ""
}

type mrQuery struct {
	ID, Project, Model, Vector string
	Values                     []float32
	Pick                       int
}

type mrCase struct {
	Name, Filter, Value, Project string
	Required                     bool
	Sample, Passing              int64
	Tested                       int
}

type mrRun struct {
	Rows                          []mrRow         `json:"rows,omitempty"`
	Slices                        []mrSliceResult `json:"slices,omitempty"`
	Causes                        []string        `json:"causes,omitempty"`
	Seconds                       float64         `json:"seconds"`
	Error                         string          `json:"error,omitempty"`
	PlansOK                       bool            `json:"plans_ok"`
	Found                         bool            `json:"found"`
	WalkedProjects, ExactProjects []string        `json:"-"`
	Within                        int             `json:"within"`
	ShortWalks                    int             `json:"short_walks"`
	ShortReplaced                 int             `json:"short_replaced"`
	CodeReads                     int             `json:"code_reads"`
}

func (r mrRun) marked() bool { return slices.Contains(r.Causes, searchCauseFilterBudget) }

type mrForm struct {
	Arm                                *meaningVectorArmKind
	Case                               mrCase
	Form                               string
	Queries                            []mrQuery
	Runs, Exact                        []mrRun
	ControlRuns                        []mrRun
	Control                            string
	ControlL, ControlD                 int
	ControlSeconds                     float64
	Mean, Low, ControlMean, ControlLow float64
	Judged                             int
	Verdict, Reason, TClass            string
	Diagnostic                         *mrDiagnostic
	DiagnosticQuery                    int
	DiagnosticSeconds                  float64
}

type mrServerSettings struct {
	MaxScanTuples     string
	ScanMemMultiplier string
	WorkMemKB         string
	WorkMemRaw        string
	MaxParallel       string
	MaxWorkerProcs    string
	MaxConnections    string
}

type mrMeasure struct {
	config       mrConfig
	version      string
	pool         *pgxpool.Pool
	served       *server
	holder       *pgx.Conn
	snapshot     string
	file         *os.File
	encoder      *json.Encoder
	mu           sync.Mutex
	times        *mrBatchTimes
	settings     mrServerSettings
	queries      map[string][]mrQuery
	cases        map[string][]mrCase
	slices       map[string][]meaningSlice
	defaultRows  map[string]int64
	cutAfter     map[string]int64
	graphOK      map[string]map[string]bool
	partition    map[string]string
	rank         map[string]map[string]int
	unknownValue map[string]bool
	liveRows     map[string]int64
	planned      map[string]bool
	forms        []*mrForm
	deadline     time.Time
}

func (m *mrMeasure) retain(kind string, value any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.encoder.Encode(struct {
		Kind  string `json:"kind"`
		Value any    `json:"value"`
	}{kind, value})
}

func mrError(err error) string {
	if err == nil {
		return ""
	}
	if pg := store.ReadSQLState(err).PgError(); pg != nil {
		return pg.Code
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "deadline"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	return "read_failed"
}

func mrGuard(ctx context.Context, conn *pgx.Conn, c mrConfig) error {
	var marked bool
	if err := conn.QueryRow(ctx, "select to_regclass('copy_scratch.marker') is not null").Scan(&marked); err != nil {
		return err
	}
	if !marked {
		return errors.New("refusing: not the marked copy")
	}
	var allowed bool
	err := conn.QueryRow(ctx, `select inet_server_addr() = $1::inet and inet_server_addr() <> $2::inet
		and current_database() = 'dispatch' and $3::text <> '' and $4::text <> ''
		and not exists (select 1 from pg_database d
		where d.datname not in ('dispatch','dispatch_rank','postgres','template0','template1','cloudsqladmin')
		and not (left(d.datname,length($3)) = $3 and exists
		(select 1 from copy_scratch.marker m where left(m.instance,length($4)) = $4)))`,
		c.Host, c.Production, c.Neighbour, c.Instance).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return errors.New("refusing: not the marked copy, or an empty prefix")
	}
	return nil
}

func mrConnect(ctx context.Context, c mrConfig) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(c.DSN)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := mrGuard(ctx, conn, c); err != nil {
		_ = conn.Close(ctx)
		return nil, err
	}
	return conn, nil
}

func (m *mrMeasure) snapshotConn(ctx context.Context) (*pgx.Conn, error) {
	conn, err := mrConnect(ctx, m.config)
	if err != nil {
		return nil, err
	}
	for _, statement := range []string{
		"begin isolation level repeatable read",
		"set transaction snapshot " + store.QuoteLiteral(m.snapshot),
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			_ = conn.Close(ctx)
			return nil, err
		}
	}
	return conn, nil
}

type mrBatchKey struct{ Marker, Project string }
type mrBatchTime struct {
	Elapsed  time.Duration
	Error    string
	Finished time.Time
}
type mrBatchTimes struct {
	mu     sync.Mutex
	values map[mrBatchKey][]mrBatchTime
}
type mrBatchStart struct{}

func (t *mrBatchTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, mrBatchStart{}, time.Now())
}

func (t *mrBatchTimes) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if !strings.HasPrefix(data.SQL, "/* meaning ") {
		return
	}
	project := ""
	if len(data.Args) > searchMeaningSeenParam+3 {
		project, _ = data.Args[searchMeaningSeenParam+3].(string)
	}
	started, _ := ctx.Value(mrBatchStart{}).(time.Time)
	entry := mrBatchTime{Elapsed: time.Since(started), Error: mrError(data.Err), Finished: time.Now()}
	key := mrBatchKey{Marker: strings.SplitN(data.SQL, " */", 2)[0], Project: project}
	t.mu.Lock()
	t.values[key] = append(t.values[key], entry)
	t.mu.Unlock()
}

func (t *mrBatchTimes) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (t *mrBatchTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (t *mrBatchTimes) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *mrBatchTimes) reset() {
	t.mu.Lock()
	t.values = map[mrBatchKey][]mrBatchTime{}
	t.mu.Unlock()
}

func (t *mrBatchTimes) read(kind, graph, project string) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries := t.values[mrBatchKey{Marker: "/* meaning " + kind + " " + graph, Project: project}]
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Error == "" {
			return entries[i].Elapsed, true
		}
	}
	return 0, false
}

func (t *mrBatchTimes) finished(kind, graph, project string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	entries := t.values[mrBatchKey{Marker: "/* meaning " + kind + " " + graph, Project: project}]
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Error == "" {
			return entries[i].Finished
		}
	}
	return time.Time{}
}

func (m *mrMeasure) open(ctx context.Context) error {
	conn, err := mrConnect(ctx, m.config)
	if err != nil {
		return err
	}
	m.holder = conn
	if _, err := conn.Exec(ctx, "begin isolation level repeatable read"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "set local statement_timeout = 0"); err != nil {
		return err
	}
	if err := conn.QueryRow(ctx, meaningArmsExportSQL).Scan(&m.snapshot); err != nil {
		return err
	}
	config, err := pgxpool.ParseConfig(m.config.DSN)
	if err != nil {
		return err
	}
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error { return mrGuard(ctx, conn, m.config) }
	config.MinConns, config.MaxConns = meaningQueueHelpers+1, meaningQueueHelpers+1
	m.times = &mrBatchTimes{values: map[mrBatchKey][]mrBatchTime{}}
	config.ConnConfig.Tracer = m.times
	if m.pool, err = pgxpool.NewWithConfig(ctx, config); err != nil {
		return err
	}
	// Pre-open all queue connections so helpers do not miss their 5 ms acquire window on cold TCP setup.
	var warm []*pgxpool.Conn
	for range meaningQueueHelpers + 1 {
		c, err := m.pool.Acquire(ctx)
		if err != nil {
			for _, held := range warm {
				held.Release()
			}
			return err
		}
		warm = append(warm, c)
	}
	for _, c := range warm {
		c.Release()
	}
	m.served = &server{deps: Deps{Store: &store.Store{Pool: store.NewPool(m.pool)}}, lifetime: context.Background()}
	return m.retain("snapshot", map[string]any{
		"exported":                   m.snapshot,
		"head":                       m.config.Head,
		"main":                       m.config.Main,
		"logical_search_concurrency": 1,
		"every_helpers":              meaningQueueHelpers,
		"one_helpers":                meaningQueueOneProjectHelpers,
	})
}

func (m *mrMeasure) close() {
	if m.pool != nil {
		m.pool.Close()
	}
	if m.holder != nil {
		_ = m.holder.Close(context.Background())
	}
	if m.file != nil {
		_ = m.file.Close()
	}
}

func mrParameters(arm *meaningVectorArmKind, c mrCase, project string) searchParameters {
	p := searchParameters{
		text:    "meaning recall",
		limit:   100,
		project: project,
		kinds:   searchNoKind &^ (1 << arm.search),
		viewer:  model.Viewer{All: true},
	}
	switch c.Filter {
	case "status":
		p.status = c.Value
	case "author":
		p.author = c.Value
	case "written":
		at, _ := mrTime(c.Value)
		p.since = &at
	}
	return p
}

func mrScopeProject(c mrCase, query mrQuery, form string) string {
	if form == "one" {
		return cmp.Or(c.Project, query.Project)
	}
	return ""
}

func mrSelf(query mrQuery) string {
	return " and (v.project_key, v.id) <> (" + store.QuoteLiteral(query.Project) + ", " + store.QuoteLiteral(query.ID) + ")"
}

// The route's candidate statement answers owner-grouped rows; recall is defined over windows, so the
// answer is swapped for meaning_keyed's windows, and the query's own window stays out of every read.
func mrRewrite(arm *meaningVectorArmKind, query mrQuery) func(string) string {
	return func(sql string) string {
		predicate := "v.kind = '" + arm.kind + "'"
		sql = strings.ReplaceAll(sql, predicate, predicate+mrSelf(query))
		if strings.HasPrefix(sql, "/* meaning exact ") || strings.HasPrefix(sql, "/* meaning short ") {
			sql = strings.ReplaceAll(sql, "order by v.distance", "order by v.distance, v.id")
		}
		if !strings.HasPrefix(sql, "/* meaning candidates ") {
			return sql
		}
		answer := "select true, coalesce((select jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + ") from " + arm.name + " a(" + meaningArmColumnNames + ")), '[]')::text"
		if !strings.HasSuffix(sql, answer) {
			panic("production candidate answer changed")
		}
		return strings.TrimSuffix(sql, answer) + `select true, coalesce((select jsonb_agg(to_jsonb(x) order by x.distance, x.project, x.id)
		from (select project_key as project, id, distance from meaning_keyed order by distance, project_key, id limit 100) x), '[]')::text`
	}
}

func (m *mrMeasure) search(ctx context.Context, arm *meaningVectorArmKind, c mrCase, query mrQuery, form string, l, d int, raised *mrBounds) (mrRun, error) {
	started := time.Now()
	result := mrRun{PlansOK: true}
	project := mrScopeProject(c, query, form)
	parameters := mrParameters(arm, c, project)
	s := m.served
	s.meaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		if kind.Key == arm.graph.Key {
			kind.L, kind.D, kind.OneProjectDepth = l, d, l
		}
		return kind
	}
	s.meaningItemRewrite = mrRewrite(arm, query)
	defer func() { s.meaningGraphTuning, s.meaningItemRewrite = nil, nil }()
	bound := s.statementBound()
	if raised != nil {
		bound = raised.Search
		restore := mrApplyDiagnostic(s, *raised, m.settings)
		defer restore()
	}
	slots := s.meaningSearchSlots()
	if !slots.tryFilteredPlace() {
		return result, errors.New("extended-budget place was not free before a logical search")
	}
	slots.releaseFilteredPlace()
	if !slots.tryInteractive() {
		return result, errors.New("shared meaning slot was not free before a logical search")
	}
	defer slots.shared.Release(1)
	searchCtx, cancel := context.WithTimeout(poolguard.WithTransactionTracking(ctx), bound)
	defer cancel()
	deadline := time.Now().Add(bound)
	marks := s.meaningHelperMarks(searchCtx, parameters)
	tx, err := s.deps.Store.Pool.BeginTx(searchCtx, presentSearchTx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(searchCtx)) }()
	if _, err := tx.Exec(searchCtx, "set transaction snapshot "+store.QuoteLiteral(m.snapshot)); err != nil {
		return result, err
	}
	for _, setting := range searchScanSettings(s.meaningArmsScan(), time.Until(deadline)) {
		if _, err := tx.Exec(searchCtx, setting); err != nil {
			return result, err
		}
	}
	// Preserve no-project exact queue work so waiting item counts and derived shares match production;
	// meaning_keyed still keeps only partition windows for recall.
	q := s.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, meaningVectorReadProjects(parameters), meaningVectorReadsNoProject(parameters), deadline, query.Model, nil)
	var eventMu sync.Mutex
	allowances := map[string]time.Duration{}
	starts := map[string]time.Time{}
	s.meaningFilteredSeen = func(event meaningFilteredEvent) {
		if !event.started {
			return
		}
		eventMu.Lock()
		if prior, held := allowances[event.project]; !held || event.allowance < prior {
			allowances[event.project] = event.allowance
		}
		if _, held := starts[event.project]; !held {
			starts[event.project] = time.Now()
		}
		eventMu.Unlock()
	}
	defer func() { s.meaningFilteredSeen = nil }()
	m.times.reset()
	q.startHelpers(marks, m.snapshot, &queryEmbedding{vector: query.Values})
	failure := q.join(searchCtx, tx, query.Values)
	q.stop()
	result.Causes = q.degraded()
	reach := q.reach()
	result.WalkedProjects, result.ExactProjects = reach.walked[arm.search], reach.exact[arm.search]
	rows := q.rows[arm]
	if rows != nil && rows.answer != "" {
		if err := json.Unmarshal([]byte(rows.answer), &result.Rows); err != nil {
			return result, err
		}
	}
	filteredLogged := map[string]bool{}
	for _, pass := range q.filteredPasses {
		for _, proj := range pass.projects() {
			filteredLogged[proj] = true
			slice := pass.slices[proj]
			logged := mrSliceResult{
				Project:       proj,
				Copies:        slice.reach.Copies,
				Count:         slice.count,
				T:             pass.budget.exactWindows,
				Pass:          pass.outcome.String(),
				PreparationNS: int64(pass.preparation),
				Path:          "walked_capped",
				Ready:         pass.outcome == meaningFilteredComplete,
				Admitted:      len(q.filteredPasses) > 0,
			}
			kind := "walk"
			if slice.path == meaningFilteredCode {
				logged.Path, kind = "read_codes", "code"
			}
			if rows != nil {
				logged.Walk, logged.Completed = rows.walks[proj]
			}
			elapsed, completed := m.times.read(kind, arm.graph.Key, proj)
			logged.Completed = logged.Completed && completed
			eventMu.Lock()
			logged.AllowanceNS, logged.PassAllowanceNS = int64(allowances[proj]), int64(allowances[""])
			if !starts[proj].IsZero() && !slice.deadline.IsZero() {
				logged.AllowanceNS = int64(slice.deadline.Sub(starts[proj]))
			}
			if !pass.started.IsZero() && !pass.deadline.IsZero() {
				logged.PassAllowanceNS = int64(pass.deadline.Sub(pass.started))
			}
			if finished := m.times.finished(kind, arm.graph.Key, proj); !finished.IsZero() && !starts[proj].IsZero() {
				logged.ElapsedNS = int64(finished.Sub(starts[proj]))
			} else {
				logged.ElapsedNS = int64(elapsed)
			}
			eventMu.Unlock()
			for id := range slice.counted {
				logged.Passing = append(logged.Passing, id)
			}
			slices.Sort(logged.Passing)
			switch {
			case !logged.Completed:
				logged.Path, logged.Marked = "omitted", true
			case slice.path == meaningFilteredCode:
				result.CodeReads++
			default:
				if len(logged.Walk) < l {
					logged.Short = true
					result.ShortWalks++
				}
				logged.Marked = q.markFiltered(&meaningItem{arm: arm, filtered: slice}, logged.Walk)
				if logged.Marked {
					logged.Path = "walked_capped_filter_budget"
				} else if logged.Short {
					logged.Path = "walked_capped_short_whole"
				}
			}
			result.Slices = append(result.Slices, logged)
		}
	}
	if c.Filter != "" && meaningFilteredArm(arm) && len(q.filteredPasses) == 0 {
		for _, slice := range m.slices[arm.graph.Key] {
			if slice.reach.State != store.MeaningReachExact && (project == "" || project == slice.project) {
				filteredLogged[slice.project] = true
				result.Slices = append(result.Slices, mrSliceResult{
					Project: slice.project,
					Copies:  slice.reach.Copies,
					Pass:    "admission_refused",
					Path:    "omitted",
					Marked:  true,
				})
			}
		}
	}
	exactSet := map[string]bool{}
	if rows != nil {
		for _, p := range rows.exactProjects {
			exactSet[p] = true
		}
	}
	for _, slice := range m.slices[arm.graph.Key] {
		if project != "" && slice.project != project {
			continue
		}
		if filteredLogged[slice.project] {
			continue
		}
		logged := mrSliceResult{Project: slice.project, Copies: slice.reach.Copies, T: arm.graph.FilteredExactWindows}
		switch {
		case slice.reach.State == store.MeaningReachExact:
			logged.Path, logged.Completed = "read_exactly_bound", exactSet[slice.project]
			elapsed, _ := m.times.read("exact", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(elapsed)
		case exactSet[slice.project] && slice.reach.State == store.MeaningReachMissing:
			logged.Path, logged.Completed = "read_exactly_missing", true
			elapsed, _ := m.times.read("exact", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(elapsed)
		case exactSet[slice.project]:
			logged.Path, logged.Completed, logged.Short, logged.ShortReplaced = "read_exactly_short", true, true, true
			result.ShortWalks++
			result.ShortReplaced++
			elapsed, _ := m.times.read("short", arm.graph.Key, slice.project)
			logged.ElapsedNS = int64(elapsed)
		case slice.reach.State == store.MeaningReachMissing:
			logged.Path = "no_graph"
		case slice.reach.State == store.MeaningReachCold:
			logged.Path = "graph_cold"
		case rows != nil:
			if walk, ok := rows.walks[slice.project]; ok {
				logged.Walk, logged.Completed = walk, true
				if len(walk) < l {
					logged.Short = true
					result.ShortWalks++
					if arm.exactWhenShort {
						logged.Path = "walked_short_whole"
					} else {
						logged.Path = "walked_short_kept"
					}
				} else {
					logged.Path = "walked"
				}
			} else {
				logged.Path = "omitted"
			}
		default:
			logged.Path = "omitted"
		}
		result.Slices = append(result.Slices, logged)
	}
	for _, cause := range result.Causes {
		if cause != searchCauseFilterBudget {
			result.PlansOK = false
		}
	}
	result.Seconds, result.Error = time.Since(started).Seconds(), mrError(failure)
	return result, nil
}

func mrVector(text string) ([]float32, error) {
	var values []float32
	if err := json.Unmarshal([]byte(text), &values); err != nil {
		return nil, err
	}
	if len(values) != 1536 {
		return nil, errors.New("query vector dimension differs from 1536")
	}
	return values, nil
}

func (m *mrMeasure) prepare(ctx context.Context) (string, error) {
	filled, err := store.ReadSearchItemsFillDone(ctx, m.holder)
	if err != nil {
		return "", err
	}
	if !filled {
		return "search_items_fill", nil
	}
	var ready bool
	if err := m.holder.QueryRow(ctx, "select "+store.FilteredPassIndexesCurrentSQL).Scan(&ready); err != nil {
		return "", err
	}
	if !ready {
		missing, err := m.missingPassIndex(ctx)
		if err != nil {
			return "", err
		}
		return "pass_index:" + missing, nil
	}
	if vectorsFilled, err := store.ReadMeaningVectorsFillDone(ctx, m.holder); err != nil {
		return "", err
	} else if !vectorsFilled {
		return "meaning_vectors_fill", nil
	}
	if _, err := m.holder.Exec(ctx, "select '[0]'::public.halfvec"); err != nil {
		return "", err
	}
	if err := m.holder.QueryRow(ctx, `select current_setting('hnsw.max_scan_tuples'), current_setting('hnsw.scan_mem_multiplier'),
		(select setting from pg_settings where name = 'work_mem'), current_setting('work_mem'),
		current_setting('max_parallel_workers'), current_setting('max_worker_processes'), current_setting('max_connections')`).Scan(
		&m.settings.MaxScanTuples, &m.settings.ScanMemMultiplier, &m.settings.WorkMemKB, &m.settings.WorkMemRaw,
		&m.settings.MaxParallel, &m.settings.MaxWorkerProcs, &m.settings.MaxConnections); err != nil {
		return "", err
	}
	if err := m.ownerRead(ctx); err != nil {
		return "", err
	}
	for _, arm := range meaningVectorArmKinds {
		key := arm.graph.Key
		var defRows int64
		if err := m.holder.QueryRow(ctx, "select count(*) from public.meaning_vectors_default where kind = $1", arm.kind).Scan(&defRows); err != nil {
			return "", err
		}
		m.defaultRows[key] = defRows
		if meaningFilteredArm(arm) {
			var live int64
			if err := m.holder.QueryRow(ctx, "select (select count(*) from public.search_items where kind = $1) + (select count(*) from public.issues)", mrSearchItemKind(arm)).Scan(&live); err != nil {
				return "", err
			}
			m.liveRows[key] = live
		}
		read, err := m.served.readMeaningSlices(ctx, m.holder, []*meaningVectorArmKind{arm}, nil)
		if err != nil {
			return "", err
		}
		ordered := slices.Clone(read)
		slices.SortFunc(ordered, func(a, b meaningSlice) int {
			return cmp.Or(cmp.Compare(b.reach.Copies, a.reach.Copies), cmp.Compare(a.project, b.project))
		})
		m.slices[key], m.graphOK[key], m.rank[key] = ordered, map[string]bool{}, map[string]int{}
		var total int64
		for index, slice := range ordered {
			m.rank[key][slice.project] = index + 1
			total += slice.reach.Copies
		}
		fmt.Printf("N|%s|%d\n", arm.kind, total)
		for _, slice := range ordered {
			if _, held := m.partition[slice.project]; !held {
				var name string
				if err := m.holder.QueryRow(ctx, "select public.meaning_vectors_partition_name($1)", slice.project).Scan(&name); err != nil {
					return "", err
				}
				m.partition[slice.project] = name
			}
			ok, err := m.graphDefinition(ctx, arm, slice.project)
			if err != nil {
				return "", err
			}
			m.graphOK[key][slice.project] = ok
		}
		if err := m.pickQueries(ctx, arm); err != nil {
			return "", err
		}
		cases, err := m.pickCases(ctx, arm)
		if err != nil {
			return "", err
		}
		m.cases[key] = cases
	}
	return "", nil
}

func (m *mrMeasure) missingPassIndex(ctx context.Context) (string, error) {
	var missing string
	err := m.holder.QueryRow(ctx, `select coalesce((select n.label from (values
		(1, 'search_items(project_key,kind,(author->>''id''))'), (2, 'search_items(project_key,kind,written_at)'),
		(3, 'search_items(project_key,kind,issue_key)'), (4, 'issues(project_key,status)')) n(o, label)
		where not exists (select 1 from pg_index i join pg_class c on c.oid = i.indexrelid
		where c.relname = case n.o when 1 then 'search_items_project_kind_author' when 2 then 'search_items_project_kind_written_at'
		when 3 then 'search_items_project_kind_issue_key' else 'issues_project_status' end
		and i.indisvalid and i.indisready and i.indislive) order by n.o limit 1), 'unknown')`).Scan(&missing)
	return missing, err
}

func (m *mrMeasure) ownerRead(ctx context.Context) error {
	start := time.Now()
	var prewarm bool
	if err := m.holder.QueryRow(ctx, "select exists(select from pg_extension where extname='pg_prewarm')").Scan(&prewarm); err != nil {
		return err
	}
	for _, relation := range []string{"issues", "asks", "messages", "artifacts", "document_search", "comments", "projects"} {
		if prewarm {
			if _, err := m.holder.Exec(ctx, "select pg_prewarm($1::regclass)", "public."+relation); err != nil {
				return err
			}
			rows, err := m.holder.Query(ctx, "select indexrelid::regclass::text from pg_index where indrelid=$1::regclass and indisprimary", "public."+relation)
			if err != nil {
				return err
			}
			indexes, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, index := range indexes {
				if _, err := m.holder.Exec(ctx, "select pg_prewarm($1::regclass)", index); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := m.holder.Exec(ctx, "set local enable_indexscan=off; set local enable_indexonlyscan=off; set local enable_bitmapscan=off; select count(*) from only public."+relation); err != nil {
			return err
		}
		if _, err := m.holder.Exec(ctx, "reset enable_indexscan; reset enable_indexonlyscan; reset enable_bitmapscan"); err != nil {
			return err
		}
	}
	fmt.Printf("T|owner read|%.1f\n", time.Since(start).Seconds())
	return m.retain("owner_read", map[string]any{"pg_prewarm": prewarm, "seconds": time.Since(start).Seconds()})
}

func mrPredicate(arm *meaningVectorArmKind) string {
	if arm.graph.Predicate == "" {
		return ""
	}
	return "(kind = '" + arm.kind + "'::text)"
}

func (m *mrMeasure) graphDefinition(ctx context.Context, arm *meaningVectorArmKind, project string) (bool, error) {
	var ok bool
	err := m.holder.QueryRow(ctx, `select coalesce(bool_and(i.indisvalid and i.indisready and i.indislive and am.amname='hnsw'
		and i.indnatts=1 and a.attname=$2 and oc.opcname=$3 and coalesce(pg_get_expr(i.indpred,i.indrelid),'')=$4
		and coalesce((select split_part(o,'=',2) from unnest(x.reloptions) o where o like 'm=%'),'16')='16'
		and coalesce((select split_part(o,'=',2) from unnest(x.reloptions) o where o like 'ef_construction=%'),'64')='64'),false)
		from pg_class c join pg_class x on x.relnamespace=c.relnamespace and x.relname=c.relname||$5
		join pg_index i on i.indexrelid=x.oid and i.indrelid=c.oid join pg_am am on am.oid=x.relam
		join pg_attribute a on a.attrelid=c.oid and a.attnum=i.indkey[0] join pg_opclass oc on oc.oid=i.indclass[0]
		where c.oid=to_regclass(format('public.%I', public.meaning_vectors_partition_name($1)))`,
		project, arm.graph.Column, arm.graph.OpClass, mrPredicate(arm), store.MeaningGraphName("", arm.graph.Key)).Scan(&ok)
	return ok, err
}

type mrOwner struct{ owners, key, status, author, written string }

func mrOwnerOf(arm *meaningVectorArmKind) mrOwner {
	switch arm.graph.Key {
	case "issue":
		return mrOwner{"public.issues i", "i.key", "i.status", "i.created_by->>'id'", "i.updated_at"}
	case "ask":
		return mrOwner{"public.asks k left join public.issues i on i.key = k.issue_key", "k.id::text", "i.status", "k.author->>'id'", "coalesce(k.edited_at, k.created_at)"}
	case "message":
		return mrOwner{"public.messages m join public.issues i on i.key = m.issue_key", "m.id::text", "i.status", "m.author->>'id'", "coalesce(m.edited_at, m.created_at)"}
	case "document":
		return mrOwner{"public.artifacts a join public.document_search ds on ds.artifact_id = a.id left join public.issues i on i.key = a.issue_key",
			"a.id::text", "i.status", "a.created_by->>'id'", "ds.created_at"}
	case "comment":
		return mrOwner{"public.comments c left join public.issues i on i.key = c.issue_key",
			"c.id::text", "i.status", "c.author->>'id'", "coalesce(c.edited_at, c.created_at)"}
	default:
		panic("unregistered meaning arm")
	}
}

func mrSearchItemKind(arm *meaningVectorArmKind) string { return searchIndexedKinds[arm.search] }

func (o mrOwner) predicate(c mrCase) string {
	switch c.Filter {
	case "status":
		return o.status + " = " + store.QuoteLiteral(c.Value)
	case "author":
		return o.author + " = " + store.QuoteLiteral(c.Value)
	case "written":
		return o.written + " >= " + store.QuoteLiteral(c.Value) + "::timestamptz"
	}
	return "true"
}

func mrBits(arm *meaningVectorArmKind, alias string) string {
	if meaningGraphBits(arm.graph) {
		return " and " + alias + "." + arm.graph.Column + " is not null"
	}
	return ""
}

func (m *mrMeasure) pickQueries(ctx context.Context, arm *meaningVectorArmKind) error {
	key := arm.graph.Key
	projects := make([]string, 0, len(m.slices[key]))
	total := int64(0)
	for _, slice := range m.slices[key] {
		projects = append(projects, slice.project)
		total += slice.reach.Copies
	}
	bound := int64(-2147483648) + min(int64(4294967296), int64(math.Ceil(4294967296.0*4000/float64(max(total, 1)))))
	usedBound := bound
	for _, limit := range []int64{bound, math.MaxInt32 + 1} {
		usedBound = limit
		rows, err := m.holder.Query(ctx, `select v.project_key, v.id, v.model, v.embedding::text from public.meaning_vectors v
			join public.embeddings e on e.kind = v.kind and e.id = v.id
			where v.kind = $1 and v.project_key = any($2::text[]) and hashtext(v.id) < $3 and e.embedded_at < $4`+mrBits(arm, "v")+`
			order by hashtext(v.id), v.id, v.project_key limit 20`, arm.kind, projects, limit, m.config.Frozen)
		if err != nil {
			return err
		}
		m.queries[key] = nil
		for rows.Next() {
			query := mrQuery{Pick: len(m.queries[key]) + 1}
			if err := rows.Scan(&query.Project, &query.ID, &query.Model, &query.Vector); err != nil {
				rows.Close()
				return err
			}
			if query.Values, err = mrVector(query.Vector); err != nil {
				rows.Close()
				return err
			}
			m.queries[key] = append(m.queries[key], query)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(m.queries[key]) == 20 {
			break
		}
	}
	var cutSample, cutPick, late int64
	if err := m.holder.QueryRow(ctx, `select count(*) from public.meaning_vectors v left join public.embeddings e on e.kind = v.kind and e.id = v.id
		where v.kind = $1 and v.project_key = any($2::text[]) and hashtext(v.id) < $3 and (e.embedded_at is null or e.embedded_at >= $4)`+mrBits(arm, "v"),
		arm.kind, projects, bound, m.config.Frozen).Scan(&cutSample); err != nil {
		return err
	}
	if len(m.queries[key]) > 0 {
		last := m.queries[key][len(m.queries[key])-1]
		if err := m.holder.QueryRow(ctx, `select count(*) from public.meaning_vectors v left join public.embeddings e on e.kind = v.kind and e.id = v.id
			where v.kind = $1 and v.project_key = any($2::text[]) and hashtext(v.id) < $3
			and (hashtext(v.id), v.id, v.project_key) < (hashtext($5::text), $5::text, $6::text)
			and (e.embedded_at is null or e.embedded_at >= $4)`+mrBits(arm, "v"),
			arm.kind, projects, usedBound, m.config.Frozen, last.ID, last.Project).Scan(&cutPick); err != nil {
			return err
		}
	}
	for _, query := range m.queries[key] {
		var embedded *time.Time
		if err := m.holder.QueryRow(ctx, "select embedded_at from public.embeddings where kind = $1 and id = $2", arm.kind, query.ID).Scan(&embedded); err != nil {
			return err
		}
		if embedded == nil || !embedded.Before(m.config.Frozen) {
			late++
		}
	}
	m.cutAfter[key] = late
	fmt.Printf("H|%s|%d|%d|%d\n", arm.kind, cutPick, cutSample, late)
	return m.retain("queries", map[string]any{
		"kind":       arm.kind,
		"queries":    m.queries[key],
		"cut_pick":   cutPick,
		"cut_sample": cutSample,
		"cut_after":  late,
	})
}

func (m *mrMeasure) pickCases(ctx context.Context, arm *meaningVectorArmKind) ([]mrCase, error) {
	key := arm.graph.Key
	projects := make([]string, 0, len(m.slices[key]))
	total := int64(0)
	for _, slice := range m.slices[key] {
		projects = append(projects, slice.project)
		total += slice.reach.Copies
	}
	bound := int64(-2147483648) + min(int64(4294967296), int64(math.Ceil(4294967296.0*4000/float64(max(total, 1)))))
	sample := m.sampleSQL(arm)
	rows, err := m.holder.Query(ctx, sample+" and hashtext(v.id) < $2 and e.embedded_at < $3 and v.project_key = any($4::text[])", arm.kind, bound, m.config.Frozen, projects)
	if err != nil {
		return nil, err
	}
	counts := []map[string]int64{{}, {}}
	var times []time.Time
	var n int64
	for rows.Next() {
		var status, author string
		var written *time.Time
		if err := rows.Scan(&status, &author, &written); err != nil {
			rows.Close()
			return nil, err
		}
		n++
		if status != "" {
			counts[0][status]++
		}
		if author != "" {
			counts[1][author]++
		}
		if written != nil {
			times = append(times, *written)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	cases := []mrCase{{Name: "none"}}
	for index, filter := range []string{"status", "author"} {
		best, delta := "", math.Inf(1)
		for _, value := range slices.Sorted(maps.Keys(counts[index])) {
			d := math.Abs(float64(counts[index][value])/float64(max(n, 1)) - m.config.Share)
			if d < delta || d == delta && counts[index][value] < counts[index][best] {
				best, delta = value, d
			}
		}
		if best != "" {
			cases = append(cases, mrCase{Name: filter, Filter: filter, Value: best, Sample: n, Passing: counts[index][best]})
		}
	}
	if len(times) > 0 {
		slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
		at := times[min(len(times)-1, int((1-m.config.Share)*float64(len(times))))]
		passing := int64(0)
		for _, written := range times {
			if !written.Before(at) {
				passing++
			}
		}
		cases = append(cases, mrCase{Name: "written", Filter: "written", Value: at.UTC().Format(time.RFC3339Nano), Sample: n, Passing: passing})
	}
	if meaningFilteredArm(arm) {
		for _, filter := range []string{"status", "author", "written"} {
			chosen, proof, tested, err := m.requiredCase(ctx, arm, filter)
			if err != nil {
				return nil, err
			}
			if chosen != nil {
				cases = append(cases, *chosen)
				continue
			}
			if err := m.retain("no_value", map[string]any{
				"kind":                      arm.kind,
				"filter":                    filter,
				"t":                         arm.graph.FilteredExactWindows,
				"values_counted":            tested,
				"smallest_passing_by_slice": proof,
				"proof_incomplete":          m.unknownValue[key+":"+filter],
			}); err != nil {
				return nil, err
			}
			parts := make([]string, 0, len(proof))
			slicesOrdered := slices.SortedFunc(maps.Keys(proof), func(a, b string) int {
				return cmp.Compare(m.rank[key][a], m.rank[key][b])
			})
			for _, project := range slicesOrdered {
				val := "-"
				if proof[project] > 0 {
					val = strconv.FormatInt(proof[project], 10)
				}
				parts = append(parts, strconv.Itoa(m.rank[key][project])+":"+val)
			}
			fmt.Printf("B|%s|%s|no_value|%d|%d|%s\n", arm.kind, filter, arm.graph.FilteredExactWindows, tested, strings.Join(parts, ","))
		}
	}
	for _, c := range cases {
		if c.Name != "none" {
			tField, testedField, oneSlice := "", "", ""
			if meaningFilteredArm(arm) {
				tField = strconv.FormatInt(arm.graph.FilteredExactWindows, 10)
			}
			if c.Tested > 0 {
				testedField = strconv.Itoa(c.Tested)
			}
			if c.Project != "" {
				oneSlice = strconv.Itoa(m.rank[key][c.Project])
			}
			fmt.Printf("F|%s|%s|%d|%d|%s||%s|%s\n", arm.kind, c.Name, c.Sample, c.Passing, tField, testedField, oneSlice)
		}
	}
	return cases, nil
}

func (m *mrMeasure) sampleSQL(arm *meaningVectorArmKind) string {
	owner := mrOwnerOf(arm)
	return `select coalesce(` + owner.status + `, ''), coalesce(` + owner.author + `, ''), ` + owner.written + `
		from public.meaning_vectors v` + arm.reads + `
		join public.embeddings e on e.kind = v.kind and e.id = v.id
		where v.kind = $1` + mrBits(arm, "v")
}

func mrAdjustForQueries(valid map[string]bool, queries []mrQuery, project string) (minPositive, maxCount int64) {
	base := int64(len(valid))
	minPositive = -1
	for _, q := range queries {
		n := base
		if q.Project == project && valid[q.Project+"\x00"+q.ID] {
			n--
		}
		if n > maxCount {
			maxCount = n
		}
		if n > 0 && (minPositive < 0 || n < minPositive) {
			minPositive = n
		}
	}
	return minPositive, maxCount
}

func (m *mrMeasure) requiredCase(ctx context.Context, arm *meaningVectorArmKind, filter string) (*mrCase, map[string]int64, int, error) {
	key := arm.graph.Key
	proof := map[string]int64{}
	querySet := m.queries[key]
	if len(querySet) == 0 {
		m.unknownValue[key+":"+filter] = true
		return nil, proof, 0, nil
	}
	byModel := map[string][]mrQuery{}
	for _, q := range querySet {
		byModel[q.Model] = append(byModel[q.Model], q)
	}
	models := slices.Sorted(maps.Keys(byModel))
	owner := mrOwnerOf(arm)
	column := map[string]string{"status": owner.status, "author": owner.author, "written": owner.written}[filter]
	tested := 0
	for _, slice := range m.slices[key] {
		if slice.reach.Copies <= 10000 {
			continue
		}
		expr, order := "("+column+")::text", " order by 1"
		if filter == "written" {
			expr = "to_char((" + column + ") at time zone 'UTC','YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
			order = " order by 1 desc"
		}
		sql := "select distinct " + expr + " from public.meaning_vectors v" + arm.reads +
			" where v.kind=" + store.QuoteLiteral(arm.kind) + " and v.project_key=" + store.QuoteLiteral(slice.project) +
			" and " + column + " is not null" + mrBits(arm, "v")
		rows, err := m.holder.Query(ctx, sql+order)
		if err != nil {
			return nil, nil, tested, err
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, nil, tested, err
		}
		smallest := int64(-1)
		seenPositiveModel := map[string]bool{}
		for _, value := range values {
			tested++
			candidate := mrCase{Name: filter + "_t", Filter: filter, Value: value, Project: slice.project, Required: true, Tested: tested}
			for _, modelName := range models {
				if filter == "written" && seenPositiveModel[modelName] {
					continue
				}
				probe := byModel[modelName][0]
				probe.ID, probe.Project = "", ""
				windows, owners, err := m.passingWindows(ctx, m.holder, arm, candidate, probe, slice.project)
				if err != nil {
					return nil, nil, tested, err
				}
				valid, err := m.validWindows(ctx, m.holder, arm, candidate, probe, windows, owners)
				if err != nil {
					return nil, nil, tested, err
				}
				minPos, _ := mrAdjustForQueries(valid, byModel[modelName], slice.project)
				if minPos <= 0 {
					continue
				}
				seenPositiveModel[modelName] = true
				if smallest < 0 || minPos < smallest {
					smallest = minPos
				}
				if minPos <= arm.graph.FilteredExactWindows {
					return &candidate, proof, tested, nil
				}
			}
			// For updated_since descending, older timestamps are supersets of newer ones; stop only
			// after every query model has seen a positive count above T.
			if filter == "written" && len(seenPositiveModel) == len(models) {
				break
			}
		}
		proof[slice.project] = max(smallest, 0)
	}
	return nil, proof, tested, nil
}

func (m *mrMeasure) passingWindows(ctx context.Context, conn *pgx.Conn, arm *meaningVectorArmKind, c mrCase, query mrQuery, project string) ([]mrRow, map[string]string, error) {
	owner := mrOwnerOf(arm)
	where := owner.predicate(c)
	sql := "select v.project_key,v.id,v.owner_id from (select distinct " + owner.key + " as owner from " + owner.owners + " where " + where +
		") o join public.meaning_vectors v on v.owner_id=o.owner and v.kind=$1 and v.project_key=$2 and v.model=$3" + mrBits(arm, "v")
	rows, err := conn.Query(ctx, sql, arm.kind, project, query.Model)
	if err != nil {
		return nil, nil, err
	}
	var windows []mrRow
	owners := map[string]string{}
	for rows.Next() {
		var row mrRow
		var id string
		if err := rows.Scan(&row.Project, &row.ID, &id); err != nil {
			rows.Close()
			return nil, nil, err
		}
		windows = append(windows, row)
		owners[row.Project+"\x00"+row.ID] = id
	}
	err = rows.Err()
	rows.Close()
	return windows, owners, err
}

func (m *mrMeasure) validWindows(ctx context.Context, conn *pgx.Conn, arm *meaningVectorArmKind, c mrCase, query mrQuery, windows []mrRow, owners map[string]string) (map[string]bool, error) {
	valid := map[string]bool{}
	parameters := mrParameters(arm, c, "")
	a := meaningItemArmOf(arm, searchSince, parameters.projectScope())
	first := a.seen + 4
	text := a.opener + `mr_checked as materialized (
  select v.project_key, v.id
    from unnest(` + searchParam(first) + `::text[], ` + searchParam(first+1) + `::text[], ` + searchParam(first+2) + `::text[]) as v(project_key, id, owner_id)` + arm.reads +
		meaningVectorSourceRead(arm.kind, "$11", "") + `, q
   where ` + arm.live(searchParam(a.seen)) + `
     and ` + arm.readable + arm.filters(searchSince) + mrSelf(query) + `
),
`
	answer := "select project_key, id from mr_checked"
	unread := searchParamsUnread(text+answer, first+2)
	sql := text + meaningArmsUnreadSQL(unread) + answer
	for start := 0; start < len(windows); start += 5000 {
		chunk := windows[start:min(start+5000, len(windows))]
		projects, ids, ownersList := make([]string, len(chunk)), make([]string, len(chunk)), make([]string, len(chunk))
		for i, row := range chunk {
			projects[i], ids[i], ownersList[i] = row.Project, row.ID, owners[row.Project+"\x00"+row.ID]
		}
		arguments := append(searchMeaningQueryArguments(ctx, parameters, query.Values, query.Model), projects, ids, ownersList)
		for _, number := range unread {
			if number <= len(arguments) {
				arguments[number-1] = nil
			}
		}
		rows, err := conn.Query(ctx, sql, arguments...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var project, id string
			if err := rows.Scan(&project, &id); err != nil {
				rows.Close()
				return nil, err
			}
			valid[project+"\x00"+id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return valid, nil
}

func mrReferenceBitsSQL(arm *meaningVectorArmKind, exactParam int) string {
	if !meaningGraphBits(arm.graph) {
		return ""
	}
	// Production's meaningExactItem reads slices at or below 10,000 copies without a non-null bits
	// filter, while walked graphs and filtered passes read only non-null bits rows.
	return " and (v." + arm.graph.Column + " is not null or v.project_key = any($" + strconv.Itoa(exactParam) + "::text[]))"
}

func (m *mrMeasure) reference(ctx context.Context, arm *meaningVectorArmKind, every, one *mrForm) error {
	key := arm.graph.Key
	queries := m.queries[key]
	if len(queries) == 0 {
		return nil
	}
	te, tp := make([]float64, len(queries)), make([]float64, len(queries))
	for i := range queries {
		farthest := func(run mrRun) (float64, bool) {
			if len(run.Rows) < 100 {
				return 2, true
			}
			return run.Rows[len(run.Rows)-1].Distance, false
		}
		d, openEvery := farthest(every.Runs[i])
		scope, openOne := farthest(one.Runs[i])
		te[i], tp[i] = d+1e-6, max(d, scope)+1e-6
		if openEvery {
			te[i], tp[i] = 2+1e-6, 2+1e-6
		} else if openOne {
			tp[i] = 2 + 1e-6
		}
	}
	exactProjects, projects := []string{}, []string{}
	for _, slice := range m.slices[key] {
		projects = append(projects, slice.project)
		if slice.reach.State == store.MeaningReachExact {
			exactProjects = append(exactProjects, slice.project)
		}
	}
	balls := make([]string, 0, len(queries))
	for i, query := range queries {
		balls = append(balls, fmt.Sprintf("(v.model = %s and (v.project_key, v.id) <> (%s, %s) and (v.embedding operator(public.<=>) %s::public.halfvec(1536)) <= (case when v.project_key = %s then %g else %g end))",
			store.QuoteLiteral(query.Model), store.QuoteLiteral(query.Project), store.QuoteLiteral(query.ID),
			store.QuoteLiteral(query.Vector), store.QuoteLiteral(mrScopeProject(every.Case, query, "one")), tp[i], te[i]))
	}
	parameters := mrParameters(arm, every.Case, "")
	a := meaningItemArmOf(arm, searchSince, parameters.projectScope())
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	source := "from public.meaning_vectors v" + arm.reads + meaningVectorSourceRead(arm.kind, "v.model", "") + ", q where true"
	if every.Case.Filter != "" {
		owner := mrOwnerOf(arm)
		source = "from (select distinct " + owner.key + " as okey from " + owner.owners + " where " + owner.predicate(every.Case) +
			") o join public.meaning_vectors v on v.kind = " + store.QuoteLiteral(arm.kind) + " and v.owner_id = o.okey" +
			arm.reads + meaningVectorSourceRead(arm.kind, "v.model", "") + ", q where true"
	}
	conn, err := m.snapshotConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	for _, statement := range []string{
		"set local statement_timeout = 0",
		"set local max_parallel_workers_per_gather = " + strconv.Itoa(m.config.Workers),
		"set local parallel_setup_cost = 0",
		"set local parallel_tuple_cost = 0",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return err
		}
	}
	qi := make([]int32, len(queries))
	vectors := make([]string, len(queries))
	models := make([]string, len(queries))
	scopes := make([]string, len(queries))
	qProjects := make([]string, len(queries))
	qIDs := make([]string, len(queries))
	for i, query := range queries {
		qi[i] = int32(i)
		vectors[i] = query.Vector
		models[i] = query.Model
		scopes[i] = mrScopeProject(every.Case, query, "one")
		qProjects[i] = query.Project
		qIDs[i] = query.ID
	}
	args := append(searchMeaningQueryArguments(ctx, parameters, queries[0].Values, queries[0].Model),
		qi, vectors, models, te, tp, projects, scopes, qProjects, qIDs)
	bits := mrReferenceBitsSQL(arm, first+9)
	if meaningGraphBits(arm.graph) {
		args = append(args, exactProjects)
	}
	body := a.opener + `cand as materialized (
		select v.project_key, v.id, v.model, v.embedding ` + source + `
		and v.kind = ` + store.QuoteLiteral(arm.kind) + ` and v.project_key = any(` + param(5) + `::text[])` + bits + `
		and (` + strings.Join(balls, " or ") + `)
		and ` + arm.live(searchParam(a.seen)) + ` and ` + arm.readable + arm.filters(searchSince) + `
	),
`
	answer := `select x.qi, c.project_key, c.id, (c.embedding operator(public.<=>) x.vec::public.halfvec(1536))::float8
		from cand c cross join lateral unnest(` + param(0) + `::int[], ` + param(1) + `::text[], ` + param(2) + `::text[],
		` + param(3) + `::float8[], ` + param(4) + `::float8[], ` + param(6) + `::text[], ` + param(7) + `::text[], ` + param(8) + `::text[])
		as x(qi, vec, model, te, tp, proj, qproj, qid)
		where x.model = c.model and (c.project_key, c.id) <> (x.qproj, x.qid)
		and (c.embedding operator(public.<=>) x.vec::public.halfvec(1536)) <= case when c.project_key = x.proj then x.tp else x.te end`
	unread := searchParamsUnread(body+answer, len(args))
	for _, number := range unread {
		args[number-1] = nil
	}
	rows, err := conn.Query(ctx, body+meaningArmsUnreadSQL(unread)+answer, args...)
	if err != nil {
		return err
	}
	top := [2][][]mrRow{make([][]mrRow, len(queries)), make([][]mrRow, len(queries))}
	within := [2][]int{make([]int, len(queries)), make([]int, len(queries))}
	present := [2][]map[string]bool{make([]map[string]bool, len(queries)), make([]map[string]bool, len(queries))}
	for form, f := range []*mrForm{every, one} {
		for index, run := range f.Runs {
			present[form][index] = map[string]bool{}
			for _, row := range run.Rows {
				present[form][index][row.Project+"\x00"+row.ID] = false
			}
		}
	}
	for rows.Next() {
		var i int32
		var row mrRow
		if err := rows.Scan(&i, &row.Project, &row.ID, &row.Distance); err != nil {
			rows.Close()
			return err
		}
		for form, keep := range []bool{row.Distance <= te[i], row.Project == scopes[i] && row.Distance <= tp[i]} {
			if !keep {
				continue
			}
			top[form][i] = mrKeep(top[form][i], row, 100)
			within[form][i]++
			keyID := row.Project + "\x00" + row.ID
			if _, expected := present[form][i][keyID]; expected {
				present[form][i][keyID] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for form, f := range []*mrForm{every, one} {
		for i := range queries {
			all := true
			for _, found := range present[form][i] {
				all = all && found
			}
			f.Exact[i] = mrRun{Rows: top[form][i], Found: all, Within: within[form][i]}
		}
	}
	return nil
}

func mrRecall(run, exact mrRun) (int, int, float64) {
	ids := map[string]bool{}
	for _, row := range exact.Rows {
		ids[row.Project+"\x00"+row.ID] = true
	}
	hits := 0
	for _, row := range run.Rows {
		if ids[row.Project+"\x00"+row.ID] {
			hits++
		}
	}
	k := len(exact.Rows)
	if k == 0 {
		return hits, 0, 0
	}
	return hits, k, float64(hits) / float64(k)
}

func (m *mrMeasure) plan(ctx context.Context, arm *meaningVectorArmKind, c mrCase, query mrQuery, form string, l int) (bool, error) {
	project := mrScopeProject(c, query, form)
	label := arm.graph.Key + ":" + c.Name + ":" + form + ":" + project
	if verdict, held := m.planned[label]; held {
		return verdict, nil
	}
	conn, err := m.snapshotConn(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "set local enable_sort = off; set local plan_cache_mode = force_custom_plan; set local hnsw.ef_search = "+strconv.Itoa(min(l, 1000))); err != nil {
		return false, err
	}
	parameters := mrParameters(arm, c, project)
	q := m.served.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, nil, false, time.Now().Add(SearchStatementBound), query.Model, nil)
	q.setVector(ctx, query.Values)
	ok := true
	for _, slice := range m.slices[arm.graph.Key] {
		if project != "" && slice.project != project || slice.reach.State == store.MeaningReachExact {
			continue
		}
		if !m.graphOK[arm.graph.Key][slice.project] {
			ok = false
			continue
		}
		item := &meaningItem{kind: meaningWalkItem, arm: arm, project: slice.project}
		statement := q.statement(item)
		var plan []byte
		if err := conn.QueryRow(ctx, "explain (format json) "+mrRewrite(arm, query)(statement.sql), q.itemArguments(statement, item)...).Scan(&plan); err != nil {
			return false, err
		}
		graph := m.partition[slice.project] + store.MeaningGraphName("", arm.graph.Key)
		text := string(plan)
		valid := strings.Contains(text, `"Index Name": "`+graph+`"`) && !regexp.MustCompile(`"Node Type": "(Incremental )?Sort"`).MatchString(text)
		ok = ok && valid
		if err := m.retain("plan", map[string]any{"kind": arm.kind, "case": c.Name, "form": form, "project": slice.project, "ok": valid, "plan": json.RawMessage(plan)}); err != nil {
			return false, err
		}
	}
	m.planned[label] = ok
	return ok, nil
}

func mrDepth(arm *meaningVectorArmKind, form string) (int, int) {
	if form == "one" {
		return arm.graph.OneProjectDepth, arm.graph.OneProjectDepth
	}
	return arm.graph.L, arm.graph.D
}

func (m *mrMeasure) measure(ctx context.Context) error {
	fmt.Fprintln(os.Stderr, "PHASE counted production searches")
	started := time.Now()
	for _, arm := range meaningVectorArmKinds {
		for _, c := range m.cases[arm.graph.Key] {
			for _, form := range []string{"every", "one"} {
				f := &mrForm{Arm: arm, Case: c, Form: form, Queries: m.queries[arm.graph.Key], Verdict: "pass"}
				m.forms = append(m.forms, f)
				l, d := mrDepth(arm, form)
				for _, query := range f.Queries {
					plans, err := m.plan(ctx, arm, c, query, form, l)
					if err != nil {
						return err
					}
					run, err := m.search(ctx, arm, c, query, form, l, d, nil)
					if err != nil {
						return err
					}
					run.PlansOK = run.PlansOK && plans
					f.Runs = append(f.Runs, run)
					if err := m.retain("counted", map[string]any{"kind": arm.kind, "case": c.Name, "form": form, "query": query.Pick, "run": run}); err != nil {
						return err
					}
				}
				fmt.Fprintf(os.Stderr, "PROGRESS counted %s %s %s\n", arm.kind, c.Name, form)
			}
		}
	}
	fmt.Printf("T|counted walks|%.1f\n", time.Since(started).Seconds())
	fmt.Fprintln(os.Stderr, "PHASE independent exact references")
	started = time.Now()
	type task struct{ every, one *mrForm }
	var tasks []task
	for index, f := range m.forms {
		f.Exact = make([]mrRun, len(f.Queries))
		if f.Form == "one" {
			tasks = append(tasks, task{m.forms[index-1], f})
		}
	}
	work := make(chan task)
	errs := make(chan error, len(tasks))
	var workers sync.WaitGroup
	for range m.config.Sessions {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for item := range work {
				errs <- m.reference(ctx, item.every.Arm, item.every, item.one)
			}
		}()
	}
	for _, item := range tasks {
		work <- item
	}
	close(work)
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			return err
		}
	}
	for _, f := range m.forms {
		if err := m.retain("exact", map[string]any{"kind": f.Arm.kind, "case": f.Case.Name, "form": f.Form, "exact": f.Exact}); err != nil {
			return err
		}
		m.judge(f)
	}
	fmt.Printf("T|exact references|%.1f\n", time.Since(started).Seconds())
	m.requireExact()
	fmt.Fprintln(os.Stderr, "PHASE negative controls")
	started = time.Now()
	for _, f := range m.forms {
		if f.Verdict == "pass" && f.Judged > 0 {
			if err := m.controls(ctx, f); err != nil {
				return err
			}
		}
	}
	fmt.Printf("T|controls|%.1f\n", time.Since(started).Seconds())
	fmt.Fprintln(os.Stderr, "PHASE isolated diagnostics")
	started = time.Now()
	m.deadline = time.Now().Add(m.config.Guard)
	for _, f := range m.forms {
		if slices.ContainsFunc(f.Runs, func(run mrRun) bool { return run.marked() }) {
			start := time.Now()
			if err := m.diagnostic(ctx, f); err != nil {
				return err
			}
			f.DiagnosticSeconds = time.Since(start).Seconds()
		}
	}
	fmt.Printf("T|diagnostics|%.1f\n", time.Since(started).Seconds())
	return nil
}

func (m *mrMeasure) requireExact() {
	for _, f := range m.forms {
		if !meaningFilteredArm(f.Arm) || f.Case.Filter == "" {
			continue
		}
		switch {
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool { return mrRequiredExact(r.Slices) }):
			f.TClass = "at_or_below_t"
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool {
			return slices.ContainsFunc(r.Slices, func(s mrSliceResult) bool { return s.Copies > 10000 && s.Pass == searchOutcomeRowBound })
		}):
			f.TClass = "pass_reached_r"
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool {
			return slices.ContainsFunc(r.Slices, func(s mrSliceResult) bool { return s.Copies > 10000 && s.Pass == searchOutcomeTimedOut })
		}):
			f.TClass = "pass_timed_out"
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool {
			return slices.ContainsFunc(r.Slices, func(s mrSliceResult) bool { return s.Copies > 10000 && s.Pass == searchOutcomeIndexesMissing })
		}):
			f.TClass = "pass_indexes_missing"
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool {
			return slices.ContainsFunc(r.Slices, func(s mrSliceResult) bool { return s.Copies > 10000 && s.Count > s.T })
		}):
			f.TClass = "above_t"
		case slices.ContainsFunc(f.Runs, func(r mrRun) bool {
			return slices.ContainsFunc(r.Slices, func(s mrSliceResult) bool { return s.Copies > 10000 })
		}):
			f.TClass = "exact_incomplete"
		default:
			f.TClass = "no_slice_above_bound"
		}
	}
	for _, arm := range meaningVectorFormArms {
		for _, filter := range []string{"status", "author", "written"} {
			required, qualified := false, false
			for _, f := range m.forms {
				if f.Arm == arm && f.Case.Required && f.Case.Filter == filter {
					required = true
					if f.TClass == "at_or_below_t" {
						qualified = true
					}
				}
			}
			unproved := !required && m.unknownValue[arm.graph.Key+":"+filter]
			if (required && !qualified) || unproved {
				for _, f := range m.forms {
					if f.Arm == arm && f.Case.Filter == filter {
						f.Reason = "required_exact_not_completed"
						if unproved {
							f.Reason = "no_value_unproved"
						}
						if f.Verdict != "miss" {
							f.Verdict = "invalid"
						}
					}
				}
			}
		}
	}
}

func (m *mrMeasure) judge(f *mrForm) {
	var values []float64
	if m.cutAfter[f.Arm.graph.Key] > 0 {
		f.Verdict, f.Reason = "invalid", "late_query_picked"
	}
	if len(f.Queries) != 20 {
		f.Verdict, f.Reason = "invalid", "query_count"
	}
	for _, filter := range []string{"status", "author", "written"} {
		if !slices.ContainsFunc(m.cases[f.Arm.graph.Key], func(c mrCase) bool { return c.Name == filter }) {
			f.Verdict, f.Reason = "invalid", "missing_selective_"+filter
		}
	}
	for i, run := range f.Runs {
		hits, k, recall := mrRecall(run, f.Exact[i])
		complete := len(run.Rows) == 100 || (len(run.Rows) == k && !run.marked()) || (run.marked() && len(run.Rows) < 100)
		markedField, codeField := "", ""
		if meaningFilteredArm(f.Arm) && f.Case.Filter != "" {
			if run.marked() {
				markedField = "1"
			} else {
				markedField = "0"
			}
			codeField = strconv.Itoa(run.CodeReads)
		}
		foundCount := 0
		if f.Exact[i].Found {
			foundCount = len(run.Rows)
		}
		fmt.Printf("R|%s|%s|%s|%d|%d|%d|%d|%d|%d|%d|%d|%s|%s\n",
			f.Arm.kind, f.Case.Name, f.Form, i+1, hits, k, len(run.Rows), foundCount,
			f.Exact[i].Within, run.ShortWalks, run.ShortReplaced, markedField, codeField)
		if run.Error != "" {
			f.Verdict, f.Reason = "invalid", "search_failed"
		}
		if !run.PlansOK {
			f.Verdict, f.Reason = "invalid", "graph_or_plan"
		}
		if !f.Exact[i].Found {
			f.Verdict, f.Reason = "invalid", "run_not_found_again"
		}
		if !run.marked() {
			f.Judged++
			if !complete {
				f.Verdict, f.Reason = "invalid", "run_not_found_again"
			}
			if k > 0 {
				values = append(values, recall)
			}
		}
	}
	var floor bool
	f.Mean, f.Low, floor = mrFloor(values)
	switch {
	case f.Verdict == "invalid":
	case f.Judged == 0:
		f.Verdict = "posted"
	case len(values) == 0:
		f.Verdict, f.Reason = "invalid", "empty_judged_set"
	case !floor:
		f.Verdict = "miss"
	}
}

func (m *mrMeasure) controls(ctx context.Context, f *mrForm) error {
	arm := f.Arm
	l, d := mrDepth(arm, f.Form)
	steps := 0
	for pending := f.Case.Filter != "" && arm.exactWhenShort; ; pending = false {
		name, controlArm := "noshort", arm
		if pending {
			shortCopy := *arm
			shortCopy.exactWhenShort = false
			controlArm = &shortCopy
		} else {
			if l == 10 && d == 10 {
				f.Verdict, f.Reason = "no_proof", "control_never_missed"
				return nil
			}
			steps++
			l, d = mrHalf(l, d)
			name = "halving_" + strconv.Itoa(steps)
		}
		var values []float64
		stepRuns := make([]mrRun, len(f.Queries))
		for i, query := range f.Queries {
			if f.Runs[i].marked() {
				continue
			}
			run, err := m.search(ctx, controlArm, f.Case, query, f.Form, l, d, nil)
			if err != nil {
				return err
			}
			f.ControlSeconds += run.Seconds
			if run.Error != "" || !run.PlansOK {
				f.Verdict, f.Reason = "invalid", "control_incomplete"
				return nil
			}
			stepRuns[i] = run
			if _, k, value := mrRecall(run, f.Exact[i]); k > 0 {
				values = append(values, value)
			}
			if err := m.retain("control", map[string]any{"kind": arm.kind, "case": f.Case.Name, "form": f.Form, "name": name, "query": query.Pick, "l": l, "d": d, "run": run}); err != nil {
				return err
			}
		}
		mean, low, met := mrFloor(values)
		floorWord := "missed"
		if met {
			floorWord = "met"
		}
		fmt.Printf("D|%s|%s|%s|%s|%d|%d|%d|%d|%.4f|%.2f|%s\n", arm.kind, f.Case.Name, f.Form, name, l, d, min(l, 1000), len(values), mean, low, floorWord)
		if len(values) == 0 {
			f.Verdict, f.Reason = "invalid", "empty_control"
			return nil
		}
		f.Control, f.ControlL, f.ControlD, f.ControlMean, f.ControlLow, f.ControlRuns = name, l, d, mean, low, stepRuns
		if !met {
			return nil
		}
	}
}

func (m *mrMeasure) diagnostic(ctx context.Context, f *mrForm) error {
	index := slices.IndexFunc(f.Runs, func(run mrRun) bool { return run.marked() })
	if index < 0 {
		return nil
	}
	query := f.Queries[index]
	f.DiagnosticQuery = query.Pick
	guard, cancel := context.WithDeadline(ctx, m.deadline)
	defer cancel()
	remaining := time.Until(m.deadline)
	diagnostic := &mrDiagnostic{GuardStop: remaining <= 0}
	if diagnostic.GuardStop {
		diagnostic.StopReasons = append(diagnostic.StopReasons, "guard_stop")
	}
	f.Diagnostic = diagnostic
	project := mrScopeProject(f.Case, query, f.Form)
	actualCopies := map[string]int64{}
	maxActual := int64(0)
	if !diagnostic.GuardStop {
		for _, slice := range m.slices[f.Arm.graph.Key] {
			if project != "" && slice.project != project {
				continue
			}
			if slice.reach.State == store.MeaningReachExact {
				continue
			}
			var count int64
			err := m.holder.QueryRow(guard, "select count(*) from public.meaning_vectors v where v.kind = $1 and v.project_key = $2"+mrBits(f.Arm, "v"),
				f.Arm.kind, slice.project).Scan(&count)
			if err != nil {
				diagnostic.TimedOut = mrError(err) == "57014" || mrError(err) == "deadline"
				diagnostic.GuardStop = guard.Err() != nil
				diagnostic.BoundStop = true
				diagnostic.StopReasons = append(diagnostic.StopReasons, "slice_count_failed:"+mrError(err))
				break
			}
			actualCopies[slice.project] = count
			if count > maxActual {
				maxActual = count
			}
		}
	}
	var run mrRun
	var bounds mrBounds
	if !diagnostic.GuardStop && len(diagnostic.StopReasons) == 0 {
		bounds = mrRaisedBounds(time.Until(m.deadline), maxActual, m.liveRows[f.Arm.graph.Key], len(m.slices[f.Arm.graph.Key])+2)
		if maxActual > math.MaxInt32 {
			diagnostic.BoundStop = true
			diagnostic.StopReasons = append(diagnostic.StopReasons, "scan_tuples_int32_ceiling")
		}
		if (bounds.Search-meaningShareReserve)/time.Duration(len(m.slices[f.Arm.graph.Key])+4) < time.Until(m.deadline) {
			diagnostic.BoundStop = true
			diagnostic.StopReasons = append(diagnostic.StopReasons, "derived_share_ceiling")
		}
		l, d := mrDepth(f.Arm, f.Form)
		var err error
		run, err = m.search(guard, f.Arm, f.Case, query, f.Form, l, d, &bounds)
		if err != nil {
			run.Error = mrError(err)
		}
		diagnostic.Complete = run.Error == ""
		diagnostic.TimedOut = run.Error == "57014" || run.Error == "deadline"
		diagnostic.GuardStop = guard.Err() != nil
		diagnostic.Marked = run.marked()
		if !run.PlansOK || len(run.Slices) == 0 {
			diagnostic.BoundStop = true
			diagnostic.StopReasons = append(diagnostic.StopReasons, "incomplete_queue_or_graph")
		}
		if diagnostic.GuardStop {
			diagnostic.StopReasons = append(diagnostic.StopReasons, "guard_stop")
		}
		if diagnostic.TimedOut {
			diagnostic.StopReasons = append(diagnostic.StopReasons, "timeout")
		} else if run.Error != "" {
			diagnostic.StopReasons = append(diagnostic.StopReasons, "search_error:"+run.Error)
		}
		for idx := range run.Slices {
			slice := &run.Slices[idx]
			if slice.Copies <= 10000 {
				continue
			}
			ds := mrDiagnosticSlice{
				Project:     slice.Project,
				Rank:        m.rank[f.Arm.graph.Key][slice.Project],
				Copies:      actualCopies[slice.Project],
				Pass:        slice.Pass,
				WalkRows:    len(slice.Walk),
				Walk:        slice.Walk,
				Passing:     slices.Clone(slice.Passing),
				PassingRows: len(slice.Passing),
			}
			if slice.Pass != searchOutcomeOK || !slice.Completed {
				diagnostic.BoundStop = true
				reason := "slice_incomplete"
				if slice.Pass != searchOutcomeOK {
					reason = "pass_bound:" + slice.Pass
				}
				diagnostic.StopReasons = append(diagnostic.StopReasons, reason)
				ds.Path = "inconclusive_bound_stop"
				diagnostic.Slices = append(diagnostic.Slices, ds)
				continue
			}
			conn, err := m.snapshotConn(guard)
			if err != nil {
				diagnostic.BoundStop = true
				diagnostic.GuardStop = diagnostic.GuardStop || guard.Err() != nil
				diagnostic.StopReasons = append(diagnostic.StopReasons, "passing_read_connect:"+mrError(err))
				ds.Path = "inconclusive_bound_stop"
				diagnostic.Slices = append(diagnostic.Slices, ds)
				continue
			}
			_, err = conn.Exec(guard, "set local statement_timeout = 0")
			var windows []mrRow
			var owners map[string]string
			if err == nil {
				windows, owners, err = m.passingWindows(guard, conn, f.Arm, f.Case, query, slice.Project)
			}
			var passing map[string]bool
			if err == nil {
				passing, err = m.validWindows(guard, conn, f.Arm, f.Case, query, windows, owners)
			}
			_ = conn.Close(context.Background())
			if err != nil {
				diagnostic.BoundStop = true
				diagnostic.GuardStop = diagnostic.GuardStop || guard.Err() != nil
				diagnostic.StopReasons = append(diagnostic.StopReasons, "passing_read_failed:"+mrError(err))
				ds.Path = "inconclusive_bound_stop"
				diagnostic.Slices = append(diagnostic.Slices, ds)
				continue
			}
			slice.Passing = nil
			for _, row := range windows {
				if passing[row.Project+"\x00"+row.ID] {
					slice.Passing = append(slice.Passing, row.ID)
				}
			}
			slices.Sort(slice.Passing)
			ds.Passing = slice.Passing
			ds.PassingRows = len(slice.Passing)
			if slice.Path == "read_codes" {
				ds.Path = "read_codes"
				ds.MarkStayed = slice.Marked
				diagnostic.Slices = append(diagnostic.Slices, ds)
				continue
			}
			if len(slice.Walk) >= l {
				ds.Path = "walked_complete"
				ds.MarkStayed = slice.Marked
				diagnostic.Slices = append(diagnostic.Slices, ds)
				continue
			}
			walked := map[string]bool{}
			for _, row := range slice.Walk {
				walked[row.ID] = true
			}
			for _, id := range slice.Passing {
				if !walked[id] {
					slice.Omitted = append(slice.Omitted, id)
				}
			}
			ds.Omitted = slice.Omitted
			ds.OmittedRows = len(slice.Omitted)
			diagnostic.Missing += ds.OmittedRows
			ds.MarkStayed = slice.Marked || ds.OmittedRows > 0
			diagnostic.BoundStop = true
			diagnostic.StopReasons = append(diagnostic.StopReasons, mrDiagnosticShort(len(slice.Walk), l))
			ds.Path = "inconclusive_short_walk"
			diagnostic.Slices = append(diagnostic.Slices, ds)
		}
		if diagnostic.Marked && diagnostic.Missing == 0 && len(diagnostic.StopReasons) == 0 {
			diagnostic.StopReasons = append(diagnostic.StopReasons, "mark_retained_without_omission_proof")
		}
	}
	if !diagnostic.passes() {
		f.Reason = "diagnostic_inconclusive"
		if f.Verdict == "pass" || f.Verdict == "posted" {
			f.Verdict = "no_proof"
		}
	}
	if len(diagnostic.Slices) == 0 {
		path := "inconclusive_guard_stop"
		if !diagnostic.GuardStop {
			path = "inconclusive_bound_stop"
		}
		fmt.Printf("L|%s|%s|%s|%d||||||%s\n", f.Arm.kind, f.Case.Name, f.Form, query.Pick, path)
	}
	for _, ds := range diagnostic.Slices {
		stayed := "0"
		if ds.MarkStayed {
			stayed = "1"
		}
		if diagnostic.BoundStop || diagnostic.TimedOut || diagnostic.GuardStop {
			stayed = ""
		}
		fmt.Printf("L|%s|%s|%s|%d|%d|%d|%d|%d|%s|%s\n",
			f.Arm.kind, f.Case.Name, f.Form, query.Pick, ds.Rank, ds.Copies,
			ds.WalkRows, ds.PassingRows, stayed, ds.Path)
	}
	return m.retain("diagnostic", map[string]any{
		"kind":                     f.Arm.kind,
		"case":                     f.Case,
		"form":                     f.Form,
		"query":                    query,
		"actual_copies":            actualCopies,
		"bounds":                   bounds,
		"result":                   diagnostic,
		"scan_memory_unobservable": true,
		"run":                      run,
	})
}

func (m *mrMeasure) report() error {
	verdict := "pass"
	for _, f := range m.forms {
		l, d := mrDepth(f.Arm, f.Form)
		if f.Control != "" && len(f.ControlRuns) == len(f.Queries) && f.Verdict != "posted" && f.Reason != "diagnostic_inconclusive" {
			for i, run := range f.ControlRuns {
				if f.Runs[i].marked() {
					continue
				}
				hits, k, _ := mrRecall(run, f.Exact[i])
				fmt.Printf("C|%s|%s|%s|%s|%d|%d|%d|%d|%d\n",
					f.Arm.kind, f.Case.Name, f.Form, f.Control, i+1, hits, k, len(run.Rows), run.ShortWalks)
			}
		}
		walked, exact, missing, other, planned, queriesWalked := 0, 0, 0, 0, 0, 0
		scope := map[string]bool{}
		countedSeconds := 0.0
		var zWalks, zShort, zShortWhole, zShortExact, zBound, zCodes, zCapped, zMarked int
		exactMS, maxExactMS := 0.0, 0.0
		var fullestSlice int64
		hasFullest := false
		for index, run := range f.Runs {
			countedSeconds += run.Seconds
			if len(run.WalkedProjects) > 0 {
				queriesWalked++
			}
			project := mrScopeProject(f.Case, f.Queries[index], f.Form)
			for _, slice := range m.slices[f.Arm.graph.Key] {
				if project == "" || project == slice.project {
					scope[slice.project] = true
				}
			}
			for _, slice := range run.Slices {
				ms := float64(slice.ElapsedNS) / 1e6
				if f.Case.Filter != "" {
					tCountField, tField, markField := "", "", ""
					if meaningFilteredArm(f.Arm) {
						tField = strconv.FormatInt(slice.T, 10)
						if slice.Pass == searchOutcomeOK {
							tCountField = strconv.FormatInt(slice.Count, 10)
							if !hasFullest || slice.Count > fullestSlice {
								fullestSlice, hasFullest = slice.Count, true
							}
						}
						if strings.HasPrefix(slice.Path, "walked_capped") || slice.Path == "omitted" {
							if slice.Marked {
								markField = "1"
							} else {
								markField = "0"
							}
						}
					}
					fmt.Printf("Q|%s|%s|%s|%d|%d|%d|%s|%d|||%.1f|%s|%s|%s|%s\n",
						f.Arm.kind, f.Case.Name, f.Form, index+1, m.rank[f.Arm.graph.Key][slice.Project], slice.Copies,
						slice.Path, len(slice.Walk), ms, tCountField, tField, markField, slice.Pass)
					switch slice.Path {
					case "read_exactly_bound":
						zBound++
						exactMS += ms
						maxExactMS = max(maxExactMS, ms)
					case "read_exactly_short":
						zWalks++
						zShort++
						zShortExact++
						exactMS += ms
						maxExactMS = max(maxExactMS, ms)
					case "read_codes":
						zCodes++
						exactMS += ms
						maxExactMS = max(maxExactMS, ms)
					case "walked":
						zWalks++
					case "walked_short_whole":
						zWalks++
						zShort++
						zShortWhole++
					case "walked_short_kept":
						zWalks++
						zShort++
					case "walked_capped":
						zWalks++
						zCapped++
					case "walked_capped_short_whole":
						zWalks++
						zShort++
						zShortWhole++
						zCapped++
					case "walked_capped_filter_budget":
						zWalks++
						zShort++
						zCapped++
						zMarked++
					}
				}
			}
		}
		for _, slice := range m.slices[f.Arm.graph.Key] {
			if !scope[slice.project] {
				continue
			}
			if slice.reach.State == store.MeaningReachExact {
				exact++
				continue
			}
			walked++
			if slice.reach.State == store.MeaningReachMissing {
				missing++
			} else if !m.graphOK[f.Arm.graph.Key][slice.project] {
				other++
			} else {
				planned++
			}
		}
		tField, capField := "", ""
		if meaningFilteredArm(f.Arm) && f.Case.Filter != "" {
			tField = strconv.FormatInt(f.Arm.graph.FilteredExactWindows, 10)
			capField = strconv.Itoa(f.Arm.graph.FilteredScanTuples)
		}
		if f.Verdict != "posted" || f.Reason != "" {
			ctlName := f.Control
			ctlL, ctlD, ctlEF, ctlMean, ctlLow := "", "", "", "", ""
			if f.Reason == "diagnostic_inconclusive" {
				ctlName = f.Reason
			} else if ctlName != "" {
				ctlL = strconv.Itoa(f.ControlL)
				ctlD = strconv.Itoa(f.ControlD)
				ctlEF = strconv.Itoa(min(f.ControlL, 1000))
				ctlMean = fmt.Sprintf("%.4f", f.ControlMean)
				ctlLow = fmt.Sprintf("%.2f", f.ControlLow)
			}
			fmt.Printf("K|%s|%s|%s|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%.4f|%.2f|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s\n",
				f.Arm.kind, f.Case.Name, f.Form, l, d, min(l, 1000), f.Arm.graph.ExactBound,
				walked, exact, missing, other, planned, m.defaultRows[f.Arm.graph.Key],
				f.Judged, queriesWalked, f.Mean, f.Low,
				ctlName, ctlL, ctlD, ctlEF, ctlMean, ctlLow, f.Verdict,
				tField, capField, f.TClass, f.Reason)
		}
		var markedValues []float64
		markedCount := 0
		for i, run := range f.Runs {
			if !run.marked() {
				continue
			}
			markedCount++
			if _, k, recall := mrRecall(run, f.Exact[i]); k > 0 {
				markedValues = append(markedValues, recall)
			}
		}
		if markedCount > 0 {
			mMean, mLow, _ := mrFloor(markedValues)
			fullestStr := ""
			if hasFullest {
				fullestStr = strconv.FormatInt(fullestSlice, 10)
			}
			diagControls, diagStayed, diagInconclusive := 0, 0, 0
			if f.Diagnostic != nil {
				diagControls = max(len(f.Diagnostic.Slices), 1)
				if f.Diagnostic.Missing > 0 {
					diagStayed = 1
				}
				if f.Reason == "diagnostic_inconclusive" {
					diagInconclusive = 1
				}
			}
			fmt.Printf("A|%s|%s|%s|%d|%d|%d|%s|%s|%d|%.4f|%.2f|%d|%s|%d|%d|%d\n",
				f.Arm.kind, f.Case.Name, f.Form, l, d, min(l, 1000), tField, capField,
				len(markedValues), mMean, mLow, markedCount, fullestStr, diagControls, diagStayed, diagInconclusive)
		}
		if f.Case.Filter != "" {
			fmt.Printf("Z|%s|%s|%s|%d|%d|%d|%d|%d|%.1f|%.0f|%d|%d|%d\n",
				f.Arm.kind, f.Case.Name, f.Form, zWalks, zShort, zShortWhole, zShortExact, zBound,
				exactMS/1000.0, maxExactMS, zCodes, zCapped, zMarked)
		}
		fmt.Printf("U|%s|%s|%s|%.1f|%.1f|%.1f\n", f.Arm.kind, f.Case.Name, f.Form, countedSeconds, f.ControlSeconds, f.DiagnosticSeconds)
		if err := m.retain("form", f); err != nil {
			return err
		}
	}
	for _, candidate := range []string{"no_proof", "invalid", "miss"} {
		if slices.ContainsFunc(m.forms, func(f *mrForm) bool { return f.Verdict == candidate }) {
			verdict = candidate
		}
	}
	fmt.Printf("S|%s|%s|%s|%s|%s|%s\n",
		m.settings.MaxScanTuples, m.settings.ScanMemMultiplier, m.settings.WorkMemKB,
		m.settings.MaxParallel, m.settings.MaxWorkerProcs, m.settings.MaxConnections)
	if err := m.file.Sync(); err != nil {
		return err
	}
	fmt.Println("V|" + verdict)
	return nil
}

func mrBinarySHA() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func TestMeaningRecallOnMarkedCopy(t *testing.T) {
	config, refused := mrInputs(os.LookupEnv)
	if refused != "" {
		fmt.Println("REFUSED|input|" + refused)
		// Direct exit satisfies the CLI refusal exit contract without triggering TestMain's API route census.
		os.Exit(3)
	}
	version, hashes, err := mrVersion(config.Files)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ERROR|version_bytes")
		os.Exit(2)
	}
	binarySHA, err := mrBinarySHA()
	if err != nil || (config.BinarySHA != "" && config.BinarySHA != binarySHA) {
		fmt.Fprintln(os.Stderr, "ERROR|binary_sha256")
		os.Exit(2)
	}
	start := time.Now()
	m := &mrMeasure{
		config:       config,
		version:      version,
		queries:      map[string][]mrQuery{},
		cases:        map[string][]mrCase{},
		slices:       map[string][]meaningSlice{},
		defaultRows:  map[string]int64{},
		cutAfter:     map[string]int64{},
		graphOK:      map[string]map[string]bool{},
		partition:    map[string]string{},
		rank:         map[string]map[string]int{},
		unknownValue: map[string]bool{},
		liveRows:     map[string]int64{},
		planned:      map[string]bool{},
	}
	status := func() int {
		defer m.close()
		if err := os.MkdirAll(config.Output, 0o700); err != nil {
			return 2
		}
		m.file, err = os.OpenFile(filepath.Join(config.Output, "evidence.jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return 2
		}
		m.encoder = json.NewEncoder(m.file)
		if err := m.retain("identity", map[string]any{
			"head":          config.Head,
			"main":          config.Main,
			"version":       version,
			"hashes":        hashes,
			"binary_sha256": binarySHA,
			"go_version":    runtime.Version(),
		}); err != nil {
			return 2
		}
		ctx := context.Background()
		if err := m.open(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR|copy_guard_or_connection|"+mrError(err))
			return 3
		}
		setupStarted := time.Now()
		stopped, err := m.prepare(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR|setup|"+mrError(err))
			return 3
		}
		if stopped != "" {
			fmt.Println("STOPPED|not_ready|" + stopped)
			return 4
		}
		fmt.Printf("T|setup|%.1f\n", time.Since(setupStarted).Seconds())
		fmt.Printf("M|head|%s|main|%s|multiple|%s|version|%s\n", config.Head, config.Main, config.Multiple, version)
		if err := m.measure(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR|measurement|"+mrError(err))
			return 3
		}
		if err := m.report(); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR|retained_output")
			return 3
		}
		fmt.Printf("T|total|%.1f\n", time.Since(start).Seconds())
		return 0
	}()
	fmt.Printf("E|wall_seconds|%d|exit|%d|version|%s\n", int(time.Since(start).Seconds()), status, version)
	os.Exit(status)
}
