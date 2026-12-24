package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/oauth2"
)

// loadgen campaign runs the campaign of candidate Cloud SQL shapes from the issue pod: it makes the
// dump's copies, runs each wave of shape runs as Jobs that cluster.sh renders, judges each run,
// asks shapes-report for the next wave, and keeps every decision and every Job in its state
// directory before it acts on it, so a campaign taken up again from there creates no Job twice.

const (
	campaignSchema       = "loadgen-campaign/1"
	campaignStateFile    = "state.json"
	campaignResultFile   = "shapes-result.md"
	campaignPostDatabase = "post-database.md"
	campaignPostStorage  = "post-storage.md"
	campaignEstimateFile = "estimate.json"

	// campaignDeleteAfter is how long after its create the sweeper deletes a scratch instance the
	// campaign makes: within the tool's 36 hours, and past any run's end, since a run's Job deletes
	// its own clone and a copy serves its dump's runs for 24 hours after the snapshot.
	campaignDeleteAfter = 35 * time.Hour
	// campaignCloneLife is how long the sweeper leaves prepare's 1x clone, which the estimate counts
	// in full.
	campaignCloneLife = 12 * time.Hour
	// campaignFetchReads is how many polls a Job's files may take to reach its log after it ends.
	campaignFetchReads = 10
	// campaignDelayFault is the delay control's fault: the head's build with a 2 s delay on search.
	campaignDelayFault = "GET /api/v1/search=2s"
	// campaignRegion is the region the estimate prices a shape in: production's.
	campaignRegion = "us-west1"

	campaignExitStopped  = 3
	campaignExitNextDump = 4
	campaignExitWaits    = 5

	// campaignMinWarmup is the least a run warms up at the ten-times rate.
	campaignMinWarmup = campaignDuration(30 * time.Minute)
	// campaignAlignMax is Cloud Monitoring's aligner of a minute's highest point.
	campaignAlignMax = "ALIGN_MAX"
	// campaignSQLAdmin is Cloud SQL's Admin API, whose instance list the pod reads after a campaign.
	campaignSQLAdmin = "https://sqladmin.googleapis.com/v1"
	// campaignEnvoyImages is the repository of Dispatch's images, each tagged with its full commit.
	campaignEnvoyImages = "ghcr.io/cybermonklabs/legion/envoy"
	// campaignManifestTypes are the manifests a registry may answer for an image, as cluster.sh asks.
	campaignManifestTypes = "application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json," +
		"application/vnd.docker.distribution.manifest.v2+json,application/vnd.oci.image.manifest.v1+json"

	// campaignPrewarmRead is the size of PostgreSQL's sequential reads (bufmgr.h's 128 kB), which
	// a prewarm session's reads are.
	campaignPrewarmRead = 128 << 10
	// campaignSessionMiBps is one prewarm session's sequential read rate, 91.93 MB/s: one
	// pg_prewarm of a 13.2 GB meaning graph beside 112 concurrent walks, on a disk inferred to be
	// Hyperdisk Balanced.
	campaignSessionMiBps = 87.67
	// campaignProbeMs is one rerank probe's 8 KiB read at queue depth 1, the planning figure for
	// PD-SSD.
	campaignProbeMs = 2.0
)

// The roles of the campaign's Jobs, and the states it keeps of each.
const (
	campaignRolePrepare = "prepare"
	campaignRoleDerive  = "derive"
	campaignRoleShape   = "shape"
	// A recall Job runs the recall command on the instance of a copy's host run, paused after its
	// measured step; a delete Job deletes the instance a run that might host the check kept.
	campaignRoleRecall = "recall"
	campaignRoleDelete = "delete"

	jobCreating = "creating"
	// A queued Job waits, recorded, for a place and its store's room to free and its copy to be ready.
	jobQueued    = "queued"
	jobRunning   = "running"
	jobSucceeded = "succeeded"
	jobFailed    = "failed"
	jobAbsent    = "absent"
	// A late run is never made: its copy, or its place, came too late for its clone to be made and
	// patched within its dump's 24 hours.
	jobLate = "late"
)

// campaignDuration is a duration kept in the state as Go writes it, 1h30m0s.
type campaignDuration time.Duration

