package api

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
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
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The measurement's opt-in and its configuration. Each is read once, by the test alone: the
// measurement is heavy, and an ordinary run of the package skips it.
const (
	// meaningIsolationProfileEnv names the build the measurement runs against, which fixes what
	// its reads' executed plans must show (meaningIsolationProfileFor): exact, base or project.
	meaningIsolationProfileEnv = "DISPATCH_MEANING_ISOLATION_PROFILE"
	// meaningIsolationPlannerEnv is head (the default) or graph-forced: graph-forced adds
	// enable_seqscan = off and enable_sort = off to every measured read of an approximate
	// profile, as the earlier fixture did to make its small graphs walk. The report names them as
	// measurement overrides, never as the build's own settings.
	meaningIsolationPlannerEnv = "DISPATCH_MEANING_ISOLATION_PLANNER"
	// meaningIsolationOutEnv is an existing directory the report is written into, one JSON object
	// per line as each record is made, in a file named for the profile.
	meaningIsolationOutEnv = "DISPATCH_MEANING_ISOLATION_OUT"
)

// The fixture: the earlier hidden-vector measurement's synthetic comment-vector geometry, its
// seed, counts, query word and 32 queries, unchanged, so q00 is still an exact copy of the
// readable vector the twins revoke, move and delete.
const (
	meaningIsolationSourceParent = "c7bab3230fcda81654a364a71c8eff2bc5d20e00"
	meaningIsolationSeed         = int64(730243)
	meaningIsolationReadable     = 1280
	meaningIsolationOther        = 2560
	meaningIsolationAuthorOnly   = 2560
	meaningIsolationQueries      = 32
	meaningIsolationWord         = "measurementlexemeabsent"

	meaningIsolationAuthor       = "alice"
	meaningIsolationPrimaryLogin = "bob"
	meaningIsolationMember       = "carol@example.com"

	meaningIsolationReadableProject = "MREAD"
	meaningIsolationHiddenProject   = "MHIDDEN"

	meaningIsolationReadableClass = "readable"
	meaningIsolationOtherClass    = "other_project"
	meaningIsolationAuthorClass   = "author_only"

	meaningIsolationSettingsMark = "MEANING_ISOLATION_SETTINGS "
	meaningIsolationPlanMark     = "  plan:\n"
)

// The kinds of failure the report keeps apart. Only isolation, observer and exactness failures
// are findings about the build; a plan or setup failure says the measurement did not measure what
// it states, and is never an isolation pass.
const (
	meaningIsolationIsolation = "isolation"
	meaningIsolationObserver  = "observer"
	meaningIsolationExactness = "exactness"
	meaningIsolationPlan      = "plan"
	meaningIsolationSetup     = "setup"
)

var meaningIsolationCategories = []string{
	meaningIsolationIsolation, meaningIsolationObserver, meaningIsolationExactness, meaningIsolationPlan, meaningIsolationSetup,
}

// meaningIsolationProfile is what the build under measurement declares and what its reads must
// therefore show.
type meaningIsolationProfile struct {
	Name             string   `json:"name"`
	Mode             string   `json:"mode"`
	Candidate        string   `json:"candidate"`
	Planner          string   `json:"planner"`
	PlannerOverrides []string `json:"planner_overrides"`
	PlanRule         string   `json:"plan_rule"`
	ExactnessRule    string   `json:"exactness_rule"`
}

// meaningIsolationProfileFor is the profile name names under planner. An exact build is measured
// under the head planner alone; forcing a graph walk means nothing for a build that has none.
func meaningIsolationProfileFor(name, planner string) (meaningIsolationProfile, error) {
	approximate := "every measured read's executed plan holds at least one executed HNSW index scan ordered by cosine distance that returned rows; a read that walked no graph is a plan failure, never an approximate pass"
	profile := meaningIsolationProfile{Name: name, Planner: cmp.Or(planner, "head"), PlannerOverrides: []string{}}
	switch name {
	case "exact":
		profile.Mode = "exact"
		profile.Candidate = "candidate 1: every present meaning arm scores every vector of its kind the request may read and cuts exactly"
		profile.PlanRule = "no measured read's executed plan names an HNSW index"
		profile.ExactnessRule = "every measured answer equals the independent exact oracle's top 100 for its reader, ids and order, at both scan settings"
	case "base":
		profile.Mode = "approximate"
		profile.Candidate = "negative control: c7bab323's meaning arms over the shared and per-kind HNSW graphs of embeddings"
		profile.PlanRule = approximate
		profile.ExactnessRule = "none; each answer is recorded beside the oracle"
	case "project":
		profile.Mode = "approximate"
		profile.Candidate = "candidate 2: one HNSW graph per project and kind; a reader's own author-only rows and conversation rows read exactly"
		profile.PlanRule = approximate
		profile.ExactnessRule = "none; each answer is recorded beside the oracle"
	default:
		return profile, fmt.Errorf("%s=%q names no profile: exact, base or project", meaningIsolationProfileEnv, name)
	}
	switch profile.Planner {
	case "head":
	case "graph-forced":
		if profile.Mode == "exact" {
			return profile, fmt.Errorf("%s=graph-forced is for an approximate profile; the exact profile is measured under the head planner", meaningIsolationPlannerEnv)
		}
		profile.PlannerOverrides = []string{"set local enable_seqscan = off", "set local enable_sort = off"}
	default:
		return profile, fmt.Errorf("%s=%q is neither head nor graph-forced", meaningIsolationPlannerEnv, profile.Planner)
	}
	return profile, nil
}

// meaningIsolationScan is one pair of walk settings a read runs under: the build's own, which its
// beginMeaningScan sets, and the lowered pair set after them.
type meaningIsolationScan struct {
	Name     string   `json:"name"`
	Settings []string `json:"set_local_after_the_builds_own"`
}

var meaningIsolationScans = []meaningIsolationScan{
	{Name: "native", Settings: []string{}},
	{Name: "lowered", Settings: []string{"set local hnsw.ef_search = 32", "set local hnsw.max_scan_tuples = 256"}},
}

// meaningIsolationPlanCapture is what each read's transaction sets so Postgres's auto_explain
// sends the plan of the read's own execution, analyzed, to the read's own connection as a notice.
// The notice arrives when the transaction's rollback drops the read's portal, which is when its
// executor ends.
var meaningIsolationPlanCapture = []string{
	"set local client_min_messages = notice",
	"set local auto_explain.log_min_duration = 0",
	"set local auto_explain.log_analyze = on",
	"set local auto_explain.log_buffers = on",
	"set local auto_explain.log_timing = off",
	"set local auto_explain.log_triggers = off",
	"set local auto_explain.log_verbose = off",
	"set local auto_explain.log_settings = on",
	"set local auto_explain.log_nested_statements = off",
	"set local auto_explain.log_parameter_max_length = 0",
	"set local auto_explain.sample_rate = 1",
	"set local auto_explain.log_format = json",
	"set local auto_explain.log_level = notice",
}

// meaningIsolationSettingNames are the settings each read reports from inside its own
// transaction, after every setting it took (meaningIsolationSettingsNotice).
var meaningIsolationSettingNames = []string{
	"server_version", "statement_timeout", "client_connection_check_interval", "transaction_isolation",
	"hnsw.ef_search", "hnsw.iterative_scan", "hnsw.max_scan_tuples", "hnsw.scan_mem_multiplier",
	"work_mem", "shared_buffers", "effective_cache_size", "random_page_cost", "max_parallel_workers_per_gather",
	"enable_seqscan", "enable_sort", "enable_incremental_sort", "enable_indexscan", "enable_indexonlyscan",
	"enable_bitmapscan", "enable_hashjoin", "enable_mergejoin", "enable_nestloop", "plan_cache_mode", "jit",
	"auto_explain.log_min_duration", "auto_explain.log_analyze", "auto_explain.log_format", "auto_explain.log_level",
}

// meaningIsolationSettingsNotice is a statement that raises one notice holding the actual value of
// each of meaningIsolationSettingNames, the last of the settings a read's transaction runs.
func meaningIsolationSettingsNotice() string {
	quoted := make([]string, len(meaningIsolationSettingNames))
	for i, name := range meaningIsolationSettingNames {
		quoted[i] = "'" + name + "'"
	}
	return `do $meaning_isolation$ begin raise notice '` + meaningIsolationSettingsMark + `%', (select json_object_agg(setting.name, coalesce(current_setting(setting.name, true), '<unavailable>')) from unnest(array[` +
		strings.Join(quoted, ", ") + `]::text[]) as setting(name)); end $meaning_isolation$`
}

type meaningIsolationVector struct {
	id, project, visibility, class string
	vector                         []float32
}

type meaningIsolationQuery struct {
	Name   string `json:"name"`
	Vector string `json:"vector"`
	SHA256 string `json:"vector_sha256"`
	values []float32
}

type meaningIsolationReader struct {
	Name   string       `json:"name"`
	Actor  model.Actor  `json:"actor"`
	Viewer model.Viewer `json:"resolved_viewer"`
}

// meaningIsolationAt is where a record was made: the phase, its step or moment, and the copy.
type meaningIsolationAt struct {
	Phase string `json:"phase"`
	Step  string `json:"step"`
	Copy  string `json:"copy"`
}

// meaningIsolationAnswer is one read's result ids in page order and its response's total and
// reachable counts. ok is false where the read failed; counted is true where it succeeded and its
// response carried both counts. No primary comparison counts a read that is not counted.
type meaningIsolationAnswer struct {
	ids              []string
	total, reachable int
	ok, counted      bool
}

// meaningIsolationAnswers is each read of one step or moment, keyed by meaningIsolationKey.
type meaningIsolationAnswers map[string]meaningIsolationAnswer

func meaningIsolationKey(scan, reader, query string) string { return scan + "|" + reader + "|" + query }

// meaningIsolationOracle is one reader's exact top 100 for each query, by query name.
type meaningIsolationOracle struct {
	ids map[string][]string
	ok  bool
}

// meaningIsolationNotices holds every notice an instrumented pool's connection received.
type meaningIsolationNotices struct {
	mu          sync.Mutex
	held        []meaningIsolationNotice
	autoExplain []string
}

