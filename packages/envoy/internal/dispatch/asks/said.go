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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	Person   string
	Scope    model.TextScope
	Issue    *SaidIssue
	Document *model.OpenAskDocument
	// Root is the topmost issue over the ask's that the viewer reaches through issues that they read,
	// which is the ask's own where they reach none. It is "" for an ask of no issue.
	Root string
	// Labels is what the issue of the ask, or of the ask's document, carries now; nil where it has none.
	Labels []string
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

func saidItem(root string) string {
	return rows.OwnRoute + ` as ref,
			       a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at,
			       a.issue_key, a.issue_title, a.document_project, a.document_slug, a.document_name, a.person as waiting_on_person,
			       a.project_key, ` + root + `,
			       ` + readerScope(`$4`) + `,
			       case when m.reply_id is not null then ` + refs.ScopeColumn("comment", "m.reply_id", "$4") + ` end,
			       labeled.labels`
}

// answerViewer is the visibility argument of a read for a viewer, which its ask_visibility holds.
const answerViewer = `(select arg from ask_visibility)`

// saidAsk is the ask of a row of person_answers mine, reached through the event or the reply that
// the row keeps. person_answers_page holds event_id and reply_id and not ask_id, so the count and the
// page still read that index alone. It is mine.ask_id for every row: the row is written from that
// event's or that reply's ask, and the triggers of 20261229063001 and 20261229063002 take the row
// away and write it again when the event or the reply changes or goes.
const saidAsk = `case when mine.event_id is null
			then (select said_reply.ask_id from comments said_reply where said_reply.id = mine.reply_id)
			else (select (said_event.payload->>'id')::uuid from events said_event where said_event.id = mine.event_id) end`

// SaidBy reads a page of what who said to asks that viewer reads, newest first, and how many there
// are, also where the page is past the last. A token has the scopes that its act recorded, else those
// that it holds now. One that is gone, or that is another person's, then has none.
func (r *Reads) SaidBy(ctx context.Context, who model.Actor, viewer model.Viewer, filters ownhistory.Filters, page Page) ([]Said, int, error) {
	if access.SeesEveryRow(viewer) {
		return r.saidBy(ctx, who, filters, page, "", nil)
	}
	return r.saidBy(ctx, who, filters, page, "$5::jsonb", access.VisibilityArgument(viewer))
}

// SaidAndMarked reads a page of what who said to asks that their credential reads, its total and
// their marks on its answers in one snapshot. The credential (access.CredentialArgument) is resolved
// to what it reads in that snapshot too.
func (r *Reads) SaidAndMarked(ctx context.Context, who model.Actor, credential []byte, filters ownhistory.Filters, page Page) (said []Said, marks map[int64]model.MyAgreementRow, total int, err error) {
	err = r.Snapshot(ctx, func(tx store.Tx) error {
		reads := r.InRead(tx)
		said, total, err = reads.saidBy(ctx, who, filters, page, access.ResolveArgumentSQL("$5"), credential)
		if err != nil {
			return err
		}
		var events []int64
		for _, one := range said {
			if one.Event != nil {
				events = append(events, *one.Event)
			}
		}
		marks, err = reads.agreementsOn(ctx, model.CanonicalLogin(who.ID), events, credential)
		return err
	})
	return said, marks, total, err
}

// saidBy reads the page for the viewer that viewerSQL makes of the argument viewerArgument, bound as
// $5, or for every row where viewerArgument is nil. Such a viewer reads an item only while it passes
// both rules: the project of the item's row (access.ProjectClause) and the ask's owner
// (access.ItemClause). The walks to an item's root and under root= stop at an issue that it does not read.
func (r *Reads) saidBy(ctx context.Context, who model.Actor, filters ownhistory.Filters, page Page, viewerSQL string, viewerArgument []byte) ([]Said, int, error) {
	args := []any{model.CanonicalLogin(who.ID), page.Limit, page.Offset, refs.VisibilityArg(who)}
	visibility, seen, topIssue, under := "", "", refs.TopIssueOf, refs.IssuesUnder
	if viewerArgument != nil {
		args = append(args, viewerArgument)
		visibility = `ask_visibility as materialized (select ` + viewerSQL + ` as arg),`
		// A viewer that sees every row (access.SeesEveryRow) passes the row's project rule also for an
		// item of no project. The ask's rule reads the ask of each row that is counted.
		seen = " and (" + access.ViewerFlag(answerViewer, "open") + " and not " + access.ViewerFlag(answerViewer, "private") +
			" or " + access.ProjectClause("mine.project_key", answerViewer) + ")" +
			` and exists (select from asks owner_ask where owner_ask.id = ` + saidAsk + `
			and ` + access.ItemClause("owner_ask", answerViewer) + `)`
		// The statement binds the viewer, so it need not see every row (model.Viewer{} does not): the
		// walks stop at an issue that answerViewer does not read.
		topIssue, under = refs.IssueWalks(model.Viewer{}, answerViewer)
	}
	mine := `
			from person_answers mine
			where mine.login = $1` + seen + filters.Where(&args, ownhistory.Columns{
		Project: "mine.project_key", Issue: "coalesce(mine.issue_key, mine.document_issue_key)",
		ActRecorded: "mine.act_recorded", TokenName: "mine.token_name", At: "mine.at",
	}, under)
	matched := ""
	if filters.ByIssue() {
		matched = `matched as materialized (
			select mine.at, mine.event_id, mine.reply_id` + mine + `
		), `
		mine = `
			from matched mine`
	}
	found, err := r.db.Query(ctx, `
		with `+visibility+matched+` counted as (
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
			       `+saidItem(topIssue("coalesce(a.issue_key, a.document_issue)"))+`
			from page m
			left join events e on e.id = m.event_id
			left join comments c on c.id = m.reply_id
			join `+rows.Unchecked(rows.ID, rows.IssueKey, rows.Question, rows.Kind, rows.EditedAt,
		rows.RowState, rows.RowAnswer, rows.NodeAnswer, rows.Person, rows.ProjectKey, rows.IssueTitle,
		rows.DocumentProject, rows.DocumentSlug, rows.DocumentName, rows.DocumentIssue)+` a on a.id = coalesce(c.ask_id, (e.payload->>'id')::uuid)
			left join issues labeled on labeled.key = coalesce(a.issue_key, a.document_issue)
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
		var answer, act, deletedBy, askAnswer, nodeAnswer []byte
		var askState string
		var replyID, body, issueKey, issueTitle, issueProject, project, slug, name, person, root, scope, replyScope *string
		var deletedAt *time.Time
		if err := found.Scan(
			&total, &said.At, &said.Kind, &said.AskID, &answer, &replyID, &body, &said.Event, &reply.EditedAt, &deletedAt, &deletedBy, &act,
			&said.Ref, &said.Question, &said.AskKind, &askState, &askAnswer, &nodeAnswer, &said.EditedAt,
			&issueKey, &issueTitle, &project, &slug, &name, &person, &issueProject, &root, &scope, &replyScope, &said.Labels,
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
	if err := r.scopeTokens(ctx, who, listed); err != nil {
		return nil, 0, err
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
