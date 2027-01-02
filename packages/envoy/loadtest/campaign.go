package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/oauth2"
)

const (
	campaignSchema       = "loadgen-campaign/1"
	campaignStateFile    = "state.json"
	campaignResultFile   = "shapes-result.md"
	campaignPostDatabase = "post-database.md"
	campaignPostStorage  = "post-storage.md"
	campaignEstimateFile = "estimate.json"

	campaignDeleteAfter = 35 * time.Hour
	// The scratch-instance tool lets an instance live 191 hours where its name's part starts with
	// campaignPreparedPart, which only a create may give, and 36 hours otherwise.
	campaignCopyDeleteAfter = 72 * time.Hour
	campaignCopyLifeMax     = 191 * time.Hour
	campaignPrepareMax      = 84 * time.Hour // cluster.sh's PREPARE_MAX_SECONDS
	campaignPreparedPart    = "prepared-"
	campaignCopyStands      = 26 * time.Hour
	campaignAfterMultiply   = 10 * time.Hour
	campaignIndexAllowance  = 15 * time.Hour
	campaignCloneLife       = 12 * time.Hour
	campaignReadyTier       = "db-custom-2-7680" // where a finished prepared copy waits for its clones, each of which gets its own
	campaignFetchReads      = 10
	campaignDelayFault      = "GET /api/v1/search=2s"
	campaignRegion          = "us-west1"

	campaignExitStopped  = 3
	campaignExitNextDump = 4
	campaignExitWaits    = 5

	campaignMinWarmup     = campaignDuration(30 * time.Minute)
	campaignAlignMax      = "ALIGN_MAX"
	campaignSQLAdmin      = "https://sqladmin.googleapis.com/v1"
	campaignEnvoyImages   = "ghcr.io/cybermonklabs/legion/envoy"
	campaignManifestTypes = "application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json," +
		"application/vnd.docker.distribution.manifest.v2+json,application/vnd.oci.image.manifest.v1+json"

	campaignPrewarmRead  = 128 << 10
	campaignSessionMiBps = 87.67
	campaignProbeMs      = 2.0
)

const (
	campaignRolePrepare = "prepare"
	campaignRoleDerive  = "derive"
	campaignRoleShape   = "shape"
	campaignRoleRecall  = "recall"
	campaignRoleDelete  = "delete"

	campaignFileSearchEnv = "DISPATCH_FILE_SEARCH"

	jobCreating  = "creating"
	jobQueued    = "queued"
	jobRunning   = "running"
	jobSucceeded = "succeeded"
	jobFailed    = "failed"
	jobAbsent    = "absent"
	jobLate      = "late"
)

type campaignDuration time.Duration

func (d campaignDuration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

func (d *campaignDuration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = campaignDuration(v)
	return err
}

type campaignConfig struct {
	Table               string            `json:"table"`
	Project             string            `json:"project"`
	LogView             string            `json:"log_view,omitempty"`
	ProdInstance        string            `json:"prod_instance"`
	ProdAddress         string            `json:"prod_address"`
	InstancePrefix      string            `json:"instance_prefix"`
	ToolConfigMap       string            `json:"tool_configmap"`
	ToolKey             string            `json:"tool_key"`
	ScratchSQLImage     string            `json:"scratch_sql_image,omitempty"`
	Namespace           string            `json:"namespace"`
	Context             string            `json:"context"`
	SQLProxy            *campaignSQLProxy `json:"sql_proxy,omitempty"`
	StorageCap          float64           `json:"storage_cap,omitempty"`
	StorageCapSource    string            `json:"storage_cap_source,omitempty"`
	RoomReserve         campaignAsk       `json:"room_reserve,omitempty"`
	HubGrowth           string            `json:"hub_growth,omitempty"`
	Hub                 *campaignHubFile  `json:"hub,omitempty"`
	DryRun              bool              `json:"dry_run,omitempty"`
	RecallOnly          bool              `json:"recall_only,omitempty"`
	OneRecallCheck      bool              `json:"one_recall_check,omitempty"`
	RecallHost          string            `json:"recall_host,omitempty"`
	NoControls          bool              `json:"no_controls,omitempty"`
	FirstAlone          string            `json:"first_alone,omitempty"`
	FirstAuto           bool              `json:"first_auto,omitempty"`
	FirstCutoff         *time.Time        `json:"first_cutoff,omitempty"`
	LeaveInstance       string            `json:"leave_instance,omitempty"`
	RehearsalReport     string            `json:"rehearsal_report,omitempty"`
	DryRunShared        string            `json:"dry_run_shared,omitempty"`
	DryRunSteps         string            `json:"dry_run_steps,omitempty"`
	TenTimesSteps       string            `json:"ten_times_steps,omitempty"`
	ClusterSh           string            `json:"cluster_sh"`
	Image               string            `json:"image"`
	DispatchImage       string            `json:"dispatch_image"`
	BaseCommit          string            `json:"base_commit"`
	JobDeadline         campaignDuration  `json:"job_deadline"`
	CopyLife            campaignDuration  `json:"copy_life,omitempty"`
	M1Life              campaignDuration  `json:"m1_life,omitempty"`
	AfterMultiply       campaignDuration  `json:"after_multiply,omitempty"`
	IndexAllowance      campaignDuration  `json:"index_allowance,omitempty"`
	PrepareStopFirst    float64           `json:"prepare_stop_first_usd,omitempty"`
	PrepareHours        string            `json:"prepare_hours,omitempty"`
	FirstRunsBy         string            `json:"first_runs_by,omitempty"`
	RunLife             campaignDuration  `json:"run_life,omitempty"`
	UpArgs              []string          `json:"up_args"`
	ReplayArgs          []string          `json:"replay_args"`
	PrepareArgs         []string          `json:"prepare_args"`
	APrimeSQL           string            `json:"aprime_sql,omitempty"`
	NeighbourProfile    string            `json:"neighbour_profile,omitempty"`
	NeighbourSchemaArgs []string          `json:"neighbour_schema_args,omitempty"`
	NeighbourTier       string            `json:"neighbour_tier,omitempty"`
	NeighbourTierRuling string            `json:"neighbour_tier_ruling,omitempty"`
	NeighbourReleases   string            `json:"neighbour_releases,omitempty"`
	FirstWaveWaits      string            `json:"first_wave_waits"`
	CopyTier            string            `json:"copy_tier"`
	HyperdiskTier       string            `json:"hyperdisk_copy_tier,omitempty"`
	CopyStorageGB       int64             `json:"copy_storage_gb"`
	CopyTime            campaignDuration  `json:"copy_time"`
	Clone               campaignDuration  `json:"clone"`
	Warmup              campaignDuration  `json:"warmup"`
	Window              campaignDuration  `json:"window"`
	Schedule            string            `json:"schedule,omitempty"`
	ScheduleStart       int               `json:"schedule_start_minute"`
	ScheduleFullCount   string            `json:"schedule_full_count,omitempty"`
	MixTopUpSHA256      string            `json:"mix_top_up_sha256,omitempty"`
	SearchProfileSHA256 string            `json:"search_profile_sha256,omitempty"`
	EditDocumentsSHA256 string            `json:"edit_documents_sha256,omitempty"`
	Rehearsal           string            `json:"rehearsal,omitempty"`
	ScopeBytes          campaignPerShape  `json:"scope_bytes"`
	ColdReadRate        campaignPerShape  `json:"cold_read_rate"`
	Loads               *campaignLoads    `json:"loads,omitempty"`
	Headroom            []string          `json:"headroom"`
	HeadroomMix         []string          `json:"headroom_mix,omitempty"`
	HeadroomDuration    campaignDuration  `json:"headroom_duration"`
	MemorySplit         string            `json:"connection_memory_split,omitempty"`
	PrewarmDuration     campaignDuration  `json:"prewarm_duration"`
	PrewarmAt           campaignDuration  `json:"prewarm_at"`
	PrewarmSessionMiBps float64           `json:"prewarm_session_mibps"`
	PrewarmProbeMs      float64           `json:"prewarm_probe_ms"`
	HarnessLoadgen      string            `json:"harness_loadgen"`
	DegradedEvidence    string            `json:"degraded_evidence"`
	RulesSeedDSNFile    string            `json:"rules_seed_dsn_file"`
	NamedChanges        string            `json:"named_changes"`
	SessionSpread       string            `json:"session_spread,omitempty"`
	SessionsFloor       int               `json:"sessions_floor,omitempty"`
	BusiestSessionLimit float64           `json:"busiest_session_limit,omitempty"`
	VersionPass         string            `json:"version_pass"`
	VersionPassReason   string            `json:"version_pass_reason,omitempty"`
	ServerCommit        string            `json:"server_commit"`
	Repo                string            `json:"repo"`
	PublicProjects      string            `json:"public_projects,omitempty"`
	Floors              string            `json:"floors"`
	RecallCommand       string            `json:"recall_command,omitempty"`
	RecallLauncher      bool              `json:"recall_launcher,omitempty"`
	RecallEvidenceGiB   int64             `json:"recall_evidence_gib,omitempty"`
	RecallRootIssue     string            `json:"recall_root_issue,omitempty"`
	Issue               string            `json:"issue,omitempty"`
	RecallInputs        []string          `json:"recall_inputs,omitempty"`
	RecallSource        string            `json:"recall_source,omitempty"`
	RecallCommit        string            `json:"recall_commit,omitempty"`
	RecallGOARCH        string            `json:"recall_goarch,omitempty"`
	RecallBuildLock     string            `json:"recall_build_lock,omitempty"`
	RecallTime          campaignDuration  `json:"recall_time,omitempty"`
	ReadyMax            campaignDuration  `json:"ready_max,omitempty"`
	AfterHourBound      campaignDuration  `json:"after_hour_bound"`
	AfterHourCollection campaignDuration  `json:"after_hour_collection"`
	AfterHourRestart    campaignDuration  `json:"after_hour_restart"`
	DepthConstants      map[string]string `json:"depth_constants,omitempty"`
	StandIns            map[string]int64  `json:"stand_ins,omitempty"`
	RecallDryRun        string            `json:"recall_dry_run,omitempty"`
	NeighbourPrefix     string            `json:"neighbour_prefix"`
	MarkSQL             string            `json:"mark_sql"`
	MarkSource          string            `json:"mark_source"`
	GuardSQL            string            `json:"guard_sql"`
	GuardSource         string            `json:"guard_source"`
}

type campaignState struct {
	Schema          string                   `json:"schema"`
	ID              string                   `json:"id"`
	StartedAt       time.Time                `json:"started_at"`
	Config          campaignConfig           `json:"config"`
	Checks          *campaignChecks          `json:"checks"`
	Estimate        *campaignEstimate        `json:"estimate"`
	CopyHourUSD     map[string]float64       `json:"copy_hour_usd,omitempty"`
	Catalog         *campaignCatalog         `json:"catalog"`
	NeighbourSchema string                   `json:"neighbour_schema,omitempty"`
	InstancesAfter  string                   `json:"instances_after,omitempty"`
	CheckFault      string                   `json:"check_fault,omitempty"`
	AloneExtra      string                   `json:"alone_extra,omitempty"`
	NeighbourRuled  string                   `json:"neighbour_ruled,omitempty"`
	HeldRulings     []string                 `json:"held_rulings,omitempty"`
	WindowRulings   []string                 `json:"window_rulings,omitempty"`
	WindowQuestions []campaignWindowQuestion `json:"window_questions,omitempty"`
	DegradedRuling  string                   `json:"degraded_ruling,omitempty"`
	InstanceLoad    *campaignInstanceLoad    `json:"instance_load,omitempty"`
	WalkDepth       *campaignWalkDepth       `json:"walk_depth,omitempty"`
	FirstPassed     string                   `json:"first_passed,omitempty"`
	FirstGate       *campaignFirstGate       `json:"first_gate,omitempty"`
	WordRuns        []campaignWordRun        `json:"word_runs,omitempty"`
	CatalogPair     *campaignCatalogPair     `json:"catalog_pair,omitempty"`
	StopResolutions []string                 `json:"stop_resolutions,omitempty"`
	CaseNone        []string                 `json:"case_none,omitempty"`
	CopyRulings     []string                 `json:"copy_rulings,omitempty"`
	KeepCopy        string                   `json:"keep_copy,omitempty"`
	CopyJob         string                   `json:"copy_job,omitempty"`
	RecallFixes     []string                 `json:"recall_fixes,omitempty"`
	RecallVersions  []*campaignRecallVersion `json:"recall_versions,omitempty"`
	SwapAgain       []string                 `json:"swap_again,omitempty"`
	Records         *campaignRecordsClaim    `json:"records,omitempty"`
	ProductionFlags []campaignFlagsReading   `json:"production_flags,omitempty"`
	HandOver        *campaignHandOver        `json:"hand_over,omitempty"`
	LeftReadings    []campaignLeftReading    `json:"left_readings,omitempty"`
	LogRun          int                      `json:"log_run,omitempty"`
	Dumps           []*campaignDump          `json:"dumps"`
	Jobs            []*campaignJob           `json:"jobs"`
	Waves           []*campaignWaveState     `json:"waves"`
	Reports         []string                 `json:"reports"`
	ReportDue       bool                     `json:"report_due,omitempty"`
	SecondRun       []string                 `json:"second_run"`
	Taken           string                   `json:"taken,omitempty"`
	FailureStops    map[string]string        `json:"failure_stops"`
	Stops           []campaignStop           `json:"stops"`
	Outcome         *campaignOutcome         `json:"outcome"`
	Decisions       []campaignDecision       `json:"decisions"`
}

type campaignChecks struct {
	At                     time.Time         `json:"at"`
	QueryDelays            string            `json:"query_delays"`
	DegradedSearchLines    int               `json:"degraded_search_lines"`
	SearchLines            int               `json:"search_lines"`
	ProdInstanceNotScratch string            `json:"prod_instance_not_scratch"`
	BaseMergeBase          string            `json:"base_merge_base"`
	BaseImage              string            `json:"base_image"`
	BaseImageTag           string            `json:"base_image_tag"`
	Room                   campaignRoom      `json:"room"`
	Legs                   map[string]string `json:"legs"`
	DegradedOutside        []string          `json:"degraded_outside,omitempty"`
}

type campaignInstanceLoad struct {
	Dir       string                 `json:"dir"`
	Start     time.Time              `json:"start"`
	End       time.Time              `json:"end"`
	ReadAt    *time.Time             `json:"read_at,omitempty"`
	Unread    string                 `json:"unread,omitempty"`
	Baseline  float64                `json:"postgres_statements,omitempty"`
	Databases []campaignDatabaseLoad `json:"databases,omitempty"`
	Ruling    string                 `json:"ruling,omitempty"`
	RuledAt   *time.Time             `json:"ruled_at,omitempty"`
	Ruled     []string               `json:"ruled,omitempty"`
}

type campaignDatabaseLoad struct {
	Name           string  `json:"name"`
	Load           string  `json:"load"`
	Transactions   float64 `json:"transactions"`
	Statements     float64 `json:"statements"`
	Tuples         float64 `json:"tuples_written"`
	OutsidePair    bool    `json:"outside_pair,omitempty"`
	Neighbour      bool    `json:"neighbour,omitempty"`
	ReplayedSeries bool    `json:"replayed_series,omitempty"`
	Held           string  `json:"held,omitempty"`
	Holds          bool    `json:"holds,omitempty"`
}

type campaignCatalogPair struct {
	Source    string                    `json:"source"`
	Dir       string                    `json:"dir,omitempty"`
	ReadAt    time.Time                 `json:"read_at"`
	Chosen    string                    `json:"chosen,omitempty"`
	None      string                    `json:"none,omitempty"`
	Snapshots []campaignCatalogSnapshot `json:"snapshots,omitempty"`
	Databases []campaignCatalogDatabase `json:"databases,omitempty"`
}

type campaignCatalogSnapshot struct {
	Role      string    `json:"role"`
	File      string    `json:"file"`
	StartedAt time.Time `json:"started_at"`
	Complete  bool      `json:"complete"`
	SHA256    string    `json:"sha256"`
}

type campaignCatalogDatabase struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

const (
	campaignTransactionsMetric = "cloudsql.googleapis.com/database/postgresql/transaction_count"
	campaignStatementsMetric   = "cloudsql.googleapis.com/database/postgresql/statements_executed_count"
	campaignTuplesMetric       = "cloudsql.googleapis.com/database/postgresql/tuples_processed_count"
	campaignAlignDelta         = "ALIGN_DELTA"
	campaignMonitoringSettle   = 165 * time.Second

	campaignLoadHas      = "load"
	campaignLoadNoSeries = "no series"
)

var errCampaignNoBaseline = errors.New("the hour's reading is refused")

func loadHour(snapshot time.Time) (start, end time.Time) {
	return snapshot.Add(-time.Hour), snapshot
}

func newInstanceLoad(dir string, snapshot time.Time) *campaignInstanceLoad {
	start, end := loadHour(snapshot)
	return &campaignInstanceLoad{Dir: dir, Start: start, End: end}
}

func (c *campaign) instanceLoad() *campaignInstanceLoad {
	if c.st.InstanceLoad == nil {
		c.st.InstanceLoad = newInstanceLoad(c.path("inputs", "instance-load"), c.st.Dumps[0].Snapshot)
	}
	return c.st.InstanceLoad
}

type campaignPages struct {
	next  http.RoundTripper
	pages [][]byte
}

func (p *campaignPages) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := p.next.RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusOK {
		return resp, err
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, err
	}
	p.pages = append(p.pages, b)
	resp.Body = io.NopCloser(bytes.NewReader(b))
	return resp, nil
}

func (c *campaign) loadDue() bool {
	if c.st.Config.DryRun || c.st.Outcome != nil || (c.st.InstanceLoad != nil && c.st.InstanceLoad.ReadAt != nil) {
		return false
	}
	now := c.now()
	return !now.Before(c.st.Dumps[0].Snapshot.Add(campaignMonitoringSettle)) && (c.loadTried.IsZero() || !now.Before(c.loadTried.Add(c.poll)))
}

func (c *campaign) loadPages(ctx context.Context, l *campaignInstanceLoad) (map[string][]byte, error) {
	cfg := c.st.Config
	id := cloudsqlDatabaseID(cfg.Project, cfg.ProdInstance)
	tokens, err := c.tokens(ctx)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	pages := &campaignPages{next: transport}
	client := &http.Client{Timeout: shortClient.Timeout, Transport: pages}
	stored := map[string][]byte{}
	for _, s := range []struct{ metric, name string }{{campaignTransactionsMetric, neighbourSeriesTransactions}, {campaignStatementsMetric, neighbourSeriesStatements},
		{campaignTuplesMetric, neighbourSeriesTuplesProcessed}} {
		pages.pages = nil
		series, err := readCloudSQLSeriesBy(ctx, client, c.monitoring, tokens, cfg.Project, s.metric, campaignAlignDelta, id, "database", l.Start, l.End)
		if err == nil && len(series) == 0 {
			err = errNoCloudSQLSample(s.metric, id, l.Start, l.End)
		}
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		for _, page := range pages.pages {
			if err := json.Compact(&b, page); err != nil {
				return nil, err
			}
			b.WriteByte('\n')
		}
		stored[s.name+".jsonl"] = b.Bytes()
	}
	return stored, nil
}

func (c *campaign) readInstanceLoad(ctx context.Context) error {
	c.loadTried = c.now()
	l := c.instanceLoad()
	basis, err := c.loadBasis()
	if err != nil {
		return err
	}
	stored, err := c.loadPages(ctx, l)
	if err == nil {
		if err = l.keep(stored, basis); err != nil && !errors.Is(err, errCampaignNoBaseline) {
			return err
		}
	}
	if err != nil {
		l.Unread = err.Error()
		c.say("production's databases' load from %s to %s is not read: %s; no counted run starts until it is, and each advance reads it again", stampUTC(l.Start), stampUTC(l.End), l.Unread)
		return c.save()
	}
	at := c.now()
	l.ReadAt, l.Unread = &at, ""
	c.say("production's databases' load from %s to %s, beside %s's %.0f statements, its pages stored in %s: %s", stampUTC(l.Start), stampUTC(l.End),
		neighbourIdleBaseline, l.Baseline, l.Dir, l.summary())
	if len(l.held()) > 0 {
		c.say("FOR INFRA-7170'S ARCHITECT: %s", l.heldText())
	}
	return c.save()
}

type campaignLoadBasis struct {
	pair       []string
	replayed   map[string]bool
	held       map[string]string
	dispatchDB string
}

func (c *campaign) loadBasis() (campaignLoadBasis, error) {
	p, _, err := readNeighbourProfile(c.st.Config.NeighbourProfile)
	if err != nil {
		return campaignLoadBasis{}, err
	}
	b := campaignLoadBasis{replayed: map[string]bool{}, held: map[string]string{}, dispatchDB: p.Instance.DispatchDatabase}
	for _, d := range p.Databases {
		b.replayed[d.Name] = d.ReplayedSeries
		if d.Held != "" {
			b.held[d.Name] = d.Held
		}
	}
	if pair := c.st.CatalogPair; pair != nil {
		for _, d := range pair.Databases {
			b.pair = append(b.pair, d.Name)
		}
	}
	return b, nil
}

func (l *campaignInstanceLoad) keep(stored map[string][]byte, basis campaignLoadBasis) error {
	read := l.Dir + ".read"
	if err := os.RemoveAll(read); err != nil {
		return err
	}
	if err := os.MkdirAll(read, 0o755); err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(read, neighbourSeriesFetch), storedFetch{Start: l.Start.UTC(), End: l.End.UTC()}); err != nil {
		return err
	}
	for name, b := range stored {
		if err := os.WriteFile(filepath.Join(read, name), b, 0o644); err != nil {
			return err
		}
	}
	if err := l.measure(read, basis); err != nil {
		return errors.Join(err, os.RemoveAll(read))
	}
	if err := os.RemoveAll(l.Dir); err != nil {
		return err
	}
	return os.Rename(read, l.Dir)
}

func (l *campaignInstanceLoad) measure(dir string, basis campaignLoadBasis) error {
	fetch, err := readStoredFetch(dir)
	if err != nil {
		return err
	}
	stored := neighbourStored{fetch: fetch}
	for _, s := range []struct {
		name string
		into *[]storedSeries
	}{{neighbourSeriesTransactions, &stored.transactions}, {neighbourSeriesStatements, &stored.statements}, {neighbourSeriesTuplesProcessed, &stored.tuplesProcessed}} {
		if *s.into, err = readStoredSeries(dir, s.name); err != nil {
			return err
		}
	}
	f := stored.figuresAt(fetch.Start)
	baseline := f.statements[neighbourIdleBaseline].sum()
	if baseline == 0 {
		return fmt.Errorf("%w: %s holds no statement of %s from %s to %s, which the idle rule weighs each database's statements against", errCampaignNoBaseline,
			neighbourSeriesStatements, neighbourIdleBaseline, stampUTC(fetch.Start), stampUTC(fetch.End))
	}
	series := map[string]bool{}
	for _, byDB := range []map[string]neighbourMinutes{f.transactions, f.statements} {
		for name := range byDB {
			series[name] = true
		}
	}
	for name := range f.tuplesByOperation {
		series[name] = true
	}
	delete(series, "")
	load := func(name string) campaignDatabaseLoad {
		db := campaignDatabaseLoad{Name: name, Load: campaignLoadHas, Transactions: f.transactions[name].sum(), Statements: f.statements[name].sum(),
			Neighbour: neighbourGroupOf(name, basis.dispatchDB) != "", ReplayedSeries: basis.replayed[name], Held: basis.held[name]}
		for _, w := range neighbourWriteOperations {
			db.Tuples += f.tuplesByOperation[name][w.op].sum()
		}
		idle := neighbourIdle(db.Tuples, db.Statements, baseline)
		switch {
		case !series[name]:
			db.Load = campaignLoadNoSeries
		case idle:
			db.Load = neighbourSourceIdle
		}
		db.Holds = db.Neighbour && (db.Held != "" || (!idle && !db.ReplayedSeries))
		return db
	}
	var dbs []campaignDatabaseLoad
	for _, name := range basis.pair {
		dbs = append(dbs, load(name))
	}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		if !slices.Contains(basis.pair, name) {
			db := load(name)
			db.OutsidePair = true
			dbs = append(dbs, db)
		}
	}
	l.Baseline, l.Databases = baseline, dbs
	return nil
}

func (l *campaignInstanceLoad) held() []string {
	var out []string
	for _, db := range l.Databases {
		if db.Holds {
			out = append(out, db.Name)
		}
	}
	return out
}

func (l *campaignInstanceLoad) heldWhy() string {
	var hour, parts []string
	for _, db := range l.Databases {
		switch {
		case !db.Holds:
		case db.Held != "":
			parts = append(parts, fmt.Sprintf("%s, held by the neighbour profile: %s", db.Name, db.Held))
		default:
			hour = append(hour, fmt.Sprintf("%s (%.0f transactions, %.0f statements, %.0f tuples written)", db.Name, db.Transactions, db.Statements, db.Tuples))
		}
	}
	if len(hour) > 0 {
		parts = append([]string{fmt.Sprintf("in the hour from %s to %s, which ends at the first dump's snapshot, %s, each not idle beside %s's %.0f statements, had no series in the replayed hour",
			stampUTC(l.Start), stampUTC(l.End), strings.Join(hour, ", "), neighbourIdleBaseline, l.Baseline)}, parts...)
	}
	return strings.Join(parts, "; ")
}

func (l *campaignInstanceLoad) heldText() string {
	return l.heldWhy() + ": no counted run starts until INFRA-7170's architect rules on them (-resume -load-ruling REFERENCE)"
}

func (l *campaignInstanceLoad) summary() string {
	parts := make([]string, len(l.Databases))
	for i, db := range l.Databases {
		parts[i] = fmt.Sprintf("%s %s (%.0f transactions, %.0f statements, %.0f tuples written)", db.Name, db.Load, db.Transactions, db.Statements, db.Tuples)
		if db.OutsidePair {
			parts[i] += ", not in the newer catalog snapshot"
		}
		if db.Held != "" {
			parts[i] += ", held by the neighbour profile"
		}
		if db.Holds {
			parts[i] += ", holding the counted runs"
		}
	}
	return strings.Join(parts, "; ")
}

func (l *campaignInstanceLoad) attachText() string {
	var b strings.Builder
	b.WriteString("\n## Files to attach to the issue with this result\n\nFrom these alone, with the names of the newer catalog snapshot's databases that this result posts, a tester recomputes each database's load: " +
		"Cloud Monitoring's pages as the campaign read them, one a line, and the window it read. The catalog snapshot pair stays in the campaign's state and is attached to no issue.\n\n")
	if l == nil || l.ReadAt == nil {
		b.WriteString("None yet: the hour is not read.\n")
		return b.String()
	}
	for _, name := range []string{neighbourSeriesTransactions + ".jsonl", neighbourSeriesStatements + ".jsonl", neighbourSeriesTuplesProcessed + ".jsonl", neighbourSeriesFetch} {
		fmt.Fprintf(&b, "- `%s`\n", filepath.Join(l.Dir, name))
	}
	return b.String()
}

func (c *campaign) catalogText() string {
	p := c.st.CatalogPair
	if p == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## The catalog snapshot pair\n\n")
	if p.None != "" {
		fmt.Fprintf(&b, "The dry run runs on the neighbour profile's seed sizes: it holds no usable catalog snapshot pair from %s: %s.\n", p.Source, p.None)
	} else {
		fmt.Fprintf(&b, "From %s, read at %s and kept in the campaign's state, never attached to an issue: %s.\n\n", p.Source, stampUTC(p.ReadAt), p.Chosen)
		b.WriteString("| Snapshot | Started | Complete | SHA-256 |\n| --- | --- | --- | --- |\n")
		for _, s := range p.Snapshots {
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", s.Role, stampUTC(s.StartedAt), map[bool]string{true: "complete", false: "not complete"}[s.Complete], s.SHA256)
		}
		b.WriteString("\nEach database the newer snapshot names, with its state and, where it was not read, why:\n\n| Database | State | Reason |\n| --- | --- | --- |\n")
		for _, d := range p.Databases {
			fmt.Fprintf(&b, "| %s | %s | %s |\n", d.Name, d.State, cmp.Or(d.Reason, "-"))
		}
	}
	profile, _, err := readNeighbourProfile(c.st.Config.NeighbourProfile)
	if err != nil {
		fmt.Fprintf(&b, "\nThe neighbour profile does not read: %v.\n", err)
		return b.String()
	}
	fmt.Fprintf(&b, "\nThe sizes the neighbour profile took (%s):\n\n| Database | Sizes | Bytes |\n| --- | --- | ---: |\n", profile.Sizes.Rule)
	var writes, idle, held []string
	for _, d := range profile.Databases {
		var bytes int64
		for _, r := range d.Relations {
			bytes += r.Bytes
		}
		fmt.Fprintf(&b, "| %s | %s | %d |\n", d.Name, d.SizeSource, bytes)
		if d.Writes != nil {
			for _, op := range d.Writes.Operations {
				for _, t := range op.Tables {
					share := fmt.Sprintf("%.4g", t.Share)
					if t.Upserts != nil {
						share = fmt.Sprintf("%.0f upserts", t.Upserts.sum())
					}
					writes = append(writes, fmt.Sprintf("| %s | %s | %s | %d | %s |\n", d.Name, op.Operation, t.Table, t.Tuples, share))
				}
			}
		}
		if s := d.IdleSeries; s != nil {
			idle = append(idle, fmt.Sprintf("| %s | %s | %.0f | %.0f | %.0f | %.0f |\n", d.Name, d.SourceWhy, s.Transactions.sum(), s.Statements.sum(), s.Disk.sum(), s.BufferCache.sum()))
		}
		if d.Held != "" {
			held = append(held, fmt.Sprintf("| %s | %s |\n", d.Name, d.Held))
		}
	}
	if len(writes) > 0 {
		b.WriteString("\nEach operation's writes, divided across its tables by the pair's pg_stat_user_tables counts, each table's tuples between the two snapshots and its share, or the statements of one row that a table takes which the daemon upserts:\n\n" +
			"| Database | Operation | Table | Tuples | Share |\n| --- | --- | --- | ---: | ---: |\n" + strings.Join(writes, ""))
	}
	if len(idle) > 0 {
		b.WriteString("\nEach idle database, which carries no load and no target, with its series over the replayed hour at one times:\n\n" +
			"| Database | Why | Transactions | Statements | Disk blocks | Buffer cache blocks |\n| --- | --- | ---: | ---: | ---: | ---: |\n" + strings.Join(idle, ""))
	}
	if len(held) > 0 {
		b.WriteString("\nEach database the neighbour profile holds, built as an empty database or on the dry run's seed sizes: in a counted campaign it holds every counted run " +
			"until INFRA-7170's architect rules on it (-resume -load-ruling REFERENCE, the ruling the first dump's hour takes), and it holds no dry run:\n\n" +
			"| Database | Why |\n| --- | --- |\n" + strings.Join(held, ""))
	}
	return b.String()
}

func (c *campaign) loadLine() string {
	l := c.st.InstanceLoad
	switch {
	case l == nil || l.ReadAt == nil:
		why := "Cloud Monitoring is read for it once it holds the hour, from " + stampUTC(c.st.Dumps[0].Snapshot.Add(campaignMonitoringSettle))
		if l != nil && l.Unread != "" {
			why = "its last read failed: " + l.Unread
		}
		return fmt.Sprintf("Production's databases' load in the hour is not read yet (%s): no counted run starts until it is, and each advance reads it again.", why)
	case len(l.held()) == 0:
		return "Each neighbour database that is not idle in the hour had series in the replayed hour, and the neighbour profile holds none, so no counted run waits for a ruling."
	case l.Ruling == "":
		return fmt.Sprintf("%s hold every counted run until INFRA-7170's architect rules on them (-resume -load-ruling REFERENCE). Why each is held: %s.", strings.Join(l.held(), ", "), l.heldWhy())
	}
	return fmt.Sprintf("%s held every counted run until INFRA-7170's architect ruled on them at %s: %s. Why each was held: %s.", strings.Join(l.Ruled, ", "), stampUTC(*l.RuledAt), l.Ruling, l.heldWhy())
}

func (c *campaign) loadWaits() bool {
	l := c.st.InstanceLoad
	return !c.st.Config.DryRun && (l == nil || l.ReadAt == nil || (len(l.held()) > 0 && l.Ruling == ""))
}

func (c *campaign) rulingWaits() bool {
	l := c.st.InstanceLoad
	return l != nil && l.ReadAt != nil && len(l.held()) > 0 && l.Ruling == ""
}

func (c *campaign) loadLateness(t time.Time) string {
	l := c.st.InstanceLoad
	switch {
	case c.st.Config.DryRun:
		return ""
	case l == nil || l.ReadAt == nil || l.ReadAt.After(t):
		return runLateOwnSteps
	case len(l.held()) > 0 && (l.RuledAt == nil || l.RuledAt.After(t)):
		return runLateForLoadRuling
	}
	return ""
}

var campaignLegColumns = []string{"cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"}

type campaignRoom struct {
	Storage *float64                    `json:"storage_free_bytes"`
	Claims  *float64                    `json:"claims_free"`
	From    string                      `json:"from,omitempty"`
	Bound   map[string]campaignClaims   `json:"bound,omitempty"`
	Lines   map[string]campaignRoomLine `json:"lines,omitempty"`
	Used    map[string]campaignAsk      `json:"used,omitempty"`
}

type campaignClaims struct {
	Bytes float64 `json:"bytes"`
	Count int     `json:"count"`
}

type campaignHubFile struct {
	Streams      []campaignHubStream `json:"streams"`
	MaxFileStore *float64            `json:"max_file_store"`
}

type campaignHubStream struct {
	Stream             string   `json:"stream"`
	GrowthBytesPerHour *float64 `json:"growth_bytes_per_hour"`
	MaxBytes           float64  `json:"max_bytes"`
	Discard            string   `json:"discard"`
	Unmeasured         bool     `json:"unmeasured,omitempty"`
}

type campaignCatalog struct {
	File      string    `json:"file"`
	FetchedAt time.Time `json:"fetched_at"`
}

type campaignEstimate struct {
	InstanceHours float64            `json:"instance_hours"`
	USD           float64            `json:"usd"`
	File          string             `json:"file"`
	Monthly       map[string]float64 `json:"monthly_usd"`
}

type campaignDump struct {
	Index        int              `json:"index"`
	Bucket       string           `json:"bucket"`
	Prefix       string           `json:"prefix"`
	Claim        string           `json:"claim,omitempty"`
	ManifestSHA  string           `json:"manifest_sha256,omitempty"`
	AcceptReason string           `json:"accept_dump_reason,omitempty"`
	SeedManifest string           `json:"seed_manifest,omitempty"`
	SeedIssue    string           `json:"seed_issue,omitempty"`
	SeedSHA256   string           `json:"seed_dump_sha256,omitempty"`
	SeedSteps    []string         `json:"seed_steps,omitempty"`
	Snapshot     time.Time        `json:"snapshot"`
	RulesChecked *time.Time       `json:"rules_checked"`
	Copies       []*campaignCopy  `json:"copies"`
	Plan         string           `json:"plan,omitempty"`
	Headroom     *bool            `json:"headroom"`
	Done         string           `json:"done,omitempty"`
	ServerCommit string           `json:"server_commit"`
	TitleColumns string           `json:"title_check_accept"`
	Bounds       []string         `json:"bounds,omitempty"`
	BoundsRecord json.RawMessage  `json:"bounds_record,omitempty"`
	Depths       map[string]int64 `json:"depths,omitempty"`
}

type campaignCopy struct {
	Key         string                   `json:"key"`
	Role        string                   `json:"role"`
	Tier        string                   `json:"tier"`
	DiskType    string                   `json:"disk_type"`
	Shapes      []string                 `json:"shapes"`
	Job         string                   `json:"job"`
	Instance    string                   `json:"instance,omitempty"`
	Ready       *time.Time               `json:"ready,omitempty"`
	FrozenAt    *time.Time               `json:"frozen_at,omitempty"`
	Multiple    int                      `json:"multiple,omitempty"`
	Dead        string                   `json:"dead,omitempty"`
	Closed      bool                     `json:"closed,omitempty"`
	StepMemory  []campaignStepMemory     `json:"step_memory,omitempty"`
	Recall      *campaignCopyRecall      `json:"recall,omitempty"`
	OwnCheck    bool                     `json:"own_check,omitempty"`
	SearchIndex *campaignSearchIndexHold `json:"search_index,omitempty"`
	KeptFor     string                   `json:"kept_for,omitempty"`
}

type campaignSearchIndexHold struct {
	Read    string     `json:"read"`
	Breaks  string     `json:"breaks"`
	Fix     string     `json:"fix,omitempty"`
	FixedAt *time.Time `json:"fixed_at,omitempty"`
}

const campaignSearchIndexDefinition = "USING gin (project_key, kind, search) WITH (fastupdate=off)"

type campaignSearchIndexRead struct {
	Definition string `json:"search_items_search"`
	Next       bool   `json:"search_items_search_next"`
	Old        bool   `json:"search_items_search_old"`
	Build      struct {
		Outcome string `json:"outcome"`
		Line    string `json:"line"`
	} `json:"search_index_build"`
}

func (r campaignSearchIndexRead) text() string {
	left := map[bool]string{true: "left", false: "none"}
	build := cmp.Or(r.Build.Outcome, "not recorded")
	if r.Build.Line != "" {
		build += ": " + r.Build.Line
	}
	return fmt.Sprintf("search_items_search %s; search_items_search_next %s; search_items_search_old %s; dispatch-fill's search index build %s",
		cmp.Or(r.Definition, "none"), left[r.Next], left[r.Old], build)
}

func (r campaignSearchIndexRead) breaks() string {
	var why []string
	if r.Build.Outcome == "failed" {
		why = append(why, "dispatch-fill's search index build failed: "+r.Build.Line)
	}
	if !strings.HasSuffix(r.Definition, campaignSearchIndexDefinition) {
		why = append(why, fmt.Sprintf("search_items_search is %s, not one ending with the head's %s", cmp.Or(r.Definition, "missing"), campaignSearchIndexDefinition))
	}
	if r.Next {
		why = append(why, "search_items_search_next is left")
	}
	if r.Old {
		why = append(why, "search_items_search_old is left")
	}
	return strings.Join(why, "; ")
}

func (c *campaign) searchIndexCopy(d *campaignDump, cp *campaignCopy) *campaignCopy {
	if cp.Role == campaignRoleDerive {
		cp, _ = c.copyOf(d, "")
	}
	return cp
}

func (c *campaign) searchIndexHolds(d *campaignDump, cp *campaignCopy) bool {
	h := c.searchIndexCopy(d, cp).SearchIndex
	return h != nil && h.Fix == ""
}

func (c *campaign) heldForSearchIndex(j *campaignJob) bool {
	if j.Role != campaignRoleShape || j.State != jobQueued {
		return false
	}
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
	return c.searchIndexHolds(d, cp)
}

func (c *campaign) searchIndexArgs(d *campaignDump, cp *campaignCopy) []string {
	args := []string{"--prepare-record", c.path("dumps", strconv.Itoa(d.Index), "copies", cp.Key, "prepare.json")}
	if h := cp.SearchIndex; h != nil && h.Fix != "" {
		args = append(args, "--search-index-fix", h.Fix)
	}
	return args
}

func (c *campaign) searchIndexWaits() []string {
	var waits []string
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
				serving, _ := c.copyOf(d, j.Shape)
				return j.Dump == d.Index && c.heldForSearchIndex(j) && c.searchIndexCopy(d, serving) == cp
			}) {
				continue
			}
			waits = append(waits, fmt.Sprintf("the copy %s makes no clone (%s): INFRA-7302's fix, -search-index-fix %s@%s=REFERENCE",
				cp.Key, cp.SearchIndex.Breaks, cp.Instance, stampUTC(d.Snapshot)))
		}
	}
	return waits
}

func (c *campaign) searchIndexFixOf(v string) (*campaignDump, *campaignCopy, string, error) {
	key, ref, ok := strings.Cut(v, "=")
	instance, snapshot, at := strings.Cut(key, "@")
	when, err := time.Parse(time.RFC3339, snapshot)
	if !ok || !at || err != nil || instance == "" || strings.TrimSpace(ref) == "" {
		return nil, nil, "", fmt.Errorf("-search-index-fix %q is not COPY@SNAPSHOT=REFERENCE: the copy's instance, its dump's RFC 3339 snapshot and where INFRA-7302 posted its fix", v)
	}
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if d.Snapshot.Equal(when) && cp.Instance == instance && cp.SearchIndex != nil && cp.SearchIndex.Fix == "" {
				return d, cp, ref, nil
			}
		}
	}
	return nil, nil, "", fmt.Errorf("-search-index-fix %q names no copy of the campaign on the dump of that snapshot whose runs wait for INFRA-7302's fix of its search index build", v)
}

type campaignCopyRecall struct {
	ServerCommit string                   `json:"server_commit"`
	Depths       map[string]int64         `json:"depths,omitempty"`
	Attempts     []*campaignRecallAttempt `json:"attempts,omitempty"`
	File         string                   `json:"file,omitempty"`
	Passed       *bool                    `json:"passed,omitempty"`
	DecidedBy    string                   `json:"decided_by,omitempty"`
	AtLimit      bool                     `json:"at_limit,omitempty"`
	Held         string                   `json:"held,omitempty"`
	NotRun       string                   `json:"not_run,omitempty"`
	HostLost     string                   `json:"host_lost,omitempty"`
	FixWaits     string                   `json:"fix_waits,omitempty"`
	Awaiting     string                   `json:"awaiting,omitempty"`
	WaitHost     string                   `json:"wait_host,omitempty"`
	WaitedNoHold bool                     `json:"waited_no_hold,omitempty"`
	Fallback     string                   `json:"fallback,omitempty"`
}

type campaignRecallAttempt struct {
	Host     string           `json:"host"`
	Instance string           `json:"instance"`
	Job      string           `json:"job"`
	Deadline campaignDuration `json:"deadline"`
	Claim    string           `json:"claim,omitempty"`
	Fix      string           `json:"fix,omitempty"`
	Version  string           `json:"version"`
	Failure  string           `json:"failure,omitempty"`
	Record   string           `json:"record,omitempty"`
}

type campaignRecallVersion struct {
	Hash           string            `json:"hash"`
	Files          map[string]string `json:"files"`
	Commit         string            `json:"commit"`
	Fix            string            `json:"fix,omitempty"`
	Command        string            `json:"command,omitempty"`
	ContentVersion string            `json:"content_version,omitempty"`
	Inputs         []string          `json:"inputs,omitempty"`
	Time           campaignDuration  `json:"time"`
	Values         map[string]string `json:"values,omitempty"`
	Constants      map[string]string `json:"constants,omitempty"`
	Unproven       []string          `json:"unproven,omitempty"`
	DryRun         string            `json:"dry_run,omitempty"`
	Failed         string            `json:"failed,omitempty"`
}

type campaignTimedStep struct {
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
}

type campaignStepMemory struct {
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	MaxBytes  *float64  `json:"max_bytes"`
}

type campaignJob struct {
	Name             string                    `json:"name"`
	Role             string                    `json:"role"`
	Dump             int                       `json:"dump"`
	Copy             string                    `json:"copy,omitempty"`
	Wave             int                       `json:"wave,omitempty"`
	Shape            string                    `json:"shape,omitempty"`
	Case             shapeCase                 `json:"case,omitempty"`
	Kind             shapeRunKind              `json:"kind,omitempty"`
	Fleet            string                    `json:"fleet,omitempty"`
	Args             []string                  `json:"args"`
	Dir              string                    `json:"dir"`
	State            string                    `json:"state"`
	Failure          string                    `json:"failure,omitempty"`
	CreatedAt        time.Time                 `json:"created_at"`
	EndedAt          *time.Time                `json:"ended_at"`
	Reads            int                       `json:"reads"`
	Fetched          bool                      `json:"fetched"`
	Measured         bool                      `json:"measured,omitempty"`
	Judged           bool                      `json:"judged"`
	Host             string                    `json:"host,omitempty"`
	PlannedPrewarmS  float64                   `json:"planned_prewarm_s,omitempty"`
	Planned          *campaignPlannedRun       `json:"planned,omitempty"`
	Late             string                    `json:"late,omitempty"`
	PlaceAt          *time.Time                `json:"place_at,omitempty"`
	Store            *campaignRunStore         `json:"store,omitempty"`
	Asks             campaignAsk               `json:"asks,omitempty"`
	Step4            *campaignStep4            `json:"step_4,omitempty"`
	YieldAsked       bool                      `json:"yield_asked,omitempty"`
	FixRoomAsked     bool                      `json:"fix_room_asked,omitempty"`
	Yielded          string                    `json:"yielded,omitempty"`
	ResumeAsked      bool                      `json:"resume_asked,omitempty"`
	Resumed          bool                      `json:"resumed,omitempty"`
	Decided          bool                      `json:"decided,omitempty"`
	PrewarmSessions  []campaignPrewarmSessions `json:"prewarm_sessions,omitempty"`
	Settings         []campaignSetting         `json:"production_settings,omitempty"`
	PausedAt         *time.Time                `json:"paused_at,omitempty"`
	Swap             *campaignSwap             `json:"swap,omitempty"`
	Warmup           *campaignWarmup           `json:"warmup,omitempty"`
	SlowStart        bool                      `json:"slow_start,omitempty"`
	NoInstance       bool                      `json:"no_instance,omitempty"`
	RecallClaimBytes int64                     `json:"recall_claim_bytes,omitempty"`
	LogRun           string                    `json:"log_run,omitempty"`
}

type campaignPrewarmSessions struct {
	Restart      string  `json:"restart"`
	Scope        string  `json:"scope"`
	ReadIOPS     float64 `json:"read_iops"`
	ReadMiBps    float64 `json:"read_mibps"`
	SessionMiBps float64 `json:"session_mibps"`
	ProbeMs      float64 `json:"probe_ms"`
	Sessions     int     `json:"sessions"`
}

func prewarmSessions(scope string, readIOPS, readMiBps, sessionMiBps, probeMs float64) int {
	iops, mibps := readIOPS/4, readMiBps/4
	n := min(math.Floor(iops/(sessionMiBps*(1<<20)/campaignPrewarmRead)), math.Floor(mibps/sessionMiBps))
	if scope == tableScopeRerank {
		n = min(n, math.Floor(iops*probeMs/1000))
	}
	return max(1, int(n))
}

type campaignSetting struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Rule  string `json:"rule"`
	Set   *bool  `json:"set,omitempty"`
	Why   string `json:"why,omitempty"`
}

func (t shapeTable) checkFileSearch() error {
	var names []string
	for _, s := range t.Shapes {
		if s.DispatchEnv[campaignFileSearchEnv] != copyFileSearchAll || slices.ContainsFunc(s.Restarts, func(restart string) bool {
			_, setting, _ := strings.Cut(restart, ":")
			name, value, _ := strings.Cut(setting, "=")
			return name == campaignFileSearchEnv && value != copyFileSearchAll
		}) {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("the shape table's %s do not set %s to %s, in dispatch_env and in each restart that names it: the record of every copy a campaign prepares has file_search %[3]s, "+
		"and at off, its default, a server takes the row of each file that changes out of search_items, so the copy is no longer what its record says",
		strings.Join(names, ", "), campaignFileSearchEnv, copyFileSearchAll)
}

func (c *campaign) versionPass() campaignSetting {
	cfg := c.st.Config
	rule := "the value given with -version-pass"
	switch {
	case cfg.VersionPassReason != "":
		rule += ": " + cfg.VersionPassReason
	case cfg.Rehearsal != "":
		rule += ", for a rehearsal: " + cfg.Rehearsal
	case cfg.DryRun:
		rule += ", for a dry run"
	}
	return campaignSetting{Name: tableVersionPassEnv, Value: cfg.VersionPass, Rule: rule}
}

// runSettings holds the version pass on every kind of run, since the base's build may run the pass too
// and would then write other versions than the runs it is compared with.
func (c *campaign) runSettings(kind shapeRunKind, shape tableShape) []campaignSetting {
	if kind == shapeKindControl {
		return []campaignSetting{c.versionPass(), {Name: campaignFileSearchEnv, Value: copyFileSearchAll,
			Rule: "all, as the copy's record has file_search all: at off a server takes the row of each file that changes out of search_items"}}
	}
	return append(c.productionSettings(shape), c.versionPass())
}

func (c *campaign) productionSettings(shape tableShape) []campaignSetting {
	cfg := c.st.Config
	memory, _ := tierMemoryMiB(shape.Tier)
	vcpus, _ := tierVCPUs(shape.Tier)
	buffers := memory / 3
	quarter, rest := memory/4, memory*7/12-buffers
	build := min(quarter, rest)
	written := fmt.Sprintf("%dMB", build)
	if build%1024 == 0 {
		written = fmt.Sprintf("%dGB", build/1024)
	}
	probe := ""
	if shape.Scope == tableScopeRerank {
		probe = fmt.Sprintf(" and, on the rerank scope, probing %g ms at a time", cfg.PrewarmProbeMs)
	}
	sessions := prewarmSessions(shape.Scope, shape.ReadLimitIOPS, shape.ReadLimitMiBps, cfg.PrewarmSessionMiBps, cfg.PrewarmProbeMs)
	settings := []campaignSetting{
		{Name: tableGraphBuildCPUsEnv, Value: strconv.Itoa(max(1, vcpus/8)), Rule: fmt.Sprintf("an eighth of %s's %d vCPUs, rounded down, at least 1", shape.Tier, vcpus)},
		{Name: tableGraphBuildMemoryEnv, Value: written, Rule: fmt.Sprintf("min(R/4, 7R/12 - S) in whole MB as PostgreSQL writes it (1GB is 1024MB): "+
			"R %d MiB, %s's memory, and S %d MiB, its shared_buffers, Cloud SQL's default of a third of R, which every shape keeps; R/4 %d MiB, 7R/12 - S %d MiB",
			memory, shape.Tier, buffers, quarter, rest)},
		{Name: tableGraphBuildWorkersEnv, Value: "0", Rule: "0: each graph build serial, asking for no shared-memory segment"},
		{Name: tablePrewarmScopeEnv, Value: shape.Scope, Rule: "the shape's scope in the table: rerank where its cache holds everything a search reads, else graphs"},
		{Name: tablePrewarmSessionsEnv, Value: strconv.Itoa(sessions), Rule: fmt.Sprintf("the largest count whose reads stay within a quarter of the disk's %g read IOPS "+
			"and a quarter of its %g read MiB/s, one session reading %g MiB/s in 128 KiB reads%s; at least 1",
			shape.ReadLimitIOPS, shape.ReadLimitMiBps, cfg.PrewarmSessionMiBps, probe)},
	}
	if shape.SearchWarmBytes > 0 {
		settings = append(settings, campaignSetting{Name: tableSearchPagesWarmEnv, Value: strconv.FormatInt(shape.SearchWarmBytes, 10),
			Rule: "the shape's search_pages_warm_bytes in the table, the most that a server reads of search_items into the database machine's memory after the database's start"})
	}
	return settings
}

type campaignWaveState struct {
	Dump   int                  `json:"dump"`
	Wave   int                  `json:"wave"`
	Plan   string               `json:"plan"`
	Places int                  `json:"places"`
	Runs   []campaignPlannedRun `json:"runs"`
}

type campaignPlannedRun struct {
	Shape     string       `json:"shape"`
	Kind      shapeRunKind `json:"kind"`
	Fleet     string       `json:"fleet"`
	Fits      bool         `json:"fits"`
	Headroom  bool         `json:"headroom"`
	Job       string       `json:"job,omitempty"`
	Owed      bool         `json:"owed,omitempty"`
	PlanIndex int          `json:"plan_index"`
	Steps     []string     `json:"steps,omitempty"`
}

type campaignStop struct {
	At     time.Time `json:"at"`
	Shape  string    `json:"shape,omitempty"`
	Copy   string    `json:"copy,omitempty"`
	Reason string    `json:"reason"`
}

type campaignOutcome struct {
	At          time.Time `json:"at"`
	Named       string    `json:"named,omitempty"`
	Provisional string    `json:"provisional,omitempty"`
	Stopped     string    `json:"stopped,omitempty"`
	Ended       string    `json:"ended,omitempty"`
}

type campaignDecision struct {
	At     time.Time            `json:"at"`
	Dump   int                  `json:"dump"`
	Report string               `json:"report,omitempty"`
	Runs   []campaignPlannedRun `json:"runs,omitempty"`
	Done   string               `json:"done,omitempty"`
	Ends   *campaignOutcome     `json:"ends,omitempty"`
}

type campaignJobStatus struct {
	State  string
	Reason string
}

// campaignMadeJob is a Job that the campaign did not make: when it was made, and its cluster.sh arguments.
type campaignMadeJob struct {
	CreatedAt time.Time
	Args      []string
}

type campaignCluster interface {
	Create(ctx context.Context, name string, args []string, logRun string) error
	Status(ctx context.Context, name string) (campaignJobStatus, error)
	Made(ctx context.Context, name string) (campaignMadeJob, error)
	Fetch(ctx context.Context, name string, from, to time.Time, dir string) error
	FetchLog(ctx context.Context, name, dir string) error
	Log(ctx context.Context, name string) (string, error)
	Yield(ctx context.Context, name string) (string, error)
	FixRoom(ctx context.Context, name string) (string, error)
	Paused(ctx context.Context, name string) (bool, error)
	Resume(ctx context.Context, name string) error
	MarkReady(ctx context.Context, name, instance string, hourUSD float64) error
	Room(ctx context.Context, runs []string) (campaignRoom, error)
	SwapAsked(ctx context.Context, name string) (bool, error)
	SwapAnswer(ctx context.Context, name, answer string) error
	Warmup(ctx context.Context, name string) (campaignWarmupLook, error)
	EndWarmup(ctx context.Context, name string) error
	GivenFlags(ctx context.Context, configMap string) (*productionFlags, error)
	FirstWord(ctx context.Context, configMap string) (*campaignFirstWord, error)
}

type campaignTools interface {
	Loadgen(ctx context.Context, args []string) (int, error)
	HarnessHelp(ctx context.Context, binary string) (string, error)
	KubeContext(ctx context.Context) (string, error)
	MergeBase(ctx context.Context, repo, commit string) (string, error)
	ImageDigest(ctx context.Context, image, tag string) (string, error)
	UnruledTables(ctx context.Context, dsnFile, repo, commit string) ([]string, error)
	Catalog(ctx context.Context, clusterSh, namespace, image, out string) error
	MeaningBounds(ctx context.Context, binary, repo, commit, out string, constants []string) (string, error)
	ListInstances(ctx context.Context, project, prefix string) ([]json.RawMessage, error)
	MemoryMax(ctx context.Context, project, instance string, from, to time.Time) (float64, bool, error)
	ProductionFlags(ctx context.Context, project, instance string, at time.Time) (productionFlags, error)
	StoreMigrations(ctx context.Context, repo, commit string) (map[string]string, error)
	SeedFetch(ctx context.Context, clusterSh, namespace, manifest, issue, dir string) error
	SeedCarry(ctx context.Context, clusterSh, namespace, job, manifest, dir, log string) error
	RunRequests(ctx context.Context, clusterSh string, args []string) (campaignAsk, error)
}

type campaign struct {
	dir           string
	st            *campaignState
	table         shapeTable
	kube          campaignCluster
	tools         campaignTools
	now           func() time.Time
	sleep         func(ctx context.Context, d time.Duration) error
	poll          time.Duration
	out           io.Writer
	carriers      map[string]chan struct{}
	asks          map[string]campaignAsk
	short         map[string]string
	seedFetched   bool
	monitoring    string
	storage       string
	tokens        func(context.Context) (oauth2.TokenSource, error)
	loadTried     time.Time
	prepareRecall func(context.Context, string, *campaignRecallVersion) (string, string, error)
	records       *campaignRecords
	recordsStore  func(namespace, campaign string) campaignRecordsStore
	hoursRefused  map[string]string
	googleLater   bool
	handsOver     bool
	wordAwaited   string
	wordRefused   string
}

// reachCluster gives the campaign the client of its state's cluster. It is called again once a resume's flags
// have changed that state.
func (c *campaign) reachCluster(deps campaignDeps) {
	if deps.kube != nil {
		c.kube = deps.kube(c.st.Config)
		return
	}
	c.kube = kubeCampaignCluster{cfg: c.st.Config, dir: c.dir}
}

func (c *campaign) path(parts ...string) string {
	return filepath.Join(append([]string{c.dir}, parts...)...)
}

func (c *campaign) say(format string, args ...any) {
	_, _ = fmt.Fprintf(c.out, "campaign: "+format+"\n", args...)
}

func (c *campaign) save() error {
	b, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path(campaignStateFile + ".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path(campaignStateFile)); err != nil {
		return err
	}
	return c.records.save()
}

func readCampaignState(dir string) (*campaignState, error) {
	b, err := os.ReadFile(filepath.Join(dir, campaignStateFile))
	if err != nil {
		return nil, err
	}
	var st campaignState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, fmt.Errorf("%s is not a campaign's state: %w", filepath.Join(dir, campaignStateFile), err)
	}
	if st.Schema != campaignSchema {
		return nil, fmt.Errorf("%s holds schema %q, not %q", filepath.Join(dir, campaignStateFile), st.Schema, campaignSchema)
	}
	if st.FailureStops == nil {
		st.FailureStops = map[string]string{}
	}
	return &st, nil
}

var (
	errCampaignNextDump = errors.New("the next dump owes the campaign's remaining runs")
	errCampaignWaits    = errors.New("the campaign's runs wait for an input on -resume")
)

func (c *campaign) run(ctx context.Context) error {
	if c.st.Outcome == nil && c.st.Checks == nil {
		if err := c.check(ctx); err != nil {
			return err
		}
	}
	if checks := c.st.Checks; c.st.Outcome == nil && checks != nil && len(checks.DegradedOutside) > 0 && c.st.DegradedRuling == "" {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: in the dry run, %s: the database owner's ruling on it, -degraded-ruling REFERENCE, before any run starts",
			errCampaignWaits, strings.Join(checks.DegradedOutside, "; "))
	}
	recallOnly := c.st.Config.RecallOnly
	if c.st.Outcome == nil && c.st.Catalog == nil && !recallOnly {
		if err := c.catalog(ctx); err != nil {
			return err
		}
	}
	if c.st.Outcome == nil && c.st.Estimate == nil && !recallOnly {
		if err := c.estimate(ctx); err != nil {
			return err
		}
	}
	if c.st.Outcome == nil && c.st.NeighbourSchema == "" && len(c.st.Config.NeighbourSchemaArgs) > 0 && !recallOnly {
		out := c.path("inputs", "neighbour-schema.json.gz")
		args := append([]string{"neighbour-schema", "-profile", c.st.Config.NeighbourProfile, "-repo", c.st.Config.Repo, "-out", out}, c.st.Config.NeighbourSchemaArgs...)
		if p := c.st.CatalogPair; p != nil && p.Dir != "" {
			if err := c.refetchCatalogPair(ctx, p); err != nil {
				return err
			}
			args = append(args, "-catalog-snapshots", p.Dir)
		}
		code, err := c.tools.Loadgen(ctx, args)
		if err := commandFailed("neighbour-schema", code, err); err != nil {
			return err
		}
		c.st.NeighbourSchema = out
		if err := c.save(); err != nil {
			return err
		}
	}
	for c.st.Outcome == nil {
		d := c.st.Dumps[len(c.st.Dumps)-1]
		if err := c.turnFirstGate(d); err != nil {
			return err
		}
		if c.standingMiss() != "" {
			if err := c.stopOnMiss(ctx, d); err != nil {
				return err
			}
			continue
		}
		if d.Done != "" {
			if err := c.finishJobs(ctx); err != nil {
				return err
			}
			if c.standingMiss() != "" {
				continue
			}
			if err := c.postStores(ctx); err != nil {
				return err
			}
			c.say("dump %d (snapshot %s) runs no more: %s; take the campaign up on the next dump with -resume -dump-bucket, -dump-prefix and -dump-snapshot",
				d.Index, stampUTC(d.Snapshot), d.Done)
			if waits := c.deadCopies(d); waits != "" {
				return fmt.Errorf("%w: %s", errCampaignWaits, waits)
			}
			return errCampaignNextDump
		}
		if err := c.updateFirstGate(ctx); err != nil {
			return err
		}
		if err := c.copies(ctx, d); err != nil || c.st.Outcome != nil || d.Done != "" {
			if err != nil {
				return err
			}
			continue
		}
		if c.st.Config.RecallOnly {
			return c.recallOnly(ctx, d)
		}
		var err error
		if c.dumpStart(d) {
			err = c.nextWave(ctx, d)
		} else {
			err = c.advance(ctx, d)
		}
		if err != nil {
			return err
		}
	}
	if err := c.finishJobs(ctx); err != nil {
		return err
	}
	if err := c.endsWhole(); err != nil {
		return err
	}
	if c.st.Config.MemorySplit != "" || c.st.Config.DryRun {
		if err := c.reportDue(ctx); err != nil {
			return err
		}
	}
	if err := c.writeResults(); err != nil {
		return err
	}
	if err := c.instancesAfter(ctx); err != nil {
		return err
	}
	if err := c.postStores(ctx); err != nil {
		return err
	}
	if err := c.writeResults(); err != nil {
		return err
	}
	if err := c.endRecords(ctx); err != nil {
		return err
	}
	if err := c.swapDryRunEnd(); err != nil {
		return err
	}
	if err := c.restartsDryRunEnd(); err != nil {
		return err
	}
	if c.st.CheckFault != "" {
		return errors.New(c.st.CheckFault)
	}
	if (c.st.Outcome.Named != "" || c.st.Outcome.Ended != "") && c.st.Config.DryRun {
		c.say("%s; %s, %s and %s are in %s", strings.TrimSuffix(c.dryRunOutcome(""), "."), campaignResultFile, campaignPostDatabase, campaignPostStorage, c.dir)
		return nil
	}
	if c.st.Outcome.Named != "" {
		provisional := ""
		if why := c.st.Outcome.Provisional; why != "" {
			provisional = ", provisional, since " + why
		}
		c.say("the named shape is %s%s; %s, %s and %s are in %s", c.st.Outcome.Named, provisional, campaignResultFile, campaignPostDatabase, campaignPostStorage, c.dir)
		return nil
	}
	c.say("STOPPED, tell the architect: %s", c.st.Outcome.Stopped)
	return exitStatusError{status: campaignExitStopped, err: fmt.Errorf("the campaign stopped: %s", c.st.Outcome.Stopped)}
}

func stampUTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (c *campaign) firstWait() error {
	if err := c.writeResults(); err != nil {
		return err
	}
	return fmt.Errorf("%w: the first run that goes alone, -first-alone %s, is over; every other run and each move of the copy wait for -first-passed REFERENCE", errCampaignWaits, c.st.Config.FirstAlone)
}

func (c *campaign) loadRulingWait() error {
	if err := c.writeResults(); err != nil {
		return err
	}
	l := c.st.InstanceLoad
	return fmt.Errorf("%w: %s hold every counted run (%s): INFRA-7170's architect's ruling on them, -load-ruling REFERENCE, before any counted run starts",
		errCampaignWaits, strings.Join(l.held(), ", "), l.heldWhy())
}

func (c *campaign) recallOnly(ctx context.Context, d *campaignDump) error {
	prepared, _ := c.copyOf(d, "")
	rc := c.recallOf(d, prepared)
	if len(rc.Attempts) == 0 {
		c.say("dump %d: the copy %s, the recall part's own, hosts its check on its instance %s", d.Index, prepared.Key, prepared.Instance)
		if _, err := c.recallJob(ctx, c.job(prepared.Job), prepared, prepared.Instance, c.recallBound(), ""); err != nil {
			return err
		}
	}
	if err := c.finishJobs(ctx); err != nil {
		return err
	}
	if err := c.instancesAfter(ctx); err != nil {
		return err
	}
	if err := c.endRecords(ctx); err != nil {
		return err
	}
	c.say("the recall part's dry run of the check version %s ended; %s is its record for -resume -recall-version-dry-run", c.version().Hash, c.path(campaignDryRunCheckFile))
	return nil
}

func (c *campaign) end(o campaignOutcome) error {
	o.At = c.now()
	c.st.Outcome = &o
	return c.save()
}

func (c *campaign) check(ctx context.Context) error {
	if err := c.refuseUncarriedRunFiles(); err != nil {
		return err
	}
	cfg := c.st.Config
	checks := campaignChecks{At: c.now()}
	if strings.HasPrefix(cfg.ProdInstance, cfg.InstancePrefix) {
		return fmt.Errorf("production's instance %s starts with the scratch prefix %s, so the scratch tool could act on it: give the deployment's scratch prefix", cfg.ProdInstance, cfg.InstancePrefix)
	}
	checks.ProdInstanceNotScratch = fmt.Sprintf("%s does not start with %s", cfg.ProdInstance, cfg.InstancePrefix)
	if err := c.provePreparedRecall(ctx); err != nil {
		return err
	}
	if cfg.RecallOnly {
		if err := c.refuseUnfitTime("-recall-time", c.version().Time); err != nil {
			return err
		}
		c.st.Checks = &checks
		return c.save()
	}
	if err := c.refuseShortLife(); err != nil {
		return err
	}
	help, err := c.tools.HarnessHelp(ctx, cfg.HarnessLoadgen)
	if err != nil {
		return fmt.Errorf("the harness loadgen %s's stub-embed -h: %w", cfg.HarnessLoadgen, err)
	}
	if !strings.Contains(help, "\n  -query-delays") {
		return fmt.Errorf("the harness loadgen %s's stub-embed takes no -query-delays, so its stub would not draw production's query-embedding times: build the harness from the merge that carries it", cfg.HarnessLoadgen)
	}
	checks.QueryDelays = cfg.HarnessLoadgen + " stub-embed takes -query-delays"
	if checks.BaseMergeBase, err = c.tools.MergeBase(ctx, cfg.Repo, cfg.ServerCommit); err != nil {
		return fmt.Errorf("git merge-base %s origin/main in %s: %w", cfg.ServerCommit, cfg.Repo, err)
	}
	if checks.BaseMergeBase != cfg.BaseCommit {
		return fmt.Errorf("-base-commit %s is not the main commit the head's build merged: git merge-base %s origin/main in %s is %s",
			cfg.BaseCommit, cfg.ServerCommit, cfg.Repo, checks.BaseMergeBase)
	}
	checks.BaseImageTag = cfg.BaseCommit
	checks.BaseImage, err = c.tools.ImageDigest(ctx, campaignEnvoyImages, checks.BaseImageTag)
	if errors.Is(err, os.ErrNotExist) {
		checks.BaseImageTag = "test-" + cfg.BaseCommit
		checks.BaseImage, err = c.tools.ImageDigest(ctx, campaignEnvoyImages, checks.BaseImageTag)
		if err != nil {
			return fmt.Errorf("the base's image %s:%s was not found; %s:%s: %w; build the base commit's image before the campaign",
				campaignEnvoyImages, cfg.BaseCommit, campaignEnvoyImages, checks.BaseImageTag, err)
		}
	} else if err != nil {
		return fmt.Errorf("the base's image %s:%s: %w; build the base commit's image before the campaign", campaignEnvoyImages, cfg.BaseCommit, err)
	}
	if checks.SearchLines, checks.DegradedSearchLines, err = countDegradedSearchLines(cfg.DegradedEvidence); err != nil {
		return err
	}
	if checks.DegradedSearchLines == 0 {
		return fmt.Errorf("the head build's request lines %s hold %d search answers and none carries %s=: the void rule reads that mark, and a build that writes none would pass it unread",
			cfg.DegradedEvidence, checks.SearchLines, searchDegradedField)
	}
	migrations, err := c.tools.StoreMigrations(ctx, cfg.Repo, cfg.ServerCommit)
	if err != nil {
		return fmt.Errorf("the store migrations of %s in %s: %w", cfg.ServerCommit, cfg.Repo, err)
	}
	checks.Legs = map[string]string{}
	var missing []string
	for _, column := range campaignLegColumns {
		for _, path := range slices.Sorted(maps.Keys(migrations)) {
			if strings.Contains(migrations[path], column) {
				checks.Legs[column] = path
				break
			}
		}
		if checks.Legs[column] == "" {
			missing = append(missing, column)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no store migration of the server commit %s in %s adds %s to related_checks: the cross-project leg's time, dropped flag and reason are read from them, so the head's build must write them",
			cfg.ServerCommit, cfg.Repo, strings.Join(missing, ", "))
	}
	if cfg.RecallCommand != "" {
		if err := c.refuseUnfitTime("-recall-time", c.version().Time); err != nil {
			return fmt.Errorf("%w; post it for the architect before the first restore", err)
		}
	}
	if checks.Room, err = c.room(ctx, nil); err != nil {
		return fmt.Errorf("the namespace %s's storage quota: %w", cfg.Namespace, err)
	}
	if !cfg.DryRun && checks.Room.Storage == nil && cfg.StorageCap == 0 {
		return fmt.Errorf("no ResourceQuota of the namespace %s sets requests.storage, the room every run's hub claims are held to: give -campaign-storage-cap", cfg.Namespace)
	}
	var firsts []campaignPlannedRun
	for _, s := range c.table.Shapes {
		firsts = append(firsts, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Fleet: c.table.Fleet.Name, Headroom: true})
	}
	if err := c.refuseLeastStores(firsts, checks.Room); err != nil {
		return err
	}
	if err := c.refuseUnheldRuns(ctx, firsts, checks.Room); err != nil {
		return err
	}
	if !cfg.DryRun && c.table.holds(shapeShared) {
		degraded, err := readCampaignDryRunShared(cfg.DryRunShared)
		if err != nil {
			return err
		}
		checks.DegradedOutside = degraded.outside()
		if err := writeIndentedJSON(c.path(campaignDegradedFile), degraded); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(c.path("checks.json"), checks); err != nil {
		return err
	}
	c.st.Checks = &checks
	c.say("checks: %s; %s; the base %s is the head's merge base with origin/main, image %s:%s served as %s; %d of the head build's %d search answers in %s carry %s=",
		checks.ProdInstanceNotScratch, checks.QueryDelays, checks.BaseMergeBase, campaignEnvoyImages, checks.BaseImageTag, checks.BaseImage, checks.DegradedSearchLines, checks.SearchLines,
		cfg.DegradedEvidence, searchDegradedField)
	if len(checks.DegradedOutside) > 0 {
		c.say("FOR THE DATABASE OWNER: in the dry run, %s; no run starts until the database owner rules on it (-resume -degraded-ruling REFERENCE)",
			strings.Join(checks.DegradedOutside, "; "))
	}
	return c.save()
}

func (c *campaign) catalog(ctx context.Context) error {
	out := c.path("inputs", "catalog.json")
	if err := c.tools.Catalog(ctx, c.st.Config.ClusterSh, c.st.Config.Namespace, c.st.Config.Image, out); err != nil {
		return err
	}
	rec, _, err := readStepFile[struct {
		FetchedAt time.Time `json:"fetched_at"`
	}](out, "catalog", "a Cloud SQL SKU list", false)
	if err != nil {
		return err
	}
	if rec.FetchedAt.IsZero() {
		return fmt.Errorf("%s names no fetched_at, when cluster.sh catalog read Cloud SQL's SKUs", out)
	}
	c.st.Catalog = &campaignCatalog{File: out, FetchedAt: rec.FetchedAt}
	c.say("Cloud SQL's SKUs fetched at %s are in %s; every price of the campaign reads them", stampUTC(rec.FetchedAt), out)
	return c.save()
}

func countDegradedSearchLines(path string) (search, degraded int, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("the head build's request lines: %w", err)
	}
	for _, text := range strings.Split(string(b), "\n") {
		line, ok := parseRequestLine(time.Time{}, text)
		if !ok || classifyRoute(line.Method, line.Route).Family != familySearch {
			continue
		}
		search++
		if line.SearchDegraded != "" {
			degraded++
		}
	}
	return search, degraded, nil
}

func (c *campaign) estimate(ctx context.Context) error {
	cfg := c.st.Config
	if err := os.MkdirAll(c.path("prices"), 0o755); err != nil {
		return err
	}
	monthly := map[string]float64{}
	var priceArgs []string
	for _, s := range c.table.Shapes {
		usd, err := c.priceSetting(ctx, "estimate-"+s.Name, s.Tier, s.Edition, s.DiskType, s.StorageGB, s.IOPS, s.ThroughputMiBps, s.DataCacheGB > 0)
		if err != nil {
			return err
		}
		monthly[s.Name] = usd
		priceArgs = append(priceArgs, "-price", fmt.Sprintf("%s=%.2f", s.Name, usd))
	}
	for _, name := range c.table.ladderNames() {
		s, err := c.shapeOf(name)
		if err != nil {
			return err
		}
		if monthly[name], err = c.priceSetting(ctx, "estimate-"+name, s.Tier, s.Edition, s.DiskType, s.StorageGB, s.IOPS, s.ThroughputMiBps, s.DataCacheGB > 0); err != nil {
			return err
		}
	}
	type copyCost struct {
		Copy       string  `json:"copy"`
		Tier       string  `json:"tier"`
		Hours      float64 `json:"hours"`
		ReadyTier  string  `json:"ready_tier,omitempty"`
		ReadyHours float64 `json:"ready_hours,omitempty"` // of Hours, those at ReadyTier
		USD        float64 `json:"usd"`
	}
	var copies []copyCost
	c.st.CopyHourUSD = map[string]float64{}
	for i, cp := range c.copiesOf(nil) {
		usd, err := c.priceSetting(ctx, "estimate-copy-"+cp.Key, cp.Tier, tableEditionEnterprise, cp.DiskType, cfg.CopyStorageGB, c.copyIOPS(cp), c.copyThroughput(cp), false)
		if err != nil {
			return err
		}
		c.st.CopyHourUSD[cp.Key] = usd / campaignMonthHours
		cost := copyCost{Copy: cp.Key, Tier: cp.Tier, Hours: cfg.deriveLife().Hours()}
		if cp.Role == campaignRolePrepare {
			if err := checkPrepareLimits(cfg, usd/campaignMonthHours); err != nil {
				return err
			}
			stands := campaignCopyStands
			if c.st.KeepCopy == fmt.Sprintf("d1-c%d", i+1) {
				stands = cfg.copyLife()
			}
			cost.Hours = min(time.Duration(cfg.CopyTime)+stands, cfg.copyLife()).Hours() + cfg.m1Life().Hours()
			cost.ReadyTier, cost.ReadyHours = campaignReadyTier, max(min(stands, cfg.copyLife()-time.Duration(cfg.CopyTime)), 0).Hours()
			ready, err := c.priceSetting(ctx, "estimate-ready-"+cp.Key, cost.ReadyTier, tableEditionEnterprise, cp.DiskType, cfg.CopyStorageGB, c.copyIOPS(cp), c.copyThroughput(cp), false)
			if err != nil {
				return err
			}
			cost.USD = cost.ReadyHours * ready / campaignMonthHours
		}
		cost.USD += (cost.Hours - cost.ReadyHours) * usd / campaignMonthHours
		copies = append(copies, cost)
	}
	if cfg.NeighbourTier != "" {
		out := c.path("prices", "alone-extra.json")
		args := []string{"shape-price", "-catalog", c.st.Catalog.File, "-neighbour-tier", cfg.NeighbourTier, "-neighbour-profile", cfg.NeighbourProfile, "-out", out}
		if cfg.NeighbourTierRuling != "" {
			args = append(args, "-neighbour-tier-ruling", cfg.NeighbourTierRuling)
		}
		code, err := c.tools.Loadgen(ctx, args)
		if err := commandFailed("shape-price -neighbour-tier", code, err); err != nil {
			return err
		}
		c.st.AloneExtra = out
		if cfg.NeighbourTierRuling != "" {
			price, _, err := readStepFile[struct {
				NeighbourTier shapeNeighbourTier `json:"neighbour_tier"`
			}](out, "neighbours' price", "shape-price's output", false)
			if err != nil {
				return err
			}
			c.st.NeighbourRuled = price.NeighbourTier.Ruled
			c.say("the neighbour load's calibration missed a limit that a ruling lets stand: %s", c.st.NeighbourRuled)
		}
	}
	var runs []campaignPlannedRun
	for _, s := range c.table.Shapes {
		runs = append(runs, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Fleet: c.table.Fleet.Name})
	}
	snapshot := c.st.Dumps[0].Snapshot
	ready := maxTime(c.now(), snapshot).Add(time.Duration(cfg.CopyTime))
	recallCopy := func(shape string) string {
		if s, ok := c.table.shape(shape); ok && cfg.RecallCommand != "" && c.recallHostShape(shape) {
			if cfg.OneRecallCheck && s.Copy == tableCopyDerived {
				if slices.Contains(strings.Split(cfg.RecallHost, ","), shape) {
					return tableCopyPrepared
				}
				return ""
			}
			return s.Copy
		}
		return ""
	}
	plan, err := c.plan(ctx, c.path("estimate-plan.json"), snapshot, ready, runs, true, recallCopy, priceArgs)
	if err != nil {
		return err
	}
	est := struct {
		Plan          string             `json:"plan"`
		ShapesMonthly map[string]float64 `json:"shapes_zonal_usd_month"`
		Runs          struct {
			InstanceHours float64  `json:"instance_hours"`
			USD           *float64 `json:"usd"`
		} `json:"runs"`
		Copies        []copyCost `json:"copies"`
		InstanceHours float64    `json:"instance_hours"`
		USD           float64    `json:"usd"`
		Basis         string     `json:"basis"`
	}{Plan: c.path("estimate-plan.json"), ShapesMonthly: monthly, Copies: copies,
		Basis: fmt.Sprintf("the first runs of the table's shapes as campaign-plan times them, with the servers' read of search_items where the table gives its bytes, each at its shape's zonal list price from shape-price; each copy that is prepared for the %s of -copy-time and the %s after which the campaign deletes it (the one that -keep-copy names is priced to its delete time), at most %s after its create, each copy made from it until the sweeper deletes it, %s after its create, and prepare's 1x clone for at most %s; once -copy-time has the prepared copy ready, it is at %s's price",
			time.Duration(cfg.CopyTime), campaignCopyStands, cfg.copyLife(), cfg.deriveLife(), cfg.m1Life(), campaignReadyTier)}
	est.Runs.InstanceHours, est.Runs.USD = plan.InstanceHours, plan.InstanceUSD
	if plan.InstanceUSD == nil {
		return errors.New("campaign-plan priced no instance-hours, though -price named every run")
	}
	est.InstanceHours, est.USD = plan.InstanceHours, *plan.InstanceUSD
	for _, cp := range copies {
		est.InstanceHours += cp.Hours
		est.USD += cp.USD
	}
	if err := writeIndentedJSON(c.path(campaignEstimateFile), est); err != nil {
		return err
	}
	var md strings.Builder
	md.WriteString("# The campaign's instance-hours and their list price\n\n")
	fmt.Fprintf(&md, "**%.1f instance-hours, $%.2f at list price**, before the first create (%s).\n\n", est.InstanceHours, est.USD, est.Basis)
	md.WriteString("| Shape | Zonal $/month |\n| --- | ---: |\n")
	for _, s := range c.table.Shapes {
		fmt.Fprintf(&md, "| %s | %.2f |\n", s.Name, monthly[s.Name])
	}
	fmt.Fprintf(&md, "\nThe first runs: %.1f instance-hours, $%.2f (%s).\n\n| Copy | Tier | Hours | $ |\n| --- | --- | ---: | ---: |\n", plan.InstanceHours, *plan.InstanceUSD, est.Plan)
	for _, cp := range copies {
		fmt.Fprintf(&md, "| %s | %s | %.1f | %.2f |\n", cp.Copy, cp.Tier, cp.Hours, cp.USD)
	}
	if err := os.WriteFile(c.path("estimate.md"), []byte(md.String()), 0o644); err != nil {
		return err
	}
	c.st.Estimate = &campaignEstimate{InstanceHours: est.InstanceHours, USD: est.USD, File: c.path(campaignEstimateFile), Monthly: monthly}
	c.say("before the first create: %.1f instance-hours, $%.2f at list price (%s); post it on the issue", est.InstanceHours, est.USD, c.path("estimate.md"))
	return c.save()
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (c *campaign) priceSetting(ctx context.Context, name, tier, edition, disk string, storageGB, iops, throughput int64, cache bool) (float64, error) {
	settings := map[string]any{"tier": tier, "edition": edition, "availabilityType": "ZONAL", "dataDiskType": disk,
		"dataDiskSizeGb": strconv.FormatInt(storageGB, 10), "dataCacheConfig": map[string]any{"dataCacheEnabled": cache}}
	if disk == tableDiskHyperdisk {
		settings["dataDiskProvisionedIops"] = strconv.FormatInt(iops, 10)
		settings["dataDiskProvisionedThroughput"] = strconv.FormatInt(throughput, 10)
	}
	in := c.path("prices", name+"-instance.json")
	if err := writeIndentedJSON(in, map[string]any{"name": name, "region": campaignRegion, "settings": settings}); err != nil {
		return 0, err
	}
	out := c.path("prices", name+".json")
	code, err := c.tools.Loadgen(ctx, []string{"shape-price", "-catalog", c.st.Catalog.File, "-instance", in, "-disk-gb", strconv.FormatInt(storageGB, 10), "-out", out})
	if err := commandFailed("shape-price of "+name, code, err); err != nil {
		return 0, err
	}
	p, _, err := readStepFile[campaignPriceFile](out, "price", "a shape-price output", false)
	if err != nil {
		return 0, err
	}
	if p.MonthlyUSD.Zonal.Total <= 0 {
		return 0, fmt.Errorf("%s holds no zonal monthly total", out)
	}
	return p.MonthlyUSD.Zonal.Total, nil
}

type campaignPriceFile struct {
	MonthlyUSD struct {
		Zonal struct {
			Total float64 `json:"total"`
		} `json:"zonal"`
		Regional struct {
			Total float64 `json:"total"`
		} `json:"regional"`
	} `json:"monthly_usd"`
}

func commandFailed(what string, code int, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", what, err)
	case code != 0:
		return fmt.Errorf("%s exited %d", what, code)
	}
	return nil
}

func (c *campaign) copiesOf(routes map[string]string) []*campaignCopy {
	cfg := c.st.Config
	var copies []*campaignCopy
	add := func(key, role, tier, disk, shape string) {
		i := slices.IndexFunc(copies, func(cp *campaignCopy) bool { return cp.Key == key })
		if i < 0 {
			copies = append(copies, &campaignCopy{Key: key, Role: role, Tier: tier, DiskType: disk})
			i = len(copies) - 1
		}
		if shape != "" && !slices.Contains(copies[i].Shapes, shape) {
			copies[i].Shapes = append(copies[i].Shapes, shape)
		}
	}
	add(tableCopyPrepared, campaignRolePrepare, cfg.CopyTier, tableDiskPDSSD, "")
	if cfg.RecallOnly {
		return copies
	}
	derives := 0
	for _, s := range c.table.Shapes {
		if c.st.FailureStops[s.Name] != "" {
			continue
		}
		switch disk, routed := routes[s.Name]; {
		case routed:
			add("restore-"+strings.ToLower(disk), campaignRolePrepare, c.tierFor(disk), disk, s.Name)
		case s.Copy == tableCopyPrepared:
			add(tableCopyPrepared, campaignRolePrepare, cfg.CopyTier, tableDiskPDSSD, s.Name)
		case s.Copy == tableCopyAPrime:
			add(tableCopyAPrime, campaignRolePrepare, c.tierFor(s.DiskType), s.DiskType, s.Name)
		case s.Copy == tableCopyDerived:
			key := ""
			for _, cp := range copies {
				if cp.Role != campaignRoleDerive {
					continue
				}
				first, _ := c.table.shape(cp.Shapes[0])
				if *first.Derive == *s.Derive {
					key = cp.Key
				}
			}
			if key == "" {
				derives++
				key = fmt.Sprintf("derive-%d", derives)
			}
			add(key, campaignRoleDerive, s.Derive.Tier, s.Derive.DiskType, s.Name)
		}
	}
	return copies
}

func (c *campaign) tierFor(disk string) string {
	if disk == tableDiskHyperdisk {
		return c.st.Config.HyperdiskTier
	}
	return c.st.Config.CopyTier
}

func (c *campaign) copyIOPS(cp *campaignCopy) int64 {
	if cp.DiskType != tableDiskHyperdisk || len(cp.Shapes) == 0 {
		return 0
	}
	s, _ := c.table.shape(cp.Shapes[0])
	return s.IOPS
}

func (c *campaign) copyThroughput(cp *campaignCopy) int64 {
	if cp.DiskType != tableDiskHyperdisk || len(cp.Shapes) == 0 {
		return 0
	}
	s, _ := c.table.shape(cp.Shapes[0])
	return s.ThroughputMiBps
}

func (c *campaign) job(name string) *campaignJob {
	i := slices.IndexFunc(c.st.Jobs, func(j *campaignJob) bool { return j.Name == name })
	if i < 0 {
		return nil
	}
	return c.st.Jobs[i]
}

func (c *campaign) copies(ctx context.Context, d *campaignDump) error {
	if d.RulesChecked == nil {
		unruled, err := c.tools.UnruledTables(ctx, c.st.Config.RulesSeedDSNFile, c.st.Config.Repo, d.ServerCommit)
		if err != nil {
			return fmt.Errorf("check the migrated seed's copy rule coverage: %w", err)
		}
		if len(unruled) > 0 {
			return fmt.Errorf("copy rules do not cover the migrated seed before dump %d's first restore:\n%s",
				d.Index, strings.Join(unruled, "\n"))
		}
		at := c.now()
		d.RulesChecked = &at
		c.say("dump %d: the migrated seed's tables and columns passed copy rule classification", d.Index)
		if err := c.save(); err != nil {
			return err
		}
	}
	kindsPath := c.path("dumps", strconv.Itoa(d.Index), "graph-kinds.json")
	if _, err := os.Stat(kindsPath); d.Bounds == nil || errors.Is(err, os.ErrNotExist) {
		var err error
		if d.Bounds, d.BoundsRecord, d.Depths, err = c.meaningAt(ctx, d.ServerCommit, kindsPath); err != nil {
			return err
		}
		c.say("dump %d: the exact-read bounds at %s are %s; its depths %v; graph kinds %s", d.Index, d.ServerCommit, strings.Join(d.Bounds, " "), d.Depths, kindsPath)
		if err := c.save(); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("dump %d's graph kinds %s: %w", d.Index, kindsPath, err)
	}
	if d.Copies == nil {
		routes := map[string]string{}
		rep, err := c.latestReport()
		if err != nil {
			return err
		}
		if rep != nil {
			for _, r := range rep.NextDumpRoutes {
				routes[r.Shape] = r.DiskType
			}
		}
		d.Copies = c.copiesOf(routes)
		for i, cp := range d.Copies {
			cp.Job = fmt.Sprintf("%s-d%d-c%d", c.st.ID, d.Index, i+1)
			if err := c.refuseKeptClone(cp); err != nil {
				return err
			}
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	_, by := copyWindow(d.Snapshot)
	if !c.seedFetched && slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return c.seedOwed(d, cp) }) {
		dir := c.path(campaignSeedDir)
		c.say("dump %d: fetching the seed's parts, file artifacts of %s, into %s (cluster.sh seed-fetch), each checked, before its copies' restores", d.Index, d.SeedIssue, dir)
		if err := c.tools.SeedFetch(ctx, c.st.Config.ClusterSh, c.st.Config.Namespace, d.SeedManifest, d.SeedIssue, dir); err != nil {
			return fmt.Errorf("dump %d: fetching the seed's parts: %w", d.Index, err)
		}
		c.seedFetched = true
	}
	var prepared *campaignJob
	var restores []*campaignJob
	for _, cp := range d.Copies {
		if cp.Role != campaignRolePrepare || cp.Dead != "" {
			continue
		}
		if c.job(cp.Job) == nil && d.SeedManifest == "" && d.AcceptReason == "" && c.now().After(by) {
			if err := c.copyDied(d, cp, fmt.Sprintf("void: its restore would start at %s, past %s, 24 hours after the dump's snapshot", stampUTC(c.now()), stampUTC(by))); err != nil {
				return err
			}
			continue
		}
		j, err := c.copyJob(ctx, d, cp)
		if err != nil {
			return err
		}
		if j == nil {
			continue
		}
		restores = append(restores, j)
		if cp.Key == tableCopyPrepared {
			prepared = j
		}
	}
	if err := c.drive(ctx, restores, 0, func() bool { return prepared == nil || prepared.Fetched }); err != nil || c.st.Outcome != nil {
		return err
	}
	if prepared != nil {
		if err := c.copyEnded(ctx, prepared); err != nil || c.st.Outcome != nil || d.Done != "" {
			return err
		}
	}
	for _, cp := range d.Copies {
		j := c.job(cp.Job)
		if cp.Role == campaignRoleDerive && j == nil {
			var err error
			if j, err = c.startMove(ctx, d, cp); err != nil {
				return err
			}
		}
		if j != nil && j.Fetched {
			if err := c.copyEnded(ctx, j); err != nil || c.st.Outcome != nil {
				return err
			}
		}
	}
	if !slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Dead == "" }) {
		return c.endDump(d, fmt.Sprintf("every copy of dump %d is gone, so it makes no run: the next dump owes them, counting toward no stop and no hold", d.Index))
	}
	return nil
}

// startMove makes a move's Job, or none while something holds the move.
func (c *campaign) startMove(ctx context.Context, d *campaignDump, cp *campaignCopy) (*campaignJob, error) {
	if cp.Dead != "" || c.searchIndexHolds(d, cp) || c.firstMoveHeld(cp) || c.moveAwaitsWord(cp) {
		return nil, nil
	}
	if waits, err := c.waitsForClones(ctx, d, cp); err != nil || waits {
		return nil, err
	}
	return c.copyJob(ctx, d, cp)
}

func (c *campaign) movesAfterClones(cp *campaignCopy) bool {
	if cp.Role != campaignRoleDerive {
		return false
	}
	s, _ := c.table.shape(cp.Shapes[0])
	return s.Derive != nil && (s.Derive.AfterClones || s.OnWord)
}

// waitsForClones is whether a move that the table puts after the clones has to wait for one: a move's own clone holds
// the prepared copy, for hours on a slow day, and no run could be cloned from it meanwhile.
func (c *campaign) waitsForClones(ctx context.Context, d *campaignDump, cp *campaignCopy) (bool, error) {
	if !c.movesAfterClones(cp) {
		return false, nil
	}
	prepared, _ := c.copyOf(d, "")
	if prepared.Instance == "" {
		return true, nil
	}
	for _, shape := range prepared.Shapes {
		made := slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
			return j.Role == campaignRoleShape && j.Dump == d.Index && j.Shape == shape && j.State != jobQueued
		})
		if !made && !c.firstHolds(shape) && !c.awaitsWord(shape) {
			return true, nil
		}
	}
	return c.cloning(ctx, prepared.Instance)
}

var campaignCopyJobName = regexp.MustCompile(`^(c[0-9a-f]{4})-d1-c1$`)

// takeCopy follows the Job that made the copy before the campaign began, with that Job's own arguments
// and times: its instance ends at their --delete-after, and its files lie in the log from its making on.
func (c *campaign) takeCopy(ctx context.Context, d *campaignDump, cp *campaignCopy) (*campaignJob, error) {
	made, err := c.kube.Made(ctx, cp.Job)
	if err != nil {
		return nil, fmt.Errorf("-copy-job %s: %w", cp.Job, err)
	}
	prefix, sum := argAfterFlag(made.Args, "--dump-prefix"), argAfterFlag(made.Args, "--dump-manifest-sha256")
	if cp.Role != campaignRolePrepare || len(made.Args) == 0 || made.Args[0] != campaignRolePrepare || prefix != d.Prefix || sum != d.ManifestSHA {
		return nil, fmt.Errorf("-copy-job %s is no prepare of this campaign's copy %s and dump: it restores %q with the manifest's SHA-256 %q, and the dump is %q with %q", cp.Job, cp.Key, prefix, sum, d.Prefix, d.ManifestSHA)
	}
	j := &campaignJob{Name: cp.Job, Role: cp.Role, Dump: d.Index, Copy: cp.Key, Args: made.Args, LogRun: argAfterFlag(made.Args, "--log-run"),
		Dir: c.path("dumps", strconv.Itoa(d.Index), "copies", cp.Key), State: jobRunning, CreatedAt: made.CreatedAt}
	c.st.Jobs = append(c.st.Jobs, j)
	c.say("took over the Job %s, made at %s: %s", j.Name, stampUTC(j.CreatedAt), j.what())
	return j, c.save()
}

func (c *campaign) copyJob(ctx context.Context, d *campaignDump, cp *campaignCopy) (*campaignJob, error) {
	j := c.job(cp.Job)
	if j == nil && cp.Job == c.st.CopyJob {
		return c.takeCopy(ctx, d, cp)
	}
	if j == nil {
		if let, err := c.publicProjectsLet(d, fmt.Sprintf("dump %d's copy %s", d.Index, cp.Key), c.copyChecked(cp)); err != nil || !let {
			return nil, err
		}
		args, err := c.copyArgs(d, cp)
		if err != nil {
			return nil, err
		}
		var asks campaignAsk
		if cp.Role == campaignRoleDerive {
			if asks, err = c.requests(ctx, args); err != nil {
				return nil, err
			}
		}
		j = &campaignJob{Name: cp.Job, Role: cp.Role, Dump: d.Index, Copy: cp.Key, Args: args, Asks: asks, LogRun: c.nextLogRun(),
			Dir: c.path("dumps", strconv.Itoa(d.Index), "copies", cp.Key), State: jobCreating, CreatedAt: c.now()}
		c.st.Jobs = append(c.st.Jobs, j)
		if err := c.save(); err != nil {
			return nil, err
		}
	}
	if j.State == jobCreating {
		if err := c.create(ctx, j); err != nil {
			return nil, err
		}
	}
	if c.seedOwed(d, cp) {
		c.startCarrier(ctx, d, j)
	}
	return j, nil
}

const campaignSeedDir = "seed-parts"

type campaignCarrier struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (c *campaign) carrierFile(d *campaignDump, job string) string {
	return c.path("dumps", strconv.Itoa(d.Index), "carriers", job+".json")
}

func (c *campaign) seedOwed(d *campaignDump, cp *campaignCopy) bool {
	if d.SeedManifest == "" || cp.Role != campaignRolePrepare || cp.Dead != "" {
		return false
	}
	j := c.job(cp.Job)
	if j == nil {
		return true
	}
	if j.EndedAt != nil || j.State == jobSucceeded || j.State == jobFailed {
		return false
	}
	rec, found, err := readStepFile[campaignCarrier](c.carrierFile(d, j.Name), "seed carrier", "a seed carrier's end", true)
	return err != nil || !found || !rec.OK
}

func (c *campaign) startCarrier(ctx context.Context, d *campaignDump, j *campaignJob) {
	if _, started := c.carriers[j.Name]; started {
		return
	}
	if c.carriers == nil {
		c.carriers = map[string]chan struct{}{}
	}
	done := make(chan struct{})
	c.carriers[j.Name] = done
	rec := c.carrierFile(d, j.Name)
	log := strings.TrimSuffix(rec, ".json") + ".log"
	cfg, job, manifest, dir := c.st.Config, j.Name, d.SeedManifest, c.path(campaignSeedDir)
	c.say("dump %d: the seed's carrier for the copy Job %s starts (cluster.sh seed-carry), its output in %s", d.Index, job, log)
	go func() {
		defer close(done)
		out := campaignCarrier{OK: true}
		err := os.MkdirAll(filepath.Dir(rec), 0o755)
		if err == nil {
			_ = os.Remove(rec)
			err = c.tools.SeedCarry(ctx, cfg.ClusterSh, cfg.Namespace, job, manifest, dir, log)
		}
		if err != nil {
			out = campaignCarrier{Error: err.Error()}
		}
		_ = writeIndentedJSON(rec, out)
	}()
}

func (c *campaign) carrierFailure(d *campaignDump, j *campaignJob) string {
	if done, started := c.carriers[j.Name]; started {
		select {
		case <-done:
		case <-time.After(time.Minute):
		}
	}
	rec, found, err := readStepFile[campaignCarrier](c.carrierFile(d, j.Name), "seed carrier", "a seed carrier's end", true)
	if err != nil || !found || rec.OK {
		return ""
	}
	return rec.Error
}

func (c *campaign) nextLogRun() string {
	c.st.LogRun++
	_, issue, _ := strings.Cut(c.st.Config.Issue, "-")
	return fmt.Sprintf("i%04s-%d", issue, c.st.LogRun)
}

func firstLogRun(id string, at time.Time) int {
	sum := sha256.Sum256([]byte(id + stampUTC(at)))
	return int(binary.BigEndian.Uint32(sum[:]) % 900000)
}

func (c *campaign) copyEnded(ctx context.Context, j *campaignJob) error {
	d := c.st.Dumps[j.Dump-1]
	cp := d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Job == j.Name })]
	if j.State == jobFailed {
		if slices.ContainsFunc(c.st.Stops, func(s campaignStop) bool { return s.Copy == cp.Job }) || cp.Dead != "" {
			return nil
		}
		if deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(j.Args, "--delete-after")); err == nil && j.EndedAt != nil && !j.EndedAt.Before(deleteAfter) {
			return c.copyDied(d, cp, fmt.Sprintf("its instance's life ended at %s, before it was ready (Job %s: %s)", stampUTC(deleteAfter), j.Name, cmp.Or(j.Failure, "no reason given")))
		}
		if cp.Role == campaignRoleDerive {
			return c.copyDied(d, cp, fmt.Sprintf("its move (Job %s) failed: %s", j.Name, cmp.Or(j.Failure, "no reason given")))
		}
		why := fmt.Sprintf("dump %d's copy %s (Job %s) failed: %s", d.Index, cp.Key, j.Name, c.prepareFailure(ctx, j))
		if carried := c.carrierFailure(d, j); d.SeedManifest != "" && carried != "" {
			why += "; its seed carrier failed: " + carried
		}
		if cp.Key == tableCopyPrepared {
			return c.end(campaignOutcome{Stopped: why})
		}
		for _, name := range cp.Shapes {
			c.st.FailureStops[name] = why
			c.st.Stops = append(c.st.Stops, campaignStop{At: c.now(), Shape: name, Copy: cp.Job, Reason: why})
		}
		c.say("STOP, tell the architect: %s, so %s run no more", why, strings.Join(cp.Shapes, ", "))
		return c.save()
	}
	if cp.Instance == "" {
		inst, err := readCampaignInstance(j.Dir)
		if err != nil {
			return fmt.Errorf("the copy %s: %w", cp.Key, err)
		}
		rec, _, err := readStepFile[struct {
			FrozenAt    *time.Time `json:"frozen_at"`
			FinishedAt  *time.Time `json:"finished_at"`
			GuardBefore string     `json:"guard_before"`
			GuardAfter  string     `json:"guard_after"`
			Mark        *struct {
				SHA256   string `json:"sha256"`
				Instance string `json:"instance"`
			} `json:"mark"`
			campaignSearchIndexRead
			campaignGraphReads
		}](filepath.Join(j.Dir, campaignLastFile[j.Role]), "copy record", "a copy's record", false)
		if err != nil {
			return err
		}
		if cp.Role == campaignRoleDerive {
			if cp.Ready = cmp.Or(rec.FrozenAt, rec.FinishedAt); cp.Ready == nil {
				return fmt.Errorf("the copy %s's %s holds neither frozen_at nor finished_at, when it was ready", cp.Key, campaignLastFile[j.Role])
			}
			prepared, _ := c.copyOf(d, "")
			cp.FrozenAt, cp.Multiple = prepared.FrozenAt, prepared.Multiple
		} else {
			cp.FrozenAt = rec.FrozenAt
			copied, _, err := readStepFile[struct {
				Multiple int        `json:"multiple"`
				ReadyAt  *time.Time `json:"ready_at"`
			}](filepath.Join(j.Dir, copyRecordFile), "copy", "a copy's copy.json", false)
			if err != nil {
				return fmt.Errorf("the copy %s's copy.json, which its runs reuse: %w", cp.Key, err)
			}
			if cp.Ready = copied.ReadyAt; cp.Ready == nil {
				return fmt.Errorf("the copy %s's copy.json names no ready_at, the end of its build, from which its runs' 24 hours run", cp.Key)
			}
			if c.st.Config.RecallCommand != "" {
				cp.Multiple = copied.Multiple
			}
		}
		if c.st.Config.DryRun && cp.Role == campaignRolePrepare && (rec.GuardBefore != "refused" || rec.GuardAfter != "passed" ||
			rec.Mark == nil || rec.Mark.SHA256 == "" || rec.Mark.Instance != inst.Name) {
			return fmt.Errorf("the dry run's copy %s's %s holds guard_before %q, guard_after %q and the mark %+v, not refused before a mark made on its instance %s and passed after it",
				cp.Key, campaignLastFile[j.Role], rec.GuardBefore, rec.GuardAfter, rec.Mark, inst.Name)
		}
		if cp.Role == campaignRolePrepare {
			if err := c.kube.MarkReady(ctx, j.Name, inst.Name, c.st.CopyHourUSD[cp.Key]); err != nil {
				return fmt.Errorf("the copy %s: writing on its Job that it is ready, for the clean-up: %w", cp.Key, err)
			}
		}
		cp.Instance = inst.Name
		c.say("dump %d: the copy %s is ready on %s", d.Index, cp.Key, inst.Name)
		if cp.Role == campaignRolePrepare {
			if err := c.sayCopyEnds(d, cp); err != nil {
				return err
			}
		}
		if why := rec.breaks(); cp.Role == campaignRolePrepare && why != "" {
			cp.SearchIndex = &campaignSearchIndexHold{Read: rec.text(), Breaks: why}
			c.say("FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT: dump %d's copy %s on %s makes no clone: %s. Its read before the freeze: %s. Its runs wait for INFRA-7302's fix, -resume -search-index-fix %s@%s=REFERENCE, and a run that wait makes late counts toward no stop and no hold",
				d.Index, cp.Key, inst.Name, why, cp.SearchIndex.Read, inst.Name, stampUTC(d.Snapshot))
		}
		if cp.Role == campaignRolePrepare {
			c.takeWalkDepth(d, cp, rec.campaignGraphReads)
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	if cp.StepMemory == nil {
		return c.stepMemory(ctx, j, cp)
	}
	return nil
}

func (c *campaign) makeRun(ctx context.Context, j *campaignJob, room campaignRoom) (bool, error) {
	cfg := c.st.Config
	d := c.st.Dumps[j.Dump-1]
	cp, from := c.copyOf(d, j.Shape)
	made := c.job(cp.Job)
	if cp.Instance == "" && made != nil && made.State == jobFailed && cp.Dead == "" && cp.Role != campaignRoleDerive {
		at := c.now()
		j.State, j.EndedAt, j.Failure, j.Fetched = jobFailed, &at, "its copy "+cp.Key+" failed", true
		return false, c.save()
	}
	if life, expired := c.copyExpired(cp); cp.Dead == "" && expired {
		if err := c.copyDied(d, cp, fmt.Sprintf("its instance's life ends at %s, before a run of it could be cloned", stampUTC(life))); err != nil {
			return false, err
		}
	}
	if cp.Dead != "" {
		if c.moveLost(cp) {
			return false, c.late(j, runLateOwnSteps, false, "late from its own steps: its move "+cp.Key+" is gone: "+cp.Dead)
		}
		j.State, j.Late = jobLate, "its copy "+cp.Key+" is gone: "+cp.Dead
		c.say("dump %d, wave %d: %s's %s run goes to the next dump, counting toward no stop and no hold: %s", j.Dump, j.Wave, j.Shape, j.Kind, j.Late)
		return false, c.save()
	}
	if from.Ready == nil {
		return false, nil
	}
	var store *campaignRunStore
	var asks campaignAsk
	placed := false
	if !c.loadWaits() && !c.searchIndexHolds(d, cp) && !c.walkDepthHolds() {
		var err error
		var short *campaignShort
		if store, asks, short, err = c.roomFor(ctx, j, room); err != nil {
			return false, err
		}
		placed = short == nil
		if placed && j.PlaceAt == nil {
			at := c.now()
			j.PlaceAt = &at
			if err := c.save(); err != nil {
				return false, err
			}
		}
	}
	if late, why, byLoad := c.lateness(d, j); late != "" {
		own := late == runLateOwnSteps
		return false, c.late(j, late, own && !byLoad && waitsOnVerdicts(j.Kind) && c.recallOf(d, c.checkedCopy(d, cp)).WaitedNoHold, why)
	}
	if cp.Instance == "" || !placed {
		return false, nil
	}
	if held, err := c.cloning(ctx, cp.Instance); err != nil || held {
		return false, err
	}
	if starts, err := c.neighbourHoursLetStart(ctx, j); err != nil || !starts {
		return false, err
	}
	args, sessions, step4, err := c.shapeArgs(d, *j.Planned, j.Wave, store,
		c.pausesForCheck(d, cp, j.Kind) && c.recallHostRun(j))
	if err != nil {
		return false, err
	}
	shape, err := c.shapeOf(j.Shape)
	if err != nil {
		return false, err
	}
	if let, err := c.publicProjectsLet(d, j.what(), c.lastWindowEnd(shape, *j.Planned, args)); err != nil || !let {
		return false, err
	}
	j.Settings = c.runSettings(j.Kind, shape)
	j.Args, j.PrewarmSessions, j.Store, j.Asks, j.Step4, j.CreatedAt, j.State = args, sessions, store, asks, step4, c.now(), jobCreating
	j.RecallClaimBytes = c.prospectiveRecallBytes(j)
	if mode := argAfterFlag(args, "--swap-index"); mode != "" {
		j.Swap = &campaignSwap{Mode: mode}
	}
	if g := c.st.FirstGate; g != nil && cfg.FirstAuto && g.FrozenBy == "" && j.Shape == cfg.FirstAlone && j.Kind == shapeKindFirst {
		g.FrozenBy = j.Name
	}
	if err := c.save(); err != nil {
		return false, err
	}
	if store != nil && store.Cut {
		c.say("the run %s (%s) takes a hub store of %.0f bytes a replica, %s of step 4, not its full store of %.0f bytes for %s, which the room does not hold: its step 4 may be cut by the store, its length then a lower bound",
			j.Name, j.what(), store.Bytes, time.Duration(store.Step4S)*time.Second, store.FullBytes, time.Duration(store.FullS)*time.Second)
	}
	return true, c.create(ctx, j)
}

func (c *campaign) lateness(d *campaignDump, j *campaignJob) (string, string, bool) {
	cp, from := c.copyOf(d, j.Shape)
	clone := time.Duration(c.st.Config.Clone)
	_, startBy := runWindow(*from.Ready)
	own, place := c.now(), c.now()
	if cp.Ready != nil {
		own = maxTime(*cp.Ready, j.CreatedAt)
	}
	if j.PlaceAt != nil {
		place = *j.PlaceAt
	}
	late := runLate(startBy, c.now(), place, own, clone)
	if late == "" {
		return "", "", false
	}
	g := c.searchIndexCopy(d, cp)
	waitedFor := func(came *time.Time) bool {
		return g.Ready != nil && !maxTime(*g.Ready, j.CreatedAt).Add(clone).After(startBy) && (came == nil || came.Add(clone).After(startBy))
	}
	if g.SearchIndex != nil && waitedFor(g.SearchIndex.FixedAt) {
		return runLateForSearchIndexFix, fmt.Sprintf("late for INFRA-7302's fix of its copy %s's search index build: the copy made no clone until it came, and it had not come by %s, in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready; it counts toward no stop and no hold",
			g.Key, stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key), false
	}
	if h := c.st.WalkDepth; h != nil && h.HeldAt != nil && !h.HeldAt.Add(clone).After(startBy) && waitedFor(h.WordAt) {
		return runLateForWalkDepth, fmt.Sprintf("late for the word on how deep the campaign's runs walk the meaning graphs: no run was made from %s until it came, and it had not come by %s, in time for a clone by the start at %s",
			stampUTC(*h.HeldAt), stampUTC(startBy.Add(-clone)), stampUTC(startBy)), false
	}
	if !own.Add(clone).After(startBy) {
		switch c.loadLateness(startBy.Add(-clone)) {
		case runLateOwnSteps:
			return runLateOwnSteps, fmt.Sprintf("late from its own steps: production's databases' load, which no counted run starts before, was not read by %s, in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready",
				stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key), true
		case runLateForLoadRuling:
			return runLateForLoadRuling, fmt.Sprintf("late for INFRA-7170's architect's ruling on %s, which hold the counted runs: no counted run started until it came, and it had not come by %s, in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready; it counts toward no stop and no hold",
				strings.Join(c.st.InstanceLoad.held(), ", "), stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key), true
		}
	}
	if late == runLateForPlace {
		return late, fmt.Sprintf("late for want of a place: no place with room for its store freed by %s, in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready",
			stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key), false
	}
	return late, fmt.Sprintf("late from its own steps: its copy %s was not ready by %s, in time for its clone to be made and patched before its start by %s, 24 hours after the copy %s was ready",
		cp.Key, stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key), false
}

func waitsOnVerdicts(kind shapeRunKind) bool {
	return kind == shapeKindSecond || kind.control()
}

func (c *campaign) copyDied(d *campaignDump, cp *campaignCopy, why string) error {
	cp.Dead = why
	c.say("dump %d: the copy %s is gone: %s; its queued runs on the dump go to the next dump, %s", d.Index, cp.Key, why,
		map[bool]string{true: "late from their own steps", false: "counting toward no stop and no hold"}[c.moveLost(cp)])
	if cp.Key == tableCopyPrepared && cp.Ready == nil {
		for _, o := range d.Copies {
			if o != cp && o.Dead == "" && c.job(o.Job) == nil && (o.Role == campaignRoleDerive || o.Key == tableCopyAPrime) {
				o.Dead = "its prepared copy is gone: " + why
				c.say("dump %d: the copy %s, to be made from the prepared copy, goes with it", d.Index, o.Key)
			}
		}
	}
	return c.save()
}

func (c *campaign) moveLost(cp *campaignCopy) bool {
	return cp.Role == campaignRoleDerive && c.job(cp.Job) != nil && !cp.Closed
}

func (c *campaign) diedCopies() []string {
	var args []string
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if cp.Dead != "" && !c.moveLost(cp) {
				args = append(args, "-copy-died", cp.Key+"@"+stampUTC(d.Snapshot))
			}
		}
	}
	return args
}

func (c *campaign) endDump(d *campaignDump, why string) error {
	d.Done = why
	c.st.Decisions = append(c.st.Decisions, campaignDecision{At: c.now(), Dump: d.Index, Done: why})
	return c.save()
}

func (c *campaign) deadCopies(d *campaignDump) string {
	if d.Index < 2 {
		return ""
	}
	before := c.st.Dumps[d.Index-2]
	died := func(cp *campaignCopy) bool { return cp.Dead != "" && c.job(cp.Job) != nil }
	var waits []string
	for _, cp := range d.Copies {
		i := slices.IndexFunc(before.Copies, func(o *campaignCopy) bool { return o.Key == cp.Key && died(o) })
		key := cp.Key + "@" + stampUTC(d.Snapshot)
		if !died(cp) || i < 0 || slices.ContainsFunc(c.st.CopyRulings, func(r string) bool { return strings.HasPrefix(r, key+"=") }) {
			continue
		}
		waits = append(waits, fmt.Sprintf("the copy %s died on dumps %d and %d in a row (%s; then %s), its steps on dump %d: %s, and on dump %d: %s: post both through this issue's architect for INFRA-7170's architect's ruling on it, -copy-ruling %s=REFERENCE",
			cp.Key, before.Index, d.Index, before.Copies[i].Dead, cp.Dead, before.Index, c.copySteps(before.Copies[i]), d.Index, c.copySteps(cp), key))
	}
	return strings.Join(waits, "; ")
}

func (c *campaign) copySteps(cp *campaignCopy) string {
	j := c.job(cp.Job)
	if j == nil || !j.Fetched {
		return "no record"
	}
	steps, err := readCampaignSteps(filepath.Join(j.Dir, campaignLastFile[j.Role]))
	if err != nil {
		return "no record: " + err.Error()
	}
	return stepsText(steps)
}

func (c *campaign) late(j *campaignJob, cause string, recallWait bool, why string) error {
	trio := func(k shapeRunKind) bool { return k == shapeKindSecond || k.control() }
	for _, o := range c.st.Jobs {
		if o != j && (o.Role != campaignRoleShape || o.State != jobQueued || o.Dump != j.Dump || o.Wave != j.Wave || o.Shape != j.Shape || !trio(o.Kind) || !trio(j.Kind)) {
			continue
		}
		o.State, o.Late = jobLate, why
		for _, w := range c.st.Waves {
			for i := range w.Runs {
				if w.Dump == o.Dump && w.Runs[i].Job == o.Name {
					w.Runs[i].Fits = false
					if err := markPlanUnfit(w.Plan, []int{w.Runs[i].PlanIndex}, cause, recallWait); err != nil {
						return err
					}
				}
			}
		}
		c.say("dump %d, wave %d: %s's %s run is late and goes to the next dump: %s", o.Dump, o.Wave, o.Shape, o.Kind, why)
	}
	return c.save()
}

const campaignLifeMargin = time.Hour

// campaignReplayLists is cluster.sh's REPLAY_LISTS_SECONDS: the most that each replay takes to make its
// lists from the copy, before its load and so its warm-up begin.
const campaignReplayLists = time.Hour

const (
	campaignHubReplicas   = 3
	campaignHubWatchShare = 0.8
)

type campaignStep4 struct {
	Step            string  `json:"step"`
	Sessions        int     `json:"sessions"`
	StepOneSessions int     `json:"step_one_sessions"`
	StepOneRate     float64 `json:"step_one_rate_bytes_per_s"`
	Rate            float64 `json:"rate_bytes_per_s"`
	ScopeBytes      float64 `json:"scope_bytes"`
	PlannedEndS     float64 `json:"planned_end_s"`
}

func (c *campaign) step4Of(shape tableShape, step string, sessions int) *campaignStep4 {
	cfg := c.st.Config
	one := prewarmSessions(shape.Scope, shape.ReadLimitIOPS, shape.ReadLimitMiBps, cfg.PrewarmSessionMiBps, cfg.PrewarmProbeMs)
	s := &campaignStep4{Step: step, Sessions: sessions, StepOneSessions: one, StepOneRate: c.prewarmRate(shape.Name),
		ScopeBytes: c.st.Config.ScopeBytes.of(shape.Name)}
	s.Rate = s.StepOneRate * float64(sessions) / float64(one)
	s.PlannedEndS = s.ScopeBytes / s.Rate
	return s
}

type campaignRunStore struct {
	BeforeStep4S float64 `json:"before_step_4_s"`
	LeastS       float64 `json:"step_4_least_s"`
	FullS        float64 `json:"step_4_full_s"`
	FullBytes    float64 `json:"full_bytes"`
	Step4S       float64 `json:"step_4_s"`
	Bytes        float64 `json:"bytes"`
	ClaimBytes   int64   `json:"claim_bytes"`
	RoomBytes    float64 `json:"room_bytes"`
	Cut          bool    `json:"cut"`
	SwapS        float64 `json:"swap_s,omitempty"`
	SwapBytes    float64 `json:"swap_bytes,omitempty"`
}

func (c *campaign) storePlan(r campaignPlannedRun) (campaignRunStore, error) {
	cfg := c.st.Config
	shape, err := c.shapeOf(r.Shape)
	if err != nil {
		return campaignRunStore{}, err
	}
	warmup, headroom := time.Duration(cfg.Warmup).Seconds(), time.Duration(cfg.HeadroomDuration).Seconds()
	before, wall := warmup+time.Duration(cfg.Window).Seconds(), warmup+time.Duration(cfg.Window).Seconds()
	if shape.takesLaterSteps(r.Kind) && r.Steps == nil && r.Headroom {
		for _, f := range cfg.Headroom {
			v, _, _ := headroomFactor(f)
			before, wall = before+v*(warmup+headroom), wall+warmup+headroom
		}
	}
	if c.splitsMemory(r) {
		split := c.memorySplitTime().Seconds()
		before, wall = before+split, wall+split
	}
	extraWarmup := max(0, campaignMaxWarmup.Seconds()-warmup)
	before, wall = before+extraWarmup, wall+extraWarmup
	s := campaignRunStore{BeforeStep4S: before}
	if p := c.prewarmPlan(shape, r); len(p.items) > 0 {
		life := (c.st.Config.runLife(shape) - campaignLifeMargin).Seconds() - wall
		s.LeastS = time.Hour.Seconds()
		s.FullS = s.LeastS * float64(len(p.items))
		if p.step4 != nil {
			s.FullS = 2 * p.step4.PlannedEndS
		}
		s.FullS = max(s.LeastS, min(s.FullS, life))
	}
	return s, nil
}

type campaignStreamBytes struct {
	Stream     string  `json:"stream"`
	Bytes      float64 `json:"bytes"`
	Unmeasured bool    `json:"unmeasured,omitempty"`
}

func hubStreams(hub *campaignHubFile, seconds float64) ([]campaignStreamBytes, float64) {
	var streams []campaignStreamBytes
	total := 0.0
	for _, s := range hub.Streams {
		b := 0.0
		if !s.Unmeasured {
			b = *s.GrowthBytesPerHour * seconds / time.Hour.Seconds()
		}
		switch {
		case s.MaxBytes >= 0 && (s.Discard == "new" || s.Unmeasured):
			b = s.MaxBytes
		case s.MaxBytes >= 0:
			b = min(b, s.MaxBytes)
		}
		streams = append(streams, campaignStreamBytes{Stream: s.Stream, Bytes: b, Unmeasured: s.Unmeasured})
		total += b
	}
	if hub.MaxFileStore != nil {
		total = min(total, *hub.MaxFileStore)
	}
	return streams, total
}

func (c *campaign) taking(s campaignRunStore, step4 float64) campaignRunStore {
	_, s.Bytes = hubStreams(c.st.Config.Hub, s.BeforeStep4S+step4)
	_, s.FullBytes = hubStreams(c.st.Config.Hub, s.BeforeStep4S+s.FullS)
	if s.SwapS > 0 {
		_, with := hubStreams(c.st.Config.Hub, s.BeforeStep4S+step4+s.SwapS)
		s.SwapBytes, s.Bytes = with-s.Bytes, with
	}
	s.Step4S = step4
	s.ClaimBytes = int64(math.Ceil(s.Bytes / campaignHubWatchShare))
	s.RoomBytes = campaignHubReplicas * math.Ceil(float64(s.ClaimBytes)/(1<<30)) * (1 << 30)
	s.Cut = step4 < s.FullS
	return s
}

func (c *campaign) postStores(ctx context.Context) error {
	if !c.st.Config.DryRun {
		return nil
	}
	hub, found, err := readStepFile[campaignHubFile](c.path(campaignHubGrowthFile), "hub growth", "a hub-growth.json", true)
	if err != nil {
		return err
	}
	if !found {
		if c.st.Outcome != nil && c.st.Outcome.Stopped != "" {
			return nil
		}
		return fmt.Errorf("the dry run measured no hub store growth: %s is missing", c.path(campaignHubGrowthFile))
	}
	type sized struct {
		Run      string          `json:"run"`
		Shape    string          `json:"shape"`
		Kind     shapeRunKind    `json:"kind"`
		HubClaim json.RawMessage `json:"hub_claim"`
		Window   string          `json:"step_4_window,omitempty"`
		Step4    *campaignStep4  `json:"step_4_plan,omitempty"`
	}
	type store struct {
		Shape        string                `json:"shape"`
		BeforeStep4S float64               `json:"before_step_4_s"`
		LeastS       float64               `json:"step_4_least_s"`
		FullS        float64               `json:"step_4_full_s"`
		Least        []campaignStreamBytes `json:"least"`
		LeastBytes   float64               `json:"least_bytes"`
		Full         []campaignStreamBytes `json:"full"`
		FullBytes    float64               `json:"full_bytes"`
	}
	post := struct {
		Runs  []sized      `json:"runs"`
		First []store      `json:"first_runs"`
		Room  campaignRoom `json:"room"`
	}{Runs: []sized{}}
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || !j.Fetched || j.Args == nil {
			continue
		}
		rec, _, err := readStepFile[struct {
			HubClaim json.RawMessage `json:"hub_claim"`
		}](filepath.Join(j.Dir, shapeRecordFile), "shape record", "a shape.json", true)
		if err != nil {
			return err
		}
		post.Runs = append(post.Runs, sized{Run: j.Name, Shape: j.Shape, Kind: j.Kind, HubClaim: rec.HubClaim,
			Window: argAfterFlag(j.Args, "--prewarm-past-60-size"), Step4: j.Step4})
	}
	for _, s := range c.table.Shapes {
		p, err := c.storePlan(campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Fleet: c.table.Fleet.Name, Headroom: true})
		if err != nil {
			return err
		}
		least, leastBytes := hubStreams(&hub, p.BeforeStep4S+p.LeastS)
		full, fullBytes := hubStreams(&hub, p.BeforeStep4S+p.FullS)
		post.First = append(post.First, store{Shape: s.Name, BeforeStep4S: p.BeforeStep4S, LeastS: p.LeastS, FullS: p.FullS,
			Least: least, LeastBytes: leastBytes, Full: full, FullBytes: fullBytes})
	}
	if post.Room, err = c.room(ctx, c.claimingNames()); err != nil {
		return err
	}
	out := c.path("dry-run-stores.json")
	if err := writeIndentedJSON(out, post); err != nil {
		return err
	}
	c.say("the dry run's runs' hub stores, sized from every byte sent, and each campaign first run's least and full store by stream from the growth they measured, beside the namespace's room now, are in %s; post them", out)
	return nil
}

func argAfterFlag(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

var campaignCopyHub = campaignClaims{Bytes: campaignHubReplicas * 20 << 30, Count: campaignHubReplicas}

func (c *campaign) claimingJobs() []*campaignJob {
	var jobs []*campaignJob
	for _, j := range c.st.Jobs {
		if ((j.State == jobCreating || j.State == jobRunning) && (j.Role == campaignRoleShape || j.Role == campaignRolePrepare || j.Role == campaignRoleDerive || j.Role == campaignRoleRecall)) ||
			(j.Role == campaignRoleRecall && argAfterFlag(j.Args, "--check-claim") != "") {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

func (c *campaign) claimingNames() []string {
	var names []string
	for _, j := range c.claimingJobs() {
		names = append(names, j.Name)
	}
	return names
}

func (c *campaign) roomLeft(room campaignRoom) (storage, claims, whole, wholeClaims float64) {
	whole, wholeClaims = math.Inf(1), math.Inf(1)
	bound, held := campaignClaims{}, campaignClaims{}
	for _, j := range c.claimingJobs() {
		b := room.Bound[j.Name]
		bound.Bytes, bound.Count = bound.Bytes+b.Bytes, bound.Count+b.Count
		switch {
		case j.Role == campaignRoleRecall && argAfterFlag(j.Args, "--check-claim") != "":
			bytes, _ := strconv.ParseInt(argAfterFlag(j.Args, "--check-claim-bytes"), 10, 64)
			held.Bytes, held.Count = held.Bytes+max(float64(bytes), b.Bytes), held.Count+max(1, b.Count)
		case j.Role == campaignRoleRecall:
		case j.Role != campaignRoleShape:
			held.Bytes, held.Count = held.Bytes+max(campaignCopyHub.Bytes, j.Asks[quotaStorage], b.Bytes), held.Count+max(campaignCopyHub.Count, b.Count)
		case j.Store != nil:
			held.Bytes, held.Count = held.Bytes+j.Store.RoomBytes, held.Count+campaignHubReplicas
		case j.Role == campaignRoleShape && c.st.Config.DryRun:
			held.Bytes, held.Count = held.Bytes+max(campaignCopyHub.Bytes, j.Asks[quotaStorage], b.Bytes), held.Count+max(campaignHubReplicas, b.Count)
		}
		if reserved := c.untransferredRecallReservation(j); reserved > 0 {
			held.Bytes, held.Count = held.Bytes+float64(reserved), held.Count+1
		}
	}
	if room.Storage != nil {
		whole = *room.Storage + bound.Bytes
	}
	if room.Claims != nil {
		wholeClaims = *room.Claims + float64(bound.Count)
	}
	if cap := c.st.Config.StorageCap; cap > 0 {
		if r := c.st.Records; r != nil {
			cap -= float64(r.Bytes)
		}
		whole = min(whole, cap)
	}
	return whole - held.Bytes, wholeClaims - float64(held.Count), whole, wholeClaims
}

func (c *campaign) storeFor(j *campaignJob, room campaignRoom) (*campaignRunStore, error) {
	if c.st.Config.DryRun {
		return nil, nil
	}
	plan, err := c.storePlan(*j.Planned)
	if err != nil {
		return nil, err
	}
	waiting := 0.0
	for _, o := range c.st.Jobs {
		if o != j && o.Role == campaignRoleShape && o.State == jobQueued {
			p, err := c.storePlan(*o.Planned)
			if err != nil {
				return nil, err
			}
			waiting += c.taking(p, p.LeastS).RoomBytes
		}
	}
	free, claims := c.storageLeft(j, room)
	least := c.taking(plan, plan.LeastS)
	if least.RoomBytes > free || claims < campaignHubReplicas {
		return nil, nil
	}
	if full := c.taking(plan, plan.FullS); full.RoomBytes <= free-waiting {
		if c.swapMode(*j.Planned) == swapModeSwap {
			plan.SwapS = campaignSwapBound.Seconds()
			if both := c.taking(plan, plan.FullS); both.RoomBytes <= free-waiting {
				return &both, nil
			}
		}
		return &full, nil
	}
	lo, hi := plan.LeastS, plan.FullS
	for hi-lo > 1 {
		mid := math.Floor(lo + (hi-lo)/2)
		if c.taking(plan, mid).RoomBytes <= free-waiting {
			lo = mid
		} else {
			hi = mid
		}
	}
	s := c.taking(plan, lo)
	return &s, nil
}

func (c *campaign) refuseLeastStores(runs []campaignPlannedRun, room campaignRoom) error {
	if c.st.Config.DryRun {
		return nil
	}
	_, _, whole, wholeClaims := c.roomLeft(room)
	if wholeClaims < campaignHubReplicas {
		return fmt.Errorf("the namespace's quota leaves the campaign %.0f claims (%s), and a run's hub takes %d: no run starts", wholeClaims, room.From, campaignHubReplicas)
	}
	for _, r := range runs {
		p, err := c.storePlan(r)
		if err != nil {
			return err
		}
		if c.st.Config.RecallCommand != "" && (whole < float64(c.recallClaimBytes()) || wholeClaims < campaignHubReplicas+1) {
			return errors.New("the campaign's room cannot hold a run's hub and its required private recall claim")
		}
		if least := c.taking(p, p.LeastS); least.RoomBytes > whole {
			return fmt.Errorf("%s's %s run's least store takes %.0f bytes, %d hub claims of %d bytes for %s before step 4 and %s of it, and the campaign's whole room is %.0f bytes (%s): no run starts",
				r.Shape, r.Kind, least.RoomBytes, campaignHubReplicas, least.ClaimBytes, time.Duration(p.BeforeStep4S)*time.Second, time.Duration(p.LeastS)*time.Second,
				whole, cmp.Or(c.st.Config.StorageCapSource, room.From))
		}
	}
	return nil
}

func (c *campaign) yield(ctx context.Context, jobs []*campaignJob) error {
	owed, err := c.waitingForPlace(ctx, jobs)
	if err != nil {
		return err
	}
	for _, o := range jobs {
		if o.State == jobRunning && o.freesItsPlace() {
			owed--
		}
	}
	for _, j := range jobs {
		if owed <= 0 {
			return nil
		}
		if j.Role != campaignRoleShape || j.State != jobRunning || c.keepsItsSteps(j) || !(j.swapping() || (j.Yielded == "" && slices.Contains(j.Args, "--prewarm"))) {
			continue
		}
		if err := c.ask(&j.YieldAsked); err != nil {
			return err
		}
		step, err := c.kube.Yield(ctx, j.Name)
		if err != nil {
			return err
		}
		if step == "" {
			continue
		}
		owed--
		if j.swapping() && step == campaignSwapStep {
			j.Swap.Ended = "yield"
			c.say("the run %s's index swap ends at its next read of its yield file, its replay stopped before it posts: a run waits for its place", j.Name)
		} else {
			j.Yielded = step
			c.say("the run %s's step %s ends at its next read of its yield file, and its later steps are skipped: a run waits for its place", j.Name, step)
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

// waitingForPlace counts the queued runs that only a place holds back: not those that -first-alone
// or another clone of their copy does, for which a running step would be cut in vain.
func (c *campaign) waitingForPlace(ctx context.Context, jobs []*campaignJob) (int, error) {
	n, cloning := 0, map[string]bool{}
	for _, o := range jobs {
		if o.Role != campaignRoleShape || o.State != jobQueued || c.firstHolds(o.Shape) {
			continue
		}
		cp, _ := c.copyOf(c.st.Dumps[o.Dump-1], o.Shape)
		if cp.Instance == "" {
			continue
		}
		held, known := cloning[cp.Instance]
		if !known {
			var err error
			if held, err = c.cloning(ctx, cp.Instance); err != nil {
				return 0, err
			}
			cloning[cp.Instance] = held
		}
		if !held {
			n++
		}
	}
	return n, nil
}

type campaignInstance struct {
	Name    string `json:"name"`
	Tier    string `json:"tier"`
	Address string `json:"address"`
}

func readCampaignInstance(dir string) (campaignInstance, error) {
	inst, _, err := readStepFile[campaignInstance](filepath.Join(dir, shapeInstanceFile), "instance", "an instance line", false)
	if err == nil && inst.Name == "" {
		err = fmt.Errorf("%s names no instance", filepath.Join(dir, shapeInstanceFile))
	}
	return inst, err
}

func (c *campaign) copyOf(d *campaignDump, shape string) (*campaignCopy, *campaignCopy) {
	var serving, prepared *campaignCopy
	for _, cp := range d.Copies {
		if cp.Key == tableCopyPrepared {
			prepared = cp
		}
		if slices.Contains(cp.Shapes, shape) {
			serving = cp
		}
	}
	if serving == nil {
		serving = prepared
	}
	if serving.Role != campaignRoleDerive {
		return serving, serving
	}
	return serving, prepared
}

var campaignSetFlags = []string{"--namespace", "--prepared", "--instance-part", "--delete-after", "--m1-life", "--ready-tier", "--tier", "--edition", "--zonal",
	"--regional", "--zone", "--storage-type", "--storage-gb", "--iops", "--throughput", "--data-cache", "--no-data-cache",
	"--instance-prefix", "--tool-configmap", "--tool-key", "--scratch-sql-image", "--prod-address", "--reuse-copy",
	"--neighbour-profile", "--drop-neighbours", "--wave", "--run-kind", "--base-build", "--dispatch-image", "--dispatch-commit",
	"--headroom", "--headroom-duration", "--connection-memory-split", "--prewarm", "--prewarm-last", "--prewarm-past-search-limit", "--prewarm-duration", "--prewarm-at", "--prewarm-past-60", "--prewarm-past-60-size",
	"--prewarm-scope-bytes", "--warmup", "--duration", "--fault-delay", "--dump-bucket", "--dump-claim", "--dump-prefix", "--accept-dump", "--accept-dump-reason", "--public-projects", "--title-check-accept", "--seed-manifest", "--seed-issue",
	"--before-multiply-sql", "--multiply-end-by", "--index-allowance", "--money-stop", "--money-rate", "--money-hours", "--first-runs-by", "--shapes", "--hub-claim-bytes", "--pause-after-measured", "--pause-max", "--mark-sql", "--guard-sql", "--neighbour-prefix",
	"--start-by", "--schedule", "--schedule-start-minute", "--neighbour-start-minute", "--prepare-record", "--search-index-fix", "--swap-index", "--swap-index-bytes",
	"--production-env", "--graph-kinds", "--production-flags", "--production-flags-no-record",
	"--sql-proxy-image", "--sql-proxy-service-account", "--sql-proxy-admin-address", "--driver-sql-proxy-cpu", "--driver-sql-proxy-memory"}

func (c *campaign) toolArgs() []string {
	return append(c.scratchToolArgs(), "--prod-address", c.st.Config.ProdAddress)
}

func (c *campaign) scratchToolArgs() []string {
	cfg := c.st.Config
	args := []string{"--instance-prefix", cfg.InstancePrefix, "--tool-configmap", cfg.ToolConfigMap, "--tool-key", cfg.ToolKey}
	if cfg.ScratchSQLImage != "" {
		args = append(args, "--scratch-sql-image", cfg.ScratchSQLImage)
	}
	return args
}

// copyLife and runLife are how long after its create the instance of a copy and of a shape's run is
// deleted.
func (cfg campaignConfig) copyLife() time.Duration {
	return cmp.Or(time.Duration(cfg.CopyLife), campaignCopyDeleteAfter)
}

// deriveLife is the life of a copy made from the prepared one: a clone, which takes no longer life.
func (cfg campaignConfig) deriveLife() time.Duration {
	return min(cfg.copyLife(), campaignDeleteAfter)
}

// jobDeadline is a Job's activeDeadlineSeconds, which its pods take. A run's outlasts its instance; a
// prepare's ends a preparation that hangs, since a copy that it leaves costs its large machine.
func (cfg campaignConfig) jobDeadline(role string) time.Duration {
	if role == campaignRolePrepare {
		return max(time.Duration(cfg.JobDeadline), campaignPrepareMax+campaignLifeMargin)
	}
	return time.Duration(cfg.JobDeadline)
}

func (cfg campaignConfig) m1Life() time.Duration {
	return min(cmp.Or(time.Duration(cfg.M1Life), campaignCloneLife), cfg.copyLife())
}

func (cfg campaignConfig) runLife(shape tableShape) time.Duration {
	return cmp.Or(time.Duration(shape.RunLife), time.Duration(cfg.RunLife), campaignDeleteAfter)
}

// multiplyEndArgs bounds a prepared copy's multiply by the hours that its runs and prepare's later steps need. A life
// with no room for them all, such as a rehearsal's, gets no bound, which would stop its multiply after one replica.
func (c *campaign) multiplyEndArgs() []string {
	cfg := c.st.Config
	allowance := cmp.Or(time.Duration(cfg.IndexAllowance), campaignIndexAllowance)
	left := min(cfg.copyLife(), campaignPrepareMax) - campaignCopyStands - cmp.Or(time.Duration(cfg.AfterMultiply), campaignAfterMultiply)
	if left <= allowance {
		return nil
	}
	return []string{"--multiply-end-by", c.deleteAfter(left), "--index-allowance", strconv.FormatInt(int64(allowance/time.Minute), 10) + "m"}
}

var campaignMoneyStop = regexp.MustCompile(`STOPS FOR MONEY .*`)

// prepareFailure is why a preparation failed. Its Job's condition says the same for a fault and for a stop by money, which
// its log alone tells apart.
func (c *campaign) prepareFailure(ctx context.Context, j *campaignJob) string {
	reason := cmp.Or(j.Failure, "no reason given")
	log, err := c.kube.Log(ctx, j.Name)
	if err != nil {
		return fmt.Sprintf("%s; why stands in the log of the Job %s, which could not be read: %v", reason, j.Name, err)
	}
	return cmp.Or(campaignMoneyStop.FindString(log), reason)
}

// prepareMoneyArgs gives a preparation the bound of its cost and what its forecasts need. The price is the copy's list
// price, as in the campaign's estimate.
func (c *campaign) prepareMoneyArgs(cp *campaignCopy) []string {
	cfg := c.st.Config
	if cfg.PrepareHours == "" {
		return nil
	}
	return []string{"--money-stop", strconv.FormatFloat(cfg.PrepareStopFirst, 'f', -1, 64), "--money-rate", fmt.Sprintf("%.4f", c.st.CopyHourUSD[cp.Key]),
		"--money-hours", cfg.PrepareHours, "--first-runs-by", cfg.FirstRunsBy}
}

// campaignPrepareParts are the parts of -prepare-hours, in the order and form of cluster.sh prepare's --money-hours. At its
// limit a part goes on, and prepare's log says so.
const campaignPrepareParts = "before-sets=EXPECTED/SLOW,sets=EXPECTED/SLOW/LIMIT,after-sets=EXPECTED/SLOW/LIMIT,fill=EXPECTED/SLOW/LIMIT,indexes=EXPECTED/SLOW/LIMIT,after-indexes=EXPECTED/SLOW/LIMIT,clone=EXPECTED/SLOW,runs=EXPECTED/SLOW"

var campaignPrepareHours = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(/[0-9]+(\.[0-9]+)?)+$`)

// prepareLimitHours is how long a preparation takes whose parts each end at their limit: the slow hours before its multiply,
// which have none, and the five limits.
func prepareLimitHours(given string) (float64, error) {
	refused := fmt.Errorf("-prepare-hours %q is not %s, each in hours above 0 and none after a / fewer than those before it", given, campaignPrepareParts)
	parts, forms := strings.Split(given, ","), strings.Split(campaignPrepareParts, ",")
	if len(parts) != len(forms) {
		return 0, refused
	}
	sum := 0.0
	for i, form := range forms {
		name, hours, _ := strings.Cut(parts[i], "=")
		wantName, wantHours, _ := strings.Cut(form, "=")
		if name != wantName || !campaignPrepareHours.MatchString(hours) || strings.Count(hours, "/") != strings.Count(wantHours, "/") {
			return 0, refused
		}
		last := 0.0
		for _, text := range strings.Split(hours, "/") {
			h, err := strconv.ParseFloat(text, 64)
			if err != nil || !(h > 0) || h < last {
				return 0, refused
			}
			last = h
		}
		if name != "clone" && name != "runs" {
			sum += last
		}
	}
	return sum, nil
}

// checkPrepareMoney refuses a counted campaign without the bound of a preparation's cost, or with limits that together are
// longer than a preparation or its copy lasts. One that checks recall alone has no estimate and so no price to bound.
func checkPrepareMoney(cfg campaignConfig) error {
	given := cfg.PrepareStopFirst != 0 || cfg.PrepareHours != "" || cfg.FirstRunsBy != ""
	switch {
	case given && cfg.RecallOnly:
		return errors.New("-prepare-stop-first, -prepare-hours and -first-runs-by are refused with -recall-only, which prices no copy")
	case !given && cfg.DryRun:
		return nil
	case !(cfg.PrepareStopFirst > 0) || math.IsInf(cfg.PrepareStopFirst, 0):
		return errors.New("-prepare-stop-first is required, above 0: the dollars that the whole preparation of a copy may cost by its forecast after the first replica")
	}
	hours, err := prepareLimitHours(cfg.PrepareHours)
	if err != nil {
		return err
	}
	if most := min(cfg.copyLife(), campaignPrepareMax); hours > most.Hours() {
		return fmt.Errorf("-prepare-hours: a preparation whose parts each end at their limit takes %.1f hours, and it ends after %s: the limits must be lower", hours, most)
	}
	if at, err := time.Parse(time.RFC3339, cfg.FirstRunsBy); err != nil || stampUTC(at) != cfg.FirstRunsBy {
		return fmt.Errorf("-first-runs-by %q is not a UTC time YYYY-MM-DDTHH:MM:SSZ", cfg.FirstRunsBy)
	}
	return nil
}

// checkPrepareLimits refuses limits under which a copy with its 1x clone can cost more than -prepare-stop-first, as both
// stand until the limits run out.
func checkPrepareLimits(cfg campaignConfig, hourUSD float64) error {
	if cfg.PrepareHours == "" {
		return nil
	}
	hours, err := prepareLimitHours(cfg.PrepareHours)
	if err != nil {
		return err
	}
	if usd := (hours + cfg.m1Life().Hours()) * hourUSD; usd > cfg.PrepareStopFirst {
		return fmt.Errorf("-prepare-stop-first %.2f: a copy whose parts each end at their limit costs $%.2f, for its %.1f hours and its 1x clone's -m1-life of %s at $%.2f an hour each: lower the limits of -prepare-hours or raise the bound",
			cfg.PrepareStopFirst, usd, hours, cfg.m1Life(), hourUSD)
	}
	return nil
}

func (c *campaign) deleteAfter(life time.Duration) string {
	return stampUTC(c.now().Add(life).Truncate(time.Second))
}

func diskArgs(disk string, iops, throughput int64) []string {
	if disk != tableDiskHyperdisk {
		return nil
	}
	return []string{"--iops", strconv.FormatInt(iops, 10), "--throughput", strconv.FormatInt(throughput, 10)}
}

func (d *campaignDump) dumpArgs() []string {
	args := []string{"--dump-bucket", d.Bucket, "--dump-prefix", d.Prefix}
	if d.Claim != "" {
		args = []string{"--dump-claim", d.Claim, "--dump-prefix", d.Prefix, "--dump-manifest-sha256", d.ManifestSHA}
	}
	if d.AcceptReason != "" {
		args = append(args, "--accept-dump", d.Snapshot.UTC().Format(time.RFC3339Nano), "--accept-dump-reason", d.AcceptReason)
	}
	return args
}

func (c *campaign) copyArgs(d *campaignDump, cp *campaignCopy) ([]string, error) {
	cfg := c.st.Config
	if cp.Role == campaignRoleDerive {
		prepared, _ := c.copyOf(d, "")
		if prepared.Instance == "" {
			return nil, fmt.Errorf("dump %d's derive %s needs the prepared copy's instance, which it has not read", d.Index, cp.Key)
		}
		first, _ := c.table.shape(cp.Shapes[0])
		args := []string{campaignRoleDerive, "--namespace", cfg.Namespace, "--prepared", prepared.Instance, "--instance-part", cp.Job,
			"--delete-after", c.deleteAfter(cfg.deriveLife()), "--tier", first.Derive.Tier, "--storage-type", first.Derive.DiskType}
		args = append(args, diskArgs(first.Derive.DiskType, first.Derive.IOPS, first.Derive.ThroughputMiBps)...)
		args = append(args, c.toolArgs()...)
		args = append(args, "--shapes", strings.Join(cp.Shapes, ","), "--dispatch-commit", cfg.ServerCommit, "--dispatch-image", cfg.DispatchImage)
		args = append(args, c.searchIndexArgs(d, prepared)...)
		if d.SeedManifest == "" {
			args = append(args, "--public-projects", cfg.PublicProjects)
		}
		return append(args, cfg.UpArgs...), nil
	}
	args := []string{campaignRolePrepare, "--namespace", cfg.Namespace, "--instance-part", campaignPreparedPart + cp.Job, "--delete-after", c.deleteAfter(cfg.copyLife()),
		"--m1-life", strconv.FormatInt(int64(cmp.Or(time.Duration(cfg.M1Life), campaignCloneLife)/time.Minute), 10) + "m",
		"--tier", cp.Tier, "--edition", tableEditionEnterprise, "--zonal", "--storage-type", cp.DiskType,
		"--storage-gb", strconv.FormatInt(cfg.CopyStorageGB, 10)}
	args = append(args, diskArgs(cp.DiskType, c.copyIOPS(cp), c.copyThroughput(cp))...)
	args = append(args, c.multiplyEndArgs()...)
	args = append(args, c.prepareMoneyArgs(cp)...)
	args = append(args, c.toolArgs()...)
	if d.SeedManifest != "" {
		args = append(args, "--seed-manifest", d.SeedManifest, "--seed-issue", d.SeedIssue)
	} else {
		args = append(append(args, d.dumpArgs()...), "--public-projects", cfg.PublicProjects)
	}
	if !cfg.RecallOnly { // whose check runs on the copy itself
		args = append(args, "--ready-tier", campaignReadyTier)
	}
	args = append(args, "--title-check-accept", d.TitleColumns)
	args = append(args, "--mark-sql", cfg.MarkSQL, "--guard-sql", cfg.GuardSQL, "--neighbour-prefix", cfg.NeighbourPrefix)
	pass := c.versionPass()
	args = append(args, "--production-env", pass.Name+"="+pass.Value)
	served := cp.Shapes
	if cp.Key == tableCopyPrepared {
		for _, other := range d.Copies {
			if other.Role == campaignRoleDerive {
				served = append(slices.Clone(served), other.Shapes...)
			}
		}
		served = append(served, c.table.ladderNames()...)
	}
	for _, step := range d.SeedSteps {
		args = append(args, "--before-multiply-sql", step)
	}
	if cp.Key == tableCopyAPrime {
		args = append(args, "--before-multiply-sql", cfg.APrimeSQL)
	}
	if cp.Key != tableCopyAPrime && !cfg.RecallOnly && slices.ContainsFunc(served, func(name string) bool {
		s, err := c.shapeOf(name)
		return err == nil && s.Case == shapeShared
	}) {
		args = append(args, "--neighbour-profile", cfg.NeighbourProfile, "--neighbour-schema", c.st.NeighbourSchema)
	}
	args = append(args, "--dispatch-commit", cfg.ServerCommit, "--dispatch-image", cfg.DispatchImage)
	args = append(args, cfg.UpArgs...)
	return append(args, cfg.PrepareArgs...), nil
}

func (c *campaign) drive(ctx context.Context, jobs []*campaignJob, places int, done func() bool) error {
	for _, j := range jobs {
		if j.State == jobCreating {
			if err := c.create(ctx, j); err != nil {
				return err
			}
		}
	}
	for {
		if c.loadDue() {
			if err := c.readInstanceLoad(ctx); err != nil {
				return err
			}
		}
		if err := c.updateFirstGate(ctx); err != nil {
			return err
		}
		busy := 0
		for _, j := range c.st.Jobs {
			if j.Role == campaignRoleShape && (j.State == jobCreating || j.State == jobRunning) {
				busy++
			}
		}
		for _, j := range c.firstOrder(jobs) {
			if j.State != jobQueued || (places != 0 && busy >= places) || c.firstHolds(j.Shape) {
				continue
			}
			room, err := c.room(ctx, c.claimingNames())
			if err != nil {
				return err
			}
			made, err := c.makeRun(ctx, j, room)
			if err != nil {
				return err
			}
			if made {
				busy++
			}
		}
		if err := c.takeRunWord(ctx); err != nil {
			return err
		}
		d := c.st.Dumps[len(c.st.Dumps)-1]
		for _, cp := range d.Copies {
			if !c.movesAfterClones(cp) || c.job(cp.Job) != nil {
				continue
			}
			j, err := c.startMove(ctx, d, cp)
			if err != nil {
				return err
			}
			if j != nil {
				jobs = append(jobs, j)
			}
		}
		if err := c.yield(ctx, jobs); err != nil {
			return err
		}
		if err := c.cutForFixes(ctx); err != nil {
			return err
		}
		held := c.rulingWaits()
		waiting := len(slices.DeleteFunc(slices.Clone(jobs), func(j *campaignJob) bool {
			return j.State != jobQueued || held || c.heldForInput(j) || c.firstHolds(j.Shape)
		}))
		unread := 0
		for i := 0; i < len(jobs); i++ {
			j := jobs[i]
			var next *campaignJob
			if j.State == jobRunning {
				s, err := c.kube.Status(ctx, j.Name)
				if err != nil {
					return err
				}
				switch s.State {
				case jobAbsent:
					return fmt.Errorf("the Job %s, made by this campaign, is gone from the namespace: its run is lost; delete it from the state's jobs only once its instance is read", j.Name)
				case jobSucceeded, jobFailed:
					at := c.now()
					j.State, j.EndedAt, j.Failure = s.State, &at, s.Reason
					if s.State == jobFailed {
						c.say("the Job %s (%s) failed: %s", j.Name, j.what(), cmp.Or(s.Reason, "no reason given"))
						j.Decided = !j.Judged && j.Decided
					}
					if err := c.save(); err != nil {
						return err
					}
				default:
					if j.Role == campaignRoleShape && !j.Measured {
						unrecorded, err := c.followWarmup(ctx, j)
						if err != nil {
							return err
						}
						if !unrecorded && !c.googleLater {
							if err := c.measure(ctx, j); err != nil {
								return err
							}
						}
					}
					if err := c.asksForVerdict(ctx, j); err != nil {
						return err
					}
					if j.Role == campaignRoleShape && j.Measured && j.Swap != nil {
						if err := c.answerSwap(ctx, j, jobs); err != nil {
							return err
						}
					}
					if j.Role == campaignRoleShape && j.Measured && !j.Resumed && slices.Contains(j.Args, "--pause-after-measured") {
						if next, err = c.pause(ctx, j); err != nil {
							return err
						}
					}
					waiting++
				}
			}
			if (j.State == jobSucceeded || j.State == jobFailed) && !j.Fetched {
				if left, err := c.leavesFiles(j); err != nil {
					return err
				} else if left {
					unread++
					continue
				}
				pending := !runHoldsFile(j, copyRecordFile)
				if err := c.fetch(ctx, j); err != nil {
					return err
				}
				if !j.Fetched {
					waiting++
				}
				if j.Fetched && j.Judged {
					if err := c.readMemorySplit(ctx, j); err != nil {
						return err
					}
				}
				if j.Judged {
					if err := c.recordRun(j); err != nil {
						return err
					}
					c.st.ReportDue = c.st.ReportDue || pending || c.st.Config.DryRun && j.Fetched
					if err := c.save(); err != nil {
						return err
					}
				}
			}
			switch {
			case !j.Fetched:
			case j.Role == campaignRolePrepare || j.Role == campaignRoleDerive:
				if err := c.copyEnded(ctx, j); err != nil || c.st.Outcome != nil {
					return err
				}
			case j.Role == campaignRoleRecall:
				var err error
				if next, err = c.recallEnded(ctx, j); err != nil {
					return err
				}
			}
			if next != nil {
				jobs = append(jobs, next)
				waiting++
			}
		}
		fixed, err := c.fixRecalls(ctx)
		if err != nil {
			return err
		}
		waited, err := c.waitHostRecalls(ctx)
		if err != nil {
			return err
		}
		fixed = append(fixed, waited...)
		released, err := c.releaseInstances(ctx)
		if err != nil {
			return err
		}
		copies, err := c.releaseCopies(ctx)
		if err != nil {
			return err
		}
		released = append(released, copies...)
		jobs, waiting = append(slices.Concat(jobs, fixed), released...), waiting+len(fixed)+len(released)
		if err := c.loseHosts(c.st.Dumps[len(c.st.Dumps)-1]); err != nil {
			return err
		}
		if err := c.updateFirstGate(ctx); err != nil {
			return err
		}
		if waiting == 0 && unread > 0 {
			return c.needsGoogle("%s ended, and no Job of the campaign runs", plural(unread, "run"))
		}
		if waiting == 0 || (done != nil && done()) {
			return nil
		}
		if err := c.handOver(ctx); err != nil {
			return err
		}
		if err := c.sleep(ctx, c.firstNap()); err != nil {
			return err
		}
	}
}

func (c *campaign) pause(ctx context.Context, j *campaignJob) (*campaignJob, error) {
	paused, err := c.kube.Paused(ctx, j.Name)
	if err != nil {
		return nil, err
	}
	if !paused {
		if !j.ResumeAsked {
			return nil, nil
		}
		j.Resumed = true
		return nil, c.save()
	}
	if j.PausedAt == nil {
		at := c.now()
		j.PausedAt = &at
	}
	d := c.st.Dumps[j.Dump-1]
	cp := c.recallHostCopy(d, j.Shape)
	rc := c.recallOf(d, cp)
	if n := len(rc.Attempts); n > 0 && rc.Attempts[n-1].Host == j.Name && rc.Attempts[n-1].Failure == "" && (rc.File == "" || !c.job(rc.Attempts[n-1].Job).Fetched) {
		return nil, nil
	}
	if c.recallHostRun(j) && c.waitsForHost(d, cp) && !hosted(rc, j) && c.versionWaits() && rc.WaitHost == "" {
		rc.WaitHost = j.Name
		c.say("dump %d: the run %s keeps its instance for the copy %s's check, which waits for its version's dry run", j.Dump, j.Name, cp.Key)
	}
	if !c.st.Config.DryRun && cp.Key == tableCopyPrepared && c.recallHostRun(j) && c.waitsForHost(d, cp) && !hosted(rc, j) && c.recallHostAhead(j, rc) {
		return nil, c.save()
	}
	if c.recallHostRun(j) && c.waitsForHost(d, cp) && !hosted(rc, j) && !c.versionWaits() {
		inst, err := readCampaignInstance(j.Dir)
		if err != nil {
			return nil, fmt.Errorf("the recall check's host %s: %w", j.Name, err)
		}
		if !c.st.Config.DryRun && c.st.Config.RecallHost != "" && cp.Key == tableCopyPrepared && j.Shape != strings.Split(c.st.Config.RecallHost, ",")[0] {
			rc.Fallback = j.Name
			c.say("dump %d: the earlier -recall-host runs can no longer host; fallback %s (%s) hosts copy %s's check", j.Dump, j.Shape, j.Name, cp.Key)
		}
		c.say("dump %d: the run %s, paused after its measured step, hosts the copy %s's recall check on its instance %s", j.Dump, j.Name, cp.Key, inst.Name)
		return c.recallJob(ctx, j, cp, inst.Name, c.recallBound(), c.namedFix(cp))
	}
	if err := c.ask(&j.ResumeAsked); err != nil {
		return nil, err
	}
	if err := c.kube.Resume(ctx, j.Name); err != nil {
		return nil, err
	}
	j.Resumed = true
	return nil, c.save()
}

func (c *campaign) ask(asked *bool) error {
	if *asked {
		return nil
	}
	*asked = true
	return c.save()
}

func hosted(rc *campaignCopyRecall, j *campaignJob) bool {
	return slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Host == j.Name })
}

func (c *campaign) recallJob(ctx context.Context, host *campaignJob, cp *campaignCopy, instance string, deadline time.Duration, fix string) (*campaignJob, error) {
	d := c.st.Dumps[host.Dump-1]
	v := c.version()
	a := &campaignRecallAttempt{Host: host.Name, Instance: instance, Job: c.followName(host.Name, fmt.Sprintf("rc%d", len(cp.Recall.Attempts)+1)),
		Deadline: campaignDuration(deadline), Fix: fix, Version: v.Hash}
	args, err := c.recallArgs(ctx, d, cp, host, instance, deadline, v)
	if err != nil {
		return nil, err
	}
	a.Claim = argAfterFlag(args, "--check-claim")
	cp.Recall.Attempts = append(cp.Recall.Attempts, a)
	if fix != "" && fix == cp.Recall.FixWaits {
		cp.Recall.FixWaits = ""
	}
	cp.Recall.WaitHost = ""
	j, err := c.record(&campaignJob{Name: a.Job, Role: campaignRoleRecall, Dump: host.Dump, Copy: cp.Key, Host: host.Name, Dir: c.path("runs", a.Job), Args: args})
	if err != nil {
		return nil, err
	}
	return j, c.create(ctx, j)
}

var (
	campaignDepthKinds  = []string{"issue", "ask", "message", "document", "comment"}
	campaignDepthFields = []string{"l", "d", "one", "x"}
)

func campaignDepthNames() []string {
	var names []string
	for _, k := range campaignDepthKinds {
		for _, f := range campaignDepthFields {
			names = append(names, k+"_"+f)
		}
	}
	return names
}

var campaignCheckInputs = []string{"document_t", "document_cap", "document_r", "comment_t", "comment_cap", "comment_r"}

func campaignCheckNames() []string {
	return append(campaignDepthNames(), campaignCheckInputs...)
}

var campaignCheckVars = []string{"neighbour_prefix", "instance_prefix", "frozen_at"}

var campaignInputName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func campaignCheckInputName(name string) error {
	switch {
	case slices.Contains(campaignCheckVars, name) || slices.Contains(campaignCheckNames(), name):
		return fmt.Errorf("the campaign passes %s already", name)
	case !campaignInputName.MatchString(name):
		return fmt.Errorf("%q is not a lower-case name of letters, digits and _", name)
	}
	return nil
}

func inputFault(rec map[string]json.RawMessage, args []string) string {
	var exit *int
	var refused string
	_ = json.Unmarshal(rec["exit_status"], &exit)
	_ = json.Unmarshal(rec["refused_input"], &refused)
	if exit == nil || *exit != 3 || !slices.Contains(checkInputNames(args), refused) {
		return ""
	}
	return "it refused the input " + refused
}

const campaignRecallEnv = "CB_RECALL_"

func (c *campaign) recallArgs(ctx context.Context, d *campaignDump, cp *campaignCopy, host *campaignJob, instance string, deadline time.Duration, v *campaignRecallVersion) ([]string, error) {
	cfg := c.st.Config
	if cp.FrozenAt == nil {
		return nil, fmt.Errorf("dump %d's copy %s has no frozen_at in its record, the time its recall check holds the copy's rows and queries to, so its check does not start", d.Index, cp.Key)
	}
	file := filepath.Join(host.Dir, shapeInstanceFile)
	args := []string{campaignRoleRecall, "--namespace", cfg.Namespace, "--instance", instance, "--instance-file", file,
		"--deadline", clusterSeconds(campaignDuration(deadline))}
	if cfg.DryRun {
		args = append(args, "--dry-run")
	} else {
		args = append(args, "--ready-max", clusterSeconds(cfg.ReadyMax))
	}
	inst, err := readCampaignInstance(host.Dir)
	if err != nil {
		return nil, fmt.Errorf("the recall check's host %s: %w", host.Name, err)
	}
	if inst.Address == "" {
		return nil, fmt.Errorf("the recall check's host %s's %s gives no address, the check's CB_RECALL_COPY_HOST", host.Name, file)
	}
	vars := map[string]string{"neighbour_prefix": cfg.NeighbourPrefix, "instance_prefix": cfg.InstancePrefix, "frozen_at": cp.FrozenAt.UTC().Format(time.RFC3339Nano)}
	values := c.checkValues(d)
	for _, name := range append(campaignCheckNames(), slices.Sorted(maps.Keys(v.Constants))...) {
		if n, ok := values[name]; ok {
			vars[name] = strconv.FormatInt(n, 10)
		}
	}
	maps.Copy(vars, v.Values)
	return c.preparedRecallArgs(ctx, args, d, cp, host, v, vars, inst.Address)
}

func checkInputNames(args []string) []string {
	names := []string{argAfterFlag(args, "--check-dsn-env")}
	for k := range len(args) - 1 {
		if args[k] == "--check-env" {
			name, _, _ := strings.Cut(args[k+1], "=")
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (c *campaign) checkValues(d *campaignDump) map[string]int64 {
	values := map[string]int64{}
	maps.Copy(values, c.st.Config.StandIns)
	maps.Copy(values, d.Depths)
	return values
}

const (
	campaignRecallMargin   = 30 * time.Minute
	campaignRecallStart    = 15 * time.Minute
	campaignRecallKill     = 60 * time.Second
	campaignRecallSessions = 5 * time.Minute
)

func (c *campaign) recallBound() time.Duration {
	return time.Duration(c.version().Time) + campaignRecallMargin + c.recallStop()
}

func (c *campaign) readyMax() time.Duration {
	if c.st.Config.DryRun {
		return 0
	}
	return time.Duration(c.st.Config.ReadyMax)
}

func (c *campaign) recallStop() time.Duration {
	return campaignRecallKill + campaignRecallSessions
}

func (c *campaign) recallCollection() time.Duration {
	return recallCollectBound + recallCollectCleanup
}

func (c *campaign) recallReserve(t campaignDuration) time.Duration {
	return 2*(time.Duration(t)+campaignRecallMargin+c.readyMax()+c.recallStop()+c.recallCollection()) + campaignRecallStart
}

func (c *campaign) refuseUnfitTime(flag string, t campaignDuration) error {
	need := c.recallReserve(t)
	for _, s := range c.table.Shapes {
		if !c.recallHostShape(s.Name) {
			continue
		}
		if life := c.checkLife(s, campaignPlannedRun{Shape: s.Name, Kind: s.longestRun(), Headroom: true}); life < need {
			return fmt.Errorf("the recall check's given time %s %s does not fit: an attempt and its rerun, each the given time, %s, the %s wait for the copy to be ready, the %s to stop the check and confirm its sessions ended and the %s private collection, and %s to start them, take %s, more than the %s %s's first run's instance leaves its check (its %s life less %s, its clone, lists, warm-up, window and later steps)",
				flag, time.Duration(t), campaignRecallMargin, c.readyMax(), c.recallStop(), c.recallCollection(), campaignRecallStart, need, life, s.Name, c.st.Config.runLife(s), campaignLifeMargin)
		}
	}
	return nil
}

func (c *campaign) version() *campaignRecallVersion {
	if len(c.st.RecallVersions) == 0 {
		return nil
	}
	return c.st.RecallVersions[len(c.st.RecallVersions)-1]
}

func (c *campaign) versionWaits() bool {
	v := c.version()
	return v != nil && len(v.Unproven) > 0
}

func (c *campaign) versionOf(hash string) *campaignRecallVersion {
	for _, v := range slices.Backward(c.st.RecallVersions) {
		if v.Hash == hash {
			return v
		}
	}
	return nil
}

func (c *campaign) awaitingVersion(cp *campaignCopy) *campaignRecallVersion {
	for _, v := range c.st.RecallVersions {
		if _, named, _, err := c.recallFixOf(v.Fix); len(v.Unproven) > 0 && v.Failed == "" && err == nil && named == cp {
			return v
		}
	}
	return nil
}

func recallVersionHash(files map[string]string) string {
	sum := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_, _ = fmt.Fprintf(sum, "%s %s\n", name, files[name])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func recallFileHashes(command string, inputs []string) (map[string]string, error) {
	files := map[string]string{}
	for _, f := range append([]string{command}, inputs...) {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		if _, twice := files[filepath.Base(f)]; twice {
			return nil, fmt.Errorf("the recall check's files name %s twice, where each is kept under its own name beside the others", filepath.Base(f))
		}
		sum := sha256.Sum256(b)
		files[filepath.Base(f)] = hex.EncodeToString(sum[:])
	}
	return files, nil
}

func (c *campaign) keepRecallVersion(command string, inputs []string, commit string) (*campaignRecallVersion, error) {
	_, files, err := preparedRecallFiles(command, inputs)
	if err != nil {
		return nil, err
	}
	v := &campaignRecallVersion{Hash: recallVersionHash(files), Files: files, Commit: commit}
	dir := c.path("inputs", "recall", v.Hash)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for i, f := range append([]string{command}, inputs...) {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		kept := filepath.Join(dir, filepath.Base(f))
		if err := os.WriteFile(kept, b, 0o644); err != nil {
			return nil, err
		}
		if i == 0 {
			v.Command = kept
		} else {
			v.Inputs = append(v.Inputs, kept)
		}
	}
	content, actual, err := preparedRecallFiles(v.Command, v.Inputs)
	if err != nil {
		return nil, err
	}
	if !maps.Equal(actual, v.Files) {
		return nil, errors.New("the kept prepared recall source differs from its intended file identities")
	}
	v.ContentVersion = content
	return v, nil
}

func recallVersionInputs(v *campaignRecallVersion) []string {
	names := []string{"CB_RECALL_COPY_DSN", "CB_RECALL_COPY_HOST", "CB_RECALL_PROD_ADDRESS", "CB_RECALL_HEAD_SHA", "CB_RECALL_MAIN_SHA", "CB_RECALL_COPY_MULTIPLE", "CB_RECALL_OUT", "CB_RECALL_FILES", "CB_RECALL_BINARY_SHA256"}
	vars := slices.Concat(campaignCheckVars, campaignCheckNames(), slices.Collect(maps.Keys(v.Values)), slices.Collect(maps.Keys(v.Constants)))
	for _, name := range vars {
		names = append(names, campaignRecallEnv+strings.ToUpper(name))
	}
	slices.Sort(names)
	return names
}

func checkProof(proof campaignCheckProof, v *campaignRecallVersion) error {
	var missing []string
	for _, name := range recallVersionInputs(v) {
		if !slices.Contains(proof.Inputs, name) {
			missing = append(missing, name)
		}
	}
	switch {
	case proof.SetupStop != "":
		return fmt.Errorf("the dry run's check stopped at setup, not ready (%s): no dry run ran this check version; run one on a copy where that is ready", proof.SetupStop)
	case proof.IncompleteAtLimit != "":
		return fmt.Errorf("the dry run's check was cancelled at its limit, incomplete (%s): no dry run completed this check version within its time", proof.IncompleteAtLimit)
	case proof.Failure != "":
		return fmt.Errorf("the dry run's check did not pass: %s", proof.Failure)
	case proof.ContentVersion != v.ContentVersion:
		return errors.New("the dry run does not bind the prepared recall source's ordered content version")
	case !maps.Equal(proof.Version, v.Files):
		return fmt.Errorf("no dry run ran this check version (%v): the dry run ran %v; run a dry run with it first", v.Files, proof.Version)
	case len(missing) > 0:
		return fmt.Errorf("the dry run passed its check no %s, which this campaign passes; run a dry run with every input first", strings.Join(missing, ", "))
	}
	return nil
}

type campaignVersionFlags struct {
	command       string
	inputs        []string
	commit        string
	time          campaignDuration
	takes, values map[string]string
	dryRun        string
}

func (c *campaign) nextVersion(f campaignVersionFlags) (*campaignRecallVersion, error) {
	cur := c.version()
	next := &campaignRecallVersion{Hash: cur.Hash, Files: cur.Files, Commit: cur.Commit, Command: cur.Command, Inputs: cur.Inputs,
		ContentVersion: cur.ContentVersion, Time: cmp.Or(f.time, cur.Time), Values: maps.Clone(cur.Values), Constants: maps.Clone(cur.Constants)}
	switch {
	case f.command != "":
		if len(f.inputs) == 0 || !campaignFullCommit(f.commit) {
			return nil, fmt.Errorf("-recall-version-command needs its -recall-version-input files and -recall-version-commit, the full commit they came from (given %q)", f.commit)
		}
		kept, err := c.keepRecallVersion(f.command, f.inputs, f.commit)
		if err != nil {
			return nil, err
		}
		next.Hash, next.Files, next.Commit, next.Command, next.Inputs = kept.Hash, kept.Files, kept.Commit, kept.Command, kept.Inputs
		next.ContentVersion = kept.ContentVersion
	case len(f.inputs) > 0 || f.commit != "":
		return nil, errors.New("-recall-version-input and -recall-version-commit go with -recall-version-command")
	}
	if err := c.refuseUnfitTime("-recall-version-time", next.Time); err != nil {
		return nil, err
	}
	added := slices.Clone(cur.Unproven)
	for _, in := range []struct{ given, into, other map[string]string }{{f.values, next.Values, next.Constants}, {f.takes, next.Constants, next.Values}} {
		for name := range in.given {
			if _, taken := in.into[name]; !taken && in.other[name] == "" {
				added = append(added, name)
			}
		}
	}
	if next.Values == nil && len(f.values) > 0 {
		next.Values = map[string]string{}
	}
	maps.Copy(next.Values, f.values)
	if next.Constants == nil && len(f.takes) > 0 {
		next.Constants = map[string]string{}
	}
	maps.Copy(next.Constants, f.takes)
	if next.Hash == cur.Hash && next.Time == cur.Time && maps.Equal(next.Values, cur.Values) && maps.Equal(next.Constants, cur.Constants) {
		return nil, nil
	}
	slices.Sort(added)
	next.Unproven = slices.Compact(added)
	if f.dryRun != "" {
		proof, err := readRecallOnlyProof(f.dryRun)
		if err == nil && proof.Failure != "" {
			err = fmt.Errorf("the recall part's dry run of the version did not pass, which goes to the check's owner as an invalid check does: %s", proof.Failure)
		}
		if err == nil && proof.SetupStop != "" {
			c.say("the recall part's dry run of the version stopped at setup, not ready (%s): neither a pass nor a failure; post its E line (%s) for the check's owner; the version waits for a dry run on a copy where that is ready",
				proof.SetupStop, proof.Record)
			return next, nil
		}
		if err == nil {
			err = c.proveVersion(next, proof)
		}
		if err != nil {
			return nil, fmt.Errorf("-recall-version-dry-run: %w", err)
		}
	}
	return next, nil
}

func readRecallOnlyProof(file string) (campaignCheckProof, error) {
	proof, _, err := readStepFile[campaignCheckProof](file, "dry-run check", "a dry run's dry-run-check.json", false)
	if err == nil && !proof.RecallOnly {
		err = fmt.Errorf("%s is not the record of the dry run's recall part alone (-dry-run -recall-only)", file)
	}
	return proof, err
}

func (c *campaign) proveVersion(v *campaignRecallVersion, proof campaignCheckProof) error {
	if err := checkProof(proof, v); err != nil {
		return err
	}
	dir := c.path("inputs", "recall", v.Hash)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(dir, campaignDryRunCheckFile), proof); err != nil {
		return err
	}
	v.Unproven, v.DryRun = nil, filepath.Join(dir, campaignDryRunCheckFile)
	return nil
}

func (c *campaign) proveWaiting(file string) error {
	proof, err := readRecallOnlyProof(file)
	if err != nil {
		return fmt.Errorf("-recall-version-dry-run: %w", err)
	}
	var v *campaignRecallVersion
	for _, w := range slices.Backward(c.st.RecallVersions) {
		if len(w.Unproven) > 0 && w.Failed == "" && maps.Equal(w.Files, proof.Version) {
			v = w
			break
		}
	}
	if v == nil {
		return fmt.Errorf("-recall-version-dry-run: no check version waits for a dry run of the files it ran, %v", proof.Version)
	}
	d, cp, _, fixErr := c.recallFixOf(v.Fix)
	if proof.SetupStop != "" {
		c.say("the recall part's dry run of the check version %s stopped at setup, not ready (%s): neither a pass nor a failure; post its E line (%s) for the check's owner; the version waits for a dry run on a copy where that is ready",
			v.Hash, proof.SetupStop, proof.Record)
		return nil
	}
	if proof.Failure == "" {
		if err := c.proveVersion(v, proof); err != nil {
			return fmt.Errorf("-recall-version-dry-run: %w", err)
		}
		if fixErr == nil && cp.Recall.Awaiting != "" {
			cp.Recall.File, cp.Recall.Awaiting = cp.Recall.Awaiting, ""
		}
		c.say("the check version %s ran in the recall part's dry run with every input it passes: it runs from now on, the fix %s by a named fix's route", v.Hash, cmp.Or(v.Fix, "none"))
		return nil
	}
	if proof.InputFault != "" {
		c.say("the recall part's dry run of the check version %s refused an input the campaign passed (%s), a fault of the campaign's inputs: post it for the architect, not the check's owner; the version waits for a dry run with the input corrected", v.Hash, proof.InputFault)
		return nil
	}
	v.Failed = proof.Failure
	c.say("the recall part's dry run of the check version %s did not pass (%s): post it for the check's owner, as an invalid check; the version never runs, and the check waits for another fix", v.Hash, proof.Failure)
	if fixErr != nil || cp.Recall.Awaiting == "" {
		return nil
	}
	rc := cp.Recall
	rec, _, err := readStepFile[map[string]json.RawMessage](rc.File, "recall check", "a recall record", false)
	if err != nil {
		return err
	}
	delete(rec, "fault")
	for field, value := range map[string]any{"outcome": shapeRecallInvalid, "dry_run_failure": proof.Failure, "ended_at": c.now()} {
		if rec[field], err = json.Marshal(value); err != nil {
			return err
		}
	}
	out := filepath.Join(filepath.Dir(rc.File), "recall-dry-run-failed.json")
	if err := writeIndentedJSON(out, rec); err != nil {
		return err
	}
	rc.File, rc.Awaiting, rc.Passed, rc.Held = out, "", nil, shapeRecallInvalid
	c.redecide(d, cp)
	return nil
}

func (c *campaign) awaitDryRun(d *campaignDump, cp *campaignCopy) error {
	rc := cp.Recall
	if rc.File != "" && rc.Awaiting == "" {
		rec, _, err := readStepFile[map[string]json.RawMessage](rc.File, "recall check", "a recall record", false)
		if err != nil {
			return err
		}
		if rec["fault"], err = json.Marshal(shapeRecallFaultAwaitingDryRun); err != nil {
			return err
		}
		out := filepath.Join(filepath.Dir(rc.File), "recall-awaiting-dry-run.json")
		if err := writeIndentedJSON(out, rec); err != nil {
			return err
		}
		rc.Awaiting, rc.File, rc.WaitedNoHold = rc.File, out, true
	}
	c.redecide(d, cp)
	return nil
}

func (c *campaign) laterSteps(shape tableShape, r campaignPlannedRun) time.Duration {
	cfg := c.st.Config
	var d time.Duration
	if shape.takesLaterSteps(r.Kind) && r.Steps == nil && r.Headroom {
		d += cfg.headroomTime()
	}
	if c.splitsMemory(r) {
		d += campaignReplayLists + c.memorySplitTime()
	}
	return d + cfg.restartTime(len(c.prewarmPlan(shape, r).items))
}

func (cfg campaignConfig) headroomTime() time.Duration {
	return time.Duration(len(cfg.Headroom)) * (campaignReplayLists + time.Duration(cfg.Warmup+cfg.HeadroomDuration))
}

func (cfg campaignConfig) restartTime(steps int) time.Duration {
	if steps == 0 {
		return 0
	}
	step := time.Duration(cfg.Warmup + cfg.PrewarmDuration)
	return time.Duration(steps)*campaignReplayLists + max(time.Hour, step) + time.Duration(steps-1)*step
}

// refuseShortLife refuses a run's life that ends before a shape's longest run has taken its planned steps.
func (c *campaign) refuseShortLife() error {
	for _, s := range c.table.Shapes {
		life := c.st.Config.runLife(s)
		if left := c.checkLife(s, campaignPlannedRun{Shape: s.Name, Kind: s.longestRun(), Headroom: true}); left <= 0 {
			return fmt.Errorf("the run life %s (-run-life, or the table's run_life) is too short for %s's %s run: its clone, lists, warm-up, window and later steps take %s as planned, and %s stays free at an instance's end",
				life, s.Name, s.longestRun(), life-campaignLifeMargin-left, campaignLifeMargin)
		}
	}
	return nil
}

func (c *campaign) checkLife(shape tableShape, r campaignPlannedRun) time.Duration {
	cfg := c.st.Config
	life := cfg.runLife(shape) - campaignLifeMargin - campaignReplayLists - time.Duration(cfg.Clone+cfg.Warmup+cfg.Window) - c.laterSteps(shape, r)
	life -= max(0, campaignMaxWarmup-time.Duration(cfg.Warmup))
	return life - c.searchReadWait(r)
}

func (c *campaign) rerunBound(host *campaignJob, cut bool) (time.Duration, error) {
	shape, err := c.shapeOf(host.Shape)
	if err != nil {
		return 0, err
	}
	deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(host.Args, "--delete-after"))
	if err != nil {
		return 0, fmt.Errorf("the host %s's --delete-after: %w", host.Name, err)
	}
	most, err := time.ParseDuration(argAfterFlag(host.Args, "--pause-max"))
	if err != nil || host.PausedAt == nil {
		return 0, fmt.Errorf("the host %s's pause (--pause-max %q, seen at %v): %v", host.Name, argAfterFlag(host.Args, "--pause-max"), host.PausedAt, err)
	}
	bound := c.recallBound()
	if cut {
		bound = deleteAfter.Add(-campaignLifeMargin).Sub(c.now()) - c.laterSteps(shape, *host.Planned) - c.readyMax()
	}
	return min(bound, host.PausedAt.Add(most-campaignRecallStart-c.readyMax()).Sub(c.now())), nil
}

func (c *campaign) pendingRecall(j *campaignJob) *campaignCopy {
	if j.Role != campaignRoleRecall {
		return nil
	}
	d := c.st.Dumps[j.Dump-1]
	cp := d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Key == j.Copy })]
	rc := cp.Recall
	a := rc.Attempts[len(rc.Attempts)-1]
	if a.Job != j.Name || a.Failure != "" || rc.HostLost != "" || (rc.File != "" && (a.Fix == "" || filepath.Dir(rc.File) == j.Dir)) {
		return nil
	}
	return cp
}

func (c *campaign) recallEnded(ctx context.Context, j *campaignJob) (*campaignJob, error) {
	cp := c.pendingRecall(j)
	if cp == nil {
		return nil, nil
	}
	d := c.st.Dumps[j.Dump-1]
	rc := cp.Recall
	a := rc.Attempts[len(rc.Attempts)-1]
	jobRecord := filepath.Join(j.Dir, "recall-record.json")
	if argAfterFlag(j.Args, "--check-claim") != "" {
		if _, err := os.Stat(filepath.Join(j.Dir, campaignRecallFile)); errors.Is(err, os.ErrNotExist) {
			if err := c.fetch(ctx, j); err != nil {
				return nil, err
			}
		}
		if err := c.collectRecallAttempt(ctx, j); err != nil {
			j.Fetched = false
			return nil, errors.Join(err, c.save())
		}
	}
	rec, found, err := readStepFile[map[string]json.RawMessage](filepath.Join(j.Dir, campaignRecallFile), "recall check", "a recall record", true)
	if err != nil {
		found = false
	}
	var outcome, notReady string
	if found {
		_ = json.Unmarshal(rec["outcome"], &outcome)
		_ = json.Unmarshal(rec["not_ready"], &notReady)
		if claim := argAfterFlag(j.Args, "--check-claim"); claim != "" {
			receipt, receiptErr := recallEvidenceFromJob(j.Dir)
			if receiptErr != nil {
				return nil, receiptErr
			}
			if err := recallPublicReceipt(rec, receipt); err != nil {
				return nil, err
			}
			var verdict string
			_ = json.Unmarshal(rec["verdict"], &verdict)
			var pending bool
			_ = json.Unmarshal(rec["collection_pending"], &pending)
			if outcome == shapeRecallPass && (!receipt.qualifies() || string(rec["exit_status"]) != "0" || verdict != shapeRecallPass || pending) {
				outcome = shapeRecallNoResult
				rec["outcome"], _ = json.Marshal(outcome)
				rec["reason"], _ = json.Marshal("prepared recall requires exit 0, V|pass, matching source/executable identities and complete privately collected evidence")
			}
		}
	}
	var reason string
	_ = json.Unmarshal(rec["reason"], &reason)
	held := (shapeRecall{Outcome: outcome}).held()
	ended := held || slices.Contains([]string{shapeRecallPass, shapeRecallMiss, shapeRecallIncompleteAtLimit}, outcome)
	setup := c.st.Config.DryRun && outcome == shapeRecallSetupStop
	stopped := outcome == shapeRecallIncompleteAtLimit || (outcome == shapeRecallMiss && rec["limit"] != nil)
	incomplete := c.st.Config.DryRun && stopped
	record := ""
	v := c.versionOf(a.Version)
	if found {
		sources := map[string]string{}
		for name := range rc.Depths {
			_, head := d.Depths[name]
			sources[name] = map[bool]string{true: "head", false: "stand-in"}[head]
		}
		fields := map[string]any{"server_commit": rc.ServerCommit, "depths": rc.Depths, "depths_source": sources,
			"check_version": v.Hash, "check_commit": v.Commit, "content_version": v.ContentVersion, "source_files": v.Files}
		if a.Fix != "" {
			fields["fix"] = a.Fix
		}
		switch {
		case incomplete:
			fields["outcome"] = shapeRecallIncompleteAtLimit
		case !ended && !setup:
			fields["outcome"] = shapeRecallNoResult
		}
		for field, v := range fields {
			if rec[field], err = json.Marshal(v); err != nil {
				return nil, err
			}
		}
		record = jobRecord
		if err := writeIndentedJSON(record, rec); err != nil {
			return nil, err
		}
	}
	if argAfterFlag(j.Args, "--check-claim") != "" {
		if receipt, err := recallEvidenceFromJob(j.Dir); err == nil && receipt.Sessions != nil && !receipt.Sessions.Confirmed {
			c.say("dump %d: the copy %s's recall check on %s left its database sessions unconfirmed (%s): its host %s stays paused, the copy takes no other check or run, and its claim %s stays retained; post its record (post in %s) for the architect",
				j.Dump, cp.Key, a.Instance, receipt.Sessions.Reason, a.Host, a.Claim, record)
			return nil, fmt.Errorf("the recall check of the copy %s on %s (Job %s) left its database sessions unconfirmed (%s): its host and copy stay held", cp.Key, a.Instance, j.Name, receipt.Sessions.Reason)
		}
	}
	if c.st.Config.DryRun {
		why := ""
		if !setup && !incomplete {
			why = dryRunCheckFault(rec, found)
		}
		proof := campaignCheckProof{Version: v.Files, Inputs: checkInputNames(j.Args), RecallTime: v.Time, Record: record, RecallOnly: c.st.Config.RecallOnly,
			Failure: why, InputFault: inputFault(rec, j.Args)}
		proof.ContentVersion = v.ContentVersion
		if setup {
			proof.SetupStop = cmp.Or(notReady, "a setup stop with no not_ready")
		}
		if incomplete {
			proof.IncompleteAtLimit = cmp.Or(reason, "incomplete at its limit with no reason")
		}
		if why == "" || c.st.Config.RecallOnly {
			if err := writeIndentedJSON(c.path(campaignDryRunCheckFile), proof); err != nil {
				return nil, err
			}
		}
		if setup {
			c.say("dump %d: the dry run's recall check of the copy %s stopped at setup, not ready (%s): neither a pass nor a failure; post its E line (post in %s) for the check's owner; the version waits for a dry run on a copy where that is ready",
				j.Dump, cp.Key, proof.SetupStop, record)
			return nil, c.dryRunCheckFailed(cp, a, record, fmt.Errorf("the dry run's recall check of the copy %s on %s (Job %s) stopped at setup, not ready (%s): it proves no version", cp.Key, a.Instance, j.Name, proof.SetupStop))
		}
		if incomplete {
			c.say("dump %d: the dry run's recall check of the copy %s was cancelled at its limit, incomplete (%s): neither a pass nor a failure, and it runs no rerun; post its LIMIT line and record (post in %s) for the check's owner as a finding",
				j.Dump, cp.Key, proof.IncompleteAtLimit, record)
			return nil, c.dryRunCheckFailed(cp, a, record, fmt.Errorf("the dry run's recall check of the copy %s on %s (Job %s) was incomplete at its limit (%s): it proves no version", cp.Key, a.Instance, j.Name, proof.IncompleteAtLimit))
		}
		if why != "" {
			if proof.InputFault != "" {
				c.say("dump %d: the dry run's recall check of the copy %s refused an input the campaign passed (%s): post it for the architect, not the check's owner; its record is %s",
					j.Dump, cp.Key, proof.InputFault, record)
			}
			return nil, c.dryRunCheckFailed(cp, a, record, fmt.Errorf("the dry run's recall check of the copy %s on %s (Job %s) %s", cp.Key, a.Instance, j.Name, why))
		}
		c.say("dump %d: the dry run's recall check of the copy %s ended %s with the inputs %s (the source of each value in %s); %s records the check's version for the campaigns that start with it",
			j.Dump, cp.Key, outcome, strings.Join(proof.Inputs, ", "), record, c.path(campaignDryRunCheckFile))
	}
	if a.Fix != "" && ended {
		c.redecide(d, cp)
	}
	switch {
	case outcome == shapeRecallPass || outcome == shapeRecallMiss:
		passed := outcome == shapeRecallPass
		rc.File, rc.Passed, rc.Held = record, &passed, ""
		c.say("dump %d: the copy %s's recall check on %s %s on server commit %s%s", j.Dump, cp.Key, a.Instance,
			map[bool]string{true: "passed", false: "MISSED"}[passed], rc.ServerCommit, map[bool]string{true: ": " + reason}[stopped])
		return nil, c.save()
	case outcome == shapeRecallIncompleteAtLimit:
		rc.File, rc.Passed, rc.Held, rc.AtLimit = record, nil, "", true
		c.say("dump %d: the copy %s's recall check on %s was stopped at its limit on server commit %s with no form that it had read to the end below its floor: no pass and no miss, so the copy's runs count unless a check at that commit missed, the recall at ten times is not shown, and the check runs no more (%s)",
			j.Dump, cp.Key, a.Instance, rc.ServerCommit, reason)
		return nil, c.save()
	case outcome == shapeRecallInvalid:
		rc.File, rc.Passed, rc.Held = record, nil, outcome
		c.say("dump %d: the copy %s's recall check on %s was invalid, which holds the copy's runs: post its output (post in %s) for the check's owner; it runs again on %s, while that instance lives, once -resume -recall-fix %s@%s=REFERENCE names the owner's fix",
			j.Dump, cp.Key, a.Instance, record, a.Instance, cp.Instance, stampUTC(d.Snapshot))
		return nil, c.save()
	case held:
		rc.File, rc.Passed, rc.Held = record, nil, outcome
		c.say("dump %d: the copy %s's recall check on %s ended %s, which holds the copy's runs for the architect, with no rerun until -resume brings the decision, -recall-decision %s@%s=pass:REFERENCE or miss:REFERENCE, or a fix, -recall-fix",
			j.Dump, cp.Key, a.Instance, outcome, cp.Instance, stampUTC(d.Snapshot))
		return nil, c.save()
	}
	a.Record = record
	a.Failure = fmt.Sprintf("its recall Job %s ended %s with no result (%s)", j.Name, j.State,
		map[bool]string{true: "recall.json's outcome " + cmp.Or(outcome, "missing"), false: "no recall.json"}[found])
	if fault := inputFault(rec, j.Args); fault != "" {
		a.Failure += "; a fault of the campaign's inputs: " + fault
		if rec["fault"], err = json.Marshal(campaignRecallInputFault); err != nil {
			return nil, err
		}
		if err := writeIndentedJSON(record, rec); err != nil {
			return nil, err
		}
		rc.File, rc.Passed, rc.Held, rc.WaitedNoHold = record, nil, campaignRecallInputFault, true
		c.say("dump %d: the copy %s's recall check exited 3 naming an input the campaign passed, a fault of the campaign's inputs, not the copy: post it for the architect, not the check's owner; the copy waits, and its check runs again once -resume brings the corrected input with -recall-fix %s@%s=REFERENCE: %s",
			j.Dump, cp.Key, cp.Instance, stampUTC(d.Snapshot), fault)
		return nil, c.save()
	}
	if notReady != "" && !c.st.Config.DryRun {
		c.say("dump %d: the copy %s was not ready for its recall check on the host %s (not_ready %s), an order fault on the host: post its STOPPED line (post in %s) for the architect; the check takes the no-result route",
			j.Dump, cp.Key, a.Host, notReady, record)
	}
	if found {
		c.say("dump %d: the copy %s's recall check had no result (%s): post its E and ERROR lines (post in %s) for the check's owner", j.Dump, cp.Key, a.Failure, record)
		var post []string
		_ = json.Unmarshal(rec["post"], &post)
		for _, line := range post {
			if strings.HasPrefix(line, "E|") || strings.Contains(line, "ERROR:") || strings.Contains(line, "FATAL:") || strings.HasPrefix(line, "psql: error:") {
				c.say("%s", line)
			}
		}
	}
	if a.Fix != "" && rc.Held != "" {
		c.say("dump %d: the copy %s's recall check, run again for the fix %s, has no result, so the copy's check keeps its earlier end: %s", j.Dump, cp.Key, a.Fix, a.Failure)
		return nil, c.save()
	}
	host := c.job(a.Host)
	tries := 0
	for _, o := range rc.Attempts {
		if o.Host == a.Host {
			tries++
		}
	}
	if host.State == jobRunning && !host.Resumed && tries < 2 && !c.versionWaits() {
		paused, err := c.kube.Paused(ctx, host.Name)
		if err != nil {
			return nil, err
		}
		cut := found && string(rec["exit_status"]) == "null"
		bound, err := c.rerunBound(host, cut)
		if err != nil {
			return nil, err
		}
		if paused && bound > 0 {
			c.say("dump %d: the copy %s's recall check runs once more on its host %s's instance %s, bounded at %s: %s", j.Dump, cp.Key, a.Host, a.Instance, bound, a.Failure)
			return c.recallJob(ctx, host, cp, a.Instance, bound, c.namedFix(cp))
		}
	}
	c.say("dump %d: the copy %s's recall check waits for the next host: %s", j.Dump, cp.Key, a.Failure)
	return nil, c.save()
}

func dryRunCheckFault(rec map[string]json.RawMessage, found bool) string {
	if !found {
		return "left no recall.json"
	}
	var r struct {
		Outcome  string `json:"outcome"`
		Reason   string `json:"reason"`
		Readings []struct {
			Kind                 string  `json:"kind"`
			Case                 string  `json:"case"`
			Form                 string  `json:"form"`
			WalkedWithoutGraph   float64 `json:"walked_without_graph"`
			GraphsNotAsSpecified float64 `json:"graphs_not_as_specified"`
		} `json:"readings"`
	}
	b, err := json.Marshal(rec)
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return fmt.Sprintf("holds a record that does not parse: %v", err)
	}
	if r.Outcome == shapeRecallNoResult || !slices.Contains(shapeRecallOutcomes, r.Outcome) {
		return fmt.Sprintf("has no result: %s", cmp.Or(r.Reason, "outcome "+cmp.Or(r.Outcome, "missing")))
	}
	readings := r.Readings
	var bad []string
	for _, r := range readings {
		if r.WalkedWithoutGraph > 0 || r.GraphsNotAsSpecified > 0 {
			bad = append(bad, fmt.Sprintf("%s %s %s (walked_without_graph %g, graphs_not_as_specified %g)", r.Kind, r.Case, r.Form, r.WalkedWithoutGraph, r.GraphsNotAsSpecified))
		}
	}
	if len(bad) > 0 {
		return "walked a slice without its graph, or read a graph built otherwise than specified: " + strings.Join(bad, "; ")
	}
	return ""
}

func (c *campaign) loseHosts(d *campaignDump) error {
	for _, cp := range d.Copies {
		if cp.Recall == nil || !c.waitsForHost(d, cp) || cp.Recall.WaitHost != "" {
			continue
		}
		waiting, left, runs := false, false, false
		for _, j := range c.st.Jobs {
			if j.Role != campaignRoleShape || j.Dump != d.Index || j.Kind == shapeKindControl ||
				c.recallHostCopy(d, j.Shape) != cp {
				continue
			}
			runs = true
			if c.recallHostRun(j) && (j.State == jobQueued || j.State == jobCreating || (j.State == jobRunning && !j.Resumed && slices.Contains(j.Args, "--pause-after-measured") && !hosted(cp.Recall, j))) {
				left = true
			}
			if j.Measured && !j.Judged {
				waiting = true
			}
		}
		if !runs || left || !(waiting || c.st.Config.DryRun) {
			continue
		}
		if c.st.Config.DryRun {
			fault := fmt.Errorf("the dry run's recall check of dump %d's copy %s did not run: no run of the copy at the head's build is left to host it", d.Index, cp.Key)
			if host := c.st.Config.RecallHost; host != "" && cp.Key == tableCopyPrepared {
				fault = fmt.Errorf("the dry run's recall check of dump %d's copy %s is still owed: -recall-host %s's first run ended without its pause; no other run hosts it", d.Index, cp.Key, host)
			}
			if err := c.dryRunCheckFailed(cp, nil, "", fault); err != nil {
				return err
			}
			continue
		}
		rc := cp.Recall
		if last := lastHosted(rc); last != nil {
			if host := c.job(last.Host); slices.Contains(host.Args, "--keep-instance") && c.job(c.deleteName(host)) == nil && c.holdsBound(host) {
				if rc.Held != shapeRecallNoResult {
					rc.Held = shapeRecallNoResult
					c.say("dump %d: no run of the copy %s at the head's build is left to host its check, which had no result: it waits for the check owner's fix, -recall-fix %s@%s=REFERENCE, on its host %s's kept instance while that instance's life holds a full bound",
						d.Index, cp.Key, cp.Instance, stampUTC(d.Snapshot), host.Name)
					if err := c.save(); err != nil {
						return err
					}
				}
				continue
			}
		}
		rc.Held = ""
		for _, a := range slices.Backward(rc.Attempts) {
			if a.Record != "" {
				rc.File = a.Record
				break
			}
		}
		why := fmt.Sprintf("no run of dump %d's copy %s at the head's build is left to host its recall check", d.Index, cp.Key)
		if rc.File == "" {
			rc.HostLost = why
		}
		c.say("dump %d: %s, which has no result, so the copy's runs on the dump go to the next dump", d.Index, why)
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

func (c *campaign) waitHostRecalls(ctx context.Context) ([]*campaignJob, error) {
	var made []*campaignJob
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			rc := cp.Recall
			if rc == nil || rc.WaitHost == "" {
				continue
			}
			host := c.job(rc.WaitHost)
			if host.State == jobRunning || host.State == jobCreating {
				continue
			}
			if !slices.Contains(host.Args, "--keep-instance") || c.job(c.deleteName(host)) != nil || !c.holdsBound(host) {
				c.say("dump %d: the run %s's instance no longer holds a full bound for the copy %s's check, which the next run of the copy to end its step 2 hosts", d.Index, host.Name, cp.Key)
				rc.WaitHost = ""
				if err := c.save(); err != nil {
					return nil, err
				}
				continue
			}
			if c.versionWaits() || !c.waitsForHost(d, cp) {
				continue
			}
			inst, err := readCampaignInstance(host.Dir)
			if err != nil {
				return nil, fmt.Errorf("the recall check's host %s: %w", host.Name, err)
			}
			c.say("dump %d: the copy %s's check runs on %s, kept by its host %s while its version waited for its dry run", d.Index, cp.Key, inst.Name, host.Name)
			j, err := c.recallJob(ctx, host, cp, inst.Name, c.recallBound(), c.namedFix(cp))
			if err != nil {
				return nil, err
			}
			made = append(made, j)
		}
	}
	return made, nil
}

func (c *campaign) fixRecalls(ctx context.Context) ([]*campaignJob, error) {
	var made []*campaignJob
	for _, v := range c.st.RecallFixes {
		d, cp, ref, err := c.recallFixOf(v)
		if err != nil {
			return nil, err
		}
		rc := cp.Recall
		if j := c.job(rc.Attempts[len(rc.Attempts)-1].Job); !waitsForFix(rc) || rc.FixWaits != "" || (j != nil && !j.Fetched) || c.versionWaits() ||
			slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref }) {
			continue
		}
		from := lastHosted(rc)
		host := c.job(from.Host)
		if host.State == jobRunning || host.State == jobCreating {
			continue
		}
		if slices.Contains(host.Args, "--keep-instance") && c.job(c.deleteName(host)) == nil && c.holdsBound(host) {
			c.say("dump %d: the copy %s's recall check runs again on %s, kept by its host %s, for the check owner's fix %s", d.Index, cp.Key, from.Instance, host.Name, ref)
			j, err := c.recallJob(ctx, host, cp, from.Instance, c.recallBound(), ref)
			if err != nil {
				return nil, err
			}
			made = append(made, j)
			continue
		}
		rc.FixWaits = ref
		c.say("dump %d: no kept instance of the host %s holds a full bound for the fix %s of the copy %s's check, which the next run of the copy at the head's build to end its step 2 runs",
			d.Index, host.Name, ref, cp.Key)
		if err := c.save(); err != nil {
			return nil, err
		}
	}
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if rc := cp.Recall; rc != nil && rc.FixWaits != "" && !c.hostLeft(d, cp) {
				rc.HostLost = fmt.Sprintf("no run of dump %d's copy %s at the head's build is left to end its step 2 and run its check for the fix %s", d.Index, cp.Key, rc.FixWaits)
				rc.File, rc.Held, rc.FixWaits = "", "", ""
				c.redecide(d, cp)
				c.say("dump %d: %s, so the copy's runs on the dump go to the next dump", d.Index, rc.HostLost)
				if err := c.save(); err != nil {
					return nil, err
				}
			}
		}
	}
	return made, nil
}

func (c *campaign) holdsBound(host *campaignJob) bool {
	deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(host.Args, "--delete-after"))
	return err == nil && !deleteAfter.Add(-campaignLifeMargin).Before(c.now().Add(c.recallBound()+c.readyMax()))
}

func (c *campaign) hostLeft(d *campaignDump, cp *campaignCopy) bool {
	return slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == d.Index && j.Kind != shapeKindControl &&
			c.recallHostCopy(d, j.Shape) == cp && c.recallHostRun(j) &&
			(j.State == jobQueued || j.State == jobCreating || (j.State == jobRunning && !j.Resumed && slices.Contains(j.Args, "--pause-after-measured") && !hosted(cp.Recall, j)))
	})
}

func (c *campaign) namedFix(cp *campaignCopy) string {
	fix := ""
	for _, v := range c.st.RecallFixes {
		if _, named, ref, err := c.recallFixOf(v); err == nil && named == cp {
			fix = ref
		}
	}
	return fix
}

func (c *campaign) cutForFixes(ctx context.Context) error {
	for _, v := range c.st.RecallFixes {
		_, cp, ref, err := c.recallFixOf(v)
		if err != nil {
			return err
		}
		rc := cp.Recall
		if !waitsForFix(rc) || c.versionWaits() || slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref }) {
			continue
		}
		host := c.job(lastHosted(rc).Host)
		deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(host.Args, "--delete-after"))
		if err != nil || host.State != jobRunning || (host.Yielded != "" && !host.swapping()) || (host.Swap != nil && host.Swap.Ended != "") ||
			c.now().Before(deleteAfter.Add(-campaignLifeMargin-c.recallBound()-c.readyMax()-campaignRecallStart)) {
			continue
		}
		if err := c.ask(&host.FixRoomAsked); err != nil {
			return err
		}
		step, err := c.kube.FixRoom(ctx, host.Name)
		if err != nil || step == "" {
			return err
		}
		if host.swapping() && step == campaignSwapStep {
			host.Swap.Ended = "fix_room"
			c.say("the run %s's index swap ends at its next read of its fix-room file, its replay stopped before it posts: the fix %s of its copy's check needs a full bound of its instance's life", host.Name, ref)
		} else {
			host.Yielded = step
			c.say("the run %s's step %s ends at its next read of its fix-room file, and its later steps are skipped: the fix %s of its copy's check needs a full bound of its instance's life after step 5", host.Name, step, ref)
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

const campaignRecallInputFault = "campaign_input"

func waitsForFix(rc *campaignCopyRecall) bool {
	return slices.Contains([]string{shapeRecallInvalid, shapeRecallNoResult, shapeRecallControlNeverFalls, campaignRecallInputFault}, rc.Held)
}

func lastHosted(rc *campaignCopyRecall) *campaignRecallAttempt {
	for _, a := range slices.Backward(rc.Attempts) {
		if a.Job != "" {
			return a
		}
	}
	return nil
}

func (c *campaign) deleteName(j *campaignJob) string {
	return c.followName(j.Name, "del")
}

const campaignDeleteTries = 10

// deletion is the newest Job that deletes the run's instance, and how many the campaign made: Cloud SQL
// refuses a delete while another operation of the instance runs.
func (c *campaign) deletion(run *campaignJob) (last *campaignJob, tries int) {
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleDelete && j.Host == run.Name {
			last, tries = j, tries+1
		}
	}
	return last, tries
}

func (c *campaign) deleteInstanceArgs(name string) []string {
	return append(append([]string{"instance", "--namespace", c.st.Config.Namespace}, c.scratchToolArgs()...), "delete", name)
}

// releaseInstances deletes the instance of each ended run that no check waits on. A run that failed
// can have shipped no instance.json, and one whose pod died deleted nothing itself, so the instance of
// such a run is found among those the Admin API lists.
func (c *campaign) releaseInstances(ctx context.Context) ([]*campaignJob, error) {
	var made []*campaignJob
	var listed []string
	for _, j := range slices.Clone(c.st.Jobs) {
		kept := slices.Contains(j.Args, "--keep-instance")
		if j.Role != campaignRoleShape || !j.Fetched || j.NoInstance || (!kept && j.State != jobFailed) || c.keptForFix(j) {
			continue
		}
		if j.State != jobFailed && c.leavesInstance(j.Shape, j.Kind) {
			continue
		}
		last, tries := c.deletion(j)
		if last != nil && (last.State != jobFailed || tries == campaignDeleteTries) {
			continue
		}
		name, why := "", "kept its instance %s for its copy's check, which no fix runs on now"
		if inst, err := readCampaignInstance(j.Dir); err == nil && kept && last == nil {
			name = inst.Name
		} else {
			if listed == nil {
				if _, listed, err = c.scratchInstances(ctx); err != nil {
					c.say("dump %d: the instance of the run %s is not deleted yet: listing the scratch instances: %v", j.Dump, j.Name, err)
					return made, nil
				}
			}
			i := slices.IndexFunc(listed, func(name string) bool { return c.madeInstance(j, name) })
			if i < 0 {
				j.NoInstance = true
				if err := c.save(); err != nil {
					return nil, err
				}
				continue
			}
			name, why = listed[i], "failed and left its instance %s"
		}
		del, err := c.deleteInstance(ctx, j, name, "the run "+j.Name, why)
		if err != nil {
			return nil, err
		}
		made = append(made, del)
	}
	return made, nil
}

func (c *campaign) deleteInstance(ctx context.Context, j *campaignJob, name, what, why string) (*campaignJob, error) {
	job := c.deleteName(j)
	if last, tries := c.deletion(j); last != nil {
		job, why = fmt.Sprintf("%s%d", job, tries+1), "left its instance %s, whose delete "+last.Name+" failed"
	}
	del, err := c.record(&campaignJob{Name: job, Role: campaignRoleDelete, Dump: j.Dump, Copy: name, Host: j.Name, Dir: c.path("runs", job), Args: c.deleteInstanceArgs(name)})
	if err != nil {
		return nil, err
	}
	c.say("dump %d: %s "+why+": it is deleted", j.Dump, what, name)
	return del, c.create(ctx, del)
}

// releaseCopies deletes each copy at its end (copyDeleted), or once no run can be cloned from it, unless
// -keep-copy names it. A process with no Google identity can list no instance, so it deletes the one that
// the copy's own record names, until the time at which the sweeper does.
func (c *campaign) releaseCopies(ctx context.Context) ([]*campaignJob, error) {
	var made []*campaignJob
	rep, err := c.latestReport()
	if err != nil {
		return nil, err
	}
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			j := c.job(cp.Job)
			if !c.copyStands(cp) || c.keptCopy(cp) {
				continue
			}
			last, tries := c.deletion(j)
			if last != nil && (last.State != jobFailed || tries == campaignDeleteTries) {
				continue
			}
			// The end of a run's Job can make a report due, which the other runs under way would put off until the next verdict.
			if c.st.ReportDue && c.runsEnded(d, cp) {
				if err := c.reportDue(ctx); err != nil {
					return nil, err
				}
				if rep, err = c.latestReport(); err != nil {
					return nil, err
				}
			}
			ends, err := c.copyDeleted(cp)
			if err != nil {
				return nil, err
			}
			if c.now().Before(ends) && !c.dumpOver(d) && !c.served(d, cp, rep) {
				if err := c.sayKeptForVoid(d, cp, rep); err != nil {
					return nil, err
				}
				continue
			}
			if held, err := c.cloning(ctx, cp.Instance); err != nil {
				return nil, err
			} else if held || slices.ContainsFunc(c.st.Jobs, func(o *campaignJob) bool {
				return o.Role == campaignRoleRecall && o.Host == cp.Job && !o.Fetched
			}) {
				continue
			}
			gone := false
			if c.googleLater {
				swept, err := c.copySwept(cp)
				if err != nil {
					return nil, err
				}
				if gone = !c.now().Before(swept); gone {
					c.say("dump %d: the copy %s's instance %s reached its delete time %s: the sweeper deletes it, and not this campaign", d.Index, cp.Key, cp.Instance, stampUTC(swept))
				}
			} else {
				_, listed, err := c.scratchInstances(ctx)
				if err != nil {
					c.say("dump %d: the copy %s is not deleted yet: listing the scratch instances: %v", d.Index, cp.Key, err)
					return made, nil
				}
				gone = !slices.Contains(listed, cp.Instance)
			}
			if gone {
				j.NoInstance = true
				if err := c.save(); err != nil {
					return nil, err
				}
				continue
			}
			del, err := c.deleteInstance(ctx, j, cp.Instance, "the copy "+cp.Key, "on its instance %s has served its runs")
			if err != nil {
				return nil, err
			}
			made = append(made, del)
		}
	}
	return made, nil
}

// runsEnded is whether each run made from a copy that was itself made from the prepared one has its verdict
// and its Job's end. A run whose Job fails after its verdict is made again, so the copy stays until then. It
// stays too while its recall check has no record, since a further run would host that check.
func (c *campaign) runsEnded(d *campaignDump, cp *campaignCopy) bool {
	return cp.Role == campaignRoleDerive && !c.pausesForCheck(d, cp, shapeKindFirst) && !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == d.Index && slices.Contains(cp.Shapes, j.Shape) && (!j.Decided || !j.Fetched)
	})
}

// served is whether no run can be cloned any more from such a copy while its dump goes on, since none of its
// shapes needs one. After a void run its shape does.
func (c *campaign) served(d *campaignDump, cp *campaignCopy, rep *campaignReport) bool {
	return rep != nil && c.runsEnded(d, cp) && !slices.ContainsFunc(cp.Shapes, func(shape string) bool { return !rep.needsNoRun(shape, c.st.Config.DryRun) })
}

func (c *campaign) sayKeptForVoid(d *campaignDump, cp *campaignCopy, rep *campaignReport) error {
	if cp.Role != campaignRoleDerive || rep == nil {
		return nil
	}
	void := ""
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && slices.Contains(cp.Shapes, j.Shape) && rep.void(j.Dir) {
			void = j.Name
		}
	}
	if void == "" || void == cp.KeptFor {
		return nil
	}
	swept, err := c.copySwept(cp)
	if err != nil {
		return err
	}
	cp.KeptFor = void
	c.say("dump %d: the copy %s stays on its instance %s, since its run %s is void: it is deleted once the run that follows has its verdict, or by the sweeper at %s", d.Index, cp.Key, cp.Instance, void, stampUTC(swept))
	return c.save()
}

// copyStands is whether a copy was ready and no Job has deleted it.
func (c *campaign) copyStands(cp *campaignCopy) bool {
	j := c.job(cp.Job)
	if cp.Instance == "" || j == nil || j.NoInstance {
		return false
	}
	last, _ := c.deletion(j)
	return last == nil || last.State != jobSucceeded
}

// dumpOver is whether no run can be cloned from the dump's copies any more. A void run is made again from
// the same copy, so each run's verdict counts and not its end; and a stop can be resolved, so a stopped
// campaign's last dump is not over.
func (c *campaign) dumpOver(d *campaignDump) bool {
	over := d.Done != "" || (c.st.Outcome != nil && c.st.Outcome.Stopped == "")
	if c.st.Config.RecallOnly {
		prepared, _ := c.copyOf(d, "")
		rc := prepared.Recall
		over = over || (rc != nil && lastHosted(rc) != nil && !waitsForFix(rc))
	}
	if !over {
		return false
	}
	return !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == d.Index && j.State != jobQueued && j.State != jobLate && !j.Decided
	})
}

func (c *campaign) keptCopy(cp *campaignCopy) bool {
	return c.st.KeepCopy != "" && cp.Job == c.st.ID+"-"+c.st.KeepCopy
}

func (c *campaign) sayCopyEnds(d *campaignDump, cp *campaignCopy) error {
	ends, err := c.copyDeleted(cp)
	if err != nil {
		return err
	}
	if c.keptCopy(cp) {
		c.say("dump %d: the copy %s, which -keep-copy names, stays until %s, when the sweeper deletes it; the campaign does not delete it and does not wait for it", d.Index, cp.Key, stampUTC(ends))
		return nil
	}
	c.say("dump %d: the copy %s is deleted at %s, or sooner once every run of its dump has its verdict and no other follows", d.Index, cp.Key, stampUTC(ends))
	return nil
}

// leavesInstance is whether -leave-instance names a run of this shape: a first run that ends well
// leaves its instance to the operator, until the instance's own delete-after.
func (c *campaign) leavesInstance(shape string, kind shapeRunKind) bool {
	return kind == shapeKindFirst && slices.Contains(strings.Split(c.st.Config.LeaveInstance, ","), shape)
}

func (c *campaign) keptForFix(j *campaignJob) bool {
	d := c.st.Dumps[j.Dump-1]
	cp := c.recallHostCopy(d, j.Shape)
	rc := cp.Recall
	if rc == nil {
		return false
	}
	last := lastHosted(rc)
	switch {
	case rc.WaitHost == j.Name:
		return c.holdsBound(j)
	case last == nil || last.Host != j.Name:
		return false
	case !c.job(last.Job).Fetched:
		return true
	case last.Fix != "" || !(waitsForFix(rc) || c.waitsForHost(d, cp)):
		return false
	}
	return c.holdsBound(j)
}

func (c *campaign) recallFixOf(v string) (*campaignDump, *campaignCopy, string, error) {
	key, ref, ok := strings.Cut(v, "=")
	instance, snapshot, at := strings.Cut(key, "@")
	when, err := time.Parse(time.RFC3339, snapshot)
	if !ok || !at || err != nil || instance == "" || strings.TrimSpace(ref) == "" {
		return nil, nil, "", fmt.Errorf("-recall-fix %q is not COPY@SNAPSHOT=REFERENCE: the copy's instance, its dump's RFC 3339 snapshot and where the check's owner posted the fix", v)
	}
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			if d.Snapshot.Equal(when) && cp.Instance == instance && cp.Recall != nil && len(cp.Recall.Attempts) > 0 {
				return d, cp, ref, nil
			}
		}
	}
	return nil, nil, "", fmt.Errorf("-recall-fix %q names no copy of the campaign's whose recall check ran on the dump of that snapshot", v)
}

func (c *campaign) fixedCopy(v string) (*campaignDump, *campaignCopy, string, error) {
	d, cp, ref, err := c.recallFixOf(v)
	if err == nil && !waitsForFix(cp.Recall) && !c.waitsForHost(d, cp) {
		err = fmt.Errorf("-recall-fix %q names the copy %s, whose recall check neither holds its runs for a fix nor waits for a host", v, cp.Instance)
	}
	return d, cp, ref, err
}

func (c *campaign) fixVersion(ctx context.Context, v string, f campaignVersionFlags) error {
	d, cp, _, err := c.recallFixOf(v)
	if err != nil {
		return err
	}
	cur := c.version()
	next, err := c.nextVersion(f)
	if err != nil || next == nil {
		return err
	}
	next.Fix = v
	c.st.RecallVersions = append(c.st.RecallVersions, next)
	if len(next.Constants) > len(cur.Constants) {
		if _, _, d.Depths, err = c.meaningAt(ctx, d.ServerCommit, ""); err != nil {
			return err
		}
	}
	if len(next.Unproven) == 0 {
		c.say("the recall check runs version %s from now on, the fix %s's", next.Hash, v)
		return nil
	}
	c.say("the fix %s's check version %s takes %s, which no dry run passed: run its dry run now, and take the campaign up with -resume -recall-version-dry-run FILE, that dry run's %s; meanwhile the copy %s's check holds nothing and counts toward no stop",
		v, next.Hash, strings.Join(next.Unproven, ", "), campaignDryRunCheckFile, cp.Key)
	return c.awaitDryRun(d, cp)
}

func (c *campaign) serverFix(ctx context.Context, v, server, base, image string, f campaignVersionFlags) error {
	d, cp, ref, err := c.fixedCopy(v)
	if err != nil {
		return err
	}
	if err := c.newHead(ctx, d, server, base, image, ref); err != nil {
		return err
	}
	if err := c.headVersion(f, v, server); err != nil {
		return err
	}
	rc := cp.Recall
	rc.HostLost = fmt.Sprintf("its check's fix %s is a server-code fix at server commit %s, at which the copy's runs go again from the next dump on", ref, server)
	rc.File, rc.Held, rc.FixWaits, rc.Awaiting = "", "", "", ""
	c.redecide(d, cp)
	if last := c.st.Dumps[len(c.st.Dumps)-1]; last.Done == "" {
		last.Done = fmt.Sprintf("the fix %s of the copy %s's recall check is a server-code fix: every run goes again at server commit %s from the next dump on; take it up with -resume and the next dump's flags",
			ref, cp.Key, server)
		c.st.Decisions = append(c.st.Decisions, campaignDecision{At: c.now(), Dump: last.Index, Done: last.Done})
	}
	return nil
}

func (c *campaign) headVersion(f campaignVersionFlags, v, server string) error {
	next, err := c.nextVersion(f)
	if err != nil || next == nil {
		return err
	}
	next.Fix = v
	c.st.RecallVersions = append(c.st.RecallVersions, next)
	if len(next.Unproven) > 0 {
		c.say("the new head %s's check version %s takes %s, which no dry run passed: no check runs until the recall part's dry run of it passes; run it now, and take the campaign up with -resume -recall-version-dry-run FILE, that dry run's %s",
			server, next.Hash, strings.Join(next.Unproven, ", "), campaignDryRunCheckFile)
		return nil
	}
	c.say("the recall check runs version %s from the next dump on, the new head %s's", next.Hash, server)
	return nil
}

func (c *campaign) redecide(d *campaignDump, cp *campaignCopy) {
	for _, j := range c.st.Jobs {
		if serving, _ := c.copyOf(d, j.Shape); j.Role == campaignRoleShape && j.Dump == d.Index && j.Judged && j.Kind != shapeKindControl && serving == cp {
			j.Decided = false
		}
	}
}

func (c *campaign) waitsFor(d *campaignDump) string {
	var waits []string
	for _, cp := range d.Copies {
		rc := cp.Recall
		if rc == nil || !waitsForFix(rc) {
			continue
		}
		key := cp.Instance + "@" + stampUTC(d.Snapshot)
		if v := c.awaitingVersion(cp); v != nil {
			waits = append(waits, fmt.Sprintf("the copy %s's check waits for the dry run of its fix's check version %s, which takes %s that no dry run passed: that dry run's %s, -recall-version-dry-run FILE",
				cp.Key, v.Hash, strings.Join(v.Unproven, ", "), campaignDryRunCheckFile))
			continue
		}
		switch rc.Held {
		case shapeRecallControlNeverFalls:
			waits = append(waits, fmt.Sprintf("the copy %s's check had no proof: the decision, -recall-decision %s=pass:REFERENCE or miss:REFERENCE, or a fix, -recall-fix %s=REFERENCE", cp.Key, key, key))
		case campaignRecallInputFault:
			waits = append(waits, fmt.Sprintf("the copy %s's check named an input the campaign passed: the corrected input with -recall-fix %s=REFERENCE", cp.Key, key))
		default:
			waits = append(waits, fmt.Sprintf("the copy %s's check ended %s: the check owner's fix, -recall-fix %s=REFERENCE", cp.Key, rc.Held, key))
		}
	}
	if v := c.version(); len(waits) == 0 && c.versionWaits() {
		waits = append(waits, fmt.Sprintf("the check version %s takes %s that no dry run passed, so no check runs: the recall part's dry run of it, -recall-version-dry-run FILE, that dry run's %s",
			v.Hash, strings.Join(v.Unproven, ", "), campaignDryRunCheckFile))
	}
	return cmp.Or(strings.Join(waits, "; "), "no run is under way and no decision is made")
}

func (c *campaign) decideRecall(d *campaignDump, cp *campaignCopy, decision string) error {
	outcome, ref, ok := strings.Cut(decision, ":")
	rc := cp.Recall
	switch {
	case !ok || (outcome != shapeRecallPass && outcome != shapeRecallMiss) || strings.TrimSpace(ref) == "":
		return fmt.Errorf("the decision %q on the copy %s is not pass:REFERENCE or miss:REFERENCE", decision, cp.Instance)
	case rc.Held != shapeRecallControlNeverFalls && !c.missStands(cp):
		return fmt.Errorf("the copy %s's check on dump %d neither had no proof nor missed on the campaign's server commit, so it leaves nothing to decide", cp.Instance, d.Index)
	}
	rec, _, err := readStepFile[map[string]json.RawMessage](rc.File, "recall check", "a recall record", false)
	if err != nil {
		return err
	}
	for field, v := range map[string]any{"outcome": outcome, "decided_by": ref, "ended_at": c.now()} {
		if rec[field], err = json.Marshal(v); err != nil {
			return err
		}
	}
	out := filepath.Join(filepath.Dir(rc.File), "recall-decided.json")
	if err := writeIndentedJSON(out, rec); err != nil {
		return err
	}
	passed := outcome == shapeRecallPass
	was := "had no proof"
	if rc.Held == "" {
		was = "missed"
	}
	rc.File, rc.Passed, rc.Held, rc.DecidedBy = out, &passed, "", ref
	c.redecide(d, cp)
	c.say("dump %d: the copy %s's check, which %s, is decided %s by %s", d.Index, cp.Key, was, outcome, ref)
	return nil
}

func (j *campaignJob) what() string {
	switch j.Role {
	case campaignRoleShape:
		return fmt.Sprintf("dump %d, wave %d, %s's %s run", j.Dump, j.Wave, j.Shape, j.Kind)
	default:
		return fmt.Sprintf("dump %d's %s %s", j.Dump, j.Role, j.Copy)
	}
}

func (c *campaign) create(ctx context.Context, j *campaignJob) error {
	c.bindRecall([]*campaignJob{j})
	if err := c.recallHeld(j); err != nil {
		return err
	}
	if err := c.reserveRecallClaim(ctx, j); err != nil {
		return err
	}
	s, err := c.kube.Status(ctx, j.Name)
	if err != nil {
		return err
	}
	if s.State == jobAbsent {
		if err := c.recallOutlived(j); err != nil {
			return err
		}
		if err := c.takeRecallStage(ctx, j); err != nil {
			return err
		}
		if err := c.giveProductionFlags(ctx, j); err != nil {
			return err
		}
		if err := c.kube.Create(ctx, j.Name, j.Args, j.LogRun); err != nil {
			return fmt.Errorf("creating the Job %s (%s): %w", j.Name, j.what(), err)
		}
		c.say("created the Job %s: %s", j.Name, j.what())
	} else {
		c.say("found the Job %s (%s) %s in the namespace, and follows it", j.Name, j.what(), s.State)
	}
	j.State = jobRunning
	return c.save()
}

var campaignLastFile = map[string]string{campaignRolePrepare: "prepare.json", campaignRoleDerive: "derive.json", campaignRoleShape: shapeRunRecordFile,
	campaignRoleRecall: campaignRecallFile}

const campaignRecallFile = "recall.json"

func (c *campaign) fetch(ctx context.Context, j *campaignJob) error {
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	err := c.readFiles(ctx, j)
	if err != nil && c.googleLater {
		return c.needsGoogle("the files of the Job %s (%s) are not whole in its pod's log, and Cloud Logging holds them: %v", j.Name, j.what(), err)
	}
	if err != nil && argAfterFlag(j.Args, "--check-claim") != "" {
		return fmt.Errorf("%w: recovering prepared recall %s failed: %v; resume retries the same attempt and claim", errCampaignWaits, j.Name, err)
	}
	_, statErr := os.Stat(filepath.Join(j.Dir, campaignLastFile[j.Role]))
	j.Reads++
	switch {
	case err != nil && j.State == jobFailed && j.Role == campaignRoleShape && j.Reads < campaignFetchReads:
		c.say("the failed run %s (%s): its files are not whole in its log at read %d of %d: %v", j.Name, j.what(), j.Reads, campaignFetchReads, err)
	case j.State == jobFailed || j.Role == campaignRoleRecall || j.Role == campaignRoleDelete:
		j.Fetched = true
		if err != nil {
			j.Failure += "; its files: " + err.Error()
		}
		if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err == nil && j.Role == campaignRoleShape {
			j.Measured = true
		}
	case (err == nil || onlyHandedOverLacks(err)) && statErr == nil:
		j.Fetched = true
		if err != nil {
			c.say("the run %s (%s) goes on without what it handed over beside its steps' own files: %v", j.Name, j.what(), err)
		}
		if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err == nil && j.Role == campaignRoleShape {
			j.Measured = true
		}
	case j.Reads >= campaignFetchReads:
		if c.firstGoesOn(j) {
			break
		}
		return fmt.Errorf("the Job %s (%s) ended, and after %d reads of its log its files are not whole (%v; %s: %v): read them with loadgen job-files-fetch and take the campaign up with -resume",
			j.Name, j.what(), j.Reads, err, campaignLastFile[j.Role], statErr)
	}
	if j.Fetched && j.Role == campaignRoleShape && j.Kind != shapeKindControl {
		if err := c.postAfterHour(j); err != nil {
			return err
		}
	}
	if j.Fetched && j.Role == campaignRoleShape && (j.Judged || (j.State == jobFailed && !j.Measured)) {
		c.madeReadings(j.Name)
	}
	return c.save()
}

const campaignMeasuredFile = "run-measured.json"

func (c *campaign) measure(ctx context.Context, j *campaignJob) error {
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	fetched := c.kube.Fetch(ctx, j.Name, j.CreatedAt.Add(-time.Minute), c.now(), j.Dir)
	if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err != nil {
		return nil
	}
	// Cloud Logging can hold the mark before every chunk of what a verdict reads, which the next poll reads.
	for _, name := range []string{judgeInputFile, copyRecordFile} {
		if !runHoldsFile(j, name) && fetched != nil {
			return nil
		}
	}
	j.Measured = true
	c.say("the run %s (%s) ended its measured step; its later steps go on", j.Name, j.what())
	return c.save()
}

func (c *campaign) verdictReady(j *campaignJob) bool {
	switch {
	case !j.Fetched && !j.Measured:
		return false
	case !j.Measured || j.Kind == shapeKindControl || c.st.Config.DryRun:
		return true
	}
	d := c.st.Dumps[j.Dump-1]
	serving, _ := c.copyOf(d, j.Shape)
	rc := c.recallOf(d, c.checkedCopy(d, serving))
	return rc.NotRun != "" || rc.File != "" || rc.HostLost != ""
}

func (c *campaign) finishJobs(ctx context.Context) error {
	jobs := slices.DeleteFunc(slices.Clone(c.st.Jobs), func(j *campaignJob) bool {
		return (j.Fetched && c.pendingRecall(j) == nil) || j.State == jobQueued || j.State == jobLate
	})
	return c.drive(ctx, jobs, 0, nil)
}

func (c *campaign) record(j *campaignJob) (*campaignJob, error) {
	j.State, j.CreatedAt = jobCreating, c.now()
	c.st.Jobs = append(c.st.Jobs, j)
	return j, c.save()
}

func (c *campaign) recallHostCopy(d *campaignDump, shape string, pending ...[]campaignPlannedRun) *campaignCopy {
	serving, _ := c.copyOf(d, shape)
	if c.recallPinned(d, pending...) {
		return c.checkedCopy(d, serving)
	}
	return serving
}

func (c *campaign) recallHostShape(shape string) bool {
	if c.st.Config.RecallHost == "" || slices.Contains(strings.Split(c.st.Config.RecallHost, ","), shape) {
		return true
	}
	s, err := c.shapeOf(shape)
	return err == nil && s.Copy == tableCopyAPrime
}

func (c *campaign) recallHostRun(j *campaignJob) bool {
	if !c.recallPinned(c.st.Dumps[j.Dump-1]) || c.recallHostCopy(c.st.Dumps[j.Dump-1], j.Shape).Key != tableCopyPrepared {
		return true
	}
	if !slices.Contains(strings.Split(c.st.Config.RecallHost, ","), j.Shape) || j.Kind != shapeKindFirst {
		return false
	}
	return c.firstRunOf(c.st.Dumps[j.Dump-1], j.Shape) == j
}

func (c *campaign) firstRunOf(d *campaignDump, shape string) *campaignJob {
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && j.Shape == shape && j.Kind == shapeKindFirst {
			return j
		}
	}
	return nil
}

func (c *campaign) recallPinned(d *campaignDump, pending ...[]campaignPlannedRun) bool {
	if c.st.Config.RecallHost == "" {
		return false
	}
	if c.st.Config.DryRun {
		return true
	}
	for _, name := range strings.Split(c.st.Config.RecallHost, ",") {
		if c.firstRunOf(d, name) != nil {
			return true
		}
		for _, runs := range pending {
			if slices.ContainsFunc(runs, func(r campaignPlannedRun) bool { return r.Shape == name && r.Kind == shapeKindFirst }) {
				return true
			}
		}
	}
	return false
}

func (c *campaign) recallHostAhead(j *campaignJob, rc *campaignCopyRecall) bool {
	hosts := strings.Split(c.st.Config.RecallHost, ",")
	for _, name := range hosts[:max(0, slices.Index(hosts, j.Shape))] {
		if o := c.firstRunOf(c.st.Dumps[j.Dump-1], name); o != nil && !hosted(rc, o) &&
			(o.State == jobQueued || o.State == jobCreating || (o.State == jobRunning && !o.Resumed)) {
			return true
		}
	}
	return false
}

func (c *campaign) pausesForCheck(d *campaignDump, cp *campaignCopy, kind shapeRunKind) bool {
	rc := c.recallOf(d, cp)
	if c.recallPinned(d) {
		rc = c.recallOf(d, c.checkedCopy(d, cp))
	}
	return kind != shapeKindControl && rc.NotRun == "" && rc.HostLost == "" && (rc.File == "" || rc.FixWaits != "" || waitsForFix(rc))
}

func (c *campaign) recallOf(d *campaignDump, cp *campaignCopy) *campaignCopyRecall {
	if cp.Recall == nil {
		cp.Recall = &campaignCopyRecall{ServerCommit: d.ServerCommit, Depths: c.checkValues(d)}
		if c.st.Config.RecallCommand == "" {
			cp.Recall.NotRun = noRecallCheckRan
		}
		if checked := c.checkedCopy(d, cp); checked != cp && cp.Recall.NotRun == "" {
			cp.Recall.NotRun = "a clone of the copy " + checked.Key + ", whose check decides its runs"
			if c.st.Config.DryRun {
				cp.Recall.NotRun = "not run, on a clone of the checked copy " + checked.Key
			}
		}
	}
	return cp.Recall
}

func (c *campaign) dryRunCheckFailed(cp *campaignCopy, a *campaignRecallAttempt, record string, fault error) error {
	if c.st.Config.RecallOnly {
		return fault
	}
	if a != nil {
		a.Record, a.Failure = record, fault.Error()
	}
	cp.Recall.NotRun = "its check gave no result"
	c.st.CheckFault = cmp.Or(c.st.CheckFault, fault.Error())
	c.say("%s; the dry run goes on for its other readings and fails at its end", fault)
	return c.save()
}

func (c *campaign) checkedCopy(d *campaignDump, cp *campaignCopy) *campaignCopy {
	if !c.st.Config.OneRecallCheck || cp.Role != campaignRoleDerive || cp.OwnCheck {
		return cp
	}
	prepared, _ := c.copyOf(d, "")
	return prepared
}

// checkClonesAlone gives a clone its own recall check on a dump where the copy that it is a clone
// of has no run to host one, or that check would never start and the clone's runs would wait for it.
func (c *campaign) checkClonesAlone(d *campaignDump, runs []campaignPlannedRun) {
	if c.recallPinned(d, runs) {
		return
	}
	served := map[*campaignCopy]bool{}
	serve := func(shape string, kind shapeRunKind) {
		if kind != shapeKindControl {
			serving, _ := c.copyOf(d, shape)
			served[serving] = true
		}
	}
	for _, r := range runs {
		serve(r.Shape, r.Kind)
	}
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && j.State != jobLate {
			serve(j.Shape, j.Kind)
		}
	}
	for _, cp := range d.Copies {
		if checked := c.checkedCopy(d, cp); checked != cp && served[cp] && !served[checked] {
			cp.OwnCheck, cp.Recall = true, nil
			c.say("dump %d: the clone %s runs its own recall check, since no run of the copy %s is left to host one", d.Index, cp.Key, checked.Key)
		}
	}
}

func (c *campaign) waitsForHost(d *campaignDump, cp *campaignCopy) bool {
	rc := c.recallOf(d, cp)
	last := len(rc.Attempts) - 1
	return rc.NotRun == "" && rc.HostLost == "" && ((rc.File == "" && (last < 0 || rc.Attempts[last].Failure != "")) ||
		(rc.FixWaits != "" && (rc.Attempts[last].Failure != "" || c.job(rc.Attempts[last].Job).Fetched)))
}

func (c *campaign) missStands(cp *campaignCopy) bool {
	rc := cp.Recall
	return !c.st.Config.DryRun && rc != nil && rc.Passed != nil && !*rc.Passed && rc.ServerCommit == c.st.Config.ServerCommit
}

func (c *campaign) standingMiss() string {
	var missed, passed, open []string
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			rc := cp.Recall
			if rc == nil || rc.Passed == nil || rc.ServerCommit != c.st.Config.ServerCommit {
				continue
			}
			key := cp.Instance + "@" + stampUTC(d.Snapshot)
			name := fmt.Sprintf("the copy %s (%s%s)", cp.Key, key, ruledBy(*rc.Passed, rc.DecidedBy))
			if !c.missStands(cp) {
				passed = append(passed, name)
				continue
			}
			missed = append(missed, name)
			if rc.DecidedBy == "" {
				open = append(open, "-recall-decision "+key+"=pass:REFERENCE")
			}
		}
	}
	why := missWhy(c.st.Config.ServerCommit, missed, passed, len(open) > 0)
	switch {
	case why == "":
		return ""
	case len(open) == 0:
		return why + "; the campaign goes on only on the next dump, at the server commit that the architect and the check's owner give with that dump's flags (-server-commit, -base-commit and -dispatch-image)"
	}
	return fmt.Sprintf("%s: on -resume, %s takes the missed check as a pass and the campaign goes on, and miss:REFERENCE in its place records that the miss stands", why, strings.Join(open, " and "))
}

func (c *campaign) followName(host, suffix string) string {
	sum := sha256.Sum256([]byte(host))
	return c.st.ID + "-" + hex.EncodeToString(sum[:4]) + "-" + suffix
}

func (c *campaign) scratchInstances(ctx context.Context) ([]json.RawMessage, []string, error) {
	items, err := c.tools.ListInstances(ctx, c.st.Config.Project, c.st.Config.InstancePrefix)
	if err != nil {
		return nil, nil, err
	}
	names := []string{}
	for _, item := range items {
		var inst struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &inst); err != nil {
			return nil, nil, fmt.Errorf("an instance the Admin API listed: %w", err)
		}
		names = append(names, inst.Name)
	}
	return items, names, nil
}

// madeInstance is whether the scratch-instance tool gave an instance this name for the Job's
// --instance-part, which the tool ends with random characters of its own.
func (c *campaign) madeInstance(j *campaignJob, name string) bool {
	const randomChars = 6
	part := argAfterFlag(j.Args, "--instance-part")
	random, ok := strings.CutPrefix(name, c.st.Config.InstancePrefix+part+"-")
	return part != "" && ok && len(random) == randomChars
}

// cloning is whether a run or a move this campaign made still holds source from the next clone.
// Google Cloud copies a disk or any of its clones once in 30 seconds and fails a copy asked for
// sooner, and an instance's move to its shape can copy its disk too, so each holds source until its
// runner Job stands, which cluster.sh makes once the clone has its shape.
func (c *campaign) cloning(ctx context.Context, source string) (bool, error) {
	for _, j := range c.st.Jobs {
		if (j.State != jobCreating && j.State != jobRunning) || j.Measured || argAfterFlag(j.Args, "--prepared") != source {
			continue
		}
		runner, err := c.kube.Status(ctx, j.Name+campaignRunnerJob)
		if err != nil || (runner.State == jobAbsent && !c.moveCloned(ctx, j)) {
			return true, err
		}
	}
	return false, nil
}

// moveCloned is whether a move's own clone stands: the hours in which the move then changes that clone leave its source
// free for the next one. A log that can't be read shows no clone, so the source stays held until the move's servers start.
func (c *campaign) moveCloned(ctx context.Context, j *campaignJob) bool {
	if j.Role != campaignRoleDerive {
		return false
	}
	log, err := c.kube.Log(ctx, j.Name)
	return err == nil && strings.Contains(log, campaignRoleDerive+": scratch instance "+c.st.Config.InstancePrefix)
}

const campaignRunnerJob = "-runner"

type campaignListedInstance struct {
	Name        string `json:"name"`
	DeleteAfter string `json:"delete_after"`
}

type campaignInstancesAfter struct {
	ListedAt           time.Time                `json:"listed_at"`
	LastInstanceStepAt time.Time                `json:"last_instance_step_at"`
	Completed          bool                     `json:"completed"`
	Unmeasured         string                   `json:"unmeasured,omitempty"`
	Prefix             string                   `json:"prefix"`
	Names              []string                 `json:"names"`
	Instances          []json.RawMessage        `json:"instances"`
	Left               []campaignLeft           `json:"left"`
	CampaignInstances  []campaignListedInstance `json:"campaign_instances"`
}

func (c *campaign) instancesAfter(ctx context.Context) error {
	if c.st.InstancesAfter != "" {
		kept, _, err := readStepFile[campaignInstancesAfter](c.st.InstancesAfter, "final scratch instances", "a campaign listing", false)
		if err != nil {
			return err
		}
		if kept.Completed && kept.Unmeasured == "" && kept.CampaignInstances != nil && len(kept.CampaignInstances) == 0 {
			return nil
		}
	}
	record := campaignInstancesAfter{ListedAt: c.now(), Prefix: c.st.Config.InstancePrefix, CampaignInstances: []campaignListedInstance{}}
	for _, j := range c.st.Jobs {
		if j.EndedAt != nil {
			record.LastInstanceStepAt = maxTime(record.LastInstanceStepAt, *j.EndedAt)
		}
	}
	items, names, err := c.scratchInstances(ctx)
	if err != nil {
		record.Unmeasured = "listing the scratch instances after the campaign: " + err.Error()
	} else {
		record.Names, record.Instances = names, items
		for _, name := range names {
			for _, j := range c.st.Jobs {
				if c.madeInstance(j, name) {
					record.CampaignInstances = append(record.CampaignInstances, campaignListedInstance{Name: name, DeleteAfter: argAfterFlag(j.Args, "--delete-after")})
					break
				}
			}
		}
		record.Completed = len(record.CampaignInstances) == 0
	}
	left := c.instancesLeft(names)
	record.Left = append(c.recordsLeft(), left...)
	out := c.path("instances-after.json")
	if err := writeIndentedJSON(out, record); err != nil {
		return err
	}
	for _, reportDir := range c.st.Reports {
		if err := writeIndentedJSON(filepath.Join(reportDir, "instances-after.json"), record); err != nil {
			return err
		}
	}
	if record.Unmeasured != "" {
		return errors.New(record.Unmeasured)
	}
	c.st.InstancesAfter = out
	c.say("after the campaign, %d instances start with %s: %s", len(names), c.st.Config.InstancePrefix, cmp.Or(strings.Join(names, ", "), "none"))
	for _, l := range left {
		c.say("the instance %s stays until %s, when the deployment's sweeper deletes it: %s; delete it sooner with a Job (cluster.sh run-job) of: %s", l.Name, l.DeleteAfter, l.Why, l.Delete)
	}
	return c.save()
}

func (c *campaign) instancesLeft(names []string) []campaignLeft {
	var left []campaignLeft
	for _, name := range names {
		i := slices.IndexFunc(c.st.Jobs, func(j *campaignJob) bool { return c.madeInstance(j, name) })
		if i < 0 {
			continue
		}
		j := c.st.Jobs[i]
		why, what := fmt.Sprintf("it is dump %d's copy %s, which the sweeper alone deletes", j.Dump, j.Copy), "the run "+j.Name
		if j.Role != campaignRoleShape {
			what = fmt.Sprintf("dump %d's copy %s", j.Dump, j.Copy)
		}
		last, tries := c.deletion(j)
		switch {
		case last != nil && last.State == jobFailed:
			why = fmt.Sprintf("%s left it, and %d Jobs failed to delete it, the last %s: %s", what, tries, last.Name, cmp.Or(last.Failure, "no reason given"))
		case j.Role == campaignRoleShape && !c.keptForFix(j):
			continue
		case j.Role == campaignRoleShape:
			why = fmt.Sprintf("the run %s kept it for a fix of its copy's recall check", j.Name)
		case j.State == jobFailed:
			why = fmt.Sprintf("it is dump %d's copy %s, whose Job failed and deletes it where it still can", j.Dump, j.Copy)
		case j.Name == c.st.ID+"-"+c.st.KeepCopy:
			why = fmt.Sprintf("it is dump %d's copy %s, which -keep-copy names for another issue's clones", j.Dump, j.Copy)
		case j.Role == campaignRolePrepare:
			why = fmt.Sprintf("it is dump %d's copy %s, from which a run can still be made; a -resume deletes it once it has stood %s", j.Dump, j.Copy, campaignCopyStands)
		case j.Role == campaignRoleDerive:
			why = fmt.Sprintf("it is dump %d's copy %s, from which a run can still be made; a -resume deletes it once none can", j.Dump, j.Copy)
		}
		left = append(left, campaignLeft{Kind: "Cloud SQL instance", Name: name, Why: why, DeleteAfter: argAfterFlag(j.Args, "--delete-after"),
			Delete: "cluster.sh " + strings.Join(c.deleteInstanceArgs(name), " ")})
	}
	return left
}

func (c *campaign) stepMemory(ctx context.Context, j *campaignJob, cp *campaignCopy) error {
	rec, _, err := readStepFile[struct {
		Steps []campaignTimedStep `json:"steps"`
	}](filepath.Join(j.Dir, campaignLastFile[j.Role]), "copy record", "a copy's record", false)
	if err != nil {
		return err
	}
	if c.googleLater {
		return c.leaveStepMemory(j, cp, rec.Steps)
	}
	cp.StepMemory = []campaignStepMemory{}
	for _, s := range rec.Steps {
		if !s.EndedAt.After(s.StartedAt) {
			continue
		}
		peak, found, err := c.tools.MemoryMax(ctx, c.st.Config.Project, cp.Instance, s.StartedAt, s.EndedAt)
		if err != nil {
			return fmt.Errorf("the copy %s's memory in its step %s: %w", cp.Key, s.Step, err)
		}
		m := campaignStepMemory{Step: s.Step, StartedAt: s.StartedAt, EndedAt: s.EndedAt}
		if found {
			m.MaxBytes = &peak
		}
		cp.StepMemory = append(cp.StepMemory, m)
	}
	c.madeReadings(j.Name)
	return c.save()
}

func (c *campaign) dumpStart(d *campaignDump) bool {
	return !slices.ContainsFunc(c.st.Decisions, func(x campaignDecision) bool { return x.Dump == d.Index })
}

func (c *campaign) settles(j *campaignJob) bool {
	return j.Role == campaignRoleShape && !j.Decided && (j.State == jobLate || (j.State == jobFailed && j.Fetched && !j.Measured) || c.verdictReady(j))
}

func (c *campaign) advance(ctx context.Context, d *campaignDump) error {
	if err := c.openFirstGate(ctx, d); err != nil {
		return err
	}
	var jobs []*campaignJob
	var under []campaignPlannedRun
	for _, j := range c.st.Jobs {
		if (!j.Fetched || c.pendingRecall(j) != nil) && j.State != jobLate {
			jobs = append(jobs, j)
		}
		if j.Role == campaignRoleShape && (j.State == jobQueued || j.State == jobCreating || j.State == jobRunning) {
			under = append(under, campaignPlannedRun{Fleet: j.Fleet})
		}
	}
	if c.firstHolds("") && !c.st.Config.FirstAuto {
		if err := c.drive(ctx, jobs, c.places(under), nil); err != nil || c.st.Outcome != nil {
			return err
		}
		if err := c.settle(ctx); err != nil || c.standingMiss() != "" {
			return err
		}
		return c.firstWait()
	}
	if c.firstHolds("") {
		return c.reviewFirst(ctx, d, jobs, c.places(under))
	}
	if err := c.drive(ctx, jobs, c.places(under), func() bool {
		return slices.ContainsFunc(c.st.Jobs, c.settles) || slices.ContainsFunc(c.st.WordRuns, campaignWordRun.due)
	}); err != nil || c.st.Outcome != nil {
		return err
	}
	if c.rulingWaits() && slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.State == jobQueued }) && !slices.ContainsFunc(c.st.Jobs, c.settles) {
		return c.loadRulingWait()
	}
	if waits := c.inputWaits(); len(waits) > 0 && !slices.ContainsFunc(c.st.Jobs, c.settles) {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", errCampaignWaits, strings.Join(waits, "; "))
	}
	if waits := c.firstBlocked(); waits != "" && !slices.ContainsFunc(c.st.Jobs, c.settles) {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", errCampaignWaits, waits)
	}
	if err := c.settle(ctx); err != nil || c.standingMiss() != "" {
		return err
	}
	return c.nextWave(ctx, d)
}

func (c *campaign) stopOnMiss(ctx context.Context, d *campaignDump) error {
	if err := c.finishJobs(ctx); err != nil {
		return err
	}
	if err := c.settle(ctx); err != nil {
		return err
	}
	rep, err := c.latestReport()
	if err != nil {
		return err
	}
	outcome := campaignOutcome{Stopped: c.standingMiss()}
	if rep != nil && rep.CampaignStopped != nil {
		outcome.Stopped += "; and " + *rep.CampaignStopped
	}
	decision := campaignDecision{At: c.now(), Dump: d.Index, Ends: &outcome}
	if len(c.st.Reports) > 0 {
		decision.Report = c.st.Reports[len(c.st.Reports)-1]
	}
	c.st.Decisions = append(c.st.Decisions, decision)
	return c.end(outcome)
}

func (c *campaign) settle(ctx context.Context) error {
	for _, j := range c.st.Jobs {
		if !c.settles(j) {
			continue
		}
		if (j.Measured || j.State == jobSucceeded) && !j.Judged {
			if c.googleLater {
				return c.needsGoogle("the run %s (%s) has no verdict yet", j.Name, j.what())
			}
			if err := c.judge(ctx, j); err != nil {
				return err
			}
			j.Judged = true
			if c.st.Config.DryRun {
				if err := c.postGrowth(j); err != nil {
					return err
				}
				if err := c.postDegraded(j); err != nil {
					return err
				}
			}
		}
		j.Decided, c.st.ReportDue = true, true
		if err := c.save(); err != nil {
			return err
		}
	}
	return c.reportDue(ctx)
}

func (c *campaign) reportDue(ctx context.Context) error {
	if !c.st.ReportDue {
		return nil
	}
	out, err := c.report(ctx)
	if err != nil {
		return err
	}
	if out != "" {
		c.st.Reports = append(c.st.Reports, out)
	}
	c.st.ReportDue = false
	if err := c.writeResults(); err != nil {
		return err
	}
	return c.save()
}

const (
	campaignHubStoreFile  = "hub-store.json"
	campaignHubGrowthFile = "hub-growth.json"
)

func (h *campaignHubFile) normalize(file string) error {
	measured := false
	for i := range h.Streams {
		s := &h.Streams[i]
		if s.Stream == "" {
			return fmt.Errorf("%s gives a stream with no name", file)
		}
		if s.Unmeasured = s.GrowthBytesPerHour == nil; !s.Unmeasured {
			*s.GrowthBytesPerHour, measured = max(0, *s.GrowthBytesPerHour), true
		}
	}
	if !measured {
		return fmt.Errorf("%s gives no stream's growth", file)
	}
	return nil
}

func (h *campaignHubFile) refuseUnsized(file string) error {
	for _, s := range h.Streams {
		if s.Unmeasured && s.MaxBytes <= 0 {
			return fmt.Errorf("%s gives the stream %q neither a growth_bytes_per_hour, as its run read it only once, nor a max_bytes, so no run's hub claims have a safe size: give the file of a dry run that read the stream twice or more", file, s.Stream)
		}
	}
	return nil
}

func (c *campaign) postGrowth(j *campaignJob) error {
	if _, err := os.Stat(filepath.Join(j.Dir, judgeInputFile)); err != nil {
		return nil
	}
	file := filepath.Join(j.Dir, campaignHubStoreFile)
	hub, found, err := readStepFile[campaignHubFile](file, "hub store", "a hub-store.json", true)
	if err == nil && !found {
		err = fmt.Errorf("%s is missing", file)
	}
	if err == nil {
		err = hub.normalize(file)
	}
	if err != nil {
		fault := fmt.Errorf("the dry run's run %s measured no hub store growth by stream: %w", j.Name, err)
		c.st.CheckFault = cmp.Or(c.st.CheckFault, fault.Error())
		c.say("%s; the dry run goes on for its other readings and fails at its end", fault)
		return nil
	}
	out := c.path(campaignHubGrowthFile)
	posted, _, err := readStepFile[campaignHubFile](out, "hub growth", "a hub-growth.json", true)
	if err != nil {
		return err
	}
	posted.MaxFileStore = cmp.Or(hub.MaxFileStore, posted.MaxFileStore)
	var parts []string
	for _, s := range hub.Streams {
		i := slices.IndexFunc(posted.Streams, func(p campaignHubStream) bool { return p.Stream == s.Stream })
		switch {
		case i < 0:
			posted.Streams = append(posted.Streams, s)
		case posted.Streams[i].Unmeasured || !s.Unmeasured && *s.GrowthBytesPerHour >= *posted.Streams[i].GrowthBytesPerHour:
			posted.Streams[i] = s
		}
		growth := "read once, so unmeasured"
		if !s.Unmeasured {
			growth = fmt.Sprintf("%.0f B/h", *s.GrowthBytesPerHour)
		}
		parts = append(parts, fmt.Sprintf("%s %s (max_bytes %.0f, discard %s)", s.Stream, growth, s.MaxBytes, s.Discard))
	}
	if err := writeIndentedJSON(out, posted); err != nil {
		return err
	}
	c.say("the dry run's run %s measured the hub store's growth by stream at the ten-times rate: %s; each stream's largest is in %s, the campaign's -hub-growth",
		j.Name, strings.Join(parts, "; "), out)
	return nil
}

type campaignAfterHour struct {
	afterHourRecord
	NotRun string `json:"not_run,omitempty"`
}

func afterHourOf(j *campaignJob) (campaignAfterHour, string) {
	rec, found, err := readStepFile[campaignAfterHour](filepath.Join(j.Dir, afterHourFile), "item 2", "an after-hour.json", true)
	switch {
	case err != nil:
		return rec, err.Error()
	case !found:
		return rec, "the run shipped no " + afterHourFile
	case rec.Lost != "":
		return rec, rec.Lost
	}
	return rec, ""
}

func secondsOf(p *float64) string {
	if p == nil {
		return "unread"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64) + " s"
}

func (c *campaign) postAfterHour(j *campaignJob) error {
	rec, lost := afterHourOf(j)
	switch {
	case lost != "":
		c.say("the run %s (%s): item 2 is lost: %s", j.Name, j.what(), lost)
		return nil
	case rec.NotRun != "":
		c.say("the run %s (%s): item 2 did not run: %s", j.Name, j.what(), rec.NotRun)
		return nil
	}
	if marks := rec.marks(); len(marks) > 0 {
		c.say("the run %s (%s): item 2 marked its counts at the bound: %s", j.Name, j.what(), strings.Join(marks, ", "))
	}
	t := rec.Times
	c.say("the run %s (%s): item 2's times: collection %s, scale-down %s, restart %s, drain %s, pass %s; the related-terms pass waited %s after the first restarted pod started",
		j.Name, j.what(), secondsOf(t.CollectionS), secondsOf(t.ScaleDownS), secondsOf(t.RestartS), secondsOf(t.DrainS), secondsOf(t.PassS), secondsOf(t.PassWaitS))
	return nil
}

func afterHourCountText(c afterHourCounts) string {
	n := func(p *int64) string {
		if p == nil {
			return "unread"
		}
		return strconv.FormatInt(*p, 10)
	}
	return fmt.Sprintf("search_items_queue %s and search_term_queue %s at %s", n(c.SearchItemsQueue), n(c.SearchTermQueue), stampUTC(c.At))
}

func undrainedText(j *campaignJob) string {
	rec, _ := afterHourOf(j)
	text := ""
	for _, q := range []struct {
		table string
		queue *afterHourQueue
	}{{queueCountTable, rec.SearchItemsQueue}, {searchTermQueueTable, rec.SearchTermQueue}} {
		if q.queue != nil && q.queue.Mark != "" {
			text += "; " + afterHourQueueText(q.table, q.queue)
		}
	}
	return text
}

func afterHourQueueText(table string, q *afterHourQueue) string {
	switch {
	case q == nil || q.At == nil:
		return table + " unread"
	case q.Count == nil:
		return fmt.Sprintf("%s unread at %s: %s", table, stampUTC(*q.At), q.Error)
	}
	s := fmt.Sprintf("%s %d at %s", table, *q.Count, stampUTC(*q.At))
	if q.Mark != "" {
		s += ", marked " + q.Mark + " at the bound"
	}
	return s
}

func queueCountShipped(dir string) (pgQueueCountThrough, string) {
	count, found, err := readStepFile[pgQueueCountThrough](filepath.Join(dir, queueCountFile), "item 1", "a "+queueCountFile, true)
	switch {
	case err != nil:
		return count, err.Error()
	case found:
		return count, ""
	}
	in, found, err := readStepFile[struct {
		QueueCount *pgQueueCount `json:"queue_count"`
	}](filepath.Join(dir, judgeInputFile), "item 1", "a "+judgeInputFile, true)
	switch {
	case err != nil:
		return count, err.Error()
	case !found || in.QueueCount == nil:
		return count, "the run shipped no " + queueCountFile + " and its " + judgeInputFile + " holds no queue_count"
	}
	return pgQueueCountThrough{pgQueueCount: *in.QueueCount}, ""
}

// networkText sets the hour's highest minute of bytes sent over the most the instance sent one pod after
// the run, which the run ships at its end, after the judge read its hour.
func networkText(dir string) string {
	limit, found, err := readStepFile[networkLimit](filepath.Join(dir, networkLimitFile), "network limit", "a "+networkLimitFile, true)
	switch {
	case err != nil:
		return "network lost: " + err.Error()
	case !found:
		return "network lost: the run shipped no " + networkLimitFile
	}
	const gbit = 8 / 1e9
	s := fmt.Sprintf("network: after the run the instance sent one pod at most %.1f Gbit/s on %d connections", limit.BytesPerS*gbit, limit.Conns)
	rep, _, err := readStepFile[struct {
		Measures []campaignLine `json:"measures"`
	}](filepath.Join(dir, reportFile), "report", "the judge's report.json", true)
	if err != nil {
		return s + "; the hour's own bytes are lost: " + err.Error()
	}
	for _, m := range rep.Measures {
		if m.ID == measureSentBytes+".max_1m" && m.Value != nil {
			return s + fmt.Sprintf("; the hour's highest minute sent %.1f, %.2f of that", *m.Value*gbit, *m.Value/limit.BytesPerS)
		}
	}
	return s + "; the judge read no bytes of the hour"
}

// speedText gives the times of the fixed computation that the run takes on its idle instance at its end.
func speedText(dir string) string {
	speed, found, err := readStepFile[serverSpeed](filepath.Join(dir, serverSpeedFile), "server speed", "a "+serverSpeedFile, true)
	switch {
	case err != nil:
		return "server speed lost: " + err.Error()
	case !found || len(speed.Seconds) == 0:
		return "server speed lost: the run shipped no " + serverSpeedFile
	}
	var times []string
	for _, s := range speed.Seconds {
		times = append(times, fmt.Sprintf("%.3f", s))
	}
	return "server speed: one fixed computation on one connection took " + strings.Join(times, ", ") + " s on the idle instance after the run"
}

func (c *campaign) readingsAfterHourText(j *campaignJob) []string {
	lines := append([]string{networkText(j.Dir), speedText(j.Dir)}, roundTripText(j.Dir)...)
	lines = slices.Concat(lines, joinSpeedText(j.Dir), keywordPartsText(j.Dir))
	lines = append(lines, fixedCalculationText(j.Dir)...)
	lines = append(lines, startTablesText(j.Dir)...)
	count, unread := queueCountShipped(j.Dir)
	switch {
	case unread != "":
		lines = append(lines, "item 1 lost: "+unread)
	case count.Lost != "":
		lines = append(lines, "item 1 lost: "+count.Lost)
	case count.TableMissing:
		lines = append(lines, "item 1: the database holds no "+queueCountTable+", so nothing was counted")
	default:
		largest := int64(0)
		for _, s := range count.Seconds {
			largest = max(largest, s.Count)
		}
		to := "the end of step 2's load"
		if !count.EndedAt.IsZero() {
			to = stampUTC(count.EndedAt) + ", through item 2's reads (the window ended at " + stampUTC(count.WindowEnd) + ")"
		}
		lines = append(lines, fmt.Sprintf("item 1: %d seconds counted, the largest %d, %d missed, %d failed, from the window's start to %s",
			len(count.Seconds), largest, len(count.Missed), count.Failures, to))
	}
	if j.Kind == shapeKindControl {
		return append(lines, "the base's control runs no item 2 and keeps no line (items 2 and 4)")
	}
	rec, lost := afterHourOf(j)
	switch {
	case lost != "":
		lines = append(lines, "item 2 lost: "+lost)
	case rec.NotRun != "":
		lines = append(lines, "item 2 did not run: "+rec.NotRun)
	default:
		s := "item 2: before the restart " + afterHourCountText(rec.Before)
		if rec.AtReady != nil {
			s += fmt.Sprintf("; at the first ready pod %s (ready %s) %s", rec.FirstPod, stampUTC(*rec.FirstReadyAt), afterHourCountText(*rec.AtReady))
		}
		if rec.WriteAtBoot != nil && *rec.WriteAtBoot {
			s += ", search_term_queue rising between them: a write at boot"
		}
		s += "; " + afterHourQueueText(queueCountTable, rec.SearchItemsQueue)
		if rec.Times.DrainS != nil {
			s += ", drained " + secondsOf(rec.Times.DrainS) + " after the first ready pod"
		}
		s += "; " + afterHourQueueText(searchTermQueueTable, rec.SearchTermQueue)
		if p := rec.Pass; p != nil {
			s += fmt.Sprintf(", read after the pass that started %s after the first restarted pod started (%s, its end %s, %s)",
				secondsOf(&p.WaitedS), stampUTC(p.Start), stampUTC(p.Time), p.Duration)
		}
		t := rec.Times
		s += fmt.Sprintf("; times: collection %s, scale-down %s, restart %s, drain %s, pass %s", secondsOf(t.CollectionS), secondsOf(t.ScaleDownS),
			secondsOf(t.RestartS), secondsOf(t.DrainS), secondsOf(t.PassS))
		lines = append(lines, s+decisionsStepRestartText(j.Dir))
	}
	kept, found, err := readStepFile[keptLinesRecord](filepath.Join(j.Dir, keptLinesFile), "item 4", "a kept-lines.json", true)
	switch {
	case err != nil:
		lines = append(lines, "item 4 lost: "+err.Error())
	case !found:
		lines = append(lines, "item 4 lost: the run shipped no "+keptLinesFile)
	default:
		s := fmt.Sprintf("item 4: %d lines (%d bytes, %d gzipped) in %s", kept.Lines, kept.Bytes, kept.CompressedBytes, keptLinesGzFile)
		for _, p := range kept.Pods {
			cover := "covered"
			if !p.Covers {
				var gaps []string
				for _, g := range p.Gaps {
					gaps = append(gaps, fmt.Sprintf("a gap from %s to %s (%s)", stampUTC(g.From), stampUTC(g.To), g.Why))
				}
				cover = strings.Join(gaps, ", ")
			}
			for _, pl := range p.Planned {
				cover += fmt.Sprintf("; the %s at %s", strings.ReplaceAll(pl.What, "_", " "), stampUTC(pl.At))
			}
			s += fmt.Sprintf("; %s %s: %s", p.Period, p.Pod, cover)
		}
		s += fmt.Sprintf("; %d write taken after a restart", len(kept.TakenAfterRestart))
		for _, w := range kept.TakenAfterRestart {
			s += fmt.Sprintf(", %s %s committed %s and taken %s", w.Kind, w.ID, w.CommittedAt, stampUTC(w.TakenAt))
		}
		lines = append(lines, s)
	}
	return lines
}

const campaignDegradedFile = "degraded-causes.json"

type campaignDegraded struct {
	Routes []campaignDegradedRoute `json:"routes"`
}

type campaignDegradedRoute struct {
	Route  string                  `json:"route"`
	Causes []campaignDegradedCause `json:"causes"`
}

type campaignDegradedCause struct {
	Cause     string  `json:"cause"`
	Count     int64   `json:"count"`
	Answers   int64   `json:"answers"`
	Share     float64 `json:"share"`
	Run       string  `json:"run"`
	Outside   string  `json:"outside,omitempty"`
	SpendsP99 bool    `json:"spends_p99_budget"`
}

func campaignOutsideCause(cause string) string {
	reason, partial, _ := strings.Cut(cause, ".")
	switch {
	case cause == searchClassBusy:
		return "the want of a search slot, until the architect accepts evidence that the shape alone is the reason"
	case cause == searchClassEmbedderUnavailable:
		return "the stub embedder's timing"
	case searchColdGraph(reason, partial):
		return "the harness"
	}
	return ""
}

func readCampaignDryRunShared(file string) (campaignDegraded, error) {
	const half, shape = "shared", "seed-shared"
	var out campaignDegraded
	if file == "" {
		return out, fmt.Errorf("dry-run %s half, run %s, line shapes-report: -dry-run-%s SHAPES_JSON is missing", half, shape, half)
	}
	sum, _, err := readStepFile[shapesSummary](file, "dry-run "+half+" half", "a shapes report", false)
	if err != nil {
		return out, fmt.Errorf("dry-run %s half, run %s, line shapes-report: %w", half, shape, err)
	}
	var run *shapeRun
	var of shapeResult
	for _, s := range sum.Shapes {
		if s.Name != shape || s.Case != shapeShared {
			continue
		}
		of = s
		for i := range s.Runs {
			if s.Runs[i].Counted && !s.Runs[i].Void && !s.Runs[i].Late && s.Runs[i].Pending == "" {
				run = &s.Runs[i]
			}
		}
	}
	if run == nil {
		return out, fmt.Errorf("dry-run %s half, run %s, line counted: %s holds no counted run of that shape", half, shape, file)
	}
	dir := run.Dir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(file), dir)
	}
	rep, _, err := readStepFile[report](filepath.Join(dir, reportFile), "dry-run "+half+" half's run", "a judge report", false)
	if err != nil {
		return out, fmt.Errorf("dry-run %s half, run %s (%s), line report.json: %w", half, shape, dir, err)
	}
	refuse := func(id, why string) (campaignDegraded, error) {
		return out, fmt.Errorf("dry-run %s half, run %s (%s), line %s: %s", half, shape, dir, id, why)
	}
	if why := of.stepsNotShown(); why != "" {
		return refuse("planned_records", "the half is not complete: "+why)
	}
	if err := checkDryRunInstances(file, sum); err != nil {
		return refuse("instances-after", err.Error())
	}
	for _, minute := range run.ScheduleOver {
		if minute.Share > 1.05 {
			return refuse("schedule."+minute.Source, minute.text())
		}
	}
	for _, minute := range scheduleOverMinutes(rep.Run.Schedule, nil) {
		return refuse("schedule."+minute.Source, minute.text())
	}
	required := []string{measureDBCPUP95, measureDBCPUMax, "family.search.read.p95", "family.search.read.p99", "family.search.read.5xx_rate",
		measureVoidDiskWriteLimit, measureVoidSearchColdGraph, measureVoidGraphNotWalkable, measureVoidVectors,
		"void.embed.query.p50", "void.embed.query.p95", "void.embed.query.p99", measureVoidServerMetrics}
	held := map[string]bool{}
	pods := 0
	for _, m := range rep.Measures {
		held[m.ID] = true
		if strings.HasPrefix(m.ID, "schedule.") && strings.HasSuffix(m.ID, ".over") && m.Value != nil && *m.Value > 1.05 {
			return refuse(m.ID, m.Reason)
		}
		if strings.HasPrefix(m.ID, "route.") && strings.Contains(m.ID, ".degraded.") && (m.State != measurePass || m.Value == nil) {
			return refuse(m.ID, "the degraded count is missing")
		}
		if strings.HasPrefix(m.ID, "void.dispatch.") && strings.HasSuffix(m.ID, ".cpu_p95") {
			pods++
		}
		decides := m.ID == measureDBCPUP95 || m.ID == measureDBCPUMax || m.Gated && isSearchLine(m.ID)
		if strings.HasPrefix(m.ID, shapeVoidPrefix) {
			if m.State != measurePass {
				return refuse(m.ID, string(m.State)+": "+m.Reason)
			}
		} else if decides && m.State != measurePass && m.State != measureFail {
			return refuse(m.ID, string(m.State)+": "+m.Reason)
		}
	}
	for _, id := range required {
		if !held[id] {
			return refuse(id, "the reading is missing")
		}
	}
	if pods == 0 {
		return refuse("void.dispatch.*.cpu_p95", "no Dispatch server's CPU reading is present")
	}
	routes, err := degradedRoutes(&campaignJob{Name: half + "/" + shape + "/" + filepath.Base(dir), Dir: dir})
	if err != nil {
		return refuse("route.*.degraded.*", err.Error())
	}
	searchRoutes := 0
	for _, m := range rep.Measures {
		rest, route := strings.CutPrefix(m.ID, "route.")
		key, p99 := strings.CutSuffix(rest, ".p99")
		if !route || !p99 || !isSearchLine(m.ID) || !m.Gated {
			continue
		}
		searchRoutes++
		stats := []string{"route." + key + ".p95", "route." + key + ".5xx_rate", fmt.Sprintf(measureVoidRequestLinesFormat, key)}
		for _, class := range searchClasses {
			stats = append(stats, "route."+key+".degraded."+class)
		}
		for _, id := range stats {
			if !held[id] {
				return refuse(id, "the reading is missing")
			}
		}
		if m.Basis == nil || m.Basis.Total <= 0 {
			return refuse(m.ID, "no count of the route's answers")
		}
	}
	if searchRoutes == 0 {
		return refuse("route.*.p99", "no search route's deciding reading is present")
	}
	out.Routes = routes
	if err := out.check(filepath.Join(dir, reportFile)); err != nil {
		return refuse("route.*.degraded.*", err.Error())
	}
	return out, nil
}

// checkRehearsalReport takes the report in the form of the commit that ran the rehearsal, whichever that was. Whether its
// run was good enough is a person's reading, so the start prints which run and which file it was given.
func (c *campaign) checkRehearsalReport(file string) error {
	if file == "" {
		return errors.New("-rehearsal-report SHAPES_JSON is missing: the rehearsal's shapes report, which seed-shared and every counted campaign start with")
	}
	sum, _, err := readStepFile[shapesSummary](file, "rehearsal's report", "a shapes report", false)
	if err != nil {
		return fmt.Errorf("-rehearsal-report: %w", err)
	}
	if sum.Rehearsal == "" {
		return fmt.Errorf("-rehearsal-report %s is the report of no rehearsal", file)
	}
	digest, err := sha256File(file)
	if err != nil {
		return err
	}
	judged := false
	for _, shape := range sum.Shapes {
		for _, run := range shape.Runs {
			if run.Late {
				continue
			}
			judged = true
			c.say("the rehearsal's run %s of %s, server commit %s, harness commit %s, is in the report %s, SHA-256 %s", filepath.Base(run.Dir), shape.Name,
				cmp.Or(run.Record.ServerCommit, "absent"), cmp.Or(run.Record.HarnessCommit, "absent"), file, digest)
		}
	}
	if !judged {
		return fmt.Errorf("-rehearsal-report %s holds no judged run", file)
	}
	return nil
}

func checkDryRunInstances(file string, sum shapesSummary) error {
	path := filepath.Join(filepath.Dir(file), "instances-after.json")
	after, _, err := readStepFile[campaignInstancesAfter](path, "final scratch instances", "a completed campaign listing", false)
	if err != nil {
		return err
	}
	if after.Unmeasured != "" || after.ListedAt.IsZero() || after.LastInstanceStepAt.IsZero() || after.CampaignInstances == nil {
		return fmt.Errorf("%s is unmeasured or incomplete: %s", path, cmp.Or(after.Unmeasured, "no completed final listing"))
	}
	last := after.LastInstanceStepAt
	for _, shape := range sum.Shapes {
		for _, run := range shape.Runs {
			dir := run.Dir
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(filepath.Dir(file), dir)
			}
			rep, found, err := readStepFile[report](filepath.Join(dir, reportFile), "run's window end", "a judge report", true)
			if err != nil {
				return err
			}
			if found {
				last = maxTime(last, rep.Run.Window.To)
			}
		}
	}
	if after.ListedAt.Before(last) {
		return fmt.Errorf("%s was listed at %s, before the last run or instance step ended at %s", path, stampUTC(after.ListedAt), stampUTC(last))
	}
	if len(after.CampaignInstances) > 0 {
		var names []string
		for _, inst := range after.CampaignInstances {
			names = append(names, fmt.Sprintf("%s (delete time %s)", inst.Name, cmp.Or(inst.DeleteAfter, "absent")))
		}
		return fmt.Errorf("%s still lists this campaign's scratch instances: %s; resume the campaign after that time to list again", path, strings.Join(names, ", "))
	}
	if !after.Completed {
		return fmt.Errorf("%s is incomplete: no completed final listing", path)
	}
	return nil
}

func snapshotCampaignDryRunHalf(source, dir string) (string, error) {
	sum, _, err := readStepFile[shapesSummary](source, "dry-run half", "a shapes report", false)
	if err != nil {
		return "", err
	}
	for i := range sum.Shapes {
		for k := range sum.Shapes[i].Runs {
			run := &sum.Shapes[i].Runs[k]
			if !run.Counted || run.Void || run.Late || run.Pending != "" {
				continue
			}
			from := run.Dir
			if !filepath.IsAbs(from) {
				from = filepath.Join(filepath.Dir(source), from)
			}
			b, err := os.ReadFile(filepath.Join(from, reportFile))
			if err != nil {
				return "", err
			}
			kept := filepath.Join(dir, fmt.Sprintf("shape-%d-run-%d", i, k))
			if err := os.MkdirAll(kept, 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(kept, reportFile), b, 0o644); err != nil {
				return "", err
			}
			run.Dir = kept
		}
	}
	file := filepath.Join(dir, shapesReportFile)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(source), "instances-after.json"))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "instances-after.json"), b, 0o644); err != nil {
		return "", err
	}
	return file, writeIndentedJSON(file, sum)
}

func (e campaignDegradedCause) spendsP99() bool {
	return e.Count*100 >= e.Answers
}

func (e campaignDegradedCause) posted() campaignDegradedCause {
	e.Share, e.Outside, e.SpendsP99 = float64(e.Count)/float64(e.Answers), campaignOutsideCause(e.Cause), e.spendsP99()
	return e
}

func (e campaignDegradedCause) String() string {
	s := fmt.Sprintf("%s %.2f%% (%d of %d)", e.Cause, 100*float64(e.Count)/float64(e.Answers), e.Count, e.Answers)
	if outside := campaignOutsideCause(e.Cause); outside != "" {
		s += ", outside the shape: " + outside
		if e.spendsP99() {
			s += ", which alone spends the route's p99 budget"
		}
	}
	return s
}

func (d campaignDegraded) check(file string) error {
	for _, r := range d.Routes {
		for _, e := range r.Causes {
			if r.Route == "" || e.Cause == "" || e.Answers <= 0 || e.Count < 0 || e.Count > e.Answers {
				return fmt.Errorf("%s gives the route %q's cause %q %d of %d answers, not a count from 0 to the route's answers, above 0",
					file, r.Route, e.Cause, e.Count, e.Answers)
			}
		}
	}
	return nil
}

func (d campaignDegraded) outside() []string {
	var out []string
	for _, r := range d.Routes {
		for _, e := range r.Causes {
			if campaignOutsideCause(e.Cause) != "" && e.spendsP99() {
				out = append(out, fmt.Sprintf("line route.%s.degraded.%s: %s, in dry-run half/run %s", r.Route, e.Cause, e, e.Run))
			}
		}
	}
	return out
}

func degradedRoutes(j *campaignJob) ([]campaignDegradedRoute, error) {
	rep, _, err := readStepFile[report](filepath.Join(j.Dir, reportFile), "report", "a judge report", true)
	if err != nil {
		return nil, err
	}
	answers := map[string]int64{}
	for _, m := range rep.Measures {
		rest, isRoute := strings.CutPrefix(m.ID, "route.")
		if route, ok := strings.CutSuffix(rest, ".p99"); isRoute && ok && m.Basis != nil && m.Basis.Total > 0 {
			answers[route] = m.Basis.Total
		}
	}
	var out []campaignDegradedRoute
	for _, m := range rep.Measures {
		rest, isRoute := strings.CutPrefix(m.ID, "route.")
		route, cause, isCount := strings.Cut(rest, ".degraded.")
		if !isRoute || !isCount || m.Value == nil || answers[route] == 0 {
			continue
		}
		i := slices.IndexFunc(out, func(r campaignDegradedRoute) bool { return r.Route == route })
		if i < 0 {
			out, i = append(out, campaignDegradedRoute{Route: route}), len(out)
		}
		out[i].Causes = append(out[i].Causes, campaignDegradedCause{Cause: cause, Count: int64(*m.Value), Answers: answers[route], Run: j.Name}.posted())
	}
	return out, nil
}

func (c *campaign) postDegraded(j *campaignJob) error {
	routes, err := degradedRoutes(j)
	if err != nil || len(routes) == 0 {
		return err
	}
	out := c.path(campaignDegradedFile)
	posted, _, err := readStepFile[campaignDegraded](out, "degraded causes", "a degraded-causes.json", true)
	if err != nil {
		return err
	}
	for _, r := range routes {
		i := slices.IndexFunc(posted.Routes, func(p campaignDegradedRoute) bool { return p.Route == r.Route })
		if i < 0 {
			posted.Routes, i = append(posted.Routes, campaignDegradedRoute{Route: r.Route}), len(posted.Routes)
		}
		p := &posted.Routes[i]
		parts := make([]string, len(r.Causes))
		for n, e := range r.Causes {
			switch k := slices.IndexFunc(p.Causes, func(q campaignDegradedCause) bool { return q.Cause == e.Cause }); {
			case k < 0:
				p.Causes = append(p.Causes, e)
			case e.Count*p.Causes[k].Answers > p.Causes[k].Count*e.Answers:
				p.Causes[k] = e
			}
			parts[n] = e.String()
		}
		c.say("the dry run's run %s: %s's answers marked degraded, by class and cause: %s", j.Name, r.Route, strings.Join(parts, "; "))
	}
	if err := writeIndentedJSON(out, posted); err != nil {
		return err
	}
	c.say("each search route's largest share of each cause is in %s; a counted campaign reads seed-shared's own report", out)
	if spent := posted.outside(); len(spent) > 0 {
		c.say("FOR THE DATABASE OWNER: a campaign starts no run until the database owner rules (-resume -degraded-ruling REFERENCE) on %s", strings.Join(spent, "; "))
	}
	return nil
}

type campaignStep struct {
	Step      string `json:"step"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
}

func readCampaignSteps(file string) ([]campaignStep, error) {
	rec, _, err := readStepFile[struct {
		Steps []campaignStep `json:"steps"`
	}](file, "record", "a copy's record", false)
	if err != nil {
		return nil, err
	}
	if len(rec.Steps) == 0 {
		return nil, fmt.Errorf("%s times no step: give a record whose steps each name the step with its start and its end, {\"steps\": [{\"step\", \"started_at\", \"ended_at\"}]}, as prepare.json's steps do", file)
	}
	for _, s := range rec.Steps {
		_, started := time.Parse(time.RFC3339, s.StartedAt)
		_, ended := time.Parse(time.RFC3339, s.EndedAt)
		if s.Step == "" || started != nil || ended != nil {
			return nil, fmt.Errorf("%s times the step %q from %q to %q, not a named step's RFC 3339 start and end", file, s.Step, s.StartedAt, s.EndedAt)
		}
	}
	return rec.Steps, nil
}

func stepsText(steps []campaignStep) string {
	parts := make([]string, len(steps))
	for i, s := range steps {
		parts[i] = fmt.Sprintf("%s %s to %s", s.Step, s.StartedAt, s.EndedAt)
	}
	return strings.Join(parts, "; ")
}

type campaignWindowQuestion struct {
	At           time.Time      `json:"at"`
	Dump         int            `json:"dump"`
	Shape        string         `json:"shape"`
	Question     string         `json:"question"`
	DryRunFrom   string         `json:"dry_run_from"`
	DryRun       []campaignStep `json:"dry_run_steps"`
	TenTimesFrom string         `json:"ten_times_from"`
	TenTimes     []campaignStep `json:"ten_times_steps"`
}

func (c *campaign) askWindow(d *campaignDump, shape, question string) error {
	prepared := ""
	for k := d.Index - 1; k >= 0 && prepared == ""; k-- {
		for _, cp := range c.st.Dumps[k].Copies {
			if j := c.job(cp.Job); cp.Key == tableCopyPrepared && j != nil && j.Fetched {
				prepared = filepath.Join(j.Dir, campaignLastFile[j.Role])
			}
		}
	}
	q := campaignWindowQuestion{At: c.now(), Dump: d.Index, Shape: shape, Question: question,
		DryRunFrom: cmp.Or(c.st.Config.DryRunSteps, prepared), TenTimesFrom: cmp.Or(c.st.Config.TenTimesSteps, prepared)}
	if q.DryRunFrom == "" || q.TenTimesFrom == "" {
		return fmt.Errorf("the question for the window's ruling (%s) has no copy at ten times whose record times its steps: give -ten-times-steps", question)
	}
	var err error
	if q.DryRun, err = readCampaignSteps(q.DryRunFrom); err != nil {
		return err
	}
	if q.TenTimes, err = readCampaignSteps(q.TenTimesFrom); err != nil {
		return err
	}
	c.st.WindowQuestions = append(c.st.WindowQuestions, q)
	c.say("FOR THE WINDOW'S RULING: %s. Its basis, each step's start and end: the dry run's at multiple 1 (%s): %s; at ten times (%s): %s",
		question, q.DryRunFrom, stepsText(q.DryRun), q.TenTimesFrom, stepsText(q.TenTimes))
	return nil
}

func (c *campaign) judge(ctx context.Context, j *campaignJob) error {
	cfg := c.st.Config
	inst, err := readCampaignInstance(j.Dir)
	if err != nil {
		return fmt.Errorf("the run %s: %w", j.Name, err)
	}
	shape, err := c.shapeOf(j.Shape)
	if err != nil {
		return err
	}
	if err := c.recordNeighbourHours(ctx, j); err != nil {
		return err
	}
	c.readLeftWarmup(ctx, j)
	from, to := stampUTC(j.CreatedAt.Add(-time.Minute)), stampUTC(c.now())
	if err := c.checkRunTopUp(j); err != nil {
		return err
	}
	if err := c.checkRunSearchProfile(j); err != nil {
		return err
	}
	if err := c.checkRunEditDocuments(j); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(j.Dir, judgeInputFile)); err == nil {
		vcpus, ok := tierVCPUs(inst.Tier)
		if !ok {
			return fmt.Errorf("the run %s's instance %s is on tier %q, whose vCPUs the campaign cannot read", j.Name, inst.Name, inst.Tier)
		}
		number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
		args := []string{"judge", "-step", j.Dir, "-job", j.Name, "-namespace", cfg.Namespace, "-project", cfg.Project, "-view", cfg.LogView, "-run", j.Name,
			"-instance", inst.Name, "-vcpus", strconv.Itoa(vcpus), "-from", from, "-to", to,
			"-read-limit-iops", number(shape.ReadLimitIOPS), "-read-limit-mibps", number(shape.ReadLimitMiBps),
			"-write-limit-iops", number(shape.WriteLimitIOPS), "-write-limit-mibps", number(shape.WriteLimitMiBps)}
		if cfg.Floors == floorsTenfold {
			args = append(args, "-floors", floorsTenfold)
		}
		if cfg.SessionSpread != "" {
			args = append(args, "-"+sessionSpreadFlag, cfg.SessionSpread)
		}
		if cfg.SessionsFloor > 0 {
			args = append(args, "-"+sessionsFloorFlag, strconv.Itoa(cfg.SessionsFloor))
		}
		if cfg.BusiestSessionLimit > 0 {
			args = append(args, "-"+busiestSessionLimitFlag, number(cfg.BusiestSessionLimit))
		}
		if j.Kind != shapeKindControl {
			args = append(args, "-named-changes", cfg.NamedChanges, "-repo", cfg.Repo, "-degraded-marks-proven")
		}
		code, err := c.tools.Loadgen(ctx, args)
		if err != nil {
			return fmt.Errorf("judge -job %s: %w", j.Name, err)
		}
		if code != 0 && code != 1 && code != 2 {
			return fmt.Errorf("judge -job %s exited %d, judging nothing", j.Name, code)
		}
		times := []string{"search-times", "-step", j.Dir, "-project", cfg.Project, "-view", cfg.LogView, "-namespace", cfg.Namespace, "-pod-prefix", j.Name + "-"}
		code, err = c.tools.Loadgen(ctx, times)
		if err := commandFailed("search-times of "+j.Name, code, err); err != nil {
			c.say("the run %s has no %s, which no verdict reads: %v. Cloud Logging keeps its lines for 30 days: loadgen %s", j.Name, searchTimesFile, err, strings.Join(times, " "))
		}
	}
	if _, err := os.Stat(filepath.Join(j.Dir, shapeNeighbourFile)); err == nil {
		read := []string{"neighbour-cpu", "-neighbour", filepath.Join(j.Dir, shapeNeighbourFile), "-project", cfg.Project,
			"-instance", inst.Name, "-out", filepath.Join(j.Dir, neighbourCPUFileName)}
		code, err := c.tools.Loadgen(ctx, read)
		if err := commandFailed("neighbour-cpu of "+j.Name, code, err); err != nil {
			c.say("the run %s has no %s, which no verdict reads: %v. Cloud Monitoring keeps the window for 6 weeks: loadgen %s", j.Name, neighbourCPUFileName, err, strings.Join(read, " "))
		}
	}
	c.readConnectionMemory(ctx, j, inst.Name)
	code, err := c.tools.Loadgen(ctx, append([]string{"shape-price", "-catalog", c.st.Catalog.File, "-instance", filepath.Join(j.Dir, shapeInstanceFile)},
		append(c.priceReadings(j.Dir, shape), "-out", filepath.Join(j.Dir, shapePriceFile))...))
	if err := commandFailed("shape-price of "+j.Name, code, err); err != nil {
		return err
	}
	c.madeReadings(j.Name)
	return c.recordRun(j)
}

func (c *campaign) priceReadings(dir string, shape tableShape) []string {
	rep, _, _ := readStepFile[struct {
		Measures []campaignLine `json:"measures"`
	}](filepath.Join(dir, reportFile), "report", "a judge report", true)
	value := func(id string) (float64, bool) {
		i := slices.IndexFunc(rep.Measures, func(m campaignLine) bool { return m.ID == id })
		if i < 0 || rep.Measures[i].Value == nil {
			return 0, false
		}
		return *rep.Measures[i].Value, true
	}
	disk := shape.StorageGB
	if gib, ok := value(measureDiskTenfoldGiB); ok {
		disk = int64(math.Ceil(gib))
	}
	args := []string{"-disk-gb", strconv.FormatInt(disk, 10)}
	if shape.DiskType != tableDiskHyperdisk {
		return args
	}
	readOps, ok1 := value(measureDiskReadIOPS + ".max_1m")
	writeOps, ok2 := value(measureDiskWriteIOPS + ".max_1m")
	readBytes, ok3 := value(measureDiskReadBytes + ".max_1m")
	writeBytes, ok4 := value(measureDiskWriteBytes + ".max_1m")
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return args
	}
	number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return append(args, "-peak-iops", number(readOps+writeOps), "-peak-mibps", number((readBytes+writeBytes)/(1<<20)))
}

func (c *campaign) recordRun(j *campaignJob) error {
	path := filepath.Join(j.Dir, shapeRunRecordFile)
	from := path
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && j.Measured {
		from = filepath.Join(j.Dir, campaignMeasuredFile)
	}
	rec, _, err := readStepFile[map[string]json.RawMessage](from, "run record", "a run record", false)
	if err != nil {
		return err
	}
	rep, _, err := readStepFile[report](filepath.Join(j.Dir, reportFile), "report", "a judge report", true)
	if err != nil {
		return err
	}
	fleet := c.table.Fleet
	if j.Fleet == fleet.Larger.Name {
		fleet = *fleet.Larger
	}
	shape, err := c.shapeOf(j.Shape)
	if err != nil {
		return err
	}
	servers := map[string]any{"name": fleet.Name, "args": shape.fleetOf(fleet).Args}
	if len(fleet.Differences) > 0 {
		servers["differences"] = fleet.Differences
	}
	fields := map[string]any{"server_commit": rep.Run.ServerCommit, "harness_commit": rep.Run.HarnessCommit,
		"harness_image_ref": rep.Run.HarnessImageRef, "harness_identity_unread": rep.Run.HarnessIdentityUnread,
		"fleet": servers, "layout": shape.Layout}
	if j.PrewarmSessions != nil {
		fields["prewarm_sessions"] = j.PrewarmSessions
	}
	if j.Step4 != nil {
		fields["step_4_plan"] = j.Step4
	}
	if j.Store != nil {
		fields["hub_store"] = j.Store
	}
	if j.Warmup != nil {
		fields["warmup"] = j.Warmup
	}
	if j.Kind == shapeKindControl {
		fields["base_commit"], fields["base_merge_base"] = c.st.Config.BaseCommit, c.st.Checks.BaseMergeBase
	}
	for field, v := range fields {
		if held, ok := rec[field]; !strings.HasPrefix(field, "harness_") && ok && string(held) != `""` && string(held) != "null" {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		rec[field] = b
	}
	taken, _, err := readStepFile[struct {
		ProductionEnv map[string]struct {
			Value string `json:"value"`
			Set   bool   `json:"set"`
			Why   string `json:"why"`
		} `json:"production_env"`
		IndexUpkeep json.RawMessage `json:"index_upkeep"`
	}](filepath.Join(j.Dir, shapeRecordFile), "shape record", "a shape record", true)
	if err != nil {
		return err
	}
	if len(taken.IndexUpkeep) > 0 && string(taken.IndexUpkeep) != "null" {
		rec["index_upkeep"] = taken.IndexUpkeep
	}
	if j.Settings != nil {
		settings := slices.Clone(j.Settings)
		for i, s := range settings {
			if e, ok := taken.ProductionEnv[s.Name]; ok {
				set := e.Set
				settings[i].Value, settings[i].Set, settings[i].Why = e.Value, &set, e.Why
			}
		}
		b, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		rec["production_settings"] = b
	}
	return writeIndentedJSON(path, rec)
}

func (c *campaign) shapeOf(name string) (tableShape, error) {
	if s, ok := c.table.shape(name); ok {
		return s, nil
	}
	if s, ok := c.table.ladderRun(name); ok {
		return s, nil
	}
	return tableShape{}, fmt.Errorf("the shape table holds no shape %s", name)
}

const campaignPrewarmRateFile = "prewarm-rate.json"

func (c *campaign) prewarmRate(shape string) float64 {
	for _, j := range slices.Backward(c.st.Jobs) {
		if j.Role != campaignRoleShape || j.Shape != shape || j.Kind == shapeKindControl || !j.Fetched {
			continue
		}
		rec, found, err := readStepFile[struct {
			RateBytesPerS *float64 `json:"rate_bytes_per_s"`
		}](filepath.Join(j.Dir, campaignPrewarmRateFile), "prewarm", "a prewarm-rate output", true)
		if err == nil && found && rec.RateBytesPerS != nil && *rec.RateBytesPerS > 0 {
			return *rec.RateBytesPerS
		}
	}
	return c.st.Config.ColdReadRate.of(shape)
}

func (c *campaign) plannedPrewarm(shape string) time.Duration {
	return time.Duration(c.st.Config.ScopeBytes.of(shape) / c.prewarmRate(shape) * float64(time.Second))
}

type campaignCopyStop struct {
	Copy   string   `json:"copy"`
	Shapes []string `json:"shapes"`
	Reason string   `json:"reason"`
}

type campaignOwedEntry struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	WaitingSince time.Time    `json:"waiting_since"`
	HeldRuling   string       `json:"held_ruling"`
	Reason       string       `json:"reason"`
	Dir          string       `json:"dir"`
	Steps        []string     `json:"steps"`
}

type campaignReport struct {
	Named           *string  `json:"named"`
	Provisional     *string  `json:"provisional"`
	CampaignStopped *string  `json:"campaign_stopped"`
	TakeAgain       *string  `json:"take_again"`
	Rerun           []string `json:"rerun"`
	SecondRuns      []string `json:"second_runs"`
	SecondRunAsked  []string `json:"second_run_asked"`
	Cases           []struct {
		Case        shapeCase `json:"case"`
		Named       *string   `json:"named"`
		WhyNone     *string   `json:"why_none"`
		LadderNext  bool      `json:"ladder_next"`
		LadderName  *string   `json:"ladder_name"`
		NoCandidate bool      `json:"no_candidate"`
		StoppedOut  []string  `json:"stopped_out"`
		Blocked     *string   `json:"blocked"`
	} `json:"cases"`
	NextDump        []campaignOwedEntry `json:"next_dump"`
	CopiesStopped   []campaignCopyStop  `json:"copies_stopped"`
	CopiesHeldCheck []campaignCopyStop  `json:"copies_held_check"`
	NextDumpRoutes  []struct {
		Shape    string `json:"shape"`
		DiskType string `json:"disk_type"`
	} `json:"next_dump_routes"`
	Shapes []struct {
		Name     string `json:"name"`
		Stopped  string `json:"stopped"`
		Held     bool   `json:"held"`
		Eligible bool   `json:"eligible"`
		Out      bool   `json:"out"`
		Runs     []struct {
			Dir       string `json:"dir"`
			Pending   string `json:"pending"`
			Counted   bool   `json:"counted"`
			Void      bool   `json:"void"`
			VoidClass string `json:"void_class"`
			Late      bool   `json:"late"`
			NextDump  bool   `json:"next_dump"`
		} `json:"runs"`
	} `json:"shapes"`
}

// needsNoRun is whether a shape is out of its case or holds every passing run that it needs, or in a dry
// run has its one run.
func (r *campaignReport) needsNoRun(shape string, dryRun bool) bool {
	for _, s := range r.Shapes {
		if s.Name != shape {
			continue
		}
		if s.Out || s.Eligible {
			return true
		}
		for _, run := range s.Runs {
			if dryRun && run.Counted && !run.Void && !run.Late && run.Pending == "" {
				return true
			}
		}
	}
	return false
}

func (r *campaignReport) void(dir string) bool {
	for _, s := range r.Shapes {
		for _, run := range s.Runs {
			if run.Dir == dir && run.Void {
				return true
			}
		}
	}
	return false
}

func (r *campaignReport) heldShapes() []string {
	if r == nil {
		return nil
	}
	var out []string
	for _, s := range r.Shapes {
		if s.Held {
			out = append(out, s.Name)
		}
	}
	return out
}

func (c *campaign) latestReport() (*campaignReport, error) {
	if len(c.st.Reports) == 0 {
		return nil, nil
	}
	rep, _, err := readStepFile[campaignReport](filepath.Join(c.st.Reports[len(c.st.Reports)-1], shapesReportFile), "report", "a shapes-report output", false)
	return &rep, err
}

func (c *campaign) lateAtStart(j *campaignJob) bool {
	rec, found, err := readStepFile[struct {
		Late *struct {
			Cause string `json:"cause"`
		} `json:"late"`
	}](filepath.Join(j.Dir, shapeRecordFile), "shape record", "a shape.json", true)
	return err == nil && found && rec.Late != nil && rec.Late.Cause != ""
}

func (c *campaign) report(ctx context.Context) (string, error) {
	out := c.path("reports", strconv.Itoa(len(c.st.Reports)+1))
	for {
		if err := os.RemoveAll(out); err != nil {
			return "", err
		}
		args := []string{"shapes-report", "-out", out, "-table", c.st.Config.Table}
		judged := map[string]bool{}
		for _, j := range c.st.Jobs {
			if j.Role == campaignRoleShape && j.Judged {
				args = append(args, "-run", fmt.Sprintf("%s:%s:%s", j.Shape, j.Case, j.Dir))
				judged[j.Shape] = true
				if !j.Fetched {
					args = append(args, "-running", j.Dir)
				}
				if c.st.Config.DryRun {
					args = append(args, "-planned-records", j.Dir+"="+strings.Join(plannedRecords(j), ","))
				}
				if j.State == jobFailed && !c.lateAtStart(j) {
					args = append(args, "-job-ended", j.Dir+"="+cmp.Or(j.Failure, "its Job failed"))
				}
			}
		}
		if len(judged) == 0 {
			c.stopFailures(campaignReport{})
			c.announceStops(campaignReport{})
			return "", c.save()
		}
		if c.st.AloneExtra != "" {
			args = append(args, "-alone-extra", c.st.AloneExtra)
		}
		args = append(args, c.diedCopies()...)
		for _, r := range c.st.HeldRulings {
			args = append(args, "-held-ruling", r)
		}
		for _, r := range c.st.WindowRulings {
			args = append(args, "-window-ruling", r)
		}
		for _, r := range c.st.StopResolutions {
			args = append(args, "-stop-resolution", r)
		}
		for _, r := range c.st.CaseNone {
			args = append(args, "-case-none", r)
		}
		if c.st.Taken != "" {
			args = append(args, "-taken", c.st.Taken)
		}
		if c.st.Config.DryRun {
			args = append(args, "-recall-not-gating")
		} else {
			args = append(args, "-sql-proxy-version", c.st.Config.SQLProxy.Version)
		}
		if r := c.st.Config.Rehearsal; r != "" {
			args = append(args, "-rehearsal", r)
		}
		if file := c.st.Config.Schedule; file != "" {
			args = append(args, "-schedule", file, "-schedule-start-minute", strconv.Itoa(c.st.Config.ScheduleStart))
		}
		for _, name := range c.awaited(judged) {
			args = append(args, "-awaited", name)
		}
		for _, name := range slices.Sorted(maps.Keys(c.st.FailureStops)) {
			if judged[name] {
				args = append(args, "-stopped", name+"="+c.st.FailureStops[name])
			}
		}
		for _, name := range c.st.SecondRun {
			if judged[name] {
				args = append(args, "-second-run", name)
			}
		}
		for _, j := range c.st.Jobs {
			if (j.Role == campaignRolePrepare && j.Copy == tableCopyPrepared || j.Role == campaignRoleDerive) && j.Fetched && j.State == jobSucceeded {
				args = append(args, "-"+map[string]string{campaignRolePrepare: "prepared", campaignRoleDerive: "derived"}[j.Role], filepath.Join(j.Dir, campaignLastFile[j.Role]))
			}
		}
		for _, d := range c.st.Dumps {
			for _, cp := range d.Copies {
				rc := cp.Recall
				if rc == nil {
					continue
				}
				if checked := c.checkedCopy(d, cp); checked != cp && cp.Instance != "" {
					args = append(args, "-clone-of", cp.Instance+"="+checked.Instance)
				}
				for _, a := range rc.Attempts {
					if host := c.job(a.Host); rc.File != "" && (rc.File == a.Record || filepath.Dir(rc.File) == c.path("runs", a.Job)) && host.Judged {
						args = append(args, "-recall", cp.Instance+"="+rc.File)
					}
				}
				if rc.HostLost != "" && slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
					serving, _ := c.copyOf(d, j.Shape)
					return j.Role == campaignRoleShape && j.Dump == d.Index && j.Judged && serving == cp
				}) {
					args = append(args, "-host-lost", cp.Instance+"@"+stampUTC(d.Snapshot))
				}
			}
		}
		for _, w := range c.st.Waves {
			args = append(args, "-plan", w.Plan)
		}
		code, err := c.tools.Loadgen(ctx, args)
		if err != nil {
			return "", fmt.Errorf("shapes-report: %w", err)
		}
		if _, statErr := os.Stat(filepath.Join(out, shapesReportFile)); code > 1 || statErr != nil {
			return "", fmt.Errorf("shapes-report exited %d and wrote no %s: its refusal is above", code, shapesReportFile)
		}
		rep, _, err := readStepFile[campaignReport](filepath.Join(out, shapesReportFile), "report", "a shapes-report output", false)
		if err != nil {
			return "", err
		}
		if !c.stopFailures(rep) {
			c.announceStops(rep)
			return out, nil
		}
		if err := c.save(); err != nil {
			return "", err
		}
	}
}

// awaited gives, as shapes-report's -awaited takes them, the shapes with no judged run whose run is
// still to come or, after a Job that failed, to be made again.
func (c *campaign) awaited(judged map[string]bool) []string {
	var out []string
	for _, j := range c.st.Jobs {
		if name := j.Shape + "=" + string(j.Case); j.Role == campaignRoleShape && !j.Kind.control() && !judged[j.Shape] && c.st.FailureStops[j.Shape] == "" &&
			(!j.Decided || j.State == jobFailed) && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func (c *campaign) stopFailures(rep campaignReport) bool {
	runOf := map[string]struct{ void, cpu bool }{}
	for _, s := range rep.Shapes {
		for _, r := range s.Runs {
			if r.Late || r.NextDump {
				continue
			}
			runOf[r.Dir] = struct{ void, cpu bool }{r.Void, r.VoidClass == voidServerCPU}
		}
	}
	type outcome struct {
		why    string
		failed bool
	}
	stopped := false
	prev := map[string]outcome{}
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || j.Kind.control() || c.st.FailureStops[j.Shape] != "" {
			continue
		}
		var now outcome
		switch r, judged := runOf[j.Dir]; {
		case j.State == jobFailed && !j.Measured:
			now = outcome{why: fmt.Sprintf("its Job %s failed (%s)", j.Name, cmp.Or(j.Failure, "no reason given")), failed: true}
		case !judged:
			continue
		case r.void && !r.cpu:
			now = outcome{why: fmt.Sprintf("its run %s was void", j.Name)}
		}
		if before := prev[j.Shape]; now.why != "" && before.why != "" && (now.failed || before.failed) {
			c.st.FailureStops[j.Shape] = fmt.Sprintf("two runs in a row came to nothing: %s, then %s", before.why, now.why)
			stopped = true
		}
		prev[j.Shape] = now
	}
	return stopped
}

func (c *campaign) announceStops(rep campaignReport) {
	stops := map[string]string{}
	for _, s := range rep.Shapes {
		if s.Stopped != "" {
			stops[s.Name] = s.Stopped
		}
	}
	maps.Copy(stops, c.st.FailureStops)
	for _, name := range slices.Sorted(maps.Keys(stops)) {
		if slices.ContainsFunc(c.st.Stops, func(s campaignStop) bool { return s.Shape == name }) {
			continue
		}
		c.st.Stops = append(c.st.Stops, campaignStop{At: c.now(), Shape: name, Reason: stops[name]})
		c.say("STOP, tell the architect: the shape %s runs no more: %s", name, stops[name])
	}
	for _, held := range []bool{false, true} {
		for _, cs := range map[bool][]campaignCopyStop{false: rep.CopiesStopped, true: rep.CopiesHeldCheck}[held] {
			head := fmt.Sprintf("the recall check of the copy %s %s", cs.Copy,
				map[bool]string{false: "passed on neither of two dumps in a row", true: "holds its runs for the architect"}[held])
			if slices.ContainsFunc(c.st.Stops, func(s campaignStop) bool { return strings.HasPrefix(s.Reason, head) }) {
				continue
			}
			why := fmt.Sprintf("%s, so %s run no more: %s", head, strings.Join(cs.Shapes, ", "), cs.Reason)
			c.st.Stops = append(c.st.Stops, campaignStop{At: c.now(), Copy: cs.Copy, Reason: why})
			c.say("STOP, tell the architect, for the meaning store's architect: %s", why)
		}
	}
}

// nextWave saves a wave's decision in one save with its queued runs: a decision alone in the state would
// read, on a resume, as a wave whose runs were made. No Job is made before that save.
func (c *campaign) nextWave(ctx context.Context, d *campaignDump) error {
	rep, err := c.latestReport()
	if err != nil {
		return err
	}
	dumpStart := c.dumpStart(d)
	runs, outcome, done := c.decide(rep, d, dumpStart)
	for i := range c.st.WordRuns {
		c.st.WordRuns[i].Decided = true
	}
	if runs == nil && outcome == nil && done == "" {
		if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return !j.Fetched && j.State != jobLate }) {
			return fmt.Errorf("%w: %s", errCampaignWaits, c.waitsFor(d))
		}
		return nil
	}
	decision := campaignDecision{At: c.now(), Dump: d.Index, Runs: runs, Done: done, Ends: outcome}
	if len(c.st.Reports) > 0 {
		decision.Report = c.st.Reports[len(c.st.Reports)-1]
	}
	switch {
	case outcome != nil:
		c.st.Decisions = append(c.st.Decisions, decision)
		return c.end(*outcome)
	case done != "":
		c.st.Decisions = append(c.st.Decisions, decision)
		d.Done = done
		return c.save()
	}
	c.checkClonesAlone(d, runs)
	hostOf := func(shape string) string {
		if serving := c.recallHostCopy(d, shape, runs); (!c.recallPinned(d, runs) || serving.Key != tableCopyPrepared || c.recallHostShape(shape)) && c.waitsForHost(d, serving) {
			return serving.Key
		}
		return ""
	}
	extra := append(c.planCopies(d, runs), c.priceArgs(runs)...)
	if dumpStart && rep != nil {
		previous, err := c.previousFor(d, runs)
		if err != nil {
			return err
		}
		extra = append(extra, "-previous", previous)
	}
	prepared, _ := c.copyOf(d, "")
	ready := c.now()
	if prepared.Ready != nil {
		ready = maxTime(ready, *prepared.Ready)
	}
	if dumpStart && d.Headroom == nil {
		d.Plan = c.path("dumps", strconv.Itoa(d.Index), "plan.json")
		plan, err := c.plan(ctx, d.Plan, d.Snapshot, ready, runs, true, hostOf, extra)
		if err != nil {
			return err
		}
		kept, why := c.headroomFits(d, plan)
		d.Headroom = &kept
		if !kept {
			c.say("dump %d: no run takes the headroom steps: %s", d.Index, why)
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	number := 1
	for _, w := range c.st.Waves {
		if w.Dump == d.Index {
			number = w.Wave + 1
		}
	}
	w := &campaignWaveState{Dump: d.Index, Wave: number, Runs: runs, Places: c.places(runs),
		Plan: c.path("dumps", strconv.Itoa(d.Index), fmt.Sprintf("plan-wave-%d.json", number))}
	plan, err := c.plan(ctx, w.Plan, d.Snapshot, ready, runs, (dumpStart || c.namesLaterSteps(runs)) && *d.Headroom, hostOf, extra)
	if err != nil {
		return err
	}
	if len(plan.Waves) != 1 || len(plan.Waves[0].Runs) != len(w.Runs) {
		return fmt.Errorf("campaign-plan planned %d waves for dump %d's wave %d of %d runs, not one of them all", len(plan.Waves), d.Index, number, len(w.Runs))
	}
	at, err := planIndex(w.Runs, plan.Waves[0].Runs)
	if err != nil {
		return fmt.Errorf("dump %d's wave %d: %w", d.Index, number, err)
	}
	order := queueOrder(w.Runs, at)
	w.Runs, at = permute(w.Runs, order), permute(at, order)
	fits := make([]bool, len(w.Runs))
	for i := range w.Runs {
		fits[i] = plan.Waves[0].Runs[at[i]].CloneFits
	}
	var moved []int
	for i, f := range trioFits(w.Runs, fits) {
		if f != fits[i] {
			moved = append(moved, at[i])
			fits[i] = false
		}
	}
	if len(moved) > 0 {
		if err := markPlanUnfit(w.Plan, moved, runLateForPlace, false); err != nil {
			return err
		}
	}
	if (dumpStart || len(c.st.Reports) == 0) && !slices.Contains(fits, true) {
		d.Done = fmt.Sprintf("no run of dump %d's wave %d can be cloned and patched within its 24 hours, from %s", d.Index, number, stampUTC(c.now()))
		c.st.Decisions = append(c.st.Decisions, decision)
		return c.save()
	}
	var starting []campaignPlannedRun
	for i := range w.Runs {
		r := &w.Runs[i]
		r.Fits, r.Headroom, r.PlanIndex = fits[i], plan.Waves[0].Runs[at[i]].HeadroomStart != nil, at[i]
		if r.Fits {
			starting = append(starting, *r)
		}
	}
	room, err := c.room(ctx, c.claimingNames())
	if err != nil {
		return err
	}
	if err := c.refuseLeastStores(starting, room); err != nil {
		return fmt.Errorf("dump %d's wave %d: %w", d.Index, number, err)
	}
	if err := c.refuseUnheldRuns(ctx, starting, room); err != nil {
		return fmt.Errorf("dump %d's wave %d: %w", d.Index, number, err)
	}
	for i := range w.Runs {
		r := &w.Runs[i]
		r.Job = fmt.Sprintf("%s-d%d-w%d-r%d", c.st.ID, d.Index, number, i+1)
		shape, _ := c.shapeOf(r.Shape)
		planned := *r
		j := &campaignJob{Name: r.Job, Role: campaignRoleShape, Dump: d.Index, Wave: number, Shape: r.Shape,
			Case: shape.Case, Kind: r.Kind, Fleet: r.Fleet, Dir: c.path("runs", r.Job), State: jobQueued, CreatedAt: c.now(), LogRun: c.nextLogRun(),
			PlannedPrewarmS: c.plannedPrewarm(r.Shape).Seconds(), Planned: &planned}
		if !r.Fits {
			j.State, j.Late = jobLate, "no place frees in time for its clone and patch within the dump's 24 hours, or for its second run's or control's"
			c.say("dump %d, wave %d: %s's %s run is late and goes to the next dump: %s", d.Index, number, r.Shape, r.Kind, j.Late)
		}
		c.st.Jobs = append(c.st.Jobs, j)
	}
	c.st.Waves, c.st.Decisions = append(c.st.Waves, w), append(c.st.Decisions, decision)
	return c.save()
}

func (c *campaign) previousFor(d *campaignDump, runs []campaignPlannedRun) (string, error) {
	path := filepath.Join(c.st.Reports[len(c.st.Reports)-1], shapesReportFile)
	raw, _, err := readStepFile[map[string]json.RawMessage](path, "report", "a shapes-report output", false)
	if err != nil {
		return "", err
	}
	var entries []json.RawMessage
	var owed []campaignOwedEntry
	if err := json.Unmarshal(raw["next_dump"], &entries); err != nil {
		return "", fmt.Errorf("%s's next_dump: %w", path, err)
	}
	if err := json.Unmarshal(raw["next_dump"], &owed); err != nil {
		return "", fmt.Errorf("%s's next_dump: %w", path, err)
	}
	taken := make([]bool, len(runs))
	kept := []json.RawMessage{}
	for i, e := range owed {
		for k, r := range runs {
			if !taken[k] && r.Owed && r.Shape == e.Shape && (e.Kind == "" || e.Kind == r.Kind) {
				taken[k] = true
				kept = append(kept, entries[i])
				break
			}
		}
	}
	if raw["next_dump"], err = json.Marshal(kept); err != nil {
		return "", err
	}
	out := c.path("dumps", strconv.Itoa(d.Index), "previous.json")
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", err
	}
	return out, writeIndentedJSON(out, raw)
}

func queueOrder(runs []campaignPlannedRun, at []int) []int {
	order := make([]int, len(runs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		switch {
		case runs[a].Owed != runs[b].Owed:
			return compareBool(!runs[a].Owed, !runs[b].Owed)
		case runs[a].Owed:
			return cmp.Compare(a, b)
		}
		return cmp.Compare(at[a], at[b])
	})
	return order
}

func permute[T any](s []T, order []int) []T {
	out := make([]T, len(order))
	for k, i := range order {
		out[k] = s[i]
	}
	return out
}

func (c *campaign) priceArgs(runs []campaignPlannedRun) []string {
	var args []string
	priced := map[string]bool{}
	for _, r := range runs {
		if !priced[r.Shape] {
			priced[r.Shape] = true
			args = append(args, "-price", fmt.Sprintf("%s=%.2f", r.Shape, c.st.Estimate.Monthly[r.Shape]))
		}
	}
	return args
}

func (c *campaign) headroomFits(d *campaignDump, plan campaignPlanRead) (bool, string) {
	if !plan.Headroom {
		return false, "they would leave a run that waits for a place no room in its 24 hours"
	}
	clone := time.Duration(c.st.Config.Clone)
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			cp, _ := c.copyOf(d, r.Name)
			j := c.job(cp.Job)
			if j == nil {
				continue
			}
			if life, err := time.Parse(time.RFC3339, argAfterFlag(j.Args, "--delete-after")); err == nil && r.CloneStart.Add(clone).After(life) {
				return false, fmt.Sprintf("%s's clone of the copy %s would be made and patched past the copy's life, which ends at %s", r.Name, cp.Key, stampUTC(life))
			}
		}
	}
	return true, ""
}

func trioFits(runs []campaignPlannedRun, fits []bool) []bool {
	trio := func(r campaignPlannedRun) bool { return r.Kind == shapeKindSecond || r.Kind.control() }
	late := map[string]bool{}
	for i, r := range runs {
		if trio(r) && !fits[i] {
			late[r.Shape] = true
		}
	}
	out := slices.Clone(fits)
	for i, r := range runs {
		if trio(r) && late[r.Shape] {
			out[i] = false
		}
	}
	return out
}

func markPlanUnfit(path string, idx []int, cause string, recallWait bool) error {
	var plan map[string]json.RawMessage
	var waves []map[string]json.RawMessage
	var runs []map[string]json.RawMessage
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &plan)
	}
	if err == nil {
		err = json.Unmarshal(plan["waves"], &waves)
	}
	if err == nil && len(waves) == 0 {
		err = errors.New("it plans no wave")
	}
	if err == nil {
		err = json.Unmarshal(waves[0]["runs"], &runs)
	}
	if err != nil {
		return fmt.Errorf("the plan %s: %w", path, err)
	}
	for _, k := range idx {
		runs[k]["clone_fits"] = json.RawMessage("false")
		switch cause {
		case runLateOwnSteps:
			runs[k]["copy_fits"] = json.RawMessage("false")
		case runLateForLoadRuling, runLateForSearchIndexFix, runLateForWalkDepth, runLateForHold:
			runs[k]["late_cause"] = json.RawMessage(strconv.Quote(cause))
		}
		if recallWait {
			runs[k]["recall_wait"] = json.RawMessage("true")
		}
	}
	if waves[0]["runs"], err = json.Marshal(runs); err != nil {
		return err
	}
	if plan["waves"], err = json.Marshal(waves); err != nil {
		return err
	}
	return writeIndentedJSON(path, plan)
}

func (c *campaign) planCopies(d *campaignDump, runs []campaignPlannedRun) []string {
	shapes := map[string][]string{}
	var copies []*campaignCopy
	for _, r := range runs {
		serving, _ := c.copyOf(d, r.Shape)
		if serving.Key == tableCopyPrepared || slices.Contains(shapes[serving.Key], r.Shape) {
			continue
		}
		if shapes[serving.Key] == nil {
			copies = append(copies, serving)
		}
		shapes[serving.Key] = append(shapes[serving.Key], r.Shape)
	}
	var args []string
	for _, cp := range copies {
		ready := c.now().Add(time.Duration(c.st.Config.CopyTime))
		switch j := c.job(cp.Job); {
		case cp.Ready != nil:
			ready = *cp.Ready
		case j != nil:
			ready = j.CreatedAt.Add(time.Duration(c.st.Config.CopyTime))
		}
		args = append(args, map[bool]string{true: "-move", false: "-copy"}[cp.Role == campaignRoleDerive], cp.Key+"="+strings.Join(shapes[cp.Key], ",")+"@"+stampUTC(maxTime(c.now(), ready)))
	}
	return args
}

// decide plans no second run in a dry run, which chooses no shape: each shape is a run through every step,
// made again only where it was void or failed. The cases judged so far cannot stop a dry run whose other
// shapes still go on or wait for a place, since each shape's run is what the dry run is for.
func (c *campaign) decide(rep *campaignReport, d *campaignDump, dumpStart bool) ([]campaignPlannedRun, *campaignOutcome, string) {
	if rep != nil && rep.CampaignStopped != nil {
		if c.st.Config.DryRun && len(rep.Cases) > 0 && slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
			return j.Role == campaignRoleShape && j.Dump == d.Index && !j.Decided
		}) {
			return nil, nil, ""
		}
		return nil, &campaignOutcome{Stopped: *rep.CampaignStopped}, ""
	}
	if rep != nil && rep.TakeAgain != nil && c.st.Taken != "" {
		return nil, &campaignOutcome{Stopped: fmt.Sprintf("%s, the shape the database's architect took, is to be taken again: %s", c.st.Taken, *rep.TakeAgain)}, ""
	}
	named := ""
	if rep != nil && rep.Named != nil {
		named = *rep.Named
	}
	var runs []campaignPlannedRun
	pending := func(shape string, kind shapeRunKind) bool {
		return slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
			return j.Role == campaignRoleShape && j.Dump == d.Index && !j.Decided && j.Shape == shape && (kind == "" || j.Kind == kind)
		})
	}
	late := map[string]bool{}
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && j.State == jobLate {
			late[j.Shape+"/"+string(j.Kind)] = true
		}
	}
	copyStopped := map[string]bool{}
	if rep != nil {
		for _, cs := range slices.Concat(rep.CopiesStopped, rep.CopiesHeldCheck) {
			for _, s := range cs.Shapes {
				copyStopped[s] = true
			}
		}
	}
	owed := map[string]bool{}
	reported := map[string]bool{}
	out := map[string]bool{}
	larger := map[string]bool{}
	if rep != nil {
		for _, n := range rep.NextDump {
			owed[n.Shape] = true
		}
		for _, s := range rep.Shapes {
			reported[s.Name] = true
			out[s.Name] = s.Stopped != ""
			for _, r := range s.Runs {
				larger[s.Name] = larger[s.Name] || (r.Void && r.VoidClass == voidServerCPU)
			}
		}
	}
	fleet := func(shape string) string {
		if larger[shape] {
			return c.table.Fleet.Larger.Name
		}
		return c.table.Fleet.Name
	}
	add := func(shape string, kind shapeRunKind, steps []string) {
		under := kind
		if kind.firstSteps() {
			under = ""
		}
		if c.st.FailureStops[shape] != "" || copyStopped[shape] || (owed[shape] && !dumpStart) || pending(shape, under) || late[shape+"/"+string(kind)] ||
			slices.ContainsFunc(runs, func(r campaignPlannedRun) bool { return r.Shape == shape && r.Kind == kind }) {
			return
		}
		runs = append(runs, campaignPlannedRun{Shape: shape, Kind: kind, Fleet: fleet(shape), Steps: steps})
		if kind == shapeKindSecond && steps == nil && !c.st.Config.NoControls {
			for _, k := range []shapeRunKind{shapeKindControl, shapeKindControlDelay} {
				runs = append(runs, campaignPlannedRun{Shape: shape, Kind: k, Fleet: fleet(shape)})
			}
		}
	}
	if dumpStart && rep != nil {
		owedRuns := slices.Clone(rep.NextDump)
		slices.SortStableFunc(owedRuns, func(a, b campaignOwedEntry) int {
			return cmp.Or(compareBool(a.HeldRuling == "", b.HeldRuling == ""), a.WaitingSince.Compare(b.WaitingSince))
		})
		unplaced := c.unplacedRuns()
		for _, n := range owedRuns {
			kind := n.Kind
			if kind == "" {
				i := slices.IndexFunc(unplaced, func(r campaignPlannedRun) bool { return r.Shape == n.Shape })
				kind = shapeKindRerun
				if i >= 0 {
					kind = unplaced[i].Kind
					unplaced = slices.Delete(unplaced, i, i+1)
				}
			}
			switch {
			case len(n.Steps) > 0:
				add(n.Shape, kind, n.Steps)
			case named != "" && (kind == shapeKindSecond || kind == shapeKindLadder || (kind.control() && n.Shape != named)):
			case !kind.control():
				add(n.Shape, kind, nil)
			case !slices.ContainsFunc(runs, func(r campaignPlannedRun) bool { return r.Shape == n.Shape && r.Kind == kind }) && !copyStopped[n.Shape]:
				runs = append(runs, campaignPlannedRun{Shape: n.Shape, Kind: kind, Fleet: fleet(n.Shape)})
			}
		}
		for i := range runs {
			runs[i].Owed = true
		}
	}
	if rep != nil {
		for _, name := range rep.Rerun {
			add(name, shapeKindRerun, nil)
		}
		for _, name := range rep.SecondRunAsked {
			if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
				return j.Role == campaignRoleShape && j.Shape == name && j.Kind == shapeKindSecond && j.State != jobFailed
			}) {
				add(name, shapeKindSecond, nil)
			}
		}
		if named == "" {
			if !c.st.Config.DryRun {
				for _, name := range rep.SecondRuns {
					// A second run that a word started can have its verdict first. The report then knows one run of the shape, and the first run still goes on.
					if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
						return j.Role == campaignRoleShape && j.Dump == d.Index && j.Shape == name && j.Kind.firstSteps() && !j.Decided && j.State != jobLate
					}) {
						add(name, shapeKindSecond, nil)
					}
				}
			}
			for _, cs := range rep.Cases {
				if cs.LadderNext && cs.LadderName != nil {
					add(*cs.LadderName, shapeKindLadder, nil)
				}
			}
		}
	}
	for _, w := range c.st.WordRuns {
		if w.due() {
			add(w.Shape, w.Kind, nil)
		}
	}
	for _, s := range c.table.Shapes {
		if reported[s.Name] || c.awaitsWord(s.Name) {
			continue
		}
		kind := shapeKindFirst
		if slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.Shape == s.Name }) {
			kind = shapeKindRerun
		}
		add(s.Name, kind, nil)
	}
	for _, f := range c.failedControls() {
		if f.twice {
			return nil, &campaignOutcome{Stopped: fmt.Sprintf("the %s run beside %s's second run failed twice in a row: %s", f.kind, f.shape, f.reason)}, ""
		}
		if !slices.ContainsFunc(runs, func(r campaignPlannedRun) bool { return r.Shape == f.shape && r.Kind == f.kind }) && !pending(f.shape, f.kind) && !copyStopped[f.shape] &&
			c.st.FailureStops[f.shape] == "" && !out[f.shape] && (!owed[f.shape] || dumpStart) && !late[f.shape+"/"+string(f.kind)] && (named == "" || f.shape == named || f.shape == c.st.Taken) {
			runs = append(runs, campaignPlannedRun{Shape: f.shape, Kind: f.kind, Fleet: fleet(f.shape)})
		}
	}
	switch {
	case len(runs) > 0:
		return runs, nil, ""
	case slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == d.Index && (!j.Decided || j.State == jobCreating || j.State == jobRunning)
	}):
		return nil, nil, ""
	case slices.ContainsFunc(d.Copies, func(cp *campaignCopy) bool { return c.awaitingVersion(cp) != nil }):
		return nil, nil, ""
	}
	var owes []string
	if rep != nil {
		for _, n := range rep.NextDump {
			if named == "" || n.Kind == "" || n.Kind.firstSteps() || len(n.Steps) > 0 || (n.Kind.control() && n.Shape == named) {
				owes = append(owes, fmt.Sprintf("%s's %s run", n.Shape, cmp.Or(string(n.Kind), "planned")))
			}
		}
		for _, r := range rep.NextDumpRoutes {
			owes = append(owes, fmt.Sprintf("%s's restore onto %s", r.Shape, r.DiskType))
		}
	}
	switch {
	case len(owes) > 0:
		return nil, nil, "the next dump owes " + strings.Join(owes, ", ")
	case named != "":
		o := campaignOutcome{Named: named}
		if rep.Provisional != nil {
			o.Provisional = *rep.Provisional
		}
		return nil, &o, ""
	}
	if rep != nil && len(rep.Cases) > 0 {
		var none, stopped, blocked, decided []string
		for _, cs := range rep.Cases {
			if cs.Named == nil && cs.WhyNone != nil {
				none = append(none, fmt.Sprintf("the %s case: %s", cs.Case, *cs.WhyNone))
			}
			if len(cs.StoppedOut) > 0 {
				stopped = append(stopped, fmt.Sprintf("the %s case's %s", cs.Case, strings.Join(cs.StoppedOut, ", ")))
			}
			switch {
			case cs.Blocked != nil:
				blocked = append(blocked, fmt.Sprintf("the %s case is blocked: %s", cs.Case, *cs.Blocked))
			case cs.Named != nil:
				decided = append(decided, fmt.Sprintf("the %s case names %s", cs.Case, *cs.Named))
			}
		}
		switch {
		case len(blocked) > 0:
			return nil, &campaignOutcome{Stopped: strings.Join(append(blocked, decided...), "; ") + ": no run is left to make, and the campaign waits for the architect"}, ""
		case len(stopped) > 0:
			return nil, &campaignOutcome{Stopped: "no shape can still be named, and " + strings.Join(stopped, " and ") + " left only by a stop, so the campaign adds no tier: the architect decides"}, ""
		case len(none) == len(rep.Cases):
			return nil, &campaignOutcome{Stopped: "no case names a shape (" + strings.Join(none, "; ") + "): no candidate meets the database's CPU and search limits; take the table to the parent's architect"}, ""
		}
	}
	if c.st.Config.DryRun && !slices.ContainsFunc(c.table.Shapes, func(s tableShape) bool {
		return !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.Shape == s.Name && j.Judged })
	}) {
		return nil, &campaignOutcome{Ended: "each shape's run is made and judged"}, ""
	}
	return nil, &campaignOutcome{Stopped: "no shape is named and no run is left to make"}, ""
}

func (c *campaign) unplacedRuns() []campaignPlannedRun {
	var out []campaignPlannedRun
	for i := len(c.st.Waves) - 1; i >= 0; i-- {
		for _, r := range c.st.Waves[i].Runs {
			if !r.Fits {
				out = append(out, r)
			}
		}
	}
	return out
}

type campaignFailedControl struct {
	shape  string
	kind   shapeRunKind
	reason string
	twice  bool
}

func (c *campaign) failedControls() []campaignFailedControl {
	type key struct {
		shape string
		kind  shapeRunKind
	}
	latest := map[key][]*campaignJob{}
	var order []key
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || !j.Kind.control() {
			continue
		}
		k := key{j.Shape, j.Kind}
		if _, ok := latest[k]; !ok {
			order = append(order, k)
		}
		latest[k] = append(latest[k], j)
	}
	var out []campaignFailedControl
	for _, k := range order {
		jobs := latest[k]
		last := jobs[len(jobs)-1]
		if last.State != jobFailed {
			continue
		}
		twice := len(jobs) > 1 && jobs[len(jobs)-2].State == jobFailed
		out = append(out, campaignFailedControl{shape: k.shape, kind: k.kind, reason: cmp.Or(last.Failure, "no reason given"), twice: twice})
	}
	return out
}

func (c *campaign) places(runs []campaignPlannedRun) int {
	n := campaignMaxPlaces
	for _, r := range runs {
		f := c.table.Fleet
		if r.Fleet == f.Larger.Name {
			f = *f.Larger
		}
		n = min(n, f.Places)
	}
	return n
}

type campaignPlanRead struct {
	Headroom      bool     `json:"headroom"`
	InstanceHours float64  `json:"instance_hours"`
	InstanceUSD   *float64 `json:"instance_usd"`
	Waves         []struct {
		Runs []campaignPlanReadRun `json:"runs"`
	} `json:"waves"`
}

type campaignPlanReadRun struct {
	Name          string       `json:"name"`
	Kind          shapeRunKind `json:"kind"`
	CloneFits     bool         `json:"clone_fits"`
	ReplayFits    bool         `json:"replay_fits"`
	CloneStart    time.Time    `json:"clone_start"`
	StartBy       time.Time    `json:"start_by"`
	ReplayStart   time.Time    `json:"replay_start"`
	End           time.Time    `json:"end"`
	RecallEnd     *time.Time   `json:"recall_end"`
	HeadroomStart *time.Time   `json:"headroom_start"`
}

func planIndex(runs []campaignPlannedRun, planned []campaignPlanReadRun) ([]int, error) {
	at := make([]int, len(runs))
	taken := make([]bool, len(planned))
	for i, r := range runs {
		at[i] = -1
		for k, p := range planned {
			if !taken[k] && p.Name == r.Shape && p.Kind == r.Kind {
				at[i], taken[k] = k, true
				break
			}
		}
		if at[i] < 0 {
			return nil, fmt.Errorf("campaign-plan planned no %s run of %s", r.Kind, r.Shape)
		}
	}
	return at, nil
}

func (c *campaign) plan(ctx context.Context, out string, snapshot, ready time.Time, runs []campaignPlannedRun, headroom bool,
	recallCopy func(shape string) string, extra []string) (campaignPlanRead, error) {
	cfg := c.st.Config
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return campaignPlanRead{}, err
	}
	var restarts time.Duration
	later := false
	recalls := map[string][]string{}
	var copies, names []string
	seventh := ""
	args := []string{"campaign-plan", "-dump-snapshot", stampUTC(snapshot), "-copy-ready", stampUTC(ready),
		"-clone", time.Duration(cfg.Clone).String(), "-lists", campaignReplayLists.String(), "-warmup", time.Duration(cfg.Warmup).String(), "-window", time.Duration(cfg.Window).String()}
	planned := map[string]bool{}
	for _, r := range runs {
		names = append(names, r.Shape+":"+string(r.Kind))
		if !planned[r.Shape] {
			planned[r.Shape] = true
			args = append(args, "-scope-bytes", r.Shape+"="+strconv.FormatFloat(cfg.ScopeBytes.of(r.Shape), 'g', -1, 64),
				"-rate", r.Shape+"="+strconv.FormatFloat(c.prewarmRate(r.Shape), 'g', -1, 64))
			if s, err := c.shapeOf(r.Shape); err == nil && s.SearchWarmBytes > 0 && c.searchReadWait(campaignPlannedRun{Shape: r.Shape}) > 0 {
				args = append(args, "-search-read-bytes", r.Shape+"="+strconv.FormatInt(s.SearchWarmBytes, 10))
			}
		}
		if key := recallCopy(r.Shape); key != "" && r.Kind != shapeKindControl && !slices.Contains(recalls[key], r.Shape) {
			if recalls[key] == nil {
				copies = append(copies, key)
			}
			recalls[key] = append(recalls[key], r.Shape)
		}
		if c.splitsMemory(r) {
			args = append(args, "-connection-memory-split", r.Shape+"="+c.memorySplitTime().String())
		}
		if r.Kind == shapeKindFirst && r.Shape == cfg.FirstWaveWaits {
			seventh = r.Shape
		}
		if s, err := c.shapeOf(r.Shape); err == nil && s.takesLaterSteps(r.Kind) {
			later = true
			restarts = max(restarts, cfg.restartTime(len(s.restartStepsOf(r.Kind))))
		}
	}
	places := c.places(runs)
	args = append(args, "-wave", strings.Join(names, ","))
	if len(copies) > 0 {
		args = append(args, "-recall-time", (time.Duration(cfg.RecallTime) + c.recallStop() + c.recallCollection()).String())
		for _, key := range copies {
			args = append(args, "-recall-copy", key+"="+strings.Join(recalls[key], ","))
		}
	}
	room := time.Duration(0)
	if headroom && later {
		room = cfg.headroomTime()
	}
	afterHour := time.Duration(cfg.AfterHourBound + cfg.AfterHourCollection + cfg.AfterHourRestart)
	args = append(args, "-headroom", room.String(), "-restarts", restarts.String(), "-after-hour", afterHour.String(), "-places", strconv.Itoa(places), "-seventh", seventh, "-out", out)
	code, err := c.tools.Loadgen(ctx, append(args, extra...))
	if err := commandFailed("campaign-plan", code, err); err != nil {
		return campaignPlanRead{}, err
	}
	p, _, err := readStepFile[campaignPlanRead](out, "plan", "a campaign-plan output", false)
	return p, err
}

// namesLaterSteps is whether the table names one of these runs for the steps after the judged hour. Such a
// run takes the headroom steps in any wave, and another only in its dump's first.
func (c *campaign) namesLaterSteps(runs []campaignPlannedRun) bool {
	return slices.ContainsFunc(runs, func(r campaignPlannedRun) bool {
		s, err := c.shapeOf(r.Shape)
		return err == nil && len(s.LaterSteps) > 0 && s.takesLaterSteps(r.Kind)
	})
}

func (k shapeRunKind) firstSteps() bool {
	return k == shapeKindFirst || k == shapeKindRerun || k == shapeKindLadder
}

type campaignPrewarm struct {
	items     []string
	sessions  []campaignPrewarmSessions
	pastSixty string
	last      string
	step4     *campaignStep4
}

func (c *campaign) prewarmPlan(shape tableShape, r campaignPlannedRun) campaignPrewarm {
	cfg := c.st.Config
	var p campaignPrewarm
	restarts := shape.restartStepsOf(r.Kind)
	if r.Steps != nil {
		restarts = slices.DeleteFunc(shape.restartSteps(), func(s tableRestart) bool { return !slices.Contains(r.Steps, s.ID) })
	}
	for _, step := range restarts {
		kind, setting, carries := strings.Cut(step.Item, ":")
		scope := shape.Scope
		if name, value, _ := strings.Cut(setting, "="); name == tablePrewarmScopeEnv {
			scope = value
		}
		s := campaignPrewarmSessions{Scope: scope, ReadIOPS: shape.ReadLimitIOPS, ReadMiBps: shape.ReadLimitMiBps,
			SessionMiBps: cfg.PrewarmSessionMiBps, ProbeMs: cfg.PrewarmProbeMs,
			Sessions: prewarmSessions(scope, shape.ReadLimitIOPS, shape.ReadLimitMiBps, cfg.PrewarmSessionMiBps, cfg.PrewarmProbeMs)}
		pair := fmt.Sprintf("%s=%d", tablePrewarmSessionsEnv, s.Sessions)
		s.Restart = kind + ":" + pair
		if carries {
			s.Restart = step.Item + "," + pair
		}
		p.items, p.sessions = append(p.items, s.Restart), append(p.sessions, s)
		if step.Item == shape.Restarts[0] {
			p.pastSixty, p.step4 = step.ID, c.step4Of(shape, step.ID, s.Sessions)
		}
		if step.Last {
			p.last = step.ID
		}
	}
	return p
}

func (c *campaign) shapeArgs(d *campaignDump, r campaignPlannedRun, wave int, store *campaignRunStore, pause bool) ([]string, []campaignPrewarmSessions, *campaignStep4, error) {
	cfg := c.st.Config
	shape, err := c.shapeOf(r.Shape)
	if err != nil {
		return nil, nil, nil, err
	}
	serving, prepared := c.copyOf(d, shape.Name)
	if serving.Instance == "" || prepared.Instance == "" || prepared.Ready == nil {
		return nil, nil, nil, fmt.Errorf("dump %d's copy %s is not ready for %s's run", d.Index, serving.Key, shape.Name)
	}
	args := []string{campaignRoleShape, "--namespace", cfg.Namespace, "--prepared", serving.Instance, "--instance-part", r.Job,
		"--delete-after", c.deleteAfter(cfg.runLife(shape)), "--tier", shape.Tier, "--edition", shape.Edition, "--storage-gb", strconv.FormatInt(shape.StorageGB, 10)}
	args = append(args, diskArgs(shape.DiskType, shape.IOPS, shape.ThroughputMiBps)...)
	if shape.Edition == tableEditionEnterprisePlus {
		args = append(args, map[bool]string{true: "--data-cache", false: "--no-data-cache"}[shape.DataCacheGB > 0])
	}
	args = append(args, c.toolArgs()...)
	args = append(args, "--reuse-copy", c.path("dumps", strconv.Itoa(d.Index), "copies", prepared.Key, "copy.json"),
		"--private-projects", argAfterFlag(cfg.PrepareArgs, "--private-projects"))
	if d.SeedManifest == "" {
		args = append(args, "--public-projects", cfg.PublicProjects)
	}
	args = append(args, c.searchIndexArgs(d, prepared)...)
	if shape.Case == shapeShared {
		args = append(args, "--neighbour-profile", cfg.NeighbourProfile)
	} else {
		args = append(args, "--drop-neighbours")
	}
	_, startBy := runWindow(*prepared.Ready)
	args = append(args, "--start-by", stampUTC(startBy))
	args = append(args, "--wave", strconv.Itoa(wave), "--run-kind", string(r.Kind))
	if pause {
		args = append(args, "--pause-after-measured", "--pause-max", clusterSeconds(campaignDuration(c.checkLife(shape, r))), "--keep-instance")
	} else if c.leavesInstance(r.Shape, r.Kind) {
		args = append(args, "--keep-instance")
	}
	if r.Kind != shapeKindControl {
		for _, b := range d.Bounds {
			args = append(args, "--graph-bound", b)
		}
		kindsPath := c.path("dumps", strconv.Itoa(d.Index), "graph-kinds.json")
		if _, err := os.Stat(kindsPath); err != nil {
			return nil, nil, nil, fmt.Errorf("dump %d has no graph kinds from meaning-bounds -out at %s: %w", d.Index, kindsPath, err)
		}
		args = append(args, "--graph-kinds", kindsPath)
	}
	if r.Kind == shapeKindControl {
		args = append(args, "--base-build", "--dispatch-commit", cfg.BaseCommit, "--dispatch-image", c.st.Checks.BaseImage)
	} else {
		args = append(args, "--dispatch-commit", cfg.ServerCommit, "--dispatch-image", cfg.DispatchImage, "--after-hour-bound", clusterSeconds(cfg.AfterHourBound))
		env := maps.Clone(shape.DispatchEnv)
		if h := c.st.WalkDepth; h != nil {
			maps.Copy(env, h.DispatchEnv)
		}
		for _, name := range slices.Sorted(maps.Keys(env)) {
			args = append(args, "--dispatch-env", name+"="+env[name])
		}
	}
	for _, s := range c.runSettings(r.Kind, shape) {
		args = append(args, "--production-env", s.Name+"="+s.Value)
	}
	size, p := c.sizeArgs(shape, r, store)
	return append(args, size...), p.sessions, p.step4, nil
}

// sizeArgs is the part of a run's arguments that needs no copy, and holds all that sizes what it asks of
// the namespace.
func (c *campaign) sizeArgs(shape tableShape, r campaignPlannedRun, store *campaignRunStore) ([]string, campaignPrewarm) {
	cfg := c.st.Config
	var args []string
	if shape.takesLaterSteps(r.Kind) && r.Steps == nil && r.Headroom && len(cfg.Headroom) > 0 {
		args = append(args, "--headroom", strings.Join(cfg.Headroom, ","), "--headroom-duration", clusterSeconds(cfg.HeadroomDuration))
		args = append(args, cfg.HeadroomMix...)
	}
	if c.splitsMemory(r) {
		if !slices.Contains(args, "--headroom-duration") {
			args = append(args, "--headroom-duration", clusterSeconds(cfg.HeadroomDuration))
		}
		args = append(args, "--connection-memory-split")
	}
	p := c.prewarmPlan(shape, r)
	if len(p.items) > 0 {
		args = append(args, "--prewarm", strings.Join(p.items, ","), "--prewarm-duration", clusterSeconds(cfg.PrewarmDuration),
			"--prewarm-at", clusterSeconds(cfg.PrewarmAt))
		if p.last != "" {
			args = append(args, "--prewarm-last", p.last)
		}
		if cfg.DryRun {
			args = append(args, "--prewarm-past-search-limit")
		}
	}
	f := c.table.Fleet
	if r.Fleet == f.Larger.Name {
		f = *f.Larger
	}
	args = append(args, cfg.SQLProxy.fleetArgs(shape.fleetOf(f))...)
	args = append(args, shape.upArgs(cfg.UpArgs)...)
	args = append(args, "--warmup", clusterSeconds(cfg.Warmup), "--duration", clusterSeconds(cfg.Window))
	if cfg.Schedule != "" {
		start := strconv.Itoa(cfg.ScheduleStart)
		args = append(args, "--schedule", cfg.Schedule, "--schedule-start-minute", start)
		if shape.Case == shapeShared {
			args = append(args, "--neighbour-start-minute", start)
		}
	}
	if r.Kind == shapeKindControlDelay {
		args = append(args, "--fault-delay", campaignDelayFault)
	}
	args = append(args, shape.replayArgs(cfg.ReplayArgs)...)
	if p.pastSixty != "" {
		args = append(args, "--prewarm-past-60", p.pastSixty, "--prewarm-scope-bytes", strconv.FormatFloat(cfg.ScopeBytes.of(shape.Name), 'f', 0, 64))
	}
	switch {
	case store != nil:
		args = append(args, "--hub-claim-bytes", strconv.FormatInt(store.ClaimBytes, 10))
	case p.step4 != nil:
		full := min(max(time.Hour.Seconds(), 2*p.step4.PlannedEndS), (cfg.runLife(shape) - campaignLifeMargin).Seconds())
		size := max(time.Duration(full)*time.Second, time.Duration(cfg.PrewarmDuration))
		args = append(args, "--prewarm-past-60-size", clusterSeconds(campaignDuration(size)))
	}
	return append(args, c.swapArgs(r, store)...), p
}

func scheduleWindowStart(busiest int, window time.Duration) int {
	minutes := int(window / time.Minute)
	return min(max(busiest-min(7, minutes-1), 0), 60-minutes)
}

func clusterSeconds(d campaignDuration) string {
	return strconv.FormatInt(int64(math.Ceil(time.Duration(d).Seconds())), 10) + "s"
}

type campaignResult struct {
	Named           *string `json:"named"`
	CampaignStopped *string `json:"campaign_stopped"`
	Shapes          []struct {
		Name          string              `json:"name"`
		Case          string              `json:"case"`
		Tier          string              `json:"tier"`
		Regional      float64             `json:"price_regional_usd_month"`
		Zonal         float64             `json:"price_zonal_usd_month"`
		CountedPasses int                 `json:"counted_passes"`
		CountedFails  int                 `json:"counted_fails"`
		Stopped       string              `json:"stopped"`
		Eligible      bool                `json:"eligible"`
		Runs          []campaignResultRun `json:"runs"`
	} `json:"shapes"`
	Controls   []campaignResultRun `json:"controls"`
	NearMisses []struct {
		Shape string  `json:"shape"`
		Dir   string  `json:"dir"`
		Line  string  `json:"line"`
		Value float64 `json:"value"`
		Limit float64 `json:"limit"`
	} `json:"near_misses"`
}

type campaignResultRun struct {
	Dir         string             `json:"dir"`
	Late        bool               `json:"late"`
	Void        bool               `json:"void"`
	Passes      bool               `json:"passes"`
	VoidReasons []string           `json:"void_reasons"`
	Reasons     []string           `json:"reasons"`
	Lines       []campaignLine     `json:"lines"`
	Readings    map[string]float64 `json:"readings"`
}

type campaignLine struct {
	ID    string   `json:"id"`
	Value *float64 `json:"value"`
	Limit *float64 `json:"limit"`
	State string   `json:"state"`
}

func (r campaignResultRun) verdict() string {
	switch {
	case r.Late:
		return "late"
	case r.Void:
		return "void: " + strings.Join(r.VoidReasons, "; ")
	case r.Passes:
		return "passes"
	}
	return "fails: " + strings.Join(r.Reasons, "; ")
}

func (l campaignLine) String() string {
	num := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return strconv.FormatFloat(*v, 'g', 4, 64)
	}
	return fmt.Sprintf("%s %s (limit %s): %s", l.ID, num(l.Value), num(l.Limit), l.State)
}

func (rc *campaignCopyRecall) end() string {
	switch {
	case rc == nil:
		return "not run yet"
	case rc.Passed != nil && *rc.Passed:
		return "passed"
	case rc.Passed != nil:
		return "missed"
	case rc.Held != "":
		return rc.Held
	case rc.AtLimit:
		return "stopped at its limit, no pass and no miss"
	}
	for _, a := range slices.Backward(rc.Attempts) {
		if a.Failure != "" {
			return a.Failure
		}
	}
	if rc.File != "" {
		return "no result"
	}
	return cmp.Or(rc.NotRun, rc.HostLost, "not run yet")
}

func (c *campaign) dryRunOutcome(at string) string {
	what := "dry run"
	if c.st.Config.Rehearsal != "" {
		what = "rehearsal of the dry run"
	}
	if slices.ContainsFunc(c.st.Dumps, func(d *campaignDump) bool { return d.SeedManifest != "" }) {
		what += " on the seed"
	}
	text := "This is a " + what + ", which chooses no shape; " + noRecallCheckRan + "."
	if c.st.Config.RecallCommand != "" {
		var checks []string
		for _, d := range c.st.Dumps {
			for _, cp := range d.Copies {
				checks = append(checks, fmt.Sprintf("dump %d's copy %s: %s", d.Index, cp.Key, cp.Recall.end()))
			}
		}
		text = "This is a " + what + ", which chooses no shape and lets no recall check gate a verdict. How each copy's recall check ended: " + strings.Join(checks, "; ") + "."
	}
	switch o := c.st.Outcome; {
	case o == nil:
		text += " Its runs have not ended."
	case o.Named != "":
		text += " Its runs followed the campaign's rule until it ended at " + o.Named + ", which is no choice of a shape."
	case o.Ended != "":
		text += " Its runs ended: " + o.Ended + "."
	default:
		text += " Its runs stopped: " + o.Stopped + "."
	}
	if at != "" {
		text += " The layout and search-check runs are those of " + at + "."
	}
	return text
}

func (c *campaign) writeResults() error {
	var res campaignResult
	shapesMD := ""
	if n := len(c.st.Reports); n > 0 {
		last := c.st.Reports[n-1]
		var err error
		if res, _, err = readStepFile[campaignResult](filepath.Join(last, shapesReportFile), "report", "a shapes-report output", false); err != nil {
			return err
		}
		b, err := os.ReadFile(filepath.Join(last, shapesReportMarkdownFile))
		if err != nil {
			return err
		}
		shapesMD = strings.ReplaceAll("\n"+string(b), "\n#", "\n##")
	}
	jobOf := map[string]*campaignJob{}
	for _, j := range c.st.Jobs {
		jobOf[j.Dir] = j
	}
	verdicts := map[string]string{}
	for _, s := range res.Shapes {
		for _, r := range s.Runs {
			verdicts[r.Dir] = r.verdict()
		}
	}
	for _, r := range res.Controls {
		verdicts[r.Dir] = r.verdict()
	}
	outcome := "No shape is named yet."
	switch o := c.st.Outcome; {
	case o != nil && o.Named != "":
		outcome = "The named shape is **" + o.Named + "**"
		if o.Provisional != "" {
			outcome += ", **provisional**, since " + o.Provisional + ". It is"
		} else {
			outcome += ":"
		}
		outcome += " the cheapest by monthly list price whose two counted runs both pass, every cheaper shape out."
	case o != nil:
		outcome = "No shape is named: the campaign stopped: " + o.Stopped + "."
	}
	at := c.st.Taken
	if o := c.st.Outcome; at == "" && o != nil {
		at = o.Named
	}
	if at != "" {
		outcome += " The layout and search-check runs are those of **" + at + "**, the shape the database's architect takes."
	}
	named, takes := "the named shape", ", the shape the database's architect takes"
	if c.st.Config.DryRun {
		outcome, named, takes = c.dryRunOutcome(at), "one shape", ""
	}

	var b strings.Builder
	b.WriteString("# Candidate Cloud SQL shapes at ten times: the result\n\n")
	if r := c.st.Config.Rehearsal; r != "" {
		b.WriteString("This campaign is a rehearsal (" + r + "): it writes no counted run, and its records are not the dry run's.\n\n")
	}
	b.WriteString(outcome + "\n\n")
	b.WriteString(c.connectionLine() + "\n\n")
	b.WriteString(c.firstGateText())
	b.WriteString(c.handOverText())
	if checks := c.st.Checks; checks != nil && checks.BaseImage != "" {
		fmt.Fprintf(&b, "Base control image: `%s:%s`, served as `%s`.\n\n", campaignEnvoyImages, checks.BaseImageTag, checks.BaseImage)
	}
	if c.st.NeighbourRuled != "" {
		b.WriteString("The neighbour load's calibration missed a limit, and a ruling lets it stand: " + c.st.NeighbourRuled + ".\n\n")
	}
	b.WriteString("## Stops for the architect\n\n")
	if len(c.st.Stops) == 0 {
		b.WriteString("None.\n")
	}
	for _, s := range c.st.Stops {
		fmt.Fprintf(&b, "- %s: %s (%s)\n", cmp.Or(s.Shape, s.Copy), s.Reason, stampUTC(s.At))
	}
	for _, r := range c.st.HeldRulings {
		shape, ruling, _ := strings.Cut(r, "=")
		fmt.Fprintf(&b, "- %s, held: the database owner ruled %s\n", shape, ruling)
	}
	for _, r := range c.st.WindowRulings {
		shape, ruling, _ := strings.Cut(r, "=")
		fmt.Fprintf(&b, "- %s, held: the window's ruling, %s\n", shape, ruling)
	}
	var held []string
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			h := cp.SearchIndex
			if h == nil {
				continue
			}
			fix := fmt.Sprintf("Its runs wait for INFRA-7302's fix, -resume -search-index-fix %s@%s=REFERENCE.", cp.Instance, stampUTC(d.Snapshot))
			if h.Fix != "" {
				fix = fmt.Sprintf("INFRA-7302's fix came at %s: %s.", stampUTC(*h.FixedAt), h.Fix)
			}
			held = append(held, fmt.Sprintf("- Dump %d's copy %s on %s makes no clone: %s. Its read before the freeze: %s. %s\n", d.Index, cp.Key, cp.Instance, h.Breaks, h.Read, fix))
		}
	}
	if len(held) > 0 {
		fmt.Fprintf(&b, "\n## Copies whose search index build breaks the rule, for INFRA-7302's architect and INFRA-7170's architect\n\nA prepared copy makes no clone where dispatch-fill's search index build failed, where search_items_search is not the head's `%s`, or where search_items_search_next or search_items_search_old is left; its runs wait for INFRA-7302's fix, and a run that wait makes late counts toward no stop and no hold.\n\n%s",
			campaignSearchIndexDefinition, strings.Join(held, ""))
	}
	if h := c.st.WalkDepth; h != nil {
		b.WriteString("\n## How deep the runs' server walks the meaning graphs\n\n")
		if h.From != "" {
			fmt.Fprintf(&b, "- %s, from %s.\n", walkDepthText(h.DispatchEnv), h.From)
		}
		if h.Breaks != "" {
			fmt.Fprintf(&b, "- No run has been made since %s: %s. The runs wait for the word on the one depth of the campaign, -resume %s\n", stampUTC(*h.HeldAt), h.Breaks, campaignWalkDepthWait)
		}
	}
	if len(c.st.WindowQuestions) > 0 {
		b.WriteString("\n## For the window's ruling\n\nEach question, with its basis: each step's start and end, the dry run's at multiple 1 and a copy's at ten times.\n")
		for _, q := range c.st.WindowQuestions {
			fmt.Fprintf(&b, "\n- %s (%s)\n  - At multiple 1, the dry run's (%s): %s\n  - At ten times (%s): %s\n",
				q.Question, stampUTC(q.At), q.DryRunFrom, stepsText(q.DryRun), q.TenTimesFrom, stepsText(q.TenTimes))
		}
	}
	if cfg := c.st.Config; cfg.Schedule != "" {
		sched, err := readMixSchedule(cfg.Schedule)
		if err != nil {
			return err
		}
		d := sched.doc
		counts := make([]string, len(d.Counts))
		for i, n := range d.Counts {
			counts[i] = strconv.FormatInt(n, 10)
		}
		fmt.Fprintf(&b, "\n## The schedule each run's measured step replays\n\n`%s` (sha256 `%s`), the hour %s, from minute %d for %s; busiest minute %d (%d requests); total %d.\n\nRequests by minute: %s.\n",
			sched.name, sched.sha256, stampUTC(d.Hour), cfg.ScheduleStart, time.Duration(cfg.Window), d.BusiestMinute, d.Counts[d.BusiestMinute], d.Total, strings.Join(counts, ", "))
		if cfg.ScheduleFullCount != "" {
			fmt.Fprintf(&b, "\nThe full count of the hour, beside these counts: %s.\n", cfg.ScheduleFullCount)
		}
	}
	degradedFile := c.path(campaignDegradedFile)
	if degraded, found, _ := readStepFile[campaignDegraded](degradedFile, "degraded causes", "a degraded-causes.json", true); found {
		fmt.Fprintf(&b, "\n## The dry run's search answers marked degraded, by class and cause (%s)\n\n", degradedFile)
		for _, r := range degraded.Routes {
			parts := make([]string, len(r.Causes))
			for i, e := range r.Causes {
				parts[i] = e.String()
			}
			fmt.Fprintf(&b, "- %s: %s\n", r.Route, strings.Join(parts, "; "))
		}
		switch checks := c.st.Checks; {
		case checks == nil || len(checks.DegradedOutside) == 0:
		case c.st.DegradedRuling == "":
			b.WriteString("\nNo run starts until the database owner rules on each cause outside the shape that alone spends a route's p99 budget (-resume -degraded-ruling REFERENCE).\n")
		default:
			fmt.Fprintf(&b, "\nThe database owner ruled on the causes outside the shape that alone spend a route's p99 budget: %s.\n", c.st.DegradedRuling)
		}
	}
	if cfg := c.st.Config; cfg.RehearsalReport != "" {
		fmt.Fprintf(&b, "\nThe rehearsal's report is kept in %s.\n", cfg.RehearsalReport)
	}
	if cfg := c.st.Config; cfg.DryRunShared != "" {
		fmt.Fprintf(&b, "\nThe report of seed-shared, with its run's own judge report, is kept in %s.\n", cfg.DryRunShared)
	}
	halfFile := c.st.Config.DryRunShared
	if halfFile == "" && c.st.Config.DryRun && len(c.st.Reports) > 0 {
		halfFile = filepath.Join(c.st.Reports[len(c.st.Reports)-1], shapesReportFile)
	}
	if halfFile != "" {
		if err := renderSharedHalfIdentity(&b, halfFile); err != nil {
			return err
		}
	}
	if e := c.st.Estimate; e != nil {
		fmt.Fprintf(&b, "\n## The estimate\n\n%.1f instance-hours, $%.2f at list price, posted before the first create (%s).\n", e.InstanceHours, e.USD, e.File)
	}
	if cfg := c.st.Config; cfg.StorageCap > 0 {
		fmt.Fprintf(&b, "\nThe runs' hub claims are held to %.0f bytes together (-campaign-storage-cap, %s), within the namespace's quota.\n", cfg.StorageCap, cfg.StorageCapSource)
	}
	b.WriteString(c.productionFlagsText())
	b.WriteString(c.neighbourHoursText())
	b.WriteString(c.recallStorageText())
	b.WriteString(c.recordsText())
	b.WriteString(c.runFilesText())
	b.WriteString("\n## Dumps and copies\n\n| Dump | Snapshot | Copy | Instance | Job | Steps | Recall check |\n| ---: | --- | --- | --- | --- | --- | --- |\n")
	for _, d := range c.st.Dumps {
		for _, cp := range d.Copies {
			steps := "-"
			if j := c.job(cp.Job); j != nil && j.Fetched {
				rec, _, _ := readStepFile[struct {
					Steps []campaignStep `json:"steps"`
				}](filepath.Join(j.Dir, campaignLastFile[j.Role]), "record", "a copy's record", true)
				steps = cmp.Or(stepsText(rec.Steps), "-")
			}
			recall := "-"
			if rc := cp.Recall; rc != nil {
				recall = cmp.Or(rc.NotRun, rc.HostLost, "not run yet")
				switch {
				case rc.Passed != nil:
					recall = fmt.Sprintf("%s on server commit %s, depths %v (%s)", map[bool]string{true: "passed", false: "missed"}[*rc.Passed], rc.ServerCommit, rc.Depths, rc.File)
				case rc.Held != "":
					recall = fmt.Sprintf("%s on server commit %s, depths %v, held for the architect (%s)", rc.Held, rc.ServerCommit, rc.Depths, rc.File)
				case rc.AtLimit:
					recall = fmt.Sprintf("provisional: stopped at its limit on server commit %s, depths %v, no pass and no miss, so the recall at ten times is not shown (%s)", rc.ServerCommit, rc.Depths, rc.File)
				case rc.File != "":
					recall = fmt.Sprintf("no result on server commit %s, no host left (%s)", rc.ServerCommit, rc.File)
				}
				for _, a := range rc.Attempts {
					if a.Failure != "" {
						recall += "; " + a.Failure
					}
				}
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s |\n", d.Index, stampUTC(d.Snapshot), cp.Key, cmp.Or(cp.Instance, "-"), cp.Job, steps, recall)
		}
		if d.Done != "" {
			fmt.Fprintf(&b, "\nDump %d runs no more: %s.\n\n", d.Index, d.Done)
		}
	}
	var readings []string
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape || !j.Fetched {
			continue
		}
		readings = append(readings, fmt.Sprintf("- %s (%s):\n  - %s\n", j.Name, j.what(), strings.Join(c.readingsAfterHourText(j), "\n  - ")))
	}
	if len(readings) > 0 {
		b.WriteString("\n## INFRA-7302's readings of each run: item 1's count each second, item 2's counts after the measured step, item 4's kept log lines\n\nNone of them changes a run's verdict or the named shape.\n\n")
		b.WriteString(strings.Join(readings, ""))
	}
	b.WriteString(c.swapText())
	b.WriteString("\n## Runs\n\n| Job | Dump | Wave | Shape | Kind | Fleet | Job's end | Verdict | Steps | Directory |\n| --- | ---: | ---: | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		end := j.State
		if j.Failure != "" {
			end += ": " + j.Failure
		}
		rec, _, _ := readStepFile[struct {
			Steps []campaignStep `json:"steps"`
		}](filepath.Join(j.Dir, shapeRecordFile), "shape record", "a shape.json", true)
		fmt.Fprintf(&b, "| %s | %d | %d | %s | %s | %s | %s | %s | %s | %s |\n", j.Name, j.Dump, j.Wave, j.Shape, j.Kind, j.Fleet, end, cmp.Or(verdicts[j.Dir], "not judged")+undrainedText(j), cmp.Or(stepsText(rec.Steps), "-"), j.Dir)
	}
	b.WriteString(c.catalogText())
	if !c.st.Config.DryRun {
		l := c.st.InstanceLoad
		start, end := loadHour(c.st.Dumps[0].Snapshot)
		fmt.Fprintf(&b, "\n## Production's databases from %s to %s, the hour that ends at the first dump's snapshot\n\n%s\n", stampUTC(start), stampUTC(end), c.loadLine())
		if l != nil && l.ReadAt != nil {
			fmt.Fprintf(&b, "\nEach database the newer catalog snapshot names, then each other one that Cloud Monitoring's series by database name, with its transactions, statements "+
				"and tuples inserted, updated and deleted over the hour (%s, %s and %s): idle where it wrote no tuple and ran at most %g times %s's %.0f statements, "+
				"no series where it has none, load otherwise. A neighbour database (neither the replay's database nor a system database) that is not idle and had no series "+
				"in the replayed hour, as the neighbour profile records it, and each database the profile holds, holds every counted run until INFRA-7170's architect rules.\n\n",
				campaignTransactionsMetric, campaignStatementsMetric, campaignTuplesMetric, neighbourIdleStatementRatio, neighbourIdleBaseline, l.Baseline)
			b.WriteString("| Database | In the newer snapshot | Load | Transactions | Statements | Tuples written | Series in the replayed hour | Holds |\n" +
				"| --- | --- | --- | ---: | ---: | ---: | --- | --- |\n")
			yes := map[bool]string{true: "yes", false: "no"}
			for _, db := range l.Databases {
				replayed := "not a neighbour"
				if db.Neighbour {
					replayed = yes[db.ReplayedSeries]
				}
				fmt.Fprintf(&b, "| %s | %s | %s | %.0f | %.0f | %.0f | %s | %s |\n", db.Name, yes[!db.OutsidePair], db.Load, db.Transactions, db.Statements, db.Tuples, replayed, yes[db.Holds])
			}
			b.WriteString(l.attachText())
		}
	}
	for _, j := range c.st.Jobs {
		if j.Role != campaignRoleShape {
			continue
		}
		if _, err := os.Stat(filepath.Join(j.Dir, neighbourCPUFileName)); err != nil {
			continue
		}
		post := filepath.Join(j.Dir, strings.TrimSuffix(neighbourCPUFileName, ".json")+".md")
		md, err := os.ReadFile(post)
		text := string(md)
		if err != nil {
			text = fmt.Sprintf("Its comparison %s is missing: %v.\n", post, err)
		}
		fmt.Fprintf(&b, "\n## The neighbour load beside its targets: the run %s (%s)\n\n%s", j.Name, j.what(), text)
	}
	if len(res.NearMisses) > 0 {
		b.WriteString("\n## Lines that missed their limit by less than 10%\n\n| Shape | Run | Line | Value | Limit |\n| --- | --- | --- | ---: | ---: |\n")
		for _, m := range res.NearMisses {
			fmt.Fprintf(&b, "| %s | %s | %s | %.4g | %.4g |\n", m.Shape, m.Dir, m.Line, m.Value, m.Limit)
		}
	}
	if shapesMD != "" {
		b.WriteString("\n## The decision, as shapes-report gives it\n" + shapesMD)
	}
	if err := os.WriteFile(c.path(campaignResultFile), []byte(b.String()), 0o644); err != nil {
		return err
	}

	table := func(w *strings.Builder, keep func(name string) bool) {
		w.WriteString("| Shape | Case | Tier | Regional $/month | Zonal $/month | Counted passes | Counted fails | Stopped | Eligible |\n")
		w.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | --- | --- |\n")
		for _, s := range res.Shapes {
			if keep(s.Name) {
				fmt.Fprintf(w, "| %s | %s | %s | %.0f | %.0f | %d | %d | %s | %t |\n", s.Name, s.Case, s.Tier, s.Regional, s.Zonal, s.CountedPasses, s.CountedFails, cmp.Or(s.Stopped, "-"), s.Eligible)
			}
		}
	}
	var db strings.Builder
	db.WriteString("# The candidate shapes at ten times, for the database's architect\n\n" + outcome + "\n\n")
	table(&db, func(string) bool { return true })
	fmt.Fprintf(&db, "\nEach shape's readings, runs and stops are in %s.\n", campaignResultFile)
	if !c.st.Config.DryRun {
		db.WriteString(c.st.InstanceLoad.attachText())
	}
	if err := os.WriteFile(c.path(campaignPostDatabase), []byte(db.String()), 0o644); err != nil {
		return err
	}

	var st strings.Builder
	st.WriteString("# The storage variants and the runs at " + named + ", for the meaning store's architect\n\n" + outcome + "\n\n## The storage variants\n\n")
	storage := func(name string) bool {
		s, ok := c.table.shape(name)
		return ok && (s.Layout != "A" || s.Copy != tableCopyPrepared || s.Edition == tableEditionEnterprisePlus)
	}
	table(&st, storage)
	for _, s := range res.Shapes {
		if !storage(s.Name) {
			continue
		}
		for _, r := range s.Runs {
			fmt.Fprintf(&st, "\n%s, run %s: %s.\n", s.Name, r.Dir, r.verdict())
			for _, id := range slices.Sorted(maps.Keys(r.Readings)) {
				fmt.Fprintf(&st, "- %s %.4g\n", id, r.Readings[id])
			}
		}
	}
	if at != "" {
		fmt.Fprintf(&st, "\n## The runs at %s%s: the layout and search-check runs\n", at, takes)
		for _, s := range res.Shapes {
			if s.Name != at {
				continue
			}
			for _, r := range s.Runs {
				j := jobOf[r.Dir]
				fmt.Fprintf(&st, "\n### %s\n\n%s. The search lines and the degraded answers of its measured hour:\n\n", r.Dir, r.verdict())
				for _, l := range r.Lines {
					if isSearchLine(l.ID) {
						st.WriteString("- " + l.String() + "\n")
					}
				}
				rep, _, _ := readStepFile[struct {
					Measures []campaignLine `json:"measures"`
				}](filepath.Join(r.Dir, reportFile), "report", "a judge report", true)
				for _, m := range rep.Measures {
					if strings.HasPrefix(m.ID, measureSearchDegraded) || strings.HasPrefix(m.ID, "void.search.") {
						st.WriteString("- " + m.String() + "\n")
					}
				}
				if j == nil {
					continue
				}
				for _, other := range c.st.Jobs {
					if other.Role == campaignRoleShape && other.Kind.control() && other.Shape == j.Shape && other.Dump == j.Dump && other.Wave == j.Wave {
						fmt.Fprintf(&st, "- beside it, the %s run %s: %s\n", other.Kind, other.Dir, cmp.Or(verdicts[other.Dir], "its Job "+other.State))
					}
				}
			}
		}
	}
	return os.WriteFile(c.path(campaignPostStorage), []byte(st.String()), 0o644)
}

type campaignDeps struct {
	out           io.Writer
	kube          func(cfg campaignConfig) campaignCluster
	records       func(namespace, campaign string) campaignRecordsStore
	tools         campaignTools
	now           func() time.Time
	sleep         func(ctx context.Context, d time.Duration) error
	monitoring    string
	storage       string
	tokens        func(context.Context) (oauth2.TokenSource, error)
	prepareRecall func(context.Context, string, *campaignRecallVersion) (string, string, error)
}

func runCampaign(args []string) error {
	return campaignCommand(context.Background(), args, campaignDeps{})
}

type campaignPerShape struct {
	flag  string
	All   float64            `json:"all"`
	Named map[string]float64 `json:"named,omitempty"`
}

func (p *campaignPerShape) String() string {
	if p == nil || p.All == 0 {
		return ""
	}
	return strconv.FormatFloat(p.All, 'g', -1, 64)
}

func (p *campaignPerShape) Set(v string) error {
	name, number, named := strings.Cut(v, "=")
	if !named {
		number = name
	}
	f, err := strconv.ParseFloat(number, 64)
	if err != nil || !(f > 0) || math.IsInf(f, 0) {
		return fmt.Errorf("-%s %q is not NUMBER or NAME=NUMBER, a number above 0", p.flag, v)
	}
	if !named {
		p.All = f
		return nil
	}
	if p.Named == nil {
		p.Named = map[string]float64{}
	}
	p.Named[name] = f
	return nil
}

func (p campaignPerShape) of(shape string) float64 {
	if f, ok := p.Named[shape]; ok {
		return f
	}
	return p.All
}

func (p campaignPerShape) check(table shapeTable, what string) error {
	if p.All <= 0 {
		return fmt.Errorf("-%s NUMBER is required: %s of every run -%s NAME=NUMBER does not name", p.flag, what, p.flag)
	}
	for name := range p.Named {
		if _, ok := table.shape(name); !ok && !slices.Contains(table.ladderNames(), name) {
			return fmt.Errorf("-%s names %s, which the shape table holds no shape or ladder run (CASE-VCPUS) of", p.flag, name)
		}
	}
	return nil
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func campaignHeldRuling(table shapeTable, v string) (string, error) {
	return campaignRuling(table, "held-ruling", v, campaignHeldStop, campaignHeldFirst, campaignHeldWindow)
}

func campaignWindowRuling(table shapeTable, v string) (string, error) {
	return campaignRuling(table, "window-ruling", v, campaignHeldFirst, campaignHeldStop)
}

const (
	campaignHeldStop   = "stop"
	campaignHeldFirst  = "first"
	campaignHeldWindow = "window"
)

func campaignRuling(table shapeTable, flag, v string, rulings ...string) (string, error) {
	shape, rest, ok := strings.Cut(v, "=")
	ruling, reference, _ := strings.Cut(rest, ":")
	if _, isShape := table.shape(shape); !ok || (!isShape && !slices.Contains(table.ladderNames(), shape)) ||
		!slices.Contains(rulings, ruling) || strings.TrimSpace(reference) == "" {
		return "", fmt.Errorf("-%s %q is not SHAPE=RULING:REFERENCE, SHAPE a shape or ladder run of the table, RULING %s, and the ruling's reference",
			flag, v, strings.Join(rulings, " or "))
	}
	return shape, nil
}

func campaignStopResolution(table shapeTable, v string) (string, error) {
	shape, reference, ok := strings.Cut(v, "=")
	if _, isShape := table.shape(shape); !ok || (!isShape && !slices.Contains(table.ladderNames(), shape)) || strings.TrimSpace(reference) == "" {
		return "", fmt.Errorf("-stop-resolution %q is not SHAPE=REFERENCE, SHAPE a shape or ladder run of the table and REFERENCE where its resolution is posted", v)
	}
	return shape, nil
}

func campaignCaseNone(v string) (shapeCase, error) {
	c, reference, ok := strings.Cut(v, "=")
	if !ok || (shapeCase(c) != shapeShared && shapeCase(c) != shapeAlone) || strings.TrimSpace(reference) == "" {
		return "", fmt.Errorf("-case-none %q is not CASE=REFERENCE, CASE shared or alone and REFERENCE where the database owner's spec says it names none", v)
	}
	return shapeCase(c), nil
}

func campaignStorageCap(v, source string) (float64, string, error) {
	if v == "" || v == "0" {
		return 0, "", nil
	}
	b, err := parseMemoryQuantity(v)
	switch {
	case err != nil || !(b > 0):
		return 0, "", fmt.Errorf("-campaign-storage-cap %q is not bytes above 0 or a quantity such as 2052Gi", v)
	case strings.TrimSpace(source) == "":
		return 0, "", fmt.Errorf("-campaign-storage-cap %s needs -campaign-storage-cap-source, where the wait that caps the runs' storage is posted", v)
	}
	return b, source, nil
}

var campaignResumeFlags = []string{"state", "resume", "namespace", "context", "campaign", "dump-bucket", "dump-claim", "dump-manifest-sha256", "dump-prefix", "dump-snapshot", "accept-dump-reason", "public-projects", "title-check-accept", "second-run", "taken", "held-ruling",
	"keep-copy", "window-ruling", "stop-resolution", "case-none", "poll", "server-commit", "base-commit", "dispatch-image", "campaign-storage-cap",
	"campaign-storage-cap-source", "recall-fix", "recall-decision", "depth-constant", "dry-run-stand-in", "degraded-ruling", "copy-ruling",
	"load-ruling", "neighbour-releases", "search-index-fix", "walk-depth", "swap-again", "room-reserve", "first-passed", "first-cutoff", "first-pause", "first-defect", "first-review",
	"hand-over", "google-later"}

var campaignVersionFlagNames = []string{"recall-version-command", "recall-version-input", "recall-version-commit", "recall-version-time",
	"recall-version-takes", "recall-value", "recall-version-dry-run"}

func recallCheckFlag(name string) bool {
	return strings.HasPrefix(name, "recall-") || slices.Contains([]string{"one-recall-check", "depth-constant", "dry-run-stand-in"}, name)
}

func refuseRecallCheckFlags(given map[string]bool) error {
	var refused []string
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if recallCheckFlag(name) {
			refused = append(refused, "-"+name)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return fmt.Errorf("a campaign runs no recall check, so its flags are refused, drop them: %s", strings.Join(refused, ", "))
}

func campaignCommand(ctx context.Context, args []string, deps campaignDeps) error {
	fs := newCommandFlagSet("campaign", "-state <dir> -table <table.json> -dump-bucket <bucket> -dump-prefix <prefix> -dump-snapshot <RFC 3339> <inputs...> | -state <dir> -table <table.json> -dry-run -seed-manifest <replay manifest> -seed-issue <key> <inputs...> | -state <dir> -resume [-namespace <namespace> -context <context> -campaign <id>] [-dump-bucket <bucket> -dump-prefix <prefix> -dump-snapshot <RFC 3339>] [-second-run NAME ...]",
		`Runs the campaign of candidate Cloud SQL shapes at ten times from the issue pod, holding no Cloud SQL
administration of its own: every copy, clone, instance step and replay is a Job in -namespace that
cluster.sh run-job --create --own-names makes, named <campaign>-d<dump>-c<copy> or
<campaign>-d<dump>-w<wave>-r<run>, at most 30 characters, which is also the run id its framed files
carry.
Before each copy or run Job, the campaign creates its <job>-end cleanup Job and waits up to ten minutes for one ready pod and a log announcing that run's exact name and cleanup time.
The same wait applies to a cleanup Job found after a crash between the two creates.
If that wait fails, the cleanup Job is deleted and no run Job is made.
No campaign runs a recall check: its flags (-recall-..., -one-recall-check, -depth-constant and
-dry-run-stand-in) are refused, and what the steps below say of a check does not apply.
In order:
  1. At its start, the catalog snapshot pair, from -catalog-store gs://BUCKET[/PREFIX] with this
     pod's own Google identity (Cloud Storage's JSON API: the objects snapshots/<start>.json under
     it, read from the newest backwards until the pair is read) or from -catalog-snapshots DIR, one
     of the two: the newest usable snapshot with a usable one started 50 to 70 minutes before it
     and no counter fallen between them, and the newest such one, as neighbour-profile chooses
     them, each snapshot not usable skipped and each pair whose counter fell passed over, with why. Only
     the pair's two files are kept, in -state's inputs/catalog-snapshots, and state.json keeps the
     source and each snapshot's time, completeness and hash; no Job and no file to attach takes the
     pair. A counted campaign whose store or directory holds no usable pair, or a pair either of
     whose snapshots is more than 7 days old, makes nothing and keeps no state: it posts what the
     store or directory holds FOR INFRA-9502'S ARCHITECT and exits 1, to be started again once a
     pair is there. A dry run with no usable pair runs on the profile's seed sizes, and its result
     says so. -neighbour-profile must record the pair the campaign holds (sizes.older and
     sizes.newer), or seed sizes in a dry run with none: a profile of another pair, or of seed
     sizes beside a usable pair, is refused naming both, to be made again with neighbour-profile.
     neighbour-schema runs once in
     the pod with -catalog-snapshots the kept pair. -resume keeps the pair, however old it is by
     then. Before the first create: production's instance must not start with -instance-prefix;
     -harness-loadgen's stub-embed -h must list -query-delays (the Jobs' stub draws production's
     query-embedding times); -base-commit must be git merge-base -server-commit origin/main in
     -repo (origin/main as -repo holds it). The registry is read at envoy:<base-commit> first,
     then envoy:test-<base-commit> only if the bare tag is not found; other failures refuse.
     The checks and result name the chosen tag and digest, which the base's control serves.
     -degraded-mark-evidence, request lines of the head's build, must
     hold a search answer carrying search_degraded=, the mark the void rule reads (a build that
     writes none would pass it unread); and a store migration of -server-commit in -repo
     (packages/envoy/internal/dispatch/store/migrations, an up migration naming related_checks)
     must add each of related_checks' cross_project_ms, cross_project_dropped and
     cross_project_drop_reason, the cross-project leg's readings (refused naming the missing ones;
     the base's control serves main's build, which needs none). The room for the runs' hub claims is
     the namespace's ResourceQuotas (requests.storage and persistentvolumeclaims, hard less used),
     within -campaign-storage-cap where given; every first run's least store must fit it whole
     (state.json's checks keep the read). -rehearsal-report names the rehearsal's shapes report, which
     a table that holds seed-shared and every counted campaign need: it must say that it is a
     rehearsal's and hold a judged run, of whatever commit, and the start prints that run, its commits
     and the file's SHA-256 for a person to read. A counted campaign needs -dry-run-shared too, the
     shapes report of seed-shared and its counted run's own judge report. A missing report, an
     uncounted run, and a missing deciding or void-list reading refuse the start, naming the run and line.
     Minutes above 105% of replay or neighbour schedules refuse completeness alone, never a run.
     That report needs a completed instances-after.json beside it, listed after
     all its runs and the campaign's last instance step, with no instance of that campaign left.
     Where an outside cause alone fills a search route's 1% in it, nothing is made (exit 5) until
     -resume -degraded-ruling brings the architect's ruling. Busy means no free search slot and
     counts outside the shape until that ruling accepts evidence that the shape alone caused it.
     Outside the dry run, from 165 s after the first
     dump's snapshot (Cloud Monitoring's delay before a Cloud SQL point is visible), each advance
     until it holds reads, with this pod's own identity, production's (-project's -prod-instance)
     transaction_count, statements_executed_count and tuples_processed_count by database from Cloud
     Monitoring (ALIGN_DELTA by minute) over the hour that ends at that snapshot, and stores every
     page as it came, one a line, with fetch.json's window, in -state's inputs/instance-load (a read
     that fails stores nothing and is said on stdout, as is one whose statements hold none of
     postgres's). Until it holds, copies are made but no counted run, and a run that waited past its
     24 hours is late from its own steps. It lists each database of the pair's newer snapshot, then
     each other one the series name, judged by neighbour-profile's idle rule: idle where it wrote no
     tuple (INSERT, UPDATE or DELETE) and ran at most 1.1 times postgres's statements in that hour,
     no series where it has none, load otherwise; state.json keeps each with its transactions,
     statements and tuples written. A neighbour database (neither the profile's dispatch_database
     nor a system database) that is not idle and had no series in the replayed hour (the profile
     records no replayed_series for it, or does not hold it), and each database the profile holds
     (held: one the newer snapshot cannot read, except one idle and not readable for want of CONNECT), holds every
     counted run until -resume -load-ruling REFERENCE brings INFRA-7170's architect's ruling, one
     for every such database, which state.json keeps with each database it covers; nothing holds a
     dry run. Each is posted FOR INFRA-7170'S ARCHITECT, one of the hour with its transactions,
     statements and tuples written beside postgres's statements, one the profile holds with why, and a
     queued run whose copy was ready in time and that the ruling's wait made late goes to the next
     dump late for that ruling (late_cause for_load_ruling in the plan), counting toward no stop and
     no hold. The result posts the pair (its source, each snapshot's time, completeness and hash,
     and each database the newer snapshot names with its state and reason), the sizes and per-table
     write shares the profile took from it, each idle database with its series, each database the
     profile holds with why, and each database
     of the hour with its load, posting no catalog definition; it and post-database.md name the
     stored pages and fetch.json to attach to the issue. cluster.sh catalog --namespace --image
     --out writes Cloud SQL's SKU list into
     -state's inputs/catalog.json once (state.json keeps its fetched_at, and a resume reuses it),
     and every shape-price call takes it as -catalog. It posts the campaign's instance-hours and
     their list price (estimate.json, estimate.md, and a line on stdout): each shape and ladder run
     priced zonal by shape-price, the alone case's neighbours' own instance by shape-price
     -neighbour-tier (the file shapes-report takes as -alone-extra), the first runs timed by
     campaign-plan with -price,
     each prepared copy for -copy-time and 26 hours after it, and each copy made from it until the
     sweeper deletes it.
     Preparation's 1x clone is priced for -m1-life, capped at the copy's life.
     Its default is 12h, and prepare records its delete time in prepare.json.
     A meaning-graph build still running five minutes before that time stops preparation.
  2. On each dump, before its first restore, the copy's table and column classification
     (copyCatalogRuleFailures) on -rules-seed-dsn-file, a seed the run's build migrated (one
     without -server-commit's newest migration is refused), and
     -harness-loadgen's meaning-bounds -repo -commit at -server-commit, whose bounds by kind (and
     record) state.json keeps for the dump. Then the
     dump's copies at once, as prepare Jobs: the prepared copy on PD_SSD at -copy-tier, the A'
     copy on the A' shapes' disk at -hyperdisk-copy-tier with -aprime-sql before the multiply, and
     a restore straight onto a disk for each shape the last report's next_dump_routes name; each
     at -copy-storage-gb, with -neighbour-profile and the file neighbour-schema wrote once (from
     -neighbour-schema-args and the kept pair, at -repo) where a shared shape clones it. Every copy
     is followed until
     the prepared copy is ready, whose runs clone from then; the copies still under way end beside
     the waves, each one's runs made once it is ready. Once the prepared
     copy is ready, one derive Job for each derive the table's derived shapes share. For each copy,
     its ready time (prepare.json's frozen_at, derive.json's finished_at) and the highest memory use
     of its instance in each step its record times (Cloud Monitoring's memory/total_usage), kept in
     state.json. A failed prepared copy stops the campaign; another failed copy stops the shapes it
     serves. Each copy prepare makes (the prepared, the A' and each restore straight onto a disk)
     makes no clone where its prepare.json breaks the rule of the head's search index:
     search_index_build failed, search_items_search not ending with USING gin (project_key, kind,
     search) WITH (fastupdate=off), or search_items_search_next or search_items_search_old left.
     The campaign posts it with that read, FOR INFRA-7302'S ARCHITECT AND INFRA-7170'S ARCHITECT,
     in its output and its result, and holds its derives and its runs, unplaced, until -resume
     -search-index-fix brings INFRA-7302's fix; a run that wait makes late goes to the next dump
     late for that fix (late_cause for_search_index_fix in the plan), counting toward no stop and
     no hold. Where a prepare.json holds graph_reads, the depth of the graph walk that the copy chose
     goes into each run at the server's commit as --dispatch-env, one depth for the whole campaign;
     where a copy chose none, or another than the campaign's, every queued run waits until -resume
     -walk-depth brings the word (late_cause for_walk_depth, the same way). Each derive and shape is given the prepare.json of the copy it clones from (a derived
     copy's runs, its prepared copy's) as --prepare-record, and once the fix came
     --search-index-fix. Each Job that makes an instance (a prepare, a derive or a run) carries
     production's database flags, read from the Admin API for its create (production-flags.json in
     the Job's directory, --production-flags), and holds its instance to them before any load. A
     failed reading, or one that lists no flag, stops the campaign before that create; state.json
     keeps every reading (production_flags), and the campaign's output and its result name each
     change between two of them.
  3. Each wave is the runs one decision makes (on a dump's first wave the runs the last report's
     next_dump owes, a held shape ruled first, by the database owner or by the window's ruling, ahead, the rest
     longest waiting first; one owed for lost readings runs steps 1, 2 and the lost prewarm steps
     alone, whatever its price): at most six runs go at once across the waves, fewer where a run's
     fleet leaves fewer places, each place, as it frees, going to the first run in order whose copy
     is ready, so no place waits on a copy; the order is the owed runs, then campaign-plan's
     (-wave NAME:KIND, -price the estimate's monthly prices: the first runs, the cheaper first,
     -first-wave-waits's first run last, then the second runs and controls; a run's planned
     prewarm: -scope-bytes over the read rate of the shape's last step-1 prewarm, prewarm-rate.json,
     a cut one included, else -cold-read-rate; it orders the waves and decides the headroom steps,
     and judges nothing). Each run in its case's tenancy (shared: --neighbour-profile; alone:
     --drop-neighbours), a second run with its two controls (control: --base-build on the base
     commit's image; control-delay: --fault-delay 'GET /api/v1/search=2s'). campaign-plan times the
     wave from now, the runs beyond its places queued on them, each copy but the prepared one's runs
     named by -copy at its ready time, or, still under way, its Job's create plus -copy-time; on a
     dump's first wave, with -previous (the last report's next_dump, the owed runs alone), it
     decides whether the headroom steps fit; the campaign drops them too where a run's clone of a
     copy would come past that copy's --delete-after. A copy whose restore would start more than 24
     hours after the dump's snapshot is void and makes nothing, and its runs go to the next dump;
     the dry run's seed (-seed-manifest), whose parts, file artifacts of -seed-issue, cluster.sh
     seed-fetch fetches once into -state's seed-parts before the first restore (again, checking
     each, on a resume), and whose copies prepare restores (--seed-manifest, --seed-issue) in place
     of a dump's prefix and copies at multiple 1, each prepare Job with a carrier beside it in the
     issue pod, cluster.sh seed-carry, which copies the parts into its restore's pod (its end and
     output kept in -state's dumps/<n>/carriers; started again on a resume while its Job runs and it
     recorded no success; its error posted with its copy's failure), holds no dump of production,
     so its snapshot, the end of its replay window, bounds no copy. A
     run's 24 hours run from its copy's ready time, its copy.json's ready_at (n4-48's from the
     prepared copy's, its move taking no place): each run reuses the copy.json of the copy it clones
     (--reuse-copy, the A' copy's for an A' run, the prepared copy's for every other run, n4-48's
     among them), whose times shape.json copies, holds that copy to -prepare-args' --private-projects none
     and to -public-projects, and is given --start-by, that ready time plus 24 hours. Every run whose place
     frees in time for its clone and patch within its 24 hours (clone_fits) is queued and made once
     a place and its store's room free and its copy is ready, its args then (its instance's
     --delete-after counts from its create), whatever its planned prewarm; one that cannot be
     cloned and patched in them is never made, late for want of a place where the runs ahead of it
     held every place with room for its store until then (clone_fits false in the plan), else late
     from its own steps (copy_fits false), and with it its second run's or controls' not made yet
     (a second run and its controls move to the next dump together), and the plan, given to
     shapes-report, owes them to the next dump; a run that shape stopped past its --start-by is a
     late run, not a Job that ended. A copy that is deleted before it is ready, or before a run
     of it is cloned, sends its runs to the next dump, counting toward no stop and no hold; n4-48's
     move that fails or dies makes its runs late from their own steps. One that dies on two dumps
     in a row waits for INFRA-7170's architect's ruling (-copy-ruling), with both dumps' steps
     posted through this issue's architect.
     Just before a shared run's Job is made, neighbour-hours reads the hours of the other databases'
     load in production (-neighbour-releases names the releases that changed it), in
     neighbour-hours-gate.json. Where the calibrated hour no longer stands for that load, the run is not
     made and stays queued while the other runs go on. Once the run is judged, the hours are read again
     as of its replay's start, in neighbour-hours.json: shapes-report voids a shared run without that
     reading, or one it does not hold for. A run whose shape is alone needs neither. A rehearsal may go
     without -neighbour-releases, and then reads no hour.
     Each run is a shape Job: a clone of its copy set to its table shape, its case's neighbour load,
     its table settings (--dispatch-env), --wave and --run-kind, the dump's bounds as --graph-bound
     KIND>N or KIND>=N as meaning-bounds gives them (not on the base's control), the fleet's flags
     (the larger fleet's after a run void for a server's CPU), run.json's layout, and on a first run
     (first, rerun, ladder) -headroom where the plan keeps it and its prewarm steps (step 4). A run
     at the head's build also takes the settings production's deployment sets for its shape, each
     by production's rule from the shape's table entry, which cluster.sh sets on the servers' first
     start and keeps for each restart where the build's envoy-dispatch settings lists the setting:
     as --production-env, DISPATCH_MEANING_GRAPH_BUILD_MEMORY min(R/4, 7R/12 - S) of the tier's
     memory R and its shared_buffers S (Cloud SQL's default, a third of R),
     DISPATCH_MEANING_GRAPH_BUILD_CPUS an eighth of its vCPUs (at least 1),
     DISPATCH_MEANING_GRAPH_BUILD_WORKERS 0, DISPATCH_MEANING_PREWARM_SCOPE the shape's scope and
     DISPATCH_MEANING_PREWARM_SESSIONS the session count below at that scope, and, where the table
     gives the shape search_pages_warm_bytes, the setting of how much of search_items a server reads
     into the database machine's memory after a start (a ladder's tier, another machine than the
     shape it is made from, takes none). Every run, the base's
     control too, and every prepared copy also take DISPATCH_VERSION_PASS at -version-pass, off, so
     that no server packs stored versions in a measured hour. run.json's rule for it is "the value
     given with -version-pass", then -version-pass-reason's reason or, without one, the
     rehearsal's reason or "for a dry run". The base's control also takes
     DISPATCH_FILE_SEARCH all, as every shape's dispatch_env must give it: the record of each prepared
     copy has file_search all, and a new campaign refuses a table with a shape that gives another
     value or none. run.json's
     production_settings keeps each with its value, its rule and whether the build took it, and why
     not (shape.json's production_env). The
     table's restarts and stops run in order, each carrying DISPATCH_MEANING_PREWARM_SESSIONS at its
     own scope (the step's own DISPATCH_MEANING_PREWARM_SCOPE, else the shape's) beside its own
     settings, as KIND:NAME=VALUE,NAME=VALUE. The session count is the largest whose reads stay
     within a quarter of the shape's read IOPS and a quarter of its read MiB/s from the table, one
     session reading -prewarm-session-mibps in 128 KiB reads and, on the rerank scope, probing
     -prewarm-probe-ms at a time; each term rounded down, at least 1 (kept in the run's record). The
     shape's first step is the judged line and runs past 60 minutes, to its prewarm's end
     (--prewarm-past-60 its id, the kind or KIND-N for the Nth of a kind; --prewarm-scope-bytes the
     shape's -scope-bytes); the later steps end at -prewarm-duration, unjudged. Step 4's planned
     prewarm end is -scope-bytes over the step-1 rate times step 4's sessions over step 1's (the
     count the servers' first start carries), kept with the rate in run.json's step_4_plan.
     Each run's hub claims (--hub-claim-bytes, one replica's, over the store watch's 80%) hold, by
     -hub-growth's streams at the ten-times rate, each stream's growth over the run up to its
     max_bytes (a stream that discards new messages, or that the dry run read only once, at its
     max_bytes; one read once with no max_bytes refuses the start), within max_file_store: the
     replay before step 4 (each headroom step at its factor, every shape's 2-hour warm-up bound) and of step 4
     its least, 60 minutes, or its full, max(60 minutes, twice its planned end), within the
     instance's 35 hours less an hour. A run starts only where its least store's three claims fit
     the room the quota, read at each start with the running runs' claims given back, leaves less
     the running runs' stores; it takes its full store where the room holds it beside the other
     queued runs' least stores, else the largest store the room holds there, said on stdout and kept
     in run.json's hub_store (step 4 may be cut, a lower bound expected). A wave one of whose least
     stores the whole room cannot hold is refused, naming the bytes. In the dry run (-dry-run) no run
     takes --hub-claim-bytes: cluster.sh sizes its claims from every byte sent for
     --prewarm-past-60-size, the full step 4. For each run that waits for a place with its copy
     ready, one running run's prewarm step is told to end (run-job's runner's
     /work/steps/<step>/yield, once /work/steps/current names it), and cluster.sh skips its later
     steps. For every shape the measured warm-up lasts at least 30 minutes and at most 2 hours.
     The campaign reads the run's Cloud Monitoring minute means of CPU and minute disk-read
     counts. It ends the warm-up at the first complete minute whose last 10 minutes' mean disk
     reads are under 5% of the highest minute since load began, and whose mean CPU is within
     5 percentage points of the preceding 10 minutes. A missing minute is waited for, never zero.
     The campaign touches /work/steps/shape/warmup-done once; replay and neighbour drive open
     from that same file. The record's warmup keeps the minute readings and both means.
     At 2 hours the run starts its window in any case and records not settled.
     While the index swap under load is owed (once, and once more for each -swap-again), a
     first or second run of n4-48-inrow at the head's build takes the swap's bytes, the hub growth's
     2 hours, beside its full store where the room holds both, and is given --swap-index swap and
     --swap-index-bytes (the dry run's such run --swap-index first-commands, with no bytes): after
     its last step it writes /work/steps/swap-index/asked, and the campaign writes
     /work/steps/swap-index/answer, go only where the swap is owed, no run waits for a place, the
     host's recall attempt is done and no recall result of its copy waits for a fix or a decision
     (none does in the dry run, whose checks gate nothing), and its instance's life less an hour
     holds the servers' start's own 15 minutes and the swap's 2 hours; else skip with why, and the
     next such run takes it. A started swap's yield and fix-room files end it as they end step 4.
     The result posts each host's record (swap-index.json), or why it ran none; a dry run where no
     host ran the first commands fails, naming each host's refusal. Each run at the head's build of
     a copy whose recall check has no outcome yet
     (-recall-command) pauses after its measured step
     (--pause-after-measured, --pause-max all its instance's 35 hours less an hour leave after its
     clone, warm-up, window, headroom steps and step 4's least: room for an attempt and a rerun)
     and keeps its instance (--keep-instance) for a fix of the check; the campaign reads
     /work/steps/paused each poll, and deletes each kept instance with a Job of cluster.sh
     instance delete once its run ended and no fix of its copy's check can run on it.
     With -dry-run -one-recall-check -recall-host SHAPE, only that shape's first run hosts the prepared copy's shared check, reserves two attempts and pauses for it.
     A derived shape may host that shared check; A' and other copies keep their own checks and pauses.
     A pinned host that never reaches its pause leaves the named check owed, without transfer to another run.
  4. The first such run of a copy on a dump to pause hosts the copy's check, bounded at the check
     version's time, which is also the check's own limit (--check-limit), 30 minutes, the 60-second
     stop after that limit (--check-stop) and the 5-minute session bound (--deadline), and
     /work/steps/resume once the check ends; every
     other paused run is resumed at once. Every attempt runs the check's last version: the start's
     (-recall-command and its -recall-input files from -recall-commit, kept under
     inputs/recall/<hash>/), then each a fix or a new head brings; its record names its
     check_version (the hash of its files), check_commit (the commit they came from) and the fix
     it ran for, beside recall.json's hash of what ran. Campaign recall checks require
     -recall-launcher. The unchanged four-file launcher stages and builds once per server commit
     and version for -recall-goarch under -recall-build-lock and runs in the prepared writer with
     CB_RECALL_* env: the host's DSN and address, production's address, head and main commits,
     copy.json's multiple, each depth and constant at the server commit, each -recall-value,
     neighbour_prefix, instance_prefix and the copy's frozen_at (prepare.json's; a derived
     copy's is its prepared copy's), refused for a copy with none. A check
     that ended with no result (no recall.json, or its outcome no_result: a non-zero exit, no V
     line, a verdict word other than pass, miss, no_proof and invalid, a cut Job, an M line or
     depths other than those given) runs once more on the host's instance while the host is
     paused, bounded within its pause at the same bound, or after an attempt cut at its bound at
     what the instance's life leaves after the host's later steps; after that, or with the host
     gone, the next run of the copy to pause hosts it; where none is left, the copy's last record
     with no result is its -recall, else -host-lost COPY@SNAPSHOT, and its runs on the dump go to
     the next dump, counting toward no stop and no hold. A check's recall.json, with the dump's
     server commit and depths, is the copy's -recall. A check stopped at its limit is the copy's
     result and runs no more: a miss where a form that it had read to the end is below its floor,
     else incomplete_at_limit, no pass, with which the copy's runs count unless a check of any copy
     at the same server commit missed, and the shape then named is provisional, the recall at ten
     times not shown. One that ended control_never_falls or invalid
     holds the copy's runs with no rerun, an invalid one posted for the check's owner, its host
     going on at once, and runs again only for the owner's fix, -recall-fix on -resume: once the
     host's Job ended, on the instance it kept, with a full bound while the instance's life holds
     it (the host's step 4 ends where it would no longer fit after step 5), else on the next run of
     the copy at the head's build to end its step 2, else the copy's runs go to the next dump; every
     attempt runs with the fix named by then. A fix may be a later version of the check
     (-recall-version-command, -recall-version-input and -recall-version-commit), with its own
     -recall-version-time; a fix beside -server-commit, -base-commit and -dispatch-image is a
     server-code fix: the dump ends, the fixed copy's runs go to the next dump, and every run goes
     again at the new commit. A
     version, or a new head's, that takes an input no dry run passed (-recall-value,
     -recall-version-takes) runs no attempt until the recall part's dry run of it passes
     (-recall-version-dry-run): meanwhile the fixed copy's record is marked awaiting_dry_run,
     holding nothing and counting toward no stop, and the first run of a copy whose check waits for
     a host goes on and keeps its instance for the check, which runs there after its last step
     while its life holds a full bound, else on the copy's next run to pause; a dry run that did not
     pass makes the record invalid again, for the check's owner. A time whose attempt and rerun do
     not fit an instance's life is refused, before the first restore and for each later version.
     Every restore takes --mark-sql, --guard-sql and --neighbour-prefix. A check that exits 3 with a
     REFUSED|input| line naming an input the campaign passed, as the check names it, is the
     campaign's fault (fault campaign_input in its record, posted for the architect), and a second
     no result waits for a fix on its host's kept instance while that instance's life holds a
     bound, its runs moving to the next dump only once no run is left and the life holds none; a
     check that had no proof waits for -recall-decision, recorded with decided_by. A fix, a decision
     or a version's dry run on -resume takes up a campaign that stopped waiting for it. The dry run
     (-dry-run) needs a check, runs it as above at the head's values where -depth-constant maps
     them, else at its -dry-run-stand-in values (each value's source in its record), gives
     shapes-report -recall-not-gating (with each run's -planned-records, and a last report once
     every Job has ended), records the check's version and every input it passed in
     dry-run-check.json, which a campaign starts with (-recall-dry-run, refused for any other
     version, a missing input or a check that did not pass; a time other than the dry run's is held
     to the fit rule alone),
     and fails on a check with no result, one stopped at its limit, whatever it had read (it proves
     no version), a K line with walked_without_graph or
     graphs_not_as_specified above 0, a check that found no host, or a copy whose prepare.json does
     not show guard_before refused and guard_after passed. With -recall-only it is the recall part
     alone: no catalog, no estimate, the prepared copy only, which hosts its own check, no run, and
     its dry-run-check.json written whether or not the check passed.
     Each running run's files are read each -poll (job-files-fetch) until its measured step's have
     come, run-measured.json last of them; once a Job ended, its files, read again each poll until
     its last file came (at most 10 reads), a failed run's until each of its files is whole (at
     most 10 reads, after which the campaign goes on). A run's verdict is taken once its measured
     step ended and its copy's check has an outcome (the base's control waits for none), its later
     steps going on; a Job that ends after its measured step keeps its verdict and is given to shapes-report
     with -job-ended, counting toward no stop. No wave waits for another run's verdict: each
     verdict is judged as it comes and the decision taken then, the runs under way going on. In
     the pod: judge -job where the run replayed, held to the shape's disk limits from the table
     (-read-limit-iops, -read-limit-mibps, -write-limit-iops, -write-limit-mibps) and, but on the
     base's control, given -named-changes, with -session-spread, -sessions-floor and
     -busiest-session-limit where the start gives them; neighbour-cpu where its neighbour load ran; shape-price
     of its instance at the judge's db.disk.tenfold_gib (the shape's storage_gb where it replayed
     nothing), on Hyperdisk with -peak-iops and -peak-mibps, its reads' and writes' highest
     minutes added; run.json (from run-measured.json while the run goes on, and again once its
     final one came) gains the commits of the judge's report, the fleet and warmup where
     it holds none.
     In the dry run, each run that replayed must have measured the hub store's growth of a stream
     (hub-store.json's streams), or the dry run fails; each stream's largest is posted in
     hub-growth.json, the campaign's -hub-growth, a stream that shrank as 0 and one that every run
     read only once as unmeasured; and each search route's answers marked degraded
     (the judge's route.<route>.degraded.<class> and .degraded.meaning_partial.<cause> counts, over
     the answers its p99 counted), each class's and cause's largest share is posted in
     degraded-causes.json, each cause outside the shape that
     alone spends a route's p99 budget named for the database owner.
     Then shapes-report over every run judged so far with -table, -prepared, -derived, -plan,
     -recall, -host-lost, -job-ended, -alone-extra, -second-run, -taken, -held-ruling,
     -window-ruling, -stop-resolution, -case-none and -stopped: a shape two of whose runs in a row
     came to nothing, a Job that failed before its measured step among them, stops. A held shape the
     database owner sends to the window's ruling (-held-ruling SHAPE=window:REFERENCE) is posted
     for that ruling with the same basis, and runs on no dump until -window-ruling SHAPE=first or
     stop brings it. While a copy's recall check that missed stands on the campaign's server commit,
     read at its limit or not, no shape is named, whatever the other copies' checks: the miss voids
     the runs of its copy and of that copy's clones, those of a copy whose own check passed count,
     the runs under way end and are judged, no queued run starts, and the campaign stops, naming
     the copies that missed, those that passed and the commit. The architect and the check's owner
     decide by hand which of the two stands: -recall-decision COPY@SNAPSHOT=pass:REFERENCE takes the
     campaign up again on the same dump, =miss:REFERENCE records that the miss stands. The campaign
     asks for no new server commit: -resume takes one where they give it with the next dump's flags,
     as -server-commit, -base-commit and -dispatch-image, with the check version its commit carries,
     and the runs of the commit before it count no more. The report's
     output makes the runs owed now (rerun, second_runs, second_run_asked, each case's ladder_name,
     the table's shapes with no run yet, and a failed control again; none of a shape and kind under
     way, and none of a shape a copy served
     whose recall check passed on neither of two dumps in a row, copies_stopped, or ended
     control_never_falls or invalid, copies_held_check, posted for the architect), the end of the dump
     (the next dump owes the rest), or the outcome, once no run of the dump is under way: the named
     shape, once every shape has a counted run or a stop and the named shape's controls ran, or a
     stop whose reason is printed for the architect, as is each shape's stop.
  5. Every decision and every Job's name and state is written to -state's state.json, and with each
     file of -state a resume reads to the claim <campaign>-records off this pod, before it is acted
     on, a Job before its create. A write the claim does not acknowledge, tried twice within 15
     minutes with the records' pod made again where it is gone, ends the command before the act. So
     -resume after a replaced pod finds each Job in the namespace and follows it, makes one recorded
     but not made, reads again the files of one that ended, and never makes a run twice.
     The start makes the claim and its pod before anything else in the cluster and prints the claim's
     name and the resume command. With an empty or absent -state, -resume -namespace NS -campaign ID
     restores the records first, each file's SHA-256 checked, all of them or none: only at the path
     the campaign started with, since its state holds absolute paths, and only where -repo,
     -cluster-sh, -harness-loadgen, the DSN file and the build lock's directory exist again, naming
     each one missing. A -state older than the claim is refused, and so is a second process on the
     same records once another has written them. Never stored: the seed's parts, fetched again; an
     attempt's private recall files and local recovery, collected again from its own claim; the
     prepared recall stage, built again and held to the recorded binary; the catalog snapshot pair,
     read again from its source by hash where the neighbour schema is not made yet.
     The files that -up-args, -replay-args and -prepare-args name for the Jobs to carry are kept in
     -state's inputs under their own names, a stand-in's sample with only the fields it reads.
  6. Once a dump runs no more or the campaign ends, every Job made is followed to its end, its files
     read. Once the campaign ends, named or stopped, instances-after.json: the Cloud SQL instances whose
      name starts with -instance-prefix, from the Admin API as the pod's identity reads them.
      A listing with any campaign instance left is incomplete. Resume after its delete_after to
      list again without making a Job; a completed listing with none left stays unchanged.
      The result: shapes-result.md (each run's verdict, its Job, fleet and copy, the stops, the
      estimate, each run's files that it did not keep, missing or not applicable and why, each
      copy's steps and shapes-report's SHAPES.md), post-database.md (the named shape and the table)
      and post-storage.md (the storage variants' rows and the runs at the named shape
     with their controls), written after each report; posting them is the operator's. At the end the
     records' pod is deleted and their claim kept, which recall-dispose needs while an attempt's
     claim is retained; instances-after.json and shapes-result.md name it as left, with why and the
     loadgen campaign-records command that deletes it. instances-after.json and stdout also name each
     instance left on purpose (a derived copy's, a prepared copy's where the campaign stopped, and a
     run's clone kept for a fix of its copy's check),
     with why, the time the sweeper deletes it (delete_after) and the cluster.sh instance command
     that deletes it sooner, run as a Job. A dry run chooses no shape: its result files open with
     that and with how each copy's recall check ended.
Before a run's instance is made, the run is held to every line of the namespace's ResourceQuota that it
asks for, a dry run's too: CPU, memory, ephemeral storage, volumes, claims, pods and Services. What it
asks for at its most is cluster.sh shape --print-requests's sum over the manifests that it applies. What
is free is what the quota does not count yet, less -room-reserve and less what each Job under way asks
for and has not taken yet. A run that lacks room on a line waits, as one whose stores lack volumes does,
and a line on stdout names the line, what is free and what the run needs. A run that the whole quota
could not hold is refused before the first create.
Each shape run is given -sql-proxy-image, -sql-proxy-service-account and -sql-proxy-admin-address, so
that Dispatch's servers and the neighbour load connect through Google's Cloud SQL Auth Proxy as
production's do, with -driver-sql-proxy-cpu and -driver-sql-proxy-memory for the driver's and
-sql-proxy-cpu and -sql-proxy-memory for each server's, but where the run's fleet gives its own in the
table's args (--sql-proxy-cpu, --sql-proxy-memory). state.json keeps them, and a resume takes them from
there. A campaign that is no dry run is refused without them and -sql-proxy-version, production's, which
each shapes-report takes: it voids a run that connected any other way. A dry run may go without, and its
shapes-result.md then says that it connected directly.
Each shapes-report takes -schedule too, and voids a run whose replay was not spread over the minutes of
the hour as that schedule is, but for a rehearsal on the replay seed, which sends no hour.
-public-projects FILE, required with a dump, holds the projects that are public in production, as
public-projects.sql read them at most 24 hours ago. Each prepare, derive and shape Job takes it. One that
would check its copy past those 24 hours, as planned, is not made: the campaign exits 5, its other Jobs
going on, and takes a newer file with -resume. Where the file lacks a project of the dump's copies, those
copies are gone, each with the command that deletes it, and the campaign exits 4 for the next dump.
-title-check-accept LIST, required with each dump and with the seed, names the columns in which the title
check of a copy of that dump finds a session's title or folder and which hold text that people or agents
wrote themselves, as table.column, comma-separated. A copy stops at any other such column after its restore
and is lost. A list is read from one dump and holds for that dump alone; session_titles.title is refused.
Exits 0 with a named shape or, for a dry run, once its rule ended at one, 3 when the campaign
stopped (the reason on stdout and in state.json's outcome), 4 when the dump's runs ended and the
next dump owes the rest (resume with that dump's -dump-bucket, -dump-prefix and -dump-snapshot),
5 when no Job is under way and the runs wait for an input only -resume brings (a fix, a decision, a
version's dry run, the database owner's ruling on the dry run's degraded causes, INFRA-7170's
architect's ruling on a database's load at the first dump's hour, INFRA-7302's fix of a copy's
search index build or an hour that stands for the other databases' load, named on stdout), or when a running run's data cache has had no reading for 10
minutes, its Jobs going on (resume once Cloud Monitoring answers for it), 6 with -google-later where
the campaign goes on only with a reading at Google (resume where one can be made), 7 with -hand-over
once it waits for the cluster alone (resume with -google-later), 1 on an error
(resume once it is fixed), 2 for a flag it refused. -resume takes only -state, -namespace and -context with
-campaign, -hand-over or -google-later, the next dump's flags, -second-run, -taken, -held-ruling, -window-ruling, -stop-resolution, -case-none,
-degraded-ruling, -copy-ruling, -load-ruling, -neighbour-releases, -search-index-fix, -walk-depth, -recall-fix with its
version's -recall-version-command, -recall-version-input, -recall-version-commit,
-recall-version-time, -recall-version-takes, -recall-value and -recall-version-dry-run,
-recall-version-dry-run alone, -recall-decision, a corrected -depth-constant or -dry-run-stand-in,
-poll, -campaign-storage-cap with -campaign-storage-cap-source (0 drops the cap), -room-reserve, and
-server-commit, -base-commit and -dispatch-image with the next dump's flags after a missed recall
check, or beside a server-code fix, with the version flags of the check their commit carries.`)
	stateDir := fs.String("state", "", "the campaign's state directory, which holds state.json, its inputs, its runs and its result (required)")
	campaignID := fs.String("campaign", "", "with -resume and an empty or absent -state, the ID of the campaign whose records are restored into it from the claim <id>-records of -namespace")
	handsOver := fs.Bool("hand-over", false, "end this process with exit 7 as soon as the campaign waits for the cluster alone, with production's database flags read, for a process with no Google identity to take up with -resume -google-later")
	googleLater := fs.Bool("google-later", false, "with -resume, after a -hand-over at most 24 h old: read nothing at Google, record each reading left out with its times, count no run, and end with exit 6 where the campaign goes on only with such a reading; production's flags are those of the hand-over, or newer ones in the ConfigMap <campaign>-production-flags")
	resume := fs.Bool("resume", false, "take the campaign in -state up again: follow its Jobs, make those recorded but not made, read the files of those that ended")
	tablePath := fs.String("table", "", "the shape table: each shape, each case's ladder of larger tiers (ladders: {shared: [...], alone: [...]}, each tier run as CASE-VCPUS) and the fleet (required)")
	dumpBucket := fs.String("dump-bucket", "", "the bucket of the masked dump (required to start but with -seed-manifest; with -resume, a next dump's)")
	dumpClaim := fs.String("dump-claim", "", "in place of -dump-bucket, the claim of -namespace that holds the dump of a scrubbed copy, which each copy goes on with at its multiple and does not scrub again")
	dumpManifestSHA256 := fs.String("dump-manifest-sha256", "", "the SHA-256 of that dump's manifest.json, which each copy's restore holds it to (required with -dump-claim, refused without it)")
	dumpPrefix := fs.String("dump-prefix", "", "the dump's prefix in -dump-bucket, dumps/<snapshot>/, or its folder in -dump-claim (required with either)")
	dumpSnapshot := fs.String("dump-snapshot", "", "the dump's snapshot, RFC 3339; of a scrubbed copy's dump, the snapshot of the dump that the copy was made from (required with -dump-bucket and -dump-claim)")
	acceptDumpReason := fs.String("accept-dump-reason", "", "why each copy's restore takes the dump though it is more than 24 hours old, one line, which the copy's record gives with -dump-snapshot as the one snapshot taken so (default: an older dump is refused)")
	seedManifest := fs.String("seed-manifest", "", "with -dry-run, in place of -dump-bucket, -dump-prefix and -dump-snapshot, the named day's replay manifest whose seed (seed.dump_sha256) the dry run's copies restore and copy at multiple 1; the end of its replay window is the dump's snapshot, which bounds no copy")
	seedIssue := fs.String("seed-issue", "", "the issue whose file artifacts the seed's parts are, which the campaign fetches through Dispatch's API (required with -seed-manifest)")
	logView := fs.String("log-view", "", "the Cloud Logging view that the campaign reads its Jobs' logs through, projects/<p>/locations/<l>/buckets/<b>/views/<v> (required)")
	project := fs.String("project", "", "the Google project whose Cloud Logging and Cloud Monitoring hold the Jobs' logs and the instances' series (required)")
	prodInstance := fs.String("prod-instance", "", "production's Cloud SQL instance, which must not start with -instance-prefix (required)")
	prodAddress := fs.String("prod-address", "", "production's Cloud SQL address, which every Job's target guard refuses (required)")
	instancePrefix := fs.String("instance-prefix", "", "the prefix of the scratch instances, the only ones the tool acts on (required)")
	toolConfigMap := fs.String("tool-configmap", "", "the namespace's ConfigMap that holds the scratch-instance tool's script (required)")
	toolKey := fs.String("tool-key", "", "the key of -tool-configmap that holds the script (required)")
	sqlProxy := campaignSQLProxyFlags(fs)
	scratchSQLImage := fs.String("scratch-sql-image", "", "the tool's image by digest, in place of cluster.sh's pinned one (default: cluster.sh's)")
	namespace := fs.String("namespace", "", "the namespace the Jobs and the campaign's records claim are in (required to start; with -resume, beside -campaign)")
	kubeContext := fs.String("context", "", "the kubeconfig context of the cluster that holds -namespace: a start and each -resume are refused where kubectl's current context, which every call of the campaign and of cluster.sh acts in, is another (required to start; with -resume, beside -campaign, but not with -google-later in a Job, which has no kubeconfig)")
	storageCap := fs.String("campaign-storage-cap", "", "the storage the runs' hub claims may hold together, in bytes or as a Kubernetes quantity such as 2052Gi, within the namespace's quota, while a wait posted elsewhere caps it; with -resume, a new cap, 0 to drop it (default: none, the quota alone)")
	var roomReserve campaignAsk
	fs.Func("room-reserve", "what each run leaves free of the namespace's ResourceQuota for its other tenants, as `LINE=AMOUNT[,LINE=AMOUNT...]`, LINE one of cpu, memory, ephemeral-storage, storage, persistentvolumeclaims, pods and services, for example cpu=21,memory=51Gi; with -resume, a new reserve in place of the campaign's (default: none)", func(v string) (err error) {
		roomReserve, err = parseRoomReserve(v)
		return err
	})
	storageCapSource := fs.String("campaign-storage-cap-source", "", "where the wait that caps the runs' storage is posted (required with -campaign-storage-cap)")
	recallLauncher := fs.Bool("recall-launcher", false, "run -recall-command's unchanged stage/build/run launcher with its three original -recall-input files; required with -recall-command, -recall-goarch and -recall-build-lock")
	recallEvidenceGiB := fs.Int64("recall-evidence-gib", 20, "unmeasured private evidence allowance in GiB per prepared recall attempt; its PVC adds 30% free space, rounded up to GiB")
	recallRootIssue := fs.String("recall-root-issue", "", "the root issue whose architect records each retained recall attempt's last use across every consumer; recall-dispose refuses an attestation that names another, and a root that Dispatch does not name the top of -issue's tree (required with -recall-launcher)")
	issue := fs.String("issue", "", "the campaign's own Dispatch issue, of a number of at most four digits: each run's number in its servers' log lines begins with it, and recall-dispose reads the top of its tree from Dispatch and refuses a -recall-root-issue that is not that top or is this issue (required)")
	hubGrowth := fs.String("hub-growth", "", "the dry run's hub-growth.json, or a hub-store.json of its measured step: each stream's growth_bytes_per_hour at the ten-times rate, its max_bytes and discard, and the hub's max_file_store, from which each run's hub claims are sized (required but with -dry-run)")
	degradedRuling := fs.String("degraded-ruling", "", "with -resume, the reference of the database owner's ruling on the dry run's degraded causes outside the shape that alone spend a search route's p99 budget, without which no run starts")
	rehearsalReport := fs.String("rehearsal-report", "", "the rehearsal's shapes.json, as the commit that ran it wrote it (required before seed-shared and before runs at ten times)")
	dryRunShared := fs.String("dry-run-shared", "", "seed-shared's shapes.json, with its counted run and report.json (required before runs at ten times)")
	catalogStore := fs.String("catalog-store", "", "gs://BUCKET[/PREFIX], the store of agent-infra's catalog snapshots, each an object snapshots/<start>.json under it, which the campaign lists and reads at its start with this pod's own Google identity, from the newest backwards until it holds the pair, and keeps only the pair in -state's inputs/catalog-snapshots (one of it and -catalog-snapshots is required to start)")
	catalogSnapshots := fs.String("catalog-snapshots", "", "a directory of catalog snapshots, one .json file a CronJob run, in place of -catalog-store, for a test or a pair fetched by hand")
	loadRuling := fs.String("load-ruling", "", "with -resume, the reference of INFRA-7170's architect's ruling on each database that holds the counted runs: each not idle in the hour that ends at the first dump's snapshot that had no series in the replayed hour, and each the neighbour profile holds, without which no counted run starts; one ruling answers every such database")
	dryRunSteps := fs.String("dry-run-steps", "", "the dry run's prepared copy's prepare.json, each step's start and end at multiple 1, posted beside each question for the window's ruling (required but with -dry-run, whose own prepared copy's are)")
	tenTimesSteps := fs.String("ten-times-steps", "", "the record of a copy made at ten times, its steps as prepare.json gives them, such as the harness's own ten-times copy's where it has run, posted beside each question for the window's ruling (default: the dump's prepared copy's own)")
	dryRun := fs.Bool("dry-run", false, "this campaign is the dry run: its runs' hub claims are sized from every byte sent, and each run that replays must measure the hub store's growth by stream, posted in hub-growth.json")
	schedule := fs.String("schedule", "", "loadgen mix-fetch -schedule-hours's schedule of the replayed hour, schedule-<day>T<HH>.json, whose minutes every run's measured step replays from the window's first minute: the busiest minute its eighth, or its last in a shorter window, the window inside the hour (required but with -rehearsal)")
	scheduleFullCount := fs.String("schedule-full-count", "", "where the hour's full count of request lines is posted, which the result names beside the schedule's counts (with -schedule)")
	rehearsal := fs.String("rehearsal", "", "with -dry-run, why this dry run is a rehearsal: it runs with no -schedule, and its result and shapes reports say so, so none of its records is the dry run's")
	fs.Bool("no-recall-check", false, "accepted, and changes nothing: no campaign runs a recall check, and no check gates a verdict")
	recallOnly := fs.Bool("recall-only", false, "with -dry-run, the dry run's recall part alone, for a check version that takes an input no dry run passed (-recall-value or -depth-constant): the dump's prepared copy, made, marked and frozen, hosts its own check with every input, and no run is made; its dry-run-check.json, written whether or not the check passed, is what -resume -recall-version-dry-run takes")
	oneRecallCheck := fs.Bool("one-recall-check", false, "a copy derived from the prepared copy, a clone of it with the same rows and graphs, runs no recall check of its own: the prepared copy's decides its runs (default: each copy runs its own)")
	recallHost := fs.String("recall-host", "", `with -one-recall-check, the ordered table shapes whose first runs may host the prepared copy's shared check, separated by commas.
Only a named host reserves two attempts and pauses.
A counted campaign uses the next named host only if an earlier host is lost before its pause.
A dry run takes one host and never transfers its check.
Other copies keep their own checks.`)
	noControls := fs.Bool("no-controls", false, "plan each second run alone, without its two controls (default: each with both)")
	firstAlone := fs.String("first-alone", "", "the table shape whose first run goes alone, or several with a comma between them; its derived copy may move, but no other move or run starts until -first-passed, or -first-auto releases it")
	leaveInstance := fs.String("leave-instance", "", "the shape, or several with a comma between them, whose first run leaves its instance up when it ends well, for a test of the operator's; it is deleted at its delete-after unless the operator deletes it sooner")
	firstPassed := fs.String("first-passed", "", "with -resume, the reference of the word that the run of -first-alone went well enough for the others to start, given while it still runs or once it has ended")
	firstAuto := fs.Bool("first-auto", false, "release the other planned runs automatically after the one -first-alone replay: on a pass or no usable result, or by the actual copy's computed review cutoff")
	firstCutoff := fs.String("first-cutoff", "", "an RFC3339 review cutoff no later than the computed one, given at start or with -resume before the first run's Job exists.")
	firstPause := fs.String("first-pause", "", "with -resume before the cutoff, the reference of one concrete repair pause, with its fixed -first-review")
	firstDefect := fs.String("first-defect", "", "with -resume, the reference of a common defect that holds the other runs even past -first-review until -first-passed")
	firstReview := fs.String("first-review", "", `with -first-pause or -first-defect, a future RFC3339 review time.
A repair pause has one fixed review time.
A common defect stays held until -first-passed.`)
	clusterSh := fs.String("cluster-sh", "", "the cluster.sh whose run-job --create makes each Job (required)")
	image := fs.String("image", "", "the loadtest image the Jobs run, REF@sha256:<digest> (required)")
	dispatchImage := fs.String("dispatch-image", "", "the head's Dispatch build every run but the base's control serves, REF@sha256:<digest> (required)")
	baseCommit := fs.String("base-commit", "", "the main commit the head's build merged, as the storage change's post names it, whose image the base's control serves: the full commit, which must be git merge-base -server-commit origin/main in -repo (required)")
	jobDeadline := fs.Duration("job-deadline", 36*time.Hour, "each Job's activeDeadlineSeconds, which every pod of a copy's or a run's Job takes and which must outlast a run's instance (-run-life); a prepare's Job takes at least 85 hours, more than any preparation needs")
	copyLife := fs.Duration("copy-life", campaignCopyDeleteAfter, "how long after its create the sweeper deletes a copy's instance: what a copy costs at most is this time at its price. At most 191 hours. The campaign deletes a prepared copy itself, 26 hours after it is ready or sooner, but not the one that -keep-copy names; a copy made from a prepared one lives 35 hours at most")
	m1Life := fs.Duration("m1-life", campaignCloneLife, "the preparation's 1x clone's life, in whole minutes or hours from 30m, capped at the copy's delete time; a graph build still running five minutes before that time stops preparation")
	afterMultiply := fs.Duration("after-multiply", campaignAfterMultiply, "the time that prepare's own steps after the multiply may take, in whole minutes or hours: the multiply stops after a replica whose forecast leaves less than this and the 26 hours of the copy's runs before its delete time, or before its 84th hour where it lives longer (prepare's --multiply-end-by)")
	indexAllowance := fs.Duration("index-allowance", campaignIndexAllowance, "the time that the multiply's own steps after its last replica may take, in whole minutes or hours, which that forecast adds")
	prepareStopFirst := fs.Float64("prepare-stop-first", 0, "the dollars that a copy's whole preparation, its 1x clone with it, may cost: prepare stops after the multiply's first replica where its forecast passes them (required but for a dry run)")
	prepareHours := fs.String("prepare-hours", "", "the hours of a preparation's parts for its forecasts: "+campaignPrepareParts+", the last from the ready copy to the end of the first runs; a part goes on at its limit and the log says so, and limits that cost more than -prepare-stop-first are refused (required but for a dry run)")
	firstRunsBy := fs.String("first-runs-by", "", "the UTC time by which the first runs should have ended; prepare's log says beside each forecast of the money how far they are from it, and nothing stops for it (required but for a dry run)")
	runLife := fs.Duration("run-life", campaignDeleteAfter, "how long after its create a run's instance is deleted, and 20 minutes later whatever is left of the run: what a run costs at most is this time at its price; a life too short for a shape's planned steps is refused")
	upArgsFile := fs.String("up-args", "", "a JSON array of up's flags every Job takes, such as --listener-image; none the campaign sets (required)")
	replayArgsFile := fs.String("replay-args", "", "a JSON array of replay-mix's flags every shape Job takes, such as --mix and --rate-multiple; none the campaign sets (required). "+
		"With a load by agents it also names, for each factor F of -headroom, --headroom-mix F=FILE: the load of the same week and hour (of F-HH: the hour HH) for F times the agents, which the runs with headroom steps take; and --headroom-edit-documents F-HH=FILE the edited documents of the hour HH, in place of those of --edit-documents, and --headroom-mix-items F-HH=FILE the items that production's requests of the hour HH named, without which that step draws from none")
	publicProjectsPath := fs.String("public-projects", "", "the projects that are public in production, as public-projects.sql reads them (required with -dump-bucket and -dump-claim, refused with -seed-manifest); with -resume, a newer reading, which each Job made from then on takes")
	titleColumns := fs.String("title-check-accept", "", "the columns that the title check of this dump's copies may find a session's title or folder in, table.column, comma-separated (required with -dump-bucket and with -seed-manifest); with -resume and no dump, the list that each copy made from then on takes")
	prepareArgsFile := fs.String("prepare-args", "", "a JSON array of prepare's flags every copy takes, such as copy's --multiple, with --private-projects none; none the campaign sets, but --before-multiply-sql FILE where the table holds no A' shape (required)")
	aprimeSQL := fs.String("aprime-sql", "", "the SQL that turns A into A' on the A' copy, before its multiply (required with an A' shape)")
	neighbourProfile := fs.String("neighbour-profile", "", "neighbour-profile's output, which the copies' neighbour databases and the shared runs' load take, made from the catalog snapshot pair the campaign reads, or from the dry run's seed sizes where it reads none (required with a shared shape)")
	neighbourSchemaArgs := fs.String("neighbour-schema-args", "", "a JSON array of neighbour-schema's flags but -profile, -repo, -out and -catalog-snapshots, such as -schema-at COMMIT and -release SET=COMMIT: the releases whose schemas the neighbour databases take (required with a shared shape)")
	neighbourTier := fs.String("neighbour-tier", "", "the calibration's final neighbour-cpu.json, whose tier shape-price -neighbour-tier prices as the alone case's neighbours' own instance, beside -neighbour-profile (required with a shape alone)")
	neighbourTierRuling := fs.String("neighbour-tier-ruling", "", "the ruling on a -neighbour-tier whose calibration missed its CPU limit in the target's highest minute alone, VALUE,REFERENCE as shape-price takes it; state.json and shapes-result.md then name the miss and the ruling (default: such a calibration is refused)")
	neighbourReleases := fs.String("neighbour-releases", "", "the releases of the other databases' services, the file neighbour-hours takes as -releases: a JSON list of {at, share, what}, [] where there was none (required with a shared shape, but with -rehearsal); with -resume, a newer file, which every later reading of the hours takes")
	firstWaveWaits := fs.String("first-wave-waits", "prod-32", "the shape whose first run takes its place last of the runs whose copy is ready (campaign-plan's -seventh), so it waits for the first place to free where those runs outnumber the places")
	var heldRulings repeatedValues
	fs.Var(&heldRulings, "held-ruling", "with -resume, the database owner's ruling on a held shape as SHAPE=RULING:REFERENCE, RULING stop, first (its owed run goes first on the next dump) or window (its window goes to the window's ruling, posted with its basis, and it runs on no dump until -window-ruling), and the ruling's reference (repeated, each of a shape's holds taking the next)")
	var windowRulings repeatedValues
	fs.Var(&windowRulings, "window-ruling", "with -resume, the window's ruling on a held shape the database owner sent to it, as SHAPE=RULING:REFERENCE, RULING first (pending again, its owed run first on the next dump) or stop (it stays out, failed for its case's ladder), and the ruling's reference (repeated, one for each hold sent there)")
	var stopResolutions repeatedValues
	fs.Var(&stopResolutions, "stop-resolution", "with -resume, a stopped shape's posted resolution as SHAPE=REFERENCE (the database owner's spec text, say), given to shapes-report (repeated)")
	var caseNone repeatedValues
	fs.Var(&caseNone, "case-none", "with -resume, a case, shared or alone, that the database owner's spec says names none, as CASE=REFERENCE where the spec is posted, given to shapes-report (repeated; the last for each case holds)")
	copyTier := fs.String("copy-tier", "", "the tier the PD_SSD copies are built on, the largest of their series (required)")
	hyperdiskTier := fs.String("hyperdisk-copy-tier", "", "the tier a copy on Hyperdisk is built on, the largest of its series (required with a Hyperdisk shape)")
	copyStorageGB := fs.Int64("copy-storage-gb", 0, "the copies' disk in GB (default: the table's storage_gb; a run's clone is raised to the table's)")
	copyTime := fs.Duration("copy-time", 0, "the estimate's time from now until the copies are ready (required)")
	clone := fs.Duration("clone", 0, "the time to clone a copy and set the clone's shape, for campaign-plan (required)")
	warmup := fs.Duration("warmup", 0, "the measured warm-up's minimum, from 30m to 2h; it ends by disk reads and CPU, at 2h at most (required)")
	window := fs.Duration("window", 0, "each run's measured window, replay-mix's --duration (required)")
	scopeBytes := campaignPerShape{flag: "scope-bytes"}
	fs.Var(&scopeBytes, "scope-bytes", "the copy's bytes in a run's prewarm scope, as the dry run read them, a NUMBER for every run, or NAME=NUMBER for one shape's or ladder run's (the number alone is required)")
	coldReadRate := campaignPerShape{flag: "cold-read-rate"}
	fs.Var(&coldReadRate, "cold-read-rate", "the dry run's cold read rate of a run's prewarm in bytes a second, until the shape's own step-1 prewarm gives one: a NUMBER for every run, or NAME=NUMBER for one shape's or ladder run's (the number alone is required)")
	headroom := fs.String("headroom", "1.2,1.5", "a first run's headroom factors, comma-separated, each one more replay-mix step at that times the rate, and F-HH, such as 1-07, one with the load of the hour that begins at HH:00Z on the same day; empty for none")
	headroomDuration := fs.Duration("headroom-duration", 15*time.Minute, "each headroom step's length")
	memorySplit := fs.String("connection-memory-split", "", "the shape whose first run takes cluster.sh shape --connection-memory-split: one more replay after the headroom steps, for -headroom-duration, that tells what a session of Dispatch's shared pool takes of the instance's memory from what one of its other pools takes, which no verdict reads (default: no run)")
	prewarmDuration := fs.Duration("prewarm-duration", 0, "the length of each restart step's window, which opens after a warm-up of -warmup (required with a shape's restarts)")
	prewarmAt := fs.Duration("prewarm-at", 0, "when a restart step's restart comes, counted from the start of the step's warm-up: more than -warmup and less than -warmup and -prewarm-duration together; it comes as far into the window, from when that really opens, as it is past -warmup (required with a shape's restarts)")
	sessionMiBps := fs.Float64("prewarm-session-mibps", campaignSessionMiBps, "one prewarm session's sequential read rate in MiB/s, from which a run's session count, its first start's and each restart's, is computed (default: 91.93 MB/s, one pg_prewarm of a 13.2 GB meaning graph beside 112 concurrent walks, on a disk inferred to be Hyperdisk Balanced)")
	probeMs := fs.Float64("prewarm-probe-ms", campaignProbeMs, "one rerank probe's 8 KiB read at queue depth 1, in ms, from which a run's session count on the rerank scope is computed (default: the planning figure for PD-SSD)")
	harnessLoadgen := fs.String("harness-loadgen", "", "the loadgen the Jobs' image carries, whose stub-embed must take -query-delays (default: this loadgen)")
	degradedEvidence := fs.String("degraded-mark-evidence", "", "request lines of the head's build, a log of a run of it while a meaning graph was cold, of which a search answer must carry search_degraded= (required)")
	rulesSeed := fs.String("rules-seed-dsn-file", "", "a file holding the DSN of a seed the run's build migrated, on which each dump's check for tables with no copy rule runs (required)")
	namedChanges := fs.String("named-changes", "", "judge -named-changes's file of the named changes the head's build carries, given to the judge of every run but the base's control (required)")
	spreadFile := fs.String(sessionSpreadFlag, "", "judge -session-spread's file of production's sessions in the hour that -schedule is of, given to the judge of every run (default: none)")
	sessionsFloor := fs.Int(sessionsFloorFlag, 0, "judge -sessions-floor, given to the judge of every run: the least number of different sessions that send a request in its window (default: reported and not gated)")
	busiestSession := fs.Float64(busiestSessionLimitFlag, 0, "judge -busiest-session-limit, given to the judge of every run: the largest share of the requests that one session may send, for example 0.022 (default: reported and not gated)")
	versionPass := fs.String("version-pass", "", "off, the value of DISPATCH_VERSION_PASS on every copy, so that no server packs stored versions in a measured hour (required, with no default; on is refused): each copy is prepared and each run made with it, the base's control too, each run's run.json records it, and a run whose record lacks it does not count")
	versionPassReason := fs.String("version-pass-reason", "", "why -version-pass has its value whatever production's is, which each run's run.json gives as its rule (default: none, and the rule names the flag, and a dry run as one)")
	serverCommit := fs.String("server-commit", "", "the commit of the head's Dispatch build, at which meaning-bounds reads each kind's exact-read bound and the depth constants (required; with -resume, the next dump's server commit where the architect and the check's owner gave one after a recall check missed, whatever its depths, or a server-code fix's)")
	repo := fs.String("repo", "", "the git repository holding -server-commit, which meaning-bounds reads (required)")
	floors := fs.String("floors", floorsTenfold, "judge -floors: tenfold at ten times, or none on a dry run's copy")
	recallCommand := fs.String("recall-command", "", "the recall check's unchanged four-file launcher, meaning-recall-check.sh, run on each copy's host run's instance through the prepared writer with CB_RECALL_* env; requires -recall-launcher (default: none, so the check does not run and every run of the head's build waits on it)")
	var recallInputs repeatedValues
	fs.Var(&recallInputs, "recall-input", "one of the three original files beside -recall-command's launcher: meaning-recall-check.md, api__meaning_recall_check_test.go and meaning_recall_contract_test.go.txt (repeated)")
	recallSource := fs.String("recall-source", "", "where -recall-command and its -recall-input files were posted, with their version (required with -recall-command)")
	recallCommit := fs.String("recall-commit", "", "the full commit -recall-command and its files came from, which the check's record names (required with -recall-command)")
	recallGOARCH := fs.String("recall-goarch", "", "the architecture of the recall check's pod's node, GOARCH of the prepared launcher's static Linux build (required with -recall-launcher)")
	recallBuildLock := fs.String("recall-build-lock", "", "the lock file every build in the issue pod takes, so the prepared launcher's build runs alone (required with -recall-launcher)")
	recallDryRun := fs.String("recall-dry-run", "", "the dry run's dry-run-check.json: the check version it ran (the hash of the check's files, never the server commit) and every input it passed, which must be this campaign's version, hold every input it passes and record no failure; a -recall-time other than the dry run's is held to the fit rule alone (required with a check but in the dry run)")
	recallTime := fs.Duration("recall-time", 0, "the recall check's given time, its posted time from a cold start and the limit each prepared check is stopped at, fixed before the runs: each attempt's Job is bounded at it, 30 minutes, the check's 60-second stop and the 5-minute session bound until a later version brings its own (-recall-version-time), a run that may host its copy's check pauses for all its instance's life leaves the check, and a time whose attempt and rerun, each with that stop and its private collection, do not fit an instance's life is refused before the first restore (required with a check)")
	readyMax := fs.Duration("ready-max", 30*time.Minute, "how long a counted copy's recall Job waits for the copy's search_items fill and pass indexes before its check (cluster.sh recall --ready-max): each attempt's Job and the host's pause for it hold it beside the attempt's bound, and the instance's life is read for the sum; a dry run's check waits for none (--dry-run)")
	afterHourBound := fs.Duration("after-hour-bound", 20*time.Minute, "item 2's bound after a run's measured step at INFRA-7302's head's build: how long the two queue counts may run from the first restarted Dispatch pod's readiness, which each such run takes as cluster.sh shape --after-hour-bound and the state records (INFRA-7302's architect may lower it from the dry run's drain and pass times; a higher one needs INFRA-7170's architect)")
	afterHourCollection := fs.Duration("after-hour-collection", 0, "the dry run's time of a measured step's collection, from its servers' stop to item 2's start, which campaign-plan adds before each such run's step 3 beside -after-hour-bound and -after-hour-restart (required but with -dry-run)")
	afterHourRestart := fs.Duration("after-hour-restart", 0, "the dry run's time of item 2's restart, from its scale-up to the first ready pod, which campaign-plan adds with them (required but with -dry-run)")
	depthConstants := map[string]string{}
	fs.Func("depth-constant", "a depth or other input of the check as NAME=REF: NAME <kind>_l, _d, _one or _x (L and D across every project, the one-project depth and the exact-read bound) of issue, ask, message, document and comment, or <kind>_t (the filter count bound), _cap (the capped scan's cap) or _r (the filter pass's row bound) of document and comment, and REF where the server build sets it, as meaning-bounds -constant reads it: store.MeaningGraphKinds[KEY].FIELD, a field of the kind whose Key is KEY, such as store.MeaningGraphKinds[issue].L (L, D, OneProjectDepth or ExactBound), or PKG.NAME, a constant (PKG a directory under packages/envoy/internal/dispatch/); read at each dump's server commit and passed to the check as -v NAME=VALUE (repeated; each of the 26 with a check)", func(v string) error {
		name, constant, ok := strings.Cut(v, "=")
		pkg, constName, dotted := strings.Cut(constant, ".")
		if !ok || !dotted || pkg == "" || constName == "" || !slices.Contains(campaignCheckNames(), name) {
			return fmt.Errorf("%q is not NAME=REF, NAME one of %s", v, strings.Join(campaignCheckNames(), ", "))
		}
		depthConstants[name] = constant
		return nil
	})
	neighbourPrefix := fs.String("neighbour-prefix", "", "the prefix of the neighbour databases' names, which every restore's guard and every check admit beside dispatch on a copy marked with an instance of -instance-prefix (required)")
	markSQL := fs.String("mark-sql", "", "INFRA-7302's step 0a, which marks each restored copy as the copy before anything else connects (required)")
	markSource := fs.String("mark-source", "", "where -mark-sql was posted, with its version (required)")
	guardSQL := fs.String("guard-sql", "", "INFRA-7302's block G1, the guard each restore runs before and after its mark (required)")
	guardSource := fs.String("guard-source", "", "where -guard-sql was posted, with its version (required)")
	var recallFixes repeatedValues
	fs.Var(&recallFixes, "recall-fix", "with -resume, the check owner's fix of a recall check that was invalid, had no result, had no proof, or named an input the campaign passed (its correction given with it), as COPY@SNAPSHOT=REFERENCE, the copy's instance and its dump's snapshot: every later attempt runs with it, and a held check runs again once, after its host's last step on the instance the host kept, with a full bound while that instance's life holds it, else on the next run of the copy to end its step 2 (repeated)")
	var swapAgain repeatedValues
	fs.Var(&swapAgain, "swap-again", "with -resume, INFRA-7302's architect's request on the issue for one more index swap under load, as the REFERENCE where it was posted: the next first or second run of n4-48-inrow at the head's build whose instance's life holds the servers' start's own bound and the swap's 2 hours runs it (repeated, one more swap each)")
	var recallDecisions repeatedValues
	fs.Var(&recallDecisions, "recall-decision", "with -resume, the decision by hand on a check that had no proof, or on one that missed on the campaign's server commit, as COPY@SNAPSHOT=pass:REFERENCE or COPY@SNAPSHOT=miss:REFERENCE: the copy's check on that dump, recorded with decided_by REFERENCE; a pass takes up a campaign that a miss stopped, a miss records that the miss stands (repeated)")
	copyJob := fs.String("copy-job", "", "the Job c<4 hex digits>-d1-c1 with which cluster.sh run-job prepared this table's copy from the same dump before the campaign: the campaign takes its ID from it, follows it or reads its files where it has ended, and makes no such copy itself")
	keepCopy := fs.String("keep-copy", "", "the one copy that this campaign prepares and another issue clones, as d<dump>-c<copy>, the end of its Job's name, given before its create. The campaign neither deletes it nor waits for it: who clones it deletes it, and its instance's delete time, -copy-life after its create, ends it at the latest. The clean-up Job spares it only where end-job.sh has the same name as --keep-copy. A second copy is refused")
	var copyRulings repeatedValues
	fs.Var(&copyRulings, "copy-ruling", "with -resume, the architect's ruling on a copy that was deleted on two dumps in a row (before it was ready, or before a run of it could clone it), as KEY@SNAPSHOT=REFERENCE, the copy's key (prepared, aprime, derive-N or restore-DISK) and the second dump's snapshot: the next dump waits for it (repeated)")
	var searchIndexFixes repeatedValues
	fs.Var(&searchIndexFixes, "search-index-fix", "with -resume, INFRA-7302's fix of a copy whose search index build broke the rule, as COPY@SNAPSHOT=REFERENCE, the copy's instance and its dump's snapshot: its derives and the runs still queued on it clone it from then on, each given --prepare-record and --search-index-fix REFERENCE (repeated)")
	walkDepth := fs.String("walk-depth", "", "with -resume, the word on how deep the server walks the meaning graphs, where a prepared copy chose no depth or another than the campaign's, as REFERENCE[,NAME=VALUE]..., where it was posted and the server's settings (none: its own depth): the campaign's one depth, which each run still queued gets as --dispatch-env, a control run of the base build none")
	recallVersionCommand := fs.String("recall-version-command", "", "with -resume and the one -recall-fix it is, the fix's own version of the check's script, which runs from then on beside its -recall-version-input files, each kept under its own name in inputs/recall/<the version's hash>/")
	var versionInputs repeatedValues
	fs.Var(&versionInputs, "recall-version-input", "with -recall-version-command, a file the fix's script reads beside it (repeated)")
	recallVersionCommit := fs.String("recall-version-commit", "", "with -recall-version-command, the full commit the fix's files came from")
	recallVersionTime := fs.Duration("recall-version-time", 0, "with a fix's version or a new head, its posted time, which bounds each attempt from then on at it and 30 minutes and must fit an attempt and its rerun in an instance's life (default: the version before it's)")
	versionTakes := map[string]string{}
	fs.Func("recall-version-takes", "with a fix's version or a new head, an input the version takes from the server build, NAME=PKG.NAME as -depth-constant gives one, read at each dump's server commit and passed as -v NAME=VALUE, or with -recall-launcher as CB_RECALL_<NAME in capitals> (repeated)", func(v string) error {
		name, constant, ok := strings.Cut(v, "=")
		pkg, constName, dotted := strings.Cut(constant, ".")
		if err := campaignCheckInputName(name); !ok || !dotted || pkg == "" || constName == "" || err != nil {
			return fmt.Errorf("%q is not NAME=PKG.NAME, NAME a new input of the check: %v", v, err)
		}
		versionTakes[name] = constant
		return nil
	})
	recallValues := map[string]string{}
	fs.Func("recall-value", "an input of the check given directly, NAME=VALUE, passed as -v NAME=VALUE or with -recall-launcher as CB_RECALL_<NAME in capitals>: to start a campaign, or a dry run, whose check takes it, or with -resume beside a fix's version or a new head that takes it (repeated)", func(v string) error {
		name, value, ok := strings.Cut(v, "=")
		if err := campaignCheckInputName(name); !ok || err != nil {
			return fmt.Errorf("%q is not NAME=VALUE, NAME a new input of the check: %v", v, err)
		}
		recallValues[name] = value
		return nil
	})
	recallVersionDryRun := fs.String("recall-version-dry-run", "", "with -resume, a dry run's dry-run-check.json of a check version that takes an input no dry run passed, naming every input it passes: given with the version, it runs at once; given later, the version waiting for it runs from then on, its fix by a named fix's route")
	standIns := map[string]int64{}
	fs.Func("dry-run-stand-in", "with -dry-run, the stand-in value check doc v2 names for a depth or other input the head does not map, NAME=N (NAME as -depth-constant names it), passed to the dry run's check in its place, its source named in the record; with -resume, a corrected one (repeated)", func(v string) error {
		name, number, ok := strings.Cut(v, "=")
		n, err := strconv.ParseInt(number, 10, 64)
		if !ok || err != nil || n <= 0 || !slices.Contains(campaignCheckNames(), name) {
			return fmt.Errorf("%q is not NAME=N, NAME one of %s and N above 0", v, strings.Join(campaignCheckNames(), ", "))
		}
		standIns[name] = n
		return nil
	})
	var secondRun repeatedValues
	fs.Var(&secondRun, "second-run", "a shape whose second run the parent's architect asked for, which it gets at any price (repeated)")
	taken := fs.String("taken", "", "with -resume, the shape the database's architect took where not the named one: the result posts its runs as the layout and search-check runs, and it gets its second run at any price, on the next dump where the campaign ended")
	poll := fs.Duration("poll", time.Minute, "how often a Job's status is read")
	fs.VisitAll(func(f *flag.Flag) {
		if recallCheckFlag(f.Name) {
			f.Usage = "refused: no campaign runs a recall check"
		}
	})
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	firstCutoffAt, err := parseFirstTime("first-cutoff", *firstCutoff)
	if err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *stateDir == "":
		return errors.New("-state is required: the campaign's state directory")
	case *poll <= 0:
		return fmt.Errorf("-poll must be above 0, not %s", *poll)
	case given["dump-bucket"] && given["dump-claim"]:
		return errors.New("-dump-bucket and -dump-claim are two places of one dump: give one")
	case given["dump-claim"] != given["dump-manifest-sha256"]:
		return errors.New("-dump-claim and -dump-manifest-sha256 go together: the claim that holds a scrubbed copy's dump, and the SHA-256 of its manifest.json")
	case given["dump-claim"] && !restoreSHA256Pattern.MatchString(*dumpManifestSHA256):
		return fmt.Errorf("-dump-manifest-sha256 %q is not 64 lower-case hex digits", *dumpManifestSHA256)
	case (given["dump-bucket"] || given["dump-claim"] || given["dump-prefix"] || given["dump-snapshot"] || given["accept-dump-reason"]) &&
		!((given["dump-bucket"] || given["dump-claim"]) && given["dump-prefix"] && given["dump-snapshot"]):
		return errors.New("-dump-bucket or -dump-claim, -dump-prefix and -dump-snapshot go together: the dump's bucket or claim, prefix and snapshot; -accept-dump-reason goes with them")
	case given["accept-dump-reason"] && (strings.TrimSpace(*acceptDumpReason) == "" || strings.ContainsAny(*acceptDumpReason, "\r\n")):
		return errors.New("-accept-dump-reason is one line of text that says why the copies take a dump more than 24 hours old")
	case given["seed-manifest"] && given["dump-prefix"]:
		return errors.New("-seed-manifest is the dry run's seed in place of a masked dump, so -dump-bucket, -dump-claim, -dump-prefix and -dump-snapshot are refused beside it")
	case given["seed-manifest"] != given["seed-issue"]:
		return errors.New("-seed-manifest and -seed-issue go together: the replay manifest whose seed the dry run restores, and the issue whose file artifacts its parts are")
	case given["seed-manifest"] && given["public-projects"]:
		return errors.New("-public-projects goes with a dump of production: the replay's seed holds one public project alone, so -seed-manifest takes none")
	case given["seed-issue"] && !issueKeyShape.MatchString(*seedIssue):
		return fmt.Errorf("-seed-issue %q is not an issue key", *seedIssue)
	case given["seed-manifest"] && !*dryRun:
		return errors.New("-seed-manifest goes with -dry-run: the counted campaign runs on a masked dump, -dump-bucket, -dump-prefix and -dump-snapshot")
	}
	if given["title-check-accept"] {
		if err := checkCampaignTitleColumns(*titleColumns); err != nil {
			return err
		}
	}
	var snapshot time.Time
	if given["dump-snapshot"] {
		var err error
		if snapshot, err = time.Parse(time.RFC3339, *dumpSnapshot); err != nil {
			return fmt.Errorf("-dump-snapshot %q is not an RFC 3339 time", *dumpSnapshot)
		}
	}
	dir, err := filepath.Abs(*stateDir)
	if err != nil {
		return err
	}
	c := &campaign{dir: dir, poll: *poll, out: cmp.Or[io.Writer](deps.out, os.Stdout), now: deps.now, sleep: deps.sleep, tools: deps.tools,
		monitoring: cmp.Or(deps.monitoring, cloudsqlMonitoringBase), storage: cmp.Or(deps.storage, catalogStoreBase), tokens: deps.tokens}
	if c.tokens == nil {
		c.tokens = googleTokenSource
	}
	if c.now == nil {
		c.now = func() time.Time { return time.Now().UTC() }
	}
	if c.sleep == nil {
		c.sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}
	}
	if c.tools == nil {
		c.tools = podCampaignTools{}
	}
	c.recordsStore = deps.records
	if c.recordsStore == nil {
		c.recordsStore = func(namespace, campaign string) campaignRecordsStore {
			return kubeCampaignRecords{namespace: namespace, campaign: campaign}
		}
	}
	c.prepareRecall = deps.prepareRecall
	if c.prepareRecall == nil {
		if err := refuseRecallCheckFlags(given); err != nil {
			return err
		}
	}
	if given["copy-job"] && !campaignCopyJobName.MatchString(*copyJob) {
		return fmt.Errorf("-copy-job %q is not c<4 hex digits>-d1-c1, the name of a campaign's first copy's Job", *copyJob)
	}
	if given["keep-copy"] && !campaignKeepCopyShape.MatchString(*keepCopy) {
		return fmt.Errorf("-keep-copy %q is not d<dump>-c<copy>, the end of the name of a copy's Job", *keepCopy)
	}
	if !*resume {
		for _, name := range []string{"taken", "held-ruling", "window-ruling", "stop-resolution", "case-none", "recall-fix", "recall-decision", "degraded-ruling", "copy-ruling", "load-ruling", "search-index-fix", "walk-depth", "swap-again", "first-passed", "first-pause", "first-defect", "first-review"} {
			if given[name] {
				return fmt.Errorf("-%s comes with -resume, once a ruling came on a campaign under way", name)
			}
		}
		for _, name := range campaignVersionFlagNames {
			if given[name] && name != "recall-value" {
				return fmt.Errorf("-%s comes with -resume, beside the fix or the new head whose check version it gives", name)
			}
		}
	}
	switch {
	case *googleLater && !*resume:
		return errors.New("-google-later comes with -resume: a campaign starts where its readings at Google can be made")
	case *googleLater && *handsOver:
		return errors.New("-google-later and -hand-over are refused together: a process either reads at Google and hands over, or takes up what was handed over")
	}
	c.handsOver = *handsOver
	if *googleLater {
		c.leaveGoogle()
	}
	if given["campaign"] && !*resume {
		return errors.New("-campaign comes with -resume: it names the campaign whose records an empty -state is restored from")
	}
	if *resume {
		for name := range given {
			if !slices.Contains(campaignResumeFlags, name) && !slices.Contains(campaignVersionFlagNames, name) {
				return fmt.Errorf("-resume takes the campaign's inputs from its state, so -%s is refused: start a new campaign to change it", name)
			}
		}
		if err := c.takeUpRecords(ctx, *namespace, *kubeContext, *campaignID); err != nil {
			return fmt.Errorf("-resume: %w", err)
		}
		st := c.st
		if _, err := st.Config.SQLProxy.checked(st.Config.DryRun); err != nil {
			return fmt.Errorf("-resume of a campaign whose state names no Cloud SQL Auth Proxy as production's: start a new one: %w", err)
		}
		if c.prepareRecall == nil && st.Config.RecallCommand != "" {
			return errors.New("-resume of a campaign whose state holds a recall check, and no campaign runs one: start a new one without it")
		}
		if st.Config.LogView == "" || st.LogRun == 0 {
			return errors.New("-resume of a campaign whose state names no log view or numbers no run: start a new one, with -log-view")
		}
		if c.table, err = readShapeTable(st.Config.Table); err != nil {
			return err
		}
		if *googleLater {
			c.reachCluster(deps)
			if err := c.takeGivenFlags(ctx); err != nil {
				return err
			}
			if err := c.checkHandOver(); err != nil {
				return c.endsForGoogle(err)
			}
		}
		last := st.Dumps[len(st.Dumps)-1]
		newDump := given["dump-snapshot"] && !snapshot.Equal(last.Snapshot)
		if given["dump-snapshot"] && !newDump {
			if *dumpClaim != last.Claim || *dumpManifestSHA256 != last.ManifestSHA {
				return fmt.Errorf("-dump-claim %q with -dump-manifest-sha256 %q is another dump of dump %d's snapshot %s, whose claim is %q and SHA-256 %q", *dumpClaim, *dumpManifestSHA256, last.Index, stampUTC(last.Snapshot), last.Claim, last.ManifestSHA)
			}
			if given["accept-dump-reason"] {
				last.AcceptReason = *acceptDumpReason
			}
		}
		newHead := given["server-commit"] || given["base-commit"] || given["dispatch-image"]
		reopened := false
		if *taken != "" {
			if _, ok := c.table.shape(*taken); !ok && !slices.Contains(c.table.ladderNames(), *taken) {
				return fmt.Errorf("-taken %s is no shape or ladder run of the table", *taken)
			}
			st.Taken = *taken
			if !slices.Contains(secondRun, *taken) {
				secondRun = append(secondRun, *taken)
			}
			if reopened = st.Outcome != nil; reopened {
				if !newDump {
					return fmt.Errorf("-taken %s reopens the ended campaign for its second run on the next dump: give the dump's flags", *taken)
				}
				last.Done = cmp.Or(last.Done, "the campaign ended: "+cmp.Or(st.Outcome.Named, st.Outcome.Stopped, st.Outcome.Ended))
				st.Outcome, st.InstancesAfter = nil, ""
			}
		}
		serverFix := newHead && len(recallFixes) > 0
		versionGiven := slices.ContainsFunc(campaignVersionFlagNames, func(name string) bool { return given[name] && name != "recall-version-dry-run" })
		missed := c.standingMiss()
		switch {
		case newHead && !(given["server-commit"] && given["base-commit"] && given["dispatch-image"]):
			return errors.New("-resume takes a new head as -server-commit, -base-commit and -dispatch-image together")
		case serverFix && len(recallFixes) > 1:
			return errors.New("a server-code fix is one -recall-fix beside the -server-commit, -base-commit and -dispatch-image it brings")
		case newHead && !serverFix && !(newDump && missed != ""):
			return fmt.Errorf("-server-commit changes only on the next dump after a recall check missed, or beside the -recall-fix that is a server-code fix, since the decision counts runs on one server commit: no check missed on the campaign's server commit %s, or no next dump is given", st.Config.ServerCommit)
		case newDump && missed != "" && !newHead:
			return fmt.Errorf("a next dump at the same server commit is refused: %s", missed)
		case versionGiven && len(recallFixes) != 1 && !newHead:
			return errors.New("a check version comes beside the one -recall-fix it is, or a new head's -server-commit: -recall-version-command, -recall-version-input, -recall-version-commit, -recall-version-time, -recall-version-takes and -recall-value give it")
		}
		version := campaignVersionFlags{command: *recallVersionCommand, inputs: versionInputs, commit: *recallVersionCommit, time: campaignDuration(*recallVersionTime),
			takes: versionTakes, values: recallValues, dryRun: *recallVersionDryRun}
		rereport := false
		if serverFix {
			if err := c.serverFix(ctx, recallFixes[0], *serverCommit, *baseCommit, *dispatchImage, version); err != nil {
				return err
			}
			rereport = true
		}
		if *keepCopy != "" {
			if err := c.keepCopy(*keepCopy); err != nil {
				return err
			}
		}
		for _, v := range copyRulings {
			key, ref, ok := strings.Cut(v, "=")
			copyKey, at, keyed := strings.Cut(key, "@")
			i := slices.IndexFunc(st.Dumps, func(d *campaignDump) bool { return stampUTC(d.Snapshot) == at })
			if !ok || !keyed || strings.TrimSpace(ref) == "" || i < 0 || !strings.Contains(c.deadCopies(st.Dumps[i]), "-copy-ruling "+copyKey+"@"+at+"=") {
				return fmt.Errorf("-copy-ruling %q names no copy that died on the dump of that snapshot and on the dump before it with no ruling yet: KEY@SNAPSHOT=REFERENCE", v)
			}
			st.CopyRulings = append(st.CopyRulings, v)
			c.say("the architect's ruling on the copy %s, which died on two dumps in a row: %s", key, ref)
		}
		for _, v := range searchIndexFixes {
			d, cp, ref, err := c.searchIndexFixOf(v)
			if err != nil {
				return err
			}
			at := c.now()
			cp.SearchIndex.Fix, cp.SearchIndex.FixedAt = ref, &at
			c.say("INFRA-7302's fix of dump %d's copy %s's search index build (%s): its derives and its queued runs clone it from now on", d.Index, cp.Key, ref)
		}
		if given["walk-depth"] {
			if err := c.walkDepthWord(*walkDepth); err != nil {
				return err
			}
		}
		if newDump {
			if newHead && !serverFix && st.Outcome != nil {
				last.Done = cmp.Or(last.Done, "the campaign stopped: "+cmp.Or(st.Outcome.Stopped, st.Outcome.Ended))
				st.Outcome, st.InstancesAfter = nil, ""
			}
			switch {
			case last.Done == "":
				return fmt.Errorf("dump %d (snapshot %s) still runs, so a next dump is refused: resume without the dump's flags", last.Index, stampUTC(last.Snapshot))
			case *titleColumns == "":
				return errors.New("-title-check-accept is required with each dump: a list is read from one dump's copy, and a column that it lacks stops the next dump's copy after its restore")
			case !snapshot.After(last.Snapshot):
				return fmt.Errorf("-dump-snapshot %s is not after dump %d's %s", *dumpSnapshot, last.Index, stampUTC(last.Snapshot))
			case c.deadCopies(last) != "":
				return fmt.Errorf("a next dump waits for the architect's ruling: %s", c.deadCopies(last))
			}
			if newHead && !serverFix {
				if err := c.newHead(ctx, last, *serverCommit, *baseCommit, *dispatchImage, ""); err != nil {
					return err
				}
				if err := c.headVersion(version, "", *serverCommit); err != nil {
					return err
				}
			}
			st.Dumps = append(st.Dumps, &campaignDump{Index: last.Index + 1, Bucket: *dumpBucket, Prefix: *dumpPrefix, Claim: *dumpClaim, ManifestSHA: *dumpManifestSHA256,
				AcceptReason: *acceptDumpReason, Snapshot: snapshot, ServerCommit: st.Config.ServerCommit, TitleColumns: *titleColumns})
		}
		for _, name := range secondRun {
			if !slices.Contains(st.SecondRun, name) {
				st.SecondRun = append(st.SecondRun, name)
			}
		}
		rep, err := c.latestReport()
		if err != nil {
			return err
		}
		for _, v := range heldRulings {
			shape, err := campaignHeldRuling(c.table, v)
			if err != nil {
				return err
			}
			st.HeldRulings = append(st.HeldRulings, v)
			if !strings.HasPrefix(v, shape+"="+campaignHeldWindow+":") {
				continue
			}
			if !slices.Contains(rep.heldShapes(), shape) {
				return fmt.Errorf("-held-ruling %s sends the window of %s to the window's ruling, but the last report holds no such shape", v, shape)
			}
			if err := c.askWindow(st.Dumps[len(st.Dumps)-1], shape, fmt.Sprintf("the database owner sent the window of the held shape %s to the window's ruling (%s): it runs on no dump until -window-ruling %s=first or %s=stop brings that ruling",
				shape, strings.TrimPrefix(v, shape+"="), shape, shape)); err != nil {
				return err
			}
		}
		for _, v := range windowRulings {
			shape, err := campaignWindowRuling(c.table, v)
			if err != nil {
				return err
			}
			count := func(rulings []string, prefix string) int {
				return len(slices.DeleteFunc(slices.Clone(rulings), func(r string) bool { return !strings.HasPrefix(r, prefix) }))
			}
			if count(st.WindowRulings, shape+"=") >= count(st.HeldRulings, shape+"="+campaignHeldWindow+":") {
				return fmt.Errorf("-window-ruling %s answers no hold of %s that the database owner sent to the window's ruling", v, shape)
			}
			st.WindowRulings = append(st.WindowRulings, v)
			c.say("the window's ruling on the held shape %s: %s", shape, strings.TrimPrefix(v, shape+"="))
		}
		if given["degraded-ruling"] {
			switch {
			case strings.TrimSpace(*degradedRuling) == "":
				return errors.New("-degraded-ruling is the reference of the database owner's ruling, not empty")
			case st.Checks == nil || len(st.Checks.DegradedOutside) == 0:
				return errors.New("-degraded-ruling answers no wait: no cause outside the shape alone spends a search route's p99 budget in the dry run")
			}
			st.DegradedRuling = *degradedRuling
			c.say("the database owner ruled on the dry run's degraded causes outside the shape (%s): the runs may start", st.DegradedRuling)
		}
		if given["title-check-accept"] {
			st.Dumps[len(st.Dumps)-1].TitleColumns = *titleColumns
		}
		if given["public-projects"] {
			if last.SeedManifest != "" {
				return errors.New("-public-projects goes with a dump of production, and this campaign's copies are a seed's")
			}
			if st.Config.PublicProjects, err = c.keepPublicProjects(*publicProjectsPath, c.path("inputs")); err != nil {
				return err
			}
		}
		if err := c.turnFirstGate(st.Dumps[len(st.Dumps)-1]); err != nil {
			return err
		}
		if err := c.resumeFirst(given, *firstCutoff, *firstPause, *firstDefect, *firstReview); err != nil {
			return err
		}
		if given["first-passed"] {
			switch {
			case strings.TrimSpace(*firstPassed) == "":
				return errors.New("-first-passed is the reference of the word that lets the other runs start, not empty")
			case st.Config.FirstAlone == "" || st.FirstPassed != "" || c.firstReleased():
				return errors.New("-first-passed answers no wait: no run goes alone in this campaign")
			}
			st.FirstPassed = *firstPassed
			if st.FirstGate != nil {
				st.FirstGate.BlockedShapes = nil
			}
			c.say("%s's run alone is taken as good enough (%s): every other run and each move of the copy may start", st.Config.FirstAlone, st.FirstPassed)
		}
		if given["load-ruling"] {
			l := st.InstanceLoad
			switch {
			case strings.TrimSpace(*loadRuling) == "":
				return errors.New("-load-ruling is the reference of INFRA-7170's architect's ruling on the databases that hold the counted runs, not empty")
			case l == nil || l.ReadAt == nil:
				return errors.New("-load-ruling answers no wait: production's databases' load at the first dump's hour is not read yet")
			case len(l.held()) == 0:
				return errors.New("-load-ruling answers no wait: each neighbour database that is not idle in the hour that ends at the first dump's snapshot had series in the replayed hour, and the neighbour profile holds none")
			case l.Ruling != "":
				return fmt.Errorf("-load-ruling answers no wait: INFRA-7170's architect ruled on %s already: %s", strings.Join(l.Ruled, ", "), l.Ruling)
			}
			at := c.now()
			l.Ruling, l.RuledAt, l.Ruled = *loadRuling, &at, l.held()
			c.say("INFRA-7170's architect ruled on the load of %s (%s): the counted runs may start", strings.Join(l.Ruled, ", "), l.Ruling)
		}
		for _, v := range stopResolutions {
			shape, err := campaignStopResolution(c.table, v)
			if err != nil {
				return err
			}
			st.StopResolutions = append(slices.DeleteFunc(st.StopResolutions, func(r string) bool { return strings.HasPrefix(r, shape+"=") }), v)
		}
		for _, v := range caseNone {
			cs, err := campaignCaseNone(v)
			if err != nil {
				return err
			}
			st.CaseNone = append(slices.DeleteFunc(st.CaseNone, func(r string) bool { return strings.HasPrefix(r, string(cs)+"=") }), v)
		}
		if given["depth-constant"] || given["dry-run-stand-in"] {
			maps.Copy(st.Config.DepthConstants, depthConstants)
			if st.Config.DepthConstants == nil {
				st.Config.DepthConstants = depthConstants
			}
			if len(standIns) > 0 && st.Config.StandIns == nil {
				st.Config.StandIns = map[string]int64{}
			}
			maps.Copy(st.Config.StandIns, standIns)
			if err := checkRecallInputs(st.Config); err != nil {
				return err
			}
			if given["depth-constant"] {
				if _, _, last.Depths, err = c.meaningAt(ctx, last.ServerCommit, ""); err != nil {
					return err
				}
			}
			for _, cp := range last.Copies {
				if cp.Recall != nil && waitsForFix(cp.Recall) {
					cp.Recall.Depths = c.checkValues(last)
				}
			}
		}
		for _, v := range recallFixes {
			if serverFix {
				break
			}
			if _, _, _, err := c.fixedCopy(v); err != nil {
				return err
			}
			st.RecallFixes = append(st.RecallFixes, v)
		}
		switch {
		case versionGiven && !newHead:
			if err := c.fixVersion(ctx, recallFixes[0], version); err != nil {
				return err
			}
		case given["recall-version-dry-run"] && !versionGiven && !newHead:
			if err := c.proveWaiting(*recallVersionDryRun); err != nil {
				return err
			}
		}
		for _, v := range swapAgain {
			switch {
			case st.Config.DryRun:
				return fmt.Errorf("-swap-again %q: the dry run runs the swap's first commands alone, never the swap", v)
			case strings.TrimSpace(v) == "":
				return errors.New("-swap-again needs the REFERENCE where INFRA-7302's architect asked for one more swap")
			case slices.Contains(st.SwapAgain, v):
				continue
			}
			st.SwapAgain = append(st.SwapAgain, v)
			c.say("INFRA-7302's architect asked for one more index swap (%s): the next run of %s that holds its bound runs it", v, campaignSwapShape)
		}
		for _, v := range recallDecisions {
			d, cp, decision, err := c.recallFixOf(v)
			if err == nil {
				err = c.decideRecall(d, cp, decision)
			}
			if err != nil {
				return fmt.Errorf("-recall-decision: %w", err)
			}
		}
		ruled := len(heldRulings)+len(windowRulings)+len(stopResolutions)+len(caseNone) > 0 || given["degraded-ruling"]
		if st.Outcome != nil && st.Outcome.Named == "" && (len(recallFixes) > 0 || len(recallDecisions) > 0 || given["recall-version-dry-run"] || ruled) {
			st.Outcome, st.InstancesAfter = nil, ""
		}
		if given["campaign-storage-cap"] || given["campaign-storage-cap-source"] {
			if st.Config.StorageCap, st.Config.StorageCapSource, err = campaignStorageCap(*storageCap, *storageCapSource); err != nil {
				return err
			}
			c.say("the runs' hub claims are held to %s from now (%s)", cmp.Or(*storageCap, "the namespace's quota alone"), cmp.Or(st.Config.StorageCapSource, "no cap"))
		}
		if given["neighbour-releases"] {
			if st.Config.NeighbourReleases, err = keepNeighbourReleases(*neighbourReleases, c.path("inputs")); err != nil {
				return err
			}
			c.say("the hours of the other databases' load are read with the releases of %s from now", *neighbourReleases)
		}
		if given["room-reserve"] {
			st.Config.RoomReserve = roomReserve
			c.say("the runs leave %s of the namespace's quota for others from now", cmp.Or(roomReserve.String(), "nothing"))
		}
		if err := c.save(); err != nil {
			return err
		}
		if reopened || rereport || ruled {
			out, err := c.report(ctx)
			if err != nil {
				return err
			}
			if out != "" {
				c.st.Reports = append(c.st.Reports, out)
			}
			if err := c.save(); err != nil {
				return err
			}
		}
	} else {
		if err := c.start(ctx, c.dir, given, campaignStart{
			table: *tablePath, bucket: *dumpBucket, prefix: *dumpPrefix, claim: *dumpClaim, manifestSHA: *dumpManifestSHA256, acceptReason: *acceptDumpReason, snapshot: snapshot, seedManifest: *seedManifest, seedIssue: *seedIssue, titleColumns: *titleColumns,
			upArgs: *upArgsFile, replayArgs: *replayArgsFile,
			prepareArgs: *prepareArgsFile, aprimeSQL: *aprimeSQL, neighbourProfile: *neighbourProfile, neighbourSchemaArgs: *neighbourSchemaArgs, secondRun: secondRun, keepCopy: *keepCopy, copyJob: *copyJob,
			storageCap: *storageCap, storageCapSource: *storageCapSource,
			config: campaignConfig{Project: *project, LogView: *logView, ProdInstance: *prodInstance, ProdAddress: *prodAddress, InstancePrefix: *instancePrefix,
				ToolConfigMap: *toolConfigMap, ToolKey: *toolKey, ScratchSQLImage: *scratchSQLImage, SQLProxy: sqlProxy, Namespace: *namespace, Context: *kubeContext, ClusterSh: *clusterSh,
				RoomReserve: roomReserve, HubGrowth: *hubGrowth, DryRun: *dryRun, RecallOnly: *recallOnly, OneRecallCheck: *oneRecallCheck, RecallHost: *recallHost, NoControls: *noControls, FirstAlone: *firstAlone, LeaveInstance: *leaveInstance, DryRunSteps: *dryRunSteps, TenTimesSteps: *tenTimesSteps,
				FirstAuto: *firstAuto, FirstCutoff: firstCutoffAt,
				Schedule: *schedule, ScheduleFullCount: *scheduleFullCount, Rehearsal: *rehearsal,
				Image: *image, DispatchImage: *dispatchImage, BaseCommit: *baseCommit, JobDeadline: campaignDuration(*jobDeadline), CopyLife: campaignDuration(*copyLife), M1Life: campaignDuration(*m1Life), AfterMultiply: campaignDuration(*afterMultiply), IndexAllowance: campaignDuration(*indexAllowance), PrepareStopFirst: *prepareStopFirst, PrepareHours: *prepareHours, FirstRunsBy: *firstRunsBy, RunLife: campaignDuration(*runLife),
				NeighbourTier: *neighbourTier, NeighbourTierRuling: *neighbourTierRuling, NeighbourReleases: *neighbourReleases, FirstWaveWaits: *firstWaveWaits, CopyTier: *copyTier, HyperdiskTier: *hyperdiskTier, CopyStorageGB: *copyStorageGB,
				CopyTime: campaignDuration(*copyTime), Clone: campaignDuration(*clone), Warmup: campaignDuration(*warmup), Window: campaignDuration(*window),
				HeadroomDuration: campaignDuration(*headroomDuration), MemorySplit: *memorySplit, PrewarmDuration: campaignDuration(*prewarmDuration),
				PrewarmAt: campaignDuration(*prewarmAt), PrewarmSessionMiBps: *sessionMiBps, PrewarmProbeMs: *probeMs,
				ScopeBytes: scopeBytes, ColdReadRate: coldReadRate, AfterHourBound: campaignDuration(*afterHourBound),
				AfterHourCollection: campaignDuration(*afterHourCollection), AfterHourRestart: campaignDuration(*afterHourRestart),
				HarnessLoadgen: *harnessLoadgen, DegradedEvidence: *degradedEvidence,
				RulesSeedDSNFile: *rulesSeed, NamedChanges: *namedChanges, SessionSpread: *spreadFile, SessionsFloor: *sessionsFloor, BusiestSessionLimit: *busiestSession, VersionPass: *versionPass, VersionPassReason: *versionPassReason, ServerCommit: *serverCommit, Repo: *repo, PublicProjects: *publicProjectsPath, Floors: *floors,
				RecallCommand: *recallCommand, RecallInputs: recallInputs, RecallSource: *recallSource, RecallCommit: *recallCommit,
				RehearsalReport: *rehearsalReport, DryRunShared: *dryRunShared,
				RecallLauncher: *recallLauncher, RecallEvidenceGiB: *recallEvidenceGiB, RecallRootIssue: *recallRootIssue, Issue: *issue,
				RecallGOARCH: *recallGOARCH, RecallBuildLock: *recallBuildLock, RecallDryRun: *recallDryRun,
				RecallTime: campaignDuration(*recallTime), ReadyMax: campaignDuration(*readyMax), DepthConstants: depthConstants, StandIns: standIns, NeighbourPrefix: *neighbourPrefix,
				MarkSQL: *markSQL, MarkSource: *markSource, GuardSQL: *guardSQL, GuardSource: *guardSource},
			headroom: *headroom, values: recallValues, catalogStore: *catalogStore, catalogSnapshots: *catalogSnapshots,
		}); err != nil {
			return err
		}
	}
	c.reachCluster(deps)
	c.bindRecall(c.st.Jobs)
	err = c.run(ctx)
	if errors.Is(err, errCampaignGoogle) || errors.Is(err, errCampaignHandOver) {
		return c.endsForGoogle(err)
	}
	if errors.Is(err, errCampaignNextDump) || errors.Is(err, errCampaignWaits) {
		if saveErr := c.save(); saveErr != nil {
			return errors.Join(saveErr, err)
		}
	}
	switch {
	case errors.Is(err, errCampaignNextDump):
		return exitStatusError{status: campaignExitNextDump, err: err}
	case errors.Is(err, errCampaignWaits):
		c.say("WAITS, take it up with -resume once the input below is given: %v", err)
		return exitStatusError{status: campaignExitWaits, err: err}
	}
	return err
}

type campaignStart struct {
	table, bucket, prefix                 string
	claim, manifestSHA, acceptReason      string
	snapshot                              time.Time
	seedManifest, seedIssue               string
	titleColumns                          string
	upArgs, replayArgs, prepareArgs       string
	aprimeSQL, neighbourProfile, headroom string
	neighbourSchemaArgs                   string
	catalogStore, catalogSnapshots        string
	storageCap, storageCapSource          string
	secondRun                             []string
	keepCopy, copyJob                     string
	values                                map[string]string
	config                                campaignConfig
}

func (c *campaign) start(ctx context.Context, dir string, given map[string]bool, in campaignStart) error {
	cfg := in.config
	source := "dump-bucket"
	switch {
	case in.seedManifest != "":
		source = "seed-manifest"
	case in.claim != "":
		source = "dump-claim"
	}
	required := []string{"table", source, "project", "prod-instance", "prod-address", "instance-prefix", "tool-configmap", "tool-key",
		"namespace", "context", "cluster-sh", "image", "dispatch-image", "base-commit", "up-args", "replay-args", "prepare-args", "copy-tier",
		"copy-time", "clone", "warmup", "window", "degraded-mark-evidence", "rules-seed-dsn-file", "named-changes", "version-pass", "server-commit", "repo",
		"neighbour-prefix", "mark-sql", "mark-source", "guard-sql", "guard-source", "title-check-accept", "log-view", "issue"}
	if in.seedManifest == "" {
		required = append(required, "public-projects")
	}
	for _, name := range required {
		if !given[name] {
			return fmt.Errorf("-%s is required to start a campaign", name)
		}
	}
	if err := c.inCluster(ctx, cfg.Context); err != nil {
		return err
	}
	for _, p := range []struct{ flag, value string }{{"instance-prefix", cfg.InstancePrefix}, {"neighbour-prefix", cfg.NeighbourPrefix}} {
		if p.value == "" {
			return fmt.Errorf("-%s is empty: the guard and the recall check take a literal prefix, never an empty one", p.flag)
		}
	}
	if cfg.VersionPass != "off" {
		return fmt.Errorf("-version-pass %q: every copy runs with %s=off, so that no server packs stored versions in a measured hour", cfg.VersionPass, tableVersionPassEnv)
	}
	var err error
	if cfg.StorageCap, cfg.StorageCapSource, err = campaignStorageCap(in.storageCap, in.storageCapSource); err != nil {
		return err
	}
	if cfg.SQLProxy, err = cfg.SQLProxy.checked(cfg.DryRun); err != nil {
		return err
	}
	switch {
	case cfg.Schedule == "" && cfg.Rehearsal == "":
		return errors.New("-schedule FILE is required: every run's measured step replays the hour minute by minute from loadgen mix-fetch -schedule-hours's schedule; a dry run with none is a rehearsal (-rehearsal WHY)")
	case cfg.Rehearsal != "" && !cfg.DryRun:
		return errors.New("-rehearsal goes with -dry-run: a rehearsal writes no counted run")
	case cfg.Schedule == "" && cfg.ScheduleFullCount != "":
		return errors.New("-schedule-full-count goes with -schedule: it is posted beside the schedule's counts")
	}
	if err := (sessionLimits{Floor: cfg.SessionsFloor, Busiest: cfg.BusiestSessionLimit}).check(); err != nil {
		return err
	}
	var loadHour time.Time
	if cfg.Schedule != "" {
		sched, err := readMixSchedule(cfg.Schedule)
		if err != nil {
			return err
		}
		loadHour = sched.doc.Hour
		if cfg.Window%campaignDuration(time.Minute) != 0 || cfg.Window > campaignDuration(time.Hour) {
			return fmt.Errorf("-window %s is not whole minutes up to 1h: the measured step replays minutes of the schedule's one hour", time.Duration(cfg.Window))
		}
		cfg.ScheduleStart = scheduleWindowStart(sched.doc.BusiestMinute, time.Duration(cfg.Window))
	}
	if _, err := readSessionSpread(cfg.SessionSpread, loadHour); err != nil {
		return err
	}
	switch {
	case cfg.RecallOnly && !cfg.DryRun:
		return errors.New("-recall-only goes with -dry-run: it is the dry run's recall part alone")
	case cfg.DryRun && cfg.HubGrowth != "":
		return errors.New("-hub-growth is refused with -dry-run: the dry run measures the hub store's growth itself")
	case !cfg.DryRun && cfg.HubGrowth == "":
		return errors.New("-hub-growth is required: the dry run's hub-growth.json, each stream's measured growth by which each run's hub claims are sized")
	case cfg.DryRun && cfg.DryRunShared != "":
		return errors.New("-dry-run-shared belongs to a campaign at ten times, not -dry-run")
	case cfg.DryRun && cfg.DryRunSteps != "":
		return errors.New("-dry-run-steps is refused with -dry-run: the dry run's own prepared copy times its steps at multiple 1")
	case !cfg.DryRun && cfg.DryRunSteps == "":
		return errors.New("-dry-run-steps is required: the dry run's prepare.json, each step's start and end at multiple 1, posted with each question for the window's ruling")
	case cfg.AfterHourBound <= 0:
		return fmt.Errorf("-after-hour-bound must be above 0, not %s: item 2's bound from the first restarted pod's readiness", time.Duration(cfg.AfterHourBound))
	case !cfg.DryRun && cfg.AfterHourCollection <= 0:
		return errors.New("-after-hour-collection is required: the dry run's time of a measured step's collection, which the plan of each wave and step 3's fit take beside item 2's bound")
	case !cfg.DryRun && cfg.AfterHourRestart <= 0:
		return errors.New("-after-hour-restart is required: the dry run's time of item 2's restart to its first ready pod, which the plan of each wave and step 3's fit take beside item 2's bound")
	case cfg.AfterHourCollection < 0 || cfg.AfterHourRestart < 0:
		return fmt.Errorf("-after-hour-collection %s and -after-hour-restart %s must not be below 0", time.Duration(cfg.AfterHourCollection), time.Duration(cfg.AfterHourRestart))
	case (in.catalogStore == "") == (in.catalogSnapshots == ""):
		return errors.New("give one of -catalog-store gs://BUCKET[/PREFIX] and -catalog-snapshots DIR: the catalog snapshots the campaign reads its pair from")
	}
	if in.catalogStore != "" {
		if _, err := parseCatalogStore(in.catalogStore); err != nil {
			return err
		}
	}
	if cfg.HubGrowth != "" {
		hub, _, err := readStepFile[campaignHubFile](cfg.HubGrowth, "hub growth", "the dry run's hub-growth.json", false)
		if err == nil {
			err = cmp.Or(hub.normalize(cfg.HubGrowth), hub.refuseUnsized(cfg.HubGrowth))
		}
		if err != nil {
			return fmt.Errorf("-hub-growth: %w", err)
		}
		cfg.Hub = &hub
	}
	for _, steps := range []struct{ flag, file string }{{"dry-run-steps", cfg.DryRunSteps}, {"ten-times-steps", cfg.TenTimesSteps}} {
		if _, err := readCampaignSteps(steps.file); steps.file != "" && err != nil {
			return fmt.Errorf("-%s: %w", steps.flag, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, campaignStateFile)); err == nil {
		return fmt.Errorf("%s holds a campaign already: take it up with -resume, or give a new -state", dir)
	}
	table, err := readShapeTable(in.table)
	if err == nil {
		err = table.checkFileSearch()
	}
	if err != nil {
		return err
	}
	if !cfg.DryRun && table.holds(shapeShared) {
		if _, err := readCampaignDryRunShared(cfg.DryRunShared); err != nil {
			return err
		}
	}
	if err := loggingViewGiven(cfg.LogView); err != nil {
		return fmt.Errorf("-log-view: %w", err)
	}
	if _, number, _ := strings.Cut(cfg.Issue, "-"); !recallDispositionIssue.MatchString(cfg.Issue) || len(number) > 4 {
		return fmt.Errorf("-issue %q is not an issue key with a number of at most four digits, which each run's number begins with", cfg.Issue)
	}
	for _, ref := range []struct{ flag, value string }{{"image", cfg.Image}, {"dispatch-image", cfg.DispatchImage}} {
		if !campaignDigestRef(ref.value) {
			return fmt.Errorf("-%s %q is not REF@sha256:<64 hex digits>: a Job runs an image by digest", ref.flag, ref.value)
		}
	}
	if !campaignFullCommit(cfg.BaseCommit) {
		return fmt.Errorf("-base-commit %q is not a full commit (40 lower-case hex digits): its image is tagged with the full commit", cfg.BaseCommit)
	}
	if cfg.ScratchSQLImage != "" && !campaignDigestRef(cfg.ScratchSQLImage) {
		return fmt.Errorf("-scratch-sql-image %q is not REF@sha256:<64 hex digits>", cfg.ScratchSQLImage)
	}
	if cfg.Floors != floorsTenfold && cfg.Floors != "none" {
		return fmt.Errorf("-floors %q is not %s or none", cfg.Floors, floorsTenfold)
	}
	for _, d := range []struct {
		flag string
		v    campaignDuration
	}{{"clone", cfg.Clone}, {"warmup", cfg.Warmup}, {"copy-time", cfg.CopyTime}, {"job-deadline", cfg.JobDeadline}} {
		if d.v < 0 {
			return fmt.Errorf("-%s must not be below 0, not %s", d.flag, time.Duration(d.v))
		}
	}
	if cfg.Window <= 0 || cfg.JobDeadline <= 0 {
		return fmt.Errorf("-window %s and -job-deadline %s must be above 0", time.Duration(cfg.Window), time.Duration(cfg.JobDeadline))
	}
	if cfg.M1Life < campaignDuration(30*time.Minute) || cfg.M1Life%campaignDuration(time.Minute) != 0 {
		return fmt.Errorf("-m1-life %s must be whole minutes or hours, at least 30m", time.Duration(cfg.M1Life))
	}
	for _, d := range []struct {
		flag string
		v    campaignDuration
	}{{"after-multiply", cfg.AfterMultiply}, {"index-allowance", cfg.IndexAllowance}} {
		if d.v <= 0 || d.v%campaignDuration(time.Minute) != 0 {
			return fmt.Errorf("-%s %s must be whole minutes or hours above 0", d.flag, time.Duration(d.v))
		}
	}
	if err := checkPrepareMoney(cfg); err != nil {
		return err
	}
	if life := cfg.copyLife(); life <= campaignLifeMargin || life > campaignCopyLifeMax {
		return fmt.Errorf("-copy-life %s is not over %s, which the campaign leaves free at an instance's end, and at most %s, the longest life of a prepared copy", life, campaignLifeMargin, campaignCopyLifeMax)
	}
	lives := map[string]time.Duration{"a derived copy's life": cfg.deriveLife(), "-run-life": cfg.runLife(tableShape{})}
	for _, s := range table.Shapes {
		lives[s.Name+"'s run_life"] = cfg.runLife(s)
		if s.RateMultiple != 0 && !cfg.DryRun {
			return fmt.Errorf("the table gives %s a rate_multiple of its own, which only a dry run takes: the shapes of a counted campaign are compared at one rate", s.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(lives)) {
		if life := lives[name]; life <= campaignLifeMargin || life > campaignDeleteAfter {
			return fmt.Errorf("%s %s is not over %s, which the campaign leaves free at an instance's end, and at most %s, which the scratch-instance tool takes", name, life, campaignLifeMargin, campaignDeleteAfter)
		}
	}
	if life := slices.Max(slices.Collect(maps.Values(lives))); cfg.JobDeadline <= campaignDuration(life) {
		return fmt.Errorf("-job-deadline %s does not outlast an instance's life of %s: every pod of a copy's or a run's Job, its runner among them, takes the Job's deadline and must outlive the instance it makes", time.Duration(cfg.JobDeadline), life)
	}
	if cfg.Warmup < campaignMinWarmup {
		return fmt.Errorf("-warmup %s is under the %s a run warms up at the ten-times rate at least", time.Duration(cfg.Warmup), time.Duration(campaignMinWarmup))
	}
	if cfg.Warmup > campaignDuration(campaignMaxWarmup) {
		return fmt.Errorf("-warmup %s is over the warm-up's 2-hour bound", time.Duration(cfg.Warmup))
	}
	if cfg.RecallHost != "" {
		if !cfg.OneRecallCheck || cfg.RecallOnly {
			return fmt.Errorf("-recall-host %s requires -one-recall-check and shape runs", cfg.RecallHost)
		}
		hosts := strings.Split(cfg.RecallHost, ",")
		if cfg.DryRun && len(hosts) != 1 {
			return fmt.Errorf("-recall-host %s: a dry run takes one host and never transfers its check", cfg.RecallHost)
		}
		seen := map[string]bool{}
		for _, name := range hosts {
			host, ok := table.shape(name)
			if !ok || seen[name] {
				return fmt.Errorf("-recall-host %s is missing from the table or repeated", name)
			}
			seen[name] = true
			if host.Copy == tableCopyAPrime || cfg.RecallCommand == "" {
				return fmt.Errorf("-recall-host %s cannot pause to host copy %s's shared check: its copy is %s and a recall command is required",
					name, tableCopyPrepared, host.Copy)
			}
		}
	}
	if err := cfg.ScopeBytes.check(table, "the copy's bytes in the prewarm scope"); err != nil {
		return err
	}
	if err := cfg.ColdReadRate.check(table, "the dry run's cold read rate"); err != nil {
		return err
	}
	if _, ok := table.shape(cfg.FirstWaveWaits); !ok {
		return fmt.Errorf("-first-wave-waits %s is no shape of the table", cfg.FirstWaveWaits)
	}
	for name := range strings.SplitSeq(cfg.FirstAlone, ",") {
		if s, ok := table.shape(name); cfg.FirstAlone != "" && (!ok || s.Copy != tableCopyPrepared && s.Copy != tableCopyDerived) {
			return fmt.Errorf("-first-alone names %q, no shape of the table on the prepared or a derived copy", name)
		}
	}
	if cfg.FirstAuto && (cfg.FirstAlone == "" || strings.Contains(cfg.FirstAlone, ",") || cfg.DryRun) {
		return errors.New("-first-auto requires one -first-alone table shape in a counted campaign")
	}
	if cfg.FirstCutoff != nil && !cfg.FirstAuto {
		return errors.New("-first-cutoff requires -first-auto")
	}
	for name := range strings.SplitSeq(cfg.LeaveInstance, ",") {
		if _, ok := table.shape(name); cfg.LeaveInstance != "" && !ok {
			return fmt.Errorf("-leave-instance names %q, no shape of the table", name)
		}
	}
	if _, ok := table.shape(cfg.MemorySplit); cfg.MemorySplit != "" && !ok {
		return fmt.Errorf("-connection-memory-split %s is no shape of the table", cfg.MemorySplit)
	}
	for _, f := range strings.Split(in.headroom, ",") {
		if in.headroom == "" {
			break
		}
		if by, hour, err := headroomFactor(f); err != nil || by < 1 || by == 1 && hour == "" {
			return fmt.Errorf("-headroom %q: the factor %q is not a number above 1, or one from 1 on with -HH, the hour of the day whose load its step sends", in.headroom, f)
		}
		cfg.Headroom = append(cfg.Headroom, f)
	}
	if cfg.HeadroomDuration <= 0 && (len(cfg.Headroom) > 0 || cfg.MemorySplit != "") {
		return errors.New("-headroom-duration must be above 0 with headroom factors or -connection-memory-split")
	}
	needs := func(flag string, missing bool, why string) error {
		if missing {
			return fmt.Errorf("-%s is required: %s", flag, why)
		}
		return nil
	}
	shared, alone, aprime, hyperdisk, restarts := false, false, false, false, false
	for _, s := range table.Shapes {
		shared = shared || s.Case == shapeShared
		alone = alone || s.Case == shapeAlone
		aprime = aprime || s.Copy == tableCopyAPrime
		hyperdisk = hyperdisk || s.DiskType == tableDiskHyperdisk
		restarts = restarts || len(s.Restarts) > 0
	}
	for _, err := range []error{
		needs("aprime-sql", aprime && in.aprimeSQL == "", "the table holds an A' shape, whose copy turns A into A' before its multiply"),
		needs("neighbour-profile", (shared || alone) && in.neighbourProfile == "", "the table holds a shared shape, whose run carries the neighbour load, or a shape alone, whose neighbours' instance is priced from it"),
		needs("neighbour-schema-args", shared && in.neighbourSchemaArgs == "", "the table holds a shared shape, whose copy's neighbour databases take the neighbours' schemas"),
		needs("neighbour-releases", shared && cfg.NeighbourReleases == "" && cfg.Rehearsal == "", "the table holds a shared shape, whose run stands on the hour of the other databases' load, read since the last release that changed it: a file that holds [] says that none did"),
		needs("neighbour-tier", cfg.NeighbourTierRuling != "" && cfg.NeighbourTier == "", "-neighbour-tier-ruling is a ruling on that calibration"),
		needs("neighbour-tier", alone && cfg.NeighbourTier == "", "the table holds a shape alone, priced with the instance its neighbours would take"),
		needs("hyperdisk-copy-tier", hyperdisk && cfg.HyperdiskTier == "", "the table holds a Hyperdisk shape, whose copy is built on the largest tier of its series"),
		needs("prewarm-duration and -prewarm-at", restarts && (cfg.PrewarmDuration <= 0 || cfg.PrewarmAt <= 0), "the table holds a shape with restarts, each a step of -prewarm-duration restarted -prewarm-at into it"),
	} {
		if err != nil {
			return err
		}
	}
	warmup, duration, restartAt := time.Duration(cfg.Warmup), time.Duration(cfg.PrewarmDuration), time.Duration(cfg.PrewarmAt)
	if restarts && (restartAt <= warmup || restartAt >= warmup+duration) {
		return fmt.Errorf("-prewarm-at %s gives a restart outside its step's window: it counts from the start of the step's warm-up, while the window opens after -warmup %s and lasts -prewarm-duration %s: give -prewarm-at more than %s and less than %s",
			restartAt, warmup, duration, warmup, warmup+duration)
	}
	if err := checkRecallInputs(cfg); err != nil {
		return err
	}
	if _, shared := table.shape("seed-shared"); shared || !cfg.DryRun || cfg.RehearsalReport != "" {
		if err := c.checkRehearsalReport(cfg.RehearsalReport); err != nil {
			return err
		}
	}
	if err := checkPreparedRecallConfig(cfg, dir); err != nil {
		return err
	}
	if len(in.values) > 0 && cfg.RecallCommand == "" {
		return errors.New("-recall-value goes with a recall check, -recall-command")
	}
	if !(cfg.PrewarmSessionMiBps > 0 && cfg.PrewarmProbeMs > 0) {
		return fmt.Errorf("-prewarm-session-mibps %g and -prewarm-probe-ms %g must be above 0: a run's session count is computed from them", cfg.PrewarmSessionMiBps, cfg.PrewarmProbeMs)
	}
	for _, tier := range []struct{ flag, tier string }{{"copy-tier", cfg.CopyTier}, {"hyperdisk-copy-tier", cfg.HyperdiskTier}} {
		if _, ok := tierVCPUs(tier.tier); tier.tier != "" && !ok {
			return fmt.Errorf("-%s %q is not a Cloud SQL tier", tier.flag, tier.tier)
		}
	}
	if cfg.CopyStorageGB == 0 {
		cfg.CopyStorageGB = table.Shapes[0].StorageGB
	}
	if cfg.CopyStorageGB < cloudSQLMinDiskGB || cfg.CopyStorageGB > table.Shapes[0].StorageGB {
		return fmt.Errorf("-copy-storage-gb %d is not from %d to the table's storage_gb %d: a clone's disk is raised to its shape's, never shrunk", cfg.CopyStorageGB, cloudSQLMinDiskGB, table.Shapes[0].StorageGB)
	}
	if cfg.HarnessLoadgen == "" {
		if cfg.HarnessLoadgen, err = os.Executable(); err != nil {
			return fmt.Errorf("-harness-loadgen: this loadgen's path: %w", err)
		}
	}
	if cfg.Repo, err = filepath.Abs(cfg.Repo); err != nil {
		return err
	}
	if !filepath.IsAbs(cfg.RulesSeedDSNFile) {
		if cfg.RulesSeedDSNFile, err = filepath.Abs(cfg.RulesSeedDSNFile); err != nil {
			return err
		}
	}
	if rel, err := filepath.Rel(dir, cfg.RulesSeedDSNFile); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("-rules-seed-dsn-file %s is under -state, whose files are stored off the pod: keep the DSN outside it", cfg.RulesSeedDSNFile)
	}
	for _, program := range []*string{&cfg.ClusterSh, &cfg.HarnessLoadgen} {
		if strings.Contains(*program, string(filepath.Separator)) {
			if *program, err = filepath.Abs(*program); err != nil {
				return err
			}
		}
	}
	for _, a := range []struct {
		flag, file string
		into       *[]string
		allowEnv   bool
	}{{"up-args", in.upArgs, &cfg.UpArgs, false}, {"replay-args", in.replayArgs, &cfg.ReplayArgs, false}, {"prepare-args", in.prepareArgs, &cfg.PrepareArgs, true}} {
		if *a.into, err = readCampaignArgs(a.flag, a.file, a.allowEnv); err != nil {
			return err
		}
	}
	if list := argAfterFlag(cfg.PrepareArgs, "--private-projects"); list != "none" {
		return errors.New("-prepare-args: a campaign's Jobs take --private-projects none alone, and it must be given. The copy finds by itself the projects " +
			"that were private at the recovery point; for one switched to private since, restore from a newer recovery point")
	}
	if aprime && slices.Contains(cfg.PrepareArgs, "--before-multiply-sql") {
		return errors.New("-prepare-args gives --before-multiply-sql, which every copy takes, and the table holds an A' shape, whose copy takes it from -aprime-sql: " +
			"a campaign gives a copy one such file")
	}
	cfg.ReplayArgs, cfg.HeadroomMix = splitHeadroomMixes(cfg.ReplayArgs)
	if err := cfg.readLoads(); err != nil {
		return fmt.Errorf("-replay-args: %w", err)
	}
	if path := argAfterFlag(cfg.ReplayArgs, "--mix-top-up"); path != "" {
		top, err := readMixTopUp(path)
		if err != nil {
			return err
		}
		cfg.MixTopUpSHA256 = top.sha256
	}
	if path := argAfterFlag(cfg.ReplayArgs, "--search-profile"); path != "" {
		profile, err := readSearchProfile(path)
		if err != nil {
			return err
		}
		cfg.SearchProfileSHA256 = profile.SHA256
	}
	if path := argAfterFlag(cfg.ReplayArgs, "--"+editDocumentsFlag); path != "" {
		edited, err := readEditDocuments(path)
		if err != nil {
			return err
		}
		cfg.EditDocumentsSHA256 = edited.SHA256
	}
	if err := configureCampaignSearchReplacement(&cfg); err != nil {
		return err
	}
	if class := argAfterFlag(cfg.UpArgs, "--runner-compute-class"); cfg.SQLProxy != nil && (class == "" || class == "none") {
		return errors.New("-up-args gives no --runner-compute-class: with the Auth Proxy the driving pod asks for more CPUs than Autopilot's default class takes, so every shape run would be refused")
	}
	if err := checkCampaignGraphQLCosts(cfg.UpArgs); err != nil {
		return err
	}
	dump := &campaignDump{Index: 1, Bucket: in.bucket, Prefix: in.prefix, Claim: in.claim, ManifestSHA: in.manifestSHA, AcceptReason: in.acceptReason,
		Snapshot: in.snapshot, ServerCommit: cfg.ServerCommit, TitleColumns: in.titleColumns}
	if in.seedManifest != "" {
		m, _, err := readSeedManifest(in.seedManifest)
		if err != nil {
			return fmt.Errorf("-seed-manifest: %w", err)
		}
		if multiple := argAfterFlag(cfg.PrepareArgs, "--multiple"); multiple != "" && multiple != "1" {
			return fmt.Errorf("-prepare-args gives --multiple %s: the seed is copied at multiple 1", multiple)
		}
		if argAfterFlag(cfg.UpArgs, "--github-fake") == "" || argAfterFlag(cfg.ReplayArgs, "--merges-per-day") == "" {
			return errors.New("-seed-manifest: a run on a seed's copy stages stored pull requests for delivery reconcile's attribution pass, " +
				"which needs a copy with a GitHub App and delivery settings: give --github-fake in -up-args and --merges-per-day in -replay-args")
		}
		dump.Snapshot, dump.SeedIssue, dump.SeedSHA256 = m.Window.To.UTC(), in.seedIssue, m.Seed.DumpSHA256
	}
	if cfg.Rehearsal != "" {
		c.say("a rehearsal (%s): it writes no counted run, and its records are not the dry run's", cfg.Rehearsal)
	}
	inputs := filepath.Join(dir, "inputs")
	if err := os.MkdirAll(inputs, 0o755); err != nil {
		return err
	}
	keep := func(src, name string) (string, error) {
		if src == "" {
			return "", nil
		}
		b, err := os.ReadFile(src)
		if err != nil {
			return "", err
		}
		dst, err := filepath.Abs(filepath.Join(inputs, name))
		if err != nil {
			return "", err
		}
		return dst, os.WriteFile(dst, b, 0o644)
	}
	for _, a := range []struct {
		flag string
		args []string
	}{{"up-args", cfg.UpArgs}, {"replay-args", cfg.ReplayArgs}, {"replay-args", cfg.HeadroomMix}, {"prepare-args", cfg.PrepareArgs}} {
		if err := keepArgFiles(filepath.Join(inputs, a.flag), a.args); err != nil {
			return fmt.Errorf("-%s: %w", a.flag, err)
		}
	}
	if cfg.Table, err = keep(in.table, "table.json"); err != nil {
		return err
	}
	if cfg.APrimeSQL, err = keep(in.aprimeSQL, "aprime.sql"); err != nil {
		return err
	}
	if in.neighbourProfile != "" {
		if cfg.NeighbourProfile, err = keepGzipped(in.neighbourProfile, filepath.Join(inputs, "neighbour-profile.json.gz")); err != nil {
			return err
		}
	}
	if cfg.NeighbourTier, err = keep(cfg.NeighbourTier, "neighbour-tier.json"); err != nil {
		return err
	}
	if cfg.NeighbourReleases, err = keepNeighbourReleases(cfg.NeighbourReleases, inputs); err != nil {
		return err
	}
	if in.neighbourSchemaArgs != "" {
		if cfg.NeighbourSchemaArgs, err = readNeighbourSchemaArgs(in.neighbourSchemaArgs); err != nil {
			return err
		}
	}
	if cfg.DegradedEvidence, err = keep(cfg.DegradedEvidence, "degraded-mark-evidence.log"); err != nil {
		return err
	}
	if cfg.NamedChanges, err = keep(cfg.NamedChanges, "named-changes.json"); err != nil {
		return err
	}
	for _, k := range []struct {
		into *string
		name string
	}{{&cfg.HubGrowth, "hub-growth.json"}, {&cfg.DryRunSteps, "dry-run-steps.json"}, {&cfg.TenTimesSteps, "ten-times-steps.json"}, {&cfg.SessionSpread, "session-spread.json"},
		{&cfg.RehearsalReport, "rehearsal-report.json"}} {
		if *k.into, err = keep(*k.into, k.name); err != nil {
			return err
		}
	}
	if cfg.DryRunShared != "" {
		if cfg.DryRunShared, err = snapshotCampaignDryRunHalf(cfg.DryRunShared, filepath.Join(inputs, "dry-run-shared")); err != nil {
			return err
		}
	}
	if cfg.PublicProjects != "" {
		if cfg.PublicProjects, err = c.keepPublicProjects(cfg.PublicProjects, inputs); err != nil {
			return err
		}
	}
	if cfg.MarkSQL, err = keep(cfg.MarkSQL, "mark.sql"); err != nil {
		return err
	}
	if cfg.GuardSQL, err = keep(cfg.GuardSQL, "guard.sql"); err != nil {
		return err
	}
	if cfg.Schedule, err = keep(cfg.Schedule, filepath.Base(cfg.Schedule)); err != nil {
		return err
	}
	pair, err := c.takeCatalogPair(ctx, in, cfg, inputs)
	if err != nil {
		return err
	}
	if in.seedManifest != "" {
		if err := os.MkdirAll(filepath.Join(inputs, "seed"), 0o755); err != nil {
			return err
		}
		if dump.SeedManifest, err = keep(in.seedManifest, filepath.Join("seed", filepath.Base(in.seedManifest))); err != nil {
			return err
		}
		for _, step := range []struct{ name, sql string }{{"seed-live-checks.sql", seedLiveChecksSQL}, {"seed-derived-rows.sql", seedDerivedRowsSQL}} {
			path := filepath.Join(filepath.Dir(dump.SeedManifest), step.name)
			if err := os.WriteFile(path, []byte(step.sql), 0o644); err != nil {
				return err
			}
			dump.SeedSteps = append(dump.SeedSteps, path)
		}
	}
	var version *campaignRecallVersion
	switch {
	case cfg.RecallCommand != "":
		if version, err = c.keepRecallVersion(cfg.RecallCommand, cfg.RecallInputs, cfg.RecallCommit); err != nil {
			return err
		}
		cfg.RecallCommand, cfg.RecallInputs = version.Command, version.Inputs
	}
	if cfg.RecallBuildLock != "" {
		if cfg.RecallBuildLock, err = filepath.Abs(cfg.RecallBuildLock); err != nil {
			return err
		}
	}
	var versions []*campaignRecallVersion
	if version != nil {
		version.Time, version.Values = cfg.RecallTime, in.values
		versions = append(versions, version)
	}
	if cfg.RecallDryRun != "" {
		if cfg.RecallDryRun, err = keep(cfg.RecallDryRun, campaignDryRunCheckFile); err != nil {
			return err
		}
		if err := refuseUnprovenCheck(cfg, version); err != nil {
			return err
		}
	}
	drawn := make([]byte, 2)
	if _, err := rand.Read(drawn); err != nil {
		return err
	}
	c.table = table
	id, at := "c"+hex.EncodeToString(drawn), c.now()
	if in.copyJob != "" {
		id = campaignCopyJobName.FindStringSubmatch(in.copyJob)[1]
	}
	c.st = &campaignState{Schema: campaignSchema, ID: id, StartedAt: at, LogRun: firstLogRun(id, at), Config: cfg, RecallVersions: versions,
		CatalogPair: pair, Dumps: []*campaignDump{dump}, SecondRun: in.secondRun, KeepCopy: in.keepCopy, CopyJob: in.copyJob,
		FailureStops: map[string]string{}}
	if cfg.FirstAuto {
		c.st.FirstGate = &campaignFirstGate{Kind: firstGateReview, Dump: dump.Index, Since: c.now()}
	}
	return c.startRecords(ctx)
}

func checkRecallInputs(cfg campaignConfig) error {
	check := cfg.RecallCommand != ""
	switch {
	case check && !cfg.RecallLauncher:
		return errors.New("-recall-command requires -recall-launcher")
	case check && (len(cfg.RecallInputs) == 0 || cfg.RecallSource == "" || !campaignFullCommit(cfg.RecallCommit)):
		return fmt.Errorf("-recall-command needs its -recall-input files, -recall-source, where they were posted with their version, and -recall-commit, the full commit they came from (given %q)", cfg.RecallCommit)
	case !check && (len(cfg.RecallInputs) > 0 || cfg.RecallSource != "" || cfg.RecallCommit != ""):
		return errors.New("-recall-input, -recall-source and -recall-commit go with -recall-command")
	case cfg.DryRun && cfg.RecallDryRun != "":
		return errors.New("-recall-dry-run goes with a counted campaign: the dry run records its own check")
	case check && !cfg.DryRun && cfg.RecallDryRun == "":
		return errors.New("-recall-dry-run is required: a campaign starts only with a check version a dry run ran with every input the campaign passes, its dry-run-check.json")
	case !cfg.RecallLauncher && (cfg.RecallGOARCH != "" || cfg.RecallBuildLock != ""):
		return errors.New("-recall-goarch and -recall-build-lock go with -recall-launcher")
	case !check && (cfg.RecallTime != 0 || len(cfg.DepthConstants) > 0 || cfg.RecallDryRun != ""):
		return errors.New("-recall-time, -depth-constant and -recall-dry-run go with a recall check, -recall-command")
	case !check:
		return nil
	case cfg.RecallTime <= 0:
		return errors.New("the recall check needs -recall-time, its given time, above 0")
	case len(cfg.StandIns) > 0 && !cfg.DryRun:
		return errors.New("-dry-run-stand-in goes with -dry-run: a counted campaign's check runs at the head's own values")
	}
	var unmapped []string
	for _, name := range campaignCheckNames() {
		if _, standIn := cfg.StandIns[name]; cfg.DepthConstants[name] == "" && !standIn {
			unmapped = append(unmapped, name)
		}
	}
	if len(unmapped) > 0 {
		return fmt.Errorf("no -depth-constant maps the check's %s to the server build's constants%s, so the check cannot start: post them for the check's owner",
			strings.Join(unmapped, ", "), map[bool]string{true: ", and no -dry-run-stand-in gives them", false: ""}[cfg.DryRun])
	}
	return nil
}

const campaignDryRunCheckFile = "dry-run-check.json"

type campaignCheckProof struct {
	Version           map[string]string `json:"version"`
	ContentVersion    string            `json:"content_version,omitempty"`
	Inputs            []string          `json:"inputs"`
	RecallTime        campaignDuration  `json:"recall_time"`
	Record            string            `json:"record"`
	RecallOnly        bool              `json:"recall_only,omitempty"`
	Failure           string            `json:"failure,omitempty"`
	InputFault        string            `json:"input_fault,omitempty"`
	SetupStop         string            `json:"setup_stop,omitempty"`
	IncompleteAtLimit string            `json:"incomplete_at_limit,omitempty"`
}

func refuseUnprovenCheck(cfg campaignConfig, v *campaignRecallVersion) error {
	proof, _, err := readStepFile[campaignCheckProof](cfg.RecallDryRun, "dry-run check", "a dry run's dry-run-check.json", false)
	if err == nil {
		err = checkProof(proof, v)
	}
	if err != nil {
		return fmt.Errorf("-recall-dry-run: %w", err)
	}
	return nil
}

func readNeighbourSchemaArgs(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("-neighbour-schema-args: %w", err)
	}
	var args []string
	if err := json.Unmarshal(b, &args); err != nil {
		return nil, fmt.Errorf("-neighbour-schema-args %s is not a JSON array of strings: %w", file, err)
	}
	for _, a := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		switch {
		case !strings.HasPrefix(a, "-"):
		case name == "catalog":
			return nil, fmt.Errorf("-neighbour-schema-args %s gives %s, which neighbour-schema no longer takes: the campaign gives it the catalog snapshot pair it holds as -catalog-snapshots", file, a)
		case slices.Contains([]string{"profile", "repo", "out", "catalog-snapshots"}, name):
			return nil, fmt.Errorf("-neighbour-schema-args %s gives %s, which the campaign sets itself", file, a)
		}
	}
	return args, nil
}

const campaignStoreTimeout = 2 * time.Minute

func (c *campaign) readCatalogPair(ctx context.Context, store, dir string) (*catalogSnapshotPair, map[string][]byte, string, error) {
	if store != "" {
		s, err := parseCatalogStore(store)
		if err != nil {
			return nil, nil, store, err
		}
		tokens, err := c.tokens(ctx)
		if err != nil {
			return nil, nil, s.String(), err
		}
		pair, bodies, err := readCatalogStore(ctx, &http.Client{Timeout: campaignStoreTimeout}, c.storage, tokens, s, c.now())
		return pair, bodies, s.String(), err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, nil, dir, err
	}
	pair, err := chooseCatalogPair(abs, c.now())
	if err != nil {
		return nil, nil, abs, err
	}
	bodies := map[string][]byte{}
	for _, f := range []catalogSnapshotFile{pair.newer, pair.older} {
		if bodies[f.name()], err = os.ReadFile(f.path); err != nil {
			return nil, nil, abs, err
		}
	}
	return pair, bodies, abs, nil
}

func (c *campaign) takeCatalogPair(ctx context.Context, in campaignStart, cfg campaignConfig, inputs string) (*campaignCatalogPair, error) {
	pair, bodies, source, err := c.readCatalogPair(ctx, in.catalogStore, in.catalogSnapshots)
	var none catalogNoPair
	switch {
	case errors.As(err, &none):
	case err != nil:
		return nil, err
	default:
		if aged := pair.checkAge(c.now()); aged != nil {
			pair, none = nil, catalogNoPair{fmt.Sprintf("%s holds as its pair %s, but %v", source, pair.reason(), aged)}
		}
	}
	held := &campaignCatalogPair{Source: source, ReadAt: c.now()}
	switch {
	case pair == nil && !cfg.DryRun:
		c.say("FOR INFRA-9502'S ARCHITECT: the counted campaign starts no wave, makes nothing and keeps no state: it holds no usable catalog snapshot pair "+
			"(the newest usable snapshot and the newest usable one started %s before it, neither more than 7 days old): %s", catalogPairWindow(), none.why)
		return nil, fmt.Errorf("no usable catalog snapshot pair: %s", none.why)
	case pair == nil:
		held.None = none.why
		c.say("the dry run runs on the neighbour profile's seed sizes: it holds no usable catalog snapshot pair: %s", none.why)
	default:
		held.Dir, held.Chosen = filepath.Join(inputs, "catalog-snapshots"), pair.reason()
		if err := os.MkdirAll(held.Dir, 0o755); err != nil {
			return nil, err
		}
		for i, f := range []catalogSnapshotFile{pair.newer, pair.older} {
			kept := filepath.Join(held.Dir, f.name())
			if err := os.WriteFile(kept, bodies[f.name()], 0o644); err != nil {
				return nil, err
			}
			held.Snapshots = append(held.Snapshots, campaignCatalogSnapshot{Role: []string{"newer", "older"}[i], File: kept, StartedAt: f.snapshot.Started,
				Complete: f.snapshot.Complete, SHA256: f.sha256})
		}
		for _, d := range pair.newer.snapshot.Databases {
			held.Databases = append(held.Databases, campaignCatalogDatabase{Name: d.Name, State: d.State, Reason: d.Reason})
		}
		c.say("the catalog snapshot pair from %s, kept in %s: %s", source, held.Dir, held.Chosen)
	}
	if cfg.NeighbourProfile == "" {
		return held, nil
	}
	profile, _, err := readNeighbourProfile(cfg.NeighbourProfile)
	if err != nil {
		return nil, fmt.Errorf("-neighbour-profile: %w", err)
	}
	if err := checkCampaignProfile(profile, pair, held.None); err != nil {
		return nil, err
	}
	return held, nil
}

func checkCampaignProfile(p neighbourProfile, pair *catalogSnapshotPair, none string) error {
	pairText := func(older, newer *neighbourSnapshotRef) string {
		return fmt.Sprintf("the catalog snapshot pair of %s (sha256 %s) and %s (sha256 %s)", older.StartedAt.Format(time.RFC3339), older.SHA256,
			newer.StartedAt.Format(time.RFC3339), newer.SHA256)
	}
	made := "the dry run's seed sizes, with no catalog snapshot pair"
	if p.Sizes.Older != nil && p.Sizes.Newer != nil {
		made = pairText(p.Sizes.Older, p.Sizes.Newer)
	}
	switch {
	case pair == nil && p.Sizes.Newer == nil:
		return nil
	case pair == nil:
		return fmt.Errorf("-neighbour-profile was made from %s, but the campaign holds no usable catalog snapshot pair (%s): make it again with neighbour-profile -seed-sizes", made, none)
	}
	older, newer := neighbourSnapshotRefOf(pair.older), neighbourSnapshotRefOf(pair.newer)
	same := func(a, b *neighbourSnapshotRef) bool {
		return a != nil && a.SHA256 == b.SHA256 && a.StartedAt.Equal(b.StartedAt)
	}
	if same(p.Sizes.Older, older) && same(p.Sizes.Newer, newer) {
		return nil
	}
	return fmt.Errorf("-neighbour-profile was made from %s, and the campaign holds %s: make the profile again with neighbour-profile -catalog-snapshots, a directory of that pair",
		made, pairText(older, newer))
}

func campaignDigestRef(ref string) bool {
	repo, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || repo == "" || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func campaignFullCommit(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

func readCampaignArgs(flagName, file string, allowEnv bool) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("-%s: %w", flagName, err)
	}
	var args []string
	if err := json.Unmarshal(b, &args); err != nil {
		return nil, fmt.Errorf("-%s %s is not a JSON array of strings: %w", flagName, file, err)
	}
	for _, a := range args {
		switch {
		case a == "--before-multiply-sql" && flagName == "prepare-args": // the campaign sets it on the A' copy alone, and no other Job knows it
		case slices.Contains(campaignSetFlags, a) || slices.Contains(tableFleetFlags, a):
			return nil, fmt.Errorf("-%s %s gives %s, which the campaign sets itself", flagName, file, a)
		case a == "--dispatch-env" && !allowEnv:
			return nil, fmt.Errorf("-%s %s gives --dispatch-env, which each run takes from its shape's dispatch_env", flagName, file)
		}
	}
	return args, nil
}

type kubeCampaignCluster struct {
	cfg        campaignConfig
	dir        string
	recallArgs map[string][]string
	recallOpen bool
}

func (k kubeCampaignCluster) Create(ctx context.Context, name string, args []string, logRun string) error {
	if args[0] == campaignRoleRecall {
		return k.startRecall(ctx, name, args)
	}
	if err := k.createEndRun(ctx, name, args); err != nil {
		return err
	}
	return k.runJob(ctx, name, k.cfg.jobDeadline(args[0]), []string{"--own-names"}, args, "LOADTEST_LOG_RUN="+logRun)
}

// campaignEndRunAfter is how long a copy's or a run's pods may outlast its instance's --delete-after,
// by which the deployment's sweeper, which runs every 15 minutes, has deleted the instance.
const (
	campaignEndRunAfter   = 20 * time.Minute
	campaignEndRunSpare   = time.Hour
	campaignEndRunRetries = 5
)

var campaignEndRunWait = 10 * time.Minute

func (k kubeCampaignCluster) createEndRun(ctx context.Context, name string, args []string) error {
	deleteAfter := argAfterFlag(args, "--delete-after")
	if deleteAfter == "" {
		return nil
	}
	life, err := time.Parse(time.RFC3339, deleteAfter)
	if err != nil {
		return fmt.Errorf("the Job %s's --delete-after: %w", name, err)
	}
	end, at := name+"-end", life.Add(campaignEndRunAfter)
	endArgs := []string{"end-run", "--namespace", k.cfg.Namespace, "--job", name, "--at", stampUTC(at)}
	out, err := k.kubectl(ctx, "get", "job", end, "--ignore-not-found", "-o", "json")
	if err != nil {
		return err
	}
	if out != "" {
		s, err := campaignJobStatusOf([]byte(out))
		if err != nil {
			return err
		}
		var made struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Args []string `json:"args"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal([]byte(out), &made); err != nil {
			return fmt.Errorf("the Job %s: %w", end, err)
		}
		if c := made.Spec.Template.Spec.Containers; s.State == jobRunning && len(c) == 1 && slices.Equal(c[0].Args, endArgs) {
			return k.waitEndRun(ctx, name, at)
		}
		if _, err := k.kubectl(ctx, "delete", "job", end, "--ignore-not-found", "--cascade=foreground"); err != nil {
			return err
		}
	}
	if err := k.runJob(ctx, end, time.Until(at)+campaignEndRunSpare, []string{"--retries", strconv.Itoa(campaignEndRunRetries)}, endArgs); err != nil {
		return err
	}
	return k.waitEndRun(ctx, name, at)
}

func (k kubeCampaignCluster) waitEndRun(ctx context.Context, name string, at time.Time) error {
	end := name + "-end"
	want := fmt.Sprintf("end-run: deletes what is left of %s's run at %s", name, stampUTC(at))
	bound, stop := context.WithTimeout(ctx, campaignEndRunWait)
	defer stop()
	var ready, logs string
	for {
		var readyErr, logErr error
		ready, readyErr = k.kubectl(bound, "get", "job", end, "-o", "jsonpath={.status.ready}")
		logs, logErr = k.kubectl(bound, "logs", "job/"+end, "--pod-running-timeout=1s")
		if readyErr == nil && logErr == nil && ready == "1" &&
			(strings.Contains(logs+"\n", want+"\n") || strings.Contains(logs, want+";")) {
			return nil
		}
		if !sleepUntil(bound, time.Now().Add(5*time.Second)) {
			break
		}
	}
	remove, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	_, err := k.kubectl(remove, "delete", "job", end, "--ignore-not-found", "--cascade=foreground", "--wait=false")
	return errors.Join(fmt.Errorf("the cleanup Job %s did not have one ready pod and announce %q within %s; cleanup deletion was requested and no run Job %s was made (last ready %q)",
		end, want, campaignEndRunWait, name, ready), err)
}

func (k kubeCampaignCluster) runJob(ctx context.Context, name string, deadline time.Duration, flags, args []string, env ...string) error {
	cmd := exec.CommandContext(ctx, k.cfg.ClusterSh, slices.Concat([]string{"run-job", "--create", "--name", name,
		"--namespace", k.cfg.Namespace, "--image", k.cfg.Image,
		"--active-deadline-seconds", strconv.FormatInt(int64(deadline.Seconds()), 10)}, flags, []string{"--"}, args)...)
	cmd.Env = append(append(os.Environ(), "LOADTEST_CLUSTER_LOADGEN="+k.cfg.HarnessLoadgen), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("cluster.sh run-job --create: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if got := strings.TrimSpace(string(out)); got != name {
		return fmt.Errorf("cluster.sh run-job --create printed %q, not the Job's name %s", got, name)
	}
	return nil
}

func (k kubeCampaignCluster) Status(ctx context.Context, name string) (campaignJobStatus, error) {
	if args, known := k.recallArgs[name]; known {
		return k.recallStatus(ctx, name, args)
	}
	return k.jobStatus(ctx, name)
}

func (k kubeCampaignCluster) Made(ctx context.Context, name string) (campaignMadeJob, error) {
	out, err := k.kubectl(ctx, "get", "job", name, "-o", "json")
	if err != nil {
		return campaignMadeJob{}, err
	}
	var job struct {
		Metadata struct {
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Args []string `json:"args"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(out), &job); err != nil {
		return campaignMadeJob{}, fmt.Errorf("the Job %s: %w", name, err)
	}
	if len(job.Spec.Template.Spec.Containers) != 1 || job.Metadata.CreationTimestamp.IsZero() {
		return campaignMadeJob{}, fmt.Errorf("the Job %s is none of cluster.sh run-job: it has %d containers and was made at %s", name, len(job.Spec.Template.Spec.Containers), stampUTC(job.Metadata.CreationTimestamp))
	}
	return campaignMadeJob{CreatedAt: job.Metadata.CreationTimestamp, Args: job.Spec.Template.Spec.Containers[0].Args}, nil
}

func (k kubeCampaignCluster) jobStatus(ctx context.Context, name string) (campaignJobStatus, error) {
	out, err := k.kubectl(ctx, "get", "job", name, "-o", "json")
	if err != nil {
		if strings.Contains(err.Error(), "NotFound") {
			return campaignJobStatus{State: jobAbsent}, nil
		}
		return campaignJobStatus{}, err
	}
	return campaignJobStatusOf([]byte(out))
}

func campaignJobStatusOf(b []byte) (campaignJobStatus, error) {
	var job struct {
		Status struct {
			Conditions []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Reason  string `json:"reason"`
				Message string `json:"message"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := json.Unmarshal(b, &job); err != nil {
		return campaignJobStatus{}, fmt.Errorf("a Job's status: %w", err)
	}
	for _, cond := range job.Status.Conditions {
		if cond.Status != "True" {
			continue
		}
		switch cond.Type {
		case "Complete":
			return campaignJobStatus{State: jobSucceeded}, nil
		case "Failed":
			return campaignJobStatus{State: jobFailed, Reason: strings.TrimSpace(cond.Reason + ": " + cond.Message)}, nil
		}
	}
	return campaignJobStatus{State: jobRunning}, nil
}

func (k kubeCampaignCluster) Fetch(ctx context.Context, name string, from, to time.Time, dir string) error {
	if _, known := k.recallArgs[name]; known {
		if err := k.recoverRecall(ctx, name); err != nil {
			return err
		}
		return k.fetchRecall(name, dir)
	}
	return jobFilesFetchCommand(ctx, k.fetchArgs(name, from, to, dir), googleTokenSource, loggingQuota)
}

func (k kubeCampaignCluster) fetchArgs(name string, from, to time.Time, dir string) []string {
	return []string{"-project", k.cfg.Project, "-view", k.cfg.LogView, "-namespace", k.cfg.Namespace, "-job", name, "-run", name,
		"-from", stampUTC(from), "-to", stampUTC(to), "-out", dir}
}

func (k kubeCampaignCluster) recallDir(name string) string {
	return filepath.Join(k.dir, "recall-local", name)
}

func (k kubeCampaignCluster) fetchRecall(name, dir string) error {
	for _, file := range []string{campaignRecallFile, "recall.log"} {
		found, err := filepath.Glob(filepath.Join(k.recallDir(name), "root", "recall", "*", file))
		if err != nil || len(found) == 0 {
			continue
		}
		b, err := os.ReadFile(found[0])
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, file), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// kubectlTransient is what kubectl prints where the API server or the network between them failed, and
// not the request.
var kubectlTransient = regexp.MustCompile(`(?m)^(Unable to connect to the server: |The connection to the server .* was refused|Error from server: (error dialing backend|etcdserver): |` +
	`Error from server \((InternalError|ServiceUnavailable|Timeout|ServerTimeout|TooManyRequests)\): |error: .*(connection refused|connection reset by peer|TLS handshake timeout|i/o timeout))`)

const (
	kubectlTries = 30
	// kubectlMost is past the longest wait a campaign gives kubectl.
	kubectlMost = time.Hour
)

var kubectlRetryWait = 10 * time.Second

// kubectl asks again where kubectlTransient matches: every request of a campaign can be made twice.
func (k kubeCampaignCluster) kubectl(ctx context.Context, args ...string) (string, error) {
	for try := 1; ; try++ {
		bound, stop := context.WithTimeout(ctx, kubectlMost)
		cmd := exec.CommandContext(bound, "kubectl", append([]string{"-n", k.cfg.Namespace}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		stop()
		if err == nil {
			return strings.TrimSpace(string(out)), nil
		}
		if try == kubectlTries || !kubectlTransient.Match(stderr.Bytes()) || !sleepUntil(ctx, time.Now().Add(kubectlRetryWait)) {
			return "", fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
	}
}

// configMapFile reads the JSON file that a ConfigMap holds, and says whether the ConfigMap is there.
func (k kubeCampaignCluster) configMapFile(ctx context.Context, configMap, file string, v any) (bool, error) {
	out, err := k.kubectl(ctx, "get", "configmap", configMap, "--ignore-not-found", "-o", "json")
	if err != nil || out == "" {
		return false, err
	}
	var held struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &held); err != nil {
		return false, fmt.Errorf("the ConfigMap %s: %w", configMap, err)
	}
	if err := json.Unmarshal([]byte(held.Data[file]), v); err != nil {
		return false, fmt.Errorf("the ConfigMap %s's %s: %w", configMap, file, err)
	}
	return true, nil
}

// FirstWord reads the ConfigMap that holds the word on the first run, or nothing where there is none.
func (k kubeCampaignCluster) FirstWord(ctx context.Context, configMap string) (*campaignFirstWord, error) {
	var word campaignFirstWord
	if held, err := k.configMapFile(ctx, configMap, campaignFirstWordFile, &word); err != nil || !held {
		return nil, err
	}
	return &word, nil
}

// GivenFlags reads the ConfigMap that holds the file of loadgen production-flags, or nothing where there is none.
func (k kubeCampaignCluster) GivenFlags(ctx context.Context, configMap string) (*productionFlags, error) {
	var given productionFlags
	if held, err := k.configMapFile(ctx, configMap, productionFlagsFile, &given); err != nil || !held {
		return nil, err
	}
	if given.ReadAt.IsZero() || len(given.Flags) == 0 {
		return nil, fmt.Errorf("the ConfigMap %s's %s holds no read_at or no flag", configMap, productionFlagsFile)
	}
	return &given, nil
}

func (k kubeCampaignCluster) Room(ctx context.Context, runs []string) (campaignRoom, error) {
	var room campaignRoom
	out, err := k.kubectl(ctx, "get", "resourcequota", "-o", "json")
	if err != nil {
		return room, err
	}
	var quotas struct {
		Items []kubeQuota `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &quotas); err != nil {
		return room, fmt.Errorf("kubectl get resourcequota: %w", err)
	}
	if room.Lines, err = quotaRoom(quotas.Items); err != nil {
		return room, err
	}
	var from []string
	for line, free := range map[string]**float64{quotaStorage: &room.Storage, quotaClaims: &room.Claims} {
		if l, ok := room.Lines[line]; ok {
			*free = &l.Free
			from = append(from, l.From)
		}
	}
	slices.Sort(from)
	room.From = strings.Join(from, " and ")
	if len(runs) == 0 {
		return room, nil
	}
	if len(room.Lines) > 0 {
		if room.Used, err = k.usedBy(ctx, runs); err != nil {
			return room, err
		}
	}
	out, err = k.kubectl(ctx, "get", "pvc", "-l", "app.kubernetes.io/part-of=dispatch-loadtest", "-o", "json")
	if err != nil {
		return room, err
	}
	var claims struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Resources struct {
					Requests map[string]string `json:"requests"`
				} `json:"resources"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &claims); err != nil {
		return room, fmt.Errorf("kubectl get pvc: %w", err)
	}
	room.Bound = map[string]campaignClaims{}
	for _, pvc := range claims.Items {
		run := campaignClaimRun(pvc.Metadata.Name, runs)
		if run == "" {
			continue
		}
		b, err := parseMemoryQuantity(pvc.Spec.Resources.Requests["storage"])
		if err != nil {
			return room, fmt.Errorf("the run %s's PVC's storage request: %w", run, err)
		}
		held := room.Bound[run]
		room.Bound[run] = campaignClaims{Bytes: held.Bytes + b, Count: held.Count + 1}
	}
	return room, nil
}

// campaignClaimRun is the run of runs that made the claim: run-job --own-names puts a run's name
// ahead of each of its objects' names, while their run label is an id cluster.sh draws in the Job.
func campaignClaimRun(claim string, runs []string) string {
	owner := ""
	for _, run := range runs {
		if len(run) > len(owner) && strings.HasPrefix(claim, run+"-") {
			owner = run
		}
	}
	return owner
}

var errCampaignNoRunner = errors.New("the run has no runner pod")

func (k kubeCampaignCluster) runner(ctx context.Context, name string) (string, error) {
	pods, err := k.kubectl(ctx, "get", "pods", "-l", "job-name="+name+"-runner", "--field-selector=status.phase=Running", "-o", "jsonpath={.items[*].metadata.name}")
	if err != nil {
		return "", err
	}
	pod, _, _ := strings.Cut(pods, " ")
	if pod == "" {
		return "", fmt.Errorf("%w: %s", errCampaignNoRunner, name)
	}
	return pod, nil
}

// Yield touches the yield file of the prewarm step run name's runner is in, as /work/steps/current
// names it.
func (k kubeCampaignCluster) Yield(ctx context.Context, name string) (string, error) {
	return k.touchStep(ctx, name, "yield")
}

// FixRoom touches the fix-room file of the prewarm step run name's runner is in.
func (k kubeCampaignCluster) FixRoom(ctx context.Context, name string) (string, error) {
	return k.touchStep(ctx, name, "fix-room")
}

func (k kubeCampaignCluster) touchStep(ctx context.Context, name, file string) (string, error) {
	pod, err := k.runner(ctx, name)
	if errors.Is(err, errCampaignNoRunner) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	current, err := k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", "cat /work/steps/current 2>/dev/null; true")
	if err != nil || (current != campaignSwapStep && !strings.HasPrefix(current, "prewarm-")) {
		return "", err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "touch", "/work/steps/"+current+"/"+file)
	return current, err
}

func (k kubeCampaignCluster) Paused(ctx context.Context, name string) (bool, error) {
	pod, err := k.runner(ctx, name)
	if errors.Is(err, errCampaignNoRunner) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	out, err := k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", "cat /work/steps/paused 2>/dev/null; true")
	return out != "", err
}

func (k kubeCampaignCluster) Resume(ctx context.Context, name string) error {
	pod, err := k.runner(ctx, name)
	if err != nil {
		return err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "touch", "/work/steps/resume")
	return err
}

// MarkReady writes on the preparation's Job name which instance holds its ready copy and what that costs an hour. The
// clean-up spares a copy by this mark alone, and can run when nobody reads the campaign's records any more.
func (k kubeCampaignCluster) MarkReady(ctx context.Context, name, instance string, hourUSD float64) error {
	_, err := k.kubectl(ctx, "annotate", "job", name, fmt.Sprintf("dispatch-loadtest/ready-copy=%s %.2f", instance, hourUSD), "--overwrite")
	return err
}

// SwapAsked reads whether run name's runner asked for the index swap after its last step and holds
// no answer yet.
func (k kubeCampaignCluster) SwapAsked(ctx context.Context, name string) (bool, error) {
	pod, err := k.runner(ctx, name)
	if errors.Is(err, errCampaignNoRunner) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	out, err := k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c",
		"test -e /work/steps/"+campaignSwapStep+"/asked && ! test -e /work/steps/"+campaignSwapStep+"/answer && echo asked; true")
	return strings.TrimSpace(out) == "asked", err
}

func (k kubeCampaignCluster) SwapAnswer(ctx context.Context, name, answer string) error {
	pod, err := k.runner(ctx, name)
	if err != nil {
		return err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "sh", "-c", `printf '%s\n' "$1" >/work/steps/`+campaignSwapStep+`/answer`, "sh", answer)
	return err
}

type podCampaignTools struct{}

var campaignCommands = map[string]func([]string) error{
	"judge": runJudge, "neighbour-cpu": runNeighbourCPU, "neighbour-hours": runNeighbourHours, "connection-memory": runConnectionMemory, "shape-price": runShapePrice,
	"search-times": runSearchTimes, "shapes-report": runShapesReport, "campaign-plan": runCampaignPlan, "neighbour-schema": runNeighbourSchema,
}

func (podCampaignTools) Loadgen(_ context.Context, args []string) (int, error) {
	run, ok := campaignCommands[args[0]]
	if !ok {
		return 0, fmt.Errorf("the campaign runs no loadgen %s", args[0])
	}
	err := run(args[1:])
	if err == nil {
		return 0, nil
	}
	_, _ = fmt.Fprintf(os.Stderr, "loadgen %s: %v\n", args[0], err)
	var withStatus exitStatusError
	var badFlags commandFlagError
	switch {
	case errors.As(err, &withStatus):
		return withStatus.status, nil
	case errors.As(err, &badFlags):
		return 2, nil
	}
	return 1, nil
}

func (podCampaignTools) HarnessHelp(ctx context.Context, binary string) (string, error) {
	out, err := exec.CommandContext(ctx, binary, "stub-embed", "-h").CombinedOutput()
	return string(out), err
}

// KubeContext is the context that a kubectl call acts in when it names none, and empty where no kubeconfig names one.
func (podCampaignTools) KubeContext(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "kubectl", "config", "view", "-o", "jsonpath={.current-context}").Output()
	if err != nil {
		return "", fmt.Errorf("reading kubectl's current context: %w", err)
	}
	return string(out), nil
}

func (podCampaignTools) MergeBase(ctx context.Context, repo, commit string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-base", commit, "origin/main")
	cmd.Dir = repo
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

const campaignMigrations = "packages/envoy/internal/dispatch/store/migrations"

func (podCampaignTools) StoreMigrations(ctx context.Context, repo, commit string) (map[string]string, error) {
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return string(out), nil
	}
	migrations := map[string]string{}
	list, err := git("grep", "-lF", "related_checks", commit, "--", campaignMigrations+"/*.up.sql")
	var none *exec.ExitError
	switch {
	case errors.As(err, &none) && none.ExitCode() == 1:
		return migrations, nil
	case err != nil:
		return nil, err
	}
	for _, blob := range strings.Fields(list) {
		text, err := git("show", blob)
		if err != nil {
			return nil, err
		}
		_, path, _ := strings.Cut(blob, ":")
		migrations[path] = text
	}
	return migrations, nil
}

// ImageDigest reads from the registry the digest of image:tag, with an anonymous pull token where
// the registry asks for one (ghcr.io does), as cluster.sh's registry_digest does, and answers the
// image by that digest.
func (podCampaignTools) ImageDigest(ctx context.Context, image, tag string) (string, error) {
	registry, repository, ok := strings.Cut(image, "/")
	if !ok {
		return "", fmt.Errorf("%s names no registry", image)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	manifest := "https://" + registry + "/v2/" + repository + "/manifests/" + url.PathEscape(tag)
	head := func(token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, manifest, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", campaignManifestTypes)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return resp, err
	}
	resp, err := head("")
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		challenge := resp.Header.Get("Www-Authenticate")
		param := func(name string) string {
			_, rest, _ := strings.Cut(challenge, name+`="`)
			v, _, _ := strings.Cut(rest, `"`)
			return v
		}
		realm := param("realm")
		if realm == "" {
			return "", fmt.Errorf("%s answered %s with no token realm", registry, resp.Status)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm+"?service="+url.QueryEscape(param("service"))+
			"&scope="+url.QueryEscape("repository:"+repository+":pull"), nil)
		if err != nil {
			return "", err
		}
		tokenResp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		var token struct {
			Token       string `json:"token"`
			AccessToken string `json:"access_token"`
		}
		err = json.NewDecoder(tokenResp.Body).Decode(&token)
		_ = tokenResp.Body.Close()
		if err != nil || tokenResp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("%s's pull token: %s (%v)", registry, tokenResp.Status, err)
		}
		if resp, err = head(cmp.Or(token.Token, token.AccessToken)); err != nil {
			return "", err
		}
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%s answered %s for %s:%s: %w", registry, resp.Status, image, tag, os.ErrNotExist)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s answered %s for %s:%s", registry, resp.Status, image, tag)
	}
	ref := image + "@" + resp.Header.Get("Docker-Content-Digest")
	if !campaignDigestRef(ref) {
		return "", fmt.Errorf("%s answered no sha256 digest for %s:%s", registry, image, tag)
	}
	return ref, nil
}

func (podCampaignTools) ListInstances(ctx context.Context, project, prefix string) ([]json.RawMessage, error) {
	tokens, err := googleTokenSource(ctx)
	if err != nil {
		return nil, err
	}
	client := oauth2.NewClient(ctx, tokens)
	var out []json.RawMessage
	page := ""
	for {
		u := campaignSQLAdmin + "/projects/" + url.PathEscape(project) + "/instances"
		if page != "" {
			u += "?pageToken=" + url.QueryEscape(page)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("the Admin API answered %s: %s", resp.Status, strings.TrimSpace(string(b)))
		}
		var list struct {
			Items         []json.RawMessage `json:"items"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("the Admin API's instance list: %w", err)
		}
		for _, item := range list.Items {
			var inst struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(item, &inst) == nil && strings.HasPrefix(inst.Name, prefix) {
				out = append(out, item)
			}
		}
		if page = list.NextPageToken; page == "" {
			return out, nil
		}
	}
}

func (podCampaignTools) MemoryMax(ctx context.Context, project, instance string, from, to time.Time) (float64, bool, error) {
	tokens, err := googleTokenSource(ctx)
	if err != nil {
		return 0, false, err
	}
	points, err := readCloudSQLSeries(ctx, shortClient, cloudsqlMonitoringBase, tokens, project, cloudsqlMemoryMetric, campaignAlignMax,
		cloudsqlDatabaseID(project, instance), from, to)
	if err != nil || len(points) == 0 {
		return 0, false, err
	}
	peak := points[0].Value
	for _, p := range points[1:] {
		peak = max(peak, p.Value)
	}
	return peak, true, nil
}

func (podCampaignTools) MeaningBounds(ctx context.Context, binary, repo, commit, outFile string, constants []string) (string, error) {
	args := []string{"meaning-bounds", "-repo", repo, "-commit", commit}
	if outFile != "" {
		if err := os.MkdirAll(filepath.Dir(outFile), 0o755); err != nil {
			return "", err
		}
		args = append(args, "-out", outFile)
	}
	for _, name := range constants {
		args = append(args, "-constant", name)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func (c *campaign) newHead(ctx context.Context, from *campaignDump, server, base, image, fix string) error {
	switch {
	case !campaignDigestRef(image):
		return fmt.Errorf("-dispatch-image %q is not REF@sha256:<64 hex digits>: a Job runs an image by digest", image)
	case !campaignFullCommit(base):
		return fmt.Errorf("-base-commit %q is not a full commit (40 lower-case hex digits): its image is tagged with the full commit", base)
	}
	_, _, depths, err := c.meaningAt(ctx, server, "")
	if err != nil {
		return err
	}
	c.st.Config.ServerCommit, c.st.Config.BaseCommit, c.st.Config.DispatchImage = server, base, image
	c.st.Checks = nil
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.State == jobQueued {
			j.State, j.Late = jobLate, "the campaign took the server commit "+server+" before it started, at which every run goes again"
			c.say("%s's %s run, queued on dump %d, is not made: %s", j.Shape, j.Kind, j.Dump, j.Late)
		}
	}
	c.say("the next dump runs at server commit %s, depths %v (dump %d's commit %s's were %v)%s", server, depths, from.Index, from.ServerCommit, from.Depths,
		map[bool]string{true: "", false: ", the server-code fix " + fix}[fix == ""])
	return nil
}

func (c *campaign) constants() map[string]string {
	constants := maps.Clone(c.st.Config.DepthConstants)
	for _, v := range c.st.RecallVersions {
		if constants == nil && len(v.Constants) > 0 {
			constants = map[string]string{}
		}
		maps.Copy(constants, v.Constants)
	}
	return constants
}

func (c *campaign) meaningAt(ctx context.Context, commit, out string) ([]string, json.RawMessage, map[string]int64, error) {
	cfg := c.st.Config
	mapped := c.constants()
	names := slices.Sorted(maps.Keys(mapped))
	constants := slices.Compact(slices.Sorted(maps.Values(mapped)))
	outText, err := c.tools.MeaningBounds(ctx, cfg.HarnessLoadgen, cfg.Repo, commit, out, constants)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("meaning-bounds at the head's commit %s: %w", commit, err)
	}
	bounds, record, err := parseMeaningBounds(outText)
	if err != nil {
		return nil, nil, nil, err
	}
	var rec struct {
		Constants map[string]struct {
			Value int64 `json:"value"`
		} `json:"constants"`
	}
	if err := json.Unmarshal(record, &rec); err != nil {
		return nil, nil, nil, fmt.Errorf("meaning-bounds' record at %s: %w", commit, err)
	}
	var depths map[string]int64
	for _, name := range names {
		v, ok := rec.Constants[mapped[name]]
		if _, standIn := cfg.StandIns[name]; !ok && standIn {
			continue
		}
		if !ok {
			return nil, nil, nil, fmt.Errorf("meaning-bounds' record at %s holds no value of the depth constant %s, the check's %s", commit, mapped[name], name)
		}
		if depths == nil {
			depths = map[string]int64{}
		}
		depths[name] = v.Value
	}
	return bounds, record, depths, nil
}

func parseMeaningBounds(out string) ([]string, json.RawMessage, error) {
	first, rest, _ := strings.Cut(out, "\n")
	fields := strings.Fields(first)
	var bounds []string
	read := meaningBoundsFlag{}
	for i := 0; i < len(fields); i += 2 {
		if fields[i] != "-bound" || i+1 == len(fields) || strings.Contains(fields[i+1], ",") {
			return nil, nil, fmt.Errorf("meaning-bounds' first line %q is not -bound KIND>N or -bound KIND>=N once for each kind", first)
		}
		if err := read.Set(fields[i+1]); err != nil {
			return nil, nil, fmt.Errorf("meaning-bounds' first line %q: %w", first, err)
		}
		bounds = append(bounds, fields[i+1])
	}
	record := json.RawMessage(strings.TrimSpace(rest))
	switch {
	case len(bounds) == 0:
		return nil, nil, fmt.Errorf("meaning-bounds gave no bound: its first line is %q", first)
	case !json.Valid(record):
		return nil, nil, errors.New("meaning-bounds' record after its first line is not JSON")
	}
	return bounds, record, nil
}

func newestCampaignMigration(repo, commit string) (int64, error) {
	names, err := gitOutput(repo, "ls-tree", "--name-only", commit, "--", campaignMigrations+"/")
	if err != nil {
		return 0, err
	}
	var newest int64
	for _, name := range strings.Fields(names) {
		number, _, _ := strings.Cut(filepath.Base(name), "_")
		if version, err := strconv.ParseInt(number, 10, 64); err == nil && strings.HasSuffix(name, ".up.sql") {
			newest = max(newest, version)
		}
	}
	if newest == 0 {
		return 0, fmt.Errorf("commit %s holds no migration in %s", commit, campaignMigrations)
	}
	return newest, nil
}

// UnruledTables answers only for a seed on the server's newest schema: an older or empty one lacks the
// very tables that may have no rule.
func (podCampaignTools) UnruledTables(ctx context.Context, dsnFile, repo, commit string) ([]string, error) {
	b, err := os.ReadFile(dsnFile)
	if err != nil {
		return nil, err
	}
	newest, err := newestCampaignMigration(repo, commit)
	if err != nil {
		return nil, err
	}
	database, err := store.Open(ctx, strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("open the seed: %w", err)
	}
	defer database.Pool.Close()
	var recorded bool
	if err := database.Pool.QueryRow(ctx, `select to_regclass('public.schema_migrations') is not null`).Scan(&recorded); err != nil {
		return nil, fmt.Errorf("read the seed's migrations: %w", err)
	}
	if recorded {
		if err := database.Pool.QueryRow(ctx, `select exists (select from public.schema_migrations where version = $1)`, newest).Scan(&recorded); err != nil {
			return nil, fmt.Errorf("read the seed's migrations: %w", err)
		}
	}
	if !recorded {
		return nil, fmt.Errorf("the database of -rules-seed-dsn-file has not run migration %d, the newest of the server commit %s, so a table that no copy rule covers could be missing from it: migrate it with the run's build", newest, commit)
	}
	return copyCatalogRuleFailures(ctx, database.Pool, false)
}

func (podCampaignTools) Catalog(ctx context.Context, clusterSh, namespace, image, out string) error {
	cmd := exec.CommandContext(ctx, clusterSh, "catalog", "--namespace", namespace, "--image", image, "--out", out)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = os.Stdout, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cluster.sh catalog: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (podCampaignTools) SeedFetch(ctx context.Context, clusterSh, namespace, manifest, issue, dir string) error {
	cmd := exec.CommandContext(ctx, clusterSh, "seed-fetch", "--namespace", namespace, "--manifest", manifest, "--issue", issue, "--dir", dir)
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = os.Stdout, io.MultiWriter(os.Stderr, &stderr)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cluster.sh seed-fetch: %w: %s", err, lastLines(stderr.String(), 3))
	}
	return nil
}

// SeedCarry runs cluster.sh seed-carry for the prepare Job job, its output in the file log.
func (podCampaignTools) SeedCarry(ctx context.Context, clusterSh, namespace, job, manifest, dir, log string) error {
	f, err := os.Create(log)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, clusterSh, "seed-carry", "--namespace", namespace, "--job", job, "--manifest", manifest, "--dir", dir)
	cmd.Stdout, cmd.Stderr = f, io.MultiWriter(f, &out)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("cluster.sh seed-carry --job %s: %w: %s", job, err, lastLines(out.String(), 3))
	}
	return nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], " ")
}

func renderSharedHalfIdentity(b *strings.Builder, file string) error {
	sum, _, err := readStepFile[shapesSummary](file, "shared half", "a shapes report", false)
	if err != nil {
		return err
	}
	for _, shape := range sum.Shapes {
		if shape.Name != "seed-shared" {
			continue
		}
		for _, run := range shape.Runs {
			if !run.Counted {
				continue
			}
			dir := run.Dir
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(filepath.Dir(file), dir)
			}
			rep, _, err := readStepFile[report](filepath.Join(dir, reportFile), "shared half's run", "a judge report", false)
			if err != nil {
				return err
			}
			servers := string(run.Record.Fleet)
			if rep.Fleet != nil {
				v, err := json.Marshal(rep.Fleet)
				if err != nil {
					return err
				}
				servers = string(v)
			}
			proxies, err := json.Marshal(run.Record.SQLProxy)
			if err != nil {
				return err
			}
			b.WriteString("\n## Shared half and the first paid run\n\n| Reading | Shared dry-run half | First paid run (fill by hand) |\n| --- | --- | --- |\n")
			for _, row := range [][2]string{
				{"Image digest", cmp.Or(rep.Run.HarnessImageRef, run.Record.HarnessImageRef, "absent")},
				{"Harness commit", cmp.Or(rep.Run.HarnessCommit, run.Record.HarnessCommit, "absent")},
				{"Server commit", cmp.Or(rep.Run.ServerCommit, run.Record.ServerCommit, "absent")},
				{"Servers", cmp.Or(servers, "absent")},
				{"Rate multiple", strconv.FormatFloat(rep.Run.Multiples.Rate, 'g', -1, 64)},
				{"Proxies", string(proxies)},
			} {
				fmt.Fprintf(b, "| %s | %s | |\n", row[0], row[1])
			}
			return nil
		}
	}
	return nil
}
