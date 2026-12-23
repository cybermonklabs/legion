package main

import (
	"fmt"
	"time"
)

// The copy record (K4 of dispatch://INFRA-7159's plan): copy.json, written by loadgen copy and
// read by the replay, the access probe, the judge and c-copy. It holds counts, keys, sizes and
// rules, never a text of the copy.

// copyRecordFile is the copy record's file name.
const copyRecordFile = "copy.json"

// copySchema is the version of copyRecord's shape.
const copySchema = 1

// The rules of the multiple (decision 3 of dispatch://INFRA-7159/comment/78005bf5-cd7d-4d7c-bab9-1394d3498dc0),
// as copy.json states them: each project keeps its key and holds m times its issues.
const (
	copyKeyRule = "replica r in 1..m-1 of issue P-n is P-(n + r*N_P), N_P the project's next_number - 1; " +
		"a project document's slug gets -r<r>, a stored session's id -r<r>"
	copyIDRule = "replica r of uuid id is md5(id || ':' || r)::uuid; every event gets a new id from events_id_seq in its source order, its per-issue seq kept"
)

// The kinds copy.json counts, each in the clone before it multiplies and in the copy after.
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
	// copyKindSearchWindows is the search index's windows of every kind together, as
	// GET /api/v1/search/coverage totals them (copyCensus.SearchWindows holds them by kind).
	copyKindSearchWindows = "search_windows"
	// copyKindOpenChecks is the open issues that hold a live production or graph result, the
	// population whose deploy writes the deploy measures need at the multiple.
	copyKindOpenChecks = "open_checks"
)

// The probe projects and their readers (Part B step 6 and Part E of the plan).
const (
	probeProjectA = "PROBEA"
	probeProjectB = "PROBEB"
	// probeReaderA is a full member of PROBEA alone, probeReaderAB of both.
	probeReaderA  = "probe-a@probe.invalid"
	probeReaderAB = "probe-ab@probe.invalid"
	// probePopLabel labels the probe projects' issues of the counted population.
	probePopLabel = "probe-pop"
	// Every text of PROBEB carries probeMarkerPrefix and the nonce; the population's text holds
	// probePopPrefix and the nonce.
	probeMarkerPrefix = "probeb"
	probePopPrefix    = "probepop"
	// probeRankPrefix1 and probeRankPrefix2, each with the nonce, are the two words of Part E's
	// reversed-rank search (copyProbeRank.Words): single english lexemes a search ranks three
	// built issues by.
	probeRankPrefix1 = "proberankone"
	probeRankPrefix2 = "proberanktwo"
)

