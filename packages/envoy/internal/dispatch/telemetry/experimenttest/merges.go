package experimenttest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// MergeFactsView is the name of the store's scoped merge facts read, which CreateMergeFacts makes
// as a stand-in. LaunchTable, MergeCoverageTable and MergeRowsTable are the tables under it:
// the launch each project's experiment ID is bound to (which the scoped grade read's stand-in reads
// too), each publication's coverage of a segment of a launch, and each publication's merges and
// commits of a segment.
const (
	MergeFactsView     = telemetry.ExperimentMergeFactsRead
	LaunchTable        = "events.experiment_launch_fixture"
	MergeCoverageTable = "events.experiment_merge_coverage_fixture"
	MergeRowsTable     = "events.experiment_merge_rows_fixture"
)

const launchTable = "CREATE TABLE IF NOT EXISTS " + LaunchTable + ` (
    project String,
    experiment_id String,
    run_key String
) ENGINE = ReplicatedMergeTree
ORDER BY (project, experiment_id, run_key)
SETTINGS replicated_deduplication_window = 0`

const mergeCoverageTable = "CREATE TABLE IF NOT EXISTS " + MergeCoverageTable + ` (
    run_key String,
    measure String,
    registration_version String,
    repository_id UInt64,
    repo String,
    version String,
    committed UInt8,
    covered_from Nullable(Int64),
    covered_until Nullable(Int64),
    extended_at Nullable(Int64),
    run_at DateTime64(3, 'UTC'),
    state String,
    reason String
) ENGINE = ReplicatedMergeTree
ORDER BY (run_key, measure, registration_version, repo, version)
SETTINGS replicated_deduplication_window = 0`

const mergeRowsTable = "CREATE TABLE IF NOT EXISTS " + MergeRowsTable + ` (
    kind String,
    run_key String,
    measure String,
    registration_version String,
    repository_id UInt64,
    repo String,
    version String,
    sha String,
    first_parent String,
    pr Nullable(UInt64),
    pr_state String,
    merged_at Nullable(DateTime64(3, 'UTC')),
    committed_at Nullable(DateTime64(3, 'UTC')),
    evidence String,
    files Array(Tuple(String, String, String, Nullable(UInt32), Nullable(UInt32), UInt8, Array(Tuple(String, String, Nullable(String), UInt32)), LowCardinality(String)))
) ENGINE = ReplicatedMergeTree
ORDER BY (run_key, measure, registration_version, repo, version, sha)
SETTINGS replicated_deduplication_window = 0`

const mergeFilesType = "Array(Tuple(old_path String, new_path String, status String, before_count Nullable(UInt32), " +
	"after_count Nullable(UInt32), complete UInt8, declarations Array(Tuple(side String, kind String, name Nullable(String), count UInt32)), " +
	"reason LowCardinality(String)))"

const mergeSegment = "run_key, measure, registration_version, repository_id, repo"

