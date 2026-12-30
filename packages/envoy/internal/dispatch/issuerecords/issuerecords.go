package issuerecords

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var ErrUnknownProject = errors.New("no project holds the key")

type Options struct {
	Projects []string
	Since    time.Time
}

type Counts struct {
	Projects, Issues, Events, Handoffs, Steps int
}

type Project struct {
	Record     string `json:"record"`
	Key        string `json:"key"`
	Visibility string `json:"visibility"`
}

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

type Step struct {
	Record string `json:"record"`
	model.StepRecord
}

type Handoff struct {
	Record            string          `json:"record"`
	ID                string          `json:"id"`
	IssueKey          string          `json:"issue_key"`
	Phase             string          `json:"phase"`
	Version           int             `json:"version"`
	CreatedAt         time.Time       `json:"created_at"`
	Author            json.RawMessage `json:"author"`
	CheckStatesSerial *int64          `json:"check_states_serial,omitempty"`
	StepSession       *string         `json:"step_session,omitempty"`
	Body              string          `json:"body"`
}

func Write(ctx context.Context, database *store.Store, opts Options, out io.Writer) (Counts, error) {
	var counts Counts
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return counts, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := store.AllowIdle(ctx, tx, store.CommandReadIdle); err != nil {
		return counts, err
	}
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

	visible, err := readVisibleProjects(ctx, tx, keys)
	if err != nil {
		return counts, err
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

	posts, err := eventPosts(ctx, tx, issues)
	if err != nil {
		return counts, err
	}
	marks, err := refs.ReadEventPostMarks(ctx, tx, posts)
	if err != nil {
		return counts, err
	}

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
		if len(marks) > 0 {
			if post, named := refs.EventPostOf(line.Type, line.Payload); named {
				if mark, found := marks[post]; found {
					if line.Payload, err = refs.MarkEventPayload(line.Type, line.Payload, mark); err != nil {
						return counts, err
					}
				}
			}
		}
		if !visible.every {
			if contracts.IsDispatchChildEvent(line.Type) && !visible.seesChild(line.Type, line.Payload) {
				continue
			}
			if line.Payload, err = visible.redact(line.Project, line.Type, line.Payload); err != nil {
				return counts, fmt.Errorf("leave the hidden projects out of event %d: %w", line.ID, err)
			}
		}
		if err := encoder.Encode(line); err != nil {
			return counts, err
		}
		counts.Events++
	}
	if err := events.Err(); err != nil {
		return counts, fmt.Errorf("read the issues' events: %w", err)
	}

	handoffs, err := tx.Query(ctx, `
		select id::text, issue_key, phase, version, created_at, author, check_states_serial, step_session, body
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
			&line.Author, &line.CheckStatesSerial, &line.StepSession, &line.Body); err != nil {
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

type visibleProjects struct {
	keys  []string
	every bool
}

func readVisibleProjects(ctx context.Context, q store.Queryer, read []string) (visibleProjects, error) {
	visible := visibleProjects{every: true}
	rows, err := q.Query(ctx, `select key, visibility = 'public' or key = any($1) from projects`, read)
	if err != nil {
		return visible, fmt.Errorf("read which projects the records may name: %w", err)
	}
	var key string
	var seen bool
	if _, err := pgx.ForEachRow(rows, []any{&key, &seen}, func() error {
		if seen {
			visible.keys = append(visible.keys, key)
		}
		visible.every = visible.every && seen
		return nil
	}); err != nil {
		return visible, fmt.Errorf("read which projects the records may name: %w", err)
	}
	return visible, nil
}

func (v visibleProjects) sees(project string) bool { return slices.Contains(v.keys, project) }

func (v visibleProjects) seesChild(eventType string, stored json.RawMessage) bool {
	payload, err := model.DecodeEventPayload(eventType, stored)
	if err != nil {
		return false
	}
	child, _ := model.SecondIssue(model.Event{Type: eventType, Payload: payload})
	project, named := contracts.IssueProject(child)
	return named && v.sees(project)
}

func (v visibleProjects) redact(project, eventType string, payload json.RawMessage) (json.RawMessage, error) {
	projection := contracts.ProjectableDispatchRelationships(eventType)
	if !projection.Needed() || !bytes.HasPrefix(payload, []byte("{")) {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	redacted, err := projection.Apply(payload, fields, project, v.sees, nil)
	if err != nil || redacted == nil {
		return payload, err
	}
	return redacted, nil
}

func readIssues(ctx context.Context, q store.Queryer, projects []string, since *time.Time) ([]string, error) {
	rows, err := q.Query(ctx, `
		select i.key from issues i
		where i.project_key = any($1) and ($2::timestamptz is null or i.updated_at >= $2
			or exists (select 1 from handoffs h where h.issue_key = i.key and h.created_at >= $2)
			or `+workflowstore.StepWrittenSince("i.key", "$2")+`)
		order by i.key`, projects, since)
	if err != nil {
		return nil, fmt.Errorf("read the issues: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues: %w", err)
	}
	return issues, nil
}

func eventPosts(ctx context.Context, q store.Queryer, issues []string) (map[refs.ItemKind][]string, error) {
	rows, err := q.Query(ctx, `
		select distinct type, payload->>'id' from events
		where issue_key = any($1) and type = any($2) and jsonb_typeof(payload->'id') = 'string' and payload->>'id' <> ''`,
		issues, slices.Sorted(maps.Keys(refs.EventPostKinds)))
	if err != nil {
		return nil, fmt.Errorf("read the posts the issues' events name: %w", err)
	}
	defer rows.Close()
	posts := map[refs.ItemKind][]string{}
	seen := map[refs.EventPost]bool{}
	for rows.Next() {
		var eventType, id string
		if err := rows.Scan(&eventType, &id); err != nil {
			return nil, fmt.Errorf("read the posts the issues' events name: %w", err)
		}
		post := refs.EventPost{Kind: refs.EventPostKinds[eventType], ID: id}
		if !seen[post] {
			seen[post] = true
			posts[post.Kind] = append(posts[post.Kind], id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the posts the issues' events name: %w", err)
	}
	return posts, nil
}
