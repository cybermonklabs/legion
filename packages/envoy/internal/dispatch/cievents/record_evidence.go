package cievents

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Evidence is what a decision that waits for a head's checks reads of its record: Known, Runs and Statuses, each as Head holds it.
type Evidence struct {
	Known    bool
	Runs     []cievidence.CheckRun
	Statuses []cievidence.Status
}

const (
	evidenceOfHead     = "head"
	evidenceOfRuns     = "runs"
	evidenceOfStatuses = "statuses"
)

const evidenceRows = `with ` + askedRepositories + `
	select part.name,
		part.name = '` + evidenceOfHead + `' and exists (
			select 1 from ci_check_suites suite where lower(suite.repo) = lower(asked.repo) and suite.head_sha = asked.sha
				and (not suite.stub or exists (
					select 1 from ci_workflow_runs attempt where attempt.check_suite_id = suite.check_suite_id and not attempt.stub))),
		case when part.name = '` + evidenceOfHead + `' then
			array(select distinct context from ` + uncoveredReceipts + ` and context <> '')
			else '{}'::text[] end,
		run.*, status.*
	from asked join named on named.repo = asked.repo
	cross join unnest(array['` + evidenceOfHead + `', '` + evidenceOfRuns + `', '` + evidenceOfStatuses + `']) part(name)
	left join lateral (select held.* from (
		` + runsOfHead + `) held where part.name = '` + evidenceOfRuns + `' offset 0) run on true
	left join lateral (select held.* from (
		` + statusesOfHead + `) held where part.name = '` + evidenceOfStatuses + `' offset 0) status on true
	where part.name = '` + evidenceOfHead + `' or run.check_run_id is not null or status.context is not null
	order by part.name, run.check_run_id, status.context`

type evidenceRow struct {
	part      string
	suites    bool
	uncovered []string
	run       runRow
	status    statusRow
}

func (r *evidenceRow) scan(rows pgx.Rows) error {
	facts, run, status := []any{&r.part, &r.suites, &r.uncovered}, r.run.scanTargets(), r.status.scanTargets()
	noFacts, noRun, noStatus := make([]any, len(facts)), make([]any, len(run)), make([]any, len(status))
	if err := rows.Scan(slices.Concat(facts, noRun, noStatus)...); err != nil {
		return err
	}
	switch r.part {
	case evidenceOfRuns:
		return rows.Scan(slices.Concat(noFacts, run, noStatus)...)
	case evidenceOfStatuses:
		return rows.Scan(slices.Concat(noFacts, noRun, status)...)
	}
	return nil
}

func (e *Evidence) add(row *evidenceRow) {
	switch row.part {
	case evidenceOfHead:
		e.Known = e.Known || row.suites
	case evidenceOfRuns:
		if row.run.Stub {
			return
		}
		e.Known = true
		if row.run.Status != "" {
			e.Runs = append(e.Runs, row.run.checkRun())
		}
	case evidenceOfStatuses:
		e.Known = true
		if !row.status.BodyOmitted && row.status.State != nil {
			e.Statuses = append(e.Statuses, row.status.status(row.status.Context))
		}
	}
}

// ReadEvidence is the Evidence of repo (owner/name) at the commit sha.
//
// It is one statement, so it reads one snapshot in a READ COMMITTED transaction too, where ReadHeads refuses to answer. A caller
// that waits for locks after this read keeps such a transaction, since its later statements must see what was committed while it
// waited. A second statement, or a VOLATILE function in this one, would read past the snapshot: with results stored in between, a
// decision would find every check ended although one was pending the whole time.
func ReadEvidence(ctx context.Context, q store.Queryer, repo, sha string) (Evidence, error) {
	asked := askHeads([]HeadRef{{Repo: repo, SHA: sha}})
	rows, err := q.Query(ctx, evidenceRows, asked.repos, asked.shas)
	if err != nil {
		return Evidence{}, fmt.Errorf("cievents: read the evidence of %s: %w", asked, err)
	}
	defer rows.Close()
	var evidence Evidence
	var uncovered []string
	for rows.Next() {
		var row evidenceRow
		if err := row.scan(rows); err != nil {
			return Evidence{}, fmt.Errorf("cievents: read the evidence of %s: %w", asked, err)
		}
		if row.part == evidenceOfHead {
			uncovered = row.uncovered
		}
		evidence.add(&row)
	}
	if err := rows.Err(); err != nil {
		return Evidence{}, fmt.Errorf("cievents: read the evidence of %s: %w", asked, err)
	}
	if len(uncovered) != 0 {
		evidence.Statuses = slices.DeleteFunc(evidence.Statuses, func(status cievidence.Status) bool {
			return slices.ContainsFunc(uncovered, func(owed string) bool {
				return strings.EqualFold(owed, status.Context)
			})
		})
	}
	return evidence, nil
}
