package telemetry

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// CIResultsRuns is the event store's record of the attempts of the CI-results workflows' runs
// (contracts.CIResultsPath, contracts.CIResultsPushPath) of some repositories, which the delivery
// reconcile's missing-run check holds Dispatch's reads to. Runs is each attempt the store holds
// whose GitHub time (updated_at, else run_started_at) is at or after the read's since and whose run
// id is above its bound, from events.ci_runs, and from each completed workflow_run marker of
// events.ci_markers that a left join by its delivery to events.github_deliveries names; an attempt
// that both name is two rows. Runs also holds each attempt only events.ci_jobs holds: its jobs, at
// least one of them at or after since, and no row of events.ci_runs of the attempt and no
// workflow_run marker of the run, so the store cannot say its workflow. Unresolved is each
// repository with such a marker received at or after since that events.github_deliveries does not
// hold, so the store cannot say whose run it completed. NewestWrittenAt is the newest write of a row
// of the repositories' CI events (events.ci_runs and events.ci_jobs above the bound, and
// events.ci_markers) at or after since, the zero time for none: the store holds every run of them
// whose events reached it before then, and none is coverage of the repositories no stored run
// shows.
type CIResultsRuns struct {
	NewestWrittenAt time.Time
	Runs            []CIResultsRun
	Unresolved      []string
}

// CIResultsRun is one attempt of a run of a CI-results workflow as the event store holds it: its
// repository (lowercase), run id, attempt (0 where GitHub sent none), workflow path, event and head
// branch, whether GitHub sent its completed workflow_run (an action of events.ci_runs, or a
// marker's), its run_started_at and updated_at (the zero time where GitHub sent none), and how many
// of its jobs events.ci_jobs holds, how many of those completed, and the newest completed_at of
// them (the zero time where none has one). An attempt only events.ci_jobs holds has no path, event
// or head branch, is not completed, and takes its run_started_at and updated_at from its jobs: the
// earliest started_at (else created_at) and the newest completed_at, started_at or created_at.
type CIResultsRun struct {
	Repository      string
	RunID           int64
	Attempt         int64
	Path            string
	Event           string
	HeadBranch      string
	Completed       bool
	RunStartedAt    time.Time
	UpdatedAt       time.Time
	Jobs            int64
	JobsCompleted   int64
	JobsCompletedAt time.Time
}