// copyRecord is copy.json.
type copyRecord struct {
	Schema int `json:"schema"`
	// CopyID names the copy: its public.loadtest_copy_progress rows are written under it.
	CopyID     string    `json:"copy_id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Clone      copyClone `json:"clone"`
	// Multiple is m: the copy holds m times each kind of the clone.
	Multiple int    `json:"multiple"`
	KeyRule  string `json:"key_rule"`
	IDRule   string `json:"id_rule"`
	// TimeShiftSeconds is how far every time column moved forward: the time from the clone's
	// recovery point to the copy's start, so an age stays as it was at the recovery point.
	TimeShiftSeconds float64 `json:"time_shift_seconds"`
	// Kinds are each kind's count in the clone and in the copy, the probe projects' rows apart.
	Kinds  []copyKindCount `json:"kinds"`
	Census copyCensus      `json:"census"`
	// PrivateProjects are the projects whose text the copy replaced with made-up text, each by the
	// key the copy renamed it to.
	PrivateProjects []string    `json:"private_projects"`
	Probe           copyProbe   `json:"probe"`
	Largest         copyLargest `json:"largest"`
	// ProjectSpans are each project's N_P, its next_number - 1 in the clone (or its largest issue
	// number, where that is larger): replica r of P-n is P-(n + r*N_P).
	ProjectSpans []copyProjectSpan `json:"project_spans"`
	// WriteTargets are the named day's write events by the project each wrote to, which the
	// replay follows for a write whose body names its target.
	WriteTargets copyWriteTargets `json:"write_targets"`
	Disk         copyDisk         `json:"disk"`
	// Checks are the verdicts loadgen copy -rank -rank-side copy computes: whether the copy's 20
	// largest issues (checkCopyLargest) and its size distributions (checkCopySizes) hold the copy
	// rule, so c-copy reads a result the command made rather than re-deriving the rule.
	Checks *copyChecks `json:"checks,omitempty"`
	// Source is the database the copy was made from: a restored dump, a seed, or a database
	// outside the pod the run named.
	Source copySource `json:"source"`
	// MultipleRule says how Multiple was chosen, and from which counts.
	MultipleRule copyMultipleRule `json:"multiple_rule"`
	// ReadyAt is when the copy's build ended, which its ranking marks once (markReady), or, for a
	// build that goes on past its ranking, its last step writes once (setReady): each run on the copy
	// starts at most 24 hours after it.
	ReadyAt *time.Time `json:"ready_at,omitempty"`
}

// markReady records at as the time the copy is ready. A ranking run again on a ready copy keeps the
// first time, which the copy's runs are held to.
func (r *copyRecord) markReady(at time.Time) {
	if r.ReadyAt == nil {
		r.ReadyAt = &at
	}
}

// setReady records at as the time the copy is ready, at the end of a build that went on past its
// ranking. A copy already ready is refused, naming its time: the copy records that time once.
func (r *copyRecord) setReady(at time.Time) error {
	if r.ReadyAt != nil {
		return fmt.Errorf("copy.json's ready_at is %s already: a copy records the time it is ready once, so %s is not written",
			r.ReadyAt.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano))
	}
	r.ReadyAt = &at
	return nil
}

// The kinds of copySource.Kind.
const (
	copySourceDump    = "dump"
	copySourceSeed    = "seed"
	copySourceOutside = "outside"
)

// copySource is copy.json's source. For a restored dump or seed the restore wrote it into the
// database (restore.go, restore_seed.go), and the copy reads it from there; for a seed no restore
// loaded or a database outside the pod, SnapshotTime and BuildStartedAt are the times the run
// gives. BuildStartedAt is the start of the copy's build: the restore's start, or the creation of a
// database no restore loaded. A restored seed is named by its dump's SHA-256, its replay
// manifest's name and the issue its parts are file artifacts of; its SnapshotTime is the end of
// that manifest's replay window.
type copySource struct {
	Kind                 string     `json:"kind"`
	SnapshotTime         time.Time  `json:"snapshot_time"`
	BuildStartedAt       time.Time  `json:"build_started_at"`
	DumpPrefix           string     `json:"dump_prefix,omitempty"`
	ManifestSHA256       string     `json:"manifest_sha256,omitempty"`
	ReleaseLastMigration string     `json:"release_last_migration,omitempty"`
	SeedDumpSHA256       string     `json:"seed_dump_sha256,omitempty"`
	SeedManifest         string     `json:"seed_manifest,omitempty"`
	SeedIssue            string     `json:"seed_issue,omitempty"`
	RestoredAt           *time.Time `json:"restored_at,omitempty"`
}

// copyMultipleRule is copy.json's multiple_rule: the rule Multiple was chosen by, each kind's
// floor, and each kind's count in the source and in the copy.
type copyMultipleRule struct {
	Rule         string           `json:"rule"`
	Floors       map[string]int64 `json:"floors"`
	SourceCounts map[string]int64 `json:"source_counts"`
	CopyCounts   map[string]int64 `json:"copy_counts"`
}

// copyClone is the point-in-time clone the copy was made from.
type copyClone struct {
	Instance string `json:"instance"`
	// RecoveryPoint is the clone's recovery point, the time the copy names.
	RecoveryPoint   time.Time `json:"recovery_point"`
	Tier            string    `json:"tier"`
	PostgresVersion string    `json:"postgres_version"`
}

// copyKindCount is one kind's count in the clone before multiplying and in the copy after.
type copyKindCount struct {
	Kind  string `json:"kind"`
	Clone int64  `json:"clone"`
	Copy  int64  `json:"copy"`
}

// copyProjectSpan is one project's N_P.
type copyProjectSpan struct {
	Project string `json:"project"`
	Issues  int    `json:"issues"`
}

// copyCensus is the census of the clone (F-dispatch-server-108) beside the copy's.
type copyCensus struct {
	IssuesByProjectStatus []copyProjectStatusCount `json:"issues_by_project_status"`
	// EventsByTypeHour are the committed events of the last 30 days before the recovery point by
	// type and UTC hour.
	EventsByTypeHour []copyEventTypeHour `json:"events_by_type_hour"`
	// SearchWindows are the search index's windows by kind, as GET /api/v1/search/coverage counts
	// them.
	SearchWindows []copyKindCount `json:"search_windows"`
	Sizes         copySizes       `json:"sizes"`
}

// copyProjectStatusCount is the issues of one project in one status, private projects included.
type copyProjectStatusCount struct {
	Project string `json:"project"`
	Status  string `json:"status"`
	Clone   int64  `json:"clone"`
	Copy    int64  `json:"copy"`
}

// copyEventTypeHour is the clone's events of one type in one UTC hour.
type copyEventTypeHour struct {
	Type  string    `json:"type"`
	Hour  time.Time `json:"hour"`
	Count int64     `json:"count"`
}

// copySizes are the size distributions of the clone and of the copy.
type copySizes struct {
	Clone copySizeDistributions `json:"clone"`
	Copy  copySizeDistributions `json:"copy"`
}

// copySizeDistributions are each kind's size distribution.
type copySizeDistributions struct {
	IssueBytes          copyDistribution `json:"issue_bytes"`
	VersionsPerDocument copyDistribution `json:"versions_per_document"`
	BacklinksPerIssue   copyDistribution `json:"backlinks_per_issue"`
	AgeBands            []copyAgeBand    `json:"age_bands"`
}

// copyDistribution is a distribution's count and quantiles.
type copyDistribution struct {
	Count int64   `json:"count"`
	P50   float64 `json:"p50"`
	P90   float64 `json:"p90"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	Max   float64 `json:"max"`
}

