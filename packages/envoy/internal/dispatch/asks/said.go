package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Said is an answer that a person gave to an ask, or a reply that they wrote in its thread, with
// the ask as it is now or at the request's historical cut.
type Said struct {
	At time.Time
	// Kind is "answer" or "reply".
	Kind string

	// Answer is the answer of Event, and Current whether the ask still holds it. Token is the
	// token that the person's agent gave it through, or nil.
	Answer  *model.AskAnswer
	Event   *int64
	Current bool
	Token   *model.MyAnswerToken
	Reply   *SaidReply

	tokenWithoutScopes string

	AskID, Ref, Question, AskKind, State string
	EditedAt                             *time.Time
	// Person is whom the ask waits on, or "".
	Person   string
	Scope    model.TextScope
	Issue    *SaidIssue
	Document *model.OpenAskDocument
	// Root is the topmost issue over the ask's that the viewer reaches through issues that they read,
	// which is the ask's own where they reach none. It is "" for an ask of no issue.
	Root string
}

// SaidReply is a reply in the thread of an ask.
type SaidReply struct {
	ID, Body            string
	EditedAt, DeletedAt *time.Time
	DeletedBy           *model.Actor
	Scope               model.TextScope
}

// SaidIssue is the issue of an ask. Project is "" where the issue's row is gone.
type SaidIssue struct{ Key, Title, Project string }

func saidItem(topIssue func(issue string) string) string {
	return rows.OwnRoute + ` as ref,
			       a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at,
			       a.issue_key, a.issue_title, a.document_project, a.document_slug, a.document_name, a.person as waiting_on_person,
			       a.project_key, ` + topIssue("coalesce(a.issue_key, a.document_issue)") + `,
			       ` + readerScope(`$4`) + `,
			       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`
}

var saidAsk = rows.Unchecked(rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt,
	rows.RowState, rows.RowAnswer, rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle,
	rows.DocumentProject, rows.DocumentSlug, rows.DocumentName, rows.DocumentIssue)

// SaidBy reads a page of what who said to asks that viewer reads, newest first, and how many there
// are, also where the page is past the last. A token has the scopes that its act recorded. At
// present it falls back to those it holds now, or none if it is gone or belongs to another person.
func (r *Reads) SaidBy(ctx context.Context, who model.Actor, viewer model.Viewer, filters ownhistory.Filters, page Page) ([]Said, int, error) {
	args := []any{model.CanonicalLogin(who.ID), page.Limit, page.Offset, refs.VisibilityArg(who)}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return r.saidByAtCut(ctx, args, viewer, filters, cut)
	}
	seen := ""
	topIssue, under := refs.IssueWalks(viewer, "$5")
	if !access.SeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
		seen = " and " + access.ProjectClause("mine.project_key", "$5")
	}
	mine := `
			from person_answers mine
			where mine.login = $1` + seen + filters.Where(&args, ownhistory.Columns{
		Project: "mine.project_key", Issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		ActRecorded: "mine.act_recorded", TokenName: "mine.token_name", At: "mine.at",
	}, under)
	matched := ""
	if filters.NamesRoot() {
		matched = `matched as materialized (
			select mine.at, mine.event_id, mine.reply_id` + mine + `
		), `
		mine = `
			from matched mine`
	}
	found, err := r.db.Query(ctx, `
		with `+matched+`counted as (
			select count(*) as total`+mine+`
		), page as materialized (
			select mine.at, mine.event_id, mine.reply_id`+mine+`
			order by mine.at desc, mine.event_id desc nulls last, mine.reply_id desc nulls last
			limit $2 offset $3
		)
		select counted.total, item.*
		from counted
		left join (
			select m.at, case when m.event_id is null then 'reply' else 'answer' end as kind, a.id::text as ask_id,
			       e.payload->'answer' as answer, m.reply_id, c.body, m.event_id, c.edited_at as reply_edited_at,
			       c.deleted_at, c.deleted_by,
			       case when m.event_id is null then c.author->'act'
			            else coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') end as act,
			       `+saidItem(topIssue)+`
			from page m
			left join events e on e.id = m.event_id
			left join comments c on c.id = m.reply_id
			join `+saidAsk+` a on a.id = coalesce(c.ask_id, (e.payload->>'id')::uuid)
			limit $2
		) item on true
		order by item.at desc, item.event_id desc nulls last, item.reply_id desc nulls last
	`, args...)
	listed, total, err := collectSaid(found, err)
	if err != nil {
		return nil, 0, err
	}
	if err := r.scopeTokens(ctx, who, listed); err != nil {
		return nil, 0, err
	}
	return listed, total, nil
}

