package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Decided is an answer that a person gave to an ask, or their decline of it, as its event holds it.
// At of an answer is the time of the transaction that wrote it, which the reviews of the same act have
// too, and At of a decline is the time that its resolution names, to the microsecond.
type Decided struct {
	Event    int64
	AskID    string
	By       model.Actor
	At       time.Time
	Answer   *model.AskAnswer
	Declined *model.AskResolution
}

// decidedOf selects what decidedRow scans, in no order, of the asks whose ids are in the text array ids. It
// names every type of events_ask_payload_id, since for two of them Postgres also reads all of events_issue_ask_turns.
func decidedOf(ids string) string {
	return `
	with decided as materialized (
		select e.id, e.type, e.payload, e.actor, e.created_at
		from events e
		where e.type in ('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved') and e.payload->>'id' = any(` + ids + `)
	)
	select * from (` + rows.AnswerEvents(`e.id, e.payload->>'id' as ask_id, e.actor, e.created_at, e.payload->'answer' as answer, null::jsonb as resolution`, `decided e`, `true`) + `) answered
	union all
	select * from (
		select distinct on (e.payload->>'id', e.payload->'resolution'->>'at')
		       e.id, e.payload->>'id', e.payload->'resolution'->'actor', (e.payload->'resolution'->>'at')::timestamptz, null::jsonb, e.payload->'resolution'
		from decided e
		where e.type = 'ask.resolved' and e.payload->'resolution'->>'kind' = '` + model.AskResolutionDeclined + `'
		  and e.payload->'resolution'->'actor'->>'kind' = 'user'
		order by e.payload->>'id', e.payload->'resolution'->>'at', e.id
	) declined`
}

// DecidedUnchecked reads every answer that the asks were given and every decline of them, the first one
// first.
func (r *Reads) DecidedUnchecked(ctx context.Context, askIDs []string) ([]Decided, error) {
	if len(askIDs) == 0 {
		return nil, nil
	}
	found, err := r.db.Query(ctx, decidedOf(`$1::text[]`)+` order by 1`, askIDs)
	if err != nil {
		return nil, fmt.Errorf("read what was decided of asks: %w", err)
	}
	return pgx.CollectRows(found, func(row pgx.CollectableRow) (Decided, error) { return scanDecided(row) })
}

func scanDecided(row pgx.Row) (Decided, error) {
	var read decidedRow
	if err := row.Scan(read.targets()...); err != nil {
		return Decided{}, fmt.Errorf("scan what was decided of an ask: %w", err)
	}
	return read.decided()
}

type decidedRow struct {
	event                  *int64
	askID                  *string
	at                     *time.Time
	by, answer, resolution []byte
}

func (row *decidedRow) targets() []any {
	return []any{&row.event, &row.askID, &row.by, &row.at, &row.answer, &row.resolution}
}

func (row *decidedRow) decided() (Decided, error) {
	decided := Decided{Event: *row.event, AskID: *row.askID, At: *row.at}
	if err := json.Unmarshal(row.by, &decided.By); err != nil {
		return Decided{}, fmt.Errorf("decode who decided in event %d: %w", decided.Event, err)
	}
	if row.resolution != nil {
		if err := json.Unmarshal(row.resolution, &decided.Declined); err != nil {
			return Decided{}, fmt.Errorf("decode the decline of event %d: %w", decided.Event, err)
		}
		return decided, nil
	}
	if err := json.Unmarshal(row.answer, &decided.Answer); err != nil {
		return Decided{}, fmt.Errorf("decode the answer of event %d: %w", decided.Event, err)
	}
	return decided, nil
}

// Part is a select in a statement that its caller writes. Keep keeps one of its rows.
type Part struct {
	Select string
	Keep   func(row pgx.Row) error
}

// DecidedPartUnchecked is DecidedUnchecked, in no order, for the asks whose ids are in the text array ids.
func DecidedPartUnchecked(ids string, decided *[]Decided) Part {
	return Part{Select: decidedOf(ids), Keep: func(row pgx.Row) error {
		read, err := scanDecided(row)
		*decided = append(*decided, read)
		return err
	}}
}

// AskedPart is QueueAsked without the roots, for the asks whose ids are in the uuid array ids and the access of the
// SightTable of its statement.
func AskedPart(ids string, asked map[string]*Asked) Part {
	columns, from := askedColumns(judgedInSQL, AnsweredSight, false)
	return Part{Select: `select ` + columns + ` from sight cross join lateral ` + from + ` a where a.id = any(` + ids + `)`, Keep: func(row pgx.Row) error {
		var read askedRow
		if err := row.Scan(read.targets()...); err != nil {
			return fmt.Errorf("scan an ask of what was decided: %w", err)
		}
		ask, err := read.asked()
		if err == nil {
			asked[ask.ID] = ask
		}
		return err
	}}
}