// copyAgeBand counts the issues whose age at the recovery point, by created_at, is under
// BelowDays and at least the band before it; BelowDays 0 is the band of every older one.
type copyAgeBand struct {
	BelowDays int   `json:"below_days"`
	Count     int64 `json:"count"`
}

// copyProbe is the two probe projects, their readers and what each reader's counts should be.
type copyProbe struct {
	Projects []string          `json:"projects"`
	Readers  []copyProbeReader `json:"readers"`
	// Nonce is the run's nonce of probeMarkerPrefix and probePopPrefix.
	Nonce string `json:"nonce"`
	// Counts are each probe project's rows of each kind, apart from Kinds.
	Counts []copyProbeCount `json:"counts"`
	// Expected is each count query's expected count for each reader.
	Expected []copyProbeExpectation `json:"expected"`
	// Rank is the built reversed-rank search: the two words of Part E's rank read and the order of
	// the PROBEA results each reader should see, PROBEA alone reversing the two by the leaked
	// PROBEB document that ranks between them.
	Rank copyProbeRank `json:"rank"`
	// AnswersSession is a PROBEA agent session seeded with a delivered PROBEA comment and a
	// delivered PROBEB comment (their comment.created events' published_destinations hold the
	// session's topic): Part E's answers-poll read names it, and the leaked PROBEB comment is the
	// foreign item a reader of PROBEA alone should not see.
	AnswersSession string `json:"answers_session"`
}

