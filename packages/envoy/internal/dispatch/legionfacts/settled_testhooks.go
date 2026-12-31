//go:build testhooks

package legionfacts

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type ProcessIdentity struct {
	ID                       string    `json:"id"`
	Commit                   string    `json:"commit"`
	StartedAt                time.Time `json:"started_at"`
	FactsPassStartedRaw      string    `json:"facts_pass_started_raw"`
	FactsLoopStartUpperBound time.Time `json:"facts_loop_start_upper_bound"`
}

type ComputedMark struct {
	Build *string   `json:"build"`
	At    time.Time `json:"at"`
	Rows  int64     `json:"rows"`
}

type ProjectObservation struct {
	Mark    *ComputedMark `json:"mark"`
	Whole   bool          `json:"whole"`
	Yielded bool          `json:"yielded"`
}

type Observation struct {
	Process  ProcessIdentity               `json:"process"`
	At       time.Time                     `json:"at"`
	Projects map[string]ProjectObservation `json:"projects"`
	Debt     []string                      `json:"debt"`
}

func Owed(ctx context.Context, pool *store.Pool, identity ProcessIdentity, now time.Time) (Observation, error) {
	observation := Observation{
		Process: identity, At: now, Projects: map[string]ProjectObservation{}, Debt: []string{},
	}
	if identity.ID == "" || identity.StartedAt.IsZero() {
		return observation, fmt.Errorf("observe Legion facts: the server's registry identity and start are required")
	}
	if identity.FactsPassStartedRaw == "" || identity.FactsLoopStartUpperBound.IsZero() {
		return observation, fmt.Errorf("observe Legion facts: the server's first-pass evidence and loop-start upper bound are required")
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return observation, fmt.Errorf("open the Legion facts debt snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	cursors, committed, err := readCursors(ctx, tx)
	if err != nil {
		return observation, err
	}
	lost := false
	if committed {
		if lost, err = delivery.CursorLost(ctx, tx, cursors.changes, now); err != nil {
			return observation, fmt.Errorf("judge the Legion facts' change cursor: %w", err)
		}
	}
	judged, err := legionProjects(ctx, tx, process{build: identity.Commit, started: identity.FactsLoopStartUpperBound}, now, cursors.rollAt, lost)
	if err != nil {
		return observation, err
	}
	projects, rollAt := judged.projects, judged.rollAt
	if len(projects) == 0 {
		return observation, nil
	}
	keys := make([]string, 0, len(projects))
	for project, standing := range projects {
		keys = append(keys, project)
		observation.Projects[project] = ProjectObservation{Whole: standing.whole, Yielded: standing.yielded}
	}
	marks, err := tx.Query(ctx, `select project_key, computed_build, computed_at, computed_rows
		from issue_facts_computed where project_key = any($1::text[])`, keys)
	if err != nil {
		return observation, fmt.Errorf("read the Legion facts' whole-read marks: %w", err)
	}
	for marks.Next() {
		var project string
		var mark ComputedMark
		if err := marks.Scan(&project, &mark.Build, &mark.At, &mark.Rows); err != nil {
			marks.Close()
			return observation, fmt.Errorf("read the Legion facts' whole-read mark: %w", err)
		}
		standing := observation.Projects[project]
		standing.Mark = &mark
		observation.Projects[project] = standing
	}
	marks.Close()
	if err := marks.Err(); err != nil {
		return observation, fmt.Errorf("read the Legion facts' whole-read marks: %w", err)
	}
	if identity.Commit == "" {
		return observation, fmt.Errorf("observe the Legion facts' debt: %d projects are computed, and they need a nonempty health commit", len(projects))
	}

	if !committed {
		observation.Debt = append(observation.Debt, "cursors_missing")
	}
	if lost {
		observation.Debt = append(observation.Debt, "delivery_cursor_lost")
	}
	if !rollAt.Equal(cursors.rollAt) {
		observation.Debt = append(observation.Debt, "stamped_builds_roll")
	}
	for project, standing := range projects {
		if standing.whole {
			observation.Debt = append(observation.Debt, "project_whole:"+project)
		}
	}

	var events int64
	var pending bool
	if err := tx.QueryRow(ctx, `select (select coalesce(max(id), 0) from events),
		exists (select from delivery_changes_pending)`).Scan(&events, &pending); err != nil {
		return observation, fmt.Errorf("read the newest event and the delivery outbox: %w", err)
	}
	heads, err := readFeedHeads(ctx, tx, events, now)
	if err != nil {
		return observation, err
	}
	if cursors.events < heads.events.position {
		observation.Debt = append(observation.Debt, "events_tail")
	}
	if cursors.observations.through < heads.observations.position {
		observation.Debt = append(observation.Debt, "observations_tail")
	}
	if cursors.changes.Seq < heads.changes.position {
		observation.Debt = append(observation.Debt, "delivery_changes_tail")
	}
	if pending {
		observation.Debt = append(observation.Debt, "delivery_changes_pending")
	}
	if len(observation.Debt) > 0 {
		slices.Sort(observation.Debt)
		return observation, nil
	}

	rows, err := otherBuildsRows(ctx, tx, identity.Commit)
	if err != nil {
		return observation, err
	}
	filings, err := otherBuildsFilings(ctx, tx, identity.Commit)
	if err != nil {
		return observation, err
	}
	for project := range projects {
		if len(rows[project]) > 0 {
			observation.Debt = append(observation.Debt, "other_build_rows:"+project)
		}
		if len(filings[project]) > 0 {
			observation.Debt = append(observation.Debt, "other_build_filings:"+project)
		}
	}
	if len(observation.Debt) > 0 {
		slices.Sort(observation.Debt)
		return observation, nil
	}

	moved, err := workflowIssues(ctx, tx, workflowWork{compare: true}, projects)
	if err != nil {
		return observation, err
	}
	for _, touched := range moved {
		observation.Debt = append(observation.Debt, "workflow:"+touched.issue)
	}
	slices.Sort(observation.Debt)
	return observation, nil
}