// OfIssueUnchecked reads the ids of the asks that stand on an issue.
func (r *Reads) OfIssueUnchecked(ctx context.Context, key string) ([]string, error) {
	found, err := r.db.Query(ctx, `select a.id::text from `+rows.Unchecked(rows.ID, rows.IssueKey)+` a where a.issue_key = $1`, key)
	if err != nil {
		return nil, fmt.Errorf("read the asks of an issue: %w", err)
	}
	return pgx.CollectRows(found, pgx.RowTo[string])
}

// OwnDecided are the newest of what a person decided, in no order, and how many there are of all.
type OwnDecided struct {
	Newest []Decided
	Total  int
}

// PerAnswer is what the caller of QueueAnsweredBy reads beside each answer: Select is a select over the event of
// the answer, aliased e, and its parts said.id and said.approval, for the viewer whose visibility argument is
// AnsweredSight. Order orders its rows by their columns, under the alias given. Targets take one row, all null
// where the select has none, and Keep keeps it for the answer of the event.
type PerAnswer struct {
	Select, Order string
	Targets       []any
	Keep          func(event int64) error
}

// AnsweredSight is the visibility argument that SightTable resolves, where a select reads from sight.
const AnsweredSight = `sight.bound`

// SightTable is a common table, sight, of one row: arg is the access of the credential that parameter binds, for
// access.ArgumentViewer, and bound the same with all set where no row is hidden from it.
func SightTable(parameter string) string {
	return `sight as materialized (
			select credential.arg, judged.every_row, credential.arg || jsonb_build_object('all', judged.every_row) as bound
			from (select ` + access.ResolveArgumentSQL(parameter) + ` as arg offset 0) credential
			cross join lateral (select ` + access.EveryRowSeen("credential.arg") + ` as every_row offset 0) judged
		)`
}

const sightOfMine = `(select bound from sight)`

// EventParts unpacks once what an answer and a PerAnswer read of the payload of its event, aliased e.
const EventParts = `jsonb_to_record(e.payload) as said(id text, answer jsonb, approval jsonb)`

// judgedInSQL stands for a viewer whom only the statement knows, so the statement judges each row.
var judgedInSQL = model.Viewer{}

// QueueAnsweredBy queues the read of the newest answers that who gave, of those that the credential reads and
// the filters keep, and puts their asks into asked. It resolves the access of the credential in the statement
// of the answers, and puts it into viewer. Answers of one time go by their events as text, in descending
// order.
func QueueAnsweredBy(b *pgx.Batch, who model.Actor, credential []byte, filters ownhistory.Filters, limit int, each PerAnswer, own *OwnDecided, asked map[string]*Asked, viewer *model.Viewer) {
	args := []any{model.CanonicalLogin(who.ID), limit, string(credential)}
	_, under := refs.IssueWalks(judgedInSQL, sightOfMine)
	kept := filters.Where(&args, ownhistory.Columns{
		Project: "mine.project_key", Issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		ActRecorded: "mine.act_recorded", TokenName: "mine.token_name", At: "mine.at", OnePlan: true,
	}, under)
	once := "not materialized"
	if filters.NamesRoot() {
		once = "materialized"
	}
	columns, _ := askedColumns(judgedInSQL, AnsweredSight, true)
	from := rows.Unchecked(askedOf...)
	b.Queue(`
		with `+SightTable("$3")+`, mine as `+once+` (
			select mine.event_id, mine.at from person_answers mine
			where mine.login = (select $1::text) and mine.event_id is not null
			  and ((select every_row from sight) or `+access.ProjectClause("mine.project_key", sightOfMine)+`)`+kept+`
		), page as materialized (
			select mine.event_id from mine order by mine.at desc, mine.event_id::text collate "C" desc limit (select $2::bigint)
		)
		select counted.total, case row_number() over () when 1 then (select arg from sight) end, given.*
		from (select count(*) as total from mine) counted
		left join (
			select e.id as event_id, said.id as ask_id, e.actor, e.created_at, said.answer, null::jsonb as resolution, `+columns+`, beside.*
			from page cross join sight join events e on e.id = page.event_id
			cross join lateral `+EventParts+`
			left join `+from+` a on a.id = said.id::uuid
			left join lateral (`+each.Select+`) beside on true
		) given on true
		order by given.event_id, `+each.Order, args...).Query(func(found pgx.Rows) error {
		for found.Next() {
			var read decidedRow
			var ask askedRow
			var sight []byte
			if err := found.Scan(slices.Concat([]any{&own.Total, &sight}, read.targets(), ask.targets(), each.Targets)...); err != nil {
				return fmt.Errorf("scan what a person answered: %w", err)
			}
			if sight != nil {
				var err error
				if *viewer, err = access.ArgumentViewer(sight); err != nil {
					return err
				}
			}
			if read.event == nil {
				continue
			}
			if last := len(own.Newest) - 1; last < 0 || own.Newest[last].Event != *read.event {
				decided, err := read.decided()
				if err != nil {
					return err
				}
				if asked[decided.AskID], err = ask.asked(); err != nil {
					return err
				}
				own.Newest = append(own.Newest, decided)
			}
			if err := each.Keep(*read.event); err != nil {
				return err
			}
		}
		if err := found.Err(); err != nil {
			return fmt.Errorf("list what a person answered: %w", err)
		}
		return nil
	})
}

