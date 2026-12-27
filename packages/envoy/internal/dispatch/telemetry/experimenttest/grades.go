package experimenttest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// GradeFactsView is the name of the store's scoped grade read, which CreateGradeFacts makes as a
// stand-in. GradeCoverageTable and GradeRowsTable are the tables under it, beside LaunchTable: each
// measure's listings of a launch, and each graded run of a measure of a launch.
const (
	GradeFactsView     = telemetry.ExperimentGradeFactsRead
	GradeCoverageTable = "events.experiment_grade_coverage_fixture"
	GradeRowsTable     = "events.experiment_grade_rows_fixture"
)

const gradeCoverageTable = "CREATE TABLE IF NOT EXISTS " + GradeCoverageTable + ` (
    run_key String,
    measure String,
    covered_from Int64,
    covered_until Int64,
    listed_at Int64,
    state String,
    reason String
) ENGINE = ReplicatedMergeTree
ORDER BY (run_key, measure, covered_from)
SETTINGS replicated_deduplication_window = 0`

const gradeRowsTable = "CREATE TABLE IF NOT EXISTS " + GradeRowsTable + ` (
    run_key String,
    measure String,
    state String,
    reason String,
    repository_id UInt64,
    repo String,
    branch String,
    ` + "`commit`" + ` String,
    release_slug Nullable(String),
    release_commit Nullable(String),
    run_id String,
    run_attempt UInt32,
    pushed_at Int64,
    graded_at Nullable(Int64),
    loaded_at Nullable(Int64),
    decision_url Nullable(String),
    grade_failed Nullable(UInt8),
    checked Map(String, Float64),
    totals Map(String, Float64),
    evidence Map(String, String)
) ENGINE = ReplicatedMergeTree
ORDER BY (run_key, measure, pushed_at, run_id)
SETTINGS replicated_deduplication_window = 0`

const gradeFactsView = "CREATE OR REPLACE VIEW " + GradeFactsView + ` (
    kind String,
    project String,
    measure String,
    experiment_id String,
    run_key String,
    state Nullable(String),
    reason Nullable(String),
    covered_from Nullable(Int64),
    covered_until Nullable(Int64),
    listed_at Nullable(Int64),
    repository_id Nullable(UInt64),
    repo Nullable(String),
    branch Nullable(String),
    ` + "`commit`" + ` Nullable(String),
    release_slug Nullable(String),
    release_commit Nullable(String),
    run_id Nullable(String),
    run_attempt Nullable(UInt32),
    pushed_at Nullable(Int64),
    graded_at Nullable(Int64),
    loaded_at Nullable(Int64),
    decision_url Nullable(String),
    grade_failed Nullable(UInt8),
    checked Map(String, Float64),
    totals Map(String, Float64),
    evidence Map(String, String)
)
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH launches AS (
    SELECT project, experiment_id, run_key FROM ` + LaunchTable + `
    WHERE project = {project:String} AND experiment_id = {experiment_id:String} AND ` + wholeHoursCheck + `
)
SELECT 'coverage' AS kind, launches.project AS project, listing.measure AS measure,
    launches.experiment_id AS experiment_id, listing.run_key AS run_key,
    CAST(listing.state AS Nullable(String)) AS state, CAST(nullIf(listing.reason, '') AS Nullable(String)) AS reason,
    CAST(listing.covered_from AS Nullable(Int64)) AS covered_from, CAST(listing.covered_until AS Nullable(Int64)) AS covered_until,
    CAST(listing.listed_at AS Nullable(Int64)) AS listed_at, CAST(NULL AS Nullable(UInt64)) AS repository_id,
    CAST(NULL AS Nullable(String)) AS repo, CAST(NULL AS Nullable(String)) AS branch, CAST(NULL AS Nullable(String)) AS ` + "`commit`" + `,
    CAST(NULL AS Nullable(String)) AS release_slug, CAST(NULL AS Nullable(String)) AS release_commit,
    CAST(NULL AS Nullable(String)) AS run_id, CAST(NULL AS Nullable(UInt32)) AS run_attempt,
    CAST(NULL AS Nullable(Int64)) AS pushed_at, CAST(NULL AS Nullable(Int64)) AS graded_at,
    CAST(NULL AS Nullable(Int64)) AS loaded_at, CAST(NULL AS Nullable(String)) AS decision_url,
    CAST(NULL AS Nullable(UInt8)) AS grade_failed, CAST(map() AS Map(String, Float64)) AS checked,
    CAST(map() AS Map(String, Float64)) AS totals, CAST(map() AS Map(String, String)) AS evidence
FROM ` + GradeCoverageTable + ` AS listing
INNER JOIN launches ON launches.run_key = listing.run_key
WHERE listing.covered_from < {until:Int64} AND listing.covered_until > {since:Int64}
UNION ALL
SELECT 'grade' AS kind, launches.project AS project, graded.measure AS measure,
    launches.experiment_id AS experiment_id, graded.run_key AS run_key,
    CAST(graded.state AS Nullable(String)) AS state, CAST(nullIf(graded.reason, '') AS Nullable(String)) AS reason,
    CAST(NULL AS Nullable(Int64)) AS covered_from, CAST(NULL AS Nullable(Int64)) AS covered_until,
    CAST(NULL AS Nullable(Int64)) AS listed_at, CAST(graded.repository_id AS Nullable(UInt64)) AS repository_id,
    CAST(graded.repo AS Nullable(String)) AS repo, CAST(graded.branch AS Nullable(String)) AS branch,
    CAST(graded.` + "`commit`" + ` AS Nullable(String)) AS ` + "`commit`" + `, graded.release_slug AS release_slug,
    graded.release_commit AS release_commit, CAST(graded.run_id AS Nullable(String)) AS run_id,
    CAST(graded.run_attempt AS Nullable(UInt32)) AS run_attempt, CAST(graded.pushed_at AS Nullable(Int64)) AS pushed_at,
    graded.graded_at AS graded_at, graded.loaded_at AS loaded_at, graded.decision_url AS decision_url,
    graded.grade_failed AS grade_failed, graded.checked AS checked, graded.totals AS totals, graded.evidence AS evidence
FROM ` + GradeRowsTable + ` AS graded
INNER JOIN launches ON launches.run_key = graded.run_key
WHERE graded.pushed_at >= {since:Int64} AND graded.pushed_at < {until:Int64}`