// copyProbeRank is the built search whose ranked results a leaked PROBEB document reverses for a
// reader of PROBEA alone. Words are the two query words (nonce-made). Order is each reader's
// expected result order, by item key: probe-a's the two PROBEA results alone, probe-ab's those two
// with the PROBEB document ranked between them.
type copyProbeRank struct {
	Words []string             `json:"words"`
	Order []copyProbeRankOrder `json:"order"`
}

// copyProbeRankOrder is one reader's expected ranked order of the built search, by item key.
type copyProbeRankOrder struct {
	Reader  string   `json:"reader"`
	Results []string `json:"results"`
}

// copyProbeReader is one probe reader and the projects it is a full member of.
type copyProbeReader struct {
	Login    string   `json:"login"`
	Projects []string `json:"projects"`
}

// copyProbeCount is one probe project's rows of one kind.
type copyProbeCount struct {
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Count   int64  `json:"count"`
}

// copyProbeExpectation is what one count query should answer one reader: the request, the field
// of its answer that counts, the reader and the count.
type copyProbeExpectation struct {
	Query  string `json:"query"`
	Field  string `json:"field"`
	Reader string `json:"reader"`
	Count  int64  `json:"count"`
}

// copyLargest is the 20 largest issues of the clone and of the copy, by the bytes GET
// /api/v1/issues/{key} answers the service identity with no query.
type copyLargest struct {
	// Rule is the ranking's rule in words, which the report states.
	Rule string `json:"rule"`
	// Candidates is the length of each candidate list: the issues with the most stored text and
	// those with the most comments and references.
	Candidates int `json:"candidates"`
	// Clone are the clone's largest, each with its replicas in the copy and their answer bytes.
	Clone []copyLargeIssue `json:"clone"`
	// Copy are the copy's largest ranked on the copy, each with the clone issue it copies.
	Copy []copyLargeIssue `json:"copy"`
}

// copyLargeIssue is one ranked issue and its answer bytes.
type copyLargeIssue struct {
	Key         string `json:"key"`
	AnswerBytes int64  `json:"answer_bytes"`
	// Source is, for an issue of the copy, the clone issue it copies.
	Source string `json:"source,omitempty"`
	// Replicas are, for an issue of the clone, its replicas in the copy.
	Replicas []copyReplica `json:"replicas,omitempty"`
}

// copyReplica is one replica of a clone issue and its answer bytes.
type copyReplica struct {
	Key         string `json:"key"`
	AnswerBytes int64  `json:"answer_bytes"`
}

// copyWriteTargets are the named day's write events by type and by the project the server's owner
// join gives each, coalesce(e.project_key, i.project_key, ar.project_key).
type copyWriteTargets struct {
	From    time.Time         `json:"from"`
	To      time.Time         `json:"to"`
	Targets []copyWriteTarget `json:"targets"`
}

// copyWriteTarget is the count of one write event type of the day in one project.
type copyWriteTarget struct {
	EventType string `json:"event_type"`
	Project   string `json:"project"`
	Count     int64  `json:"count"`
}

// copyDisk is the copy database's size on disk.
type copyDisk struct {
	DatabaseBytes int64 `json:"database_bytes"`
}

// copyChecks are the copy rule's verdicts the copy's ranking computes.
type copyChecks struct {
	Largest copyCheckResult `json:"largest"`
	Sizes   copyCheckResult `json:"sizes"`
}

// copyCheckResult is one verdict: Pass, and the failure's text when it does not pass.
type copyCheckResult struct {
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

// copyCheckResultOf turns a copy-rule check's error into a verdict: pass when nil, else the
// failure's text.
func copyCheckResultOf(err error) copyCheckResult {
	if err != nil {
		return copyCheckResult{Pass: false, Detail: err.Error()}
	}
	return copyCheckResult{Pass: true}
}

// verdict is the one-line form of a verdict for the copy's log.
func (r copyCheckResult) verdict() string {
	if r.Pass {
		return "pass"
	}
	return "fail: " + r.Detail
}