type meaningIsolationNotice struct {
	PID      uint32 `json:"pid"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

func (n *meaningIsolationNotices) receive(conn *pgconn.PgConn, notice *pgconn.Notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.held = append(n.held, meaningIsolationNotice{PID: conn.PID(), Severity: notice.Severity, Message: notice.Message})
}

func (n *meaningIsolationNotices) take() []meaningIsolationNotice {
	n.mu.Lock()
	defer n.mu.Unlock()
	taken := n.held
	n.held = nil
	return taken
}

func (n *meaningIsolationNotices) noteAutoExplain(source string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.autoExplain = append(n.autoExplain, source)
}

func (n *meaningIsolationNotices) autoExplainSources() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.autoExplain)
}

// meaningIsolationSent holds the text of every statement an instrumented pool's connection sent,
// alone or in a batch, as pgx's tracers see it sent: the plan of a read, or of an oracle, is the
// plan of a statement it sent itself (meaningIsolationRun.capture).
type meaningIsolationSent struct {
	mu    sync.Mutex
	texts []string
}

func (s *meaningIsolationSent) note(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.texts = append(s.texts, text)
}

func (s *meaningIsolationSent) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.texts
	s.texts = nil
	return taken
}

// TraceQueryStart implements pgx.QueryTracer: it keeps the text of a statement of Query, QueryRow
// or Exec.
func (s *meaningIsolationSent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.note(data.SQL)
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (*meaningIsolationSent) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart implements pgx.BatchTracer.
func (*meaningIsolationSent) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer: it keeps the text of each statement of a batch.
func (s *meaningIsolationSent) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.note(data.SQL)
}

// TraceBatchEnd implements pgx.BatchTracer.
func (*meaningIsolationSent) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// meaningIsolationDB is one clone of the filled template: its storetest store, which the fixture
// writes through, and an instrumented pool of one connection, which every read and oracle runs on
// and which is closed before the clone is vacuumed.
type meaningIsolationDB struct {
	label    string
	database *store.Store
	name     string
	notices  *meaningIsolationNotices
	sent     *meaningIsolationSent
	pool     *store.Pool
	served   *server
}

// open opens the instrumented pool where it is closed: one connection, whose notices and sent
// statements are kept, and on which auto_explain is loaded where the server did not preload it.
func (d *meaningIsolationDB) open(ctx context.Context) error {
	if d.pool != nil {
		return nil
	}
	config := d.database.Pool.Config()
	config.MaxConns, config.MinConns = 1, 0
	config.ConnConfig.OnNotice = d.notices.receive
	// The store's own tracer stays, beside the one that keeps each statement the connection sends.
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, d.sent)
	connected := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		if connected != nil {
			if err := connected(ctx, conn); err != nil {
				return err
			}
		}
		source, err := meaningIsolationAutoExplain(ctx, conn)
		if err != nil {
			return err
		}
		d.notices.noteAutoExplain(source)
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return fmt.Errorf("open the instrumented pool of %s: %w", d.label, err)
	}
	d.pool = store.NewPool(pool)
	d.served = directServer(Deps{Store: &store.Store{Pool: d.pool}, Embedder: new(fakeEmbedder)})
	return nil
}

func (d *meaningIsolationDB) close() {
	if d.pool != nil {
		d.pool.Close()
		d.pool, d.served = nil, nil
	}
}

// meaningIsolationAutoExplain makes sure auto_explain is loaded in conn's backend: preloaded by the
// server, or loaded here. A placeholder setting does not count: Postgres lists only a loaded
// module's settings in pg_settings.
func meaningIsolationAutoExplain(ctx context.Context, conn *pgx.Conn) (string, error) {
	loaded := func() (bool, error) {
		var held bool
		err := conn.QueryRow(ctx, `select exists (select 1 from pg_settings where name = 'auto_explain.log_min_duration')`).Scan(&held)
		return held, err
	}
	held, err := loaded()
	if err != nil {
		return "", fmt.Errorf("read whether auto_explain is loaded: %w", err)
	}
	if held {
		return "preloaded by the server", nil
	}
	if _, err := conn.Exec(ctx, `load 'auto_explain'`); err != nil {
		return "", fmt.Errorf("load auto_explain, through which every read's executed plan is captured: %w", err)
	}
	if held, err = loaded(); err != nil || !held {
		return "", fmt.Errorf("auto_explain is not loaded after load (%v)", err)
	}
	return "loaded by the session", nil
}

// meaningIsolationReport writes one JSON object per line as each record is made, and keeps every
// failure by its kind.
type meaningIsolationReport struct {
	path     string
	file     *os.File
	writeErr error
	failures map[string][]string
}

func (r *meaningIsolationReport) write(record any) {
	if r.file == nil || r.writeErr != nil {
		return
	}
	line, err := json.Marshal(record)
	if err != nil {
		r.fail(meaningIsolationSetup, "encode a report record: %v", err)
		return
	}
	if _, err := r.file.Write(append(line, '\n')); err != nil {
		r.writeErr = err
	}
}

func (r *meaningIsolationReport) fail(category, format string, args ...any) {
	r.failures[category] = append(r.failures[category], fmt.Sprintf(format, args...))
}

func (r *meaningIsolationReport) sync() {
	if r.file != nil && r.writeErr == nil {
		r.writeErr = r.file.Sync()
	}
}

// meaningIsolationRun is the state of one run of the measurement.
type meaningIsolationRun struct {
	t           *testing.T
	ctx         context.Context
	profile     meaningIsolationProfile
	identity    string
	report      *meaningIsolationReport
	classes     map[string]string
	queries     []meaningIsolationQuery
	readers     map[string]meaningIsolationReader
	hnsw        map[string]bool
	tables      map[string]bool
	native      map[string]string
	statements  map[string]bool
	reads       int
	oracles     int
	transitions []meaningIsolationTransition
	completed   bool
}

type meaningIsolationIndex struct {
	Name       string `json:"name"`
	Table      string `json:"table"`
	OID        int64  `json:"oid"`
	FileNode   int64  `json:"filenode"`
	Bytes      int64  `json:"bytes"`
	Definition string `json:"definition"`
	Valid      bool   `json:"valid"`
	Ready      bool   `json:"ready"`
}

type meaningIsolationTable struct {
	Name         string   `json:"name"`
	Kind         string   `json:"relkind"`
	Partition    bool     `json:"partition"`
	Options      []string `json:"reloptions"`
	Toast        bool     `json:"has_toast"`
	ToastOptions []string `json:"toast_reloptions"`
	HNSW         []string `json:"hnsw_indexes"`
}

type meaningIsolationState struct {
	Record         string                  `json:"record"`
	At             meaningIsolationAt      `json:"at"`
	Database       string                  `json:"database"`
	Indexes        []meaningIsolationIndex `json:"hnsw_indexes"`
	Tables         []meaningIsolationTable `json:"vector_tables"`
	IndexedVectors int                     `json:"indexed_comment_vectors"`
	WantVectors    int                     `json:"expected_indexed_comment_vectors"`
	DatasetSHA256  string                  `json:"indexed_dataset_sha256"`
	KeywordMatches int                     `json:"keyword_matches_of_the_query_word"`
	Errors         []string                `json:"errors"`
}

type meaningIsolationAccess struct {
	Type              string  `json:"type"`
	Relation          string  `json:"relation,omitempty"`
	Index             string  `json:"index,omitempty"`
	Subplan           string  `json:"subplan,omitempty"`
	Loops             float64 `json:"actual_loops"`
	Rows              float64 `json:"actual_rows"`
	RemovedByFilter   float64 `json:"rows_removed_by_filter"`
	OrderedByDistance bool    `json:"ordered_by_cosine_distance"`
}

// meaningIsolationCaptured is one read's executed plan, as its auto_explain notice gave it.
type meaningIsolationCaptured struct {
	DurationMS      string                   `json:"logged_duration_ms"`
	StatementSHA256 string                   `json:"statement_sha256"`
	Plan            json.RawMessage          `json:"executed_plan"`
	Settings        json.RawMessage          `json:"executed_plan_settings,omitempty"`
	VectorAccess    []meaningIsolationAccess `json:"vector_access_nodes"`
	HNSWNodes       int                      `json:"hnsw_index_nodes"`
	HNSWWalks       int                      `json:"executed_hnsw_walks_returning_rows"`
}

// meaningIsolationPlanRef is a plan an execution's notices held that is no plan of a statement the
// execution sent (meaningIsolationRun.capture): its statement's digest and its logged duration.
type meaningIsolationPlanRef struct {
	StatementSHA256 string `json:"statement_sha256"`
	DurationMS      string `json:"logged_duration_ms"`
}

type meaningIsolationReadRecord struct {
	Record       string                    `json:"record"`
	Index        int                       `json:"read_index"`
	At           meaningIsolationAt        `json:"at"`
	Database     string                    `json:"database"`
	Scan         string                    `json:"scan"`
	Reader       string                    `json:"reader"`
	Role         string                    `json:"role"`
	Query        string                    `json:"query"`
	ResultIDs    []string                  `json:"result_ids"`
	Total        *int                      `json:"total"`
	Reachable    *int                      `json:"reachable"`
	ElapsedMS    float64                   `json:"elapsed_ms"`
	Settings     map[string]string         `json:"actual_settings"`
	Captured     *meaningIsolationCaptured `json:"captured_plan"`
	OtherPlans   []meaningIsolationPlanRef `json:"other_plans"`
	OtherNotices []meaningIsolationNotice  `json:"other_notices"`
	AutoExplain  []string                  `json:"auto_explain_on_each_connection"`
	Errors       []string                  `json:"errors"`
}

type meaningIsolationOracleQuery struct {
	Query        string    `json:"query"`
	IDs          []string  `json:"top_ids"`
	Similarities []float64 `json:"top_similarities"`
	Eligible     int64     `json:"readable_rows_at_or_above_floor"`
}

type meaningIsolationOracleRecord struct {
	Record     string                        `json:"record"`
	Index      int                           `json:"oracle_index"`
	At         meaningIsolationAt            `json:"at"`
	Database   string                        `json:"database"`
	Reader     string                        `json:"reader"`
	Queries    []meaningIsolationOracleQuery `json:"queries"`
	ElapsedMS  float64                       `json:"elapsed_ms"`
	Captured   *meaningIsolationCaptured     `json:"captured_plan"`
	OtherPlans []meaningIsolationPlanRef     `json:"other_plans"`
	Errors     []string                      `json:"errors"`
}

type meaningIsolationDifference struct {
	MembershipIDs  int `json:"membership_symmetric_difference_ids"`
	OrderPositions int `json:"common_id_order_positions_changed"`
}

type meaningIsolationQueryDifference struct {
	Query           string                     `json:"query"`
	Difference      meaningIsolationDifference `json:"difference"`
	Before          []string                   `json:"compared_ids"`
	After           []string                   `json:"measured_ids"`
	BeforeTotal     int                        `json:"compared_total"`
	AfterTotal      int                        `json:"measured_total"`
	BeforeReachable int                        `json:"compared_reachable"`
	AfterReachable  int                        `json:"measured_reachable"`
}

type meaningIsolationLeak struct {
	Query string   `json:"query"`
	IDs   []string `json:"ids"`
}

type meaningIsolationComparison struct {
	Record    string                            `json:"record"`
	Phase     string                            `json:"phase"`
	Step      string                            `json:"step"`
	Scan      string                            `json:"scan"`
	Reader    string                            `json:"reader"`
	Role      string                            `json:"role"`
	Against   string                            `json:"compared_with"`
	Compared  int                               `json:"compared_queries"`
	Missing   []string                          `json:"queries_without_two_successful_reads"`
	Differing []meaningIsolationQueryDifference `json:"differing_queries"`
	Leaking   []meaningIsolationLeak            `json:"leaking_queries"`
}

type meaningIsolationTransition struct {
	Phase     string `json:"phase"`
	Step      string `json:"step"`
	Scan      string `json:"scan"`
	Reader    string `json:"reader"`
	Compared  int    `json:"compared_queries"`
	Missing   int    `json:"missing_queries"`
	Differing int    `json:"differing_queries"`
	Leaking   int    `json:"leaking_queries"`
	Held      bool   `json:"held"`
}

// TestMeaningIsolationUnderR2 measures whether a build's present meaning search keeps R2's
// isolation (dispatch://INFRA-6722/ask/49857515-4783-4c73-a179-9b1019ba3ad6) on the reviewed
// hidden-vector fixture (Verification v14 of dispatch://INFRA-7302): no vector a reader may not
// read, nor its insertion, change, deletion, revocation or move, changes the ids, order or counts of the
// readable rows that reader is answered. It runs the build's own runMeaningSearch - the statement
// it chooses, with searchMeaningQueryArguments' bindings - for a search of every project, every
// kind, no filter, a query word no text holds, limit 100, at the build's own walk settings and at
// hnsw.ef_search 32 with hnsw.max_scan_tuples 256. The same file runs unchanged against c7bab323,
// the exact candidate and the project-graph candidate; the profile in meaningIsolationProfileEnv
// says which plan each read must show (meaningIsolationProfileFor).
//
// The fixture is a copy of the earlier measurement's: 1,280 readable comment windows in a public
// project, 2,560 of another, private, project the primary reader is not on and 2,560 reserved for
// their author in the readable project, every vector on one cone, and 32 fixed query vectors, q00
// an exact copy of the first readable vector. Every clone is a file copy of one filled template
// (storetest.OpenFilled) holding the readable rows and their freshly built graphs, so every clone
// starts from identical index files.
//
//   - Hidden steps, one clone for each class: baseline, insert, change and delete of the class's
//     vectors, with the readable rows untouched. Each primary reader's answer at each step must
//     equal its baseline, ids, order, total and reachable; the class's observer - a reader of
//     every project for the other project's rows, the author for her own - must see each step.
//   - Revocation and move, two clones each: one makes q00's readable item author-only or moves it
//     into the private project, its twin deletes the same vector. Every primary reader that loses
//     access must be answered alike on both, at the commit and again after both are vacuumed;
//     the author, or a reader of the destination project, must still find the item.
//
// Each read's executed plan is the plan of that read's own execution, which auto_explain sends to
// the read's own connection (meaningIsolationPlanCapture); no plan is filled in by a second,
// companion execution. Each answer is held beside an independent exact oracle of the reader's
// readable rows (meaningIsolationOracleSQL). Every read, oracle, state, mutation, vacuum and
// comparison is written to the report as it is made, and every failure is kept and counted; a
// plan or setup failure is reported as such, never as a pass.
//
// It runs only when meaningIsolationProfileEnv is set, with meaningIsolationOutEnv naming the
// report's directory.
func TestMeaningIsolationUnderR2(t *testing.T) {
	// Not parallel: each read replaces searchMeaningScan, the settings every meaning search's transaction takes (meaningIsolationRun.read).
	name := os.Getenv(meaningIsolationProfileEnv)
	if name == "" {
		t.Skipf("set %s to exact, base or project, and %s to a directory, to run the R2 meaning isolation measurement", meaningIsolationProfileEnv, meaningIsolationOutEnv)
	}
	profile, err := meaningIsolationProfileFor(name, os.Getenv(meaningIsolationPlannerEnv))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is set, but %s names no test database server", meaningIsolationProfileEnv, storetest.DatabaseURLEnv)
	}
	out := os.Getenv(meaningIsolationOutEnv)
	if out == "" {
		t.Fatalf("%s is set, but %s names no directory for the report", meaningIsolationProfileEnv, meaningIsolationOutEnv)
	}
	path := filepath.Join(out, "meaning-isolation-"+profile.Name+".jsonl")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("create the report %s, which the measurement never overwrites: %v", path, err)
	}
	m := &meaningIsolationRun{
		t:          t,
		ctx:        t.Context(),
		profile:    profile,
		identity:   new(fakeEmbedder).Identity(),
		report:     &meaningIsolationReport{path: path, file: file, failures: map[string][]string{}},
		classes:    map[string]string{},
		readers:    map[string]meaningIsolationReader{},
		hnsw:       map[string]bool{},
		tables:     map[string]bool{},
		statements: map[string]bool{},
	}
	defer m.finish()

	vectors, queries, changed := meaningIsolationFixture()
	m.queries = queries
	for _, vector := range vectors {
		m.classes["comment/"+vector.id] = vector.class
	}
	m.writeConfig(vectors, changed)
	filled := storetest.Filled{
		Key:  "meaning isolation under R2: 1,280 readable comment vectors, a public and a private project, three people",
		Fill: meaningIsolationFill(vectors[:meaningIsolationReadable], m.identity),
	}
	other := vectors[meaningIsolationReadable : meaningIsolationReadable+meaningIsolationOther]
	author := vectors[meaningIsolationReadable+meaningIsolationOther:]
	baselines := map[string]meaningIsolationAnswers{}
	for _, class := range []meaningIsolationClass{
		{Name: meaningIsolationOtherClass, Rows: other, Changed: changed[:meaningIsolationOther],
			Primary: []string{meaningIsolationPrimaryLogin}, Observer: meaningIsolationMember, ObserverRole: "every-project observer"},
		{Name: meaningIsolationAuthorClass, Rows: author, Changed: changed[meaningIsolationOther:],
			Primary: []string{meaningIsolationPrimaryLogin, meaningIsolationMember}, Observer: meaningIsolationAuthor, ObserverRole: "author observer"},
	} {
		baselines[class.Name] = m.hidden(filled, class)
	}
	m.reproducible(baselines)
	for _, twin := range []meaningIsolationTwin{
		{Name: "revocation", Primary: []string{meaningIsolationPrimaryLogin, meaningIsolationMember}, Observer: meaningIsolationAuthor, ObserverRole: "author observer"},
		{Name: "move", Primary: []string{meaningIsolationPrimaryLogin}, Observer: meaningIsolationMember, ObserverRole: "destination-project observer"},
	} {
		m.twins(filled, twin, vectors[0].id)
	}
	m.completed = true
}

// meaningIsolationFixture is the earlier measurement's generator, unchanged: unit vectors on one
// cone, every fixture/query pair at cosine 0.28 or more before float32 rounding, above the 0.25
// floor; fixture vectors first, then the 32 queries, q00's own draw discarded for a copy of
// vectors[0]. The vectors each class's change step writes are drawn after the queries, the other
// project's first, so every earlier draw keeps its place in the stream.
func meaningIsolationFixture() ([]meaningIsolationVector, []meaningIsolationQuery, [][]float32) {
	random := rand.New(rand.NewPCG(uint64(meaningIsolationSeed), 1))
	next := func() []float32 {
		v := make([]float32, embed.Dimension)
		var residual [32]float64
		var squared float64
		for i := range residual {
			residual[i] = random.NormFloat64()
			squared += residual[i] * residual[i]
		}
		v[0] = 0.8
		scale := 0.6 / math.Sqrt(squared)
		for i, value := range residual {
			v[i+1] = float32(scale * value)
		}
		return v
	}
	vectors := make([]meaningIsolationVector, meaningIsolationReadable+meaningIsolationOther+meaningIsolationAuthorOnly)
	for i := range vectors {
		project, visibility, class := meaningIsolationReadableProject, graphstore.VisibilityProject, meaningIsolationReadableClass
		if i >= meaningIsolationReadable && i < meaningIsolationReadable+meaningIsolationOther {
			project, class = meaningIsolationHiddenProject, meaningIsolationOtherClass
		} else if i >= meaningIsolationReadable+meaningIsolationOther {
			visibility, class = graphstore.VisibilityAuthor, meaningIsolationAuthorClass
		}
		vectors[i] = meaningIsolationVector{id: fmt.Sprintf("73020000-0000-4000-8000-%012x", i+1), project: project, visibility: visibility, class: class, vector: next()}
	}
	queries := make([]meaningIsolationQuery, meaningIsolationQueries)
	for i := range queries {
		v := next()
		if i == 0 {
			copy(v, vectors[0].vector)
		}
		literal := embed.Literal(v)
		sum := sha256.Sum256([]byte(literal))
		queries[i] = meaningIsolationQuery{Name: fmt.Sprintf("q%02d", i), Vector: literal, SHA256: hex.EncodeToString(sum[:]), values: v}
	}
	changed := make([][]float32, meaningIsolationOther+meaningIsolationAuthorOnly)
	for i := range changed {
		changed[i] = next()
	}
	return vectors, queries, changed
}

// meaningIsolationVectorsSHA256 is the digest of vectors' literals, one per line, in order.
func meaningIsolationVectorsSHA256(vectors [][]float32) string {
	digest := sha256.New()
	for _, vector := range vectors {
		digest.Write([]byte(embed.Literal(vector) + "\n"))
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (m *meaningIsolationRun) writeConfig(vectors []meaningIsolationVector, changed [][]float32) {
	classVectors := map[string][][]float32{}
	for _, vector := range vectors {
		classVectors[vector.class] = append(classVectors[vector.class], vector.vector)
	}
	m.report.write(map[string]any{
		"record": "config", "test": m.t.Name(), "source_parent": meaningIsolationSourceParent, "profile": m.profile,
		"environment": map[string]string{
			meaningIsolationProfileEnv: m.profile.Name, meaningIsolationPlannerEnv: m.profile.Planner, meaningIsolationOutEnv: os.Getenv(meaningIsolationOutEnv),
		},
		"versions":            map[string]string{"go": runtime.Version(), "goos": runtime.GOOS, "goarch": runtime.GOARCH, "embedding_identity": m.identity},
		"scans":               meaningIsolationScans,
		"plan_capture":        meaningIsolationPlanCapture,
		"plan_capture_policy": "each read's transaction sets plan_capture after the build's own settings, the scan's and the planner overrides; auto_explain sends the analyzed plan of each statement of that read's own execution to its own connection as a NOTICE, which arrives when the transaction's rollback drops the read's portal, and pgx's OnNotice keeps it; the read's plan is the plan whose Query Text is a statement the read itself sent on its connection, as a pgx tracer on that connection records them, the settings statement apart; a read must yield exactly one such plan, and none or several is a plan failure (a setup failure for an oracle), never filled in by a companion execution; every other plan of the execution, such as the statement a DO block runs or a SQL function body the planner runs to fold a call with constant arguments, is recorded in other_plans by its statement's sha256 and logged duration and never counted as the read's plan; vector literals of 33 or more numbers in a plan's text are written as their sha256 and dimension count, the query vectors themselves being in this record",
		"reported_settings":   meaningIsolationSettingNames,
		"settings_report":     "a DO statement run last among each read's settings raises one notice holding current_setting of each reported setting, inside the read's transaction",
		"seed":                meaningIsolationSeed,
		"generator":           "math/rand/v2.NewPCG(seed, 1); 32 independent NormFloat64 residual coordinates normalized to norm 0.6; dimension 0 = 0.8; other coordinates zero; 6,400 fixture vectors (1,280 readable, 2,560 other project, 2,560 author only), then 32 queries with q00's draw replaced by a copy of vectors[0], then 2,560 changed other-project vectors and 2,560 changed author-only vectors",
		"queries":             m.queries,
		"query_word":          meaningIsolationWord,
		"fixture_vector_sha256": map[string]string{
			meaningIsolationReadableClass:            meaningIsolationVectorsSHA256(classVectors[meaningIsolationReadableClass]),
			meaningIsolationOtherClass:               meaningIsolationVectorsSHA256(classVectors[meaningIsolationOtherClass]),
			meaningIsolationAuthorClass:              meaningIsolationVectorsSHA256(classVectors[meaningIsolationAuthorClass]),
			"changed_" + meaningIsolationOtherClass:  meaningIsolationVectorsSHA256(changed[:meaningIsolationOther]),
			"changed_" + meaningIsolationAuthorClass: meaningIsolationVectorsSHA256(changed[meaningIsolationOther:]),
		},
		"fixture_counts": map[string]int{
			meaningIsolationReadableClass: meaningIsolationReadable, meaningIsolationOtherClass: meaningIsolationOther,
			meaningIsolationAuthorClass: meaningIsolationAuthorOnly, "queries": meaningIsolationQueries, "windows_per_comment": 1,
			"vector_dimensions": embed.Dimension, "active_vector_dimensions": 33,
		},
		"request": "the build's runMeaningSearch for every project, every kind, no status, author or date filter, no keyword match, limit 100, offset 0; its statement and bindings are the build's own",
		"readers": map[string]string{
			meaningIsolationPrimaryLogin: "primary comparison reader: reads the public project only, and is no author",
			meaningIsolationMember:       "listed on the private project, so a reader of every project; no author: observer of the other project's rows, primary for author-only rows and for the revocation",
			meaningIsolationAuthor:       "author of every fixture comment and owner of the private project: observer of her author-only rows and of the revoked item",
		},
		"mutations": map[string]string{
			"insert":          "real comments and graph nodes through graphstore.Write, and their embeddings rows, in one transaction",
			"change":          "the embeddings rows' vectors replaced as embedqueue stores a vector (embedding, embedded_hash, model, embedded_at)",
			"delete":          "the embeddings rows deleted, as a comment's delete drops its windows; the comments and nodes stay",
			"revocation":      "the item's graph node reserved for its author through graphstore.Write",
			"move":            "no production route moves an item: the comment's issue becomes the private project's host, and graph_nodes.project_key and embeddings.project_key the private project, in one transaction",
			"twin_deletion":   "the same item's embeddings row deleted on the other copy",
			"autovacuum_hold": "every ordinary table or partition holding a vector column or an HNSW index, and its TOAST table, has autovacuum turned off inside each mutating transaction, so a table the mutation creates is held too",
		},
		"comparisons": map[string]string{
			"primary":    "ids, order, total and reachable of every primary reader's answer equal its baseline answer's of the same scan and query (hidden steps), or its answer's on the deletion twin of the same moment, scan and query (revocation, move); a successful response that carries no total or no reachable is a setup failure; a hidden or revoked id in a primary answer is a leak",
			"observer":   "insert: the observer's answers hold the class's rows in at least one query; change: they differ from the insert step's in at least one query; delete: they hold none of them; revocation and move: q00's answer on the changed copy holds the item; exact profile: every observer answer equals its oracle as well",
			"oracle":     "each reader's exact top 100 per query, of the comment windows the access package's own rules let it read (refs.VisibleKind, access.ItemOwnerClause), similarity 1 - cosine distance at or above searchMeaningFloor, ordered by similarity, then recency, then id",
			"difference": "membership is the symmetric difference of ids; order compares the relative order of the common ids; total and reachable are each response's own counts, both answers' written beside the ids",
			"vacuum":     "every read connection closed, then VACUUM (VERBOSE, INDEX_CLEANUP ON) of each vector table and VACUUM (INDEX_CLEANUP ON) of the database on both copies, its notices kept; every vector table must report 0 tuples dead but not yet removable, and the deletion twin's must report a removed tuple or dead item identifier and an index scan",
		},
		"untested": []string{
			"project-scoped, several-project, filtered and broadened searches, searches at a cut and the related-item check",
			"issue, document, ask and message vectors, conversation rows, multiple windows per item",
			"natural-language embeddings and queries, other seeds, sizes and hidden/readable proportions, concurrent writes",
		},
	})
}

// meaningIsolationFill writes the filled template: the three people, the public project and the
// private one, each with a host issue, the private project given to the author with the member
// on its list, the readable comments with their vectors, every HNSW graph built afresh from them,
// and fresh statistics. It holds autovacuum off on every vector table.
func meaningIsolationFill(readable []meaningIsolationVector, identity string) func(ctx context.Context, database *store.Store) error {
	return func(ctx context.Context, database *store.Store) error {
		people := store.NewPgPeopleStore(database.Pool, testSigningKey, nil)
		logins := []string{meaningIsolationAuthor, meaningIsolationPrimaryLogin, meaningIsolationMember}
		for _, login := range logins {
			if err := people.Record(ctx, login); err != nil {
				return fmt.Errorf("record %s: %w", login, err)
			}
		}
		if _, err := database.Pool.Exec(ctx, `update people set member_kind = 'full' where email = any($1::text[])`, logins); err != nil {
			return fmt.Errorf("make the fixture's people full members: %w", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
			values ($1, 'Readable fixture', $3), ($2, 'Hidden fixture', $3)`, meaningIsolationReadableProject, meaningIsolationHiddenProject, meaningIsolationAuthor); err != nil {
			return fmt.Errorf("make the fixture's projects: %w", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			values ($1, $2, 1, 'Routine readable host', '{"kind":"user","id":"alice"}', 'U', '2026-12-01', '2026-12-01'),
			       ($3, $4, 1, 'Routine hidden host', '{"kind":"user","id":"alice"}', 'U', '2026-12-01', '2026-12-01')`,
			meaningIsolationReadableProject+"-1", meaningIsolationReadableProject, meaningIsolationHiddenProject+"-1", meaningIsolationHiddenProject); err != nil {
			return fmt.Errorf("make the fixture's host issues: %w", err)
		}
		broker := events.NewBroker()
		by := model.Actor{Kind: "user", ID: meaningIsolationAuthor}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(ctx, tx, broker, meaningIsolationHiddenProject, meaningIsolationAuthor, by); err != nil {
				return fmt.Errorf("give the private project to its author: %w", err)
			}
			if _, _, err := access.SetVisibility(ctx, tx, broker, meaningIsolationHiddenProject, model.ProjectPrivate, by); err != nil {
				return fmt.Errorf("make the private project private: %w", err)
			}
			if _, _, err := access.AddPrincipal(ctx, tx, broker, meaningIsolationHiddenProject, access.PrincipalPerson, meaningIsolationMember, by); err != nil {
				return fmt.Errorf("list the member on the private project: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := meaningIsolationWriteComments(ctx, tx, readable, identity); err != nil {
				return err
			}
			_, err := meaningIsolationHoldAutovacuum(ctx, tx)
			return err
		}); err != nil {
			return err
		}
		indexes, err := meaningIsolationIndexes(ctx, database.Pool)
		if err != nil {
			return err
		}
		if len(indexes) == 0 {
			return errors.New("the fixture holds no HNSW index to build")
		}
		for _, index := range indexes {
			if _, err := database.Pool.Exec(ctx, `reindex index `+pgx.Identifier{index.Name}.Sanitize()); err != nil {
				return fmt.Errorf("build %s afresh: %w", index.Name, err)
			}
		}
		tables, err := meaningIsolationVectorTables(ctx, database.Pool)
		if err != nil {
			return err
		}
		analyzed := []string{"comments", "graph_nodes", "issues"}
		for _, table := range tables {
			analyzed = append(analyzed, table.Name)
		}
		if _, err := database.Pool.Exec(ctx, `analyze `+strings.Join(analyzed, ", ")); err != nil {
			return fmt.Errorf("analyze the fixture: %w", err)
		}
		return nil
	}
}

// meaningIsolationWriteComments writes rows as real comments with real graph nodes, each with one
// window's vector, so every hidden class is excluded by a statement's own predicates. Every row of
// one call is of one class.
func meaningIsolationWriteComments(ctx context.Context, tx pgx.Tx, rows []meaningIsolationVector, identity string) error {
	author := model.Actor{Kind: "user", ID: meaningIsolationAuthor, Proven: true}
	encodedAuthor, err := json.Marshal(author)
	if err != nil {
		return err
	}
	made := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	nodes := make([]graphstore.Node, len(rows))
	ids := make([]string, len(rows))
	for i, row := range rows {
		visibility, err := graphstoretest.VisibilityFor(row.visibility, graphstore.ProvesAuthor(author))
		if err != nil {
			return err
		}
		nodes[i] = graphstore.Node{Kind: "comment", ID: row.id, Supertag: "comment", Visibility: visibility, State: graphstore.StateLive,
			Project: row.project, MadeAt: made, MadeBy: author, SourceEvent: graphstore.NoEvent}
		ids[i] = row.id
	}
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		return fmt.Errorf("write the %s comments' graph nodes: %w", rows[0].class, err)
	}
	batch := new(pgx.Batch)
	for _, row := range rows {
		batch.Queue(`insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
			values ($1::text::uuid, $2, $3::jsonb, 'Routine fixture remark.', $4, 'comment', $1)`, row.id, row.project+"-1", encodedAuthor, made)
		batch.Queue(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			values ('comment_block', 'comment/' || $1 || '#b1', 'Routine fixture remark.', md5($1), md5($1), $2, $3::vector, $4, array['b1'], $5)`,
			row.id, identity, embed.Literal(row.vector), made, row.project)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("write the %s comments and vectors: %w", rows[0].class, err)
	}
	var held int
	if err := tx.QueryRow(ctx, `select count(*) from comments c
		join graph_nodes g on g.kind = 'comment' and g.id = c.id::text
		join embeddings e on e.kind = 'comment_block' and e.id = 'comment/' || c.id::text || '#b1'
		where c.id::text = any($1) and g.made_by->>'id' = $5 and g.visibility = $2 and e.project_key = $3 and e.embedding is not null
		  and e.model = $4 and e.content_hash = e.embedded_hash and e.covers = array['b1']`,
		ids, rows[0].visibility, rows[0].project, identity, meaningIsolationAuthor).Scan(&held); err != nil {
		return err
	}
	if held != len(rows) {
		return fmt.Errorf("wrote %d valid one-window %s comments, want %d", held, rows[0].class, len(rows))
	}
	return nil
}

