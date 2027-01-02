package issuerecords

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/legionclaim"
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
	tx, err := database.Pool.Snapshot(ctx)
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
	if !visible.every() {
		if visible.resultSources, err = readResultSources(ctx, tx, issues); err != nil {
			return counts, err
		}
		if visible.pullRequests, err = readVisiblePullRequests(ctx, tx, visible.keys, issues); err != nil {
			return counts, err
		}
	}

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
		if !visible.every() {
			if contracts.IsDispatchChildEvent(line.Type) && !visible.seesChild(line.Type, line.Payload) {
				continue
			}
			if slices.Contains(pullRequestEventTypes, line.Type) && !visible.seesPullRequest(line.Payload) {
				if !contracts.DispatchPullRequestEvent(line.Type) {
					continue
				}
				line.Payload = json.RawMessage(`{}`)
			}
			if line.Payload, err = visible.redact(line.Project, line.Type, line.Payload); err != nil {
				return counts, fmt.Errorf("leave the hidden projects out of event %d: %w", line.ID, err)
			}
			if line.Actor, err = visible.redactAgents(line.Actor); err != nil {
				return counts, fmt.Errorf("leave the hidden projects out of event %d's actor: %w", line.ID, err)
			}
		}
		if line.Payload, err = contracts.WithoutReferenceProjects(line.Payload); err != nil {
			return counts, fmt.Errorf("leave the servers' fields out of event %d: %w", line.ID, err)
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
		if !visible.every() {
			if line.Author, err = visible.redactAgents(line.Author); err != nil {
				return counts, fmt.Errorf("leave the hidden projects out of hand-off %s: %w", line.ID, err)
			}
			if line.StepSession != nil {
				*line.StepSession = visible.session(*line.StepSession)
			}
		}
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
			record := run.Record()
			if !visible.every() {
				record.Agent, record.Session = visible.role(record.Agent), visible.session(record.Session)
			}
			if err := encoder.Encode(Step{Record: "step", StepRecord: record}); err != nil {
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
	keys, hidden   []string
	hiddenSessions map[string]bool
	resultSources  map[string]contracts.DispatchCheckResultSource
	pullRequests   map[delivery.PullRequestKey]bool
}

func readVisibleProjects(ctx context.Context, q store.Queryer, read []string) (visibleProjects, error) {
	var visible visibleProjects
	rows, err := q.Query(ctx, `select key, visibility = 'public' or key = any($1) from projects`, read)
	if err != nil {
		return visible, fmt.Errorf("read which projects the records may name: %w", err)
	}
	var key string
	var seen bool
	if _, err := pgx.ForEachRow(rows, []any{&key, &seen}, func() error {
		if seen {
			visible.keys = append(visible.keys, key)
		} else {
			visible.hidden = append(visible.hidden, key)
		}
		return nil
	}); err != nil {
		return visible, fmt.Errorf("read which projects the records may name: %w", err)
	}
	if visible.every() {
		return visible, nil
	}
	rows, err = q.Query(ctx, `
		select id from agent_sessions where project_key = any($1) or target_project_keys && $1
		union select session_id from session_projects where project_key = any($1)
		union select session_id from session_reached_projects where project_key = any($1)`, visible.hidden)
	if err != nil {
		return visible, fmt.Errorf("read which sessions the records may not name: %w", err)
	}
	visible.hiddenSessions = map[string]bool{}
	var session string
	if _, err := pgx.ForEachRow(rows, []any{&session}, func() error {
		visible.hiddenSessions[session] = true
		return nil
	}); err != nil {
		return visible, fmt.Errorf("read which sessions the records may not name: %w", err)
	}
	return visible, nil
}

func (v visibleProjects) every() bool { return len(v.hidden) == 0 }

func (v visibleProjects) sees(project string) bool { return slices.Contains(v.keys, project) }

func (v visibleProjects) seesChild(eventType string, stored json.RawMessage) bool {
	payload, err := model.DecodeEventPayload(eventType, stored)
	if err != nil {
		payload = model.UndecodedEventPayload(stored)
	}
	child, _ := model.SecondIssue(model.Event{Type: eventType, Payload: payload})
	project, named := contracts.IssueProject(child)
	return named && v.sees(project)
}

func (v visibleProjects) seesPullRequest(stored json.RawMessage) bool {
	var pull struct {
		Repo       string `json:"repo"`
		Repository string `json:"repository"`
		Number     int    `json:"number"`
	}
	err := json.Unmarshal(stored, &pull)
	return err == nil && v.pullRequests[delivery.PullRequestKey{Repo: cmp.Or(pull.Repo, pull.Repository), Number: pull.Number}]
}

func (v visibleProjects) redact(project, eventType string, payload json.RawMessage) (json.RawMessage, error) {
	if !bytes.HasPrefix(payload, []byte("{")) {
		return payload, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return nil, err
	}
	redacted, err := contracts.ProjectableDispatchEvent(eventType).Apply(payload, fields, v.sees, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	changed := false
	switch {
	case contracts.IsDispatchResultEvent(eventType):
		withoutIssue, err := contracts.ProjectableDispatchRelationships(eventType).Apply(payload, fields, "", v.sees, nil)
		if err != nil {
			return nil, err
		}
		if withoutIssue != nil {
			redacted = withoutIssue
		}
	case eventType == model.ResultSuperseded.Type():
		changed = len(v.hidden) > 0 && contracts.HideDispatchResult(fields)
	case eventType == model.CheckStateChangedEventType:
		changed, err = v.hideResults(project, fields)
	default:
		changed, err = hideDeliveries(eventType, fields)
	}
	if err != nil {
		return nil, err
	}
	if changed {
		if redacted, err = contracts.EncodeInStoredOrder(payload, fields); err != nil {
			return nil, err
		}
	}
	if redacted == nil {
		redacted = payload
	}
	return v.redactAgents(redacted)
}

const (
	derivedResultPrefix = "ci-run:"
	derivedResultRole   = "ci"
)

func (v visibleProjects) hideResults(project string, state map[string]json.RawMessage) (bool, error) {
	if _, told := state[contracts.CheckResultSourcesField]; !told && len(state["results"]) > 0 {
		var results []string
		err := json.Unmarshal(state["results"], &results)
		if err != nil {
			return false, err
		}
		sources := make([]contracts.DispatchCheckResultSource, len(results))
		for index, result := range results {
			if strings.HasPrefix(result, derivedResultPrefix) {
				sources[index] = contracts.DispatchCheckResultSource{Project: project, Role: derivedResultRole}
			} else {
				sources[index] = v.resultSources[result]
			}
		}
		if state[contracts.CheckResultSourcesField], err = json.Marshal(sources); err != nil {
			return false, err
		}
	}
	return contracts.HideDispatchCheckResults(state, v.sees, false)
}

func hideDeliveries(eventType string, fields map[string]json.RawMessage) (bool, error) {
	switch {
	case eventType == "message.delivery", eventType == "comment.delivery":
		return hideDelivery(fields), nil
	case !strings.HasPrefix(eventType, "comment.") && !strings.HasPrefix(eventType, "suggestion.") && !strings.HasPrefix(eventType, "message."),
		len(fields["deliveries"]) == 0:
		return false, nil
	}
	var deliveries []json.RawMessage
	if err := json.Unmarshal(fields["deliveries"], &deliveries); err != nil {
		return false, err
	}
	changed := false
	for index, stored := range deliveries {
		var delivery map[string]json.RawMessage
		err := json.Unmarshal(stored, &delivery)
		if err != nil {
			return false, err
		}
		if !hideDelivery(delivery) {
			continue
		}
		if deliveries[index], err = contracts.EncodeInStoredOrder(stored, delivery); err != nil {
			return false, err
		}
		changed = true
	}
	if !changed {
		return false, nil
	}
	var err error
	fields["deliveries"], err = json.Marshal(deliveries)
	return err == nil, err
}

func hideDelivery(delivery map[string]json.RawMessage) bool {
	const failed = `"` + contracts.HiddenDeliveryCause + `"`
	changed := false
	for member, shown := range map[string]string{"title": `""`, "error": failed, "resolve_error": failed} {
		var text string
		if json.Unmarshal(delivery[member], &text) == nil && text != "" {
			delivery[member], changed = json.RawMessage(shown), true
		}
	}
	return changed
}

func (v visibleProjects) hides(agent contracts.DispatchWorkflowActor) bool {
	return agent.HiddenFrom("", v.sees) || v.hiddenSessions[agent.ID]
}

func (v visibleProjects) redactAgents(encoded json.RawMessage) (json.RawMessage, error) {
	agents, err := contracts.FindDispatchAgents(encoded)
	if err != nil {
		return nil, err
	}
	shown, _ := agents.Hide(v.hides)
	return shown, nil
}

func (v visibleProjects) session(id string) string {
	if v.hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id}) {
		return contracts.DispatchHiddenWorkflowActorID
	}
	return id
}