// CIResultsRuns reads the event store's record of the CI-results workflows' runs of repositories
// whose GitHub time is at or after since and whose run id is above afterRunID (CIResultsRuns), as
// the read login, each read by the sort key of its table: the attempts of events.ci_runs, once, by
// repository and run id above afterRunID, so the read does not grow with the store's history; the
// jobs of those attempts' runs in events.ci_jobs, by repository and run id, ciJobsRunsPerRead runs a
// read; the attempts of events.ci_jobs above afterRunID that events.ci_runs and events.ci_markers
// name no run of; the completed workflow_run markers of events.ci_markers with a left join to
// events.github_deliveries; and the newest write of the repositories' rows of the three CI tables.
// afterRunID 0 reads every attempt the store holds. No repository is no read.
func (r *Reader) CIResultsRuns(ctx context.Context, repositories []string, since time.Time, afterRunID int64) (CIResultsRuns, error) {
	if len(repositories) == 0 {
		return CIResultsRuns{}, nil
	}
	quoted := make([]string, len(repositories))
	for i, repository := range repositories {
		quoted[i] = quote(strings.ToLower(repository))
	}
	in, from := "("+strings.Join(quoted, ", ")+")", "toDateTime64("+quote(storeTime(since))+", 3, 'UTC')"
	after := strconv.FormatInt(max(afterRunID, 0), 10)
	paths := "(" + quote(contracts.CIResultsPath) + ", " + quote(contracts.CIResultsPushPath) + ")"
	type runRow struct {
		Repository   string     `json:"repository"`
		RunID        int64      `json:"run_id"`
		Attempt      int64      `json:"run_attempt"`
		Path         string     `json:"path"`
		Event        string     `json:"event"`
		HeadBranch   string     `json:"head_branch"`
		Completed    uint8      `json:"completed"`
		RunStartedAt storedTime `json:"run_started_at"`
		UpdatedAt    storedTime `json:"updated_at"`
	}
	runs, err := query[runRow](ctx, r, "events.ci_runs",
		"SELECT repository, run_id, run_attempt, path, event, head_branch, toUInt8(action = 'completed') AS completed, run_started_at, updated_at\n"+
			"FROM events.ci_runs FINAL\n"+
			"WHERE repository IN "+in+" AND run_id > "+after+" AND path IN "+paths+" AND coalesce(updated_at, run_started_at) >= "+from+"\n"+
			"ORDER BY repository, run_id, run_attempt")
	if err != nil {
		return CIResultsRuns{}, err
	}
	type jobsRow struct {
		Repository      string     `json:"repository"`
		RunID           int64      `json:"run_id"`
		Attempt         int64      `json:"run_attempt"`
		Jobs            int64      `json:"jobs"`
		JobsCompleted   int64      `json:"jobs_completed"`
		JobsCompletedAt storedTime `json:"jobs_completed_at"`
	}
	type attemptKey struct {
		repository   string
		run, attempt int64
	}
	jobs := map[attemptKey]jobsRow{}
	var pairs []string
	for i, row := range runs {
		if i == 0 || row.Repository != runs[i-1].Repository || row.RunID != runs[i-1].RunID {
			pairs = append(pairs, "("+quote(row.Repository)+", "+strconv.FormatInt(row.RunID, 10)+")")
		}
	}
	for start := 0; start < len(pairs); start += ciJobsRunsPerRead {
		chunk := pairs[start:min(start+ciJobsRunsPerRead, len(pairs))]
		counted, err := query[jobsRow](ctx, r, "events.ci_jobs",
			"SELECT repository, run_id, run_attempt, count() AS jobs, countIf(action = 'completed') AS jobs_completed, max(completed_at) AS jobs_completed_at\n"+
				"FROM events.ci_jobs FINAL\n"+
				"WHERE repository IN "+in+" AND run_id > "+after+" AND (repository, run_id) IN ("+strings.Join(chunk, ", ")+")\n"+
				"GROUP BY repository, run_id, run_attempt")
		if err != nil {
			return CIResultsRuns{}, err
		}
		for _, row := range counted {
			jobs[attemptKey{row.Repository, row.RunID, row.Attempt}] = row
		}
	}
	markers := "SELECT delivery_id FROM events.ci_markers FINAL\nWHERE repository IN " + in +
		" AND event = 'workflow_run' AND action = 'completed' AND received_at >= " + from
	type markerRow struct {
		Repository   string     `json:"repository"`
		RunID        int64      `json:"run_id"`
		Resolved     uint8      `json:"resolved"`
		Attempt      int64      `json:"run_attempt"`
		Path         string     `json:"path"`
		Event        string     `json:"run_event"`
		HeadBranch   string     `json:"head_branch"`
		RunStartedAt storedTime `json:"run_started_at"`
		UpdatedAt    storedTime `json:"updated_at"`
	}
	marked, err := query[markerRow](ctx, r, "events.ci_markers",
		"SELECT m.repository AS repository, m.object_id AS run_id, toUInt8(d.delivery_id != '') AS resolved,\n"+
			"    toInt64OrZero(JSONExtractString(d.payload, 'run_attempt')) AS run_attempt, JSONExtractString(d.payload, 'path') AS path,\n"+
			"    JSONExtractString(d.payload, 'event') AS run_event, JSONExtractString(d.payload, 'head_branch') AS head_branch,\n"+
			"    parseDateTime64BestEffortOrNull(JSONExtractString(d.payload, 'run_started_at'), 3, 'UTC') AS run_started_at,\n"+
			"    parseDateTime64BestEffortOrNull(JSONExtractString(d.payload, 'updated_at'), 3, 'UTC') AS updated_at\n"+
			"FROM events.ci_markers AS m FINAL\n"+
			"LEFT JOIN (\n"+
			"    SELECT delivery_id, any(payload) AS payload FROM events.github_deliveries\n"+
			"    WHERE repository IN "+in+" AND fact_key IN (SELECT concat('github.', delivery_id) FROM ("+markers+"))\n"+
			"    GROUP BY delivery_id\n"+
			") AS d ON d.delivery_id = m.delivery_id\n"+
			"WHERE m.repository IN "+in+" AND m.event = 'workflow_run' AND m.action = 'completed' AND m.received_at >= "+from+"\n"+
			"ORDER BY repository, run_id")
	if err != nil {
		return CIResultsRuns{}, err
	}
	type jobOnlyRow struct {
		Repository      string     `json:"repository"`
		RunID           int64      `json:"run_id"`
		Attempt         int64      `json:"run_attempt"`
		Jobs            int64      `json:"jobs"`
		JobsCompleted   int64      `json:"jobs_completed"`
		JobsCompletedAt storedTime `json:"jobs_completed_at"`
		FirstAt         storedTime `json:"first_at"`
		LastAt          storedTime `json:"last_at"`
	}
	jobOnly, err := query[jobOnlyRow](ctx, r, "events.ci_jobs",
		"SELECT repository, run_id, run_attempt, count() AS jobs, countIf(action = 'completed') AS jobs_completed, max(completed_at) AS jobs_completed_at,\n"+
			"    min(coalesce(started_at, created_at)) AS first_at, max(coalesce(completed_at, started_at, created_at, received_at)) AS last_at\n"+
			"FROM events.ci_jobs FINAL\n"+
			"WHERE repository IN "+in+" AND run_id > "+after+"\n"+
			"    AND (repository, run_id, run_attempt) NOT IN (SELECT repository, run_id, run_attempt FROM events.ci_runs WHERE repository IN "+in+" AND run_id > "+after+")\n"+
			"    AND (repository, run_id) NOT IN (SELECT repository, object_id FROM events.ci_markers WHERE repository IN "+in+" AND event = 'workflow_run')\n"+
			"GROUP BY repository, run_id, run_attempt\n"+
			"HAVING last_at >= "+from+"\n"+
			"ORDER BY repository, run_id, run_attempt")
	if err != nil {
		return CIResultsRuns{}, err
	}
	type freshRow struct {
		Newest storedTime `json:"newest"`
	}
	fresh, err := query[freshRow](ctx, r, "the newest write of events.ci_runs, events.ci_jobs and events.ci_markers",
		"SELECT if(count() = 0, NULL, max(written_at)) AS newest FROM (\n"+
			"    SELECT written_at FROM events.ci_runs WHERE repository IN "+in+" AND run_id > "+after+" AND written_at >= "+from+"\n"+
			"    UNION ALL SELECT written_at FROM events.ci_jobs WHERE repository IN "+in+" AND run_id > "+after+" AND written_at >= "+from+"\n"+
			"    UNION ALL SELECT written_at FROM events.ci_markers WHERE repository IN "+in+" AND written_at >= "+from+"\n"+
			")")
	if err != nil {
		return CIResultsRuns{}, err
	}
	var answer CIResultsRuns
	for _, row := range fresh {
		answer.NewestWrittenAt = row.Newest.value()
	}
	for _, row := range runs {
		counted := jobs[attemptKey{row.Repository, row.RunID, row.Attempt}]
		answer.Runs = append(answer.Runs, CIResultsRun{
			Repository: row.Repository, RunID: row.RunID, Attempt: row.Attempt, Path: row.Path, Event: row.Event, HeadBranch: row.HeadBranch,
			Completed: row.Completed != 0, RunStartedAt: row.RunStartedAt.value(), UpdatedAt: row.UpdatedAt.value(),
			Jobs: counted.Jobs, JobsCompleted: counted.JobsCompleted, JobsCompletedAt: counted.JobsCompletedAt.value(),
		})
	}
	for _, row := range jobOnly {
		answer.Runs = append(answer.Runs, CIResultsRun{
			Repository: row.Repository, RunID: row.RunID, Attempt: row.Attempt,
			RunStartedAt: row.FirstAt.value(), UpdatedAt: row.LastAt.value(),
			Jobs: row.Jobs, JobsCompleted: row.JobsCompleted, JobsCompletedAt: row.JobsCompletedAt.value(),
		})
	}
	unresolved := map[string]bool{}
	for _, row := range marked {
		if row.Resolved == 0 {
			if !unresolved[row.Repository] {
				unresolved[row.Repository] = true
				answer.Unresolved = append(answer.Unresolved, row.Repository)
			}
			continue
		}
		answer.Runs = append(answer.Runs, CIResultsRun{
			Repository: row.Repository, RunID: row.RunID, Attempt: row.Attempt, Path: row.Path, Event: row.Event, HeadBranch: row.HeadBranch,
			Completed: true, RunStartedAt: row.RunStartedAt.value(), UpdatedAt: row.UpdatedAt.value(),
		})
	}
	return answer, nil
}

const ciJobsRunsPerRead = 1000