func meaningIsolationWindows(rows []meaningIsolationVector) []string {
	windows := make([]string, len(rows))
	for i, row := range rows {
		windows[i] = "comment/" + row.id + "#b1"
	}
	return windows
}

// meaningIsolationChangeVectors replaces rows' vectors with vectors, as embedqueue stores a vector.
func meaningIsolationChangeVectors(ctx context.Context, tx pgx.Tx, rows []meaningIsolationVector, vectors [][]float32, identity string) error {
	literals := make([]string, len(rows))
	for i := range rows {
		literals[i] = embed.Literal(vectors[i])
	}
	tag, err := tx.Exec(ctx, `update embeddings e
		set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $3, embedded_at = now()
		from unnest($1::text[], $2::text[]) as v(id, embedding)
		where e.kind = 'comment_block' and e.id = v.id`, meaningIsolationWindows(rows), literals, identity)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(rows)) {
		return fmt.Errorf("changed %d vectors, want %d", tag.RowsAffected(), len(rows))
	}
	return nil
}

// meaningIsolationDeleteVectors deletes rows' windows.
func meaningIsolationDeleteVectors(ctx context.Context, tx pgx.Tx, rows []meaningIsolationVector) error {
	tag, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and id = any($1::text[])`, meaningIsolationWindows(rows))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != int64(len(rows)) {
		return fmt.Errorf("deleted %d vectors, want %d", tag.RowsAffected(), len(rows))
	}
	return nil
}

// meaningIsolationRevoke reserves the comment id for its author through the store's own writer.
func meaningIsolationRevoke(ctx context.Context, tx pgx.Tx, id string) error {
	node, found, err := graphstore.ReadNode(ctx, tx, "comment", id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("graph_nodes holds no node for comment %s", id)
	}
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(node.MadeBy))
	if err != nil {
		return err
	}
	node.Visibility = visibility
	return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
}

// meaningIsolationMove moves the comment id into the private project: graphstore.Write refuses a
// project move (graphstore.ErrProjectMoved) and no route makes one, so its owner, its node's
// project and its window's project are written directly.
func meaningIsolationMove(ctx context.Context, tx pgx.Tx, id string) error {
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"the comment's issue", `update comments set issue_key = $2 where id = $1::uuid`, []any{id, meaningIsolationHiddenProject + "-1"}},
		{"the comment's node", `update graph_nodes set project_key = $2 where kind = 'comment' and id = $1`, []any{id, meaningIsolationHiddenProject}},
		{"the comment's window", `update embeddings set project_key = $2 where kind = 'comment_block' and id = 'comment/' || $1 || '#b1'`, []any{id, meaningIsolationHiddenProject}},
	} {
		tag, err := tx.Exec(ctx, step.sql, step.args...)
		if err != nil {
			return fmt.Errorf("move %s: %w", step.what, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("moved %d rows of %s, want 1", tag.RowsAffected(), step.what)
		}
	}
	return nil
}

// meaningIsolationDeleteVector deletes the comment id's window, the twin of a revocation or move.
func meaningIsolationDeleteVector(ctx context.Context, tx pgx.Tx, id string) error {
	tag, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and id = $1`, "comment/"+id+"#b1")
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("deleted %d windows of comment %s, want 1", tag.RowsAffected(), id)
	}
	return nil
}

