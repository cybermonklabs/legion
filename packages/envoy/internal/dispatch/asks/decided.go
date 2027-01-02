package asks

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Part is a select in a statement that its caller writes. Keep keeps one of its rows.
type Part struct {
	Select string
	Keep   func(row pgx.Row) error
}

// Decided is an answer that an ask was given, or a person's decline of it, as its event holds it. Recorded is the
// time of the transaction that wrote the event, which the reviews of the same act have too.
type Decided struct {
	Event    int64
	AskID    string
	Recorded time.Time
	// Answer is nil for a decline, and Decline is nil for an answer.
	Answer  *model.AskAnswer
	Decline *model.AskResolution
}

// TurnsUnchecked selects the events that opened, edited, answered or resolved the asks whose ids are in the text array ids.
//
// A row policy keeps a condition on the payload out of every index, so dispatch_ask_event_keys finds the events. A request
// gets those alone that its caller may see.
func TurnsUnchecked(ids string) string {
	return `select e.id, e.type, e.payload, e.actor, e.created_at from events e
		where e.id = any(array(select found.id from public.dispatch_ask_event_keys(` + ids + `) found))`
}

// DecidedPartUnchecked reads every answer and every decline of the asks whose ids are in the text array ids, in no order.
// A retried request appends its decline again, as it does its answer (rows.AnswerEvents).
func DecidedPartUnchecked(ids string, decided *[]Decided) Part {
	return Part{
		Select: `
			with decided as materialized (` + TurnsUnchecked(ids) + `)
			select given.* from (` + rows.AnswerEvents(`e.id, e.payload->>'id' as ask_id, e.created_at, e.payload->'answer' as answer, null::jsonb as decline`, `decided e`, `true`) + `) given
			union all
			select declined.* from (
				select distinct on (e.payload->>'id', e.payload->'resolution'->>'at')
				       e.id, e.payload->>'id', e.created_at, null::jsonb, e.payload->'resolution'
				from decided e
				where e.type = 'ask.resolved' and e.payload->'resolution'->>'kind' = '` + model.AskResolutionDeclined + `'
				order by e.payload->>'id', e.payload->'resolution'->>'at', e.id
			) declined`,
		Keep: func(row pgx.Row) error {
			var read Decided
			var answer, decline []byte
			if err := row.Scan(&read.Event, &read.AskID, &read.Recorded, &answer, &decline); err != nil {
				return fmt.Errorf("scan an answer of an ask: %w", err)
			}
			held, into := answer, any(&read.Answer)
			if answer == nil {
				held, into = decline, &read.Decline
			}
			if err := json.Unmarshal(held, into); err != nil {
				return fmt.Errorf("decode the answer of event %d: %w", read.Event, err)
			}
			*decided = append(*decided, read)
			return nil
		},
	}
}

// AnsweredSight is the visibility argument of SightTable, where a select reads from sight.
const AnsweredSight = `sight.bound`

// SightTable is a common table, sight, of one row that holds the visibility argument (access.VisibilityArgument) that
// parameter binds, with all set where no row is hidden from the viewer: the clauses look at sees alone, which does not
// name each project then. Postgres keeps one plan for every caller, since it does not see the argument where it plans.
func SightTable(parameter string) string {
	return `sight as materialized (
			select viewer.bound || jsonb_build_object('all', ` + access.EveryRowSeen("viewer.bound") + `) as bound
			from (select ` + parameter + `::jsonb as bound) viewer
		)`
}

// Asked is an ask as a list of answers shows it.
type Asked struct {
	ID, Ref, Question, Kind, State string
	EditedAt                       *time.Time
	// Person is whom the ask waits on, or "".
	Person   string
	Issue    *SaidIssue
	Document *model.OpenAskDocument

	holds      Ask
	resolution *model.AskResolution
}

// Holds says that the ask still holds the answer or the decline, and nothing since took its place.
func (a Asked) Holds(decided Decided) bool {
	if decided.Decline != nil {
		return a.State == rows.StateResolved && a.resolution != nil && a.resolution.Kind == decided.Decline.Kind &&
			a.resolution.At.Equal(decided.Decline.At)
	}
	return AnswerStands(a.holds, decided.Answer.At)
}

// Project is the key of the project of the ask's issue or document.
func (a Asked) Project() string {
	if a.Issue != nil {
		return a.Issue.Project
	}
	return a.Document.Project
}

// AskedPart reads those of the asks whose ids are in the uuid array ids that the viewer of the SightTable of its
// statement may open, and puts them into asked by their ids.
func AskedPart(ids string, asked map[string]*Asked) Part {
	from := rows.Seen(AnsweredSight, rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt, rows.RowState, rows.RowAnswer,
		rows.RowResolution, rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle, rows.DocumentProject, rows.DocumentSlug, rows.DocumentName, rows.DocumentIssue)
	return Part{
		Select: `
			select a.id::text, ` + rows.OwnRoute + `, a.question, a.kind, a.row_state, a.row_answer, a.row_resolution, a.node_answer, a.edited_at, a.person,
			       a.issue_key, a.issue_title, a.project_key, a.document_project, a.document_slug, a.document_name
			from sight cross join lateral ` + from + ` a where a.id = any(` + ids + `)`,
		Keep: func(row pgx.Row) error {
			ask, err := scanAsked(row)
			if err != nil {
				return fmt.Errorf("read the ask of an answer: %w", err)
			}
			asked[ask.ID] = ask
			return nil
		},
	}
}

func scanAsked(row pgx.Row) (*Asked, error) {
	var ask Asked
	var state string
	var answer, resolution, nodeAnswer []byte
	var ref, person, issueKey, issueTitle, issueProject, project, slug, name *string
	if err := row.Scan(&ask.ID, &ref, &ask.Question, &ask.Kind, &state, &answer, &resolution, &nodeAnswer, &ask.EditedAt, &person,
		&issueKey, &issueTitle, &issueProject, &project, &slug, &name); err != nil {
		return nil, err
	}
	ask.Ref, ask.Person = nonNil(ref), nonNil(person)
	var err error
	if ask.holds, err = ReadAnswer(ask.ID, state, answer, nodeAnswer); err != nil {
		return nil, err
	}
	ask.State = ask.holds.State
	if resolution != nil {
		if err := json.Unmarshal(resolution, &ask.resolution); err != nil {
			return nil, fmt.Errorf("decode the resolution of ask %s: %w", ask.ID, err)
		}
	}
	if issueKey != nil {
		ask.Issue = &SaidIssue{Key: *issueKey, Title: nonNil(issueTitle), Project: nonNil(issueProject)}
	} else {
		ask.Document = &model.OpenAskDocument{Project: nonNil(project), Slug: nonNil(slug), Name: nonNil(name)}
	}
	return &ask, nil
}
