package outbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type threadRecipient struct {
	sessionID  string
	fromThread bool
}

type architectRoute struct {
	session string
	managed bool
	primary bool
}

const selectIssueArchitect = `
	select h.session
	from issue_role_session_holders h
	join issues owned on owned.key = h.issue_key
	join projects p on p.key = owned.project_key
	where h.issue_key = `

const eligibleIssueArchitect = `
	  and h.role = 'architect' and ` + model.IssueRoleHolderEligibleSQL

func loadIssueArchitects(ctx context.Context, db store.Queryer, issueKeys []string) (map[string]architectRoute, error) {
	if len(issueKeys) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, `
		select i.key, coalesce(holder.session, ''),
		       case when holder.session is not null then true else exists (
		         with recursive chain as (
		           select i.key, i.parent_key, i.labels
		           union
		           select parent.key, parent.parent_key, parent.labels
		           from issues parent join chain on parent.key = chain.parent_key
		           where parent.project_key = i.project_key
		         )
		         select 1 from chain, unnest(chain.labels) as label
		         where `+legion.LabelSQL+`
		       ) end,
		       exists (select 1 from artifacts a where a.issue_key = i.key and a.is_primary)
		from issues i
		left join lateral (`+selectIssueArchitect+`i.key`+eligibleIssueArchitect+`
			order by h.works_step desc, h.recorded_at desc, h.session collate "C" desc
			limit 1
		) holder on true
		where i.key = any($1::text[])
	`, issueKeys)
	if err != nil {
		return nil, fmt.Errorf("read the issues' architects: %w", err)
	}
	byIssue := make(map[string]architectRoute, len(issueKeys))
	var issue string
	var route architectRoute
	if _, err := pgx.ForEachRow(rows, []any{&issue, &route.session, &route.managed, &route.primary}, func() error {
		byIssue[issue] = route
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the issues' architects: %w", err)
	}
	return byIssue, nil
}

func addIssueArchitect(item *batchEvent, look lookup, d *destinations) error {
	event := item.event
	if event.IssueKey == nil || !event.Notify {
		return nil
	}
	comment := false
	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		if payloadString(event.Payload, "ask_id") != "" {
			return nil
		}
		comment = true
	case "artifact.human_edited", contracts.DispatchChildStatus, contracts.DispatchChildAdded, contracts.DispatchChildRemoved:
	default:
		return nil
	}
	route, err := look.issueArchitect(*event.IssueKey)
	if err != nil {
		return err
	}
	if !item.architectOnly && comment && !route.primary && commentedDocument(event) == "" {
		replyTo := payloadString(event.Payload, "reply_to")
		if replyTo == "" {
			return nil
		}
		recipients, err := look.commentRecipients(replyTo)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(recipients, func(recipient threadRecipient) bool { return !recipient.fromThread }) {
			return nil
		}
	}
	if route.session == "" {
		d.awaitingArchitect = route.managed || item.architectOnly
	} else if !event.Actor.SameAs(model.Actor{Kind: "session", ID: route.session}) {
		d.addWorkingSession(route.session, "publish issue architect notice to", route.session)
	}
	return nil
}

func loadCommentRecipients(ctx context.Context, db store.Queryer, commentIDs []string) (map[string][]threadRecipient, error) {
	if len(commentIDs) == 0 {
		return map[string][]threadRecipient{}, nil
	}
	return loadThreadRecipients(ctx, db, "load comment recipients", threadreach.RecipientsQuery, commentIDs, threadreach.MaxDepth)
}

func loadPrimaryDocumentAuthors(ctx context.Context, db store.Queryer, issueKeys []string) (map[string][]string, error) {
	if len(issueKeys) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load primary document authors", threadreach.PrimaryDocumentAuthorsQuery, issueKeys)
}

func loadKeyedSessions(ctx context.Context, db store.Queryer, what, query string, args ...any) (map[string][]string, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	sessions := map[string][]string{}
	var key, sessionID string
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID}, func() error {
		sessions[key] = append(sessions[key], sessionID)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return sessions, nil
}

func loadThreadRecipients(ctx context.Context, db store.Queryer, what, query string, args ...any) (map[string][]threadRecipient, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	recipients := map[string][]threadRecipient{}
	var key, sessionID string
	var how pgtype.DriverBytes
	if _, err := pgx.ForEachRow(rows, []any{&key, &sessionID, &how}, func() error {
		recipients[key] = append(recipients[key], threadRecipient{sessionID: sessionID, fromThread: string(how) != threadreach.HowDocument})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return recipients, nil
}

func takesPrimaryAuthors(event model.Event, routing routing) bool {
	kind := event.Type
	if !event.Notify || (kind != "comment.created" && kind != "comment.edited" && kind != "comment.deleted") {
		return false
	}
	return event.IssueKey != nil && threadreach.ReachesSpecCredits(routing.route, routing.claimant)
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	if event.IssueKey == nil || event.Actor.Kind != "user" || claimant == "" {
		return false
	}
	switch event.Type {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted":
		return true
	}
	return false
}

type recipientFilter struct {
	actor model.Actor
	seen  map[string]bool
}

func newRecipientFilter(event model.Event) *recipientFilter {
	return &recipientFilter{actor: event.Actor, seen: map[string]bool{}}
}

func (f *recipientFilter) keep(sessionID string) bool {
	if f.seen[sessionID] || f.actor.SameAs(model.Actor{Kind: "session", ID: sessionID}) {
		return false
	}
	f.seen[sessionID] = true
	return true
}
