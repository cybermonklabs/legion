package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Decided is an answer that a person gave to an ask, or their decline of it, as its event holds it.
// At is the time of the transaction that wrote it, which the reviews of the same act have too.
type Decided struct {
	Event    int64
	AskID    string
	By       model.Actor
	At       time.Time
	Answer   *model.AskAnswer
	Declined *model.AskResolution
}

const decidedColumns = `e.id, e.payload->>'id' as ask_id, e.actor, e.created_at, e.payload->'answer' as answer, null::jsonb as resolution`

var decidedStatement = `
	with decided as materialized (
		select e.id, e.type, e.payload, e.actor, e.created_at
		from events e
		where e.type in ('ask.answered', 'ask.resolved') and e.payload->>'id' = any($1::text[])
	)
	select * from (` + rows.AnswerEvents(decidedColumns, `decided e`, `true`) + `) answered
	union all
	select * from (
		select distinct on (e.payload->>'id', e.payload->'resolution'->>'at')
		       e.id, e.payload->>'id', e.payload->'resolution'->'actor', e.created_at, null::jsonb, e.payload->'resolution'
		from decided e
		where e.type = 'ask.resolved' and e.payload->'resolution'->>'kind' = '` + model.AskResolutionDeclined + `'
		  and e.payload->'resolution'->'actor'->>'kind' = 'user'
		order by e.payload->>'id', e.payload->'resolution'->>'at', e.id
	) declined
	order by 1`

// DecidedUnchecked reads every answer that the asks were given and every decline of them, the first one first.
func (r *Reads) DecidedUnchecked(ctx context.Context, askIDs []string) ([]Decided, error) {
	if len(askIDs) == 0 {
		return nil, nil
	}
	found, err := r.db.Query(ctx, decidedStatement, askIDs)
	if err != nil {
		return nil, fmt.Errorf("read what was decided of asks: %w", err)
	}
	return pgx.CollectRows(found, func(row pgx.CollectableRow) (Decided, error) {
		var decided Decided
		var by, answer, resolution []byte
		if err := row.Scan(&decided.Event, &decided.AskID, &by, &decided.At, &answer, &resolution); err != nil {
			return Decided{}, fmt.Errorf("scan what was decided of an ask: %w", err)
		}
		if err := json.Unmarshal(by, &decided.By); err != nil {
			return Decided{}, fmt.Errorf("decode who decided in event %d: %w", decided.Event, err)
		}
		if resolution != nil {
			if err := json.Unmarshal(resolution, &decided.Declined); err != nil {
				return Decided{}, fmt.Errorf("decode the decline of event %d: %w", decided.Event, err)
			}
			return decided, nil
		}
		if err := json.Unmarshal(answer, &decided.Answer); err != nil {
			return Decided{}, fmt.Errorf("decode the answer of event %d: %w", decided.Event, err)
		}
		return decided, nil
	})
}

// OfIssueUnchecked reads the ids of the asks that stand on an issue.
func (r *Reads) OfIssueUnchecked(ctx context.Context, key string) ([]string, error) {
	found, err := r.db.Query(ctx, `select a.id::text from `+rows.Unchecked(rows.ID, rows.IssueKey)+` a where a.issue_key = $1`, key)
	if err != nil {
		return nil, fmt.Errorf("read the asks of an issue: %w", err)
	}
	return pgx.CollectRows(found, pgx.RowTo[string])
}