func (d campaignDuration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

func (d *campaignDuration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = campaignDuration(v)
	return err
}

// campaignConfig is the campaign's inputs, kept in the state so that -resume needs none of them
// again; the files it names are copies under the state directory's inputs.
type campaignConfig struct {
	Table           string `json:"table"`
	Project         string `json:"project"`
	ProdInstance    string `json:"prod_instance"`
	ProdAddress     string `json:"prod_address"`
	InstancePrefix  string `json:"instance_prefix"`
	ToolConfigMap   string `json:"tool_configmap"`
	ToolKey         string `json:"tool_key"`
	ScratchSQLImage string `json:"scratch_sql_image,omitempty"`
	Namespace       string `json:"namespace"`
	// StorageCap caps the storage in bytes the campaign's running runs' hub claims hold together, 0
	// for none, and StorageCapSource where the wait that caps it is posted.
	StorageCap       float64 `json:"storage_cap,omitempty"`
	StorageCapSource string  `json:"storage_cap_source,omitempty"`
	// HubGrowth is the dry run's hub-store.json (-hub-growth), and Hub what it gives: each stream's
	// growth an hour at the ten-times rate and its limit, and the hub's max_file_store, from which
	// each run's claims are sized. DryRun says this campaign is the dry run, whose runs size their
	// claims from every byte sent and which measures that growth; RecallOnly that it is the dry run's
	// recall part alone, which makes no run.
	HubGrowth  string           `json:"hub_growth,omitempty"`
	Hub        *campaignHubFile `json:"hub,omitempty"`
	DryRun     bool             `json:"dry_run,omitempty"`
	RecallOnly bool             `json:"recall_only,omitempty"`
	// DegradedCauses is the dry run's degraded-causes.json (-degraded-causes): each search route's
	// degraded answers by class and cause, from which a cause outside the shape that alone spends a
	// route's p99 budget holds every run until the database owner rules on it.
	DegradedCauses string `json:"degraded_causes,omitempty"`
	// DryRunSteps is the dry run's prepared copy's record, each step's start and end at multiple 1,
	// and TenTimesSteps a copy's record at ten times, else none, the dump's prepared copy's own
	// then: the basis posted with each question for the window's ruling.
	DryRunSteps   string `json:"dry_run_steps,omitempty"`
	TenTimesSteps string `json:"ten_times_steps,omitempty"`
	ClusterSh     string `json:"cluster_sh"`
	Image         string `json:"image"`
	DispatchImage string `json:"dispatch_image"`
	// BaseCommit is the main commit the head's build merged, whose build the base's control serves.
	BaseCommit       string           `json:"base_commit"`
	JobDeadline      campaignDuration `json:"job_deadline"`
	UpArgs           []string         `json:"up_args"`
	ReplayArgs       []string         `json:"replay_args"`
	PrepareArgs      []string         `json:"prepare_args"`
	APrimeSQL        string           `json:"aprime_sql,omitempty"`
	NeighbourProfile string           `json:"neighbour_profile,omitempty"`
	// NeighbourSchemaArgs are neighbour-schema's flags of the releases the neighbours' schemas
	// are read at.
	NeighbourSchemaArgs []string `json:"neighbour_schema_args,omitempty"`
	// NeighbourTier is the calibration's final neighbour-cpu.json, whose tier prices the alone
	// case's neighbours' own instance; FirstWaveWaits the first run that waits in wave 1 for the
	// first place to free.
	NeighbourTier  string           `json:"neighbour_tier,omitempty"`
	FirstWaveWaits string           `json:"first_wave_waits"`
	CopyTier       string           `json:"copy_tier"`
	HyperdiskTier  string           `json:"hyperdisk_copy_tier,omitempty"`
	CopyStorageGB  int64            `json:"copy_storage_gb"`
	CopyTime       campaignDuration `json:"copy_time"`
	Clone          campaignDuration `json:"clone"`
	Warmup         campaignDuration `json:"warmup"`
	Window         campaignDuration `json:"window"`
	// Schedule is loadgen mix-fetch -schedule-hours's schedule of the replayed hour (-schedule), kept
	// under its own name, which every run's measured step replays minute by minute from
	// ScheduleStart, the window's first minute (scheduleWindowStart); ScheduleFullCount is where the
	// hour's full count is posted, which the result names beside the schedule's counts. Rehearsal says
	// why this dry run is a rehearsal, which runs with no schedule and whose records are not the dry
	// run's.
	Schedule          string `json:"schedule,omitempty"`
	ScheduleStart     int    `json:"schedule_start_minute"`
	ScheduleFullCount string `json:"schedule_full_count,omitempty"`
	Rehearsal         string `json:"rehearsal,omitempty"`
	// ScopeBytes is the copy's bytes in each shape's prewarm scope, and ColdReadRate the dry run's
	// cold read rate of each, in bytes a second: a run's planned prewarm is the one over the other.
	ScopeBytes       campaignPerShape `json:"scope_bytes"`
	ColdReadRate     campaignPerShape `json:"cold_read_rate"`
	Headroom         []string         `json:"headroom"`
	HeadroomDuration campaignDuration `json:"headroom_duration"`
	PrewarmDuration  campaignDuration `json:"prewarm_duration"`
	PrewarmAt        campaignDuration `json:"prewarm_at"`
	// PrewarmSessionMiBps and PrewarmProbeMs are one prewarm session's read rate and one rerank
	// probe's read time, from which each first run's restart count of sessions is computed.
	PrewarmSessionMiBps float64 `json:"prewarm_session_mibps"`
	PrewarmProbeMs      float64 `json:"prewarm_probe_ms"`
	// StepOneSessions is the prewarm session count of a run's step 1 where its shape's dispatch_env
	// sets none, by which step 4's planned read rate scales the step-1 rate.
	StepOneSessions  int    `json:"step_one_sessions"`
	HarnessLoadgen   string `json:"harness_loadgen"`
	DegradedEvidence string `json:"degraded_evidence"`
	RulesSeedDSNFile string `json:"rules_seed_dsn_file"`
	NamedChanges     string `json:"named_changes"`
	ServerCommit     string `json:"server_commit"`
	Repo             string `json:"repo"`
	Floors           string `json:"floors"`
	// The recall check is the psql reference, RecallCommand (absent: no check runs) run beside each
	// of RecallInputs, every file kept under its own name since the script finds the others by
	// theirs, from RecallSource at RecallCommit; or INFRA-7302's Go test, RecallTestPackage's
	// RecallTestRun, whose own files RecallTestFiles are its version, built into each dump's server
	// commit for RecallGOARCH under RecallBuildLock. RecallTime is the check's given time, each
	// attempt's Job bound less campaignRecallMargin. The campaign's state keeps each version of the
	// check, the first these.
	RecallCommand     string           `json:"recall_command,omitempty"`
	RecallInputs      []string         `json:"recall_inputs,omitempty"`
	RecallSource      string           `json:"recall_source,omitempty"`
	RecallCommit      string           `json:"recall_commit,omitempty"`
	RecallTestPackage string           `json:"recall_test_package,omitempty"`
	RecallTestRun     string           `json:"recall_test_run,omitempty"`
	RecallTestFiles   []string         `json:"recall_test_files,omitempty"`
	RecallGOARCH      string           `json:"recall_goarch,omitempty"`
	RecallBuildLock   string           `json:"recall_build_lock,omitempty"`
	RecallTime        campaignDuration `json:"recall_time,omitempty"`
	// ReadyMax is how long a counted copy's recall Job waits for the copy to be ready for its check.
	ReadyMax campaignDuration `json:"ready_max,omitempty"`
	// DepthConstants maps each of the check's depths, <kind>_<l|d|one|x>, and its other inputs to the
	// server build's constant PKG.NAME that sets it, read at each dump's server commit; the dry run
	// gives each name the head does not map its stand-in value (StandIns), check doc v2's.
	DepthConstants map[string]string `json:"depth_constants,omitempty"`
	StandIns       map[string]int64  `json:"stand_ins,omitempty"`
	// RecallTestSwitch is where INFRA-7302 posted that its Go test replaces the command, and
	// RecallDryRun the dry run's record (dry-run-check.json) of the check version it ran with every
	// input this campaign passes.
	RecallTestSwitch string `json:"recall_test_switch,omitempty"`
	RecallDryRun     string `json:"recall_dry_run,omitempty"`
	// NeighbourPrefix is the prefix of the neighbour databases, which the guard and the check admit
	// beside dispatch on a copy marked with an instance of InstancePrefix. MarkSQL and GuardSQL are
	// INFRA-7302's step 0a and block G1, every restore's mark and guard, from MarkSource and
	// GuardSource.
	NeighbourPrefix string `json:"neighbour_prefix"`
	MarkSQL         string `json:"mark_sql"`
	MarkSource      string `json:"mark_source"`
	GuardSQL        string `json:"guard_sql"`
	GuardSource     string `json:"guard_source"`
}

// campaignState is state.json, written before each step it records is taken.
type campaignState struct {
	Schema    string            `json:"schema"`
	ID        string            `json:"id"`
	StartedAt time.Time         `json:"started_at"`
	Config    campaignConfig    `json:"config"`
	Checks    *campaignChecks   `json:"checks"`
	Estimate  *campaignEstimate `json:"estimate"`
	Catalog   *campaignCatalog  `json:"catalog"`
	// NeighbourSchema is neighbour-schema's file, which every prepare that makes the neighbour
	// databases takes; InstancesAfter the list of scratch instances once the campaign ended.
	NeighbourSchema string `json:"neighbour_schema,omitempty"`
	InstancesAfter  string `json:"instances_after,omitempty"`
	AloneExtra      string `json:"alone_extra,omitempty"`
	// HeldRulings are the database owner's rulings on held shapes, SHAPE=RULING:REFERENCE, and
	// WindowRulings the window's rulings on the holds it sent there; WindowQuestions are the
	// questions posted for the window's ruling, each with its basis.
	HeldRulings     []string                 `json:"held_rulings,omitempty"`
	WindowRulings   []string                 `json:"window_rulings,omitempty"`
	WindowQuestions []campaignWindowQuestion `json:"window_questions,omitempty"`
	// DegradedRuling is the database owner's ruling on the dry run's degraded causes outside the
	// shape that alone spend a search route's p99 budget, without which no run starts.
	DegradedRuling string `json:"degraded_ruling,omitempty"`
	// StopResolutions are the posted resolutions of stopped shapes, SHAPE=REFERENCE, and CaseNone the
	// cases the database owner's spec says name none, CASE=REFERENCE.
	StopResolutions []string `json:"stop_resolutions,omitempty"`
	CaseNone        []string `json:"case_none,omitempty"`
	// CopyRulings are the architect's rulings on copies that died on two dumps in a row,
	// KEY@SNAPSHOT=REFERENCE, the second dump's snapshot.
	CopyRulings []string `json:"copy_rulings,omitempty"`
	// RecallFixes are the check owner's fixes of invalid checks, COPY@SNAPSHOT=REFERENCE, each run
	// once on the copy's host instance while it lives; RecallVersions each version of the check, the
	// start's first, then each a fix or a new head brought.
	RecallFixes    []string                 `json:"recall_fixes,omitempty"`
	RecallVersions []*campaignRecallVersion `json:"recall_versions,omitempty"`
	Dumps          []*campaignDump          `json:"dumps"`
	Jobs           []*campaignJob           `json:"jobs"`
	Waves          []*campaignWaveState     `json:"waves"`
	Reports        []string                 `json:"reports"`
	SecondRun      []string                 `json:"second_run"`
	// Taken is the shape the database's architect took where not the named one.
	Taken        string             `json:"taken,omitempty"`
	FailureStops map[string]string  `json:"failure_stops"`
	Stops        []campaignStop     `json:"stops"`
	Outcome      *campaignOutcome   `json:"outcome"`
	Decisions    []campaignDecision `json:"decisions"`
}

// campaignChecks are the checks made before the first create.
type campaignChecks struct {
	At                     time.Time `json:"at"`
	QueryDelays            string    `json:"query_delays"`
	DegradedSearchLines    int       `json:"degraded_search_lines"`
	SearchLines            int       `json:"search_lines"`
	ProdInstanceNotScratch string    `json:"prod_instance_not_scratch"`
	// BaseMergeBase is git merge-base of the head's commit and origin/main, which -base-commit must
	// be, and BaseImage the image of that commit by digest, which the base's control serves.
	BaseMergeBase string `json:"base_merge_base"`
	BaseImage     string `json:"base_image"`
	// Room is the namespace's quota as the checks read it; each start reads it again.
	Room campaignRoom `json:"room"`
	// Legs are the server commit's store migrations that add each leg column to related_checks.
	Legs map[string]string `json:"legs"`
	// DegradedOutside are the dry run's degraded causes outside the shape that alone spend a
	// search route's p99 budget.
	DegradedOutside []string `json:"degraded_outside,omitempty"`
}

// campaignLegColumns are related_checks' columns of the cross-project leg: its time, whether it was
// dropped, and why.
var campaignLegColumns = []string{"cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"}

// campaignRoom is the namespace's quota as one read gives it: the storage and the claims its
// ResourceQuotas leave free (requests.storage and persistentvolumeclaims, hard less used, the
// least of each; null where none sets it), the quotas that set them, and the PVCs each Job asked
// about holds already, by its run label.
type campaignRoom struct {
	Storage *float64                  `json:"storage_free_bytes"`
	Claims  *float64                  `json:"claims_free"`
	From    string                    `json:"from,omitempty"`
	Bound   map[string]campaignClaims `json:"bound,omitempty"`
}

// campaignClaims are PVCs: their storage requests' bytes and their count.
type campaignClaims struct {
	Bytes float64 `json:"bytes"`
	Count int     `json:"count"`
}

// campaignHubFile is the part of the dry run's hub-store.json each run's hub claims are sized from:
// each stream's growth an hour at the ten-times rate, as one replica holds it, its byte limit (-1
// for none) and discard policy, and the hub's max_file_store.
type campaignHubFile struct {
	Streams      []campaignHubStream `json:"streams"`
	MaxFileStore *float64            `json:"max_file_store"`
}

type campaignHubStream struct {
	Stream             string   `json:"stream"`
	GrowthBytesPerHour *float64 `json:"growth_bytes_per_hour"`
	MaxBytes           float64  `json:"max_bytes"`
	Discard            string   `json:"discard"`
}

// campaignCatalog is the list of Cloud SQL's SKUs every price of the campaign reads, fetched once.
type campaignCatalog struct {
	File      string    `json:"file"`
	FetchedAt time.Time `json:"fetched_at"`
}

// campaignEstimate is the campaign's instance-hours and their list price, posted before the first
// create, and each shape's and ladder run's monthly list price, by which a wave puts the cheaper first.
type campaignEstimate struct {
	InstanceHours float64            `json:"instance_hours"`
	USD           float64            `json:"usd"`
	File          string             `json:"file"`
	Monthly       map[string]float64 `json:"monthly_usd"`
}

// campaignDump is one dump the campaign runs on: its copies, the plan that decided whether its
// first wave keeps the headroom steps, and why its runs ended (Done), after which the next dump
// owes what is left. The dry run's dump may be a seed in place of a masked dump: SeedManifest, the
// replay manifest kept under the state's inputs, names it by SeedSHA256, its parts file artifacts of
// SeedIssue, which the campaign fetches into its state's seed directory (campaignSeedDir) and each
// copy's carrier brings into its restore's pod; Snapshot is the end of its replay window, which
// bounds none of its copies.
type campaignDump struct {
	Index        int             `json:"index"`
	Bucket       string          `json:"bucket"`
	Prefix       string          `json:"prefix"`
	SeedManifest string          `json:"seed_manifest,omitempty"`
	SeedIssue    string          `json:"seed_issue,omitempty"`
	SeedSHA256   string          `json:"seed_dump_sha256,omitempty"`
	Snapshot     time.Time       `json:"snapshot"`
	RulesChecked *time.Time      `json:"rules_checked"`
	Copies       []*campaignCopy `json:"copies"`
	Plan         string          `json:"plan,omitempty"`
	Headroom     *bool           `json:"headroom"`
	Done         string          `json:"done,omitempty"`
	// ServerCommit is the head's commit the dump's runs serve. Bounds are the exact-read bounds,
	// one KIND>N or KIND>=N for each kind as meaning-bounds gives them at it, BoundsRecord its
	// record of them, and Depths each of the check's depths there, by its name. RecallMissed is
	// whether a copy's recall check missed on the dump, so the next dump runs at a new server commit.
	ServerCommit string           `json:"server_commit"`
	Bounds       []string         `json:"bounds,omitempty"`
	BoundsRecord json.RawMessage  `json:"bounds_record,omitempty"`
	Depths       map[string]int64 `json:"depths,omitempty"`
	RecallMissed bool             `json:"recall_missed,omitempty"`
}

// campaignCopy is one copy of a dump the shapes clone: the prepared copy, the A′ copy, a restore
// straight onto a disk a route names, or a derive's move of the prepared copy.
type campaignCopy struct {
	Key      string   `json:"key"`
	Role     string   `json:"role"`
	Tier     string   `json:"tier"`
	DiskType string   `json:"disk_type"`
	Shapes   []string `json:"shapes"`
	Job      string   `json:"job"`
	Instance string   `json:"instance,omitempty"`
	// Ready is when the copy was ready, its runs cloning from then: a prepared copy's, the A′ copy's
	// and a restore's is its copy.json's ready_at, the end of its build, from which its runs' 24
	// hours run; a move's is when it finished. FrozenAt is when the copy server read its clock after
	// the freeze, the time the check holds the copy's rows and queries to; a derive's is its prepared
	// copy's, as every clone's. Multiple is the copy's multiple, copy.json's.
	Ready    *time.Time `json:"ready,omitempty"`
	FrozenAt *time.Time `json:"frozen_at,omitempty"`
	Multiple int        `json:"multiple,omitempty"`
	// Dead says why the sweeper deleted the copy's instance before it was ready, or before a run of
	// it could clone it: its runs on the dump go to the next dump.
	Dead string `json:"dead,omitempty"`
	// StepMemory is the instance's highest memory use in each step its record times.
	StepMemory []campaignStepMemory `json:"step_memory,omitempty"`
	// Recall is the copy's recall check on the dump.
	Recall *campaignCopyRecall `json:"recall,omitempty"`
}

// campaignCopyRecall is a copy's recall check on a dump: the server commit and depths it runs on,
// each attempt at it, the record shapes-report reads (-recall), whether it passed, and Held, the
// outcome that holds the copy's runs for the architect; NotRun says why it does not run, and
// HostLost why no run of the copy on the dump is left to host it, so its runs there go to the next
// dump.
type campaignCopyRecall struct {
	ServerCommit string                   `json:"server_commit"`
	Depths       map[string]int64         `json:"depths,omitempty"`
	Attempts     []*campaignRecallAttempt `json:"attempts,omitempty"`
	File         string                   `json:"file,omitempty"`
	Passed       *bool                    `json:"passed,omitempty"`
	Held         string                   `json:"held,omitempty"`
	NotRun       string                   `json:"not_run,omitempty"`
	HostLost     string                   `json:"host_lost,omitempty"`
	// FixWaits is a fix of an invalid check that no kept instance of its host held a full bound for,
	// which the next run of the copy at the head's build to end its step 2 runs. Awaiting is the
	// record a fix waiting for its version's dry run set aside, the copy's again once the dry run
	// passes. WaitHost is the run whose kept instance the check runs on once its version's dry run
	// passed, while the instance's life holds a full bound.
	FixWaits string `json:"fix_waits,omitempty"`
	Awaiting string `json:"awaiting,omitempty"`
	WaitHost string `json:"wait_host,omitempty"`
	// WaitedNoHold is whether the check waited on the dump for an input that counts toward no hold:
	// the campaign's corrected input after an input refusal, or a fix's version's dry run.
	WaitedNoHold bool `json:"waited_no_hold,omitempty"`
}

// campaignRecallAttempt is one recall Job on the instance of a copy's host run, which pauses after
// its measured step for it, with its Job's bound; why the attempt ended with no result, and the
// record of a check with no exit status, which is the copy's where no host is left. Fix is the
// check owner's fix an attempt after an invalid check runs for, and Version the hash of the check
// version it ran.
type campaignRecallAttempt struct {
	Host     string           `json:"host"`
	Instance string           `json:"instance"`
	Job      string           `json:"job"`
	Deadline campaignDuration `json:"deadline"`
	Fix      string           `json:"fix,omitempty"`
	Version  string           `json:"version"`
	Failure  string           `json:"failure,omitempty"`
	Record   string           `json:"record,omitempty"`
}

// campaignRecallVersion is one version of the recall check: the sha256 of each of its files by its
// name (Files) and the hash of them all (Hash, each attempt's record's check_version), from the
// commit they came from. The psql reference's are kept under inputs/recall/<Hash>/, its script
// (Command) finding the others (Inputs) beside it; the Go test's are its own files, which each
// build takes from Commit into a worktree of the runs' server commit. The start's is the first;
// a fix that is a later version (Fix, its -recall-fix) or a new head whose commit carries one adds
// another, and the last runs every attempt from then on. Time is its posted time, each attempt's Job
// bound less campaignRecallMargin; Values the inputs it is given as NAME=VALUE and Constants those
// read from each dump's server build, NAME=PKG.NAME. Unproven names each input it takes that no dry
// run passed: while it does, no attempt runs, until the recall part's dry run of it (DryRun) passes;
// Failed is why that dry run did not, after which it never runs.
type campaignRecallVersion struct {
	Hash      string            `json:"hash"`
	Files     map[string]string `json:"files"`
	Commit    string            `json:"commit"`
	Fix       string            `json:"fix,omitempty"`
	Command   string            `json:"command,omitempty"`
	Inputs    []string          `json:"inputs,omitempty"`
	Time      campaignDuration  `json:"time"`
	Values    map[string]string `json:"values,omitempty"`
	Constants map[string]string `json:"constants,omitempty"`
	Unproven  []string          `json:"unproven,omitempty"`
	DryRun    string            `json:"dry_run,omitempty"`
	Failed    string            `json:"failed,omitempty"`
}

// campaignStepMemory is a copy's step and its instance's highest memory use in it, from Cloud
// Monitoring; MaxBytes is null where the step's window holds no point.
type campaignStepMemory struct {
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	MaxBytes  *float64  `json:"max_bytes"`
}

// campaignJob is one Job the campaign made or is about to make: it is recorded, as creating,
// before its create, so a campaign taken up again finds it and never makes it twice.
type campaignJob struct {
	Name      string       `json:"name"`
	Role      string       `json:"role"`
	Dump      int          `json:"dump"`
	Copy      string       `json:"copy,omitempty"`
	Wave      int          `json:"wave,omitempty"`
	Shape     string       `json:"shape,omitempty"`
	Case      shapeCase    `json:"case,omitempty"`
	Kind      shapeRunKind `json:"kind,omitempty"`
	Fleet     string       `json:"fleet,omitempty"`
	Args      []string     `json:"args"`
	Dir       string       `json:"dir"`
	State     string       `json:"state"`
	Failure   string       `json:"failure,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
	EndedAt   *time.Time   `json:"ended_at"`
	Reads     int          `json:"reads"`
	Fetched   bool         `json:"fetched"`
	// Measured is whether a shape run's measured step's files came, while its later steps ran or
	// before its Job ended.
	Measured bool `json:"measured,omitempty"`
	Judged   bool `json:"judged"`
	// Host is the host run a recall Job runs on; PlannedPrewarmS how long a shape run was planned
	// to wait for its meaning graphs.
	Host            string  `json:"host,omitempty"`
	PlannedPrewarmS float64 `json:"planned_prewarm_s,omitempty"`
	// Planned is what a queued run's args are made from; Late why it was never made; Store its
	// hub's claims and Step4 its step 4's plan, both kept in its run.json; Yielded the step it told
	// to end early; Resumed whether the campaign ended its pause after its measured step; Decided
	// whether a decision took its verdict, or its end with none.
	Planned *campaignPlannedRun `json:"planned,omitempty"`
	Late    string              `json:"late,omitempty"`
	// PlaceAt is when a queued run was first offered a place with room for its store, from which
	// its lateness for want of a place is read.
	PlaceAt *time.Time        `json:"place_at,omitempty"`
	Store   *campaignRunStore `json:"store,omitempty"`
	Step4   *campaignStep4    `json:"step_4,omitempty"`
	Yielded string            `json:"yielded,omitempty"`
	Resumed bool              `json:"resumed,omitempty"`
	Decided bool              `json:"decided,omitempty"`
	// PrewarmSessions are the session counts the run's prewarm steps carry and what each was
	// computed from.
	PrewarmSessions []campaignPrewarmSessions `json:"prewarm_sessions,omitempty"`
	// PausedAt is when the campaign first saw the run paused after its measured step, from which its
	// --pause-max counts.
	PausedAt *time.Time `json:"paused_at,omitempty"`
}

// campaignPrewarmSessions is a restart's count of prewarm sessions (DISPATCH_MEANING_PREWARM_
// SESSIONS), the restart item as cluster.sh takes it, and its inputs: the restart's scope (its own
// DISPATCH_MEANING_PREWARM_SCOPE, else the shape's), the disk's read IOPS and MiB/s (the table's
// read limits, the smaller of the disk's own and the instance's cap), one session's read rate and
// one rerank probe's read time.
type campaignPrewarmSessions struct {
	Restart      string  `json:"restart"`
	Scope        string  `json:"scope"`
	ReadIOPS     float64 `json:"read_iops"`
	ReadMiBps    float64 `json:"read_mibps"`
	SessionMiBps float64 `json:"session_mibps"`
	ProbeMs      float64 `json:"probe_ms"`
	Sessions     int     `json:"sessions"`
}

// prewarmSessions is the count of prewarm sessions a quarter of a disk's read IOPS and MiB/s
// holds: each session reads at sessionMiBps in PostgreSQL's sequential reads, and on the rerank
// scope also probes, one read at a time, each probeMs long. Each term is rounded down; the count is
// at least 1.
func prewarmSessions(scope string, readIOPS, readMiBps, sessionMiBps, probeMs float64) int {
	iops, mibps := readIOPS/4, readMiBps/4
	n := min(math.Floor(iops/(sessionMiBps*(1<<20)/campaignPrewarmRead)), math.Floor(mibps/sessionMiBps))
	if scope == tableScopeRerank {
		n = min(n, math.Floor(iops*probeMs/1000))
	}
	return max(1, int(n))
}

// campaignWaveState is one wave of a dump, the runs one decision made: its plan, and each run
// planned with whether its clone fits within the dump's 24 hours.
type campaignWaveState struct {
	Dump   int                  `json:"dump"`
	Wave   int                  `json:"wave"`
	Plan   string               `json:"plan"`
	Places int                  `json:"places"`
	Runs   []campaignPlannedRun `json:"runs"`
}

// campaignPlannedRun is one run of a wave: a shape, or a control beside a shape's second run.
type campaignPlannedRun struct {
	Shape    string       `json:"shape"`
	Kind     shapeRunKind `json:"kind"`
	Fleet    string       `json:"fleet"`
	Fits     bool         `json:"fits"`
	Headroom bool         `json:"headroom"`
	Job      string       `json:"job,omitempty"`
	// Owed is a run the last report's next_dump owes, which takes the wave's first places.
	Owed bool `json:"owed,omitempty"`
	// PlanIndex is the run's index among campaign-plan's runs of its wave, and Steps the only steps an
	// owed run for lost readings runs: 1, 2 and the lost prewarm steps' ids.
	PlanIndex int      `json:"plan_index"`
	Steps     []string `json:"steps,omitempty"`
}

// campaignStop is a stop the campaign printed for the architect.
type campaignStop struct {
	At     time.Time `json:"at"`
	Shape  string    `json:"shape,omitempty"`
	Copy   string    `json:"copy,omitempty"`
	Reason string    `json:"reason"`
}

// campaignOutcome is how the campaign ended: the named shape, or a stop with its reason.
type campaignOutcome struct {
	At      time.Time `json:"at"`
	Named   string    `json:"named,omitempty"`
	Stopped string    `json:"stopped,omitempty"`
}

// campaignDecision is what the campaign made of a report: the runs of the next wave, the end of a
// dump, or the campaign's outcome.
type campaignDecision struct {
	At     time.Time            `json:"at"`
	Dump   int                  `json:"dump"`
	Report string               `json:"report,omitempty"`
	Runs   []campaignPlannedRun `json:"runs,omitempty"`
	Done   string               `json:"done,omitempty"`
	Ends   *campaignOutcome     `json:"ends,omitempty"`
}

// campaignJobStatus is a Job's state as Kubernetes holds it.
type campaignJobStatus struct {
	State  string
	Reason string
}

// campaignCluster is the campaign's reach into the namespace: a Job made from the manifest
// cluster.sh renders for its args, the Job's status, its files from its log, a run's step files,
// and the namespace's storage quota.
type campaignCluster interface {
	Create(ctx context.Context, name string, args []string) error
	Status(ctx context.Context, name string) (campaignJobStatus, error)
	Fetch(ctx context.Context, name string, from, to time.Time, dir string) error
	// Yield touches the yield file of the prewarm step a run's runner is in, and gives that step,
	// "" where the runner is in none; FixRoom touches its fix-room file, so the step ends with the
	// cause a named fix's room.
	Yield(ctx context.Context, name string) (string, error)
	FixRoom(ctx context.Context, name string) (string, error)
	// Paused is whether a run's runner waits after its measured step (/work/steps/paused), and
	// Resume ends that wait (/work/steps/resume).
	Paused(ctx context.Context, name string) (bool, error)
	Resume(ctx context.Context, name string) error
	// Room reads the namespace's ResourceQuotas and the PVCs the named runs hold.
	Room(ctx context.Context, runs []string) (campaignRoom, error)
}

// campaignTools are the commands the campaign runs in the issue pod: a loadgen command, the harness
// binary's help, git merge-base of a commit and origin/main, the registry's digest of an image's
// tag, the copy's check for tables with no rule, cluster.sh catalog's list of Cloud SQL's SKUs
// written to out, the harness binary's meaning-bounds output at the head's commit, the scratch
// instances listed, an instance's highest memory use, the store's up migrations at a commit that
// name related_checks, each by its path, the recall check's Go test package pkg built at the
// server commit of repo with its own files from the commit from, static, for goarch, into out,
// under the lock file lock, and those files' sha256 at a commit, each by its path.
type campaignTools interface {
	Loadgen(ctx context.Context, args []string) (int, error)
	HarnessHelp(ctx context.Context, binary string) (string, error)
	MergeBase(ctx context.Context, repo, commit string) (string, error)
	ImageDigest(ctx context.Context, image, tag string) (string, error)
	UnruledTables(ctx context.Context, dsnFile string) ([]string, error)
	Catalog(ctx context.Context, clusterSh, namespace, image, out string) error
	MeaningBounds(ctx context.Context, binary, repo, commit string, constants []string) (string, error)
	ListInstances(ctx context.Context, project, prefix string) ([]json.RawMessage, error)
	MemoryMax(ctx context.Context, project, instance string, from, to time.Time) (float64, bool, error)
	StoreMigrations(ctx context.Context, repo, commit string) (map[string]string, error)
	BuildRecallTest(ctx context.Context, repo, server, from string, files []string, pkg, goarch, lock, out string) error
	RecallTestFiles(ctx context.Context, repo, commit string, paths []string) (map[string]string, error)
	SeedFetch(ctx context.Context, clusterSh, namespace, manifest, issue, dir string) error
	SeedCarry(ctx context.Context, clusterSh, namespace, job, manifest, dir, log string) error
}

// campaign is one campaign taken up from its state directory. carriers are the seed's carriers
// this process started, each closed once its carrier ended and recorded its end; seedFetched is
// whether this process fetched and checked the seed's parts, which it does once, since each check
// reads every part again.
type campaign struct {
	dir         string
	st          *campaignState
	table       shapeTable
	kube        campaignCluster
	tools       campaignTools
	now         func() time.Time
	sleep       func(ctx context.Context, d time.Duration) error
	poll        time.Duration
	out         io.Writer
	carriers    map[string]chan struct{}
	seedFetched bool
}

func (c *campaign) path(parts ...string) string {
	return filepath.Join(append([]string{c.dir}, parts...)...)
}

func (c *campaign) say(format string, args ...any) {
	_, _ = fmt.Fprintf(c.out, "campaign: "+format+"\n", args...)
}

// save writes the state whole, through a file renamed over the last, so a crash leaves the state
// before or after the write.
func (c *campaign) save() error {
	b, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path(campaignStateFile + ".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.path(campaignStateFile))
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

// errCampaignNextDump is the end of a run of the command whose dump owes the rest to the next, and
// errCampaignWaits one whose runs wait for an input -resume brings: a fix or a decision.
var (
	errCampaignNextDump = errors.New("the next dump owes the campaign's remaining runs")
	errCampaignWaits    = errors.New("the campaign's runs wait for an input on -resume")
)

// run takes the campaign up from its state until it names a shape, stops, or waits for the next
// dump.
func (c *campaign) run(ctx context.Context) error {
	if c.st.Outcome == nil && c.st.Checks == nil {
		if err := c.check(ctx); err != nil {
			return err
		}
	}
	// A cause outside the shape that alone spends a search route's p99 budget would fail every shape
	// alike, so nothing is made before the database owner rules on it.
	if checks := c.st.Checks; c.st.Outcome == nil && checks != nil && len(checks.DegradedOutside) > 0 && c.st.DegradedRuling == "" {
		if err := c.writeResults(); err != nil {
			return err
		}
		return fmt.Errorf("%w: in the dry run, %s: the database owner's ruling on it, -degraded-ruling REFERENCE, before any run starts",
			errCampaignWaits, strings.Join(checks.DegradedOutside, "; "))
	}
	// The dry run's recall part alone makes one copy and runs no run, so it prices nothing.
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
		if d.Done != "" {
			if err := c.finishJobs(ctx); err != nil {
				return err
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
	if err := c.postStores(ctx); err != nil {
		return err
	}
	if c.st.InstancesAfter == "" {
		if err := c.instancesAfter(ctx); err != nil {
			return err
		}
	}
	if err := c.writeResults(); err != nil {
		return err
	}
	if c.st.Outcome.Named != "" {
		c.say("the named shape is %s; %s, %s and %s are in %s", c.st.Outcome.Named, campaignResultFile, campaignPostDatabase, campaignPostStorage, c.dir)
		return nil
	}
	c.say("STOPPED, tell the architect: %s", c.st.Outcome.Stopped)
	return exitStatusError{status: campaignExitStopped, err: fmt.Errorf("the campaign stopped: %s", c.st.Outcome.Stopped)}
}

func stampUTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// recallOnly is the dry run's recall part alone, for a check version that takes an input no dry run
// passed: the dump's prepared copy, made, marked and frozen, hosts its own check, run as every
// attempt is with every input; no run is made. Its dry-run-check.json, which -resume
// -recall-version-dry-run takes, records the check whether or not it passed.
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
	c.say("the recall part's dry run of the check version %s ended; %s is its record for -resume -recall-version-dry-run", c.version().Hash, c.path(campaignDryRunCheckFile))
	return nil
}

// end sets the campaign's outcome and keeps it.
func (c *campaign) end(o campaignOutcome) error {
	o.At = c.now()
	c.st.Outcome = &o
	return c.save()
}

// check makes the checks before the first create: the harness binary's stub embedder draws query
// waits from production's (-query-delays), the base commit is the head's merge base with main and
// has an image, the head's build marks a degraded search answer on its request line, the head's
// store migrations add the related checks' leg columns, production's instance is out of the scratch
// prefix's reach, and the namespace's room for the runs' hubs holds each first run's least store.
// It keeps the dry run's degraded causes outside the shape that alone spend a search route's p99
// budget, for which no run starts until the database owner rules.
func (c *campaign) check(ctx context.Context) error {
	cfg := c.st.Config
	checks := campaignChecks{At: c.now()}
	if strings.HasPrefix(cfg.ProdInstance, cfg.InstancePrefix) {
		return fmt.Errorf("production's instance %s starts with the scratch prefix %s, so the scratch tool could act on it: give the deployment's scratch prefix", cfg.ProdInstance, cfg.InstancePrefix)
	}
	checks.ProdInstanceNotScratch = fmt.Sprintf("%s does not start with %s", cfg.ProdInstance, cfg.InstancePrefix)
	// The recall part alone serves no build and makes no run: only its check's time must fit.
	if cfg.RecallOnly {
		if err := c.refuseUnfitTime("-recall-time", c.version().Time); err != nil {
			return err
		}
		c.st.Checks = &checks
		return c.save()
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
	if checks.BaseImage, err = c.tools.ImageDigest(ctx, campaignEnvoyImages, cfg.BaseCommit); err != nil {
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
	if cfg.RecallCommand != "" || cfg.RecallTestPackage != "" {
		if err := c.refuseUnfitTime("-recall-time", c.version().Time); err != nil {
			return fmt.Errorf("%w; post it for the architect before the first restore", err)
		}
	}
	if checks.Room, err = c.kube.Room(ctx, nil); err != nil {
		return fmt.Errorf("the namespace %s's storage quota: %w", cfg.Namespace, err)
	}
	if !cfg.DryRun {
		if checks.Room.Storage == nil && cfg.StorageCap == 0 {
			return fmt.Errorf("no ResourceQuota of the namespace %s sets requests.storage, the room every run's hub claims are held to: give -campaign-storage-cap", cfg.Namespace)
		}
		var firsts []campaignPlannedRun
		for _, s := range c.table.Shapes {
			firsts = append(firsts, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Fleet: c.table.Fleet.Name, Headroom: true})
		}
		if err := c.refuseLeastStores(firsts, checks.Room); err != nil {
			return err
		}
		degraded, _, err := readStepFile[campaignDegraded](cfg.DegradedCauses, "degraded causes", "the dry run's degraded-causes.json", false)
		if err != nil {
			return err
		}
		checks.DegradedOutside = degraded.outside()
	}
	if err := writeIndentedJSON(c.path("checks.json"), checks); err != nil {
		return err
	}
	c.st.Checks = &checks
	c.say("checks: %s; %s; the base %s is the head's merge base with origin/main, served as %s; %d of the head build's %d search answers in %s carry %s=",
		checks.ProdInstanceNotScratch, checks.QueryDelays, checks.BaseMergeBase, checks.BaseImage, checks.DegradedSearchLines, checks.SearchLines,
		cfg.DegradedEvidence, searchDegradedField)
	if len(checks.DegradedOutside) > 0 {
		c.say("FOR THE DATABASE OWNER: in the dry run, %s; no run starts until the database owner rules on it (-resume -degraded-ruling REFERENCE)",
			strings.Join(checks.DegradedOutside, "; "))
	}
	return c.save()
}

// catalog writes Cloud SQL's SKU list once, through cluster.sh catalog, into the state directory's
// inputs, where every price of the campaign reads it, and keeps when it was fetched.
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

// countDegradedSearchLines counts the request lines of the search family in path, and those that
// carry a degraded answer's mark.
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

// estimate prices each shape and each copy, plans the dump's first runs with campaign-plan, and
// posts the campaign's instance-hours and their list price before the first create.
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
	// A ladder run's price puts it among the cheaper first in a wave's order, as a shape's does.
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
		Copy  string  `json:"copy"`
		Tier  string  `json:"tier"`
		Hours float64 `json:"hours"`
		USD   float64 `json:"usd"`
	}
	var copies []copyCost
	for _, cp := range c.copiesOf(nil) {
		usd, err := c.priceSetting(ctx, "estimate-copy-"+cp.Key, cp.Tier, tableEditionEnterprise, cp.DiskType, cfg.CopyStorageGB, c.copyIOPS(cp), c.copyThroughput(cp), false)
		if err != nil {
			return err
		}
		hours := campaignDeleteAfter.Hours()
		if cp.Role == campaignRolePrepare {
			hours += campaignCloneLife.Hours()
		}
		copies = append(copies, copyCost{Copy: cp.Key, Tier: cp.Tier, Hours: hours, USD: hours * usd / campaignMonthHours})
	}
	if cfg.NeighbourTier != "" {
		out := c.path("prices", "alone-extra.json")
		code, err := c.tools.Loadgen(ctx, []string{"shape-price", "-catalog", c.st.Catalog.File, "-neighbour-tier", cfg.NeighbourTier,
			"-neighbour-profile", cfg.NeighbourProfile, "-out", out})
		if err := commandFailed("shape-price -neighbour-tier", code, err); err != nil {
			return err
		}
		c.st.AloneExtra = out
	}
	var runs []campaignPlannedRun
	for _, s := range c.table.Shapes {
		runs = append(runs, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Fleet: c.table.Fleet.Name})
	}
	snapshot := c.st.Dumps[0].Snapshot
	ready := maxTime(c.now(), snapshot).Add(time.Duration(cfg.CopyTime))
	// Each copy's recall check keeps its host's instance, so its time is priced.
	recallCopy := func(shape string) string {
		if s, ok := c.table.shape(shape); ok && cfg.RecallCommand != "" {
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
		Basis: fmt.Sprintf("the first runs of the table's shapes as campaign-plan times them, each at its shape's zonal list price from shape-price; each copy until the sweeper deletes it, %s after its create, and prepare's 1x clone for its %s", campaignDeleteAfter, campaignCloneLife)}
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

// priceSetting is the zonal monthly list price of an instance of these settings, as shape-price
// gives it for a describe-form instance in production's region.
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

// campaignPriceFile is the part of shape-price's output the campaign reads.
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

// commandFailed is the error of a loadgen command that could not run or did not exit 0.
func commandFailed(what string, code int, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", what, err)
	case code != 0:
		return fmt.Errorf("%s exited %d", what, code)
	}
	return nil
}

// copiesOf is each copy the dump's shapes clone: the prepared copy, the A′ copy, a restore straight
// onto a disk for each shape the routes name, and one derive's move for each derive the other
// derived shapes share; the dry run's recall part alone makes the prepared copy only, which no
// shape clones. A nil report routes no shape.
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

// tierFor is the tier a copy on disk is built on: the largest of the series that takes the disk.
func (c *campaign) tierFor(disk string) string {
	if disk == tableDiskHyperdisk {
		return c.st.Config.HyperdiskTier
	}
	return c.st.Config.CopyTier
}

// copyIOPS and copyThroughput are a copy's Hyperdisk provisioning: its shapes', which the table
// holds to one for the shapes of one copy.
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

// copies makes the dump's copies, the check for tables with no rule first: the restores at once,
// then each derive's move of the prepared copy once it is ready. A copy that failed ends the
// campaign.
func (c *campaign) copies(ctx context.Context, d *campaignDump) error {
	if d.RulesChecked == nil {
		unruled, err := c.tools.UnruledTables(ctx, c.st.Config.RulesSeedDSNFile)
		if err != nil {
			return fmt.Errorf("the check for tables with no copy rule on the seed the run's build migrated: %w", err)
		}
		if len(unruled) > 0 {
			return fmt.Errorf("no copy rule names %s on the seed the run's build migrated, so the copy of dump %d would refuse them: each needs its rule before the first restore",
				strings.Join(unruled, ", "), d.Index)
		}
		at := c.now()
		d.RulesChecked = &at
		c.say("dump %d: every table of the seed the run's build migrated has a copy rule", d.Index)
		if err := c.save(); err != nil {
			return err
		}
	}
	if d.Bounds == nil {
		var err error
		if d.Bounds, d.BoundsRecord, d.Depths, err = c.meaningAt(ctx, d.ServerCommit); err != nil {
			return err
		}
		c.say("dump %d: the exact-read bounds at %s are %s; its depths %v", d.Index, d.ServerCommit, strings.Join(d.Bounds, " "), d.Depths)
		if err := c.save(); err != nil {
			return err
		}
	}
	// The check's test is built before the first restore, so a build that fails stops the dump
	// before any copy is made.
	if c.st.Config.RecallTestPackage != "" {
		if _, err := c.recallBinary(ctx, d.ServerCommit, c.version()); err != nil {
			return err
		}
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
		}
		if err := c.save(); err != nil {
			return err
		}
	}
	// A copy's build starts at its restore, at most 24 hours after the dump's snapshot: a copy whose
	// restore would start later is void and makes nothing. A seed's data is made, not copied from
	// production, so its snapshot bounds no copy.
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
		if c.job(cp.Job) == nil && d.SeedManifest == "" && c.now().After(by) {
			if err := c.copyDied(d, cp, fmt.Sprintf("void: its restore would start at %s, past %s, 24 hours after the dump's snapshot", stampUTC(c.now()), stampUTC(by))); err != nil {
				return err
			}
			continue
		}
		j, err := c.copyJob(ctx, d, cp)
		if err != nil {
			return err
		}
		restores = append(restores, j)
		if cp.Key == tableCopyPrepared {
			prepared = j
		}
	}
	// The prepared copy's runs clone at its ready time and the move to Hyperdisk starts at its
	// freeze; every restore is followed meanwhile, so one ready by then serves the first wave too,
	// and the rest end beside the waves. A prepared copy that is gone holds nothing.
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
		if cp.Role == campaignRoleDerive && j == nil && cp.Dead == "" {
			var err error
			if j, err = c.copyJob(ctx, d, cp); err != nil {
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

// copyJob records copy cp's Job, before its create, and makes it.
func (c *campaign) copyJob(ctx context.Context, d *campaignDump, cp *campaignCopy) (*campaignJob, error) {
	j := c.job(cp.Job)
	if j == nil {
		args, err := c.copyArgs(d, cp)
		if err != nil {
			return nil, err
		}
		j = &campaignJob{Name: cp.Job, Role: cp.Role, Dump: d.Index, Copy: cp.Key, Args: args,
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

// campaignSeedDir is the state's directory the seed's parts are fetched into.
const campaignSeedDir = "seed-parts"

// campaignCarrier is a seed carrier's end, which it records in its copy's carriers directory.
type campaignCarrier struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// carrierFile is where the seed's carrier for the prepare Job job of dump d records its end, and
// beside it, with .log for .json, its output.
func (c *campaign) carrierFile(d *campaignDump, job string) string {
	return c.path("dumps", strconv.Itoa(d.Index), "carriers", job+".json")
}

// seedOwed is whether copy cp of dump d is a seed's copy whose prepare Job is not made yet, or has
// not ended and has no carrier that recorded its success.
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

// startCarrier starts, beside the campaign, cluster.sh seed-carry for the prepare Job j of the seed
// dump d, once in this process, which brings the fetched parts into the Job's restore pod; it
// records its end in carrierFile. A carrier that fails stops nothing: the restore's own wait ends
// the Job, whose failure names the carrier's error (carrierFailure).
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

// carrierFailure is the error the seed's carrier for the prepare Job j of dump d recorded, waiting a
// minute at most for one this process runs to end; "" where it recorded none.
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

// copyEnded takes up an ended copy Job once its files are read: a copy the sweeper deleted before it
// was ready, or a move that failed, is gone (copyDied); otherwise a failed prepared copy stops the
// campaign, another failed copy stops the shapes it serves, and a ready one gives its instance, its
// ready time (its copy.json's, or a move's end) and each step's highest memory use.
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
		why := fmt.Sprintf("dump %d's copy %s (Job %s) failed: %s", d.Index, cp.Key, j.Name, cmp.Or(j.Failure, "no reason given"))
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
			if c.st.Config.RecallCommand != "" || c.st.Config.RecallTestPackage != "" {
				cp.Multiple = copied.Multiple
			}
		}
		// The dry run shows the guard refusing the copy before its mark and passing it after.
		if c.st.Config.DryRun && cp.Role == campaignRolePrepare && (rec.GuardBefore != "refused" || rec.GuardAfter != "passed" ||
			rec.Mark == nil || rec.Mark.SHA256 == "" || rec.Mark.Instance != inst.Name) {
			return fmt.Errorf("the dry run's copy %s's %s holds guard_before %q, guard_after %q and the mark %+v, not refused before a mark made on its instance %s and passed after it",
				cp.Key, campaignLastFile[j.Role], rec.GuardBefore, rec.GuardAfter, rec.Mark, inst.Name)
		}
		cp.Instance = inst.Name
		c.say("dump %d: the copy %s is ready on %s", d.Index, cp.Key, inst.Name)
		if err := c.save(); err != nil {
			return err
		}
	}
	if cp.StepMemory == nil {
		return c.stepMemory(ctx, j, cp)
	}
	return nil
}

// makeRun makes a queued run once its copy is ready and its least store fits the room, as this
// poll read it, with its args then, so its instance's delete_after counts from its create. A run
// whose copy failed fails; one whose copy died, or that is late by its 24 hours (lateness), is never
// made and goes to the next dump. It answers whether it made the run.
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
	if cp.Ready != nil && cp.Dead == "" && made != nil {
		if life, err := time.Parse(time.RFC3339, argAfterFlag(made.Args, "--delete-after")); err == nil && c.now().Add(time.Duration(cfg.Clone)).After(life) {
			if err := c.copyDied(d, cp, fmt.Sprintf("its instance's life ends at %s, before a run of it could be cloned", stampUTC(life))); err != nil {
				return false, err
			}
		}
	}
	if cp.Dead != "" {
		if c.moveLost(cp) {
			return false, c.late(j, true, false, "late from its own steps: its move "+cp.Key+" is gone: "+cp.Dead)
		}
		j.State, j.Late = jobLate, "its copy "+cp.Key+" is gone: "+cp.Dead
		c.say("dump %d, wave %d: %s's %s run goes to the next dump, counting toward no stop and no hold: %s", j.Dump, j.Wave, j.Shape, j.Kind, j.Late)
		return false, c.save()
	}
	if from.Ready == nil {
		return false, nil
	}
	store, err := c.storeFor(j, room)
	if err != nil {
		return false, err
	}
	placed := store != nil || cfg.DryRun
	if placed && j.PlaceAt == nil {
		at := c.now()
		j.PlaceAt = &at
		if err := c.save(); err != nil {
			return false, err
		}
	}
	if late, why := c.lateness(d, j); late != "" {
		own := late != runLateForPlace
		return false, c.late(j, own, own && waitsOnVerdicts(j.Kind) && c.recallOf(d, cp).WaitedNoHold, why)
	}
	if cp.Instance == "" || !placed {
		return false, nil
	}
	args, sessions, step4, err := c.shapeArgs(d, *j.Planned, j.Wave, store, c.pausesForCheck(d, cp, j.Kind))
	if err != nil {
		return false, err
	}
	j.Args, j.PrewarmSessions, j.Store, j.Step4, j.CreatedAt, j.State = args, sessions, store, step4, c.now(), jobCreating
	if err := c.save(); err != nil {
		return false, err
	}
	if store != nil && store.Cut {
		c.say("the run %s (%s) takes a hub store of %.0f bytes a replica, %s of step 4, not its full store of %.0f bytes for %s, which the room does not hold: its step 4 may be cut by the store, its length then a lower bound",
			j.Name, j.what(), store.Bytes, time.Duration(store.Step4S)*time.Second, store.FullBytes, time.Duration(store.FullS)*time.Second)
	}
	return true, c.create(ctx, j)
}

// lateness is whether queued run j of dump d is late, and why, as runLate classes it: its 24 hours
// (runWindow) run from the ready time of the copy it is timed from, its own or a move's prepared
// copy. It is late for want of a place where no place with room for its store was free for it
// (PlaceAt, now while none was), the runs ahead of it in the order holding them, in time for its
// clone to be made and patched before them while its own steps were done: its own copy (n4-48's
// move) ready, and the run queued, which a run that waits for verdicts is only once they came;
// otherwise late from its own steps.
func (c *campaign) lateness(d *campaignDump, j *campaignJob) (string, string) {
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
	switch late := runLate(startBy, c.now(), place, own, clone); late {
	case "":
		return "", ""
	case runLateForPlace:
		return late, fmt.Sprintf("late for want of a place: no place with room for its store freed by %s, in time for its clone to be made and patched before its start by %s, 24 hours after its copy %s was ready",
			stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key)
	default:
		return late, fmt.Sprintf("late from its own steps: its copy %s was not ready by %s, in time for its clone to be made and patched before its start by %s, 24 hours after the copy %s was ready",
			cp.Key, stampUTC(startBy.Add(-clone)), stampUTC(startBy), from.Key)
	}
}

// waitsOnVerdicts is whether a run of kind is queued only once its case's verdicts came: a second
// run and its controls.
func waitsOnVerdicts(kind shapeRunKind) bool {
	return kind == shapeKindSecond || kind.control()
}

// copyDied takes up copy cp of dump d gone, why: void, its restore too late; the sweeper deleted its
// instance before it was ready or before a run of it could clone it; or its move failed. Its queued
// runs on the dump go to the next dump: late from their own steps where it is n4-48's move
// (moveLost), else as shapes-report's -copy-died moves them, counting toward no stop and no hold. A
// prepared copy gone before it was ready takes with it the copies to be made from it not yet made
// (the A' copy, n4-48's move); those made go on with their runs.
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

// moveLost is whether copy cp is n4-48's move, made and then failed or died, which its runs' own
// steps hold; a move never made because its prepared copy was gone is not.
func (c *campaign) moveLost(cp *campaignCopy) bool {
	return cp.Role == campaignRoleDerive && c.job(cp.Job) != nil
}

// diedCopies are shapes-report's -copy-died flags: each gone copy, as -plan's copies name it, on its
// dump, but a move its runs' own steps hold.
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

// endDump ends dump d, why: the next dump owes its runs.
func (c *campaign) endDump(d *campaignDump, why string) error {
	d.Done = why
	c.st.Decisions = append(c.st.Decisions, campaignDecision{At: c.now(), Dump: d.Index, Done: why})
	return c.save()
}

// deadCopies says each copy made that died on dump d and on the dump before it with no ruling taken
// on it yet (-copy-ruling), posted for the architect with each copy's step times; "" for none. A copy
// never made, void or gone with its prepared copy, did not die.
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
		waits = append(waits, fmt.Sprintf("the copy %s died on dumps %d and %d in a row (%s; then %s), its steps on dump %d: %s, and on dump %d: %s: the architect's ruling on it, -copy-ruling %s=REFERENCE",
			cp.Key, before.Index, d.Index, before.Copies[i].Dead, cp.Dead, before.Index, c.copySteps(before.Copies[i]), d.Index, c.copySteps(cp), key))
	}
	return strings.Join(waits, "; ")
}

// copySteps is each step's start and end that copy cp's record times.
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

// late keeps a queued run from being made, too late for its 24 hours, and marks it so in its wave's
// plan, which shapes-report reads: late from its own steps (copy_fits false), with recallWait
// (recall_wait) where its case's verdicts waited only on a recall check that counts toward no hold,
// else for want of a place (clone_fits false). A second run and its two controls move together, so
// those of its trio not made yet go with it.
func (c *campaign) late(j *campaignJob, fromCopy, recallWait bool, why string) error {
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
					if err := markPlanUnfit(w.Plan, []int{w.Runs[i].PlanIndex}, fromCopy, recallWait); err != nil {
						return err
					}
				}
			}
		}
		c.say("dump %d, wave %d: %s's %s run is late and goes to the next dump: %s", o.Dump, o.Wave, o.Shape, o.Kind, why)
	}
	return c.save()
}

// campaignLifeMargin is how much of its instance's life a run's step 4 leaves unplanned.
const campaignLifeMargin = time.Hour

// campaignHubReplicas are a run's hub pods, each with its claim; campaignHubWatchShare the share of
// a claim at which cluster.sh's store watch ends the run's step.
const (
	campaignHubReplicas   = 3
	campaignHubWatchShare = 0.8
)

// campaignStep4 is a run's step-4 plan: its judged line's step, its session count and step 1's,
// the shape's step-1 read rate and the rate that gives at step 4's sessions, and the copy's bytes in
// the shape's scope over that rate, its planned prewarm end.
type campaignStep4 struct {
	Step            string  `json:"step"`
	Sessions        int     `json:"sessions"`
	StepOneSessions int     `json:"step_one_sessions"`
	StepOneRate     float64 `json:"step_one_rate_bytes_per_s"`
	Rate            float64 `json:"rate_bytes_per_s"`
	ScopeBytes      float64 `json:"scope_bytes"`
	PlannedEndS     float64 `json:"planned_end_s"`
}

// step4Of is the step-4 plan of shape's judged line, step, at sessions: step 1's read rate scaled
// by step 4's sessions over step 1's (the shape's dispatch_env's, else -step-one-sessions).
func (c *campaign) step4Of(shape tableShape, step string, sessions int) *campaignStep4 {
	one := c.st.Config.StepOneSessions
	if n, err := strconv.Atoi(shape.DispatchEnv[tablePrewarmSessionsEnv]); err == nil && n > 0 {
		one = n
	}
	s := &campaignStep4{Step: step, Sessions: sessions, StepOneSessions: one, StepOneRate: c.prewarmRate(shape.Name),
		ScopeBytes: c.st.Config.ScopeBytes.of(shape.Name)}
	s.Rate = s.StepOneRate * float64(sessions) / float64(one)
	s.PlannedEndS = s.ScopeBytes / s.Rate
	return s
}

// campaignRunStore is a run's hub store, sized stream by stream from the dry run's hub-store.json
// for the replay before step 4, each headroom step at its factor of the rate, and a length of step 4:
// its least, 60 minutes; its full, max(60 minutes, twice its planned prewarm end at step 4's session
// count), within the instance's life; and the length taken. One replica holds each stream's growth
// over that time up to the stream's limit, a stream that discards new messages at its limit, all
// within the hub's max_file_store; each replica's claim is that over the store watch's share
// (--hub-claim-bytes), and the room the run takes its replicas' claims in whole GiB. Cut says the run
// took less than its full store, so its step 4 may be cut by the store, a lower bound expected.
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
}

// storePlan is run r's store before a length of step 4 is taken (taking), its lengths alone.
func (c *campaign) storePlan(r campaignPlannedRun) (campaignRunStore, error) {
	cfg := c.st.Config
	shape, err := c.shapeOf(r.Shape)
	if err != nil {
		return campaignRunStore{}, err
	}
	warmup, headroom := time.Duration(cfg.Warmup).Seconds(), time.Duration(cfg.HeadroomDuration).Seconds()
	before, wall := warmup+time.Duration(cfg.Window).Seconds(), warmup+time.Duration(cfg.Window).Seconds()
	if r.Kind.firstSteps() && r.Steps == nil && r.Headroom {
		for _, f := range cfg.Headroom {
			v, _ := strconv.ParseFloat(f, 64)
			before, wall = before+v*(warmup+headroom), wall+warmup+headroom
		}
	}
	// A data cache warms up for at most two hours before the window.
	if shape.DataCacheGB > 0 {
		cache := max(0, (2*time.Hour).Seconds()-warmup)
		before, wall = before+cache, wall+cache
	}
	s := campaignRunStore{BeforeStep4S: before}
	if p := c.prewarmPlan(shape, r); len(p.items) > 0 {
		life := (campaignDeleteAfter - campaignLifeMargin).Seconds() - wall
		s.LeastS = time.Hour.Seconds()
		s.FullS = s.LeastS * float64(len(p.items))
		if p.step4 != nil {
			s.FullS = 2 * p.step4.PlannedEndS
		}
		s.FullS = max(s.LeastS, min(s.FullS, life))
	}
	return s, nil
}

// campaignStreamBytes is what one hub replica holds of a stream.
type campaignStreamBytes struct {
	Stream string  `json:"stream"`
	Bytes  float64 `json:"bytes"`
}

// hubStreams is what one replica of hub holds of each stream after seconds at the ten-times rate,
// and in all, within the hub's max_file_store.
func hubStreams(hub *campaignHubFile, seconds float64) ([]campaignStreamBytes, float64) {
	var streams []campaignStreamBytes
	total := 0.0
	for _, s := range hub.Streams {
		b := *s.GrowthBytesPerHour * seconds / time.Hour.Seconds()
		switch {
		// How far behind a stream that refuses new messages at its limit falls is not known in advance.
		case s.MaxBytes >= 0 && s.Discard == "new":
			b = s.MaxBytes
		case s.MaxBytes >= 0:
			b = min(b, s.MaxBytes)
		}
		streams = append(streams, campaignStreamBytes{Stream: s.Stream, Bytes: b})
		total += b
	}
	if hub.MaxFileStore != nil {
		total = min(total, *hub.MaxFileStore)
	}
	return streams, total
}

// taking is the store s with step4 seconds of step 4 taken: one replica's bytes, its claim and the
// room the run's claims take.
func (c *campaign) taking(s campaignRunStore, step4 float64) campaignRunStore {
	_, s.Bytes = hubStreams(c.st.Config.Hub, s.BeforeStep4S+step4)
	_, s.FullBytes = hubStreams(c.st.Config.Hub, s.BeforeStep4S+s.FullS)
	s.Step4S = step4
	s.ClaimBytes = int64(math.Ceil(s.Bytes / campaignHubWatchShare))
	s.RoomBytes = campaignHubReplicas * math.Ceil(float64(s.ClaimBytes)/(1<<30)) * (1 << 30)
	s.Cut = step4 < s.FullS
	return s
}

// postStores posts, in the dry run, the bytes each of its runs' hubs was sized for, as shape.json's
// hub_claim gives them (every byte sent, for the restart window's --prewarm-past-60-size and the rate
// step_4_plan gives), and each campaign first run's least and full store, stream by stream, from
// the growth its runs measured, beside the namespace's room read now, in dry-run-stores.json.
func (c *campaign) postStores(ctx context.Context) error {
	if !c.st.Config.DryRun {
		return nil
	}
	hub, found, err := readStepFile[campaignHubFile](c.path(campaignHubGrowthFile), "hub growth", "a hub-growth.json", true)
	if err != nil || !found {
		return cmp.Or(err, fmt.Errorf("the dry run measured no hub store growth: %s is missing", c.path(campaignHubGrowthFile)))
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
	if post.Room, err = c.kube.Room(ctx, c.claimingNames()); err != nil {
		return err
	}
	out := c.path("dry-run-stores.json")
	if err := writeIndentedJSON(out, post); err != nil {
		return err
	}
	c.say("the dry run's runs' hub stores, sized from every byte sent, and each campaign first run's least and full store by stream from the growth they measured, beside the namespace's room now, are in %s; post them", out)
	return nil
}

// argAfterFlag is the value args give flag, "" where they give none.
func argAfterFlag(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// campaignCopyHub is a copy Job's hub claims, which cluster.sh sizes at 20 GiB each at least.
var campaignCopyHub = campaignClaims{Bytes: campaignHubReplicas * 20 << 30, Count: campaignHubReplicas}

// claimingJobs are the campaign's Jobs that hold hub claims while they run: its shape runs and its
// copies, made or about to be.
func (c *campaign) claimingJobs() []*campaignJob {
	var jobs []*campaignJob
	for _, j := range c.st.Jobs {
		if (j.State == jobCreating || j.State == jobRunning) && (j.Role == campaignRoleShape || j.Role == campaignRolePrepare || j.Role == campaignRoleDerive) {
			jobs = append(jobs, j)
		}
	}
	return jobs
}

// claimingNames are the names of claimingJobs, each its runs' label.
func (c *campaign) claimingNames() []string {
	var names []string
	for _, j := range c.claimingJobs() {
		names = append(names, j.Name)
	}
	return names
}

// roomLeft is the storage and the claims the namespace leaves the campaign's next run, each claim
// counted once: what its quotas leave free, the PVCs the campaign's Jobs hold already given back,
// less the whole claims of every campaign Job running or starting, whether its PVCs exist yet or not
// (a run's store; a copy's hub, its Job's PVCs where they ask more), the storage within
// -campaign-storage-cap; and the storage and the claims were no campaign Job running.
func (c *campaign) roomLeft(room campaignRoom) (storage, claims, whole, wholeClaims float64) {
	whole, wholeClaims = math.Inf(1), math.Inf(1)
	bound, held := campaignClaims{}, campaignClaims{}
	for _, j := range c.claimingJobs() {
		b := room.Bound[j.Name]
		bound.Bytes, bound.Count = bound.Bytes+b.Bytes, bound.Count+b.Count
		switch {
		case j.Role != campaignRoleShape:
			held.Bytes, held.Count = held.Bytes+max(campaignCopyHub.Bytes, b.Bytes), held.Count+max(campaignCopyHub.Count, b.Count)
		case j.Store != nil:
			held.Bytes, held.Count = held.Bytes+j.Store.RoomBytes, held.Count+campaignHubReplicas
		}
	}
	if room.Storage != nil {
		whole = *room.Storage + bound.Bytes
	}
	if room.Claims != nil {
		wholeClaims = *room.Claims + float64(bound.Count)
	}
	if cap := c.st.Config.StorageCap; cap > 0 {
		whole = min(whole, cap)
	}
	return whole - held.Bytes, wholeClaims - float64(held.Count), whole, wholeClaims
}

// storeFor is the hub store run j takes where its least store and its claims fit the room left
// (roomLeft). It takes its full store where the room holds it beside the least stores of the other
// queued runs, else the largest store the room holds there, at least its least. It is nil where its
// least store does not fit, and in the dry run, whose runs size their claims from every byte sent.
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
	free, claims, _, _ := c.roomLeft(room)
	least := c.taking(plan, plan.LeastS)
	if least.RoomBytes > free || claims < campaignHubReplicas {
		return nil, nil
	}
	if full := c.taking(plan, plan.FullS); full.RoomBytes <= free-waiting {
		return &full, nil
	}
	// The room a store takes grows with its step 4: the longest that fits lies between the least and the full.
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

// refuseLeastStores refuses runs where one's least store, or its hub's claims, is more than the whole
// room holds, no campaign Job running, so no run of them could ever start.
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
		if least := c.taking(p, p.LeastS); least.RoomBytes > whole {
			return fmt.Errorf("%s's %s run's least store takes %.0f bytes, %d hub claims of %d bytes for %s before step 4 and %s of it, and the campaign's whole room is %.0f bytes (%s): no run starts",
				r.Shape, r.Kind, least.RoomBytes, campaignHubReplicas, least.ClaimBytes, time.Duration(p.BeforeStep4S)*time.Second, time.Duration(p.LeastS)*time.Second,
				whole, cmp.Or(c.st.Config.StorageCapSource, room.From))
		}
	}
	return nil
}

// yield tells running runs' prewarm steps to end, one for each run that waits for a place with
// its copy ready, beyond the runs told already: the step past 60 minutes then posts its length so
// far as a lower bound, and an unjudged step ends at once; either way cluster.sh skips the later
// steps. A run is told only once its runner is in a prewarm step.
func (c *campaign) yield(ctx context.Context, jobs []*campaignJob) error {
	owed := 0
	for _, o := range jobs {
		cp, _ := c.copyOf(c.st.Dumps[o.Dump-1], o.Shape)
		switch {
		case o.Role == campaignRoleShape && o.State == jobQueued && cp.Instance != "":
			owed++
		case o.State == jobRunning && o.Yielded != "":
			owed--
		}
	}
	for _, j := range jobs {
		if owed <= 0 {
			return nil
		}
		if j.Role != campaignRoleShape || j.State != jobRunning || j.Yielded != "" || !slices.Contains(j.Args, "--prewarm") {
			continue
		}
		step, err := c.kube.Yield(ctx, j.Name)
		if err != nil {
			return err
		}
		if step == "" {
			continue
		}
		j.Yielded = step
		owed--
		c.say("the run %s's step %s ends at its next read of its yield file, and its later steps are skipped: a run waits for its place", j.Name, step)
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

// campaignInstance is the part of the scratch tool's instance line the campaign reads.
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

// copyOf is the copy of dump d that a run of shape clones, and the prepared copy whose copy.json it
// brings up.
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

// campaignSetFlags are the cluster.sh flags the campaign sets itself, which no -up-args,
// -replay-args or -prepare-args file may give.
var campaignSetFlags = []string{"--namespace", "--prepared", "--instance-part", "--delete-after", "--tier", "--edition", "--zonal",
	"--regional", "--zone", "--storage-type", "--storage-gb", "--iops", "--throughput", "--data-cache", "--no-data-cache",
	"--instance-prefix", "--tool-configmap", "--tool-key", "--scratch-sql-image", "--prod-address", "--reuse-copy",
	"--neighbour-profile", "--drop-neighbours", "--wave", "--run-kind", "--base-build", "--dispatch-image", "--dispatch-commit",
	"--headroom", "--headroom-duration", "--prewarm", "--prewarm-duration", "--prewarm-at", "--prewarm-past-60", "--prewarm-past-60-size",
	"--prewarm-scope-bytes", "--warmup", "--duration", "--fault-delay", "--dump-bucket", "--dump-prefix", "--seed-manifest", "--seed-issue",
	"--before-multiply-sql", "--shapes", "--hub-claim-bytes", "--pause-after-measured", "--pause-max", "--mark-sql", "--guard-sql", "--neighbour-prefix",
	"--start-by", "--schedule", "--schedule-start-minute", "--neighbour-start-minute"}

func (c *campaign) toolArgs() []string {
	return append(c.scratchToolArgs(), "--prod-address", c.st.Config.ProdAddress)
}

// scratchToolArgs are the scratch-instance tool's flags, which cluster.sh instance takes.
func (c *campaign) scratchToolArgs() []string {
	cfg := c.st.Config
	args := []string{"--instance-prefix", cfg.InstancePrefix, "--tool-configmap", cfg.ToolConfigMap, "--tool-key", cfg.ToolKey}
	if cfg.ScratchSQLImage != "" {
		args = append(args, "--scratch-sql-image", cfg.ScratchSQLImage)
	}
	return args
}

func (c *campaign) deleteAfter() string {
	return stampUTC(c.now().Add(campaignDeleteAfter).Truncate(time.Second))
}

func diskArgs(disk string, iops, throughput int64) []string {
	if disk != tableDiskHyperdisk {
		return nil
	}
	return []string{"--iops", strconv.FormatInt(iops, 10), "--throughput", strconv.FormatInt(throughput, 10)}
}

// copyArgs are the cluster.sh args of a copy's Job: prepare on the largest tier of the copy's
// series, or derive's move of the prepared copy onto its shapes' derive.
func (c *campaign) copyArgs(d *campaignDump, cp *campaignCopy) ([]string, error) {
	cfg := c.st.Config
	if cp.Role == campaignRoleDerive {
		prepared, _ := c.copyOf(d, "")
		if prepared.Instance == "" {
			return nil, fmt.Errorf("dump %d's derive %s needs the prepared copy's instance, which it has not read", d.Index, cp.Key)
		}
		first, _ := c.table.shape(cp.Shapes[0])
		args := []string{campaignRoleDerive, "--namespace", cfg.Namespace, "--prepared", prepared.Instance, "--instance-part", cp.Job,
			"--delete-after", c.deleteAfter(), "--tier", first.Derive.Tier, "--storage-type", first.Derive.DiskType}
		args = append(args, diskArgs(first.Derive.DiskType, first.Derive.IOPS, first.Derive.ThroughputMiBps)...)
		args = append(args, c.toolArgs()...)
		args = append(args, "--shapes", strings.Join(cp.Shapes, ","), "--dispatch-image", cfg.DispatchImage)
		return append(args, cfg.UpArgs...), nil
	}
	args := []string{campaignRolePrepare, "--namespace", cfg.Namespace, "--instance-part", cp.Job, "--delete-after", c.deleteAfter(),
		"--tier", cp.Tier, "--edition", tableEditionEnterprise, "--zonal", "--storage-type", cp.DiskType,
		"--storage-gb", strconv.FormatInt(cfg.CopyStorageGB, 10)}
	args = append(args, diskArgs(cp.DiskType, c.copyIOPS(cp), c.copyThroughput(cp))...)
	args = append(args, c.toolArgs()...)
	if d.SeedManifest != "" {
		args = append(args, "--seed-manifest", d.SeedManifest, "--seed-issue", d.SeedIssue)
	} else {
		args = append(args, "--dump-bucket", d.Bucket, "--dump-prefix", d.Prefix)
	}
	// Every restore is marked as the copy before anything else connects, and guarded before and after.
	args = append(args, "--mark-sql", cfg.MarkSQL, "--guard-sql", cfg.GuardSQL, "--neighbour-prefix", cfg.NeighbourPrefix)
	served := cp.Shapes
	if cp.Key == tableCopyPrepared {
		for _, other := range d.Copies {
			if other.Role == campaignRoleDerive {
				served = append(slices.Clone(served), other.Shapes...)
			}
		}
		served = append(served, c.table.ladderNames()...)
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
	args = append(args, "--dispatch-image", cfg.DispatchImage)
	args = append(args, cfg.UpArgs...)
	return append(args, cfg.PrepareArgs...), nil
}

// drive makes each of jobs that is not made yet, and each queued shape run, in order, once fewer
// than places shape runs go (places 0 holds no limit) and its copy and its store's room are there
// (makeRun), and waits, a poll at a time, until each has ended and its files are read, or, given
// done, until done holds. A running run's measured step's files are read as they come, and its
// pause after them taken up (pause); an ended recall Job's check is taken up (recallEnded).
func (c *campaign) drive(ctx context.Context, jobs []*campaignJob, places int, done func() bool) error {
	for _, j := range jobs {
		if j.State == jobCreating {
			if err := c.create(ctx, j); err != nil {
				return err
			}
		}
	}
	for {
		busy := 0
		for _, j := range c.st.Jobs {
			if j.Role == campaignRoleShape && (j.State == jobCreating || j.State == jobRunning) {
				busy++
			}
		}
		var room *campaignRoom
		for _, j := range jobs {
			if j.State != jobQueued || (places != 0 && busy >= places) {
				continue
			}
			// The quota is read once a poll: a run made since holds its whole store in roomLeft.
			if room == nil {
				r, err := c.kube.Room(ctx, c.claimingNames())
				if err != nil {
					return err
				}
				room = &r
			}
			made, err := c.makeRun(ctx, j, *room)
			if err != nil {
				return err
			}
			if made {
				busy++
			}
		}
		if err := c.yield(ctx, jobs); err != nil {
			return err
		}
		if err := c.cutForFixes(ctx); err != nil {
			return err
		}
		waiting := len(slices.DeleteFunc(slices.Clone(jobs), func(j *campaignJob) bool { return j.State != jobQueued }))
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
						// A run judged on its measured step keeps that verdict; shapes-report learns the
						// readings its later steps lost.
						j.Decided = !j.Judged && j.Decided
					}
					if err := c.save(); err != nil {
						return err
					}
				default:
					if j.Role == campaignRoleShape && !j.Measured {
						if err := c.measure(ctx, j); err != nil {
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
				if err := c.fetch(ctx, j); err != nil {
					return err
				}
				if !j.Fetched {
					waiting++
				}
				// A run judged on its measured step brings its final run.json at its end, which its
				// record completes again.
				if j.Fetched && j.Judged && j.State == jobSucceeded {
					if err := c.recordRun(j); err != nil {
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
		jobs, waiting = append(slices.Concat(jobs, fixed), released...), waiting+len(fixed)+len(released)
		if err := c.loseHosts(c.st.Dumps[len(c.st.Dumps)-1]); err != nil {
			return err
		}
		if waiting == 0 || (done != nil && done()) {
			return nil
		}
		if err := c.sleep(ctx, c.poll); err != nil {
			return err
		}
	}
}

// pause takes up run j's pause after its measured step: the first of its copy's runs at the head's
// build to pause while the copy's check waits for a host, and that has hosted none of its attempts,
// hosts it, a recall Job on its instance, and stays paused until its check ends; every other run is
// resumed at once. While the check's version waits for its dry run, that first run goes on at once
// and keeps its instance for the check (WaitHost), which runs there after its last step once the
// dry run passed, as a named fix's does.
func (c *campaign) pause(ctx context.Context, j *campaignJob) (*campaignJob, error) {
	paused, err := c.kube.Paused(ctx, j.Name)
	if err != nil || !paused {
		return nil, err
	}
	if j.PausedAt == nil {
		at := c.now()
		j.PausedAt = &at
	}
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
	rc := c.recallOf(d, cp)
	if n := len(rc.Attempts); n > 0 && rc.Attempts[n-1].Host == j.Name && rc.Attempts[n-1].Failure == "" && (rc.File == "" || !c.job(rc.Attempts[n-1].Job).Fetched) {
		return nil, nil
	}
	if c.waitsForHost(d, cp) && !hosted(rc, j) && c.versionWaits() && rc.WaitHost == "" {
		rc.WaitHost = j.Name
		c.say("dump %d: the run %s keeps its instance for the copy %s's check, which waits for its version's dry run", j.Dump, j.Name, cp.Key)
	}
	if c.waitsForHost(d, cp) && !hosted(rc, j) && !c.versionWaits() {
		inst, err := readCampaignInstance(j.Dir)
		if err != nil {
			return nil, fmt.Errorf("the recall check's host %s: %w", j.Name, err)
		}
		c.say("dump %d: the run %s, paused after its measured step, hosts the copy %s's recall check on its instance %s", j.Dump, j.Name, cp.Key, inst.Name)
		return c.recallJob(ctx, j, cp, inst.Name, c.recallBound(), c.namedFix(cp))
	}
	if err := c.kube.Resume(ctx, j.Name); err != nil {
		return nil, err
	}
	j.Resumed = true
	return nil, c.save()
}

// hosted is whether run j hosted an attempt at the check rc.
func hosted(rc *campaignCopyRecall, j *campaignJob) bool {
	return slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Host == j.Name })
}

// recallJob records a recall Job on the instance of host, the copy's attempt at its check with the
// check's current version bounded by deadline, run for the check owner's fix where fix names one,
// and makes it.
func (c *campaign) recallJob(ctx context.Context, host *campaignJob, cp *campaignCopy, instance string, deadline time.Duration, fix string) (*campaignJob, error) {
	d := c.st.Dumps[host.Dump-1]
	v := c.version()
	a := &campaignRecallAttempt{Host: host.Name, Instance: instance, Job: c.followName(host.Name, fmt.Sprintf("rc%d", len(cp.Recall.Attempts)+1)),
		Deadline: campaignDuration(deadline), Fix: fix, Version: v.Hash}
	args, err := c.recallArgs(ctx, d, cp, host, instance, deadline, v)
	if err != nil {
		return nil, err
	}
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

// The check's depths, each kind's: L and D across every project, the one-project depth (L = D),
// and the exact-read bound.
var (
	campaignDepthKinds  = []string{"issue", "ask", "message", "document", "comment"}
	campaignDepthFields = []string{"l", "d", "one", "x"}
)

// campaignDepthNames are the names of the check's depths, <kind>_<field>.
func campaignDepthNames() []string {
	var names []string
	for _, k := range campaignDepthKinds {
		for _, f := range campaignDepthFields {
			names = append(names, k+"_"+f)
		}
	}
	return names
}

// campaignCheckInputs are the check's other inputs from the server build's constants, mapped and
// passed like its depths, in the order the check refuses a missing one: the filter count bound T,
// the capped scan's cap and the filter pass's row bound R of documents, then of comments.
var campaignCheckInputs = []string{"document_t", "document_cap", "document_r", "comment_t", "comment_cap", "comment_r"}

// campaignCheckNames are the names -depth-constant maps: the check's depths and its other inputs.
func campaignCheckNames() []string {
	return append(campaignDepthNames(), campaignCheckInputs...)
}

// campaignCheckVars are the names of the inputs every check is given as psql -v beside the
// constants: the guard's two prefixes and the copy's frozen_at.
var campaignCheckVars = []string{"neighbour_prefix", "instance_prefix", "frozen_at"}

// campaignInputName is the form of a psql -v name, which the Go test's env takes in capitals.
var campaignInputName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// campaignCheckInputName refuses name as a new input of the check: one the campaign passes already,
// or other than a psql -v name.
func campaignCheckInputName(name string) error {
	switch {
	case slices.Contains(campaignCheckVars, name) || slices.Contains(campaignCheckNames(), name):
		return fmt.Errorf("the campaign passes %s already", name)
	case !campaignInputName.MatchString(name):
		return fmt.Errorf("%q is not a lower-case name of letters, digits and _", name)
	}
	return nil
}

// inputFault is the input a check that exited 3 refused (recall.json's refused_input, the name on
// its REFUSED|input| line wherever that line is), when the campaign passed it under that name, ""
// for none: the campaign's inputs are at fault, not the copy. psql exits 3 on any error too, which
// refuses no input.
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

// campaignGoTestDSNEnv is where INFRA-7302's Go test reads the instance's DSN, and campaignGoTestEnv
// the prefix of each of its other inputs' names in its env: each of the command's -v names in
// capitals, and HEAD_SHA and MAIN_SHA.
const (
	campaignGoTestDSNEnv = "DISPATCH_BENCH_DATABASE_URL"
	campaignGoTestEnv    = "CB_RECALL_"
)

// campaignRecallTestFiles are the Go test's own files, whose hash is its version, where
// -recall-test-file names none: its test file and its testdata, not the package, which holds
// server code too.
var campaignRecallTestFiles = []string{"packages/envoy/internal/dispatch/api/meaning_recall_check_test.go",
	"packages/envoy/internal/dispatch/api/testdata/meaning_recall_check/"}

// recallArgs are cluster.sh recall's args of an attempt at copy cp's check of version v on host's
// instance, its Job bounded by deadline: the host's address, production's, the head's and main's
// commits and the copy's multiple in its env, and the depths and other constants it runs at, the
// guard's prefixes, the copy's frozen_at and v's own values; to the psql reference, beside v's
// files, each of those as psql -v, and to the Go test, v's built at the dump's server commit and
// given its DSN alone, its test's name and v's time, each in its env under its name in capitals
// after CB_RECALL_, with CB_RECALL_HEAD_SHA and CB_RECALL_MAIN_SHA.
func (c *campaign) recallArgs(ctx context.Context, d *campaignDump, cp *campaignCopy, host *campaignJob, instance string, deadline time.Duration, v *campaignRecallVersion) ([]string, error) {
	cfg := c.st.Config
	if cp.FrozenAt == nil {
		return nil, fmt.Errorf("dump %d's copy %s has no frozen_at in its record, the time its recall check holds the copy's rows and queries to, so its check does not start", d.Index, cp.Key)
	}
	file := filepath.Join(host.Dir, shapeInstanceFile)
	args := []string{campaignRoleRecall, "--namespace", cfg.Namespace, "--instance", instance, "--instance-file", file,
		"--deadline", clusterSeconds(campaignDuration(deadline))}
	// A dry run's setup stop is its reading of a head without the pass indexes; a counted copy's
	// check starts once the copy is ready for it.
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
		return nil, fmt.Errorf("the recall check's host %s's %s gives no address, the check's COPY_HOST", host.Name, file)
	}
	env := []string{"COPY_HOST=" + inst.Address, "PROD_ADDRESS=" + cfg.ProdAddress, "HEAD_SHA=" + d.ServerCommit, "MAIN_SHA=" + cfg.BaseCommit,
		"COPY_MULTIPLE=" + strconv.Itoa(cp.Multiple)}
	vars := map[string]string{"neighbour_prefix": cfg.NeighbourPrefix, "instance_prefix": cfg.InstancePrefix, "frozen_at": cp.FrozenAt.UTC().Format(time.RFC3339Nano)}
	values := c.checkValues(d)
	for _, name := range append(campaignCheckNames(), slices.Sorted(maps.Keys(v.Constants))...) {
		if n, ok := values[name]; ok {
			vars[name] = strconv.FormatInt(n, 10)
		}
	}
	maps.Copy(vars, v.Values)
	if cfg.RecallTestPackage != "" {
		binary, err := c.recallBinary(ctx, d.ServerCommit, v)
		if err != nil {
			return nil, err
		}
		args = append(args, "--check-commit", d.ServerCommit, "--check-binary", binary, "--check-dsn-env", campaignGoTestDSNEnv,
			"--check-arg", "-test.run=^("+cfg.RecallTestRun+")$", "--check-arg", "-test.timeout="+clusterSeconds(v.Time), "--check-arg", "-test.v")
		// HEAD_SHA, MAIN_SHA and COPY_MULTIPLE stay as they are beside the test's own inputs:
		// cluster.sh holds the check's M line to them.
		env = append(env, campaignGoTestEnv+"HEAD_SHA="+d.ServerCommit, campaignGoTestEnv+"MAIN_SHA="+cfg.BaseCommit)
		for _, name := range slices.Sorted(maps.Keys(vars)) {
			env = append(env, campaignGoTestEnv+strings.ToUpper(name)+"="+vars[name])
		}
		for _, kv := range env {
			args = append(args, "--check-env", kv)
		}
		return args, nil
	}
	args = append(args, "--check-commit", v.Commit, "--command-file", v.Command)
	for _, in := range v.Inputs {
		args = append(args, "--check-input", in)
	}
	args = append(args, "--check-dsn-env", "COPY_DSN")
	for _, kv := range env {
		args = append(args, "--check-env", kv)
	}
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		args = append(args, "--check-arg", "-v", "--check-arg", name+"="+vars[name])
	}
	return args, nil
}

// checkInputNames are the names of the inputs a recall Job's args pass its check: its DSN's, each
// env variable's and each psql -v variable's.
func checkInputNames(args []string) []string {
	names := []string{argAfterFlag(args, "--check-dsn-env")}
	for k := range len(args) - 1 {
		switch v := args[k+1]; {
		case args[k] == "--check-env":
			name, _, _ := strings.Cut(v, "=")
			names = append(names, name)
		case args[k] == "--check-arg" && k > 1 && args[k-2] == "--check-arg" && args[k-1] == "-v":
			name, _, _ := strings.Cut(v, "=")
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// checkValues are the values dump d's checks run at, by name: the server build's, and in the dry run
// a stand-in for each name the head does not carry.
func (c *campaign) checkValues(d *campaignDump) map[string]int64 {
	values := map[string]int64{}
	maps.Copy(values, c.st.Config.StandIns)
	maps.Copy(values, d.Depths)
	return values
}

// campaignRecallMargin is what each attempt at the recall check is given beyond the check's given
// time; campaignRecallStart what a host's pause holds beyond its attempts: the polls that see the
// pause and an attempt's end, and the next attempt's create.
const (
	campaignRecallMargin = 30 * time.Minute
	campaignRecallStart  = 15 * time.Minute
)

// recallBound is an attempt's Job bound: the check's current version's time and campaignRecallMargin.
func (c *campaign) recallBound() time.Duration {
	return time.Duration(c.version().Time) + campaignRecallMargin
}

// readyMax is how long a counted copy's recall Job may wait for the copy to be ready before its
// check, which its Job and its host's pause hold beside recallBound; a dry run's waits for none.
func (c *campaign) readyMax() time.Duration {
	if c.st.Config.DryRun {
		return 0
	}
	return time.Duration(c.st.Config.ReadyMax)
}

// refuseUnfitTime refuses a check's given time t, flag's, whose attempt and rerun, each t,
// campaignRecallMargin and the wait for the copy to be ready, and campaignRecallStart to start them
// take more than a shape's first run's instance leaves its check.
func (c *campaign) refuseUnfitTime(flag string, t campaignDuration) error {
	need := 2*(time.Duration(t)+campaignRecallMargin+c.readyMax()) + campaignRecallStart
	for _, s := range c.table.Shapes {
		if life := c.checkLife(s, campaignPlannedRun{Shape: s.Name, Kind: shapeKindFirst, Headroom: true}); life < need {
			return fmt.Errorf("the recall check's given time %s %s does not fit: an attempt and its rerun, each the given time, %s and the %s wait for the copy to be ready, and %s to start them, take %s, more than the %s %s's first run's instance leaves its check (its %s life less %s, its clone, warm-up, window and later steps)",
				flag, time.Duration(t), campaignRecallMargin, c.readyMax(), campaignRecallStart, need, life, s.Name, campaignDeleteAfter, campaignLifeMargin)
		}
	}
	return nil
}

// version is the check's version every attempt runs: the last, with no fall back to one before it
// while it waits for its dry run, when no attempt runs (versionWaits); nil where no check runs.
func (c *campaign) version() *campaignRecallVersion {
	if len(c.st.RecallVersions) == 0 {
		return nil
	}
	return c.st.RecallVersions[len(c.st.RecallVersions)-1]
}

// versionWaits is whether the check's version takes an input no dry run passed, so no attempt runs.
func (c *campaign) versionWaits() bool {
	v := c.version()
	return v != nil && len(v.Unproven) > 0
}

// versionOf is the check's version of hash, the later where two share it.
func (c *campaign) versionOf(hash string) *campaignRecallVersion {
	for _, v := range slices.Backward(c.st.RecallVersions) {
		if v.Hash == hash {
			return v
		}
	}
	return nil
}

// awaitingVersion is the version of the fix named for copy cp's check that waits for its dry run,
// nil where none does.
func (c *campaign) awaitingVersion(cp *campaignCopy) *campaignRecallVersion {
	for _, v := range c.st.RecallVersions {
		if _, named, _, err := c.recallFixOf(v.Fix); len(v.Unproven) > 0 && v.Failed == "" && err == nil && named == cp {
			return v
		}
	}
	return nil
}

// recallVersionHash is the hash of a check version's files, given each one's sha256 by its name.
func recallVersionHash(files map[string]string) string {
	sum := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		_, _ = fmt.Fprintf(sum, "%s %s\n", name, files[name])
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// psqlRecallFiles is the sha256 of the psql reference's script command and each of its inputs, by
// the name each is kept under beside the others.
func psqlRecallFiles(command string, inputs []string) (map[string]string, error) {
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

// keepPsqlVersion keeps the psql reference's script command and its inputs, from commit, under the
// state's inputs/recall/<the version's hash>/, each under its own name since the script finds the
// others by theirs, and gives that version.
func (c *campaign) keepPsqlVersion(command string, inputs []string, commit string) (*campaignRecallVersion, error) {
	files, err := psqlRecallFiles(command, inputs)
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
	return v, nil
}

// goTestVersion is the version of the Go test cfg names at commit: its own files there.
func goTestVersion(ctx context.Context, tools campaignTools, cfg campaignConfig, commit string) (*campaignRecallVersion, error) {
	files, err := tools.RecallTestFiles(ctx, cfg.Repo, commit, cfg.RecallTestFiles)
	if err != nil {
		return nil, fmt.Errorf("the recall check's test files %s at %s: %w", strings.Join(cfg.RecallTestFiles, ", "), commit, err)
	}
	return &campaignRecallVersion{Hash: recallVersionHash(files), Files: files, Commit: commit}, nil
}

// recallBinary is the Go test of version v built at the server commit server for the recall pod's
// architecture, once for that commit and that version: v's own files from their commit over a
// worktree of server.
func (c *campaign) recallBinary(ctx context.Context, server string, v *campaignRecallVersion) (string, error) {
	cfg := c.st.Config
	out := c.path("inputs", fmt.Sprintf("recall-%s-%s-%s.test", server, v.Hash[:12], cfg.RecallGOARCH))
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	if err := c.tools.BuildRecallTest(ctx, cfg.Repo, server, v.Commit, cfg.RecallTestFiles, cfg.RecallTestPackage, cfg.RecallGOARCH, cfg.RecallBuildLock, out); err != nil {
		return "", fmt.Errorf("building the recall check's test %s at the server commit %s with its own files from %s for %s: %w", cfg.RecallTestPackage, server, v.Commit, cfg.RecallGOARCH, err)
	}
	c.say("the recall check's test %s, version %s with its own files from %s, built at the server commit %s for %s, is %s", cfg.RecallTestPackage, v.Hash, v.Commit, server, cfg.RecallGOARCH, out)
	return out, nil
}

// recallVersionInputs are the names of the inputs a check of version v passes, as the check names
// them: the env variables and the DSN's, and each psql -v name (the guard's prefixes, frozen_at, the
// 26 constants, and v's own values and constants); to the Go test (goTest), the DSN's in
// DISPATCH_BENCH_DATABASE_URL, and each -v name in capitals after CB_RECALL_ beside
// CB_RECALL_HEAD_SHA and CB_RECALL_MAIN_SHA.
func recallVersionInputs(goTest bool, v *campaignRecallVersion) []string {
	names := []string{"COPY_HOST", "PROD_ADDRESS", "HEAD_SHA", "MAIN_SHA", "COPY_MULTIPLE"}
	vars := slices.Concat(campaignCheckVars, campaignCheckNames(), slices.Collect(maps.Keys(v.Values)), slices.Collect(maps.Keys(v.Constants)))
	if goTest {
		names = append(names, campaignGoTestDSNEnv, campaignGoTestEnv+"HEAD_SHA", campaignGoTestEnv+"MAIN_SHA")
		for _, name := range vars {
			names = append(names, campaignGoTestEnv+strings.ToUpper(name))
		}
	} else {
		names = append(append(names, "COPY_DSN"), vars...)
	}
	slices.Sort(names)
	return names
}

// checkProof refuses proof, a dry run's record, as the proof of check version v, the Go test's
// where goTest: one that ran other files, or passed one of v's inputs not. A time other than the dry
// run's is the fit rule's, not a refusal.
func checkProof(proof campaignCheckProof, goTest bool, v *campaignRecallVersion) error {
	var missing []string
	for _, name := range recallVersionInputs(goTest, v) {
		if !slices.Contains(proof.Inputs, name) {
			missing = append(missing, name)
		}
	}
	switch {
	case proof.SetupStop != "":
		return fmt.Errorf("the dry run's check stopped at setup, not ready (%s), on a head without the pass indexes: no dry run ran this check version there; run one on a head that carries them", proof.SetupStop)
	case !maps.Equal(proof.Version, v.Files):
		return fmt.Errorf("no dry run ran this check version (%v): the dry run ran %v; run a dry run with it first", v.Files, proof.Version)
	case len(missing) > 0:
		return fmt.Errorf("the dry run passed its check no %s, which this campaign passes; run a dry run with every input first", strings.Join(missing, ", "))
	}
	return nil
}

// campaignVersionFlags are a check version's flags on -resume: the psql reference's script and its
// inputs, the commit they came from or the Go test's own files' commit, its posted time, the inputs
// it takes from the server build and those it is given directly, and a dry run's record of it.
type campaignVersionFlags struct {
	command       string
	inputs        []string
	commit        string
	time          campaignDuration
	takes, values map[string]string
	dryRun        string
}

// nextVersion is the check version after the current one that f gives, nil where f changes nothing:
// the psql reference's own files, kept, from their commit; or the Go test's own files at the commit f
// gives, else at server (a new head's commit, "" for none); else the current version's files. Its
// time is f's, else the current version's, and must fit; its values and constants are the current
// version's with f's. Each input it takes that the current version does not is unproven until a dry
// run's record of it, f's, shows a dry run of its files that passed every input it passes.
func (c *campaign) nextVersion(ctx context.Context, f campaignVersionFlags, server string) (*campaignRecallVersion, error) {
	cfg := c.st.Config
	cur := c.version()
	next := &campaignRecallVersion{Hash: cur.Hash, Files: cur.Files, Commit: cur.Commit, Command: cur.Command, Inputs: cur.Inputs,
		Time: cmp.Or(f.time, cur.Time), Values: maps.Clone(cur.Values), Constants: maps.Clone(cur.Constants)}
	goTest := cfg.RecallTestPackage != ""
	switch commit := cmp.Or(f.commit, server); {
	case !goTest && f.command != "":
		if len(f.inputs) == 0 || !campaignFullCommit(f.commit) {
			return nil, fmt.Errorf("-recall-version-command needs its -recall-version-input files and -recall-version-commit, the full commit they came from (given %q)", f.commit)
		}
		kept, err := c.keepPsqlVersion(f.command, f.inputs, f.commit)
		if err != nil {
			return nil, err
		}
		next.Hash, next.Files, next.Commit, next.Command, next.Inputs = kept.Hash, kept.Files, kept.Commit, kept.Command, kept.Inputs
	case !goTest && (len(f.inputs) > 0 || f.commit != ""):
		return nil, errors.New("-recall-version-input and -recall-version-commit go with -recall-version-command, the psql reference's version")
	case goTest && (f.command != "" || len(f.inputs) > 0):
		return nil, errors.New("the Go test's version is its own files at a commit, -recall-version-commit: -recall-version-command and -recall-version-input give the psql reference's")
	case goTest && commit != "":
		if !campaignFullCommit(commit) {
			return nil, fmt.Errorf("the Go test's version's commit %q is not a full commit (40 lower-case hex digits)", commit)
		}
		v, err := goTestVersion(ctx, c.tools, cfg, commit)
		if err != nil {
			return nil, err
		}
		if v.Hash != cur.Hash {
			next.Hash, next.Files, next.Commit = v.Hash, v.Files, v.Commit
		}
	}
	if err := c.refuseUnfitTime("-recall-version-time", next.Time); err != nil {
		return nil, err
	}
	// Each input the current version took that no dry run passed is still unproven.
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
			c.say("the recall part's dry run of the version stopped at setup, not ready (%s): neither a pass nor a failure; post its E line (%s) for the check's owner; the version waits for a dry run on a head that carries the pass indexes",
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

// readRecallOnlyProof reads file, the dry-run-check.json of the dry run's recall part alone, the one
// record -recall-version-dry-run takes.
func readRecallOnlyProof(file string) (campaignCheckProof, error) {
	proof, _, err := readStepFile[campaignCheckProof](file, "dry-run check", "a dry run's dry-run-check.json", false)
	if err == nil && !proof.RecallOnly {
		err = fmt.Errorf("%s is not the record of the dry run's recall part alone (-dry-run -recall-only)", file)
	}
	return proof, err
}

// proveVersion takes proof, the recall part's dry run that passed, as the proof of version v, kept
// beside v's files: v runs from then on.
func (c *campaign) proveVersion(v *campaignRecallVersion, proof campaignCheckProof) error {
	if err := checkProof(proof, c.st.Config.RecallTestPackage != "", v); err != nil {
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

// proveWaiting takes file, the dry-run-check.json of the recall part's dry run alone, for the latest
// version that waits for one and has the files it ran. One that passed lets the version run, each
// copy whose check its fix set aside having its record back, which the fix's check replaces by a
// named fix's route. One that refused an input the campaign passed is the campaign's fault, for the
// architect: nothing changes, the version waiting for a dry run with the input corrected. Any other
// that did not pass goes to the check's owner as an invalid check does: the version never runs, and
// the copy's record is invalid again, held, its dump counting toward the two-dumps stop.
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
		c.say("the recall part's dry run of the check version %s stopped at setup, not ready (%s), on a head without the pass indexes: neither a pass nor a failure; post its E line (%s) for the check's owner; the version waits for a dry run on a head that carries them",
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

// awaitDryRun sets aside copy cp's record on dump d while the fix named for it waits for its
// version's dry run: the record again, marked awaiting_dry_run, which shapes-report holds nothing on
// and counts toward no stop, and the copy's runs decided again on it.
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

// laterSteps is the planned time of run r's steps after its pause: its headroom steps where it takes
// them, each a warm-up and -headroom-duration, and step 4's least, its judged line's 60 minutes and
// each later prewarm step's -prewarm-duration. Step 4 past 60 minutes ends where the instance's life
// runs short, so it is planned at no more.
func (c *campaign) laterSteps(shape tableShape, r campaignPlannedRun) time.Duration {
	cfg := c.st.Config
	var d time.Duration
	if r.Kind.firstSteps() && r.Steps == nil && r.Headroom {
		d += time.Duration(len(cfg.Headroom)) * time.Duration(cfg.Warmup+cfg.HeadroomDuration)
	}
	if p := c.prewarmPlan(shape, r); len(p.items) > 0 {
		d += time.Hour + time.Duration(len(p.items)-1)*time.Duration(cfg.PrewarmDuration)
	}
	return d
}

// checkLife is what run r's instance leaves its copy's recall check, an attempt and a rerun: the
// sweeper's delete_after less campaignLifeMargin, less the clone and patch, a data cache's warm-up,
// the warm-up and the measured window before the pause, and the later steps. Step 1's wait for the
// meaning graphs is left out: a run is made whatever its planned prewarm, and a rerun's bound is
// read from what the instance's life leaves when it comes.
func (c *campaign) checkLife(shape tableShape, r campaignPlannedRun) time.Duration {
	cfg := c.st.Config
	life := campaignDeleteAfter - campaignLifeMargin - time.Duration(cfg.Clone+cfg.Warmup+cfg.Window) - c.laterSteps(shape, r)
	if shape.DataCacheGB > 0 {
		life -= max(0, 2*time.Hour-time.Duration(cfg.Warmup))
	}
	return life
}

// rerunBound is the Job bound of a rerun of the check on host's instance: after an attempt cut at
// its bound, what the instance's life leaves after the host's later steps, so a check longer than
// its given time can end; after any other end with no result, the bound again. Neither runs past
// the host's pause less campaignRecallStart.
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

// recallEnded takes up an ended recall Job once its files are read, by recall.json's outcome: a pass
// or a miss is the copy's check, and so is an outcome that holds the copy's runs (control_never_falls
// for the architect, invalid with its output for the check's owner, run again only for the owner's
// fix, -recall-fix); a check with no result, or no recall.json, runs once more on its host's instance
// while the host is still paused after its measured step, before its next step, given rerunBound,
// and otherwise waits for the next host, its record kept for where none is left. In the dry run a
// check with no result, or one whose readings walked a slice without its graph or read a graph not
// built as specified, fails the dry run.
func (c *campaign) recallEnded(ctx context.Context, j *campaignJob) (*campaignJob, error) {
	d := c.st.Dumps[j.Dump-1]
	cp := d.Copies[slices.IndexFunc(d.Copies, func(cp *campaignCopy) bool { return cp.Key == j.Copy })]
	rc := cp.Recall
	a := rc.Attempts[len(rc.Attempts)-1]
	if a.Job != j.Name || a.Failure != "" || (rc.File != "" && a.Fix == "") {
		return nil, nil
	}
	rec, found, err := readStepFile[map[string]json.RawMessage](filepath.Join(j.Dir, campaignRecallFile), "recall check", "a recall record", true)
	if err != nil {
		found = false
	}
	var outcome, notReady string
	if found {
		_ = json.Unmarshal(rec["outcome"], &outcome)
		_ = json.Unmarshal(rec["not_ready"], &notReady)
	}
	held := (shapeRecall{Outcome: outcome}).held()
	setup := c.st.Config.DryRun && outcome == shapeRecallSetupStop
	record := ""
	v := c.versionOf(a.Version)
	if found {
		// Each value's source: the server build's, or in the dry run a stand-in for one it does not map.
		sources := map[string]string{}
		for name := range rc.Depths {
			_, head := d.Depths[name]
			sources[name] = map[bool]string{true: "head", false: "stand-in"}[head]
		}
		// The version that ran, by the hash of its files and the commit they came from, beside
		// recall.json's hash of what cluster.sh ran, and the fix it ran for.
		fields := map[string]any{"server_commit": rc.ServerCommit, "depths": rc.Depths, "depths_source": sources,
			"check_version": v.Hash, "check_commit": v.Commit}
		if a.Fix != "" {
			fields["fix"] = a.Fix
		}
		if outcome != shapeRecallPass && outcome != shapeRecallMiss && !held && !setup {
			fields["outcome"] = shapeRecallNoResult
		}
		for field, v := range fields {
			if rec[field], err = json.Marshal(v); err != nil {
				return nil, err
			}
		}
		record = filepath.Join(j.Dir, "recall-record.json")
		if err := writeIndentedJSON(record, rec); err != nil {
			return nil, err
		}
	}
	if c.st.Config.DryRun {
		why := ""
		if !setup {
			why = dryRunCheckFault(rec, found)
		}
		proof := campaignCheckProof{Version: v.Files, Inputs: checkInputNames(j.Args), RecallTime: v.Time, Record: record, RecallOnly: c.st.Config.RecallOnly,
			Failure: why, InputFault: inputFault(rec, j.Args)}
		if setup {
			proof.SetupStop = cmp.Or(notReady, "a setup stop with no not_ready")
		}
		// The recall part's record is kept whether or not its check passed: the campaign that waits
		// on it sends one that did not to the check's owner.
		if why == "" || c.st.Config.RecallOnly {
			if err := writeIndentedJSON(c.path(campaignDryRunCheckFile), proof); err != nil {
				return nil, err
			}
		}
		if setup {
			c.say("dump %d: the dry run's recall check of the copy %s stopped at setup, not ready (%s), on a head without the pass indexes: neither a pass nor a failure; post its E line (post in %s) for the check's owner; the version waits for a dry run on a head that carries them",
				j.Dump, cp.Key, proof.SetupStop, record)
			return nil, fmt.Errorf("the dry run's recall check of the copy %s on %s (Job %s) stopped at setup, not ready (%s): it proves no version", cp.Key, a.Instance, j.Name, proof.SetupStop)
		}
		if why != "" {
			return nil, fmt.Errorf("the dry run's recall check of the copy %s on %s (Job %s) %s", cp.Key, a.Instance, j.Name, why)
		}
		c.say("dump %d: the dry run's recall check of the copy %s ended %s with the inputs %s (the source of each value in %s); %s records the check's version for the campaigns that start with it",
			j.Dump, cp.Key, outcome, strings.Join(proof.Inputs, ", "), record, c.path(campaignDryRunCheckFile))
	}
	if a.Fix != "" && (outcome == shapeRecallPass || outcome == shapeRecallMiss || held) {
		c.redecide(d, cp)
	}
	switch {
	case outcome == shapeRecallPass || outcome == shapeRecallMiss:
		passed := outcome == shapeRecallPass
		rc.File, rc.Passed, rc.Held = record, &passed, ""
		c.say("dump %d: the copy %s's recall check on %s %s on server commit %s", j.Dump, cp.Key, a.Instance,
			map[bool]string{true: "passed", false: "MISSED"}[passed], rc.ServerCommit)
		return nil, c.save()
	case outcome == shapeRecallInvalid:
		rc.File, rc.Passed, rc.Held = record, nil, outcome
		c.say("dump %d: the copy %s's recall check on %s was invalid, which holds the copy's runs: post its output (post in %s) for the check's owner; it runs again on %s, while that instance lives, once -resume -recall-fix %s@%s=REFERENCE names the owner's fix",
			j.Dump, cp.Key, a.Instance, record, a.Instance, cp.Instance, stampUTC(d.Snapshot))
		return nil, c.save()
	case held:
		rc.File, rc.Passed, rc.Held = record, nil, outcome
		c.say("dump %d: the copy %s's recall check on %s ended %s, which holds the copy's runs for the architect, with no rerun and no raise until -resume brings the decision, -recall-decision %s@%s=pass:REFERENCE or miss:REFERENCE, or a fix, -recall-fix",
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

// dryRunCheckFault is why the dry run's recall record rec fails it, "" where it does not: no
// record, or no result (a non-zero exit, no V line, a cut Job, an M line or depths other than those
// passed), or a K line that walked a slice without its graph or read one built otherwise than
// specified. On the seed the verdict itself is invalid or no_proof, which fails nothing.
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

// loseHosts ends each recall check of dump d's copies that waits for a host while a run of the copy
// waits on it for its verdict and no run of the copy at the head's build is left to pause after its
// measured step, nor kept for the check while its version waits for its dry run (WaitHost): the last
// record with no result is the check's, else the host is lost; either way the copy's runs on the
// dump go to the next dump. In the dry run, whose verdicts wait on no check, a copy whose runs at the
// head's build leave its check no host fails the dry run.
func (c *campaign) loseHosts(d *campaignDump) error {
	for _, cp := range d.Copies {
		if cp.Recall == nil || !c.waitsForHost(d, cp) || cp.Recall.WaitHost != "" {
			continue
		}
		waiting, left, runs := false, false, false
		for _, j := range c.st.Jobs {
			if serving, _ := c.copyOf(d, j.Shape); j.Role != campaignRoleShape || j.Dump != d.Index || j.Kind == shapeKindControl || serving != cp {
				continue
			}
			runs = true
			if j.State == jobQueued || j.State == jobCreating || (j.State == jobRunning && !j.Resumed && slices.Contains(j.Args, "--pause-after-measured") && !hosted(cp.Recall, j)) {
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
			return fmt.Errorf("the dry run's recall check of dump %d's copy %s did not run: no run of the copy at the head's build is left to host it", d.Index, cp.Key)
		}
		rc := cp.Recall
		// A second no result waits, as invalid does, for the owner's fix on its last host's kept
		// instance while that instance's life holds a full bound; only then do the runs move.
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

// waitHostRecalls runs each check that waited for its version's dry run on its WaitHost's kept
// instance once the dry run passed and that run ended its last step, with a full attempt's bound. A
// run whose instance is no longer kept for it, or whose life no longer holds that bound, hosts it no
// more: the next run of the copy to pause after its measured step does, and with none left the
// copy's runs go to the next dump (loseHosts).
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

// fixRecalls runs, once each, every check owner's fix of an invalid check (-recall-fix) once the
// host that ran it has ended its last step, never in its measured hour or a restart window: the
// check again on the instance the host kept, with a full attempt's bound while the instance's life
// holds it (holdsBound). A fix named once it no longer does goes to the next run of the copy at the
// head's build on the dump to end its step 2 (FixWaits), and with no such run left the copy's runs
// go to the next dump. A fix runs once, on the first attempt that carries it (namedFix), and none
// runs while the check's version waits for its dry run.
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

// holdsBound is whether host's instance's life, less campaignLifeMargin, still holds a full attempt.
func (c *campaign) holdsBound(host *campaignJob) bool {
	deleteAfter, err := time.Parse(time.RFC3339, argAfterFlag(host.Args, "--delete-after"))
	return err == nil && !deleteAfter.Add(-campaignLifeMargin).Before(c.now().Add(c.recallBound()+c.readyMax()))
}

// hostLeft is whether a run of copy cp at the head's build on dump d is still to end its step 2 and
// may host its check: one not made yet, or one running that pauses after its measured step and has
// hosted none of the check's attempts.
func (c *campaign) hostLeft(d *campaignDump, cp *campaignCopy) bool {
	return slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		serving, _ := c.copyOf(d, j.Shape)
		return j.Role == campaignRoleShape && j.Dump == d.Index && j.Kind != shapeKindControl && serving == cp &&
			(j.State == jobQueued || j.State == jobCreating || (j.State == jobRunning && !j.Resumed && slices.Contains(j.Args, "--pause-after-measured") && !hosted(cp.Recall, j)))
	})
}

// namedFix is the last fix the check owner named for copy cp's check, "" for none: every attempt
// runs with the fix named by then.
func (c *campaign) namedFix(cp *campaignCopy) string {
	fix := ""
	for _, v := range c.st.RecallFixes {
		if _, named, ref, err := c.recallFixOf(v); err == nil && named == cp {
			fix = ref
		}
	}
	return fix
}

// cutForFixes ends step 4 of each host whose copy's check waits for a fix named and not yet run, once
// a later end would leave the fix less than a full attempt's bound after step 5 within the instance's
// life, through the step's fix-room file, so the run posts that cause; campaignRecallStart covers
// step 5's end and the polls before the fix starts.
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
		if err != nil || host.State != jobRunning || host.Yielded != "" || c.now().Before(deleteAfter.Add(-campaignLifeMargin-c.recallBound()-c.readyMax()-campaignRecallStart)) {
			continue
		}
		step, err := c.kube.FixRoom(ctx, host.Name)
		if err != nil || step == "" {
			return err
		}
		host.Yielded = step
		c.say("the run %s's step %s ends at its next read of its fix-room file, and its later steps are skipped: the fix %s of its copy's check needs a full bound of its instance's life after step 5", host.Name, step, ref)
		if err := c.save(); err != nil {
			return err
		}
	}
	return nil
}

// campaignRecallInputFault is the hold of a check that exited 3 naming an input the campaign passed:
// the campaign's fault, posted for the architect, run again by a fix's route once -resume corrects it.
const campaignRecallInputFault = "campaign_input"

// waitsForFix is whether the check rc holds its copy's runs until an input -resume brings, its last
// host's instance kept for the fix's rerun: invalid and a second no result wait for the check owner's
// fix, control_never_falls for its architect's decision or a fix, and campaign_input for the
// campaign's corrected input.
func waitsForFix(rc *campaignCopyRecall) bool {
	return slices.Contains([]string{shapeRecallInvalid, shapeRecallNoResult, shapeRecallControlNeverFalls, campaignRecallInputFault}, rc.Held)
}

// lastHosted is the check rc's last attempt that a host ran, nil where none did.
func lastHosted(rc *campaignCopyRecall) *campaignRecallAttempt {
	for _, a := range slices.Backward(rc.Attempts) {
		if a.Job != "" {
			return a
		}
	}
	return nil
}

// deleteName is the name of the Job that deletes the instance run j kept.
func (c *campaign) deleteName(j *campaignJob) string {
	return c.followName(j.Name, "del")
}

// releaseInstances deletes, each with a Job of cluster.sh instance delete, the instance a run kept for
// its copy's check once the run's Job ended, unless a fix of that check may still run on it
// (keptForFix); the deployment's sweeper deletes one kept past its life.
func (c *campaign) releaseInstances(ctx context.Context) ([]*campaignJob, error) {
	var made []*campaignJob
	for _, j := range slices.Clone(c.st.Jobs) {
		if j.Role != campaignRoleShape || !j.Fetched || !slices.Contains(j.Args, "--keep-instance") || c.job(c.deleteName(j)) != nil || c.keptForFix(j) {
			continue
		}
		// A run that ended before its clone was made kept none.
		inst, err := readCampaignInstance(j.Dir)
		if err != nil {
			continue
		}
		args := append(append([]string{"instance", "--namespace", c.st.Config.Namespace}, c.scratchToolArgs()...), "delete", inst.Name)
		del, err := c.record(&campaignJob{Name: c.deleteName(j), Role: campaignRoleDelete, Dump: j.Dump, Copy: inst.Name, Host: j.Name, Dir: c.path("runs", c.deleteName(j)), Args: args})
		if err != nil {
			return nil, err
		}
		c.say("dump %d: the run %s kept its instance %s for its copy's check, which no fix runs on now: it is deleted", j.Dump, j.Name, inst.Name)
		if err := c.create(ctx, del); err != nil {
			return nil, err
		}
		made = append(made, del)
	}
	return made, nil
}

// keptForFix is whether run j's kept instance waits for its copy's check: j ran the check's last
// hosted attempt, and that attempt still runs on it, or, with no fix's rerun on it ended, the check
// waits for a fix (waitsForFix) or had no result and waits for its next host, which may leave it
// waiting for one, or j is the run the check waits on for its version's dry run (WaitHost), while
// the instance's life still holds a full attempt's bound.
func (c *campaign) keptForFix(j *campaignJob) bool {
	d := c.st.Dumps[j.Dump-1]
	cp, _ := c.copyOf(d, j.Shape)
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

// recallFixOf is the dump, the copy and the fix's reference -recall-fix v names: COPY@SNAPSHOT=REFERENCE,
// the copy as its instance names it and its dump's snapshot, of a check the campaign ran.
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

// fixedCopy is the dump, the copy and the reference of the fix -recall-fix v names, refused where
// the copy's check neither holds its runs for a fix nor waits for a host.
func (c *campaign) fixedCopy(v string) (*campaignDump, *campaignCopy, string, error) {
	d, cp, ref, err := c.recallFixOf(v)
	if err == nil && !waitsForFix(cp.Recall) && !c.waitsForHost(d, cp) {
		err = fmt.Errorf("-recall-fix %q names the copy %s, whose recall check neither holds its runs for a fix nor waits for a host", v, cp.Instance)
	}
	return d, cp, ref, err
}

// fixVersion takes the check version f gives as the fix v's, which every attempt runs from then on,
// the fix's own first. A Go test whose own files do not build at the runs' server commit is a
// server-code fix, refused here. A version that takes an input no dry run passed waits for that
// dry run: the fixed copy's record is set aside meanwhile, holding nothing and counting toward no
// stop.
func (c *campaign) fixVersion(ctx context.Context, v string, f campaignVersionFlags) error {
	d, cp, _, err := c.recallFixOf(v)
	if err != nil {
		return err
	}
	cur := c.version()
	next, err := c.nextVersion(ctx, f, "")
	if err != nil || next == nil {
		return err
	}
	if c.st.Config.RecallTestPackage != "" && next.Hash != cur.Hash {
		if _, err := c.recallBinary(ctx, d.ServerCommit, next); err != nil {
			return fmt.Errorf("-recall-fix %s: the fixed test's own files from %s do not build at the runs' server commit %s, so it is a server-code fix: give the fix beside -server-commit, -base-commit and -dispatch-image: %w",
				v, next.Commit, d.ServerCommit, err)
		}
	}
	next.Fix = v
	c.st.RecallVersions = append(c.st.RecallVersions, next)
	if len(next.Constants) > len(cur.Constants) {
		if _, _, d.Depths, err = c.meaningAt(ctx, d.ServerCommit); err != nil {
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

// serverFix takes up the fix v as a server-code fix: a new head, its server commit, base and image
// from the next dump on, with the check version its commit carries and f's. The fixed copy's runs
// leave their hold and go to the next dump, counting toward no stop, and the dump ends: every run
// goes again at the new commit, as after a raise.
func (c *campaign) serverFix(ctx context.Context, v, server, base, image string, f campaignVersionFlags) error {
	d, cp, ref, err := c.fixedCopy(v)
	if err != nil {
		return err
	}
	if err := c.newHead(ctx, d, server, base, image, ref); err != nil {
		return err
	}
	if err := c.headVersion(ctx, f, v, server); err != nil {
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

// headVersion takes the check version a new head's commit, server, carries, with f's, as the fix v's
// where the head is a server-code fix ("" for a raise). One that takes an input no dry run passed
// waits for that dry run as a fix's version does: no attempt runs until it passes.
func (c *campaign) headVersion(ctx context.Context, f campaignVersionFlags, v, server string) error {
	next, err := c.nextVersion(ctx, f, server)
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

// redecide hands the judged runs of copy cp on dump d to the decision again, which takes their copy's
// new recall record.
func (c *campaign) redecide(d *campaignDump, cp *campaignCopy) {
	for _, j := range c.st.Jobs {
		if serving, _ := c.copyOf(d, j.Shape); j.Role == campaignRoleShape && j.Dump == d.Index && j.Judged && j.Kind != shapeKindControl && serving == cp {
			j.Decided = false
		}
	}
}

// waitsFor says what each of dump d's copies whose check holds its runs waits for, and the -resume
// flag that brings it.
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

// decideRecall applies the check owner's architect's decision, pass:REFERENCE or miss:REFERENCE, on
// copy cp's check on dump d that had no proof: its record again with that outcome, decided_by the
// reference and ended now, so it is the copy's latest record there, and the copy's runs decided
// again by it.
func (c *campaign) decideRecall(d *campaignDump, cp *campaignCopy, decision string) error {
	outcome, ref, ok := strings.Cut(decision, ":")
	rc := cp.Recall
	switch {
	case !ok || (outcome != shapeRecallPass && outcome != shapeRecallMiss) || strings.TrimSpace(ref) == "":
		return fmt.Errorf("the decision %q on the copy %s is not pass:REFERENCE or miss:REFERENCE", decision, cp.Instance)
	case rc.Held != shapeRecallControlNeverFalls:
		return fmt.Errorf("the copy %s's check on dump %d holds no no_proof to decide", cp.Instance, d.Index)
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
	rc.File, rc.Passed, rc.Held = out, &passed, ""
	c.redecide(d, cp)
	c.say("dump %d: the copy %s's check that had no proof is decided %s by %s", d.Index, cp.Key, outcome, ref)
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

// create makes a Job recorded as creating, unless the namespace holds it already: a campaign taken
// up after a crash between the record and the create makes it, and one taken up after the create
// finds it.
func (c *campaign) create(ctx context.Context, j *campaignJob) error {
	s, err := c.kube.Status(ctx, j.Name)
	if err != nil {
		return err
	}
	if s.State == jobAbsent {
		if err := c.kube.Create(ctx, j.Name, j.Args); err != nil {
			return fmt.Errorf("creating the Job %s (%s): %w", j.Name, j.what(), err)
		}
		c.say("created the Job %s: %s", j.Name, j.what())
	} else {
		c.say("found the Job %s (%s) %s in the namespace, and follows it", j.Name, j.what(), s.State)
	}
	j.State = jobRunning
	return c.save()
}

// campaignLastFile is the file a Job of each role writes to its log last, so its files are all
// read once it is.
var campaignLastFile = map[string]string{campaignRolePrepare: "prepare.json", campaignRoleDerive: "derive.json", campaignRoleShape: shapeRunRecordFile,
	campaignRoleRecall: campaignRecallFile}

// campaignRecallFile is cluster.sh recall's record of a recall check.
const campaignRecallFile = "recall.json"

// fetch reads an ended Job's files from its log. A succeeded Job's are read again on each poll until
// its last file has come, for at most campaignFetchReads polls; a failed Job's, and a recall Job's,
// once, keeping what came: a recall Job with no recall.json gave no result, and a shape run's
// measured step's files come where it ended after that step.
func (c *campaign) fetch(ctx context.Context, j *campaignJob) error {
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	err := c.kube.Fetch(ctx, j.Name, j.CreatedAt.Add(-time.Minute), c.now(), j.Dir)
	_, statErr := os.Stat(filepath.Join(j.Dir, campaignLastFile[j.Role]))
	j.Reads++
	switch {
	case j.State == jobFailed || j.Role == campaignRoleRecall || j.Role == campaignRoleDelete:
		j.Fetched = true
		if err != nil {
			j.Failure += "; its files: " + err.Error()
		}
		if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err == nil && j.Role == campaignRoleShape {
			j.Measured = true
		}
	case err == nil && statErr == nil:
		j.Fetched = true
		if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err == nil && j.Role == campaignRoleShape {
			j.Measured = true
		}
	case j.Reads >= campaignFetchReads:
		return fmt.Errorf("the Job %s (%s) ended, and after %d reads of its log its files are not whole (%v; %s: %v): read them with loadgen job-files-fetch and take the campaign up with -resume",
			j.Name, j.what(), j.Reads, err, campaignLastFile[j.Role], statErr)
	}
	return c.save()
}

// campaignMeasuredFile is run.json as of a shape run's measured step, which cluster.sh ships last
// of that step's files while the run's later steps go on.
const campaignMeasuredFile = "run-measured.json"

// measure reads a running run's files from its log once more, until its measured step's have come,
// so its verdict need not wait for its later steps.
func (c *campaign) measure(ctx context.Context, j *campaignJob) error {
	if err := os.MkdirAll(j.Dir, 0o755); err != nil {
		return err
	}
	// A log still written may hold a file not yet whole, which a later read takes; one that never
	// comes whole is read once the Job ended, and refused there.
	_ = c.kube.Fetch(ctx, j.Name, j.CreatedAt.Add(-time.Minute), c.now(), j.Dir)
	if _, err := os.Stat(filepath.Join(j.Dir, campaignMeasuredFile)); err != nil {
		return nil
	}
	j.Measured = true
	c.say("the run %s (%s) ended its measured step; its later steps go on", j.Name, j.what())
	return c.save()
}

// verdictReady is whether run j's verdict can be taken: its measured step ended and its copy's recall
// check is done, given up for want of a host, or not run (the base's control, which serves main's
// build, waits for none, and in the dry run no verdict waits on a check); a run whose Job ended
// before its measured step, once its files are read.
func (c *campaign) verdictReady(j *campaignJob) bool {
	switch {
	case !j.Fetched && !j.Measured:
		return false
	case !j.Measured || j.Kind == shapeKindControl || c.st.Config.DryRun:
		return true
	}
	d := c.st.Dumps[j.Dump-1]
	serving, _ := c.copyOf(d, j.Shape)
	rc := c.recallOf(d, serving)
	return rc.NotRun != "" || rc.File != "" || rc.HostLost != ""
}

// finishJobs follows every Job made and not yet read to its end: the runs in their later steps, a
// recall check, the copies still under way, and a fix's rerun -resume named after the campaign's
// runs ended, on a host's kept instance; with none, drive's one poll finds nothing to follow.
func (c *campaign) finishJobs(ctx context.Context) error {
	jobs := slices.DeleteFunc(slices.Clone(c.st.Jobs), func(j *campaignJob) bool { return j.Fetched || j.State == jobQueued || j.State == jobLate })
	return c.drive(ctx, jobs, 0, nil)
}

// record records a Job as creating, before it is made.
func (c *campaign) record(j *campaignJob) (*campaignJob, error) {
	j.State, j.CreatedAt = jobCreating, c.now()
	c.st.Jobs = append(c.st.Jobs, j)
	return j, c.save()
}

// pausesForCheck is whether a run of kind on copy cp pauses after its measured step: a run at the
// head's build does while the copy's check on dump d has not run, so the first to pause can host it
// before its next step, and while the check waits for a fix, which a fix that the last host's life no
// longer holds may then run on it; the base's control serves another build, so it never hosts.
func (c *campaign) pausesForCheck(d *campaignDump, cp *campaignCopy, kind shapeRunKind) bool {
	rc := c.recallOf(d, cp)
	return kind != shapeKindControl && rc.NotRun == "" && rc.HostLost == "" && (rc.File == "" || rc.FixWaits != "" || waitsForFix(rc))
}

// recallOf is the copy's recall check on dump d, at the depths it runs at, begun where the copy has
// none: with neither -recall-command nor -recall-test-package it says the check does not run.
func (c *campaign) recallOf(d *campaignDump, cp *campaignCopy) *campaignCopyRecall {
	if cp.Recall == nil {
		cp.Recall = &campaignCopyRecall{ServerCommit: d.ServerCommit, Depths: c.checkValues(d)}
		if c.st.Config.RecallCommand == "" && c.st.Config.RecallTestPackage == "" {
			cp.Recall.NotRun = "no recall check given: the check did not run"
		}
	}
	return cp.Recall
}

// waitsForHost is whether the copy's recall check needs a run to host it: it is to run, has no
// outcome, and no attempt is under way.
func (c *campaign) waitsForHost(d *campaignDump, cp *campaignCopy) bool {
	rc := c.recallOf(d, cp)
	last := len(rc.Attempts) - 1
	return rc.NotRun == "" && rc.HostLost == "" && ((rc.File == "" && (last < 0 || rc.Attempts[last].Failure != "")) ||
		(rc.FixWaits != "" && (rc.Attempts[last].Failure != "" || c.job(rc.Attempts[last].Job).Fetched)))
}

// recallMisses names each copy of dump d whose recall check missed.
func (c *campaign) recallMisses(d *campaignDump) []string {
	var missed []string
	for _, cp := range d.Copies {
		if rc := cp.Recall; rc != nil && rc.Passed != nil && !*rc.Passed {
			missed = append(missed, "copy "+cp.Key)
		}
	}
	return missed
}

// followName is the name of a recall Job on the host run's instance, suffix its attempt.
// run-job's own names hold at most 30 characters, so a short hash stands for the host, whose full
// name the Job's record keeps.
func (c *campaign) followName(host, suffix string) string {
	sum := sha256.Sum256([]byte(host))
	return c.st.ID + "-" + hex.EncodeToString(sum[:4]) + "-" + suffix
}

// instancesAfter lists, once the campaign has ended, the Cloud SQL instances whose name starts with
// the scratch prefix, as the pod's own identity reads them, into instances-after.json.
func (c *campaign) instancesAfter(ctx context.Context) error {
	items, err := c.tools.ListInstances(ctx, c.st.Config.Project, c.st.Config.InstancePrefix)
	if err != nil {
		return fmt.Errorf("listing the scratch instances after the campaign: %w", err)
	}
	names := []string{}
	for _, item := range items {
		var inst struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &inst); err != nil {
			return fmt.Errorf("an instance the Admin API listed: %w", err)
		}
		names = append(names, inst.Name)
	}
	out := c.path("instances-after.json")
	if err := writeIndentedJSON(out, map[string]any{"listed_at": c.now(), "prefix": c.st.Config.InstancePrefix, "names": names, "instances": items}); err != nil {
		return err
	}
	c.st.InstancesAfter = out
	c.say("after the campaign, %d instances start with %s: %s", len(names), c.st.Config.InstancePrefix, cmp.Or(strings.Join(names, ", "), "none"))
	return c.save()
}

// stepMemory reads the copy's instance's highest memory use over each step its record times.
func (c *campaign) stepMemory(ctx context.Context, j *campaignJob, cp *campaignCopy) error {
	rec, _, err := readStepFile[struct {
		Steps []struct {
			Step      string    `json:"step"`
			StartedAt time.Time `json:"started_at"`
			EndedAt   time.Time `json:"ended_at"`
		} `json:"steps"`
	}](filepath.Join(j.Dir, campaignLastFile[j.Role]), "copy record", "a copy's record", false)
	if err != nil {
		return err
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
	return c.save()
}

// dumpStart is whether no decision was made on dump d yet.
func (c *campaign) dumpStart(d *campaignDump) bool {
	return !slices.ContainsFunc(c.st.Decisions, func(x campaignDecision) bool { return x.Dump == d.Index })
}

// settles is whether shape run j comes to a decision now: its verdict can be taken, its Job ended
// with none, or it was never made, late.
func (c *campaign) settles(j *campaignJob) bool {
	return j.Role == campaignRoleShape && !j.Decided && (j.State == jobLate || (j.State == jobFailed && j.Fetched && !j.Measured) || c.verdictReady(j))
}

// advance follows every Job under way until a run settles, judges each run that did, and asks
// shapes-report and the decision what follows at once, the other runs going on: no run waits for
// another's verdict. With no run left to settle, the decision ends the dump or the campaign.
func (c *campaign) advance(ctx context.Context, d *campaignDump) error {
	var jobs []*campaignJob
	var under []campaignPlannedRun
	for _, j := range c.st.Jobs {
		if !j.Fetched && j.State != jobLate {
			jobs = append(jobs, j)
		}
		if j.Role == campaignRoleShape && (j.State == jobQueued || j.State == jobCreating || j.State == jobRunning) {
			under = append(under, campaignPlannedRun{Fleet: j.Fleet})
		}
	}
	if err := c.drive(ctx, jobs, c.places(under), func() bool { return slices.ContainsFunc(c.st.Jobs, c.settles) }); err != nil || c.st.Outcome != nil {
		return err
	}
	settled := false
	for _, j := range c.st.Jobs {
		if !c.settles(j) {
			continue
		}
		if (j.Measured || j.State == jobSucceeded) && !j.Judged {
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
		j.Decided, settled = true, true
		if err := c.save(); err != nil {
			return err
		}
	}
	if settled {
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
		if err := c.writeResults(); err != nil {
			return err
		}
	}
	return c.nextWave(ctx, d)
}

// campaignHubStoreFile is cluster.sh's record of a run's hub store as of its measured step, and
// campaignHubGrowthFile the dry run's post of the growth its runs measured.
const (
	campaignHubStoreFile  = "hub-store.json"
	campaignHubGrowthFile = "hub-growth.json"
)

// check refuses a hub store record that gives a stream no growth, or gives no stream.
func (h campaignHubFile) check(file string) error {
	if len(h.Streams) == 0 {
		return fmt.Errorf("%s gives no stream's growth", file)
	}
	for _, s := range h.Streams {
		if s.GrowthBytesPerHour == nil || *s.GrowthBytesPerHour < 0 || s.Stream == "" {
			return fmt.Errorf("%s gives the stream %q no growth_bytes_per_hour of 0 or more", file, s.Stream)
		}
	}
	return nil
}

// postGrowth keeps, in the dry run, the hub store's growth by stream that run j's measured step
// measured at the ten-times rate, where it replayed: each stream's largest growth an hour of the dry
// run's runs, with its limit and discard policy, and the hub's max_file_store, in hub-growth.json,
// which the campaign takes as -hub-growth. A run that replayed with no such measure fails the dry run.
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
		err = hub.check(file)
	}
	if err != nil {
		return fmt.Errorf("the dry run's run %s measured no hub store growth by stream: %w", j.Name, err)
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
		if i < 0 {
			posted.Streams = append(posted.Streams, s)
		} else if *s.GrowthBytesPerHour >= *posted.Streams[i].GrowthBytesPerHour {
			posted.Streams[i] = s
		}
		parts = append(parts, fmt.Sprintf("%s %.0f B/h (max_bytes %.0f, discard %s)", s.Stream, *s.GrowthBytesPerHour, s.MaxBytes, s.Discard))
	}
	if err := writeIndentedJSON(out, posted); err != nil {
		return err
	}
	c.say("the dry run's run %s measured the hub store's growth by stream at the ten-times rate: %s; each stream's largest is in %s, the campaign's -hub-growth",
		j.Name, strings.Join(parts, "; "), out)
	return nil
}

// campaignDegradedFile is the dry run's post of each search route's degraded answers by cause,
// which the campaign takes as -degraded-causes.
const campaignDegradedFile = "degraded-causes.json"

// campaignDegraded is each search route's degraded answers by class and by meaning_partial cause,
// each cause's largest share of the route's answers among the dry run's runs.
type campaignDegraded struct {
	Routes []campaignDegradedRoute `json:"routes"`
}

type campaignDegradedRoute struct {
	Route  string                  `json:"route"`
	Causes []campaignDegradedCause `json:"causes"`
}

// campaignDegradedCause is a class's or meaning_partial cause's Count of the Answers its route's p99
// counted in the measured hour of the run Run; Outside names the part outside the shape it comes
// from, and SpendsP99 says whether it alone spends the route's p99 budget.
type campaignDegradedCause struct {
	Cause     string  `json:"cause"`
	Count     int64   `json:"count"`
	Answers   int64   `json:"answers"`
	Share     float64 `json:"share"`
	Run       string  `json:"run"`
	Outside   string  `json:"outside,omitempty"`
	SpendsP99 bool    `json:"spends_p99_budget"`
}

// campaignOutsideCause is the part outside the shape a degraded answer's class or meaning_partial
// cause comes from, "" for one the shape can cause: no embedding within the server's wait, which
// the stub embedder's drawn times decide, and a meaning graph missing or cold, which the harness's
// build and prewarm leave. A busy search's slot is held through its embedding call and through the
// database's walk alike, so a busy answer is the shape's.
func campaignOutsideCause(cause string) string {
	reason, partial, _ := strings.Cut(cause, ".")
	switch {
	case cause == searchClassEmbedderUnavailable:
		return "the stub embedder's timing"
	case searchColdGraph(reason, partial):
		return "the harness"
	}
	return ""
}

// spendsP99 is whether the cause's answers alone spend its route's p99 budget: every degraded
// answer counts above every limit, and the p99 holds only with 99 in 100 answers at or below it.
func (e campaignDegradedCause) spendsP99() bool {
	return e.Count*100 >= e.Answers
}

// posted is e with its share, the part outside the shape it comes from and whether it alone spends
// its route's p99 budget.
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

// check refuses a route or cause with no name, or a count outside its route's answers.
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

// outside are the causes outside the shape whose answers alone spend a search route's p99 budget,
// each of which would fail every shape alike.
func (d campaignDegraded) outside() []string {
	var out []string
	for _, r := range d.Routes {
		for _, e := range r.Causes {
			if campaignOutsideCause(e.Cause) != "" && e.spendsP99() {
				out = append(out, fmt.Sprintf("%s: %s, in the dry run's run %s", r.Route, e, e.Run))
			}
		}
	}
	return out
}

// degradedRoutes are, from the judge's report of run j, each search route's degraded answers by
// class and cause beside the answers its p99 counted; none where no route's p99 was measured.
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

// postDegraded keeps, in the dry run, each search route's degraded answers by class and cause that
// run j's judge reported, each cause's largest share among the dry run's runs, in
// degraded-causes.json, the campaign's -degraded-causes; and says each cause outside the shape that
// alone spends a route's p99 budget, for which a campaign starts no run until the database owner
// rules.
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
	c.say("each search route's largest share of each cause is in %s, the campaign's -degraded-causes", out)
	if spent := posted.outside(); len(spent) > 0 {
		c.say("FOR THE DATABASE OWNER: a campaign starts no run until the database owner rules (-resume -degraded-ruling REFERENCE) on %s", strings.Join(spent, "; "))
	}
	return nil
}

// campaignStep is one step a copy's record times, as prepare.json gives it.
type campaignStep struct {
	Step      string `json:"step"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
}

// readCampaignSteps reads the steps a copy's record times, refusing a record that times none or a
// step with no name or no RFC 3339 start and end.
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

// campaignWindowQuestion is a question for the window's ruling on the held shape Shape, asked on
// dump Dump, posted with its basis: each step's start and end of the dry run's copy at multiple 1
// and of a copy at ten times, each beside the record it came from.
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

// askWindow posts question for the window's ruling on the held shape, asked on dump d, beside its
// basis: the dry run's steps at multiple 1 (the dry run's own prepared copy's, in the dry run), and at
// ten times -ten-times-steps' record's, else the latest prepared copy's up to d.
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

// judge runs the issue pod's reads of a run that ended or ended its measured step: judge -job where
// the run replayed (its judge-input.json came), held to its shape's disk limits and, on the head's
// build, given the named changes; neighbour-cpu where its neighbour load ran; and shape-price of its
// instance at the shape's disk; then it completes the run's record.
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
	from, to := stampUTC(j.CreatedAt.Add(-time.Minute)), stampUTC(c.now())
	if _, err := os.Stat(filepath.Join(j.Dir, judgeInputFile)); err == nil {
		vcpus, ok := tierVCPUs(inst.Tier)
		if !ok {
			return fmt.Errorf("the run %s's instance %s is on tier %q, whose vCPUs the campaign cannot read", j.Name, inst.Name, inst.Tier)
		}
		number := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
		args := []string{"judge", "-step", j.Dir, "-job", j.Name, "-namespace", cfg.Namespace, "-project", cfg.Project, "-run", j.Name,
			"-instance", inst.Name, "-vcpus", strconv.Itoa(vcpus), "-from", from, "-to", to,
			"-read-limit-iops", number(shape.ReadLimitIOPS), "-read-limit-mibps", number(shape.ReadLimitMiBps),
			"-write-limit-iops", number(shape.WriteLimitIOPS), "-write-limit-mibps", number(shape.WriteLimitMiBps)}
		if cfg.Floors == floorsTenfold {
			args = append(args, "-floors", floorsTenfold)
		}
		// The base's build carries none of the head's changes.
		if j.Kind != shapeKindControl {
			args = append(args, "-named-changes", cfg.NamedChanges)
		}
		code, err := c.tools.Loadgen(ctx, args)
		if err != nil {
			return fmt.Errorf("judge -job %s: %w", j.Name, err)
		}
		// The judge's 1 and 2 are its verdict on a run it judged.
		if code != 0 && code != 1 && code != 2 {
			return fmt.Errorf("judge -job %s exited %d, judging nothing", j.Name, code)
		}
	}
	if _, err := os.Stat(filepath.Join(j.Dir, shapeNeighbourFile)); err == nil {
		code, err := c.tools.Loadgen(ctx, []string{"neighbour-cpu", "-neighbour", filepath.Join(j.Dir, shapeNeighbourFile), "-project", cfg.Project,
			"-instance", inst.Name, "-out", filepath.Join(j.Dir, neighbourCPUFileName)})
		if err := commandFailed("neighbour-cpu of "+j.Name, code, err); err != nil {
			return err
		}
	}
	code, err := c.tools.Loadgen(ctx, append([]string{"shape-price", "-catalog", c.st.Catalog.File, "-instance", filepath.Join(j.Dir, shapeInstanceFile)},
		append(c.priceReadings(j.Dir, shape), "-out", filepath.Join(j.Dir, shapePriceFile))...))
	if err := commandFailed("shape-price of "+j.Name, code, err); err != nil {
		return err
	}
	return c.recordRun(j)
}