// GradeCoverage is one listing of a measure of the launch RunKey: the period of push times
// [CoveredFrom, CoveredUntil) it covers, when it was made, and its State and Reason.
type GradeCoverage struct {
	RunKey, Measure           string
	CoveredFrom, CoveredUntil time.Time
	ListedAt                  time.Time
	State, Reason             string
}

// GradeRow is one graded run of a measure of the launch RunKey, with its State and safe Reason, its
// repository, branch, commit and release, the workflow run, its times, and the grader's checked and
// total counts and evidence statuses by key. A nil GradedAt, LoadedAt, DecisionURL or GradeFailed
// is NULL.
type GradeRow struct {
	RunKey, Measure, State, Reason string
	RepositoryID                   uint64
	Repo, Branch, Commit           string
	ReleaseSlug, ReleaseCommit     *string
	RunID                          string
	RunAttempt                     uint32
	PushedAt                       time.Time
	GradedAt, LoadedAt             *time.Time
	DecisionURL                    *string
	GradeFailed                    *bool
	Checked, Totals                map[string]float64
	Evidence                       map[string]string
}

type gradeCoverageRow struct {
	RunKey       string `json:"run_key"`
	Measure      string `json:"measure"`
	CoveredFrom  int64  `json:"covered_from"`
	CoveredUntil int64  `json:"covered_until"`
	ListedAt     int64  `json:"listed_at"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
}

type gradeFactRow struct {
	RunKey        string             `json:"run_key"`
	Measure       string             `json:"measure"`
	State         string             `json:"state"`
	Reason        string             `json:"reason"`
	RepositoryID  uint64             `json:"repository_id"`
	Repo          string             `json:"repo"`
	Branch        string             `json:"branch"`
	Commit        string             `json:"commit"`
	ReleaseSlug   *string            `json:"release_slug"`
	ReleaseCommit *string            `json:"release_commit"`
	RunID         string             `json:"run_id"`
	RunAttempt    uint32             `json:"run_attempt"`
	PushedAt      int64              `json:"pushed_at"`
	GradedAt      *int64             `json:"graded_at"`
	LoadedAt      *int64             `json:"loaded_at"`
	DecisionURL   *string            `json:"decision_url"`
	GradeFailed   *uint8             `json:"grade_failed"`
	Checked       map[string]float64 `json:"checked"`
	Totals        map[string]float64 `json:"totals"`
	Evidence      map[string]string  `json:"evidence"`
}

// CreateGradeFacts makes on store, as the login the migrations run as, the launch table and the
// two tables a test fills, and the stand-in of the scoped grade read over them, and grants
// Dispatch's read role SELECT on the read and on nothing else. The read takes the parameters
// project, experiment_id, since and until (Unix milliseconds). As the store's read, it takes whole
// UTC hours at most 168 hours apart, and refuses any other period (ClickHouse code 395). For each
// launch the project's experiment ID is bound to, it answers each listing of a measure and each
// graded run whose push time is in [since, until), each row with the project, the experiment ID and
// the launch's run key; a listing is answered when its covered period overlaps [since, until).
// An experiment ID bound to no launch of the project answers no row.
func CreateGradeFacts(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	for _, statement := range []string{
		launchTable, gradeCoverageTable, gradeRowsTable, gradeFactsView,
		"GRANT ON CLUSTER events SELECT ON " + GradeFactsView + " TO " + telemetry.RoleDispatchReader,
	} {
		exec(t, store, statement)
	}
}

// WriteGradeCoverage inserts listings into the coverage table; none is no insert.
func WriteGradeCoverage(t testing.TB, store *telemetrytest.Store, listings ...GradeCoverage) {
	t.Helper()
	rows := make([]any, len(listings))
	for i, listing := range listings {
		rows[i] = gradeCoverageRow{
			RunKey: listing.RunKey, Measure: listing.Measure, CoveredFrom: listing.CoveredFrom.UnixMilli(),
			CoveredUntil: listing.CoveredUntil.UnixMilli(), ListedAt: listing.ListedAt.UnixMilli(), State: listing.State,
			Reason: listing.Reason,
		}
	}
	insert(t, store, "INSERT INTO "+GradeCoverageTable+" FORMAT JSONEachRow\n", rows)
}

// WriteGradeRows inserts graded runs into the rows table; none is no insert.
func WriteGradeRows(t testing.TB, store *telemetrytest.Store, grades ...GradeRow) {
	t.Helper()
	rows := make([]any, len(grades))
	for i, grade := range grades {
		var failed *uint8
		if grade.GradeFailed != nil {
			failed = new(uint8(0))
			if *grade.GradeFailed {
				*failed = 1
			}
		}
		rows[i] = gradeFactRow{
			RunKey: grade.RunKey, Measure: grade.Measure, State: grade.State, Reason: grade.Reason,
			RepositoryID: grade.RepositoryID, Repo: grade.Repo, Branch: grade.Branch, Commit: grade.Commit,
			ReleaseSlug: grade.ReleaseSlug, ReleaseCommit: grade.ReleaseCommit, RunID: grade.RunID, RunAttempt: grade.RunAttempt,
			PushedAt: grade.PushedAt.UnixMilli(), GradedAt: unixMilli(grade.GradedAt), LoadedAt: unixMilli(grade.LoadedAt),
			DecisionURL: grade.DecisionURL, GradeFailed: failed, Checked: grade.Checked, Totals: grade.Totals,
			Evidence: grade.Evidence,
		}
	}
	insert(t, store, "INSERT INTO "+GradeRowsTable+" FORMAT JSONEachRow\n", rows)
}

// MarkGradeState sets the state and reason of the graded runs of runID in the rows table, as the
// store does when a grade it listed becomes conflicted, and waits for the change.
func MarkGradeState(t testing.TB, store *telemetrytest.Store, runID, state, reason string) {
	t.Helper()
	exec(t, store, "ALTER TABLE "+GradeRowsTable+" UPDATE state = "+quote(state)+", reason = "+quote(reason)+
		", checked = map(), totals = map() WHERE run_id = "+quote(runID)+" SETTINGS mutations_sync = 2")
}