// QueueDeclinedBy is QueueAnsweredBy for the declines that who gave, of those that viewer reads. It reads neither
// their asks nor their events (QueueDeclineEvents), and it can read more than limit where several have one time.
func QueueDeclinedBy(b *pgx.Batch, who model.Actor, viewer model.Viewer, filters ownhistory.Filters, limit int, own *OwnDecided) {
	columns := []rows.Column{rows.ID, rows.RowResolution}
	if filters.ByPlace() || !access.SeesEveryRow(viewer) {
		columns = append(columns, rows.ProjectKey, rows.IssueKey, rows.DocumentIssue)
	}
	const at = `(a.row_resolution->>'at')::timestamptz`
	args := []any{model.CanonicalLogin(who.ID), limit}
	seen := ""
	if !access.SeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
		seen = " and " + access.ProjectClause("a.project_key", "$3")
	}
	_, under := refs.IssueWalks(viewer, "$3")
	kept := seen + filters.Where(&args, ownhistory.Columns{
		Project: "a.project_key", Issue: "coalesce(a.issue_key, a.document_issue)",
		ActRecorded: "coalesce(a.row_resolution->'actor'->'act', 'null'::jsonb) <> 'null'::jsonb",
		TokenName:   "a.row_resolution->'actor'->'act'->>'token_name'", At: at, OnePlan: true,
	}, under)
	b.Queue(`
		with mine as materialized (
			select a.id::text as ask_id, `+at+` as at, a.row_resolution as resolution
			from `+rows.Unchecked(columns...)+` a
			where a.row_resolution->>'kind' = '`+model.AskResolutionDeclined+`' and a.row_resolution->'actor'->>'kind' = 'user'
			  and user_threads_login(a.row_resolution->'actor'->>'id') = (select $1::text)`+kept+`
		)
		select counted.total, page.* from (select count(*) as total from mine) counted
		left join (select * from mine order by mine.at desc fetch first (select $2::bigint) rows with ties) page on true`, args...).Query(func(found pgx.Rows) error {
		var askID *string
		var at *time.Time
		var resolution []byte
		if _, err := pgx.ForEachRow(found, []any{&own.Total, &askID, &at, &resolution}, func() error {
			if askID == nil {
				return nil
			}
			decided := Decided{AskID: *askID, At: *at}
			if err := json.Unmarshal(resolution, &decided.Declined); err != nil {
				return fmt.Errorf("decode the decline of ask %s: %w", *askID, err)
			}
			decided.By = decided.Declined.Actor
			own.Newest = append(own.Newest, decided)
			return nil
		}); err != nil {
			return fmt.Errorf("list what a person declined: %w", err)
		}
		return nil
	})
}