func (r *Reads) saidByAtCut(ctx context.Context, args []any, viewer model.Viewer, filters ownhistory.Filters, cut asof.Cut) ([]Said, int, error) {
	args = append(args, cut.Time())
	const project = "coalesce(i.project_key, ar.project_key)"
	seen := ""
	topIssue, under := refs.IssueWalks(viewer, "$6")
	if !access.SeesEveryRow(viewer) {
		args = append(args, access.VisibilityArgument(viewer))
		seen = " and " + access.ProjectClause(project, "$6")
	}
	where := seen + filters.Where(&args, ownhistory.Columns{
		Project: project, Issue: "coalesce(a.issue_key, ar.issue_key)",
		ActRecorded: "mine.act is not null", TokenName: "mine.act->>'token_name'", At: "mine.at",
	}, under)
	found, err := r.db.Query(ctx, `
		with answered as (
			`+rows.AnswerEvents(`e.created_at as at, `+store.CastableUUID(`e.payload->>'id'`)+` as ask_id,
			       e.id as event_id, e.payload->'answer' as answer,
			       coalesce(nullif(e.actor->'act', 'null'::jsonb), nullif(e.payload->'answer'->'act', 'null'::jsonb)) as act`,
		`events e`, `user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select at, ask_id, event_id, null::uuid as reply_id, answer, act from answered
			union all
			select c.created_at, c.ask_id, null, c.id, null, nullif(c.author->'act', 'null'::jsonb)
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user'
			  and user_threads_login(c.author->>'id') = $1 and c.created_at <= $5
		), eligible as materialized (
			select mine.*
			from mine
			join asks a on a.id = mine.ask_id
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where (i.key is not null or ar.id is not null)`+where+`
		), counted as (
			select count(*) as total from eligible
		), page as (
			select * from eligible
			order by at desc, event_id desc nulls last, reply_id desc nulls last
			limit $2 offset $3
		)
		select counted.total, item.*
		from counted left join lateral (
			select m.at, case when m.event_id is null then 'reply' else 'answer' end as kind, a.id::text as ask_id,
			       m.answer, m.reply_id::text, c.body, m.event_id, c.edited_at as reply_edited_at,
			       c.deleted_at, c.deleted_by, m.act, `+saidItem(topIssue)+`
			from page m left join comments c on c.id = m.reply_id
			join `+saidAsk+` a on a.id = m.ask_id
		) item on true
		order by item.at desc, item.event_id desc nulls last, item.reply_id desc nulls last`, args...)
	return collectSaid(found, err)
}

func collectSaid(found pgx.Rows, err error) ([]Said, int, error) {
	if err != nil {
		return nil, 0, fmt.Errorf("list what a person answered: %w", err)
	}
	defer found.Close()
	var listed []Said
	var total int
	for found.Next() {
		if values := found.RawValues(); values[1] == nil {
			dest := make([]any, len(values))
			dest[0] = &total
			if err := found.Scan(dest...); err != nil {
				return nil, 0, fmt.Errorf("scan how much a person answered: %w", err)
			}
			continue
		}
		var said Said
		var reply SaidReply
		var answer, act, deletedBy, askAnswer, nodeAnswer []byte
		var askState string
		var replyID, body, issueKey, issueTitle, issueProject, project, slug, name, person, root, scope, replyScope *string
		var deletedAt *time.Time
		if err := found.Scan(
			&total, &said.At, &said.Kind, &said.AskID, &answer, &replyID, &body, &said.Event, &reply.EditedAt, &deletedAt, &deletedBy, &act,
			&said.Ref, &said.Question, &said.AskKind, &askState, &askAnswer, &nodeAnswer, &said.EditedAt,
			&issueKey, &issueTitle, &project, &slug, &name, &person, &issueProject, &root, &scope, &replyScope,
		); err != nil {
			return nil, 0, fmt.Errorf("scan what a person answered: %w", err)
		}
		said.Person, said.Root, said.Scope = nonNil(person), nonNil(root), model.ScopeNamed(scope)
		if issueKey != nil {
			said.Issue = &SaidIssue{Key: *issueKey, Title: *issueTitle, Project: nonNil(issueProject)}
		} else {
			said.Document = &model.OpenAskDocument{Project: *project, Slug: *slug, Name: *name}
		}
		ask, err := ReadAnswer(said.AskID, askState, askAnswer, nodeAnswer)
		if err != nil {
			return nil, 0, err
		}
		said.State = ask.State
		if said.Kind == "answer" {
			if err := json.Unmarshal(answer, &said.Answer); err != nil {
				return nil, 0, fmt.Errorf("decode the answer of event %d: %w", *said.Event, err)
			}
			said.Current = said.Answer != nil && AnswerStands(ask, said.Answer.At)
			var id string
			if said.Token, id, err = answeredThrough(act); err != nil {
				return nil, 0, fmt.Errorf("decode the act of answer event %d: %w", *said.Event, err)
			}
			if said.Token != nil && len(said.Token.Scopes) == 0 {
				said.tokenWithoutScopes = id
			}
		} else {
			reply.ID, reply.Body, reply.Scope = *replyID, *body, model.ScopeNamed(replyScope)
			if reply.DeletedAt, reply.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return nil, 0, err
			}
			said.Reply = &reply
		}
		listed = append(listed, said)
	}
	if err := found.Err(); err != nil {
		return nil, 0, fmt.Errorf("list what a person answered: %w", err)
	}
	return listed, total, nil
}