// priceReadings are shape-price's flags of a run's readings: -disk-gb, the judge's disk at ten
// times (the shape's storage_gb where the run replayed nothing), and on Hyperdisk Balanced
// -peak-iops and -peak-mibps, the sums of its highest minutes of reads and of writes, which share
// one budget there.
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

// recordRun completes the run's run.json with each record field it does not hold: the server
// build's and the harness's commits, from the judge's report, the fleet the run served with, the
// prewarm session count its restart carried, its step 4's plan with the read rate it used, its hub
// store (a store less than its full says its step 4 may be cut), and on the base's control the base
// commit and the head's merge base with main. A run whose later steps go on has no run.json yet: it
// is written from run-measured.json, and the final one cluster.sh ships at the run's end completed
// again.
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
	rep, _, err := readStepFile[struct {
		Run struct {
			ServerCommit  string `json:"server_commit"`
			HarnessCommit string `json:"harness_commit"`
		} `json:"run"`
	}](filepath.Join(j.Dir, reportFile), "report", "a judge report", true)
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
	fields := map[string]any{"server_commit": rep.Run.ServerCommit, "harness_commit": rep.Run.HarnessCommit,
		"fleet": map[string]any{"name": fleet.Name, "args": fleet.Args}, "layout": shape.Layout}
	if j.PrewarmSessions != nil {
		fields["prewarm_sessions"] = j.PrewarmSessions
	}
	if j.Step4 != nil {
		fields["step_4_plan"] = j.Step4
	}
	if j.Store != nil {
		fields["hub_store"] = j.Store
	}
	if j.Kind == shapeKindControl {
		fields["base_commit"], fields["base_merge_base"] = c.st.Config.BaseCommit, c.st.Checks.BaseMergeBase
	}
	for field, v := range fields {
		if held, ok := rec[field]; ok && string(held) != `""` && string(held) != "null" {
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		rec[field] = b
	}
	return writeIndentedJSON(path, rec)
}

