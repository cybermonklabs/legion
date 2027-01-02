package main

import (
	"fmt"
	"time"
)

const copyRecordFile = "copy.json"

const copySchema = 1

const (
	copyKeyRule = "replica r in 1..m-1 of issue P-n is P-(n + r*N_P), N_P the project's next_number - 1; " +
		"a project document's slug gets -r<r>; a session's id gets -r<r> in a replica's session columns, actors, agent topics and " +
		"session: targets, except a Legion daemon's legion-daemon:<P>, which every replica names as its source does"
	copyIDRule = "replica r of uuid id is md5(id || ':' || r)::uuid; every event gets a new id from events_id_seq in its source order, its per-issue seq kept"
)

const (
	copyKindIssues           = "issues"
	copyKindDocuments        = "artifacts"
	copyKindDocumentVersions = "artifact_versions"
	copyKindComments         = "comments"
	copyKindEvents           = "events"
	copyKindAsks             = "asks"
	copyKindResults          = "check_results"
	copyKindSessionTitles    = "session_titles"
	copyKindSessionOwners    = "session_owners"
	copyKindSearchWindows    = "search_windows"
	copyKindOpenChecks       = "open_checks"
	copyKindMeaningVectors   = "meaning_vectors"
)

const (
	probeProjectA     = "PROBEA"
	probeProjectB     = "PROBEB"
	probeReaderA      = "probe-a@probe.invalid"
	probeReaderAB     = "probe-ab@probe.invalid"
	probePopLabel     = "probe-pop"
	probeMarkerPrefix = "probeb"
	probePopPrefix    = "probepop"
	probeRankPrefix1  = "proberankone"
	probeRankPrefix2  = "proberanktwo"
)

type copyRecord struct {
	Schema            int                   `json:"schema"`
	CopyID            string                `json:"copy_id"`
	ImageMigrated     bool                  `json:"image_migrated,omitempty"`
	WriteDisplayTrees bool                  `json:"write_display_trees,omitempty"`
	FileSearch        string                `json:"file_search,omitempty"`
	StoredKeys        string                `json:"stored_keys,omitempty"`
	KeyFill           []copyKeyFillStep     `json:"key_fill,omitempty"`
	SearchSources     map[string]int64      `json:"search_sources,omitempty"`
	StartedAt         time.Time             `json:"started_at"`
	ScrubStartedAt    *time.Time            `json:"scrub_started_at,omitempty"`
	FinishedAt        time.Time             `json:"finished_at"`
	Clone             copyClone             `json:"clone"`
	Multiple          int                   `json:"multiple"`
	KeyRule           string                `json:"key_rule"`
	IDRule            string                `json:"id_rule"`
	TimeShiftSeconds  float64               `json:"time_shift_seconds"`
	Kinds             []copyKindCount       `json:"kinds"`
	Census            copyCensus            `json:"census"`
	PrivateProjects   []string              `json:"private_projects"`
	Probe             copyProbe             `json:"probe"`
	Largest           copyLargest           `json:"largest"`
	ProjectSpans      []copyProjectSpan     `json:"project_spans"`
	WriteTargets      copyWriteTargets      `json:"write_targets"`
	Disk              copyDisk              `json:"disk"`
	Checks            *copyChecks           `json:"checks,omitempty"`
	Source            copySource            `json:"source"`
	MultipleRule      copyMultipleRule      `json:"multiple_rule"`
	ReadyAt           *time.Time            `json:"ready_at,omitempty"`
	OneSourceSeed     *copyOneSourceSeed    `json:"one_source_seed,omitempty"`
	TitleCheck        *copyTitleCheckResult `json:"title_check,omitempty"`
	RoomsKept         *copyRoomsKept        `json:"rooms_kept,omitempty"`
	DumpCounts        *dumpCounts           `json:"dump_counts,omitempty"`
	Builds            copyBuilds            `json:"builds,omitzero"`
	IndexWorkers      []copyIndexWorkers    `json:"index_workers,omitempty"`
}

type copyOneSourceSeed struct {
	Inside   bool   `json:"inside"`
	Kind     string `json:"kind,omitempty"`
	TailRead int64  `json:"tail_read"`
	Multiple int    `json:"multiple"`
}

func (r *copyRecord) markReady(at time.Time) {
	if r.ReadyAt == nil {
		r.ReadyAt = &at
	}
}

func (r *copyRecord) setReady(at time.Time) error {
	if r.ReadyAt != nil {
		return fmt.Errorf("copy.json's ready_at is %s already: a copy records the time it is ready once, so %s is not written",
			r.ReadyAt.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano))
	}
	r.ReadyAt = &at
	return nil
}

const (
	copySourceDump    = "dump"
	copySourceSeed    = "seed"
	copySourceOutside = "outside"
)

type copySource struct {
	Kind                 string        `json:"kind"`
	SnapshotTime         time.Time     `json:"snapshot_time"`
	BuildStartedAt       time.Time     `json:"build_started_at"`
	DumpPrefix           string        `json:"dump_prefix,omitempty"`
	ManifestSHA256       string        `json:"manifest_sha256,omitempty"`
	ReleaseLastMigration string        `json:"release_last_migration,omitempty"`
	SeedDumpSHA256       string        `json:"seed_dump_sha256,omitempty"`
	SeedManifest         string        `json:"seed_manifest,omitempty"`
	SeedName             string        `json:"seed_name,omitempty"`
	SeedIssue            string        `json:"seed_issue,omitempty"`
	UnindexedDocuments   *int64        `json:"unindexed_documents,omitempty"`
	RestoredAt           *time.Time    `json:"restored_at,omitempty"`
	AcceptedDump         *acceptedDump `json:"accepted_dump,omitempty"`
	ScrubbedDump         *scrubbedDump `json:"scrubbed_dump,omitempty"`

	AcceptedPrivateProjects *acceptedPrivateProjects `json:"accepted_private_projects,omitempty"`
}

