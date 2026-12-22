package legionfacts

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ProcessIdentity retains the server's immutable registry identity and first-pass evidence.
// StartedAt is the database's registry time, not the private facts loop's start.
// FactsPassStartedRaw is the first own pass line's started field; the upper bound includes
// one millisecond for the text handler's truncation. Neither is an exact private start.
// Callers retain all of these values after stop, without substituting observation time.
type ProcessIdentity struct {
	ID                       string    `json:"id"`
	Commit                   string    `json:"commit"`
	StartedAt                time.Time `json:"started_at"`
	FactsPassStartedRaw      string    `json:"facts_pass_started_raw"`
	FactsLoopStartUpperBound time.Time `json:"facts_loop_start_upper_bound"`
}

// ComputedMark is the project's recorded whole read, not evidence that the observed build made it.
// Build can be null on a record that predates build ownership.
type ComputedMark struct {
	Build *string   `json:"build"`
	At    time.Time `json:"at"`
	Rows  int64     `json:"rows"`
}

// ProjectObservation pairs the actual mark (nil when absent) with the consumer's standing.
// A yielded project can still owe feeds, workflow work or lost-cursor recovery.
type ProjectObservation struct {
	Mark    *ComputedMark `json:"mark"`
	Whole   bool          `json:"whole"`
	Yielded bool          `json:"yielded"`
}

// Observation records one committed snapshot, including empty project and debt sets.
// Empty debt says neither that this build read the projects whole nor that later writes owe nothing.
type Observation struct {
	Process  ProcessIdentity               `json:"process"`
	At       time.Time                     `json:"at"`
	Projects map[string]ProjectObservation `json:"projects"`
	Debt     []string                      `json:"debt"`
}

// Owed observes the work potentially owed under the server's retained first-pass upper bound,
// using the consumer's own reads in one repeatable-read, read-only transaction. It writes
// nothing and runs no consumer pass. Every helper reads through that transaction; none acquires
// the pool a second time. Whole standing under the bound is not evidence of a whole computation.
//
// The caller resolves identity from the unique live registry row matching the health commit
// and captures the first complete own pass line once. Registry and process clocks can differ;
// only the pass bound is used for standing. Missing evidence is never an empty debt snapshot.
// A nonempty eligible project set requires a nonempty health commit. With no eligible project,
// an unstamped server is valid, but its identity, registry time and pass evidence are still required.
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
	// A database with no cursor row is read from its heads (readPages), which judges no change
	// cursor.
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
	// legionProjects moves the roll row's moment only where it finds two stamped builds serving.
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
	// The observations cursor itself, not the cursor of the rows read ahead: a row held between
	// the two is still owed.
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

	// The compare a starting consumer makes (WorkflowSignals), the costliest read, last. It takes
	// nothing from a running consumer's own feed.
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