// shapeOf is the table's shape a run of name runs: its own, or a case's ladder tier named after it.
func (c *campaign) shapeOf(name string) (tableShape, error) {
	if s, ok := c.table.shape(name); ok {
		return s, nil
	}
	if s, ok := c.table.ladderRun(name); ok {
		return s, nil
	}
	return tableShape{}, fmt.Errorf("the shape table holds no shape %s", name)
}

// campaignPrewarmRateFile is prewarm-rate's output of a run's step-1 prewarm, its graph wait.
const campaignPrewarmRateFile = "prewarm-rate.json"

// prewarmRate is the read rate a run of shape is planned at: its last step-1 prewarm's, a cut one
// included, else the dry run's (-cold-read-rate). The base's control runs no meaning prewarm.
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

// plannedPrewarm is how long a run of shape is planned to wait for its meaning graphs: the copy's
// bytes in its prewarm scope over its planned read rate. It orders waves and decides the headroom
// steps; it judges nothing.
func (c *campaign) plannedPrewarm(shape string) time.Duration {
	return time.Duration(c.st.Config.ScopeBytes.of(shape) / c.prewarmRate(shape) * float64(time.Second))
}

// campaignCopyStop is a copy shapes-report stopped on its recall checks, the shapes it served and why.
type campaignCopyStop struct {
	Copy   string   `json:"copy"`
	Shapes []string `json:"shapes"`
	Reason string   `json:"reason"`
}