const mergeFactsView = "CREATE OR REPLACE VIEW " + MergeFactsView + ` (
    kind String,
    project String,
    measure String,
    experiment_id String,
    run_key String,
    registration_version String,
    repository_id UInt64,
    repo String,
    version String,
    run_at DateTime64(3, 'UTC'),
    covered_from Nullable(Int64),
    covered_until Nullable(Int64),
    extended_at Nullable(Int64),
    state Nullable(String),
    reason Nullable(String),
    sha Nullable(String),
    first_parent Nullable(String),
    pr Nullable(UInt64),
    pr_state Nullable(String),
    merged_at Nullable(DateTime64(3, 'UTC')),
    committed_at Nullable(DateTime64(3, 'UTC')),
    evidence Nullable(String),
    files ` + mergeFilesType + `
)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH launches AS (
    SELECT project, experiment_id, run_key FROM ` + LaunchTable + `
    WHERE project = {project:String} AND experiment_id = {experiment_id:String} AND ` + wholeHoursCheck + `
),
published AS (
    SELECT ` + mergeSegment + `, argMax(version, run_at) AS published_version, max(run_at) AS published_at
    FROM ` + MergeCoverageTable + `
    WHERE committed = 1 AND run_key IN (SELECT run_key FROM launches)
    GROUP BY ` + mergeSegment + `
)
SELECT 'coverage' AS kind, launches.project AS project, coverage.measure AS measure,
    launches.experiment_id AS experiment_id, coverage.run_key AS run_key,
    coverage.registration_version AS registration_version, coverage.repository_id AS repository_id,
    coverage.repo AS repo, coverage.version AS version, coverage.run_at AS run_at,
    coverage.covered_from AS covered_from, coverage.covered_until AS covered_until, coverage.extended_at AS extended_at,
    CAST(coverage.state AS Nullable(String)) AS state, CAST(nullIf(coverage.reason, '') AS Nullable(String)) AS reason,
    CAST(NULL AS Nullable(String)) AS sha, CAST(NULL AS Nullable(String)) AS first_parent, CAST(NULL AS Nullable(UInt64)) AS pr,
    CAST(NULL AS Nullable(String)) AS pr_state, CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS merged_at,
    CAST(NULL AS Nullable(DateTime64(3, 'UTC'))) AS committed_at, CAST(NULL AS Nullable(String)) AS evidence,
    CAST([] AS ` + mergeFilesType + `) AS files
FROM ` + MergeCoverageTable + ` AS coverage
INNER JOIN published ON published.run_key = coverage.run_key AND published.measure = coverage.measure AND published.registration_version = coverage.registration_version
    AND published.repository_id = coverage.repository_id AND published.repo = coverage.repo AND published.published_version = coverage.version
INNER JOIN launches ON launches.run_key = coverage.run_key
UNION ALL
SELECT facts.kind AS kind, launches.project AS project, facts.measure AS measure,
    launches.experiment_id AS experiment_id, facts.run_key AS run_key,
    facts.registration_version AS registration_version, facts.repository_id AS repository_id,
    facts.repo AS repo, facts.version AS version, published.published_at AS run_at,
    CAST(NULL AS Nullable(Int64)) AS covered_from, CAST(NULL AS Nullable(Int64)) AS covered_until,
    CAST(NULL AS Nullable(Int64)) AS extended_at, CAST(NULL AS Nullable(String)) AS state,
    CAST(NULL AS Nullable(String)) AS reason, CAST(facts.sha AS Nullable(String)) AS sha,
    CAST(facts.first_parent AS Nullable(String)) AS first_parent, facts.pr AS pr,
    CAST(nullIf(facts.pr_state, '') AS Nullable(String)) AS pr_state, facts.merged_at AS merged_at,
    facts.committed_at AS committed_at, CAST(facts.evidence AS Nullable(String)) AS evidence,
    CAST(facts.files AS ` + mergeFilesType + `) AS files
FROM ` + MergeRowsTable + ` AS facts
INNER JOIN published ON published.run_key = facts.run_key AND published.measure = facts.measure AND published.registration_version = facts.registration_version
    AND published.repository_id = facts.repository_id AND published.repo = facts.repo AND published.published_version = facts.version
INNER JOIN launches ON launches.run_key = facts.run_key
WHERE coalesce(facts.merged_at, facts.committed_at) IS NULL
    OR (toUnixTimestamp64Milli(assumeNotNull(coalesce(facts.merged_at, facts.committed_at))) >= {since:Int64}
        AND toUnixTimestamp64Milli(assumeNotNull(coalesce(facts.merged_at, facts.committed_at))) < {until:Int64})`

// MergeSegment names one segment of a launch: a registered source of one measure, the repository
// it reads, and the registration's version.
type MergeSegment struct {
	RunKey, Measure, RegistrationVersion string
	RepositoryID                         uint64
	Repo                                 string
}