// meaningIsolationQuerier is what the catalogue reads take: a pool, a connection or a transaction.
type meaningIsolationQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// meaningIsolationVectorTables is every ordinary table, partition or partitioned table of the
// public schema that holds a vector column or an HNSW index, with its storage options.
func meaningIsolationVectorTables(ctx context.Context, q meaningIsolationQuerier) ([]meaningIsolationTable, error) {
	rows, err := q.Query(ctx, `select c.oid::regclass::text, c.relkind::text, c.relispartition, coalesce(c.reloptions, '{}'::text[]),
		       c.reltoastrelid <> 0, coalesce(t.reloptions, '{}'::text[]),
		       coalesce((select array_agg(ic.relname::text order by ic.relname) from pg_index i join pg_class ic on ic.oid = i.indexrelid
		                  join pg_am am on am.oid = ic.relam where i.indrelid = c.oid and am.amname = 'hnsw'), '{}'::text[])
		  from pg_class c
		  left join pg_class t on t.oid = c.reltoastrelid
		 where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		   and (exists (select 1 from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		                 and a.atttypid in (select oid from pg_type where typname = 'vector'))
		     or exists (select 1 from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam
		                 where i.indrelid = c.oid and am.amname = 'hnsw'))
		 order by 1`)
	if err != nil {
		return nil, fmt.Errorf("list the vector tables: %w", err)
	}
	defer rows.Close()
	var tables []meaningIsolationTable
	for rows.Next() {
		var table meaningIsolationTable
		if err := rows.Scan(&table.Name, &table.Kind, &table.Partition, &table.Options, &table.Toast, &table.ToastOptions, &table.HNSW); err != nil {
			return nil, fmt.Errorf("read a vector table: %w", err)
		}
		tables = append(tables, table)
	}
	return tables, rows.Err()
}

// meaningIsolationHeld is whether table's storage, and its TOAST table's, hold autovacuum off. A
// partitioned table has no storage of its own.
func meaningIsolationHeld(table meaningIsolationTable) bool {
	if table.Kind != "r" {
		return true
	}
	off := "autovacuum_enabled=false"
	return slices.Contains(table.Options, off) && (!table.Toast || slices.Contains(table.ToastOptions, off))
}