// LeaveOutSaidAtCut marks the fields the historical records do not give for a page of own answers.
func (r *Reads) LeaveOutSaidAtCut(ctx context.Context, listed []Said, trees bool, cut asof.Cut) error {
	if len(listed) == 0 {
		return nil
	}
	at := asof.ElementsOf("/rows")
	askIDs := make([]string, len(listed))
	var emptyReplies []string
	for index, said := range listed {
		askIDs[index] = said.AskID
		place := at(index)
		if said.Person == "" {
			asof.LeaveOut(ctx, place+"/waiting_on_person")
		}
		if said.tokenWithoutScopes != "" {
			asof.LeaveOut(ctx, place+"/through_token/scopes")
		}
		if reply := said.Reply; reply != nil {
			if reply.DeletedAt != nil && reply.DeletedAt.After(cut.Time()) {
				asof.LeaveOut(ctx, place+"/reply/deleted_at", place+"/reply/deleted_by", place+"/reply/body")
				if trees {
					asof.LeaveOut(ctx, place+"/reply/body_tree")
				}
			} else if reply.DeletedAt == nil && reply.Body == "" {
				emptyReplies = append(emptyReplies, reply.ID)
			}
		}
	}
	var wording, bodies map[string]bool
	batch := &pgx.Batch{}
	asof.QueueIDsAt(batch, asof.AsksWordingUnknownStatement, askIDs, cut, &wording)
	if len(emptyReplies) > 0 {
		asof.QueueIDsAt(batch, asof.CommentBodiesNotGivenStatement, emptyReplies, cut, &bodies)
	}
	if err := r.Send(ctx, batch); err != nil {
		return fmt.Errorf("read what no record gives of the answers at the cut: %w", err)
	}
	for index, said := range listed {
		place := at(index)
		if wording[said.AskID] {
			asof.LeaveOut(ctx, place+"/question")
			if trees {
				asof.LeaveOut(ctx, place+"/question_tree")
			}
		}
		if said.Reply != nil && bodies[said.Reply.ID] {
			asof.LeaveOut(ctx, place+"/reply/body")
			if trees {
				asof.LeaveOut(ctx, place+"/reply/body_tree")
			}
		}
	}
	return nil
}

func answeredThrough(act []byte) (*model.MyAnswerToken, string, error) {
	if len(act) == 0 {
		return nil, "", nil
	}
	var recorded model.ActorAct
	if err := json.Unmarshal(act, &recorded); err != nil {
		return nil, "", err
	}
	if recorded.TokenID == "" {
		return nil, "", nil
	}
	return &model.MyAnswerToken{Session: recorded.Session, TokenName: recorded.TokenName, Scopes: recorded.Scopes}, recorded.TokenID, nil
}

func (r *Reads) scopeTokens(ctx context.Context, who model.Actor, listed []Said) error {
	var ids []string
	for index := range listed {
		said := &listed[index]
		if said.tokenWithoutScopes == "" {
			continue
		}
		said.Token.Scopes = []string{}
		if parsed, err := uuid.Parse(said.tokenWithoutScopes); err == nil {
			said.tokenWithoutScopes = parsed.String()
			ids = append(ids, parsed.String())
		}
	}
	if len(ids) == 0 {
		return nil
	}
	held, err := access.TokenScopes(ctx, r.db, model.CanonicalLogin(who.ID), ids)
	if err != nil {
		return err
	}
	for index := range listed {
		if scopes := held[listed[index].tokenWithoutScopes]; scopes != nil {
			listed[index].Token.Scopes = scopes
		}
	}
	return nil
}