// AnsweredBy reads the newest answers that who gave, of those that viewer reads and the filters keep,
// and counts them all. Answers of one time come in the descending order of their events as text.
func (r *Reads) AnsweredBy(ctx context.Context, who model.Actor, viewer model.Viewer, filters ownhistory.Filters, limit int) ([]Decided, int, error) {
	args := []any{model.CanonicalLogin(who.ID)}
	from := ` from person_answers mine where mine.login = $1 and mine.event_id is not null` + ownDecided(&args, viewer, filters, ownhistory.Columns{
		Project: "mine.project_key", Issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		ActRecorded: "mine.act_recorded", TokenName: "mine.token_name", At: "mine.at",
	})
	var total int
	if err := r.db.QueryRow(ctx, `select count(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count what a person answered: %w", err)
	}
	decided, _, err := r.decidedIn(ctx, `select mine.event_id, mine.ask_id::text`+from+`
		order by mine.at desc, mine.event_id::text collate "C" desc limit `+strconv.Itoa(limit), args, limit)
	return decided, total, err
}

// DeclinedBy is AnsweredBy for the declines that who gave.
func (r *Reads) DeclinedBy(ctx context.Context, who model.Actor, viewer model.Viewer, filters ownhistory.Filters, limit int) ([]Decided, int, error) {
	args := []any{model.CanonicalLogin(who.ID)}
	return r.decidedIn(ctx, `
		select declined.id, a.id::text
		from `+rows.Unchecked(rows.ID, rows.RowResolution, rows.IssueKey, rows.DocumentIssue, rows.ProjectKey)+` a
		join lateral (
			select e.id, e.created_at from events e
			where e.type = 'ask.resolved' and e.payload->>'id' = a.id::text
			  and e.payload->'resolution'->>'kind' = '`+model.AskResolutionDeclined+`'
			order by e.id limit 1
		) declined on true
		where a.row_resolution->>'kind' = '`+model.AskResolutionDeclined+`' and a.row_resolution->'actor'->>'kind' = 'user'
		  and user_threads_login(a.row_resolution->'actor'->>'id') = $1`+ownDecided(&args, viewer, filters, ownhistory.Columns{
		Project: "a.project_key", Issue: "coalesce(a.issue_key, a.document_issue)",
		ActRecorded: "coalesce(a.row_resolution->'actor'->'act', 'null'::jsonb) <> 'null'::jsonb",
		TokenName:   "a.row_resolution->'actor'->'act'->>'token_name'", At: "declined.created_at",
	})+`
		order by declined.created_at desc, declined.id::text collate "C" desc`, args, limit)
}

func ownDecided(args *[]any, viewer model.Viewer, filters ownhistory.Filters, columns ownhistory.Columns) string {
	_, under := refs.IssueWalks(viewer, "$2")
	seen := ""
	if !access.SeesEveryRow(viewer) {
		*args = append(*args, access.VisibilityArgument(viewer))
		seen = " and " + access.ProjectClause(columns.Project, "$2")
	}
	return seen + filters.Where(args, columns, under)
}

func (r *Reads) decidedIn(ctx context.Context, statement string, args []any, limit int) ([]Decided, int, error) {
	found, err := r.db.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list what a person decided: %w", err)
	}
	events := map[int64]bool{}
	var askIDs []string
	var event int64
	var askID string
	all := 0
	if _, err := pgx.ForEachRow(found, []any{&event, &askID}, func() error {
		if all++; all <= limit {
			events[event] = true
			askIDs = append(askIDs, askID)
		}
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("list what a person decided: %w", err)
	}
	decided, err := r.DecidedUnchecked(ctx, askIDs)
	if err != nil {
		return nil, 0, err
	}
	return slices.DeleteFunc(decided, func(one Decided) bool { return !events[one.Event] }), all, nil
}

// Act is the act of the agent through which the person decided, or nil.
func (d Decided) Act() *model.ActorAct {
	if d.By.Act == nil && d.Answer != nil {
		return d.Answer.Act
	}
	return d.By.Act
}

// Through reads the tokens of who that acts record, in the order of the acts. A token has the scopes
// that its act recorded, else those that it holds now.
func (r *Reads) Through(ctx context.Context, who model.Actor, acts []*model.ActorAct) ([]*model.MyAnswerToken, error) {
	said := make([]Said, len(acts))
	for index, act := range acts {
		said[index].through(act)
	}
	if err := r.scopeTokens(ctx, who, said); err != nil {
		return nil, err
	}
	tokens := make([]*model.MyAnswerToken, len(acts))
	for index := range said {
		tokens[index] = said[index].Token
	}
	return tokens, nil
}

// Asked is an ask as a list of what was decided shows it.
type Asked struct {
	ID, Ref, Question, Kind, State string
	// Project is the project of the ask's issue or document, and OnIssue the issue of either, or "".
	Project, OnIssue string
	// ArtifactID is the document that the ask stands on, or "".
	ArtifactID string
	EditedAt   *time.Time
	// Person is whom the ask waits on, or "".
	Person   string
	Issue    *SaidIssue
	Document *model.OpenAskDocument

	holds      Ask
	resolution *model.AskResolution
}

// Holds says that the ask still holds what was decided, and nothing since took its place.
func (a Asked) Holds(decided Decided) bool {
	if decided.Declined != nil {
		return a.State == rows.StateResolved && a.resolution != nil &&
			a.resolution.Kind == model.AskResolutionDeclined && a.resolution.At.Equal(decided.Declined.At)
	}
	return decided.Answer != nil && AnswerStands(a.holds, decided.Answer.At)
}

// Asked reads those of the asks that viewer may open, by their ids.
func (r *Reads) Asked(ctx context.Context, viewer model.Viewer, askIDs []string) (map[string]Asked, error) {
	asked := make(map[string]Asked, len(askIDs))
	if len(askIDs) == 0 {
		return asked, nil
	}
	columns := []rows.Column{rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt, rows.RowState, rows.RowAnswer,
		rows.RowResolution, rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle, rows.DocumentProject, rows.DocumentSlug, rows.DocumentName,
		rows.DocumentIssue, rows.ArtifactID}
	args, from := []any{askIDs}, rows.Unchecked(columns...)
	if !access.SeesEveryRow(viewer) {
		args, from = append(args, access.VisibilityArgument(viewer)), rows.Seen("$2", columns...)
	}
	found, err := r.db.Query(ctx, `
		select a.id::text, `+rows.OwnRoute+`, a.question, a.kind, a.row_state, a.row_answer, a.row_resolution, a.node_answer, a.edited_at,
		       a.person, a.issue_key, a.issue_title, a.project_key, a.document_project, a.document_slug, a.document_name,
		       coalesce(a.issue_key, a.document_issue), a.artifact_id::text
		from `+from+` a
		where a.id = any($1::uuid[])`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the asks of what was decided: %w", err)
	}
	defer found.Close()
	for found.Next() {
		var ask Asked
		var state string
		var ref, person, issueKey, issueTitle, issueProject, project, slug, name, onIssue, artifactID *string
		var answer, resolution, nodeAnswer []byte
		if err := found.Scan(&ask.ID, &ref, &ask.Question, &ask.Kind, &state, &answer, &resolution, &nodeAnswer, &ask.EditedAt,
			&person, &issueKey, &issueTitle, &issueProject, &project, &slug, &name, &onIssue, &artifactID); err != nil {
			return nil, fmt.Errorf("scan an ask of what was decided: %w", err)
		}
		if ask.holds, err = ReadAnswer(ask.ID, state, answer, nodeAnswer); err != nil {
			return nil, err
		}
		if resolution != nil {
			if err := json.Unmarshal(resolution, &ask.resolution); err != nil {
				return nil, fmt.Errorf("decode the resolution of ask %s: %w", ask.ID, err)
			}
		}
		ask.Ref, ask.Person, ask.State = nonNil(ref), nonNil(person), ask.holds.State
		ask.Project, ask.OnIssue, ask.ArtifactID = nonNil(issueProject), nonNil(onIssue), nonNil(artifactID)
		if issueKey != nil {
			ask.Issue = &SaidIssue{Key: *issueKey, Title: nonNil(issueTitle), Project: nonNil(issueProject)}
		} else {
			ask.Document = &model.OpenAskDocument{Project: nonNil(project), Slug: nonNil(slug), Name: nonNil(name)}
		}
		asked[ask.ID] = ask
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("read the asks of what was decided: %w", err)
	}
	return asked, nil
}