type copyMultipleRule struct {
	Rule         string           `json:"rule"`
	Floors       map[string]int64 `json:"floors"`
	SourceCounts map[string]int64 `json:"source_counts"`
	CopyCounts   map[string]int64 `json:"copy_counts"`
}

type copyClone struct {
	Instance        string    `json:"instance"`
	RecoveryPoint   time.Time `json:"recovery_point"`
	Tier            string    `json:"tier"`
	PostgresVersion string    `json:"postgres_version"`
}

type copyKindCount struct {
	Kind  string `json:"kind"`
	Clone int64  `json:"clone"`
	Copy  int64  `json:"copy"`
}

type copyProjectSpan struct {
	Project string `json:"project"`
	Issues  int    `json:"issues"`
}

type copyCensus struct {
	IssuesByProjectStatus []copyProjectStatusCount `json:"issues_by_project_status"`
	EventsByTypeHour      []copyEventTypeHour      `json:"events_by_type_hour"`
	SearchWindows         []copyKindCount          `json:"search_windows"`
	Sizes                 copySizes                `json:"sizes"`
	EventTypes            copyEventTypes           `json:"event_types"`
	LiveSessions          *copyLiveSessions        `json:"live_sessions,omitempty"`
}

type copyLiveSessions struct {
	Clone copyLiveSessionCount `json:"clone"`
	Copy  copyLiveSessionCount `json:"copy"`
}

type copyLiveSessionCount struct {
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	Count int64     `json:"count"`
}

type copyEventTypes struct {
	Clone copyEventTypeCounts `json:"clone"`
	Copy  copyEventTypeCounts `json:"copy"`
}

type copyEventTypeCounts struct {
	ByType map[string]int64 `json:"by_type"`
	Total  int64            `json:"total"`
}

type copyProjectStatusCount struct {
	Project string `json:"project"`
	Status  string `json:"status"`
	Clone   int64  `json:"clone"`
	Copy    int64  `json:"copy"`
}

type copyEventTypeHour struct {
	Type  string    `json:"type"`
	Hour  time.Time `json:"hour"`
	Count int64     `json:"count"`
}

const copyEventCheckStateChanged = "check.state_changed"

type copySizes struct {
	Clone copySizeDistributions `json:"clone"`
	Copy  copySizeDistributions `json:"copy"`
}

type copySizeDistributions struct {
	IssueBytes          copyDistribution `json:"issue_bytes"`
	VersionsPerDocument copyDistribution `json:"versions_per_document"`
	BacklinksPerIssue   copyDistribution `json:"backlinks_per_issue"`
	AgeBands            []copyAgeBand    `json:"age_bands"`
}

type copyDistribution struct {
	Count int64   `json:"count"`
	P50   float64 `json:"p50"`
	P90   float64 `json:"p90"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

type copyAgeBand struct {
	BelowDays int   `json:"below_days"`
	Count     int64 `json:"count"`
}

type copyProbe struct {
	Projects       []string               `json:"projects"`
	Readers        []copyProbeReader      `json:"readers"`
	Nonce          string                 `json:"nonce"`
	Counts         []copyProbeCount       `json:"counts"`
	Expected       []copyProbeExpectation `json:"expected"`
	Rank           copyProbeRank          `json:"rank"`
	AnswersSession string                 `json:"answers_session"`
}

type copyProbeRank struct {
	Words []string             `json:"words"`
	Order []copyProbeRankOrder `json:"order"`
}

type copyProbeRankOrder struct {
	Reader  string   `json:"reader"`
	Results []string `json:"results"`
}

type copyProbeReader struct {
	Login    string   `json:"login"`
	Projects []string `json:"projects"`
}

type copyProbeCount struct {
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Count   int64  `json:"count"`
}

type copyProbeExpectation struct {
	Query  string `json:"query"`
	Field  string `json:"field"`
	Reader string `json:"reader"`
	Count  int64  `json:"count"`
}

type copyLargest struct {
	Rule       string           `json:"rule"`
	Candidates int              `json:"candidates"`
	Clone      []copyLargeIssue `json:"clone"`
	Copy       []copyLargeIssue `json:"copy"`
}

type copyLargeIssue struct {
	Key         string        `json:"key"`
	AnswerBytes int64         `json:"answer_bytes"`
	Source      string        `json:"source,omitempty"`
	Replicas    []copyReplica `json:"replicas,omitempty"`
}

type copyReplica struct {
	Key         string `json:"key"`
	AnswerBytes int64  `json:"answer_bytes"`
}

type copyWriteTargets struct {
	From    time.Time         `json:"from"`
	To      time.Time         `json:"to"`
	Asked   *reportWindow     `json:"asked,omitempty"`
	Targets []copyWriteTarget `json:"targets"`
}

type copyWriteTarget struct {
	EventType string `json:"event_type"`
	Project   string `json:"project"`
	Count     int64  `json:"count"`
}

type copyDisk struct {
	DatabaseBytes int64 `json:"database_bytes"`
}

type copyChecks struct {
	Largest copyCheckResult `json:"largest"`
	Sizes   copyCheckResult `json:"sizes"`
}

type copyCheckResult struct {
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

func copyCheckResultOf(err error) copyCheckResult {
	if err != nil {
		return copyCheckResult{Pass: false, Detail: err.Error()}
	}
	return copyCheckResult{Pass: true}
}

func (r copyCheckResult) verdict() string {
	if r.Pass {
		return "pass"
	}
	return "fail: " + r.Detail
}