func (v visibleProjects) role(name string) string {
	if slices.ContainsFunc(legionclaim.RoleProjects(name), func(project string) bool { return slices.Contains(v.hidden, project) }) {
		return contracts.DispatchHiddenWorkflowActorID
	}
	return name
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

func readResultSources(ctx context.Context, q store.Queryer, issues []string) (map[string]contracts.DispatchCheckResultSource, error) {
	rows, err := q.Query(ctx, `
		select r.id::text, i.project_key, r.role
		from check_results r join issues i on i.key = r.issue_key
		where r.id::text in (
			select jsonb_array_elements_text(e.payload->'results') from events e
			where e.issue_key = any($1) and e.type = $2 and jsonb_typeof(e.payload->'results') = 'array')`,
		issues, model.CheckStateChangedEventType)
	if err != nil {
		return nil, fmt.Errorf("read where the results of the issues' checks were recorded: %w", err)
	}
	sources := map[string]contracts.DispatchCheckResultSource{}
	var id string
	var source contracts.DispatchCheckResultSource
	if _, err := pgx.ForEachRow(rows, []any{&id, &source.Project, &source.Role}, func() error {
		sources[id] = source
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read where the results of the issues' checks were recorded: %w", err)
	}
	return sources, nil
}

var pullRequestEventTypes = []string{
	model.IssueDeployed.Type(), model.IssuePullRequestAttributionChanged.Type(), model.IssuePullRequestClosed.Type(),
	model.PullRequestFinalized.Type(), model.WorkflowTaskGitHubReadinessChanged.Type(),
}

const pullRequestsPerRead = 500

func readVisiblePullRequests(ctx context.Context, q store.Queryer, projects, issues []string) (map[delivery.PullRequestKey]bool, error) {
	rows, err := q.Query(ctx, `
		select distinct coalesce(nullif(payload->>'repo', ''), payload->>'repository', '') as repo, (payload->>'number')::integer as number
		from events
		where issue_key = any($1) and type = any($2) and jsonb_typeof(payload->'number') = 'number'
		order by repo, number`, issues, pullRequestEventTypes)
	if err != nil {
		return nil, fmt.Errorf("read the pull requests that the issues' events name: %w", err)
	}
	pulls, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.PullRequestKey])
	if err != nil {
		return nil, fmt.Errorf("read the pull requests that the issues' events name: %w", err)
	}
	visible := make(map[delivery.PullRequestKey]bool, len(pulls))
	for some := range slices.Chunk(pulls, pullRequestsPerRead) {
		uses, err := delivery.ReadPullRequestItemUses(ctx, q, some, projects, false, true)
		if err != nil {
			return nil, fmt.Errorf("read which pull requests the records may name: %w", err)
		}
		for index, use := range uses {
			visible[some[index]] = !use.Hidden && !use.UnobservedKind
		}
	}
	return visible, nil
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