// MergeCoverage is one publication's coverage row of a segment. A Committed publication is one the
// read may answer; the read answers the newest by RunAt of each segment. CoveredFrom and
// CoveredUntil bound the period of GitHub merge times it covers, half-open; nil is none.
type MergeCoverage struct {
	MergeSegment
	Version                               string
	Committed                             bool
	CoveredFrom, CoveredUntil, ExtendedAt *time.Time
	RunAt                                 time.Time
	State, Reason                         string
}

// MergeFile is one changed Lean or Rocq file of a merge or a commit. An empty path is a side that
// does not exist; a nil count is one the facts could not give. Declarations are the file's
// declarations on each side; none is an empty list. Reason is the code for a file the facts did
// not count with certainty, empty for one they did.
type MergeFile struct {
	OldPath, NewPath, Status string
	Before, After            *uint32
	Complete                 bool
	Declarations             []MergeDeclaration
	Reason                   string
}

// MergeDeclaration is one declaration of a file on one Side, before or after: its Kind, such as
// theorem or def, its full Name (nil for one with none) and its placeholder Count.
type MergeDeclaration struct {
	Side, Kind string
	Name       *string
	Count      uint32
}

// MergeRow is one merge (Kind merge, with its pull request and merge time) or one commit pushed
// outside a known pull request (Kind commit, with its PRState and commit time) of a segment's
// publication.
type MergeRow struct {
	MergeSegment
	Kind, Version, SHA, FirstParent string
	PR                              *uint64
	PRState                         string
	MergedAt, CommittedAt           *time.Time
	Evidence                        string
	Files                           []MergeFile
}

type launchRow struct {
	Project      string `json:"project"`
	ExperimentID string `json:"experiment_id"`
	RunKey       string `json:"run_key"`
}

type mergeSegmentRow struct {
	RunKey              string `json:"run_key"`
	Measure             string `json:"measure"`
	RegistrationVersion string `json:"registration_version"`
	RepositoryID        uint64 `json:"repository_id"`
	Repo                string `json:"repo"`
}

func mergeSegmentOf(segment MergeSegment) mergeSegmentRow {
	return mergeSegmentRow{
		RunKey: segment.RunKey, Measure: segment.Measure, RegistrationVersion: segment.RegistrationVersion,
		RepositoryID: segment.RepositoryID, Repo: segment.Repo,
	}
}

