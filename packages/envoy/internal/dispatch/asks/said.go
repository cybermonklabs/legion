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

	tokenWithoutScopes string

	AskID, Ref, Question, AskKind, State string
	EditedAt                             *time.Time
	// Person is whom the ask waits on, or "".
	Person            string
	Scope             model.TextScope
	ApprovalDocuments []model.AskApprovalDocument
	Issue             *SaidIssue
	Document          *model.OpenAskDocument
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

var saidItem = rows.OwnRoute + ` as ref,
			       a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at,
			       a.issue_key, a.issue_title, a.document_project, a.document_slug, a.document_name, a.person as waiting_on_person,
			       a.project_key, ` + refs.TopIssueOf("coalesce(a.issue_key, a.document_issue)") + `,
			       ` + readerScope(`$4`) + `,
			       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end`

// SaidByUnchecked reads a page of what who said to asks, newest first, and how many there are, also
// where the page is past the last. It checks nobody against the asks: a person reads their own words.
// A token has the scopes that its act recorded, and ScopeTokens reads the others.
func (r *Reads) SaidByUnchecked(ctx context.Context, who model.Actor, filters ownhistory.Filters, page Page) ([]Said, int, error) {
	return r.saidByUnchecked(ctx, who, filters, page, false)
}

// SaidWithApprovalDocuments adds the identities of the documents an ask's saved approval names.
func (r *Reads) SaidWithApprovalDocuments(ctx context.Context, who model.Actor, filters ownhistory.Filters, page Page) ([]Said, int, error) {
	return r.saidByUnchecked(ctx, who, filters, page, true)
}

func (r *Reads) saidByUnchecked(ctx context.Context, who model.Actor, filters ownhistory.Filters, page Page, withApproval bool) ([]Said, int, error) {
	args := []any{model.CanonicalLogin(who.ID), page.Limit, page.Offset, refs.VisibilityArg(who)}
	fields := []rows.Column{
		rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt, rows.RowState, rows.RowAnswer,
		rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle, rows.DocumentProject,
		rows.DocumentSlug, rows.DocumentName, rows.DocumentIssue,
	}
	visibility := ""
	approvalDocuments := `null::jsonb`
	if withApproval {
		fields = append(fields, rows.Approval)
		viewer := `$5::jsonb`
		if who.Credential != nil {
			credential, err := access.CredentialArgument(who)
			if err != nil {
				return nil, 0, err
			}
			args = append(args, string(credential))
			viewer = access.ResolveArgumentSQL(viewer)
		} else {
			var resolved model.Viewer
			if who.Viewer != nil {
				resolved = *who.Viewer
			}
			args = append(args, string(access.VisibilityArgument(resolved)))
		}
		visibility = `approval_visibility as materialized (select ` + viewer + ` as arg), `
		approvalDocuments = rows.ApprovalDocumentsFor("a", `(select arg from approval_visibility)`)
	}
	mine := `
			from person_answers mine
			where mine.login = $1` + filters.Where(&args, ownhistory.Columns{
		Project: "mine.project_key", Issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		ActRecorded: "mine.act_recorded", TokenName: "mine.token_name", At: "mine.at",
	}, refs.IssuesUnder)
	matched := ""
	if filters.NamesRoot() {
		matched = `matched as materialized (
			select mine.at, mine.event_id, mine.reply_id` + mine + `
		), `
		mine = `
			from matched mine`
	}
	found, err := r.db.Query(ctx, `
		with `+visibility+matched+`counted as (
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
			       `+saidItem+`, `+approvalDocuments+`
			from page m
			left join events e on e.id = m.event_id
			left join comments c on c.id = m.reply_id
			join `+rows.Unchecked(fields...)+` a on a.id = coalesce(c.ask_id, (e.payload->>'id')::uuid)
			limit $2
		) item on true
		order by item.at desc, item.event_id desc nulls last, item.reply_id desc nulls last
	`, args...)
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
		var answer, act, deletedBy, askAnswer, nodeAnswer, approval []byte
		var askState string
		var replyID, body, issueKey, issueTitle, issueProject, project, slug, name, person, root, scope, replyScope *string
		var deletedAt *time.Time
		if err := found.Scan(
			&total, &said.At, &said.Kind, &said.AskID, &answer, &replyID, &body, &said.Event, &reply.EditedAt, &deletedAt, &deletedBy, &act,
			&said.Ref, &said.Question, &said.AskKind, &askState, &askAnswer, &nodeAnswer, &said.EditedAt,
			&issueKey, &issueTitle, &project, &slug, &name, &person, &issueProject, &root, &scope, &replyScope, &approval,
		); err != nil {
			return nil, 0, fmt.Errorf("scan what a person answered: %w", err)
		}
		if approval != nil {
			if err := json.Unmarshal(approval, &said.ApprovalDocuments); err != nil {
				return nil, 0, fmt.Errorf("decode approval documents of %s: %w", said.AskID, err)
			}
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

// ScopeTokens gives each token whose act recorded no scopes the scopes that it holds now. A token of who
// that is gone, or one of another person, gets none.
func (r *Reads) ScopeTokens(ctx context.Context, who model.Actor, listed []Said) error {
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