// campaignOwedEntry is a run shapes-report's next_dump owes the next dump; one owed for the readings
// a run lost names that run (Dir) and the only steps it runs (Steps).
type campaignOwedEntry struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	WaitingSince time.Time    `json:"waiting_since"`
	// HeldRuling is first where a ruling on a held shape, the database owner's or the window's, put
	// its run first.
	HeldRuling string   `json:"held_ruling"`
	Reason     string   `json:"reason"`
	Dir        string   `json:"dir"`
	Steps      []string `json:"steps"`
}

// campaignReport is the part of shapes-report's shapes.json the campaign acts on.
type campaignReport struct {
	Named           *string `json:"named"`
	CampaignStopped *string `json:"campaign_stopped"`
	// TakeAgain says why the shape the database's architect took is to be taken again: it failed a
	// counted second run or is stopped.
	TakeAgain      *string  `json:"take_again"`
	Rerun          []string `json:"rerun"`
	SecondRuns     []string `json:"second_runs"`
	SecondRunAsked []string `json:"second_run_asked"`
	// Cases are each case's decision: its named shape or why none, and its ladder's next tier.
	Cases []struct {
		Case        shapeCase `json:"case"`
		Named       *string   `json:"named"`
		WhyNone     *string   `json:"why_none"`
		LadderNext  bool      `json:"ladder_next"`
		LadderName  *string   `json:"ladder_name"`
		NoCandidate bool      `json:"no_candidate"`
		StoppedOut  []string  `json:"stopped_out"`
		// Blocked says why a stopped or held shape left the case nothing to name: it waits for the
		// architect while the other case goes on.
		Blocked *string `json:"blocked"`
	} `json:"cases"`
	NextDump []campaignOwedEntry `json:"next_dump"`
	// CopiesStopped are the copies whose recall check passed on neither of two dumps in a row, and
	// CopiesHeldCheck those whose check ended control_never_falls or invalid: the shapes they served
	// run no more, and wait for the architect.
	CopiesStopped   []campaignCopyStop `json:"copies_stopped"`
	CopiesHeldCheck []campaignCopyStop `json:"copies_held_check"`
	NextDumpRoutes  []struct {
		Shape    string `json:"shape"`
		DiskType string `json:"disk_type"`
	} `json:"next_dump_routes"`
	Shapes []struct {
		Name     string `json:"name"`
		Stopped  string `json:"stopped"`
		Held     bool   `json:"held"`
		Eligible bool   `json:"eligible"`
		Runs     []struct {
			Dir       string `json:"dir"`
			Void      bool   `json:"void"`
			VoidClass string `json:"void_class"`
			Late      bool   `json:"late"`
			NextDump  bool   `json:"next_dump"`
		} `json:"runs"`
	} `json:"shapes"`
}

// heldShapes are the shapes the report holds, none where there is no report.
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

// lateAtStart is whether run j stopped before its replay sent any load, late from its own steps past
// its start-by, as its shape.json's late says: a late run, which lost no readings, not a Job that
// ended after its measured step.
func (c *campaign) lateAtStart(j *campaignJob) bool {
	rec, found, err := readStepFile[struct {
		Late *struct {
			Cause string `json:"cause"`
		} `json:"late"`
	}](filepath.Join(j.Dir, shapeRecordFile), "shape record", "a shape.json", true)
	return err == nil && found && rec.Late != nil && rec.Late.Cause != ""
}