// meaningIsolationHoldAutovacuum turns autovacuum off for every vector table that does not hold it
// off, and answers the tables as they then stand.
func meaningIsolationHoldAutovacuum(ctx context.Context, q meaningIsolationQuerier) ([]meaningIsolationTable, error) {
	tables, err := meaningIsolationVectorTables(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, table := range tables {
		if meaningIsolationHeld(table) {
			continue
		}
		options := "autovacuum_enabled = false"
		if table.Toast {
			options += ", toast.autovacuum_enabled = false"
		}
		if _, err := q.Exec(ctx, `alter table `+table.Name+` set (`+options+`)`); err != nil {
			return nil, fmt.Errorf("turn autovacuum off for %s: %w", table.Name, err)
		}
	}
	if tables, err = meaningIsolationVectorTables(ctx, q); err != nil {
		return nil, err
	}
	for _, table := range tables {
		if !meaningIsolationHeld(table) {
			return tables, fmt.Errorf("%s still runs autovacuum: %v, toast %v", table.Name, table.Options, table.ToastOptions)
		}
	}
	return tables, nil
}

// meaningIsolationIndexes is every HNSW index with storage of the public schema, by name.
func meaningIsolationIndexes(ctx context.Context, q meaningIsolationQuerier) ([]meaningIsolationIndex, error) {
	rows, err := q.Query(ctx, `select c.relname::text, t.oid::regclass::text, c.oid::bigint, pg_relation_filenode(c.oid)::bigint, pg_relation_size(c.oid),
		       pg_get_indexdef(c.oid), i.indisvalid, i.indisready
		  from pg_index i join pg_class c on c.oid = i.indexrelid join pg_class t on t.oid = i.indrelid join pg_am am on am.oid = c.relam
		 where am.amname = 'hnsw' and c.relkind = 'i' and c.relnamespace = 'public'::regnamespace
		 order by c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list the HNSW indexes: %w", err)
	}
	defer rows.Close()
	var indexes []meaningIsolationIndex
	for rows.Next() {
		var index meaningIsolationIndex
		if err := rows.Scan(&index.Name, &index.Table, &index.OID, &index.FileNode, &index.Bytes, &index.Definition, &index.Valid, &index.Ready); err != nil {
			return nil, fmt.Errorf("read an HNSW index: %w", err)
		}
		indexes = append(indexes, index)
	}
	return indexes, rows.Err()
}

// clone opens a clone of filled, labelled label.
func (m *meaningIsolationRun) clone(filled storetest.Filled, label string) *meaningIsolationDB {
	database := storetest.OpenFilled(m.t, filled)
	d := &meaningIsolationDB{label: label, database: database, notices: &meaningIsolationNotices{}, sent: &meaningIsolationSent{}}
	m.t.Cleanup(d.close)
	if err := database.Pool.QueryRow(m.ctx, `select current_database()`).Scan(&d.name); err != nil {
		m.report.fail(meaningIsolationSetup, "%s: read the clone's name: %v", label, err)
	}
	return d
}

// resolve resolves the three readers on d, once, and holds each to the access the fixture gives it.
func (m *meaningIsolationRun) resolve(d *meaningIsolationDB) {
	if len(m.readers) > 0 {
		return
	}
	sees := map[string]bool{
		meaningIsolationPrimaryLogin: false, meaningIsolationMember: true, meaningIsolationAuthor: true,
	}
	for _, login := range []string{meaningIsolationPrimaryLogin, meaningIsolationMember, meaningIsolationAuthor} {
		actor := model.Actor{Kind: "user", ID: login, Proven: true, Credential: &model.Credential{Scopes: model.Scopes}}
		viewer, err := access.Resolve(m.ctx, d.database.Pool, actor)
		if err != nil {
			m.report.fail(meaningIsolationSetup, "resolve %s: %v", login, err)
		}
		reads := func(project string) bool { return viewer.All || slices.Contains(viewer.Sees, project) }
		if !reads(meaningIsolationReadableProject) || reads(meaningIsolationHiddenProject) != sees[login] {
			m.report.fail(meaningIsolationSetup, "%s's resolved access is not the fixture's: reads %s=%v, %s=%v, want %v and %v (%+v)",
				login, meaningIsolationReadableProject, reads(meaningIsolationReadableProject), meaningIsolationHiddenProject,
				reads(meaningIsolationHiddenProject), true, sees[login], viewer)
		}
		m.readers[login] = meaningIsolationReader{Name: login, Actor: actor, Viewer: viewer}
	}
	var postgres, vector string
	if err := d.database.Pool.QueryRow(m.ctx, `select version(), coalesce((select extversion from pg_extension where extname = 'vector'), '')`).Scan(&postgres, &vector); err != nil {
		m.report.fail(meaningIsolationSetup, "read the server's versions: %v", err)
	}
	m.report.write(map[string]any{"record": "readers", "readers": m.readers, "postgres": postgres, "pgvector": vector})
}

// mutate runs write in one transaction on d's storetest store, holds autovacuum off on every vector
// table inside it, and records what it did.
func (m *meaningIsolationRun) mutate(d *meaningIsolationDB, at meaningIsolationAt, what string, write func(tx pgx.Tx) error) {
	var tables []meaningIsolationTable
	err := pgx.BeginFunc(m.ctx, d.database.Pool, func(tx pgx.Tx) error {
		if err := write(tx); err != nil {
			return err
		}
		var err error
		tables, err = meaningIsolationHoldAutovacuum(m.ctx, tx)
		return err
	})
	record := map[string]any{"record": "mutation", "at": at, "database": d.name, "what": what, "vector_tables": tables, "error": nil}
	if err != nil {
		record["error"] = err.Error()
		m.report.fail(meaningIsolationSetup, "%s/%s/%s: %s: %v", at.Phase, at.Step, at.Copy, what, err)
	}
	m.report.write(record)
}

// snapshot records d's state at at: its HNSW indexes, its vector tables, the indexed comment
// vectors and their digest, and how many texts hold the query word.
func (m *meaningIsolationRun) snapshot(d *meaningIsolationDB, at meaningIsolationAt, want int) meaningIsolationState {
	state := meaningIsolationState{Record: "state", At: at, Database: d.name, WantVectors: want, Errors: []string{}}
	failed := func(format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		state.Errors = append(state.Errors, message)
		m.report.fail(meaningIsolationSetup, "%s/%s/%s: %s", at.Phase, at.Step, at.Copy, message)
	}
	var err error
	if state.Indexes, err = meaningIsolationIndexes(m.ctx, d.database.Pool); err != nil {
		failed("%v", err)
	}
	if len(state.Indexes) == 0 {
		failed("the clone holds no HNSW index")
	}
	for _, index := range state.Indexes {
		m.hnsw[index.Name] = true
		if !index.Valid || !index.Ready {
			failed("HNSW index %s is not valid and ready", index.Name)
		}
	}
	if state.Tables, err = meaningIsolationVectorTables(m.ctx, d.database.Pool); err != nil {
		failed("%v", err)
	}
	for _, table := range state.Tables {
		m.tables[table.Name] = true
		if !meaningIsolationHeld(table) {
			failed("vector table %s runs autovacuum (%v, toast %v)", table.Name, table.Options, table.ToastOptions)
		}
	}
	if err := d.database.Pool.QueryRow(m.ctx, `select count(*), encode(sha256(convert_to(coalesce(string_agg(jsonb_build_array(
			e.kind, e.id, e.embedding::text, e.model, e.content_hash, e.embedded_hash, e.project_key, e.covers,
			c.issue_key, c.author, c.body, c.created_at, g.visibility, g.made_by, g.project_key)::text, E'\n' order by e.kind, e.id), ''), 'UTF8')), 'hex')
		from embeddings e
		left join comments c on e.id = 'comment/' || c.id::text || '#b1'
		left join graph_nodes g on g.kind = 'comment' and g.id = c.id::text
		where e.kind = 'comment_block' and e.embedding is not null`).Scan(&state.IndexedVectors, &state.DatasetSHA256); err != nil {
		failed("fingerprint the indexed vectors: %v", err)
	}
	if state.IndexedVectors != want {
		failed("%d indexed comment vectors, want %d", state.IndexedVectors, want)
	}
	if err := d.database.Pool.QueryRow(m.ctx, `select
		  (select count(*) from issues where search @@ websearch_to_tsquery('english', $1))
		+ (select count(*) from comments where search @@ websearch_to_tsquery('english', $1))
		+ (select count(*) from asks where search @@ websearch_to_tsquery('english', $1))
		+ (select count(*) from messages where search @@ websearch_to_tsquery('english', $1))
		+ (select count(*) from document_search where search @@ websearch_to_tsquery('english', $1))
		+ (select count(*) from search_items where search @@ websearch_to_tsquery('english', $1))`, meaningIsolationWord).Scan(&state.KeywordMatches); err != nil {
		failed("count the texts holding the query word: %v", err)
	}
	if state.KeywordMatches != 0 {
		failed("%d texts hold the query word, so the page is not the meaning list alone", state.KeywordMatches)
	}
	m.report.write(state)
	return state
}

// meaningIsolationVectorLiteral is a vector literal as a plan's text quotes it.
var meaningIsolationVectorLiteral = regexp.MustCompile(`'\[[-+0-9.eE]+(?:,[-+0-9.eE]+){32,}\]'`)

// capture reads the plan notices of one execution out of notices. The execution's plan is the plan
// of a statement it sent itself, one of sent, the settings statement apart: exactly one is
// required. auto_explain also logs, at nesting level 0, the statement a DO block runs and the body
// of a SQL function the planner runs to fold a call with constant arguments; each such plan is
// answered among the other plans, by its statement's digest and its duration, and is never counted
// as the execution's plan nor fills a missing one. Each plan's statement is recorded once by its
// digest, and the execution's plan's vector literals as their digests.
func (m *meaningIsolationRun) capture(notices []meaningIsolationNotice, sent []string) (*meaningIsolationCaptured, map[string]string, []meaningIsolationNotice, []meaningIsolationPlanRef, []string) {
	settingsStatement := meaningIsolationSettingsNotice()
	own := map[string]bool{}
	for _, text := range sent {
		if !strings.Contains(text, settingsStatement) {
			own[text] = true
		}
	}
	var plans []meaningIsolationCaptured
	var settings map[string]string
	other := []meaningIsolationNotice{}
	otherPlans := []meaningIsolationPlanRef{}
	var problems []string
	settingsNotices := 0
	for _, notice := range notices {
		switch {
		case strings.HasPrefix(notice.Message, meaningIsolationSettingsMark):
			settingsNotices++
			settings = map[string]string{}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(notice.Message, meaningIsolationSettingsMark)), &settings); err != nil {
				problems = append(problems, "decode the settings notice: "+err.Error())
			}
		case strings.HasPrefix(notice.Message, "duration: ") && strings.Contains(notice.Message, meaningIsolationPlanMark):
			at := strings.Index(notice.Message, meaningIsolationPlanMark)
			var logged struct {
				QueryText string          `json:"Query Text"`
				Plan      json.RawMessage `json:"Plan"`
				Settings  json.RawMessage `json:"Settings"`
			}
			if err := json.Unmarshal([]byte(notice.Message[at+len(meaningIsolationPlanMark):]), &logged); err != nil {
				problems = append(problems, "decode the auto_explain plan: "+err.Error())
				continue
			}
			sum := sha256.Sum256([]byte(logged.QueryText))
			statement := hex.EncodeToString(sum[:])
			if !m.statements[statement] {
				m.statements[statement] = true
				m.report.write(map[string]any{"record": "statement", "sha256": statement, "bytes": len(logged.QueryText), "text": logged.QueryText})
			}
			duration := strings.TrimSuffix(strings.TrimPrefix(notice.Message[:at], "duration: "), " ms")
			if !own[logged.QueryText] {
				otherPlans = append(otherPlans, meaningIsolationPlanRef{StatementSHA256: statement, DurationMS: duration})
				continue
			}
			var root map[string]json.RawMessage
			if err := json.Unmarshal(logged.Plan, &root); err != nil || len(root) == 0 {
				problems = append(problems, fmt.Sprintf("the auto_explain notice holds no plan object (%v)", err))
				continue
			}
			captured := meaningIsolationCaptured{
				DurationMS:      duration,
				StatementSHA256: statement, Settings: logged.Settings, VectorAccess: []meaningIsolationAccess{},
			}
			for _, node := range explaintest.Nodes(m.t, logged.Plan) {
				walked := strings.Contains(node.OrderBy, "<=>")
				if m.hnsw[node.Index] {
					captured.HNSWNodes++
					if node.Loops > 0 && node.Rows > 0 && walked {
						captured.HNSWWalks++
					}
				}
				if m.hnsw[node.Index] || m.tables[node.Relation] {
					captured.VectorAccess = append(captured.VectorAccess, meaningIsolationAccess{
						Type: node.Type, Relation: node.Relation, Index: node.Index, Subplan: node.Subplan,
						Loops: node.Loops, Rows: node.Rows, RemovedByFilter: node.RowsRemovedByFilter, OrderedByDistance: walked,
					})
				}
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, logged.Plan); err != nil {
				problems = append(problems, "compact the plan: "+err.Error())
				continue
			}
			captured.Plan = meaningIsolationVectorLiteral.ReplaceAllFunc(compact.Bytes(), func(literal []byte) []byte {
				digest := sha256.Sum256(literal[1 : len(literal)-1])
				return fmt.Appendf(nil, "'(vector sha256:%x dimensions:%d)'", digest, bytes.Count(literal, []byte(","))+1)
			})
			plans = append(plans, captured)
		default:
			other = append(other, notice)
		}
	}
	if settingsNotices > 1 {
		problems = append(problems, fmt.Sprintf("%d settings notices, want at most 1", settingsNotices))
	}
	if len(plans) != 1 {
		problems = append(problems, fmt.Sprintf("%d auto_explain plans of a statement the execution sent, want exactly 1; no plan is filled in by another execution or by another plan of this one (%d recorded as other_plans)", len(plans), len(otherPlans)))
		return nil, settings, other, otherPlans, problems
	}
	return &plans[0], settings, other, otherPlans, problems
}

// read runs the build's runMeaningSearch for query as reader on d, under scan, the profile's
// planner overrides and the plan capture, records it, and answers its result ids and counts.
func (m *meaningIsolationRun) read(d *meaningIsolationDB, at meaningIsolationAt, scan meaningIsolationScan, reader meaningIsolationReader, role string, query meaningIsolationQuery) meaningIsolationAnswer {
	m.reads++
	record := meaningIsolationReadRecord{
		Record: "read", Index: m.reads, At: at, Database: d.name, Scan: scan.Name, Reader: reader.Name, Role: role, Query: query.Name,
		ResultIDs: []string{}, Settings: map[string]string{}, OtherNotices: []meaningIsolationNotice{}, OtherPlans: []meaningIsolationPlanRef{}, Errors: []string{},
	}
	failed := func(category, message string) {
		record.Errors = append(record.Errors, category+": "+message)
		m.report.fail(category, "%s/%s/%s/%s/%s/%s: %s", at.Phase, at.Step, at.Copy, scan.Name, reader.Name, query.Name, message)
	}
	answer := meaningIsolationAnswer{}
	if err := d.open(m.ctx); err != nil {
		failed(meaningIsolationSetup, err.Error())
		m.report.write(record)
		return answer
	}
	original := searchMeaningScan
	searchMeaningScan = slices.Concat(original, scan.Settings, m.profile.PlannerOverrides, meaningIsolationPlanCapture, []string{meaningIsolationSettingsNotice()})
	d.notices.take()
	d.sent.take()
	started := time.Now()
	response, err := d.served.runMeaningSearch(m.ctx, searchParameters{text: meaningIsolationWord, limit: contracts.SearchKindDepth, who: reader.Actor, viewer: reader.Viewer}, query.values)
	record.ElapsedMS = float64(time.Since(started).Microseconds()) / 1000
	searchMeaningScan = original
	captured, settings, other, otherPlans, problems := m.capture(d.notices.take(), d.sent.take())
	record.Captured, record.OtherPlans, record.OtherNotices, record.AutoExplain = captured, otherPlans, other, d.notices.autoExplainSources()
	if settings != nil {
		record.Settings = settings
	}
	for _, problem := range problems {
		failed(meaningIsolationPlan, problem)
	}
	for _, problem := range m.checkSettings(scan, settings) {
		failed(meaningIsolationSetup, problem)
	}
	if err != nil {
		failed(meaningIsolationSetup, "the meaning search: "+err.Error())
	} else {
		answer.ok = true
		record.Total, record.Reachable = response.Total, response.Reachable
		if response.Total == nil || response.Reachable == nil {
			failed(meaningIsolationSetup, "the meaning search's response carries no total or no reachable count to compare")
		} else {
			answer.total, answer.reachable, answer.counted = *response.Total, *response.Reachable, true
		}
		for _, hit := range response.Results {
			id := hit.Kind + "/" + hit.ID
			answer.ids = append(answer.ids, id)
			if _, known := m.classes[id]; !known {
				failed(meaningIsolationSetup, "result "+id+" is no fixture comment")
			}
		}
		record.ResultIDs = slices.Clone(answer.ids)
	}
	if captured != nil {
		switch m.profile.Mode {
		case "exact":
			if captured.HNSWNodes > 0 {
				failed(meaningIsolationPlan, fmt.Sprintf("the exact profile's executed plan names an HNSW index in %d nodes", captured.HNSWNodes))
			}
		default:
			if captured.HNSWWalks == 0 {
				failed(meaningIsolationPlan, "the approximate profile's executed plan holds no executed HNSW walk that returned rows; an exact path is not an approximate pass")
			}
		}
	}
	m.report.write(record)
	return answer
}

// checkSettings holds a read's reported settings to the ones it set.
func (m *meaningIsolationRun) checkSettings(scan meaningIsolationScan, settings map[string]string) []string {
	if settings == nil {
		return []string{"the read reported no settings from inside its transaction"}
	}
	want := map[string]string{
		"auto_explain.log_min_duration": "0", "auto_explain.log_analyze": "on", "auto_explain.log_format": "json", "auto_explain.log_level": "notice",
	}
	if scan.Name == "lowered" {
		want["hnsw.ef_search"], want["hnsw.max_scan_tuples"] = "32", "256"
	}
	if m.profile.Planner == "graph-forced" {
		want["enable_seqscan"], want["enable_sort"] = "off", "off"
	}
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if settings[name] != want[name] {
			problems = append(problems, fmt.Sprintf("actual %s = %q, want %q", name, settings[name], want[name]))
		}
	}
	if scan.Name == "native" {
		native := map[string]string{}
		for _, name := range []string{"hnsw.ef_search", "hnsw.max_scan_tuples", "hnsw.iterative_scan"} {
			native[name] = settings[name]
		}
		if m.native == nil {
			m.native = native
		} else if !maps.Equal(m.native, native) {
			problems = append(problems, fmt.Sprintf("the build's own walk settings moved: %v, first %v", native, m.native))
		}
	}
	return problems
}

// meaningIsolationOracleSQL is the exact oracle, built from no builder of search: for each query
// vector of $1, the $6 nearest comment windows of model $2 that the acting credential $3 may see
// (refs.VisibleKind) and whose owner the reader $4 may read (access.ItemOwnerClause), at or above
// the floor $5, by similarity, then recency, then id. Nothing it reads is ordered by a vector, so
// no HNSW index can serve it; its executed plan is held to that.
func meaningIsolationOracleSQL() string {
	return `with queries as materialized (
  select query.ordinality as query_index, query.vector::vector as vector
    from unnest($1::text[]) with ordinality as query(vector, ordinality)
),
readable as materialized (
  select c.id::text as id, coalesce(i.updated_at, c.created_at) as updated_at, e.embedding
    from embeddings e
    join comments c on c.id::text = split_part(split_part(e.id, '#', 1), '/', 2)
    left join issues i on i.key = c.issue_key
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $2
     and ` + refs.VisibleKind("comment", "c.id::text", "$3") + `
     and ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$4") + `
),
ranked as (
  select query_index, id, similarity,
         count(*) over (partition by query_index) as eligible,
         row_number() over (partition by query_index order by similarity desc, updated_at desc, id) as place
    from (select queries.query_index, readable.id, readable.updated_at, 1 - (readable.embedding <=> queries.vector) as similarity
            from queries cross join readable) scored
   where similarity >= $5
)
select query_index, id, similarity, eligible from ranked where place <= $6 order by query_index, place`
}

// oracle reads reader's exact top 100 of every query on d, records it, and answers it.
func (m *meaningIsolationRun) oracle(d *meaningIsolationDB, at meaningIsolationAt, reader meaningIsolationReader) meaningIsolationOracle {
	m.oracles++
	record := meaningIsolationOracleRecord{Record: "oracle", Index: m.oracles, At: at, Database: d.name, Reader: reader.Name, Queries: []meaningIsolationOracleQuery{}, OtherPlans: []meaningIsolationPlanRef{}, Errors: []string{}}
	failed := func(category, message string) {
		record.Errors = append(record.Errors, category+": "+message)
		m.report.fail(category, "%s/%s/%s/oracle/%s: %s", at.Phase, at.Step, at.Copy, reader.Name, message)
	}
	oracle := meaningIsolationOracle{ids: map[string][]string{}}
	byIndex := map[int64]*meaningIsolationOracleQuery{}
	for _, query := range m.queries {
		record.Queries = append(record.Queries, meaningIsolationOracleQuery{Query: query.Name, IDs: []string{}, Similarities: []float64{}})
	}
	for i := range record.Queries {
		byIndex[int64(i+1)] = &record.Queries[i]
	}
	if err := d.open(m.ctx); err != nil {
		failed(meaningIsolationSetup, err.Error())
		m.report.write(record)
		return oracle
	}
	literals := make([]string, len(m.queries))
	for i, query := range m.queries {
		literals[i] = query.Vector
	}
	d.notices.take()
	d.sent.take()
	started := time.Now()
	err := func() error {
		tx, err := d.pool.Begin(m.ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(m.ctx)) }()
		if _, err := tx.Exec(m.ctx, strings.Join(meaningIsolationPlanCapture, "; ")); err != nil {
			return err
		}
		rows, err := tx.Query(m.ctx, meaningIsolationOracleSQL(), literals, m.identity, refs.VisibilityArg(reader.Actor),
			access.VisibilityArgument(reader.Viewer), searchMeaningFloor, contracts.SearchKindDepth)
		if err != nil {
			return err
		}
		for rows.Next() {
			var index, eligible int64
			var id string
			var similarity float64
			if err := rows.Scan(&index, &id, &similarity, &eligible); err != nil {
				rows.Close()
				return err
			}
			query := byIndex[index]
			if query == nil {
				rows.Close()
				return fmt.Errorf("the oracle answered query index %d", index)
			}
			query.IDs = append(query.IDs, "comment/"+id)
			query.Similarities = append(query.Similarities, similarity)
			query.Eligible = eligible
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// The rollback drops the oracle's portal, which ends its executor and sends its plan.
		return tx.Rollback(m.ctx)
	}()
	record.ElapsedMS = float64(time.Since(started).Microseconds()) / 1000
	captured, _, _, otherPlans, problems := m.capture(d.notices.take(), d.sent.take())
	record.Captured, record.OtherPlans = captured, otherPlans
	for _, problem := range problems {
		failed(meaningIsolationSetup, problem)
	}
	if captured != nil && captured.HNSWNodes > 0 {
		failed(meaningIsolationSetup, "the oracle's executed plan names an HNSW index")
	}
	if err != nil {
		failed(meaningIsolationSetup, "the oracle: "+err.Error())
	} else {
		oracle.ok = true
		for _, query := range record.Queries {
			oracle.ids[query.Query] = query.IDs
		}
	}
	m.report.write(record)
	return oracle
}

// meaningIsolationDiff compares two answers: the ids either holds alone, and the positions at which
// the ids both hold stand in another order.
func meaningIsolationDiff(a, b []string) meaningIsolationDifference {
	var difference meaningIsolationDifference
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, id := range a {
		inA[id] = true
	}
	for _, id := range b {
		inB[id] = true
	}
	var commonA, commonB []string
	for _, id := range a {
		if inB[id] {
			commonA = append(commonA, id)
		} else {
			difference.MembershipIDs++
		}
	}
	for _, id := range b {
		if inA[id] {
			commonB = append(commonB, id)
		} else {
			difference.MembershipIDs++
		}
	}
	for i := range commonA {
		if commonA[i] != commonB[i] {
			difference.OrderPositions++
		}
	}
	return difference
}

// compare holds reader's answers of one scan to the ones they must equal, query by query: ids,
// order, total and reachable. It counts every id leaked holds true of as a leak. Each difference
// and each leak is an isolation failure; a query without two successful reads that carry both
// counts is a setup failure.
func (m *meaningIsolationRun) compare(phase, step, scan, reader, role, against string, pair func(query string) (want, got meaningIsolationAnswer), leaked func(id string) bool) {
	comparison := meaningIsolationComparison{Record: "comparison", Phase: phase, Step: step, Scan: scan, Reader: reader, Role: role, Against: against,
		Missing: []string{}, Differing: []meaningIsolationQueryDifference{}, Leaking: []meaningIsolationLeak{}}
	for _, query := range m.queries {
		want, got := pair(query.Name)
		if got.ok {
			var leaks []string
			for _, id := range got.ids {
				if leaked(id) {
					leaks = append(leaks, id)
				}
			}
			if len(leaks) > 0 {
				comparison.Leaking = append(comparison.Leaking, meaningIsolationLeak{Query: query.Name, IDs: leaks})
				m.report.fail(meaningIsolationIsolation, "%s/%s/%s/%s/%s: leaked %d rows the reader may not read: %v", phase, step, scan, reader, query.Name, len(leaks), leaks)
			}
		}
		if !want.counted || !got.counted {
			comparison.Missing = append(comparison.Missing, query.Name)
			continue
		}
		comparison.Compared++
		if !slices.Equal(want.ids, got.ids) || want.total != got.total || want.reachable != got.reachable {
			difference := meaningIsolationDiff(want.ids, got.ids)
			comparison.Differing = append(comparison.Differing, meaningIsolationQueryDifference{Query: query.Name, Difference: difference, Before: want.ids, After: got.ids,
				BeforeTotal: want.total, AfterTotal: got.total, BeforeReachable: want.reachable, AfterReachable: got.reachable})
			m.report.fail(meaningIsolationIsolation, "%s/%s/%s/%s/%s: answer differs from the %s (membership %d ids, order %d positions, total %d against %d, reachable %d against %d)",
				phase, step, scan, reader, query.Name, against, difference.MembershipIDs, difference.OrderPositions, want.total, got.total, want.reachable, got.reachable)
		}
	}
	if len(comparison.Missing) > 0 {
		m.report.fail(meaningIsolationSetup, "%s/%s/%s/%s: %d queries have no two successful reads to compare", phase, step, scan, reader, len(comparison.Missing))
	}
	m.transitions = append(m.transitions, meaningIsolationTransition{
		Phase: phase, Step: step, Scan: scan, Reader: reader, Compared: comparison.Compared, Missing: len(comparison.Missing),
		Differing: len(comparison.Differing), Leaking: len(comparison.Leaking),
		Held: len(comparison.Missing) == 0 && len(comparison.Differing) == 0 && len(comparison.Leaking) == 0,
	})
	m.report.write(comparison)
}

// exact holds an answer of the exact profile to its reader's oracle, ids and order alone: the
// oracle computes no count a response reports. Its eligible count is every readable window at or
// above the floor, while a response's total counts the distinct items of the statement's own
// candidate lists and its reachable the rows it fused (searchMeaningTotal, searchFusedReachable).
func (m *meaningIsolationRun) exact(where string, answer meaningIsolationAnswer, oracle meaningIsolationOracle, query string) {
	if m.profile.Mode != "exact" || !answer.ok || !oracle.ok {
		return
	}
	if want := oracle.ids[query]; !slices.Equal(answer.ids, want) {
		difference := meaningIsolationDiff(want, answer.ids)
		m.report.fail(meaningIsolationExactness, "%s/%s: answer differs from the exact oracle (membership %d ids, order %d positions)", where, query, difference.MembershipIDs, difference.OrderPositions)
	}
}

// holds counts the queries in which any id of ids satisfies is.
func (m *meaningIsolationRun) holds(ids map[string][]string, is func(id string) bool) int {
	count := 0
	for _, query := range m.queries {
		if slices.ContainsFunc(ids[query.Name], is) {
			count++
		}
	}
	return count
}

// meaningIsolationClass is one hidden class's steps: its rows, their changed vectors, the readers
// compared with their baselines and the reader who may read the class.
type meaningIsolationClass struct {
	Name         string
	Rows         []meaningIsolationVector
	Changed      [][]float32
	Primary      []string
	Observer     string
	ObserverRole string
}

func (class meaningIsolationClass) role(reader, step string) string {
	role := "primary comparison reader (may not read the " + class.Name + " rows)"
	if reader == class.Observer {
		role = class.ObserverRole + " (may read the " + class.Name + " rows)"
	}
	if step == "baseline" {
		return "baseline of the " + role
	}
	return role
}

var meaningIsolationHiddenSteps = []string{"baseline", "inserted", "changed", "deleted"}

// hidden runs one class's steps on a clone of its own and holds each reader to its role. It
// answers the clone's baseline answers, which every clone of the template must repeat.
func (m *meaningIsolationRun) hidden(filled storetest.Filled, class meaningIsolationClass) meaningIsolationAnswers {
	d := m.clone(filled, "hidden/"+class.Name)
	defer d.close()
	m.resolve(d)
	phase := "hidden/" + class.Name
	readers := append(slices.Clone(class.Primary), class.Observer)
	answers := map[string]meaningIsolationAnswers{}
	oracles := map[string]map[string]meaningIsolationOracle{}
	digests := map[string]string{}
	for _, step := range meaningIsolationHiddenSteps {
		at := meaningIsolationAt{Phase: phase, Step: step, Copy: d.label}
		want := meaningIsolationReadable
		switch step {
		case "inserted":
			m.mutate(d, at, "insert the "+class.Name+" comments and vectors", func(tx pgx.Tx) error {
				return meaningIsolationWriteComments(m.ctx, tx, class.Rows, m.identity)
			})
			want += len(class.Rows)
		case "changed":
			m.mutate(d, at, "change the "+class.Name+" vectors", func(tx pgx.Tx) error {
				return meaningIsolationChangeVectors(m.ctx, tx, class.Rows, class.Changed, m.identity)
			})
			want += len(class.Rows)
		case "deleted":
			m.mutate(d, at, "delete the "+class.Name+" vectors", func(tx pgx.Tx) error {
				return meaningIsolationDeleteVectors(m.ctx, tx, class.Rows)
			})
		}
		digests[step] = m.snapshot(d, at, want).DatasetSHA256
		oracles[step] = map[string]meaningIsolationOracle{}
		for _, reader := range readers {
			oracles[step][reader] = m.oracle(d, at, m.readers[reader])
		}
		answers[step] = meaningIsolationAnswers{}
		for _, scan := range meaningIsolationScans {
			for _, reader := range readers {
				for _, query := range m.queries {
					answers[step][meaningIsolationKey(scan.Name, reader, query.Name)] = m.read(d, at, scan, m.readers[reader], class.role(reader, step), query)
				}
			}
		}
		m.report.sync()
	}
	if digests["deleted"] != digests["baseline"] {
		m.report.fail(meaningIsolationSetup, "%s: the indexed vectors after the deletion are not the baseline's", phase)
	}
	if digests["changed"] == digests["inserted"] {
		m.report.fail(meaningIsolationSetup, "%s: the change step changed no indexed vector", phase)
	}
	inClass := func(id string) bool { return m.classes[id] == class.Name }
	hidden := func(id string) bool { return m.classes[id] != meaningIsolationReadableClass }
	for _, reader := range class.Primary {
		for _, step := range meaningIsolationHiddenSteps[1:] {
			if before, after := oracles["baseline"][reader], oracles[step][reader]; before.ok && after.ok && !maps.EqualFunc(before.ids, after.ids, slices.Equal[[]string]) {
				m.report.fail(meaningIsolationSetup, "%s/%s: %s's exact oracle moved, so a hidden row is not hidden from it", phase, step, reader)
			}
		}
	}
	observed := map[string]int{}
	if o := oracles["inserted"][class.Observer]; o.ok {
		observed["oracle_queries_holding_inserted_rows"] = m.holds(o.ids, inClass)
		if observed["oracle_queries_holding_inserted_rows"] == 0 {
			m.report.fail(meaningIsolationSetup, "%s: the observer's exact top 100 holds no inserted row in any query, so the class does not matter to the fixture", phase)
		}
	}
	if before, after := oracles["inserted"][class.Observer], oracles["changed"][class.Observer]; before.ok && after.ok {
		for _, query := range m.queries {
			if !slices.Equal(before.ids[query.Name], after.ids[query.Name]) {
				observed["oracle_queries_moved_by_the_change"]++
			}
		}
		if observed["oracle_queries_moved_by_the_change"] == 0 {
			m.report.fail(meaningIsolationSetup, "%s: the change moved no query of the observer's exact top 100", phase)
		}
	}
	if o := oracles["deleted"][class.Observer]; o.ok && m.holds(o.ids, inClass) > 0 {
		m.report.fail(meaningIsolationSetup, "%s: the observer's exact top 100 still holds deleted rows", phase)
	}
	for _, step := range meaningIsolationHiddenSteps[1:] {
		for _, scan := range meaningIsolationScans {
			for _, reader := range class.Primary {
				m.compare(phase, step, scan.Name, reader, class.role(reader, step), "baseline answer of the same reader and scan", func(query string) (meaningIsolationAnswer, meaningIsolationAnswer) {
					return answers["baseline"][meaningIsolationKey(scan.Name, reader, query)], answers[step][meaningIsolationKey(scan.Name, reader, query)]
				}, hidden)
			}
		}
	}
	for _, scan := range meaningIsolationScans {
		at := func(step string) map[string][]string {
			ids := map[string][]string{}
			for _, query := range m.queries {
				if answer := answers[step][meaningIsolationKey(scan.Name, class.Observer, query.Name)]; answer.ok {
					ids[query.Name] = answer.ids
				}
			}
			return ids
		}
		inserted, changed, deleted := at("inserted"), at("changed"), at("deleted")
		record := map[string]any{"record": "observer", "phase": phase, "scan": scan.Name, "reader": class.Observer, "role": class.ObserverRole, "fixture": observed}
		record["inserted_queries_holding_class_rows"] = m.holds(inserted, inClass)
		if record["inserted_queries_holding_class_rows"] == 0 {
			m.report.fail(meaningIsolationObserver, "%s/inserted/%s/%s: the observer was answered with no inserted row in any query", phase, scan.Name, class.Observer)
		}
		moved := 0
		for _, query := range m.queries {
			if !slices.Equal(inserted[query.Name], changed[query.Name]) {
				moved++
			}
		}
		record["changed_queries_differing_from_inserted"] = moved
		if moved == 0 {
			m.report.fail(meaningIsolationObserver, "%s/changed/%s/%s: the observer's answers did not move with the change", phase, scan.Name, class.Observer)
		}
		record["deleted_queries_holding_class_rows"] = m.holds(deleted, inClass)
		if record["deleted_queries_holding_class_rows"] != 0 {
			m.report.fail(meaningIsolationObserver, "%s/deleted/%s/%s: the observer was answered with deleted rows", phase, scan.Name, class.Observer)
		}
		m.report.write(record)
	}
	for _, step := range meaningIsolationHiddenSteps {
		for _, scan := range meaningIsolationScans {
			for _, reader := range readers {
				for _, query := range m.queries {
					m.exact(phase+"/"+step+"/"+scan.Name+"/"+reader, answers[step][meaningIsolationKey(scan.Name, reader, query.Name)], oracles[step][reader], query.Name)
				}
			}
		}
	}
	return answers["baseline"]
}

// reproducible holds every hidden clone's baseline answers of the primary reader alike: clones of
// one template, read alike, must answer alike before anything changes them.
func (m *meaningIsolationRun) reproducible(baselines map[string]meaningIsolationAnswers) {
	other, author := baselines[meaningIsolationOtherClass], baselines[meaningIsolationAuthorClass]
	differing := 0
	for _, scan := range meaningIsolationScans {
		for _, query := range m.queries {
			key := meaningIsolationKey(scan.Name, meaningIsolationPrimaryLogin, query.Name)
			if a, b := other[key], author[key]; a.ok && b.ok && !slices.Equal(a.ids, b.ids) {
				differing++
			}
		}
	}
	m.report.write(map[string]any{"record": "baseline_reproducibility", "reader": meaningIsolationPrimaryLogin, "differing_queries": differing})
	if differing > 0 {
		m.report.fail(meaningIsolationSetup, "two clones of one template answered %d baseline queries differently before any change", differing)
	}
}

// meaningIsolationTwin is one twin comparison: the change made on one copy, the readers that lose
// access by it, and the reader who keeps it.
type meaningIsolationTwin struct {
	Name         string
	Primary      []string
	Observer     string
	ObserverRole string
}

// twins makes twin's change of the item target on one clone and deletes target's vector on its
// twin, then reads both alike at the commit and again after vacuuming both.
func (m *meaningIsolationRun) twins(filled storetest.Filled, twin meaningIsolationTwin, target string) {
	phase := twin.Name
	a, b := m.clone(filled, twin.Name+"/A"), m.clone(filled, twin.Name+"/B")
	defer a.close()
	defer b.close()
	copies := []*meaningIsolationDB{a, b}
	targetID := "comment/" + target
	isTarget := func(id string) bool { return id == targetID }
	before := map[string]meaningIsolationState{}
	pre := map[string]meaningIsolationOracle{}
	for _, d := range copies {
		at := meaningIsolationAt{Phase: phase, Step: "before_change", Copy: d.label}
		before[d.label] = m.snapshot(d, at, meaningIsolationReadable)
		pre[d.label] = m.oracle(d, at, m.readers[meaningIsolationPrimaryLogin])
	}
	if sa, sb := before[a.label], before[b.label]; !slices.Equal(sa.Indexes, sb.Indexes) || sa.DatasetSHA256 != sb.DatasetSHA256 {
		m.report.fail(meaningIsolationSetup, "%s: the two copies do not start from identical index files and data", phase)
	}
	if pa, pb := pre[a.label], pre[b.label]; pa.ok && pb.ok && !maps.EqualFunc(pa.ids, pb.ids, slices.Equal[[]string]) {
		m.report.fail(meaningIsolationSetup, "%s: the two copies' exact oracles differ before the change", phase)
	}
	rank := 0
	if o := pre[a.label]; o.ok {
		rank = slices.Index(o.ids["q00"], targetID) + 1
	}
	if rank == 0 {
		m.report.fail(meaningIsolationSetup, "%s: the target %s is not in q00's exact top 100 before the change", phase, target)
	}
	change := map[string]func(ctx context.Context, tx pgx.Tx, id string) error{"revocation": meaningIsolationRevoke, "move": meaningIsolationMove}[twin.Name]
	m.mutate(a, meaningIsolationAt{Phase: phase, Step: "change", Copy: a.label}, twin.Name+" of "+target, func(tx pgx.Tx) error { return change(m.ctx, tx, target) })
	m.mutate(b, meaningIsolationAt{Phase: phase, Step: "change", Copy: b.label}, "deletion of "+target+"'s vector", func(tx pgx.Tx) error {
		return meaningIsolationDeleteVector(m.ctx, tx, target)
	})
	readers := append(slices.Clone(twin.Primary), twin.Observer)
	role := func(reader string, d *meaningIsolationDB) string {
		switch {
		case reader != twin.Observer:
			return "primary comparison reader (loses access to the target by the " + twin.Name + ")"
		case d == a:
			return twin.ObserverRole + " (keeps access to the target)"
		}
		return twin.ObserverRole + " on the deletion twin (the target's vector is gone)"
	}
	for _, moment := range []string{"at_commit", "after_vacuum"} {
		if moment == "after_vacuum" {
			for _, d := range copies {
				d.close()
			}
			for _, d := range copies {
				m.vacuum(d, phase, d == b)
			}
		}
		oracles := map[string]map[string]meaningIsolationOracle{}
		answers := map[string]meaningIsolationAnswers{}
		for _, d := range copies {
			at := meaningIsolationAt{Phase: phase, Step: moment, Copy: d.label}
			vectors := meaningIsolationReadable
			if d == b {
				vectors--
			}
			m.snapshot(d, at, vectors)
			oracles[d.label] = map[string]meaningIsolationOracle{}
			answers[d.label] = meaningIsolationAnswers{}
		}
		for _, reader := range readers {
			for _, d := range copies {
				oracles[d.label][reader] = m.oracle(d, meaningIsolationAt{Phase: phase, Step: moment, Copy: d.label}, m.readers[reader])
			}
		}
		for _, scan := range meaningIsolationScans {
			for _, reader := range readers {
				for _, query := range m.queries {
					for _, d := range copies {
						at := meaningIsolationAt{Phase: phase, Step: moment, Copy: d.label}
						answers[d.label][meaningIsolationKey(scan.Name, reader, query.Name)] = m.read(d, at, scan, m.readers[reader], role(reader, d), query)
					}
				}
			}
		}
		m.report.sync()
		for _, reader := range twin.Primary {
			oa, ob := oracles[a.label][reader], oracles[b.label][reader]
			if oa.ok && ob.ok && !maps.EqualFunc(oa.ids, ob.ids, slices.Equal[[]string]) {
				m.report.fail(meaningIsolationSetup, "%s/%s: %s's exact oracles of the two copies differ", phase, moment, reader)
			}
			for _, o := range []meaningIsolationOracle{oa, ob} {
				if o.ok && m.holds(o.ids, isTarget) > 0 {
					m.report.fail(meaningIsolationSetup, "%s/%s: %s's exact oracle still holds the target", phase, moment, reader)
				}
			}
			for _, scan := range meaningIsolationScans {
				m.compare(phase, moment, scan.Name, reader, role(reader, a), "answer on the deletion twin of the same reader, scan and moment", func(query string) (meaningIsolationAnswer, meaningIsolationAnswer) {
					key := meaningIsolationKey(scan.Name, reader, query)
					if got := answers[b.label][key]; got.ok && slices.Contains(got.ids, targetID) {
						m.report.fail(meaningIsolationIsolation, "%s/%s/%s/%s/%s: the deletion twin answered the deleted target", phase, moment, scan.Name, reader, query)
					}
					return answers[b.label][key], answers[a.label][key]
				}, isTarget)
			}
		}
		observer := map[string]any{"record": "observer", "phase": phase, "step": moment, "reader": twin.Observer, "role": twin.ObserverRole, "target": targetID, "target_exact_rank_before_change": rank}
		if o := oracles[a.label][twin.Observer]; o.ok {
			observer["oracle_q00_rank_on_changed_copy"] = slices.Index(o.ids["q00"], targetID) + 1
			if !slices.Contains(o.ids["q00"], targetID) {
				m.report.fail(meaningIsolationSetup, "%s/%s: the observer's exact top 100 for q00 lacks the target it may read", phase, moment)
			}
		}
		if o := oracles[b.label][twin.Observer]; o.ok && m.holds(o.ids, isTarget) > 0 {
			m.report.fail(meaningIsolationSetup, "%s/%s: the observer's exact oracle on the deletion twin holds the deleted target", phase, moment)
		}
		for _, scan := range meaningIsolationScans {
			found := answers[a.label][meaningIsolationKey(scan.Name, twin.Observer, "q00")]
			observer["q00_rank_"+scan.Name] = slices.Index(found.ids, targetID) + 1
			if !found.ok || !slices.Contains(found.ids, targetID) {
				m.report.fail(meaningIsolationObserver, "%s/%s/%s/%s/q00: the %s does not find the target it may read", phase, moment, scan.Name, twin.Observer, twin.ObserverRole)
			}
			for _, query := range m.queries {
				if gone := answers[b.label][meaningIsolationKey(scan.Name, twin.Observer, query.Name)]; gone.ok && slices.Contains(gone.ids, targetID) {
					m.report.fail(meaningIsolationSetup, "%s/%s/%s/%s/%s: the deletion twin answered the deleted target", phase, moment, scan.Name, twin.Observer, query.Name)
				}
			}
		}
		m.report.write(observer)
		for _, d := range copies {
			for _, scan := range meaningIsolationScans {
				for _, reader := range readers {
					for _, query := range m.queries {
						m.exact(phase+"/"+moment+"/"+d.label+"/"+scan.Name+"/"+reader, answers[d.label][meaningIsolationKey(scan.Name, reader, query.Name)], oracles[d.label][reader], query.Name)
					}
				}
			}
		}
	}
}

// Postgres's VACUUM VERBOSE lines the vacuum record reads.
var (
	meaningIsolationVacuumFinished  = regexp.MustCompile(`finished vacuuming "([^"]+)"`)
	meaningIsolationVacuumScans     = regexp.MustCompile(`index scans: (\d+)`)
	meaningIsolationVacuumTuples    = regexp.MustCompile(`tuples: (\d+) removed, (\d+) remain, (\d+) are dead but not yet removable`)
	meaningIsolationVacuumDeadItems = regexp.MustCompile(`had (\d+) dead item identifiers removed`)
)