// QueueDeclineEvents queues the read of the Event of each of the declines.
func QueueDeclineEvents(b *pgx.Batch, declines []*Decided) {
	if len(declines) == 0 {
		return
	}
	askIDs, times := make([]string, len(declines)), make([]time.Time, len(declines))
	for index, decline := range declines {
		askIDs[index], times[index] = decline.AskID, decline.At
	}
	b.Queue(`
		select declined.nth, event.id
		from unnest((select $1::text[]), (select $2::timestamptz[])) with ordinality as declined(ask_id, at, nth)
		cross join lateral (
			select e.id from events e
			where e.type = 'ask.resolved' and e.payload->>'id' = declined.ask_id
			  and e.payload->'resolution'->>'kind' = '`+model.AskResolutionDeclined+`'
			  and (e.payload->'resolution'->>'at')::timestamptz = declined.at
			order by e.id limit 1
		) event`, askIDs, times).Query(func(found pgx.Rows) error {
		var nth int
		var event int64
		if _, err := pgx.ForEachRow(found, []any{&nth, &event}, func() error {
			declines[nth-1].Event = event
			return nil
		}); err != nil {
			return fmt.Errorf("read the events of declines: %w", err)
		}
		return nil
	})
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
	EditedAt         *time.Time
	// Person is whom the ask waits on, or "".
	Person   string
	Issue    *SaidIssue
	Document *model.OpenAskDocument
	// Root is the topmost issue over OnIssue that the viewer reaches through issues that they read, which
	// is OnIssue where they reach none, or "" where it was not asked for.
	Root string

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

// QueueAsked queues the read of those of the asks that viewer may open, which it puts into asked by their
// ids. It reads the Root of each where roots says so.
func QueueAsked(b *pgx.Batch, viewer model.Viewer, askIDs []string, roots bool, asked map[string]*Asked) {
	if len(askIDs) == 0 {
		return
	}
	args := []any{askIDs}
	if !access.SeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
	}
	columns, from := askedColumns(viewer, "$2", roots)
	b.Queue(`select `+columns+` from `+from+` a where a.id = any((select $1::uuid[])::uuid[])`, args...).Query(func(found pgx.Rows) error {
		var row askedRow
		if _, err := pgx.ForEachRow(found, row.targets(), func() error {
			ask, err := row.asked()
			if err == nil {
				asked[ask.ID] = ask
			}
			return err
		}); err != nil {
			return fmt.Errorf("read the asks of what was decided: %w", err)
		}
		return nil
	})
}

var askedOf = []rows.Column{rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt, rows.RowState, rows.RowAnswer,
	rows.RowResolution, rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle, rows.DocumentProject, rows.DocumentSlug, rows.DocumentName,
	rows.DocumentIssue}

// askedColumns are what askedRow scans, over a select aliased a of the asks that viewer, bound at sight, may open.
func askedColumns(viewer model.Viewer, sight string, roots bool) (columns, from string) {
	from = rows.Unchecked(askedOf...)
	if !access.SeesEveryRow(viewer) {
		from = rows.Seen(sight, askedOf...)
	}
	root := "null::text"
	if roots {
		topIssue, _ := refs.IssueWalks(viewer, sight)
		root = topIssue("coalesce(a.issue_key, a.document_issue)")
	}
	return `a.id::text, ` + rows.OwnRoute + `, a.question, a.kind, a.row_state, a.row_answer, a.row_resolution, a.node_answer, a.edited_at,
		a.person, a.issue_key, a.issue_title, a.project_key, a.document_project, a.document_slug, a.document_name,
		coalesce(a.issue_key, a.document_issue), ` + root, from
}

type askedRow struct {
	id, ref, question, kind, state, person, issueKey, issueTitle, issueProject *string
	project, slug, name, onIssue, root                                         *string
	answer, resolution, nodeAnswer                                             []byte
	editedAt                                                                   *time.Time
}

func (row *askedRow) targets() []any {
	return []any{&row.id, &row.ref, &row.question, &row.kind, &row.state, &row.answer, &row.resolution, &row.nodeAnswer, &row.editedAt,
		&row.person, &row.issueKey, &row.issueTitle, &row.issueProject, &row.project, &row.slug, &row.name, &row.onIssue, &row.root}
}

func (row *askedRow) asked() (*Asked, error) {
	if row.id == nil {
		return nil, nil
	}
	ask := &Asked{ID: *row.id, Ref: nonNil(row.ref), Question: *row.question, Kind: *row.kind, Person: nonNil(row.person), EditedAt: row.editedAt,
		Project: nonNil(row.issueProject), OnIssue: nonNil(row.onIssue), Root: nonNil(row.root)}
	var err error
	if ask.holds, err = ReadAnswer(ask.ID, *row.state, row.answer, row.nodeAnswer); err != nil {
		return nil, err
	}
	ask.State = ask.holds.State
	if row.resolution != nil {
		if err := json.Unmarshal(row.resolution, &ask.resolution); err != nil {
			return nil, fmt.Errorf("decode the resolution of ask %s: %w", ask.ID, err)
		}
	}
	if row.issueKey != nil {
		ask.Issue = &SaidIssue{Key: *row.issueKey, Title: nonNil(row.issueTitle), Project: nonNil(row.issueProject)}
	} else {
		ask.Document = &model.OpenAskDocument{Project: nonNil(row.project), Slug: nonNil(row.slug), Name: nonNil(row.name)}
	}
	return ask, nil
}