// report runs shapes-report over every run judged so far, a Job that ended after its measured step
// named as such (-job-ended), with each copy's record, each copy's recall check once it has no try
// left (-recall, or -host-lost where it left no record), each wave's plan, the table, and the shapes
// the campaign stopped for failed Jobs; then once more where those stops grow.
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
		// The dry run's check runs on the seed, so its records are posted and gate no verdict.
		if c.st.Config.DryRun {
			args = append(args, "-recall-not-gating")
		}
		if r := c.st.Config.Rehearsal; r != "" {
			args = append(args, "-rehearsal", r)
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
			// The window concerns the prepared copy alone, so its record is the one -prepared.
			if (j.Role == campaignRolePrepare && j.Copy == tableCopyPrepared || j.Role == campaignRoleDerive) && j.Fetched {
				args = append(args, "-"+map[string]string{campaignRolePrepare: "prepared", campaignRoleDerive: "derived"}[j.Role], filepath.Join(j.Dir, campaignLastFile[j.Role]))
			}
		}
		// shapes-report finds a check's host, and a lost host's copy, among the judged runs.
		for _, d := range c.st.Dumps {
			for _, cp := range d.Copies {
				rc := cp.Recall
				if rc == nil {
					continue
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
		// shapes-report exits 1 when it names no shape, having written its decision; any other
		// refusal writes none.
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

// stopFailures stops each shape two of whose runs in a row came to nothing for a reason other than
// a Dispatch server's CPU, a Job that failed before its measured step among them, as two void runs
// in a row stop a shape: such a Job counts for nothing and runs again. A Job that ended after its
// measured step keeps its verdict and counts toward no stop. It answers whether it stopped one.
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

// announceStops prints each shape stop the report holds that the campaign has not printed yet, and
// each copy whose recall check passed on neither of two dumps in a row, for the architect, who takes it
// to the meaning store's architect.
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

// nextWave decides what follows the last report on dump d: the runs it owes now, queued as a wave of
// their own beside the runs under way, the end of the dump, or the end of the campaign; or nothing
// yet, where the runs under way have verdicts to come.
func (c *campaign) nextWave(ctx context.Context, d *campaignDump) error {
	rep, err := c.latestReport()
	if err != nil {
		return err
	}
	dumpStart := c.dumpStart(d)
	runs, outcome, done := c.decide(rep, d, dumpStart)
	if missed := c.recallMisses(d); outcome == nil && len(missed) > 0 {
		runs, done = nil, fmt.Sprintf("the recall check missed on server commit %s (%s): the next dump runs every run again at a new server commit whose depths are higher; take it up with -resume, its dump's flags, -server-commit, -base-commit and -dispatch-image",
			d.ServerCommit, strings.Join(missed, ", "))
		d.RecallMissed = true
	}
	if runs == nil && outcome == nil && done == "" {
		// With no Job under way and no decision made, the runs wait on an input only -resume brings.
		if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool { return !j.Fetched && j.State != jobLate }) {
			return fmt.Errorf("%w: %s", errCampaignWaits, c.waitsFor(d))
		}
		return nil
	}
	decision := campaignDecision{At: c.now(), Dump: d.Index, Runs: runs, Done: done, Ends: outcome}
	if len(c.st.Reports) > 0 {
		decision.Report = c.st.Reports[len(c.st.Reports)-1]
	}
	c.st.Decisions = append(c.st.Decisions, decision)
	switch {
	case outcome != nil:
		return c.end(*outcome)
	case done != "":
		d.Done = done
		return c.save()
	}
	hostOf := func(shape string) string {
		if serving, _ := c.copyOf(d, shape); c.waitsForHost(d, serving) {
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
	plan, err := c.plan(ctx, w.Plan, d.Snapshot, ready, runs, dumpStart && *d.Headroom, hostOf, extra)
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
	// A run is made once a place frees and its copy is ready, its prewarm let run so its lateness is
	// measured; only a place that frees too late for its clone and patch within the dump's 24 hours
	// (clone_fits) keeps it for the next dump.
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
		if err := markPlanUnfit(w.Plan, moved, false, false); err != nil {
			return err
		}
	}
	// With no run judged yet, shapes-report cannot owe the next dump the runs that do not fit, so the
	// campaign ends the dump itself.
	if (dumpStart || len(c.st.Reports) == 0) && !slices.Contains(fits, true) {
		d.Done = fmt.Sprintf("no run of dump %d's wave %d can be cloned and patched within its 24 hours, from %s", d.Index, number, stampUTC(c.now()))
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
	room, err := c.kube.Room(ctx, c.claimingNames())
	if err != nil {
		return err
	}
	if err := c.refuseLeastStores(starting, room); err != nil {
		return fmt.Errorf("dump %d's wave %d: %w", d.Index, number, err)
	}
	for i := range w.Runs {
		r := &w.Runs[i]
		r.Job = fmt.Sprintf("%s-d%d-w%d-r%d", c.st.ID, d.Index, number, i+1)
		shape, _ := c.shapeOf(r.Shape)
		// Every run waits, recorded, for a place, its store's room and its copy, and is made with its
		// args once they are there, so its instance's delete_after counts from its create. One whose
		// place frees too late is recorded late, so its decision, which owes it to the next dump, comes.
		planned := *r
		j := &campaignJob{Name: r.Job, Role: campaignRoleShape, Dump: d.Index, Wave: number, Shape: r.Shape,
			Case: shape.Case, Kind: r.Kind, Fleet: r.Fleet, Dir: c.path("runs", r.Job), State: jobQueued, CreatedAt: c.now(),
			PlannedPrewarmS: c.plannedPrewarm(r.Shape).Seconds(), Planned: &planned}
		if !r.Fits {
			j.State, j.Late = jobLate, "no place frees in time for its clone and patch within the dump's 24 hours, or for its second run's or control's"
			c.say("dump %d, wave %d: %s's %s run is late and goes to the next dump: %s", d.Index, number, r.Shape, r.Kind, j.Late)
		}
		c.st.Jobs = append(c.st.Jobs, j)
	}
	c.st.Waves = append(c.st.Waves, w)
	return c.save()
}

// previousFor writes the last report's shapes.json as campaign-plan's -previous for dump d's first
// wave of runs: its next_dump keeps, once each, only the entries the wave's owed runs take, so
// campaign-plan places those runs and no other.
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

// queueOrder is the order a wave's runs take its places in, each place as it frees going to the
// first run whose copy is ready: the runs the last dump owes first, as decide put them, then the
// rest in campaign-plan's order, at being each run's index among campaign-plan's runs.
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

// permute is s in order, each element at its index there.
func permute[T any](s []T, order []int) []T {
	out := make([]T, len(order))
	for k, i := range order {
		out[k] = s[i]
	}
	return out
}

// priceArgs are campaign-plan's -price flags of runs, the estimate's monthly price of each run's
// shape or ladder run, by which campaign-plan puts the cheaper first.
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

// headroomFits is whether every run of dump d takes the headroom steps (step 3), decided once before
// its first run from plan, its first wave planned with them at the times at ten times: not where the
// 24 hours of a run that would wait for a place have no room for them (campaign-plan's headroom),
// nor where a copy's life has none, a run's clone of it planned past its delete_after.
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

// trioFits is whether each of a wave's runs fits its dump's 24 hours: a second run and its two
// controls start together on clones of one copy, so where one of them does not fit, none does,
// and all three go to the next dump together.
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

// markPlanUnfit marks the plan's wave-1 runs at idx as not fitting, so shapes-report, which reads
// the plan, owes the next dump the runs: late from their own steps where fromCopy (copy_fits false),
// with recallWait (recall_wait) where only their case's verdicts' wait on a recall check that counts
// toward no hold made them so, else for want of a place, or moved with a late one.
func markPlanUnfit(path string, idx []int, fromCopy, recallWait bool) error {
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
		if fromCopy {
			runs[k]["copy_fits"] = json.RawMessage("false")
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

// planCopies are campaign-plan's -copy flags, and -move for a move of the prepared copy: the runs of
// each of dump d's copies but the prepared one, and when the copy is ready, or the move ends, from
// now on: its ready time where it is ready, else when the copy estimate (-copy-time) plans it from its
// Job's create, so a copy still under way is not taken as ready now.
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

// decide is what follows rep on dump d: the campaign's outcome, the end of the dump with what the
// next dump owes, the runs owed now, or nothing yet where runs of the dump under way have verdicts to
// come. A run owed now is not made again while one of its shape and kind is under way. On a dump's
// first wave the runs the dump owes go first, longest waiting first, one owed for lost readings with
// only its steps; a second run takes its two controls with it. Once shapes-report names a shape the
// campaign still runs again each shape with no counted run and each failed control of the named
// shape, so every shape has its row, and then ends.
func (c *campaign) decide(rep *campaignReport, d *campaignDump, dumpStart bool) ([]campaignPlannedRun, *campaignOutcome, string) {
	if rep != nil && rep.CampaignStopped != nil {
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
	// A run late on this dump runs on the next; planned here again it would be late again, at once.
	late := map[string]bool{}
	for _, j := range c.st.Jobs {
		if j.Role == campaignRoleShape && j.Dump == d.Index && j.State == jobLate {
			late[j.Shape+"/"+string(j.Kind)] = true
		}
	}
	// The shapes a copy with no recall pass on two dumps in a row, or whose check holds its runs,
	// served run no more.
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
	// out are the shapes a stop holds, a hold among them: their runs stop, every other shape's go on.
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
		if kind == shapeKindSecond && steps == nil {
			for _, k := range []shapeRunKind{shapeKindControl, shapeKindControlDelay} {
				runs = append(runs, campaignPlannedRun{Shape: shape, Kind: k, Fleet: fleet(shape)})
			}
		}
	}
	if dumpStart && rep != nil {
		owedRuns := slices.Clone(rep.NextDump)
		// A held shape the database's architect ruled goes first leads the owed runs, the rest longest waiting first.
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
			// A run owed for lost readings runs whatever its price, a shape named or not.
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
		// A second run the parent's architect asked for runs at any price, a shape named or not, once:
		// a later failure of it is a failed Job's rerun.
		for _, name := range rep.SecondRunAsked {
			if !slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
				return j.Role == campaignRoleShape && j.Shape == name && j.Kind == shapeKindSecond && j.State != jobFailed
			}) {
				add(name, shapeKindSecond, nil)
			}
		}
		if named == "" {
			for _, name := range rep.SecondRuns {
				add(name, shapeKindSecond, nil)
			}
			for _, cs := range rep.Cases {
				if cs.LadderNext && cs.LadderName != nil {
					add(*cs.LadderName, shapeKindLadder, nil)
				}
			}
		}
	}
	for _, s := range c.table.Shapes {
		if reported[s.Name] {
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
	// The dump ends, or the campaign, only once every run's Job ended, so the readings a Job that ended
	// after its verdict lost are known.
	case slices.ContainsFunc(c.st.Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.Dump == d.Index && (!j.Decided || j.State == jobCreating || j.State == jobRunning)
	}):
		return nil, nil, ""
	// A copy whose fix waits for its version's dry run has its runs' verdicts still to come.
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
		return nil, &campaignOutcome{Named: named}, ""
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
	return nil, &campaignOutcome{Stopped: "no shape is named and no run is left to make"}, ""
}

// unplacedRuns are the runs of the campaign's waves whose replay did not fit their dump's 24 hours,
// latest first: the next dump owes them, and campaign-plan's output names their shape alone.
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

// campaignFailedControl is a control whose latest Job failed.
type campaignFailedControl struct {
	shape  string
	kind   shapeRunKind
	reason string
	twice  bool
}

// failedControls are the controls whose latest Job failed, each run again in the next wave, and
// whether its Job before that failed too.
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

// places is how many runs go at once in a wave of runs: six, or fewer where a run's fleet leaves
// the namespace's quota less room.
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

// campaignPlanRead is the part of campaign-plan's output the campaign reads.
type campaignPlanRead struct {
	Headroom      bool     `json:"headroom"`
	InstanceHours float64  `json:"instance_hours"`
	InstanceUSD   *float64 `json:"instance_usd"`
	Waves         []struct {
		Runs []campaignPlanReadRun `json:"runs"`
	} `json:"waves"`
}

// campaignPlanReadRun is one run of a wave campaign-plan planned, named by its shape and kind.
type campaignPlanReadRun struct {
	Name          string       `json:"name"`
	Kind          shapeRunKind `json:"kind"`
	CloneFits     bool         `json:"clone_fits"`
	ReplayFits    bool         `json:"replay_fits"`
	CloneStart    time.Time    `json:"clone_start"`
	HeadroomStart *time.Time   `json:"headroom_start"`
}

// planIndex matches a wave's runs to campaign-plan's, each run to the first of the same shape and
// kind not matched yet, and gives each run's index among campaign-plan's.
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

// plan runs campaign-plan over one wave of runs from ready, each named with its kind, at most the
// wave's places at once and the rest queued on them, with the headroom steps where headroom holds,
// each first run's restart steps, the recall check of each copy recallCopy names for a run's shape
// ("" for none), and -first-wave-waits's first run last of the first runs whose copy is ready.
func (c *campaign) plan(ctx context.Context, out string, snapshot, ready time.Time, runs []campaignPlannedRun, headroom bool,
	recallCopy func(shape string) string, extra []string) (campaignPlanRead, error) {
	cfg := c.st.Config
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return campaignPlanRead{}, err
	}
	var restarts time.Duration
	firsts := false
	recalls := map[string][]string{}
	var copies, names []string
	seventh := ""
	args := []string{"campaign-plan", "-dump-snapshot", stampUTC(snapshot), "-copy-ready", stampUTC(ready),
		"-clone", time.Duration(cfg.Clone).String(), "-warmup", time.Duration(cfg.Warmup).String(), "-window", time.Duration(cfg.Window).String()}
	planned := map[string]bool{}
	for _, r := range runs {
		names = append(names, r.Shape+":"+string(r.Kind))
		if !planned[r.Shape] {
			planned[r.Shape] = true
			args = append(args, "-scope-bytes", r.Shape+"="+strconv.FormatFloat(cfg.ScopeBytes.of(r.Shape), 'g', -1, 64),
				"-rate", r.Shape+"="+strconv.FormatFloat(c.prewarmRate(r.Shape), 'g', -1, 64))
		}
		if key := recallCopy(r.Shape); key != "" && r.Kind != shapeKindControl && !slices.Contains(recalls[key], r.Shape) {
			if recalls[key] == nil {
				copies = append(copies, key)
			}
			recalls[key] = append(recalls[key], r.Shape)
		}
		if r.Kind.firstSteps() {
			firsts = true
			if r.Kind == shapeKindFirst && r.Shape == cfg.FirstWaveWaits {
				seventh = r.Shape
			}
			if s, err := c.shapeOf(r.Shape); err == nil {
				restarts = max(restarts, time.Duration(len(s.Restarts))*time.Duration(cfg.PrewarmDuration))
			}
		}
	}
	places := c.places(runs)
	args = append(args, "-wave", strings.Join(names, ","))
	if len(copies) > 0 {
		args = append(args, "-recall-time", time.Duration(cfg.RecallTime).String())
		for _, key := range copies {
			args = append(args, "-recall-copy", key+"="+strings.Join(recalls[key], ","))
		}
	}
	room := time.Duration(0)
	if headroom && firsts {
		room = time.Duration(len(cfg.Headroom)) * time.Duration(cfg.HeadroomDuration)
	}
	args = append(args, "-headroom", room.String(), "-restarts", restarts.String(), "-places", strconv.Itoa(places), "-seventh", seventh, "-out", out)
	code, err := c.tools.Loadgen(ctx, append(args, extra...))
	if err := commandFailed("campaign-plan", code, err); err != nil {
		return campaignPlanRead{}, err
	}
	p, _, err := readStepFile[campaignPlanRead](out, "plan", "a campaign-plan output", false)
	return p, err
}

// firstSteps is whether a run of the kind takes a first run's steps, the headroom and the restarts:
// a shape's first run, a run again of a shape with no counted run, and a ladder tier's.
func (k shapeRunKind) firstSteps() bool {
	return k == shapeKindFirst || k == shapeKindRerun || k == shapeKindLadder
}

// campaignPrewarm is a run's prewarm steps (step 4) as cluster.sh's --prewarm takes them, each with
// its session count's record, the judged line's step id (--prewarm-past-60) and its plan.
type campaignPrewarm struct {
	items     []string
	sessions  []campaignPrewarmSessions
	pastSixty string
	step4     *campaignStep4
}

// prewarmPlan is run r's prewarm steps: on a first run (first, rerun, ladder) each of its shape's
// restarts and stops, on a run owed for lost readings those its steps name. Each carries the session
// count computed for its scope, and the shape's first step is the judged line, which runs past 60
// minutes; the rest end at -prewarm-duration, unjudged. A step's id is its kind, or KIND-N for the
// Nth of a kind.
func (c *campaign) prewarmPlan(shape tableShape, r campaignPlannedRun) campaignPrewarm {
	cfg := c.st.Config
	var p campaignPrewarm
	if !r.Kind.firstSteps() && r.Steps == nil {
		return p
	}
	n := map[string]int{}
	for i, item := range shape.Restarts {
		kind, setting, carries := strings.Cut(item, ":")
		n[kind]++
		id := kind
		if n[kind] > 1 {
			id = fmt.Sprintf("%s-%d", kind, n[kind])
		}
		if r.Steps != nil && !slices.Contains(r.Steps, id) {
			continue
		}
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
			s.Restart = item + "," + pair
		}
		p.items, p.sessions = append(p.items, s.Restart), append(p.sessions, s)
		if i == 0 {
			p.pastSixty, p.step4 = id, c.step4Of(shape, id, s.Sessions)
		}
	}
	return p
}

// shapeArgs are the cluster.sh args of a shape run's Job: the clone of its copy set to its shape,
// its case's neighbour load, its build (the base's for the base's control), its settings, on a
// first run its headroom steps where the plan keeps them, its prewarm steps (prewarmPlan), its hub's
// claims sized from store (--hub-claim-bytes; none in the dry run, whose claims cluster.sh sizes from
// every byte sent for --prewarm-past-60-size), and where pause its pause after its measured step for
// all its instance's life leaves its copy's check (checkLife), so the attempt and its rerun, a cut
// attempt's given the rest of that life, run while it waits, and its instance kept past its last step
// for a fix of that check (--keep-instance), deleted once none can run on it (releaseInstances).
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
		"--delete-after", c.deleteAfter(), "--tier", shape.Tier, "--edition", shape.Edition, "--storage-gb", strconv.FormatInt(shape.StorageGB, 10)}
	args = append(args, diskArgs(shape.DiskType, shape.IOPS, shape.ThroughputMiBps)...)
	if shape.Edition == tableEditionEnterprisePlus {
		args = append(args, map[bool]string{true: "--data-cache", false: "--no-data-cache"}[shape.DataCacheGB > 0])
	}
	args = append(args, c.toolArgs()...)
	args = append(args, "--reuse-copy", c.path("dumps", strconv.Itoa(d.Index), "copies", prepared.Key, "copy.json"))
	if shape.Case == shapeShared {
		args = append(args, "--neighbour-profile", cfg.NeighbourProfile)
	} else {
		args = append(args, "--drop-neighbours")
	}
	// The run's 24 hours run from the ready time of the copy.json it reuses, which shape takes the
	// copy's times from: a move's runs reuse its prepared copy's.
	_, startBy := runWindow(*prepared.Ready)
	args = append(args, "--start-by", stampUTC(startBy))
	args = append(args, "--wave", strconv.Itoa(wave), "--run-kind", string(r.Kind))
	if pause {
		args = append(args, "--pause-after-measured", "--pause-max", clusterSeconds(campaignDuration(c.checkLife(shape, r))), "--keep-instance")
	}
	// The base's build has no meaning graph to wait for.
	if r.Kind != shapeKindControl {
		for _, b := range d.Bounds {
			args = append(args, "--graph-bound", b)
		}
	}
	if r.Kind == shapeKindControl {
		args = append(args, "--base-build", "--dispatch-image", c.st.Checks.BaseImage)
	} else {
		args = append(args, "--dispatch-image", cfg.DispatchImage)
		env := maps.Clone(shape.DispatchEnv)
		if shape.Scope == tableScopeRerank {
			env[tablePrewarmScopeEnv] = shape.Scope
		}
		for _, name := range slices.Sorted(maps.Keys(env)) {
			args = append(args, "--dispatch-env", name+"="+env[name])
		}
	}
	if r.Kind.firstSteps() && r.Steps == nil && r.Headroom && len(cfg.Headroom) > 0 {
		args = append(args, "--headroom", strings.Join(cfg.Headroom, ","), "--headroom-duration", clusterSeconds(cfg.HeadroomDuration))
	}
	p := c.prewarmPlan(shape, r)
	if len(p.items) > 0 {
		args = append(args, "--prewarm", strings.Join(p.items, ","), "--prewarm-duration", clusterSeconds(cfg.PrewarmDuration),
			"--prewarm-at", clusterSeconds(cfg.PrewarmAt))
	}
	f := c.table.Fleet
	if r.Fleet == f.Larger.Name {
		f = *f.Larger
	}
	args = append(args, f.Args...)
	args = append(args, cfg.UpArgs...)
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
	args = append(args, cfg.ReplayArgs...)
	if p.pastSixty != "" {
		args = append(args, "--prewarm-past-60", p.pastSixty, "--prewarm-scope-bytes", strconv.FormatFloat(cfg.ScopeBytes.of(shape.Name), 'f', 0, 64))
	}
	switch {
	case store != nil:
		args = append(args, "--hub-claim-bytes", strconv.FormatInt(store.ClaimBytes, 10))
	case p.step4 != nil:
		full := min(max(time.Hour.Seconds(), 2*p.step4.PlannedEndS), (campaignDeleteAfter - campaignLifeMargin).Seconds())
		size := max(time.Duration(full)*time.Second, time.Duration(cfg.PrewarmDuration))
		args = append(args, "--prewarm-past-60-size", clusterSeconds(campaignDuration(size)))
	}
	return args, p.sessions, p.step4, nil
}

// scheduleWindowStart is the first minute of a scheduled window of window's whole minutes: the
// schedule's busiest minute its eighth, or its last where it holds fewer, the window moved to stay
// inside the hour.
func scheduleWindowStart(busiest int, window time.Duration) int {
	minutes := int(window / time.Minute)
	return min(max(busiest-min(7, minutes-1), 0), 60-minutes)
}

// clusterSeconds is d as cluster.sh takes a duration, a number of one unit: whole seconds, rounded up.
func clusterSeconds(d campaignDuration) string {
	return strconv.FormatInt(int64(math.Ceil(time.Duration(d).Seconds())), 10) + "s"
}

// campaignResult is the part of shapes.json the result renders.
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

// writeResults writes the result from the last report and the state: shapes-result.md, the post
// for the database's architect (the named shape and the table) and the post for the meaning
// store's (the storage variants' rows, and the runs at the named shape with their controls).
// Posting them is the operator's.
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
		outcome = "The named shape is **" + o.Named + "**: the cheapest by monthly list price whose two counted runs both pass, every cheaper shape out."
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

	var b strings.Builder
	b.WriteString("# Candidate Cloud SQL shapes at ten times: the result\n\n")
	if r := c.st.Config.Rehearsal; r != "" {
		b.WriteString("This campaign is a rehearsal (" + r + "): it writes no counted run, and its records are not the dry run's.\n\n")
	}
	b.WriteString(outcome + "\n\n## Stops for the architect\n\n")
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
	degradedFile := cmp.Or(c.st.Config.DegradedCauses, c.path(campaignDegradedFile))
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
	if e := c.st.Estimate; e != nil {
		fmt.Fprintf(&b, "\n## The estimate\n\n%.1f instance-hours, $%.2f at list price, posted before the first create (%s).\n", e.InstanceHours, e.USD, e.File)
	}
	if cfg := c.st.Config; cfg.StorageCap > 0 {
		fmt.Fprintf(&b, "\nThe runs' hub claims are held to %.0f bytes together (-campaign-storage-cap, %s), within the namespace's quota.\n", cfg.StorageCap, cfg.StorageCapSource)
	}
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
		fmt.Fprintf(&b, "| %s | %d | %d | %s | %s | %s | %s | %s | %s | %s |\n", j.Name, j.Dump, j.Wave, j.Shape, j.Kind, j.Fleet, end, cmp.Or(verdicts[j.Dir], "not judged"), cmp.Or(stepsText(rec.Steps), "-"), j.Dir)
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
	if err := os.WriteFile(c.path(campaignPostDatabase), []byte(db.String()), 0o644); err != nil {
		return err
	}

	var st strings.Builder
	st.WriteString("# The storage variants and the runs at the named shape, for the meaning store's architect\n\n" + outcome + "\n\n## The storage variants\n\n")
	// A storage variant stores the copy otherwise than production: another disk, the data cache,
	// or layout A'.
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
		fmt.Fprintf(&st, "\n## The runs at %s, the shape the database's architect takes: the layout and search-check runs\n", at)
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

// campaignDeps are the campaign's reach outside the process: nil takes the namespace's, the issue
// pod's commands and the wall clock.
type campaignDeps struct {
	out   io.Writer
	kube  func(cfg campaignConfig) campaignCluster
	tools campaignTools
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

func runCampaign(args []string) error {
	return campaignCommand(context.Background(), args, campaignDeps{})
}

// campaignPerShape is a number for every shape, or NAME=NUMBER for one shape's or ladder run's,
// each above 0.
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

// of is shape's number: its own, else the one for every shape.
func (p campaignPerShape) of(shape string) float64 {
	if f, ok := p.Named[shape]; ok {
		return f
	}
	return p.All
}

// check refuses a flag with no number for every shape, or one naming no shape or ladder run.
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

// compareBool orders false before true.
func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// campaignHeldRuling checks -held-ruling SHAPE=RULING:REFERENCE, the database owner's ruling on a
// held shape, RULING stop, first or window (its window goes to the window's ruling), and gives its
// shape.
func campaignHeldRuling(table shapeTable, v string) (string, error) {
	return campaignRuling(table, "held-ruling", v, campaignHeldStop, campaignHeldFirst, campaignHeldWindow)
}

// campaignWindowRuling checks -window-ruling SHAPE=RULING:REFERENCE, the window's ruling on a held
// shape the database owner sent there, RULING first or stop, and gives its shape.
func campaignWindowRuling(table shapeTable, v string) (string, error) {
	return campaignRuling(table, "window-ruling", v, campaignHeldFirst, campaignHeldStop)
}

// The rulings on a held shape.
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

// campaignStopResolution checks -stop-resolution SHAPE=REFERENCE, a stopped shape's posted
// resolution, and gives its shape.
func campaignStopResolution(table shapeTable, v string) (string, error) {
	shape, reference, ok := strings.Cut(v, "=")
	if _, isShape := table.shape(shape); !ok || (!isShape && !slices.Contains(table.ladderNames(), shape)) || strings.TrimSpace(reference) == "" {
		return "", fmt.Errorf("-stop-resolution %q is not SHAPE=REFERENCE, SHAPE a shape or ladder run of the table and REFERENCE where its resolution is posted", v)
	}
	return shape, nil
}

// campaignCaseNone checks -case-none CASE=REFERENCE, a case the database owner's spec says names
// none, and gives its case.
func campaignCaseNone(v string) (shapeCase, error) {
	c, reference, ok := strings.Cut(v, "=")
	if !ok || (shapeCase(c) != shapeShared && shapeCase(c) != shapeAlone) || strings.TrimSpace(reference) == "" {
		return "", fmt.Errorf("-case-none %q is not CASE=REFERENCE, CASE shared or alone and REFERENCE where the database owner's spec says it names none", v)
	}
	return shapeCase(c), nil
}

// campaignStorageCap reads -campaign-storage-cap BYTES with -campaign-storage-cap-source REF: a
// cap above 0 needs its source, and none or 0 is no cap.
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

// campaignResumeFlags are the flags -resume takes; every other input is the state's.
var campaignResumeFlags = []string{"state", "resume", "dump-bucket", "dump-prefix", "dump-snapshot", "second-run", "taken", "held-ruling",
	"window-ruling", "stop-resolution", "case-none", "poll", "server-commit", "base-commit", "dispatch-image", "campaign-storage-cap",
	"campaign-storage-cap-source", "recall-fix", "recall-decision", "depth-constant", "dry-run-stand-in", "degraded-ruling", "copy-ruling"}

// campaignVersionFlagNames are the flags that give a check version on -resume, beside a fix or a
// new head.
var campaignVersionFlagNames = []string{"recall-version-command", "recall-version-input", "recall-version-commit", "recall-version-time",
	"recall-version-takes", "recall-value", "recall-version-dry-run"}

func campaignCommand(ctx context.Context, args []string, deps campaignDeps) error {
	fs := newCommandFlagSet("campaign", "-state <dir> -table <table.json> -dump-bucket <bucket> -dump-prefix <prefix> -dump-snapshot <RFC 3339> <inputs...> | -state <dir> -table <table.json> -dry-run -seed-manifest <replay manifest> -seed-issue <key> <inputs...> | -state <dir> -resume [-dump-bucket <bucket> -dump-prefix <prefix> -dump-snapshot <RFC 3339>] [-second-run NAME ...]",
		`Runs the campaign of candidate Cloud SQL shapes at ten times from the issue pod, holding no Cloud SQL
administration of its own: every copy, clone, instance step and replay is a Job in -namespace that
cluster.sh run-job --create --own-names makes, named <campaign>-d<dump>-c<copy> or
<campaign>-d<dump>-w<wave>-r<run>, at most 30 characters, which is also the run id its framed files
carry. In order:
  1. Before the first create: production's instance must not start with -instance-prefix;
     -harness-loadgen's stub-embed -h must list -query-delays (the Jobs' stub draws production's
     query-embedding times); -base-commit must be git merge-base -server-commit origin/main in
     -repo (origin/main as -repo holds it), and the registry must hold its image
     (envoy:<base-commit>), which the base's control serves by digest; -degraded-mark-evidence, request lines of the head's build, must
     hold a search answer carrying search_degraded=, the mark the void rule reads (a build that
     writes none would pass it unread); and a store migration of -server-commit in -repo
     (packages/envoy/internal/dispatch/store/migrations, an up migration naming related_checks)
     must add each of related_checks' cross_project_ms, cross_project_dropped and
     cross_project_drop_reason, the cross-project leg's readings (refused naming the missing ones;
     the base's control serves main's build, which needs none). The room for the runs' hub claims is
     the namespace's ResourceQuotas (requests.storage and persistentvolumeclaims, hard less used),
     within -campaign-storage-cap where given; every first run's least store must fit it whole
     (state.json's checks keep the read). -degraded-causes, the dry run's degraded-causes.json, is
     read: where a cause outside the shape, embedder_unavailable (the stub embedder's timing) or
     meaning_partial for a missing or cold meaning graph (the harness), alone spends a search
     route's p99 budget in the dry run (at least 1 in 100 of the answers its p99 counted), it is
     posted for the database owner, and nothing is made (exit 5) until -resume -degraded-ruling
     brings the database owner's ruling on it. cluster.sh catalog --namespace --image --out writes Cloud SQL's SKU list into
     -state's inputs/catalog.json once (state.json keeps its fetched_at, and a resume reuses it),
     and every shape-price call takes it as -catalog. It posts the campaign's instance-hours and
     their list price (estimate.json, estimate.md, and a line on stdout): each shape and ladder run
     priced zonal by shape-price, the alone case's neighbours' own instance by shape-price
     -neighbour-tier (the file shapes-report takes as -alone-extra), the first runs timed by
     campaign-plan with -price,
     and each copy until the sweeper deletes it.
  2. On each dump, before its first restore, the copy's check for tables with no rule
     (copyTablesWithNoRule) on -rules-seed-dsn-file, a seed the run's build migrated, and
     -harness-loadgen's meaning-bounds -repo -commit at -server-commit, whose bounds by kind (and
     record) state.json keeps for the dump. Then the
     dump's copies at once, as prepare Jobs: the prepared copy on PD_SSD at -copy-tier, the A'
     copy on the A' shapes' disk at -hyperdisk-copy-tier with -aprime-sql before the multiply, and
     a restore straight onto a disk for each shape the last report's next_dump_routes name; each
     at -copy-storage-gb, with -neighbour-profile and the file neighbour-schema wrote once (from
     -neighbour-schema-args, at -repo) where a shared shape clones it. Every copy is followed until
     the prepared copy is ready, whose runs clone from then; the copies still under way end beside
     the waves, each one's runs made once it is ready. Once the prepared
     copy is ready, one derive Job for each derive the table's derived shapes share. For each copy,
     its ready time (prepare.json's frozen_at, derive.json's finished_at) and the highest memory use
     of its instance in each step its record times (Cloud Monitoring's memory/total_usage), kept in
     state.json. A failed prepared copy stops the campaign; another failed copy stops the shapes it
     serves.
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
     among them), whose times shape.json copies, and is given --start-by, that ready time plus 24
     hours. Every run whose place
     frees in time for its clone and patch within its 24 hours (clone_fits) is queued and made once
     a place and its store's room free and its copy is ready, its args then (its instance's
     --delete-after counts from its create), whatever its planned prewarm; one that cannot be
     cloned and patched in them is never made, late for want of a place where the runs ahead of it
     held every place with room for its store until then (clone_fits false in the plan), else late
     from its own steps (copy_fits false), and with it its second run's or controls' not made yet
     (a second run and its controls move to the next dump together), and the plan, given to
     shapes-report, owes them to the next dump; a run that shape stopped past its --start-by is a
     late run, not a Job that ended. A copy the sweeper deletes before it is ready, or before a run
     of it is cloned, sends its runs to the next dump, counting toward no stop and no hold; n4-48's
     move that fails or dies makes its runs late from their own steps. One that dies on two dumps
     in a row waits for the architect's ruling (-copy-ruling), posted with its steps.
     Each run is a shape Job: a clone of its copy set to its table shape, its case's neighbour load,
     its settings and scope, --wave and --run-kind, the dump's bounds as --graph-bound KIND>N or
     KIND>=N as meaning-bounds gives them (not on the base's control), the fleet's flags (the larger
     fleet's after a run void for a server's CPU), run.json's layout, and on a first run (first,
     rerun, ladder) -headroom where the plan keeps it and its prewarm steps (step 4), the table's
     restarts and stops in order, each carrying DISPATCH_MEANING_PREWARM_SESSIONS (beside its own
     settings, as KIND:NAME=VALUE,NAME=VALUE): a quarter of the shape's read IOPS and MiB/s from the
     table, over one session's reads at -prewarm-session-mibps in 128 KiB reads and, on the rerank
     scope (the step's own DISPATCH_MEANING_PREWARM_SCOPE, else the shape's), its probes of
     -prewarm-probe-ms each; each term rounded down, at least 1 (kept in the run's record). The
     shape's first step is the judged line and runs past 60 minutes, to its prewarm's end
     (--prewarm-past-60 its id, the kind or KIND-N for the Nth of a kind; --prewarm-scope-bytes the
     shape's -scope-bytes); the later steps end at -prewarm-duration, unjudged. Step 4's planned
     prewarm end is -scope-bytes over the step-1 rate times step 4's sessions over step 1's (the
     shape's dispatch_env's, else -step-one-sessions), kept with the rate in run.json's step_4_plan.
     Each run's hub claims (--hub-claim-bytes, one replica's, over the store watch's 80%) hold, by
     -hub-growth's streams at the ten-times rate, each stream's growth over the run up to its
     max_bytes (a stream that discards new messages at its max_bytes), within max_file_store: the
     replay before step 4 (each headroom step at its factor, a data cache's warm-up) and of step 4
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
     steps. Each run at the head's build of a copy whose recall check has no outcome yet
     (-recall-command or -recall-test-package) pauses after its measured step
     (--pause-after-measured, --pause-max all its instance's 35 hours less an hour leave after its
     clone, warm-up, window, headroom steps and step 4's least: room for an attempt and a rerun)
     and keeps its instance (--keep-instance) for a fix of the check; the campaign reads
     /work/steps/paused each poll, and deletes each kept instance with a Job of cluster.sh
     instance delete once its run ended and no fix of its copy's check can run on it.
  4. The first such run of a copy on a dump to pause hosts the copy's check, bounded at the check
     version's time and 30 minutes (--deadline), and /work/steps/resume once the check ends; every
     other paused run is resumed at once. Every attempt runs the check's last version: the start's
     (-recall-command and its -recall-input files from -recall-commit, kept under
     inputs/recall/<hash>/, or the Go test's own files, -recall-test-file, at -server-commit),
     then each a fix or a new head brings; its record names its check_version (the hash of its
     files), check_commit (the commit they came from) and the fix it ran for, beside recall.json's
     hash of what ran. The psql reference is run-job recall --command-file beside each of its
     files, under its own name, --check-commit its commit, --check-dsn-env COPY_DSN and
     --check-env COPY_HOST (the host's address), PROD_ADDRESS, HEAD_SHA, MAIN_SHA and
     COPY_MULTIPLE (copy.json's), and as --check-arg -v NAME=VALUE each depth and constant at the
     server commit, each -recall-value, neighbour_prefix, instance_prefix and the copy's frozen_at
     (prepare.json's; a derived copy's is its prepared copy's), refused for a copy with none. The
     Go test is built once for each server commit and version (go test -c -p 2, CGO_ENABLED=0,
     GOOS=linux, GOARCH -recall-goarch, under -recall-build-lock, in a git worktree of -repo at the
     server commit with the version's own files from their commit) into
     inputs/recall-<commit>-<version>-<arch>.test and run by cluster.sh recall in this pod with
     --check-binary, --check-commit the server commit, --check-dsn-env DISPATCH_BENCH_DATABASE_URL,
     -test.run, -test.timeout the version's time and -test.v, the same env, and each of those inputs
     as CB_RECALL_<NAME in capitals>, with CB_RECALL_HEAD_SHA and CB_RECALL_MAIN_SHA. A check
     that ended with no result (no recall.json, or its outcome no_result: a non-zero exit, no V
     line, a verdict word other than pass, miss, no_proof and invalid, a cut Job, an M line or
     depths other than those given) runs once more on the host's instance while the host is
     paused, bounded within its pause at the same bound, or after an attempt cut at its bound at
     what the instance's life leaves after the host's later steps; after that, or with the host
     gone, the next run of the copy to pause hosts it; where none is left, the copy's last record
     with no result is its -recall, else -host-lost COPY@SNAPSHOT, and its runs on the dump go to
     the next dump, counting toward no stop and no hold. A check's recall.json, with the dump's
     server commit and depths, is the copy's -recall; one that ended control_never_falls or invalid
     holds the copy's runs with no rerun, an invalid one posted for the check's owner, its host
     going on at once, and runs again only for the owner's fix, -recall-fix on -resume: once the
     host's Job ended, on the instance it kept, with a full bound while the instance's life holds
     it (the host's step 4 ends where it would no longer fit after step 5), else on the next run of
     the copy at the head's build to end its step 2, else the copy's runs go to the next dump; every
     attempt runs with the fix named by then. A fix may be a later version of the check
     (-recall-version-command, -recall-version-input and -recall-version-commit, or the Go test's
     -recall-version-commit alone, a test-only fix whose files that do not build at the runs'
     server commit are refused as a server-code fix), with its own -recall-version-time; a fix
     beside -server-commit, -base-commit and -dispatch-image is a server-code fix: the dump ends,
     the fixed copy's runs go to the next dump, and every run goes again at the new commit. A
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
     shapes-report -recall-not-gating, records the check's version and every input it passed in
     dry-run-check.json, which a campaign starts with (-recall-dry-run, refused for any other
     version or a missing input; a time other than the dry run's is held to the fit rule alone),
     and fails on a check with no result, a K line with walked_without_graph or
     graphs_not_as_specified above 0, a check that found no host, or a copy whose prepare.json does
     not show guard_before refused and guard_after passed. With -recall-only it is the recall part
     alone: no catalog, no estimate, the prepared copy only, which hosts its own check, no run, and
     its dry-run-check.json written whether or not the check passed.
     Each running run's files are read each -poll (job-files-fetch) until its measured step's have
     come, run-measured.json last of them; once a Job ended, its files, read again each poll until
     its last file came (at most 10 reads). A run's verdict is taken once its measured step ended
     and its copy's check has an outcome (the base's control waits for none), its later steps going
     on; a Job that ends after its measured step keeps its verdict and is given to shapes-report
     with -job-ended, counting toward no stop. No wave waits for another run's verdict: each
     verdict is judged as it comes and the decision taken then, the runs under way going on. In
     the pod: judge -job where the run replayed, held to the shape's disk limits from the table
     (-read-limit-iops, -read-limit-mibps, -write-limit-iops, -write-limit-mibps) and, but on the
     base's control, given -named-changes; neighbour-cpu where its neighbour load ran; shape-price
     of its instance at the judge's db.disk.tenfold_gib (the shape's storage_gb where it replayed
     nothing), on Hyperdisk with -peak-iops and -peak-mibps, its reads' and writes' highest
     minutes added; run.json (from run-measured.json while the run goes on, and again once its
     final one came) gains the commits of the judge's report and the fleet where it holds none.
     In the dry run, each run that replayed must have measured the hub store's growth by stream
     (hub-store.json's streams), or the dry run fails; each stream's largest is posted in
     hub-growth.json, the campaign's -hub-growth; and each search route's answers marked degraded
     (the judge's route.<route>.degraded.<class> and .degraded.meaning_partial.<cause> counts, over
     the answers its p99 counted), each class's and cause's largest share is posted in
     degraded-causes.json, the campaign's -degraded-causes, each cause outside the shape that
     alone spends a route's p99 budget named for the database owner.
     Then shapes-report over every run judged so far with -table, -prepared, -derived, -plan,
     -recall, -host-lost, -job-ended, -alone-extra, -second-run, -taken, -held-ruling,
     -window-ruling, -stop-resolution, -case-none and -stopped: a shape two of whose runs in a row
     came to nothing, a Job that failed before its measured step among them, stops. A held shape the
     database owner sends to the window's ruling (-held-ruling SHAPE=window:REFERENCE) is posted
     for that ruling with the same basis, and runs on no dump until -window-ruling SHAPE=first or
     stop brings it. A recall check that missed ends
     the dump: the next dump runs at a new head, which -resume takes with that dump's flags as
     -server-commit, -base-commit and -dispatch-image, refused unless each -depth-constant there is
     at least the missed commit's and one is higher, with the check version its commit carries. Its
     output makes the runs owed now (rerun, second_runs, second_run_asked, each case's ladder_name,
     the table's shapes with no run yet, and a failed control again; none of a shape and kind under
     way, and none of a shape a copy served
     whose recall check passed on neither of two dumps in a row, copies_stopped, or ended
     control_never_falls or invalid, copies_held_check, posted for the architect), the end of the dump
     (the next dump owes the rest), or the outcome, once no run of the dump is under way: the named
     shape, once every shape has a counted run or a stop and the named shape's controls ran, or a
     stop whose reason is printed for the architect, as is each shape's stop.
  5. Every decision and every Job's name and state is written to -state's state.json before it is
     acted on, a Job before its create, so -resume after a replaced pod finds each Job in the
     namespace and follows it, makes one recorded but not made, reads again the files of one that
     ended, and never makes a run twice.
  6. Once a dump runs no more or the campaign ends, every Job made is followed to its end, its files
     read. Once the campaign ends, named or stopped, instances-after.json: the Cloud SQL instances whose
     name starts with -instance-prefix, from the Admin API as the pod's identity reads them. The
     result: shapes-result.md (each run's verdict, its Job, fleet and copy, the stops, the
     estimate, each copy's steps and shapes-report's SHAPES.md), post-database.md (the named shape
     and the table) and post-storage.md (the storage variants' rows and the runs at the named shape
     with their controls), written after each report; posting them is the operator's.
Exits 0 with a named shape, 3 when the campaign stopped (the reason on stdout and in state.json's
outcome), 4 when the dump's runs ended and the next dump owes the rest (resume with that dump's
-dump-bucket, -dump-prefix and -dump-snapshot), 5 when no Job is under way and the runs wait for an
input only -resume brings (a fix, a decision, a version's dry run or the database owner's ruling on
the dry run's degraded causes, named on stdout), 1 on an error
(resume once it is fixed), 2 for a flag it refused. -resume takes only -state, the next dump's
flags, -second-run, -taken, -held-ruling, -window-ruling, -stop-resolution, -case-none,
-degraded-ruling, -copy-ruling, -recall-fix with its
version's -recall-version-command, -recall-version-input, -recall-version-commit,
-recall-version-time, -recall-version-takes, -recall-value and -recall-version-dry-run,
-recall-version-dry-run alone, -recall-decision, a corrected -depth-constant or -dry-run-stand-in,
-poll, -campaign-storage-cap with -campaign-storage-cap-source (0 drops the cap), and
-server-commit, -base-commit and -dispatch-image after a missed recall check or beside a
server-code fix, with the version flags of the check their commit carries.`)
	stateDir := fs.String("state", "", "the campaign's state directory, which holds state.json, its inputs, its runs and its result (required)")
	resume := fs.Bool("resume", false, "take the campaign in -state up again: follow its Jobs, make those recorded but not made, read the files of those that ended")
	tablePath := fs.String("table", "", "the shape table: each shape, each case's ladder of larger tiers (ladders: {shared: [...], alone: [...]}, each tier run as CASE-VCPUS) and the fleet (required)")
	dumpBucket := fs.String("dump-bucket", "", "the bucket of the masked dump (required to start but with -seed-manifest; with -resume, a next dump's)")
	dumpPrefix := fs.String("dump-prefix", "", "the dump's prefix in -dump-bucket, dumps/<snapshot>/ (required with -dump-bucket)")
	dumpSnapshot := fs.String("dump-snapshot", "", "the dump's snapshot, RFC 3339 (required with -dump-bucket)")
	seedManifest := fs.String("seed-manifest", "", "with -dry-run, in place of -dump-bucket, -dump-prefix and -dump-snapshot, the named day's replay manifest whose seed (seed.dump_sha256) the dry run's copies restore and copy at multiple 1; the end of its replay window is the dump's snapshot, which bounds no copy")
	seedIssue := fs.String("seed-issue", "", "the issue whose file artifacts the seed's parts are, which the campaign fetches through Dispatch's API (required with -seed-manifest)")
	project := fs.String("project", "", "the Google project whose Cloud Logging and Cloud Monitoring hold the Jobs' logs and the instances' series (required)")
	prodInstance := fs.String("prod-instance", "", "production's Cloud SQL instance, which must not start with -instance-prefix (required)")
	prodAddress := fs.String("prod-address", "", "production's Cloud SQL address, which every Job's target guard refuses (required)")
	instancePrefix := fs.String("instance-prefix", "", "the prefix of the scratch instances, the only ones the tool acts on (required)")
	toolConfigMap := fs.String("tool-configmap", "", "the namespace's ConfigMap that holds the scratch-instance tool's script (required)")
	toolKey := fs.String("tool-key", "", "the key of -tool-configmap that holds the script (required)")
	scratchSQLImage := fs.String("scratch-sql-image", "", "the tool's image by digest, in place of cluster.sh's pinned one (default: cluster.sh's)")
	namespace := fs.String("namespace", "", "the namespace the Jobs run in (required)")
	storageCap := fs.String("campaign-storage-cap", "", "the storage the runs' hub claims may hold together, in bytes or as a Kubernetes quantity such as 2052Gi, within the namespace's quota, while a wait posted elsewhere caps it; with -resume, a new cap, 0 to drop it (default: none, the quota alone)")
	storageCapSource := fs.String("campaign-storage-cap-source", "", "where the wait that caps the runs' storage is posted (required with -campaign-storage-cap)")
	hubGrowth := fs.String("hub-growth", "", "the dry run's hub-growth.json, or a hub-store.json of its measured step: each stream's growth_bytes_per_hour at the ten-times rate, its max_bytes and discard, and the hub's max_file_store, from which each run's hub claims are sized (required but with -dry-run)")
	degradedCauses := fs.String("degraded-causes", "", "the dry run's degraded-causes.json: each search route's answers marked degraded, by class and meaning_partial cause, over the answers its p99 counted; a cause outside the shape that alone spends a route's p99 budget holds every run until -degraded-ruling (required but with -dry-run)")
	degradedRuling := fs.String("degraded-ruling", "", "with -resume, the reference of the database owner's ruling on the dry run's degraded causes outside the shape that alone spend a search route's p99 budget, without which no run starts")
	dryRunSteps := fs.String("dry-run-steps", "", "the dry run's prepared copy's prepare.json, each step's start and end at multiple 1, posted beside each question for the window's ruling (required but with -dry-run, whose own prepared copy's are)")
	tenTimesSteps := fs.String("ten-times-steps", "", "the record of a copy made at ten times, its steps as prepare.json gives them, such as the harness's own ten-times copy's where it has run, posted beside each question for the window's ruling (default: the dump's prepared copy's own)")
	dryRun := fs.Bool("dry-run", false, "this campaign is the dry run: its runs' hub claims are sized from every byte sent, and each run that replays must measure the hub store's growth by stream, posted in hub-growth.json")
	schedule := fs.String("schedule", "", "loadgen mix-fetch -schedule-hours's schedule of the replayed hour, schedule-<day>T<HH>.json, whose minutes every run's measured step replays from the window's first minute: the busiest minute its eighth, or its last in a shorter window, the window inside the hour (required but with -rehearsal)")
	scheduleFullCount := fs.String("schedule-full-count", "", "where the hour's full count of request lines is posted, which the result names beside the schedule's counts (with -schedule)")
	rehearsal := fs.String("rehearsal", "", "with -dry-run, why this dry run is a rehearsal: it runs with no -schedule, and its result and shapes reports say so, so none of its records is the dry run's")
	recallOnly := fs.Bool("recall-only", false, "with -dry-run, the dry run's recall part alone, for a check version that takes an input no dry run passed (-recall-value or -depth-constant): the dump's prepared copy, made, marked and frozen, hosts its own check with every input, and no run is made; its dry-run-check.json, written whether or not the check passed, is what -resume -recall-version-dry-run takes")
	clusterSh := fs.String("cluster-sh", "", "the cluster.sh whose run-job --create makes each Job (required)")
	image := fs.String("image", "", "the loadtest image the Jobs run, REF@sha256:<digest> (required)")
	dispatchImage := fs.String("dispatch-image", "", "the head's Dispatch build every run but the base's control serves, REF@sha256:<digest> (required)")
	baseCommit := fs.String("base-commit", "", "the main commit the head's build merged, as the storage change's post names it, whose image the base's control serves: the full commit, which must be git merge-base -server-commit origin/main in -repo (required)")
	jobDeadline := fs.Duration("job-deadline", 36*time.Hour, "each Job's activeDeadlineSeconds, which every pod of a copy's or a run's Job takes and which must outlast an instance's life (35h)")
	upArgsFile := fs.String("up-args", "", "a JSON array of up's flags every Job takes, such as --listener-image; none the campaign sets (required)")
	replayArgsFile := fs.String("replay-args", "", "a JSON array of replay-mix's flags every shape Job takes, such as --mix and --rate-multiple; none the campaign sets (required)")
	prepareArgsFile := fs.String("prepare-args", "", "a JSON array of prepare's flags every copy takes, such as --private-projects and copy's --multiple; none the campaign sets (required)")
	aprimeSQL := fs.String("aprime-sql", "", "the SQL that turns A into A' on the A' copy, before its multiply (required with an A' shape)")
	neighbourProfile := fs.String("neighbour-profile", "", "neighbour-profile's output, which the copies' neighbour databases and the shared runs' load take (required with a shared shape)")
	neighbourSchemaArgs := fs.String("neighbour-schema-args", "", "a JSON array of neighbour-schema's flags but -profile, -repo and -out, such as -schema-at COMMIT and -release SET=COMMIT: the releases whose schemas the neighbour databases take (required with a shared shape)")
	neighbourTier := fs.String("neighbour-tier", "", "the calibration's final neighbour-cpu.json, whose tier shape-price -neighbour-tier prices as the alone case's neighbours' own instance, beside -neighbour-profile (required with a shape alone)")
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
	warmup := fs.Duration("warmup", 0, "each run's warm-up before its measured window, replay-mix's --warmup (required)")
	window := fs.Duration("window", 0, "each run's measured window, replay-mix's --duration (required)")
	scopeBytes := campaignPerShape{flag: "scope-bytes"}
	fs.Var(&scopeBytes, "scope-bytes", "the copy's bytes in a run's prewarm scope, as the dry run read them, a NUMBER for every run, or NAME=NUMBER for one shape's or ladder run's (the number alone is required)")
	coldReadRate := campaignPerShape{flag: "cold-read-rate"}
	fs.Var(&coldReadRate, "cold-read-rate", "the dry run's cold read rate of a run's prewarm in bytes a second, until the shape's own step-1 prewarm gives one: a NUMBER for every run, or NAME=NUMBER for one shape's or ladder run's (the number alone is required)")
	headroom := fs.String("headroom", "1.2,1.5", "a first run's headroom factors, comma-separated, each one more replay-mix step at that times the rate; empty for none")
	headroomDuration := fs.Duration("headroom-duration", 15*time.Minute, "each headroom step's length")
	prewarmDuration := fs.Duration("prewarm-duration", 0, "each restart step's length (required with a shape's restarts)")
	prewarmAt := fs.Duration("prewarm-at", 0, "how far into a restart step its restart comes (required with a shape's restarts)")
	sessionMiBps := fs.Float64("prewarm-session-mibps", campaignSessionMiBps, "one prewarm session's sequential read rate in MiB/s, from which a restart's session count is computed (default: 91.93 MB/s, one pg_prewarm of a 13.2 GB meaning graph beside 112 concurrent walks, on a disk inferred to be Hyperdisk Balanced)")
	probeMs := fs.Float64("prewarm-probe-ms", campaignProbeMs, "one rerank probe's 8 KiB read at queue depth 1, in ms, from which a rerank shape's restart session count is computed (default: the planning figure for PD-SSD)")
	stepOneSessions := fs.Int("step-one-sessions", 8, "the prewarm sessions of a run's step 1, the server's own count, where the shape's dispatch_env sets none: step 4's planned read rate is the step-1 rate times step 4's sessions over these")
	harnessLoadgen := fs.String("harness-loadgen", "", "the loadgen the Jobs' image carries, whose stub-embed must take -query-delays (default: this loadgen)")
	degradedEvidence := fs.String("degraded-mark-evidence", "", "request lines of the head's build, a log of a run of it while a meaning graph was cold, of which a search answer must carry search_degraded= (required)")
	rulesSeed := fs.String("rules-seed-dsn-file", "", "a file holding the DSN of a seed the run's build migrated, on which each dump's check for tables with no copy rule runs (required)")
	namedChanges := fs.String("named-changes", "", "judge -named-changes's file of the named changes the head's build carries, given to the judge of every run but the base's control (required)")
	serverCommit := fs.String("server-commit", "", "the commit of the head's Dispatch build, at which meaning-bounds reads each kind's exact-read bound and the depth constants (required; with -resume, after a recall check missed, the next dump's new head, whose depths must be higher)")
	repo := fs.String("repo", "", "the git repository holding -server-commit, which meaning-bounds reads (required)")
	floors := fs.String("floors", floorsTenfold, "judge -floors: tenfold at ten times, or none on a dry run's copy")
	recallCommand := fs.String("recall-command", "", "the recall check's psql reference, meaning-recall-check.sh, run with bash beside each -recall-input, every file under its own name, on each copy's host run's instance, given COPY_DSN, COPY_HOST, PROD_ADDRESS, HEAD_SHA, MAIN_SHA and COPY_MULTIPLE and as psql -v the depths, the guard's prefixes and the copy's frozen_at (default: none, and no -recall-test-package, so the check does not run and every run of the head's build waits on it)")
	var recallInputs repeatedValues
	fs.Var(&recallInputs, "recall-input", "a file the -recall-command script reads beside it, meaning-recall-check.sql or meaning-recall-worker.sql (repeated)")
	recallSource := fs.String("recall-source", "", "where -recall-command and its -recall-input files were posted, with their version (required with -recall-command)")
	recallCommit := fs.String("recall-commit", "", "the full commit -recall-command and its files came from, which the check's record names (required with -recall-command)")
	recallTestPackage := fs.String("recall-test-package", "", "the recall check's Go test package, such as github.com/sjawhar/envoy/internal/dispatch/api, built with go test -c into each dump's server commit in a git worktree of -repo and run with its DSN alone in DISPATCH_BENCH_DATABASE_URL, in place of -recall-command")
	recallTestRun := fs.String("recall-test-run", "", "the Go test of -recall-test-package that is the check, run as -test.run=^(NAME)$ (required with -recall-test-package)")
	var recallTestFiles repeatedValues
	fs.Var(&recallTestFiles, "recall-test-file", "with -recall-test-package, one of the Go test's own files, or a directory of them ending in /, a path in -repo: their sha256 at their commit is the check's version, which a dry run must have run, and a fix's are taken from its commit into each build (repeated; default "+strings.Join(campaignRecallTestFiles, " and ")+")")
	recallGOARCH := fs.String("recall-goarch", "", "the architecture of the recall check's pod's node, GOARCH of its static test binary (required with -recall-test-package)")
	recallBuildLock := fs.String("recall-build-lock", "", "the lock file every build in the issue pod takes, so the check's test build runs alone (required with -recall-test-package)")
	recallTestSwitch := fs.String("recall-test-switch", "", "where INFRA-7302 posted that its Go test replaces the command, printing the command's lines, running the same guard on the same inputs and taking frozen_at (required with -recall-test-package)")
	recallDryRun := fs.String("recall-dry-run", "", "the dry run's dry-run-check.json: the check version it ran (the hash of the psql reference's files, or of the Go test's own files at its commit, never the server commit) and every input it passed, which must be this campaign's version and hold every input it passes; a -recall-time other than the dry run's is held to the fit rule alone (required with a check but in the dry run)")
	recallTime := fs.Duration("recall-time", 0, "the recall check's given time, its posted time from a cold start: each attempt's Job is bounded at it and 30 minutes until a later version brings its own (-recall-version-time), a run that may host its copy's check pauses for all its instance's life leaves the check, and a time whose attempt and rerun do not fit an instance's life is refused before the first restore (required with a check)")
	readyMax := fs.Duration("ready-max", 30*time.Minute, "how long a counted copy's recall Job waits for the copy's search_items fill and pass indexes before its check (cluster.sh recall --ready-max): each attempt's Job and the host's pause for it hold it beside the attempt's bound, and the instance's life is read for the sum; a dry run's check waits for none (--dry-run)")
	depthConstants := map[string]string{}
	fs.Func("depth-constant", "a depth or other input of the check as NAME=PKG.NAME: NAME <kind>_l, _d, _one or _x of issue, ask, message, document and comment, or <kind>_t (the filter count bound), _cap (the capped scan's cap) or _r (the filter pass's row bound) of document and comment, and PKG.NAME the server build's constant that sets it (PKG a directory under packages/envoy/internal/dispatch/), read by meaning-bounds -constant at each dump's server commit and passed to the check as -v NAME=VALUE (repeated; each of the 26 with a check)", func(v string) error {
		name, constant, ok := strings.Cut(v, "=")
		pkg, constName, dotted := strings.Cut(constant, ".")
		if !ok || !dotted || pkg == "" || constName == "" || !slices.Contains(campaignCheckNames(), name) {
			return fmt.Errorf("%q is not NAME=PKG.NAME, NAME one of %s", v, strings.Join(campaignCheckNames(), ", "))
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
	var recallDecisions repeatedValues
	fs.Var(&recallDecisions, "recall-decision", "with -resume, the check owner's architect's decision on a check that had no proof, as COPY@SNAPSHOT=pass:REFERENCE or COPY@SNAPSHOT=miss:REFERENCE: the copy's check on that dump, recorded with decided_by REFERENCE (repeated)")
	var copyRulings repeatedValues
	fs.Var(&copyRulings, "copy-ruling", "with -resume, the architect's ruling on a copy the sweeper deleted on two dumps in a row (before it was ready, or before a run of it could clone it), as KEY@SNAPSHOT=REFERENCE, the copy's key (prepared, aprime, derive-N or restore-DISK) and the second dump's snapshot: the next dump waits for it (repeated)")
	recallVersionCommand := fs.String("recall-version-command", "", "with -resume and the one -recall-fix it is, the fix's own version of the psql reference's script, which runs from then on beside its -recall-version-input files, each kept under its own name in inputs/recall/<the version's hash>/")
	var versionInputs repeatedValues
	fs.Var(&versionInputs, "recall-version-input", "with -recall-version-command, a file the fix's script reads beside it (repeated)")
	recallVersionCommit := fs.String("recall-version-commit", "", "with a fix's version, the full commit it came from: the psql reference's files' (with -recall-version-command), or the Go test's own files', read there and taken into each build of the runs' server commit (a test-only fix; a fixed test that does not build there is a server-code fix, given with -server-commit)")
	recallVersionTime := fs.Duration("recall-version-time", 0, "with a fix's version or a new head, its posted time, which bounds each attempt from then on at it and 30 minutes and must fit an attempt and its rerun in an instance's life (default: the version before it's)")
	versionTakes := map[string]string{}
	fs.Func("recall-version-takes", "with a fix's version or a new head, an input the version takes from the server build, NAME=PKG.NAME as -depth-constant gives one, read at each dump's server commit and passed as -v NAME=VALUE, or as the Go test's CB_RECALL_NAME (repeated)", func(v string) error {
		name, constant, ok := strings.Cut(v, "=")
		pkg, constName, dotted := strings.Cut(constant, ".")
		if err := campaignCheckInputName(name); !ok || !dotted || pkg == "" || constName == "" || err != nil {
			return fmt.Errorf("%q is not NAME=PKG.NAME, NAME a new input of the check: %v", v, err)
		}
		versionTakes[name] = constant
		return nil
	})
	recallValues := map[string]string{}
	fs.Func("recall-value", "an input of the check given directly, NAME=VALUE, passed as -v NAME=VALUE to the psql reference or as CB_RECALL_NAME in the Go test's env: to start a campaign, or a dry run, whose check takes it, or with -resume beside a fix's version or a new head that takes it (repeated)", func(v string) error {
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
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *stateDir == "":
		return errors.New("-state is required: the campaign's state directory")
	case *poll <= 0:
		return fmt.Errorf("-poll must be above 0, not %s", *poll)
	case (given["dump-bucket"] || given["dump-prefix"] || given["dump-snapshot"]) && !(given["dump-bucket"] && given["dump-prefix"] && given["dump-snapshot"]):
		return errors.New("-dump-bucket, -dump-prefix and -dump-snapshot go together: the dump's bucket, prefix and snapshot")
	case given["seed-manifest"] && (given["dump-bucket"] || given["dump-prefix"] || given["dump-snapshot"]):
		return errors.New("-seed-manifest is the dry run's seed in place of a masked dump, so -dump-bucket, -dump-prefix and -dump-snapshot are refused beside it")
	case given["seed-manifest"] != given["seed-issue"]:
		return errors.New("-seed-manifest and -seed-issue go together: the replay manifest whose seed the dry run restores, and the issue whose file artifacts its parts are")
	case given["seed-issue"] && !issueKeyShape.MatchString(*seedIssue):
		return fmt.Errorf("-seed-issue %q is not an issue key", *seedIssue)
	case given["seed-manifest"] && !*dryRun:
		return errors.New("-seed-manifest goes with -dry-run: the counted campaign runs on a masked dump, -dump-bucket, -dump-prefix and -dump-snapshot")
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
	c := &campaign{dir: dir, poll: *poll, out: cmp.Or[io.Writer](deps.out, os.Stdout), now: deps.now, sleep: deps.sleep, tools: deps.tools}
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
	if !*resume {
		for _, name := range []string{"taken", "held-ruling", "window-ruling", "stop-resolution", "case-none", "recall-fix", "recall-decision", "degraded-ruling", "copy-ruling"} {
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
	if *resume {
		for name := range given {
			if !slices.Contains(campaignResumeFlags, name) && !slices.Contains(campaignVersionFlagNames, name) {
				return fmt.Errorf("-resume takes the campaign's inputs from its state, so -%s is refused: start a new campaign to change it", name)
			}
		}
		st, err := readCampaignState(*stateDir)
		if err != nil {
			return fmt.Errorf("-resume: %w", err)
		}
		c.st = st
		if c.table, err = readShapeTable(st.Config.Table); err != nil {
			return err
		}
		last := st.Dumps[len(st.Dumps)-1]
		newDump := given["dump-snapshot"] && !snapshot.Equal(last.Snapshot)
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
			// An ended campaign runs the taken shape's second run, where it has none, on the next dump.
			if reopened = st.Outcome != nil; reopened {
				if !newDump {
					return fmt.Errorf("-taken %s reopens the ended campaign for its second run on the next dump: give the dump's flags", *taken)
				}
				last.Done = cmp.Or(last.Done, "the campaign ended: "+cmp.Or(st.Outcome.Named, st.Outcome.Stopped))
				st.Outcome, st.InstancesAfter = nil, ""
			}
		}
		// A fix that comes with a new head is a server-code fix; a check version comes with its fix or
		// with a new head, whose commit may carry the Go test's.
		serverFix := newHead && len(recallFixes) > 0
		versionGiven := slices.ContainsFunc(campaignVersionFlagNames, func(name string) bool { return given[name] && name != "recall-version-dry-run" })
		switch {
		case newHead && !(given["server-commit"] && given["base-commit"] && given["dispatch-image"]):
			return errors.New("-resume takes a new head as -server-commit, -base-commit and -dispatch-image together")
		case serverFix && len(recallFixes) > 1:
			return errors.New("a server-code fix is one -recall-fix beside the -server-commit, -base-commit and -dispatch-image it brings")
		case newHead && !serverFix && !(newDump && last.RecallMissed):
			return fmt.Errorf("-server-commit changes only on the next dump after a recall check missed, or beside the -recall-fix that is a server-code fix, since the decision counts runs on one server commit: dump %d's check did not miss, or no next dump is given", last.Index)
		case newDump && last.RecallMissed && !newHead:
			return fmt.Errorf("dump %d's recall check missed on server commit %s: the next dump runs at a new -server-commit, with its -base-commit and -dispatch-image, whose depths are higher", last.Index, last.ServerCommit)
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
		if newDump {
			switch {
			case last.Done == "":
				return fmt.Errorf("dump %d (snapshot %s) still runs, so a next dump is refused: resume without the dump's flags", last.Index, stampUTC(last.Snapshot))
			case !snapshot.After(last.Snapshot):
				return fmt.Errorf("-dump-snapshot %s is not after dump %d's %s", *dumpSnapshot, last.Index, stampUTC(last.Snapshot))
			case c.deadCopies(last) != "":
				return fmt.Errorf("a next dump waits for the architect's ruling: %s", c.deadCopies(last))
			}
			if newHead && !serverFix {
				if err := c.newHead(ctx, last, *serverCommit, *baseCommit, *dispatchImage, ""); err != nil {
					return err
				}
				if err := c.headVersion(ctx, version, "", *serverCommit); err != nil {
					return err
				}
			}
			st.Dumps = append(st.Dumps, &campaignDump{Index: last.Index + 1, Bucket: *dumpBucket, Prefix: *dumpPrefix, Snapshot: snapshot, ServerCommit: st.Config.ServerCommit})
		}
		for _, name := range secondRun {
			if !slices.Contains(st.SecondRun, name) {
				st.SecondRun = append(st.SecondRun, name)
			}
		}
		// Each hold of a shape takes the database owner's next ruling, and each hold sent to the
		// window's ruling that ruling's next, so every ruling is kept in the order given.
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
		// A corrected input: the server build's values are read again for the last dump, and each
		// held check's next attempt runs at them.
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
				if _, _, last.Depths, err = c.meaningAt(ctx, last.ServerCommit); err != nil {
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
		for _, v := range recallDecisions {
			d, cp, decision, err := c.recallFixOf(v)
			if err == nil {
				err = c.decideRecall(d, cp, decision)
			}
			if err != nil {
				return fmt.Errorf("-recall-decision: %w", err)
			}
		}
		// A campaign that stopped with a check holding its case waits for that check's fix or decision,
		// and goes on once one comes; one that stopped waiting for a ruling goes on with it. A ruling
		// acts at once: shapes-report reads it now, and what follows is decided from that report.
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
		if err := c.save(); err != nil {
			return err
		}
		// The last report was made before the architect took the shape, so it asks for no second run
		// of it; or before a server-code fix moved its copy's runs to the next dump, so it holds them.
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
			table: *tablePath, bucket: *dumpBucket, prefix: *dumpPrefix, snapshot: snapshot, seedManifest: *seedManifest, seedIssue: *seedIssue,
			upArgs: *upArgsFile, replayArgs: *replayArgsFile,
			prepareArgs: *prepareArgsFile, aprimeSQL: *aprimeSQL, neighbourProfile: *neighbourProfile, neighbourSchemaArgs: *neighbourSchemaArgs, secondRun: secondRun,
			storageCap: *storageCap, storageCapSource: *storageCapSource,
			config: campaignConfig{Project: *project, ProdInstance: *prodInstance, ProdAddress: *prodAddress, InstancePrefix: *instancePrefix,
				ToolConfigMap: *toolConfigMap, ToolKey: *toolKey, ScratchSQLImage: *scratchSQLImage, Namespace: *namespace, ClusterSh: *clusterSh,
				HubGrowth: *hubGrowth, DryRun: *dryRun, RecallOnly: *recallOnly, DegradedCauses: *degradedCauses, DryRunSteps: *dryRunSteps, TenTimesSteps: *tenTimesSteps,
				Schedule: *schedule, ScheduleFullCount: *scheduleFullCount, Rehearsal: *rehearsal,
				Image: *image, DispatchImage: *dispatchImage, BaseCommit: *baseCommit, JobDeadline: campaignDuration(*jobDeadline),
				NeighbourTier: *neighbourTier, FirstWaveWaits: *firstWaveWaits, CopyTier: *copyTier, HyperdiskTier: *hyperdiskTier, CopyStorageGB: *copyStorageGB,
				CopyTime: campaignDuration(*copyTime), Clone: campaignDuration(*clone), Warmup: campaignDuration(*warmup), Window: campaignDuration(*window),
				HeadroomDuration: campaignDuration(*headroomDuration), PrewarmDuration: campaignDuration(*prewarmDuration),
				PrewarmAt: campaignDuration(*prewarmAt), PrewarmSessionMiBps: *sessionMiBps, PrewarmProbeMs: *probeMs, StepOneSessions: *stepOneSessions,
				ScopeBytes: scopeBytes, ColdReadRate: coldReadRate,
				HarnessLoadgen: *harnessLoadgen, DegradedEvidence: *degradedEvidence,
				RulesSeedDSNFile: *rulesSeed, NamedChanges: *namedChanges, ServerCommit: *serverCommit, Repo: *repo, Floors: *floors,
				RecallCommand: *recallCommand, RecallInputs: recallInputs, RecallSource: *recallSource, RecallCommit: *recallCommit,
				RecallTestPackage: *recallTestPackage, RecallTestRun: *recallTestRun, RecallTestFiles: recallTestFiles, RecallGOARCH: *recallGOARCH,
				RecallBuildLock: *recallBuildLock, RecallTestSwitch: *recallTestSwitch, RecallDryRun: *recallDryRun,
				RecallTime: campaignDuration(*recallTime), ReadyMax: campaignDuration(*readyMax), DepthConstants: depthConstants, StandIns: standIns, NeighbourPrefix: *neighbourPrefix,
				MarkSQL: *markSQL, MarkSource: *markSource, GuardSQL: *guardSQL, GuardSource: *guardSource},
			headroom: *headroom, values: recallValues,
		}); err != nil {
			return err
		}
	}
	if deps.kube != nil {
		c.kube = deps.kube(c.st.Config)
	} else {
		c.kube = kubeCampaignCluster{cfg: c.st.Config, dir: c.dir}
	}
	err = c.run(ctx)
	switch {
	case errors.Is(err, errCampaignNextDump):
		return exitStatusError{status: campaignExitNextDump, err: err}
	case errors.Is(err, errCampaignWaits):
		c.say("WAITS, take it up with -resume once the input below is given: %v", err)
		return exitStatusError{status: campaignExitWaits, err: err}
	}
	return err
}

// campaignStart is a new campaign's inputs as its flags give them; values are the check's inputs
// given directly (-recall-value).
type campaignStart struct {
	table, bucket, prefix                 string
	snapshot                              time.Time
	seedManifest, seedIssue               string
	upArgs, replayArgs, prepareArgs       string
	aprimeSQL, neighbourProfile, headroom string
	neighbourSchemaArgs                   string
	storageCap, storageCapSource          string
	secondRun                             []string
	values                                map[string]string
	config                                campaignConfig
}

// start checks a new campaign's inputs, each refused by name, copies its files into the state
// directory's inputs, and writes its first state.
func (c *campaign) start(ctx context.Context, dir string, given map[string]bool, in campaignStart) error {
	cfg := in.config
	source := "dump-bucket"
	if in.seedManifest != "" {
		source = "seed-manifest"
	}
	required := []string{"table", source, "project", "prod-instance", "prod-address", "instance-prefix", "tool-configmap", "tool-key",
		"namespace", "cluster-sh", "image", "dispatch-image", "base-commit", "up-args", "replay-args", "prepare-args", "copy-tier",
		"copy-time", "clone", "warmup", "window", "degraded-mark-evidence", "rules-seed-dsn-file", "named-changes", "server-commit", "repo",
		"neighbour-prefix", "mark-sql", "mark-source", "guard-sql", "guard-source"}
	for _, name := range required {
		if !given[name] {
			return fmt.Errorf("-%s is required to start a campaign", name)
		}
	}
	// The guard and the check refuse an empty prefix, which would admit every database and instance.
	for _, p := range []struct{ flag, value string }{{"instance-prefix", cfg.InstancePrefix}, {"neighbour-prefix", cfg.NeighbourPrefix}} {
		if p.value == "" {
			return fmt.Errorf("-%s is empty: the guard and the recall check take a literal prefix, never an empty one", p.flag)
		}
	}
	var err error
	if cfg.StorageCap, cfg.StorageCapSource, err = campaignStorageCap(in.storageCap, in.storageCapSource); err != nil {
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
	if cfg.Schedule != "" {
		sched, err := readMixSchedule(cfg.Schedule)
		if err != nil {
			return err
		}
		if cfg.Window%campaignDuration(time.Minute) != 0 || cfg.Window > campaignDuration(time.Hour) {
			return fmt.Errorf("-window %s is not whole minutes up to 1h: the measured step replays minutes of the schedule's one hour", time.Duration(cfg.Window))
		}
		cfg.ScheduleStart = scheduleWindowStart(sched.doc.BusiestMinute, time.Duration(cfg.Window))
	}
	switch {
	case cfg.RecallOnly && !cfg.DryRun:
		return errors.New("-recall-only goes with -dry-run: it is the dry run's recall part alone")
	case cfg.DryRun && cfg.HubGrowth != "":
		return errors.New("-hub-growth is refused with -dry-run: the dry run measures the hub store's growth itself")
	case !cfg.DryRun && cfg.HubGrowth == "":
		return errors.New("-hub-growth is required: the dry run's hub-growth.json, each stream's measured growth by which each run's hub claims are sized")
	case cfg.DryRun && cfg.DegradedCauses != "":
		return errors.New("-degraded-causes is refused with -dry-run: the dry run posts each search route's degraded causes itself")
	case !cfg.DryRun && cfg.DegradedCauses == "":
		return errors.New("-degraded-causes is required: the dry run's degraded-causes.json, each search route's degraded answers by cause, read before any run starts")
	case cfg.DryRun && cfg.DryRunSteps != "":
		return errors.New("-dry-run-steps is refused with -dry-run: the dry run's own prepared copy times its steps at multiple 1")
	case !cfg.DryRun && cfg.DryRunSteps == "":
		return errors.New("-dry-run-steps is required: the dry run's prepare.json, each step's start and end at multiple 1, posted with each question for the window's ruling")
	case cfg.StepOneSessions <= 0:
		return fmt.Errorf("-step-one-sessions %d must be above 0", cfg.StepOneSessions)
	}
	if cfg.HubGrowth != "" {
		hub, _, err := readStepFile[campaignHubFile](cfg.HubGrowth, "hub growth", "the dry run's hub-growth.json", false)
		if err == nil {
			err = hub.check(cfg.HubGrowth)
		}
		if err != nil {
			return fmt.Errorf("-hub-growth: %w", err)
		}
		cfg.Hub = &hub
	}
	if cfg.DegradedCauses != "" {
		degraded, _, err := readStepFile[campaignDegraded](cfg.DegradedCauses, "degraded causes", "the dry run's degraded-causes.json", false)
		if err == nil {
			err = degraded.check(cfg.DegradedCauses)
		}
		if err != nil {
			return fmt.Errorf("-degraded-causes: %w", err)
		}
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
	if err != nil {
		return err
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
	if cfg.JobDeadline <= campaignDuration(campaignDeleteAfter) {
		return fmt.Errorf("-job-deadline %s does not outlast an instance's life of %s: every pod of a copy's or a run's Job, its runner among them, takes the Job's deadline and must outlive the instance it makes", time.Duration(cfg.JobDeadline), campaignDeleteAfter)
	}
	if cfg.Warmup < campaignMinWarmup {
		return fmt.Errorf("-warmup %s is under the %s a run warms up at the ten-times rate at least", time.Duration(cfg.Warmup), time.Duration(campaignMinWarmup))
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
	for _, f := range strings.Split(in.headroom, ",") {
		if in.headroom == "" {
			break
		}
		if v, err := strconv.ParseFloat(f, 64); err != nil || v <= 1 {
			return fmt.Errorf("-headroom %q: the factor %q is not a number above 1", in.headroom, f)
		}
		cfg.Headroom = append(cfg.Headroom, f)
	}
	if cfg.HeadroomDuration <= 0 && len(cfg.Headroom) > 0 {
		return errors.New("-headroom-duration must be above 0 with headroom factors")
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
		needs("neighbour-tier", alone && cfg.NeighbourTier == "", "the table holds a shape alone, priced with the instance its neighbours would take"),
		needs("hyperdisk-copy-tier", hyperdisk && cfg.HyperdiskTier == "", "the table holds a Hyperdisk shape, whose copy is built on the largest tier of its series"),
		needs("prewarm-duration and -prewarm-at", restarts && (cfg.PrewarmDuration <= 0 || cfg.PrewarmAt <= 0), "the table holds a shape with restarts, each a step of -prewarm-duration restarted -prewarm-at into it"),
	} {
		if err != nil {
			return err
		}
	}
	if cfg.RecallTestPackage != "" && len(cfg.RecallTestFiles) == 0 {
		cfg.RecallTestFiles = campaignRecallTestFiles
	}
	if err := checkRecallInputs(cfg); err != nil {
		return err
	}
	if len(in.values) > 0 && cfg.RecallCommand == "" && cfg.RecallTestPackage == "" {
		return errors.New("-recall-value goes with a recall check, -recall-command or -recall-test-package")
	}
	if !(cfg.PrewarmSessionMiBps > 0 && cfg.PrewarmProbeMs > 0) {
		return fmt.Errorf("-prewarm-session-mibps %g and -prewarm-probe-ms %g must be above 0: a restart's session count is computed from them", cfg.PrewarmSessionMiBps, cfg.PrewarmProbeMs)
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
	for _, a := range []struct {
		flag, file string
		into       *[]string
		allowEnv   bool
	}{{"up-args", in.upArgs, &cfg.UpArgs, false}, {"replay-args", in.replayArgs, &cfg.ReplayArgs, false}, {"prepare-args", in.prepareArgs, &cfg.PrepareArgs, true}} {
		if *a.into, err = readCampaignArgs(a.flag, a.file, a.allowEnv); err != nil {
			return err
		}
	}
	dump := &campaignDump{Index: 1, Bucket: in.bucket, Prefix: in.prefix, Snapshot: in.snapshot, ServerCommit: cfg.ServerCommit}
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
		c.say("a rehearsal (%s): it runs with no schedule, writes no counted run, and its records are not the dry run's", cfg.Rehearsal)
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
	if cfg.Table, err = keep(in.table, "table.json"); err != nil {
		return err
	}
	if cfg.APrimeSQL, err = keep(in.aprimeSQL, "aprime.sql"); err != nil {
		return err
	}
	if cfg.NeighbourProfile, err = keep(in.neighbourProfile, "neighbour-profile.json"); err != nil {
		return err
	}
	if cfg.NeighbourTier, err = keep(cfg.NeighbourTier, "neighbour-tier.json"); err != nil {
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
	}{{&cfg.HubGrowth, "hub-growth.json"}, {&cfg.DegradedCauses, campaignDegradedFile}, {&cfg.DryRunSteps, "dry-run-steps.json"}, {&cfg.TenTimesSteps, "ten-times-steps.json"}} {
		if *k.into, err = keep(*k.into, k.name); err != nil {
			return err
		}
	}
	if cfg.MarkSQL, err = keep(cfg.MarkSQL, "mark.sql"); err != nil {
		return err
	}
	if cfg.GuardSQL, err = keep(cfg.GuardSQL, "guard.sql"); err != nil {
		return err
	}
	// Each run's shape.json names the schedule by its file name, so it is kept under its own.
	if cfg.Schedule, err = keep(cfg.Schedule, filepath.Base(cfg.Schedule)); err != nil {
		return err
	}
	// cluster.sh's prepare records the manifest by its file name, so it is kept under its own.
	if in.seedManifest != "" {
		if err := os.MkdirAll(filepath.Join(inputs, "seed"), 0o755); err != nil {
			return err
		}
		if dump.SeedManifest, err = keep(in.seedManifest, filepath.Join("seed", filepath.Base(in.seedManifest))); err != nil {
			return err
		}
	}
	// The check's first version: the psql reference's files, kept, or the Go test's own files at the
	// server commit, which a dry run must have run with every input this campaign passes.
	var version *campaignRecallVersion
	switch {
	case cfg.RecallCommand != "":
		if version, err = c.keepPsqlVersion(cfg.RecallCommand, cfg.RecallInputs, cfg.RecallCommit); err != nil {
			return err
		}
		cfg.RecallCommand, cfg.RecallInputs = version.Command, version.Inputs
	case cfg.RecallTestPackage != "":
		if version, err = goTestVersion(ctx, c.tools, cfg, cfg.ServerCommit); err != nil {
			return err
		}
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
	id := make([]byte, 2)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	c.table = table
	c.st = &campaignState{Schema: campaignSchema, ID: "c" + hex.EncodeToString(id), StartedAt: c.now(), Config: cfg, RecallVersions: versions,
		Dumps: []*campaignDump{dump}, SecondRun: in.secondRun,
		FailureStops: map[string]string{}}
	return c.save()
}

// checkRecallInputs refuses a recall check given by halves: the psql reference with its files, their
// source and full commit, or the Go test with its test's name, its pod's architecture and the build
// lock, never both; with either, the check's given time and each of the 26 constants (the 20
// depths, and the T, cap and R of documents and of comments), those unmapped named. The dry run,
// which runs the check, needs one, and gives each name the head does not map its stand-in
// (-dry-run-stand-in); a counted campaign takes none.
func checkRecallInputs(cfg campaignConfig) error {
	psql, binary := cfg.RecallCommand != "", cfg.RecallTestPackage != ""
	switch {
	case psql && binary:
		return errors.New("-recall-command and -recall-test-package are two checks: give the psql reference or the Go test, one of them")
	case psql && (len(cfg.RecallInputs) == 0 || cfg.RecallSource == "" || !campaignFullCommit(cfg.RecallCommit)):
		return fmt.Errorf("-recall-command needs its -recall-input files, -recall-source, where they were posted with their version, and -recall-commit, the full commit they came from (given %q)", cfg.RecallCommit)
	case !psql && (len(cfg.RecallInputs) > 0 || cfg.RecallSource != "" || cfg.RecallCommit != ""):
		return errors.New("-recall-input, -recall-source and -recall-commit go with -recall-command")
	case binary && (cfg.RecallTestRun == "" || cfg.RecallGOARCH == "" || cfg.RecallBuildLock == "" || cfg.RecallTestSwitch == ""):
		return errors.New("-recall-test-package needs -recall-test-run, -recall-goarch, -recall-build-lock and -recall-test-switch: the test that is the check, the recall pod's node architecture, the lock every build in the pod takes, and where INFRA-7302 posted that the test replaces the command")
	case cfg.DryRun && cfg.RecallDryRun != "":
		return errors.New("-recall-dry-run goes with a counted campaign: the dry run records its own check")
	case (psql || binary) && !cfg.DryRun && cfg.RecallDryRun == "":
		return errors.New("-recall-dry-run is required: a campaign starts only with a check version a dry run ran with every input the campaign passes, its dry-run-check.json")
	case binary && !campaignFullCommit(cfg.ServerCommit):
		return fmt.Errorf("-server-commit %q is not a full commit (40 lower-case hex digits): the recall check's test is built at it, and its record names it", cfg.ServerCommit)
	case !binary && (cfg.RecallTestRun != "" || cfg.RecallGOARCH != "" || cfg.RecallBuildLock != "" || len(cfg.RecallTestFiles) > 0):
		return errors.New("-recall-test-run, -recall-test-file, -recall-goarch and -recall-build-lock go with -recall-test-package")
	case !psql && !binary && cfg.DryRun:
		return errors.New("-dry-run runs the recall check through its route: give -recall-command or -recall-test-package")
	case !psql && !binary && (cfg.RecallTime != 0 || len(cfg.DepthConstants) > 0 || cfg.RecallDryRun != ""):
		return errors.New("-recall-time, -depth-constant and -recall-dry-run go with a recall check, -recall-command or -recall-test-package")
	case !psql && !binary:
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

// campaignDryRunCheckFile is the dry run's record of the check version it ran and the inputs it
// passed, which a campaign starts with (-recall-dry-run).
const campaignDryRunCheckFile = "dry-run-check.json"

// campaignCheckProof is campaignDryRunCheckFile: the check's version, the names of the inputs the
// dry run passed it, its given time, and the check's record; RecallOnly says the dry run was its
// recall part alone, Failure why its check did not pass, InputFault, where it refused an input the
// campaign passed, which one, and SetupStop what was not ready where it stopped at setup on a head
// without the pass indexes, neither a pass nor a failure.
type campaignCheckProof struct {
	Version    map[string]string `json:"version"`
	Inputs     []string          `json:"inputs"`
	RecallTime campaignDuration  `json:"recall_time"`
	Record     string            `json:"record"`
	RecallOnly bool              `json:"recall_only,omitempty"`
	Failure    string            `json:"failure,omitempty"`
	InputFault string            `json:"input_fault,omitempty"`
	SetupStop  string            `json:"setup_stop,omitempty"`
}

// refuseUnprovenCheck refuses a campaign whose check version v no dry run ran with every input the
// campaign passes (cfg.RecallDryRun's record), and a Go test whose dry run's time is not the time
// that bounds its Jobs here. A later version is a named fix, run by the fix route.
func refuseUnprovenCheck(cfg campaignConfig, v *campaignRecallVersion) error {
	proof, _, err := readStepFile[campaignCheckProof](cfg.RecallDryRun, "dry-run check", "a dry run's dry-run-check.json", false)
	if err == nil {
		err = checkProof(proof, cfg.RecallTestPackage != "", v)
	}
	if err != nil {
		return fmt.Errorf("-recall-dry-run: %w", err)
	}
	return nil
}

// readNeighbourSchemaArgs reads neighbour-schema's flags from file, a JSON array, refusing those the
// campaign sets.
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
		if a == "-profile" || a == "-repo" || a == "-out" {
			return nil, fmt.Errorf("-neighbour-schema-args %s gives %s, which the campaign sets itself", file, a)
		}
	}
	return args, nil
}

// campaignDigestRef is whether ref names an image by its digest.
func campaignDigestRef(ref string) bool {
	repo, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || repo == "" || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

// campaignFullCommit is whether s is a full git commit, as an image's tag names it.
func campaignFullCommit(s string) bool {
	return len(s) == 40 && strings.Trim(s, "0123456789abcdef") == ""
}

// readCampaignArgs reads a JSON array of cluster.sh args from file, refusing a flag the campaign
// sets, and --dispatch-env where a run's settings come from its shape.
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
		case slices.Contains(campaignSetFlags, a) || slices.Contains(tableFleetFlags, a):
			return nil, fmt.Errorf("-%s %s gives %s, which the campaign sets itself", flagName, file, a)
		case a == "--dispatch-env" && !allowEnv:
			return nil, fmt.Errorf("-%s %s gives --dispatch-env, which each run takes from its shape's dispatch_env and scope", flagName, file)
		}
	}
	return args, nil
}

// kubeCampaignCluster is the namespace: cluster.sh run-job --create makes a Job from the manifest
// it renders, kubectl reads its status, and job-files-fetch reads its files from Cloud Logging. A
// recall check of a test binary, which no ConfigMap of run-job holds, is cluster.sh recall run in
// this pod instead, its exit status, output, record and log kept under the state directory dir.
type kubeCampaignCluster struct {
	cfg campaignConfig
	dir string
}

func (k kubeCampaignCluster) Create(ctx context.Context, name string, args []string) error {
	if args[0] == campaignRoleRecall && slices.Contains(args, "--check-binary") {
		return k.startRecall(name, args)
	}
	cmd := exec.CommandContext(ctx, k.cfg.ClusterSh, append([]string{"run-job", "--create", "--own-names", "--name", name,
		"--namespace", k.cfg.Namespace, "--image", k.cfg.Image,
		"--active-deadline-seconds", strconv.FormatInt(int64(time.Duration(k.cfg.JobDeadline).Seconds()), 10), "--"}, args...)...)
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
	if s, ok := k.recallStatus(name); ok {
		return s, nil
	}
	cmd := exec.CommandContext(ctx, "kubectl", "-n", k.cfg.Namespace, "get", "job", name, "-o", "json")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(stderr.String(), "NotFound") {
			return campaignJobStatus{State: jobAbsent}, nil
		}
		return campaignJobStatus{}, fmt.Errorf("kubectl get job %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return campaignJobStatusOf(out)
}

// campaignJobStatusOf reads a Job's status from kubectl's JSON: ended by its Complete or Failed
// condition, running otherwise.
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
	if _, err := os.Stat(k.recallDir(name)); err == nil {
		return k.fetchRecall(name, dir)
	}
	return jobFilesFetchCommand(ctx, []string{"-project", k.cfg.Project, "-namespace", k.cfg.Namespace, "-job", name, "-run", name,
		"-from", stampUTC(from), "-to", stampUTC(to), "-out", dir}, googleTokenSource, loggingQuota)
}

// recallDir is where cluster.sh recall of the check name, run in this pod, keeps its pid, its exit
// status and its output, and under root, its CLUSTER_ROOT, its record and log.
func (k kubeCampaignCluster) recallDir(name string) string {
	return filepath.Join(k.dir, "recall-local", name)
}

// startRecall runs cluster.sh recall for the check name in this pod, under that run name, with the
// loadtest image and the harness loadgen that frames its files, in a process group of its own so a
// stop of the campaign leaves the check and its Job's clean-up to end; once it ends here, its exit
// status is kept beside its output.
func (k kubeCampaignCluster) startRecall(name string, args []string) error {
	dir := k.recallDir(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	out, err := os.Create(filepath.Join(dir, "cluster-sh.log"))
	if err != nil {
		return err
	}
	cmd := exec.Command(k.cfg.ClusterSh, append(slices.Clone(args), "--name", name, "--image", k.cfg.Image)...)
	cmd.Env = append(os.Environ(), "LOADTEST_RUN_NAME="+name, "LOADTEST_CLUSTER_ROOT="+filepath.Join(dir, "root"), "LOADTEST_CLUSTER_LOADGEN="+k.cfg.HarnessLoadgen)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		return fmt.Errorf("cluster.sh recall: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644); err != nil {
		return err
	}
	go func() {
		code := 0
		if err := cmd.Wait(); err != nil {
			code = -1
			if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
				code = exit.ExitCode()
			}
		}
		_ = out.Close()
		_ = os.WriteFile(filepath.Join(dir, "exit"), []byte(strconv.Itoa(code)), 0o644)
	}()
	return nil
}

// recallStatus is the state of cluster.sh recall run here for the check name, and whether it was: its
// kept exit status, else running while its process lives; one whose process went with an earlier
// campaign's ended where it left its record, and failed where it left none.
func (k kubeCampaignCluster) recallStatus(name string) (campaignJobStatus, bool) {
	dir := k.recallDir(name)
	if _, err := os.Stat(dir); err != nil {
		return campaignJobStatus{}, false
	}
	if b, err := os.ReadFile(filepath.Join(dir, "exit")); err == nil {
		if code := strings.TrimSpace(string(b)); code != "0" {
			log, _ := os.ReadFile(filepath.Join(dir, "cluster-sh.log"))
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			return campaignJobStatus{State: jobFailed, Reason: fmt.Sprintf("cluster.sh recall exited %s: %s", code, lines[len(lines)-1])}, true
		}
		return campaignJobStatus{State: jobSucceeded}, true
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		if pid, err := strconv.Atoi(string(b)); err == nil && syscall.Kill(pid, 0) == nil {
			return campaignJobStatus{State: jobRunning}, true
		}
	}
	if found, _ := filepath.Glob(filepath.Join(dir, "root", "recall", "*", campaignRecallFile)); len(found) > 0 {
		return campaignJobStatus{State: jobSucceeded}, true
	}
	return campaignJobStatus{State: jobFailed, Reason: "cluster.sh recall ended with no exit status kept and no record: the campaign that ran it went while it ran"}, true
}

// fetchRecall copies the record and the log cluster.sh recall run here for the check name kept into
// dir; a check that left none gave no result.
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

// kubectl runs kubectl in the namespace and gives its output, trimmed.
func (k kubeCampaignCluster) kubectl(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"-n", k.cfg.Namespace}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("kubectl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (k kubeCampaignCluster) Room(ctx context.Context, runs []string) (campaignRoom, error) {
	var room campaignRoom
	out, err := k.kubectl(ctx, "get", "resourcequota", "-o", "json")
	if err != nil {
		return room, err
	}
	var quotas struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Hard map[string]string `json:"hard"`
				Used map[string]string `json:"used"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &quotas); err != nil {
		return room, fmt.Errorf("kubectl get resourcequota: %w", err)
	}
	var from []string
	for _, q := range quotas.Items {
		for resource, least := range map[string]**float64{"requests.storage": &room.Storage, "persistentvolumeclaims": &room.Claims} {
			hard, ok := q.Status.Hard[resource]
			if !ok {
				continue
			}
			h, err := parseMemoryQuantity(hard)
			u := 0.0
			if used, ok := q.Status.Used[resource]; ok && err == nil {
				u, err = parseMemoryQuantity(used)
			}
			if err != nil {
				return room, fmt.Errorf("the ResourceQuota %s's %s: %w", q.Metadata.Name, resource, err)
			}
			if free := h - u; *least == nil || free < **least {
				*least = &free
			}
			from = append(from, q.Metadata.Name+"'s "+resource)
		}
	}
	slices.Sort(from)
	room.From = "the ResourceQuota " + strings.Join(slices.Compact(from), ", ")
	if len(runs) == 0 {
		return room, nil
	}
	out, err = k.kubectl(ctx, "get", "pvc", "-l", "dispatch-loadtest/run in ("+strings.Join(runs, ",")+")", "-o", "json")
	if err != nil {
		return room, err
	}
	var claims struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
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
		run := pvc.Metadata.Labels["dispatch-loadtest/run"]
		b, err := parseMemoryQuantity(pvc.Spec.Resources.Requests["storage"])
		if err != nil {
			return room, fmt.Errorf("the run %s's PVC's storage request: %w", run, err)
		}
		held := room.Bound[run]
		room.Bound[run] = campaignClaims{Bytes: held.Bytes + b, Count: held.Count + 1}
	}
	return room, nil
}

// runner is the runner pod of run name.
func (k kubeCampaignCluster) runner(ctx context.Context, name string) (string, error) {
	return k.kubectl(ctx, "get", "pods", "-l", "dispatch-loadtest/run="+name+",dispatch-loadtest/role=runner", "-o", "jsonpath={.items[0].metadata.name}")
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

// touchStep touches file in the directory of the prewarm step run name's runner is in, as
// /work/steps/current names it, and gives that step, "" where the runner is in none.
func (k kubeCampaignCluster) touchStep(ctx context.Context, name, file string) (string, error) {
	pod, err := k.runner(ctx, name)
	if err != nil {
		return "", err
	}
	current, err := k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "cat", "/work/steps/current")
	if err != nil || !strings.HasPrefix(current, "prewarm-") {
		return "", err
	}
	_, err = k.kubectl(ctx, "exec", pod, "-c", "runner", "--", "touch", "/work/steps/"+current+"/"+file)
	return current, err
}

func (k kubeCampaignCluster) Paused(ctx context.Context, name string) (bool, error) {
	pod, err := k.runner(ctx, name)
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

// podCampaignTools runs the campaign's commands in this process, as the issue pod's identity.
type podCampaignTools struct{}

// campaignCommands are the loadgen commands the campaign runs in the pod.
var campaignCommands = map[string]func([]string) error{
	"judge": runJudge, "neighbour-cpu": runNeighbourCPU, "shape-price": runShapePrice,
	"shapes-report": runShapesReport, "campaign-plan": runCampaignPlan, "neighbour-schema": runNeighbourSchema,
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

// campaignMigrations is where the server's store migrations live in the repository.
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
	list, err := git("ls-tree", "-r", "--name-only", commit, "--", campaignMigrations)
	if err != nil {
		return nil, err
	}
	migrations := map[string]string{}
	for _, path := range strings.Fields(list) {
		if !strings.HasSuffix(path, ".up.sql") {
			continue
		}
		text, err := git("show", commit+":"+path)
		if err != nil {
			return nil, err
		}
		if strings.Contains(text, "related_checks") {
			migrations[path] = text
		}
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
		u := campaignSQLAdmin + "/projects/" + url.PathEscape(project) + "/instances?filter=" + url.QueryEscape("name:"+prefix)
		if page != "" {
			u += "&pageToken=" + url.QueryEscape(page)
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

func (podCampaignTools) MeaningBounds(ctx context.Context, binary, repo, commit string, constants []string) (string, error) {
	args := []string{"meaning-bounds", "-repo", repo, "-commit", commit}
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

// newHead takes the campaign up at a new head from dump from on: after a recall check missed there,
// the new commit's depths must each be at least the missed commit's and one of them higher; for a
// server-code fix (fix, its reference) the new commit is the fix, whatever its depths. The base and
// the checks are read again before the next dump's first create.
func (c *campaign) newHead(ctx context.Context, from *campaignDump, server, base, image, fix string) error {
	switch {
	case !campaignDigestRef(image):
		return fmt.Errorf("-dispatch-image %q is not REF@sha256:<64 hex digits>: a Job runs an image by digest", image)
	case !campaignFullCommit(base):
		return fmt.Errorf("-base-commit %q is not a full commit (40 lower-case hex digits): its image is tagged with the full commit", base)
	case c.st.Config.RecallTestPackage != "" && !campaignFullCommit(server):
		return fmt.Errorf("-server-commit %q is not a full commit (40 lower-case hex digits): the recall check's test is built at it, and its record names it", server)
	}
	_, _, depths, err := c.meaningAt(ctx, server)
	if err != nil {
		return err
	}
	if fix == "" {
		higher := false
		for _, name := range slices.Sorted(maps.Keys(c.st.Config.DepthConstants)) {
			// The check's other inputs neither need raising nor block a raise.
			if slices.Contains(campaignCheckInputs, name) {
				continue
			}
			was, now := from.Depths[name], depths[name]
			if now < was {
				return fmt.Errorf("-server-commit %s lowers the depth %s (%s) from %d at the missed commit %s to %d", server, name, c.st.Config.DepthConstants[name], was, from.ServerCommit, now)
			}
			higher = higher || now > was
		}
		if !higher {
			return fmt.Errorf("-server-commit %s raises no depth over the missed commit %s's (%v there, %v here), so its recall check would miss again", server, from.ServerCommit, from.Depths, depths)
		}
	}
	c.st.Config.ServerCommit, c.st.Config.BaseCommit, c.st.Config.DispatchImage = server, base, image
	c.st.Checks = nil
	c.say("the next dump runs at server commit %s, depths %v (dump %d's commit %s's were %v)%s", server, depths, from.Index, from.ServerCommit, from.Depths,
		map[bool]string{true: "", false: ", the server-code fix " + fix}[fix == ""])
	return nil
}

// constants maps each of the check's inputs read from the server build to its constant PKG.NAME:
// -depth-constant's and each check version's own.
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

// meaningAt reads meaning-bounds at a head's commit: its exact-read bounds, its record, and there
// each of the check's depths and other constants, by its name, as its constant's value.
func (c *campaign) meaningAt(ctx context.Context, commit string) ([]string, json.RawMessage, map[string]int64, error) {
	cfg := c.st.Config
	mapped := c.constants()
	names := slices.Sorted(maps.Keys(mapped))
	// Two depths may share a constant, which meaning-bounds reads once.
	constants := slices.Compact(slices.Sorted(maps.Values(mapped)))
	out, err := c.tools.MeaningBounds(ctx, cfg.HarnessLoadgen, cfg.Repo, commit, constants)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("meaning-bounds at the head's commit %s: %w", commit, err)
	}
	bounds, record, err := parseMeaningBounds(out)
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

// parseMeaningBounds reads meaning-bounds' output: its first line, one -bound KIND>N or
// -bound KIND>=N for each kind, each read as graph-walkable's -bound reads it, and after it the JSON
// record of how each bound was read. Each bound is kept as given, its comparison with it.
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

func (podCampaignTools) UnruledTables(ctx context.Context, dsnFile string) ([]string, error) {
	b, err := os.ReadFile(dsnFile)
	if err != nil {
		return nil, err
	}
	database, err := store.Open(ctx, strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("open the seed: %w", err)
	}
	defer database.Pool.Close()
	return copyTablesWithNoRule(ctx, database.Pool)
}

// BuildRecallTest builds the Go test package pkg at the server commit server, in a git worktree of
// repo removed after, with the test's own files (files, each a file or a directory ending in /) taken
// whole from the commit from where it is another, static (CGO_ENABLED=0) for linux and goarch, with
// go test -c -p 2 since the pod's memory is shared, into out through a file renamed over it, so a cut
// build leaves no binary. It holds the lock file lock throughout, so no other build in the pod runs
// beside it.
func (podCampaignTools) BuildRecallTest(ctx context.Context, repo, server, from string, files []string, pkg, goarch, lock, out string) error {
	held, err := os.OpenFile(lock, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("the build lock %s: %w", lock, err)
	}
	run := func(dir string, env []string, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(b)))
		}
		return nil
	}
	tmp, err := os.MkdirTemp("", "recall-build-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	if err := run(repo, nil, "git", "worktree", "add", "--detach", tree, server); err != nil {
		return err
	}
	defer func() { _ = run(repo, nil, "git", "worktree", "remove", "--force", tree) }()
	if from != server {
		// A file the test's own files at from no longer hold goes too.
		if err := run(tree, nil, "git", append([]string{"rm", "-r", "-q", "--ignore-unmatch", "--"}, files...)...); err != nil {
			return err
		}
		if err := run(tree, nil, "git", append([]string{"checkout", from, "--"}, files...)...); err != nil {
			return err
		}
	}
	if err := run(tree, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=" + goarch}, "go", "test", "-c", "-p", "2", "-o", out+".tmp", pkg); err != nil {
		return err
	}
	return os.Rename(out+".tmp", out)
}

// RecallTestFiles gives each file under paths (a file, or a directory ending in /) at commit in
// repo, by its path, the sha256 of its content, refusing a path that names no file there.
func (podCampaignTools) RecallTestFiles(ctx context.Context, repo, commit string, paths []string) (map[string]string, error) {
	git := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = repo
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}
	files := map[string]string{}
	for _, p := range paths {
		list, err := git("ls-tree", "-r", "-z", "--name-only", commit, "--", p)
		if err != nil {
			return nil, err
		}
		names := strings.FieldsFunc(string(list), func(r rune) bool { return r == 0 })
		if len(names) == 0 {
			return nil, fmt.Errorf("%s names no file at %s in %s", p, commit, repo)
		}
		for _, name := range names {
			b, err := git("cat-file", "blob", commit+":"+name)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(b)
			files[name] = hex.EncodeToString(sum[:])
		}
	}
	return files, nil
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

// lastLines is s's last n lines, joined by spaces.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], " ")
}
