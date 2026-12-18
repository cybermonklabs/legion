// Package issuerecords reads the records a timeline of each issue of some projects is derived
// from, the issues' events and their Legion steps and the projects' visibility, and writes them as
// JSON lines, one record a line, for a reader outside Dispatch that derives the timeline itself.
package issuerecords

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// ErrUnknownProject is a key the read was asked for that no project holds.
var ErrUnknownProject = errors.New("no project holds the key")

// Options choose the issues whose records Write reads.
type Options struct {
	// Projects are the keys of the projects whose issues are read. With none, the read takes every
	// public project: a private project's issues are read only for a caller that names its key.
	Projects []string
	// Since, where it is not zero, keeps the issues updated at or after it.
	Since time.Time
}

type Counts struct {
	Projects, Issues, Events, Handoffs, Steps int
}

// Project is the line of one project: its key and its visibility, public or private, which a
// reader carries with each of its rows.
type Project struct {
	Record     string `json:"record"`
	Key        string `json:"key"`
	Visibility string `json:"visibility"`
}

// Event is the line of one event of an issue, with the members GET /api/v1/issues/{key}/events
// answers it with, its actor and payload as the event log stores them.
type Event struct {
	Record     string          `json:"record"`
	ID         int64           `json:"id"`
	IssueKey   string          `json:"issue_key"`
	ArtifactID *string         `json:"artifact_id"`
	Project    string          `json:"project"`
	Seq        int             `json:"seq"`
	Type       string          `json:"type"`
	Actor      json.RawMessage `json:"actor"`
	Notify     bool            `json:"notify"`
	CreatedAt  time.Time       `json:"created_at"`
	Payload    json.RawMessage `json:"payload"`
}

// Step is the line of one run of a Legion step of an issue, as GET /api/v1/issues/{key}/steps
// answers each run.
type Step struct {
	Record string `json:"record"`
	model.StepRecord
}

// Handoff is the line of one hand-off of an issue: its id, which the issue's handoff.recorded event
// names, and its body as stored, which the reader parses for what it needs, such as what a stage
// waits for.
type Handoff struct {
	Record    string          `json:"record"`
	ID        string          `json:"id"`
	IssueKey  string          `json:"issue_key"`
	Phase     string          `json:"phase"`
	Version   int             `json:"version"`
	CreatedAt time.Time       `json:"created_at"`
	Author    json.RawMessage `json:"author"`
	Body      string          `json:"body"`
}

// Write reads, in one read-only transaction that sees one snapshot, the projects opts names, the
// issues of those projects, every event, every hand-off and every run of a Legion step of each
// issue, and writes one line for each to out: the projects by key, then each issue's events by
// seq, issue by issue in key order, then each issue's hand-offs by phase and version, then each
// issue's runs in the order they ran. The same records give the same lines, so a second run over
// them writes the same bytes.
func Write(ctx context.Context, database *store.Store, opts Options, out io.Writer) (Counts, error) {
	var counts Counts
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return counts, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)

	projects, err := readProjects(ctx, tx, opts.Projects)
	if err != nil {
		return counts, err
	}
	keys := make([]string, 0, len(projects))
	for _, project := range projects {
		if err := encoder.Encode(project); err != nil {
			return counts, err
		}
		keys = append(keys, project.Key)
		counts.Projects++
	}

	var since *time.Time
	if !opts.Since.IsZero() {
		since = &opts.Since
	}
	issues, err := readIssues(ctx, tx, keys, since)
	if err != nil {
		return counts, err
	}
	counts.Issues = len(issues)

	events, err := tx.Query(ctx, `
		select e.id, e.issue_key, e.artifact_id::text, i.project_key, e.seq, e.type, e.actor, e.notify,
			e.created_at, e.payload
		from events e join issues i on i.key = e.issue_key
		where i.key = any($1)
		order by e.issue_key, e.seq`, issues)
	if err != nil {
		return counts, fmt.Errorf("read the issues' events: %w", err)
	}
	defer events.Close()
	for events.Next() {
		line := Event{Record: "event"}
		if err := events.Scan(&line.ID, &line.IssueKey, &line.ArtifactID, &line.Project, &line.Seq, &line.Type,
			&line.Actor, &line.Notify, &line.CreatedAt, &line.Payload); err != nil {
			return counts, fmt.Errorf("read an event: %w", err)
		}
		line.CreatedAt = line.CreatedAt.UTC()
		if err := encoder.Encode(line); err != nil {
			return counts, err
		}
		counts.Events++
	}
	if err := events.Err(); err != nil {
		return counts, fmt.Errorf("read the issues' events: %w", err)
	}

	handoffs, err := tx.Query(ctx, `
		select id::text, issue_key, phase, version, created_at, author, body
		from handoffs
		where issue_key = any($1)
		order by issue_key, phase, version`, issues)
	if err != nil {
		return counts, fmt.Errorf("read the issues' hand-offs: %w", err)
	}
	defer handoffs.Close()
	for handoffs.Next() {
		line := Handoff{Record: "handoff"}
		if err := handoffs.Scan(&line.ID, &line.IssueKey, &line.Phase, &line.Version, &line.CreatedAt,
			&line.Author, &line.Body); err != nil {
			return counts, fmt.Errorf("read a hand-off: %w", err)
		}
		line.CreatedAt = line.CreatedAt.UTC()
		if err := encoder.Encode(line); err != nil {
			return counts, err
		}
		counts.Handoffs++
	}
	if err := handoffs.Err(); err != nil {
		return counts, fmt.Errorf("read the issues' hand-offs: %w", err)
	}

	runs, err := workflowstore.IssuesStepReads(ctx, tx, issues)
	if err != nil {
		return counts, fmt.Errorf("read the issues' steps: %w", err)
	}
	for _, issue := range issues {
		for _, run := range runs[issue] {
			if err := encoder.Encode(Step{Record: "step", StepRecord: run.Record()}); err != nil {
				return counts, err
			}
			counts.Steps++
		}
	}
	return counts, nil
}

func readProjects(ctx context.Context, q store.Queryer, keys []string) ([]Project, error) {
	query, args := `select key, visibility from projects where visibility = 'public' order by key`, []any{}
	if len(keys) > 0 {
		query, args = `select key, visibility from projects where key = any($1) order by key`, []any{keys}
	}
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read the projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Project, error) {
		project := Project{Record: "project"}
		err := row.Scan(&project.Key, &project.Visibility)
		return project, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the projects: %w", err)
	}
	for _, key := range keys {
		if !slices.ContainsFunc(projects, func(p Project) bool { return p.Key == key }) {
			return nil, fmt.Errorf("%w: %s", ErrUnknownProject, key)
		}
	}
	return projects, nil
}

func readIssues(ctx context.Context, q store.Queryer, projects []string, since *time.Time) ([]string, error) {
	rows, err := q.Query(ctx, `
		select key from issues
		where project_key = any($1) and ($2::timestamptz is null or updated_at >= $2)
		order by key`, projects, since)
	if err != nil {
		return nil, fmt.Errorf("read the issues: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues: %w", err)
	}
	return issues, nil
}