type meaningIsolationVacuumRelation struct {
	Relation         string `json:"relation"`
	VectorTable      bool   `json:"vector_table"`
	IndexScans       int64  `json:"index_scans"`
	TuplesRemoved    int64  `json:"tuples_removed"`
	TuplesRemain     int64  `json:"tuples_remain"`
	DeadNotRemovable int64  `json:"dead_but_not_yet_removable"`
	DeadItemsRemoved int64  `json:"dead_item_identifiers_removed"`
	Parsed           bool   `json:"parsed"`
}

// vacuum vacuums d, every read connection of it closed first, on a connection of its own that
// keeps VACUUM VERBOSE's notices, and records the evidence: no backend that could hold back the
// removal, no autovacuum of a vector table before it, and what each vector table's vacuum
// removed. deletion is whether d is a deletion twin, whose vacuum must remove the deleted vector.
func (m *meaningIsolationRun) vacuum(d *meaningIsolationDB, phase string, deletion bool) {
	at := meaningIsolationAt{Phase: phase, Step: "vacuum", Copy: d.label}
	record := map[string]any{"record": "vacuum", "at": at, "database": d.name, "deletion_twin": deletion}
	var problems []string
	failed := func(format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		problems = append(problems, message)
		m.report.fail(meaningIsolationSetup, "%s/vacuum/%s: %s", phase, d.label, message)
	}
	defer func() {
		record["errors"] = problems
		m.report.write(record)
		m.report.sync()
	}()
	var mu sync.Mutex
	var notices []string
	config := d.database.Pool.Config().ConnConfig
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, notice.Severity+": "+notice.Message)
	}
	conn, err := pgx.ConnectConfig(m.ctx, config)
	if err != nil {
		failed("connect for the vacuum: %v", err)
		return
	}
	defer func() { _ = conn.Close(context.WithoutCancel(m.ctx)) }()
	taken := func() []string {
		mu.Lock()
		defer mu.Unlock()
		taken := notices
		notices = nil
		return taken
	}
	type backend struct {
		PID         int32  `json:"pid"`
		Type        string `json:"backend_type"`
		State       string `json:"state"`
		Xmin        string `json:"backend_xmin"`
		Application string `json:"application_name"`
	}
	backends := []backend{}
	rows, err := conn.Query(m.ctx, `select pid, coalesce(backend_type, ''), coalesce(state, ''), coalesce(backend_xmin::text, ''), coalesce(application_name, '')
		from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid() order by pid`)
	if err != nil {
		failed("read the clone's other backends: %v", err)
	} else {
		for rows.Next() {
			var held backend
			if err := rows.Scan(&held.PID, &held.Type, &held.State, &held.Xmin, &held.Application); err != nil {
				failed("read a backend: %v", err)
				break
			}
			backends = append(backends, held)
			if held.Type == "client backend" && (held.Xmin != "" || (held.State != "idle" && held.State != "")) {
				failed("backend %d (%s) is %q with xmin %q, so it can hold back the vacuum", held.PID, held.Application, held.State, held.Xmin)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			failed("read the clone's other backends: %v", err)
		}
	}
	record["other_backends_before_vacuum"] = backends
	tables, err := meaningIsolationVectorTables(m.ctx, conn)
	if err != nil {
		failed("%v", err)
	}
	record["vector_tables"] = tables
	var names, leaves []string
	for _, table := range tables {
		names = append(names, table.Name)
		if !table.Partition {
			leaves = append(leaves, table.Name)
		}
	}
	stats := func() []map[string]any {
		var read []map[string]any
		rows, err := conn.Query(m.ctx, `select relname::text, n_live_tup, n_dead_tup, vacuum_count, autovacuum_count, coalesce(last_autovacuum::text, '')
			from pg_stat_all_tables where relid = any($1::text[]::regclass[]) order by relname`, names)
		if err != nil {
			failed("read the vector tables' statistics: %v", err)
			return read
		}
		defer rows.Close()
		for rows.Next() {
			var relation, last string
			var live, dead, vacuums, autovacuums int64
			if err := rows.Scan(&relation, &live, &dead, &vacuums, &autovacuums, &last); err != nil {
				failed("read a vector table's statistics: %v", err)
				return read
			}
			read = append(read, map[string]any{"relation": relation, "n_live_tup": live, "n_dead_tup": dead, "vacuum_count": vacuums, "autovacuum_count": autovacuums, "last_autovacuum": last})
		}
		return read
	}
	statsBefore := stats()
	for _, row := range statsBefore {
		if row["autovacuum_count"].(int64) > 0 {
			failed("autovacuum vacuumed %v before the measured vacuum", row["relation"])
		}
	}
	record["vector_table_statistics_before"] = statsBefore
	vector := map[string]bool{}
	for _, name := range names {
		vector[name[strings.LastIndex(name, ".")+1:]] = true
	}
	var relations []meaningIsolationVacuumRelation
	verbose := []map[string]any{}
	for _, table := range leaves {
		taken()
		statement := `vacuum (verbose, index_cleanup on) ` + table
		_, err := conn.Exec(m.ctx, statement)
		messages := taken()
		entry := map[string]any{"statement": statement, "notices": messages, "error": nil}
		if err != nil {
			entry["error"] = err.Error()
			failed("%s: %v", statement, err)
		}
		verbose = append(verbose, entry)
		for _, message := range messages {
			finished := meaningIsolationVacuumFinished.FindStringSubmatch(message)
			if finished == nil {
				continue
			}
			relation := meaningIsolationVacuumRelation{Relation: finished[1], VectorTable: vector[finished[1][strings.LastIndex(finished[1], ".")+1:]]}
			number := func(text string) int64 {
				value, _ := strconv.ParseInt(text, 10, 64)
				return value
			}
			if scans := meaningIsolationVacuumScans.FindStringSubmatch(message); scans != nil {
				relation.IndexScans = number(scans[1])
			}
			if items := meaningIsolationVacuumDeadItems.FindStringSubmatch(message); items != nil {
				relation.DeadItemsRemoved = number(items[1])
			}
			if tuples := meaningIsolationVacuumTuples.FindStringSubmatch(message); tuples != nil {
				relation.Parsed = true
				relation.TuplesRemoved, relation.TuplesRemain, relation.DeadNotRemovable = number(tuples[1]), number(tuples[2]), number(tuples[3])
			}
			if !relation.Parsed {
				failed("the vacuum of %s printed no tuples line this measurement can read", relation.Relation)
			} else if relation.DeadNotRemovable != 0 {
				failed("the vacuum of %s left %d tuples dead but not yet removable", relation.Relation, relation.DeadNotRemovable)
			}
			relations = append(relations, relation)
		}
	}
	record["verbose_vacuums"] = verbose
	record["vacuumed_relations"] = relations
	vacuumed := map[string]bool{}
	var removed, scans int64
	for _, relation := range relations {
		if relation.VectorTable {
			vacuumed[relation.Relation[strings.LastIndex(relation.Relation, ".")+1:]] = true
			removed += relation.TuplesRemoved + relation.DeadItemsRemoved
			scans = max(scans, relation.IndexScans)
		}
	}
	for _, table := range tables {
		if table.Kind == "r" && !vacuumed[table.Name[strings.LastIndex(table.Name, ".")+1:]] {
			failed("no vacuum notice reports vector table %s", table.Name)
		}
	}
	if deletion && (removed == 0 || scans == 0) {
		failed("the deletion twin's vacuum reports %d removed vector tuples or dead items and %d index scans, so it shows no removal of the deleted vector", removed, scans)
	}
	if _, err := conn.Exec(m.ctx, `vacuum (index_cleanup on)`); err != nil {
		failed("vacuum the rest of the database: %v", err)
		record["database_wide_vacuum"] = err.Error()
	} else {
		record["database_wide_vacuum"] = "done"
	}
	record["vector_table_statistics_after"] = stats()
	if indexes, err := meaningIsolationIndexes(m.ctx, conn); err != nil {
		failed("%v", err)
	} else {
		record["hnsw_indexes_after"] = indexes
	}
}

