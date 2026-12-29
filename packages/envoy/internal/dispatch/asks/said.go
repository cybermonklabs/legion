package asks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Said is an answer that a person gave to an ask, or a reply that they wrote in its thread, with
// the ask as it is now.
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

	AskID, Ref, Question, AskKind, State string
	EditedAt                             *time.Time
	// Person is whom the ask waits on, or "".
	Person   string
	Scope    model.TextScope
	Issue    *SaidIssue
	Document *model.OpenAskDocument
	// Root is the topmost issue above the ask's, or "".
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

var saidScopes = readerScope(`$4`) + `,
		       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`

// SaidByUnchecked reads a page of what who said to asks, newest first, and how many there are. It
// checks nobody against the asks: a person reads their own words.
func (r *Reads) SaidByUnchecked(ctx context.Context, who model.Actor, filters ownhistory.Filters, page Page) ([]Said, int, error) {
	args := []any{model.CanonicalLogin(who.ID), page.Limit, page.Offset, refs.VisibilityArg(who)}
	where := filters.Where(&args, "coalesce(i.project_key, ar.project_key)", "coalesce(a.issue_key, ar.issue_key)", "m.act", "m.at", refs.IssuesUnder)
	found, err := r.db.Query(ctx, `
		with answered as (
		`+rows.AnswerEvents(`e.created_at as at, 'answer' as kind, e.payload->>'id' as ask_id,
		       e.payload->'answer' as answer, null::uuid as reply_id, null::text as body, e.id as event_id,
		       null::timestamptz as reply_edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
		       coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') as act`, `events e`,
		`user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select * from answered
			union all
			select c.created_at, 'reply', c.ask_id::text, null, c.id, c.body, null, c.edited_at, c.deleted_at, c.deleted_by, c.author->'act'
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user' and user_threads_login(c.author->>'id') = $1
		)
		select m.at, m.kind, m.ask_id, m.answer, m.reply_id, m.body, m.event_id, m.reply_edited_at, m.deleted_at, m.deleted_by, m.act,
		       `+rows.ItemRoute+` as ref,
		       a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, a.person as waiting_on_person,
		       count(*) over () as total, i.project_key, `+refs.TopIssueOf("coalesce(a.issue_key, ar.issue_key)")+`,
		       `+saidScopes+`
		from mine m
		join `+rows.Unchecked(rows.ID, rows.IssueKey, rows.ArtifactID, rows.Question, rows.Kind, rows.EditedAt,
		rows.RowState, rows.RowAnswer, rows.NodeAnswer, rows.Person)+` a on a.id = m.ask_id::uuid
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where true `+where+`
		order by m.at desc, m.event_id desc nulls last, m.reply_id desc nulls last
		limit $2 offset $3
	`, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list what a person answered: %w", err)
	}
	defer found.Close()
	var listed []Said
	var total int
	unscoped := map[int]string{}
	for found.Next() {
		var said Said
		var reply SaidReply
		var answer, act, deletedBy, askAnswer, nodeAnswer []byte
		var askState string
		var replyID, body, issueKey, issueTitle, issueProject, project, slug, name, person, root, scope, replyScope *string
		var deletedAt *time.Time
		if err := found.Scan(
			&said.At, &said.Kind, &said.AskID, &answer, &replyID, &body, &said.Event, &reply.EditedAt, &deletedAt, &deletedBy, &act,
			&said.Ref, &said.Question, &said.AskKind, &askState, &askAnswer, &nodeAnswer, &said.EditedAt,
			&issueKey, &issueTitle, &project, &slug, &name, &person, &total, &issueProject, &root, &scope, &replyScope,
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
				unscoped[len(listed)] = id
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
	return listed, total, r.scopeTokens(ctx, listed, unscoped)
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

func (r *Reads) scopeTokens(ctx context.Context, listed []Said, unscoped map[int]string) error {
	var ids []string
	for index, id := range unscoped {
		listed[index].Token.Scopes = []string{}
		if parsed, err := uuid.Parse(id); err == nil {
			unscoped[index] = parsed.String()
			ids = append(ids, parsed.String())
		}
	}
	if len(ids) == 0 {
		return nil
	}
	held, err := access.TokenScopes(ctx, r.db, ids)
	if err != nil {
		return err
	}
	for index, id := range unscoped {
		if scopes := held[id]; scopes != nil {
			listed[index].Token.Scopes = scopes
		}
	}
	return nil
}
