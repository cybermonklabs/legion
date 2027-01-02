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

// Decided is an answer that an ask was given, as its event holds it. At is the time of the transaction
// that wrote it, which the reviews of the same act have too.
type Decided struct {
	Event  int64
	AskID  string
	At     time.Time
	Answer model.AskAnswer
}

// DecidedPartUnchecked reads every answer that the asks were given whose ids are in the text array ids, in no order.
//
// A row policy keeps a condition on the payload out of every index, so dispatch_ask_event_keys finds the events. A request
// gets those alone that its caller may see.
func DecidedPartUnchecked(ids string, decided *[]Decided) Part {
	return Part{
		Select: `
			with decided as materialized (
				select e.id, e.type, e.payload, e.actor, e.created_at
				from events e
				where e.id = any(array(select found.id from public.dispatch_ask_event_keys(` + ids + `) found))
			)
			` + rows.AnswerEvents(`e.id, e.payload->>'id' as ask_id, e.created_at, e.payload->'answer' as answer`, `decided e`, `true`),
		Keep: func(row pgx.Row) error {
			var read Decided
			var answer []byte
			if err := row.Scan(&read.Event, &read.AskID, &read.At, &answer); err != nil {
				return fmt.Errorf("scan an answer of an ask: %w", err)
			}
			if err := json.Unmarshal(answer, &read.Answer); err != nil {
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

	holds Ask
}

// Holds says that the ask still holds the answer, and nothing since took its place.
func (a Asked) Holds(decided Decided) bool { return AnswerStands(a.holds, decided.Answer.At) }

// AskedPart reads those of the asks whose ids are in the uuid array ids that the viewer of the SightTable of its
// statement may open, and puts them into asked by their ids.
func AskedPart(ids string, asked map[string]*Asked) Part {
	from := rows.Seen(AnsweredSight, rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt, rows.RowState, rows.RowAnswer,
		rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle, rows.DocumentProject, rows.DocumentSlug, rows.DocumentName, rows.DocumentIssue)
	return Part{
		Select: `
			select a.id::text, ` + rows.OwnRoute + `, a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at, a.person,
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
	var answer, nodeAnswer []byte
	var ref, person, issueKey, issueTitle, issueProject, project, slug, name *string
	if err := row.Scan(&ask.ID, &ref, &ask.Question, &ask.Kind, &state, &answer, &nodeAnswer, &ask.EditedAt, &person,
		&issueKey, &issueTitle, &issueProject, &project, &slug, &name); err != nil {
		return nil, err
	}
	ask.Ref, ask.Person = nonNil(ref), nonNil(person)
	var err error
	if ask.holds, err = ReadAnswer(ask.ID, state, answer, nodeAnswer); err != nil {
		return nil, err
	}
	ask.State = ask.holds.State
	if issueKey != nil {
		ask.Issue = &SaidIssue{Key: *issueKey, Title: nonNil(issueTitle), Project: nonNil(issueProject)}
	} else {
		ask.Document = &model.OpenAskDocument{Project: nonNil(project), Slug: nonNil(slug), Name: nonNil(name)}
	}
	return &ask, nil
}