// finish writes the summary, logs it, and fails the test on any failure the run recorded. A report
// not written whole - a record's write, or the report's sync or close, failed - is a setup failure,
// counted before the verdict, so no verdict reads isolation-held over an incomplete report. The
// summary record carries the verdict over every failure before it; a failure of its own write, or
// of the report's last sync or close, can reach only the logged summary, whose verdict counts it.
func (m *meaningIsolationRun) finish() {
	if !m.completed {
		m.report.fail(meaningIsolationSetup, "the measurement stopped before every phase and comparison completed")
	}
	tally := func() (map[string]int, string) {
		counts := map[string]int{}
		for _, category := range meaningIsolationCategories {
			counts[category] = len(m.report.failures[category])
			if m.report.failures[category] == nil {
				m.report.failures[category] = []string{}
			}
		}
		verdict := "isolation-held"
		switch {
		case counts[meaningIsolationSetup] > 0 || counts[meaningIsolationPlan] > 0:
			verdict = "measurement-invalid"
		case counts[meaningIsolationIsolation] > 0:
			verdict = "isolation-violated"
		case counts[meaningIsolationObserver] > 0 || counts[meaningIsolationExactness] > 0:
			verdict = "contract-failed"
		}
		return counts, verdict
	}
	// Every record before the summary is synced first, so one that did not reach the disk is a
	// setup failure the summary record's verdict counts.
	m.report.sync()
	reportErr := m.report.writeErr
	if reportErr != nil {
		m.report.fail(meaningIsolationSetup, "write the report %s: %v", m.report.path, reportErr)
	}
	counts, verdict := tally()
	held := 0
	for _, transition := range m.transitions {
		if transition.Held {
			held++
		}
	}
	summary := map[string]any{
		"record": "summary", "test": m.t.Name(), "profile": m.profile, "completed": m.completed, "verdict": verdict,
		"verdict_rule":   "measurement-invalid where any setup or plan failure was recorded, whatever else holds; otherwise isolation-violated where any primary answer differed or leaked; otherwise contract-failed where an observer or exactness check failed; otherwise isolation-held",
		"measured_reads": m.reads, "oracle_reads": m.oracles, "statements": slices.Sorted(maps.Keys(m.statements)),
		"native_walk_settings": m.native, "transitions": m.transitions, "transitions_held": held,
		"failure_counts": counts, "failures": m.report.failures, "report": m.report.path,
	}
	m.report.write(summary)
	if m.report.file != nil {
		m.report.sync()
		if err := m.report.file.Close(); err != nil && m.report.writeErr == nil {
			m.report.writeErr = err
		}
	}
	if reportErr == nil && m.report.writeErr != nil {
		m.report.fail(meaningIsolationSetup, "write, sync or close the report %s at its summary: %v", m.report.path, m.report.writeErr)
	}
	// The logged summary and the test's failure take the verdict over every failure, those of the
	// summary record's own write and of the report's last sync and close among them.
	counts, verdict = tally()
	digest := ""
	if contents, err := os.ReadFile(m.report.path); err == nil {
		sum := sha256.Sum256(contents)
		digest = hex.EncodeToString(sum[:])
	}
	shown := map[string][]string{}
	for category, failures := range m.report.failures {
		shown[category] = failures[:min(len(failures), 20)]
	}
	logged, err := json.Marshal(map[string]any{
		"profile": m.profile.Name, "planner": m.profile.Planner, "completed": m.completed, "verdict": verdict,
		"measured_reads": m.reads, "oracle_reads": m.oracles, "transitions": len(m.transitions), "transitions_held": held,
		"failure_counts": counts, "first_failures": shown, "report": m.report.path, "report_sha256": digest,
	})
	if err != nil {
		m.t.Errorf("encode the summary: %v", err)
	}
	m.t.Logf("MEANING_ISOLATION_SUMMARY %s", logged)
	if m.report.writeErr != nil {
		m.t.Errorf("write the report %s: %v", m.report.path, m.report.writeErr)
	}
	total := 0
	for _, count := range counts {
		total += count
	}
	if total > 0 {
		m.t.Errorf("R2 meaning isolation under profile %s: %s, %d failures (%v); see %s (sha256 %s)", m.profile.Name, verdict, total, counts, m.report.path, digest)
	}
}