type mergeCoverageRow struct {
	mergeSegmentRow
	Version      string `json:"version"`
	Committed    uint8  `json:"committed"`
	CoveredFrom  *int64 `json:"covered_from"`
	CoveredUntil *int64 `json:"covered_until"`
	ExtendedAt   *int64 `json:"extended_at"`
	RunAt        string `json:"run_at"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
}

type mergeFactRow struct {
	mergeSegmentRow
	Kind        string  `json:"kind"`
	Version     string  `json:"version"`
	SHA         string  `json:"sha"`
	FirstParent string  `json:"first_parent"`
	PR          *uint64 `json:"pr"`
	PRState     string  `json:"pr_state"`
	MergedAt    *string `json:"merged_at"`
	CommittedAt *string `json:"committed_at"`
	Evidence    string  `json:"evidence"`
	Files       [][]any `json:"files"`
}

// wholeHoursCheck is the condition each scoped read's stand-in adds to its launches. It refuses
// (ClickHouse code 395) a period other than whole UTC hours at most 168 hours apart, the only
// periods the store's scoped reads take, so a test fails where Dispatch asks for another.
const wholeHoursCheck = "throwIf({since:Int64} % 3600000 != 0 OR {until:Int64} % 3600000 != 0 OR " +
	"{until:Int64} - {since:Int64} > 168 * 3600000, 'the scoped read takes whole UTC hours, at most 168 hours apart') = 0"

// CreateMergeFacts makes on store, as the login the migrations run as, the three tables a test
// fills and the stand-in of the scoped merge facts read over them, and grants Dispatch's read role
// SELECT on the read and on nothing else. The read takes the parameters project, experiment_id,
// since and until (Unix milliseconds). As the store's read, it takes whole UTC hours at most 168
// hours apart, and refuses any other period (ClickHouse code 395). For each launch the project's
// experiment ID is bound to, it answers each segment's coverage row from that segment's newest
// committed publication, and that publication's merges and commits whose time is in [since, until)
// or is not known, each row with the project, the experiment ID and the launch's run key. An
// experiment ID bound to no launch of the project answers no row; one bound to two launches answers
// the rows of both.
func CreateMergeFacts(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	for _, statement := range []string{
		launchTable, mergeCoverageTable, mergeRowsTable, mergeFactsView,
		"GRANT ON CLUSTER events SELECT ON " + MergeFactsView + " TO " + telemetry.RoleDispatchReader,
	} {
		exec(t, store, statement)
	}
}

// WriteLaunch binds the experiment ID of project to the launch runKey, for both scoped reads.
func WriteLaunch(t testing.TB, store *telemetrytest.Store, project, experimentID, runKey string) {
	t.Helper()
	insert(t, store, "INSERT INTO "+LaunchTable+" FORMAT JSONEachRow\n",
		[]any{launchRow{Project: project, ExperimentID: experimentID, RunKey: runKey}})
}

// WriteMergeCoverage inserts coverages into the coverage table; none is no insert.
func WriteMergeCoverage(t testing.TB, store *telemetrytest.Store, coverages ...MergeCoverage) {
	t.Helper()
	rows := make([]any, len(coverages))
	for i, coverage := range coverages {
		committed := uint8(0)
		if coverage.Committed {
			committed = 1
		}
		rows[i] = mergeCoverageRow{
			mergeSegmentRow: mergeSegmentOf(coverage.MergeSegment), Version: coverage.Version, Committed: committed,
			CoveredFrom: unixMilli(coverage.CoveredFrom), CoveredUntil: unixMilli(coverage.CoveredUntil),
			ExtendedAt: unixMilli(coverage.ExtendedAt), RunAt: coverage.RunAt.UTC().Format(millisecondLayout),
			State: coverage.State, Reason: coverage.Reason,
		}
	}
	insert(t, store, "INSERT INTO "+MergeCoverageTable+" FORMAT JSONEachRow\n", rows)
}

// WriteMergeRows inserts merges and commits into the rows table; none is no insert.
func WriteMergeRows(t testing.TB, store *telemetrytest.Store, merges ...MergeRow) {
	t.Helper()
	rows := make([]any, len(merges))
	for i, merge := range merges {
		files := make([][]any, len(merge.Files))
		for f, file := range merge.Files {
			complete := 0
			if file.Complete {
				complete = 1
			}
			declarations := make([][]any, len(file.Declarations))
			for d, declaration := range file.Declarations {
				declarations[d] = []any{declaration.Side, declaration.Kind, declaration.Name, declaration.Count}
			}
			files[f] = []any{file.OldPath, file.NewPath, file.Status, file.Before, file.After, complete, declarations, file.Reason}
		}
		rows[i] = mergeFactRow{
			mergeSegmentRow: mergeSegmentOf(merge.MergeSegment), Kind: merge.Kind, Version: merge.Version, SHA: merge.SHA,
			FirstParent: merge.FirstParent, PR: merge.PR, PRState: merge.PRState, MergedAt: millisecondText(merge.MergedAt),
			CommittedAt: millisecondText(merge.CommittedAt), Evidence: merge.Evidence, Files: files,
		}
	}
	insert(t, store, "INSERT INTO "+MergeRowsTable+" FORMAT JSONEachRow\n", rows)
}

func unixMilli(at *time.Time) *int64 {
	if at == nil {
		return nil
	}
	return new(at.UnixMilli())
}

func millisecondText(at *time.Time) *string {
	if at == nil {
		return nil
	}
	return new(at.UTC().Format(millisecondLayout))
}
