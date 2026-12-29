package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type threadRecipient struct {
	sessionID  string
	fromThread bool
}

type architectRoute struct {
	session           string
	managed           bool
	primary           bool
	scopePending      bool
	routeOutsideScope bool
}

type architectWait uint8

const (
	architectAvailable architectWait = iota
	architectVacant
	architectScopePending
	architectControllerPending
)

type childArchitectScope struct {
	issue, childProject string
}

type childFactReaders struct {
	architectOutsideScope bool
	routeOutsideScope     bool
}

type architectSessionScope struct {
	projects          []string
	registeredService bool
}

const selectIssueArchitect = `
	select h.session
	from issue_role_session_holders h
	join issues owned on owned.key = h.issue_key
	join projects p on p.key = owned.project_key
	where h.issue_key = `

const eligibleIssueArchitect = `
	  and h.role = 'architect' and ` + model.IssueRoleHolderEligibleSQL

var issueArchitectRoutesSQL = `
		select i.key, coalesce(holder.session, ''),
		       case when holder.session is null then (` + refs.LegionManagedIssueSQL(`
		         select i.key, i.parent_key, i.labels, i.project_key, 0 as depth
		       `) + `) else false end,
		       exists (select 1 from artifacts a where a.issue_key = i.key and a.is_primary)
		from issues i
		left join lateral (` + selectIssueArchitect + `i.key` + eligibleIssueArchitect + `
			order by h.works_step desc, h.recorded_at desc, h.session collate "C" desc
			limit 1
		) holder on true
		where i.key = any($1::text[])
	`

func loadIssueArchitects(ctx context.Context, db store.Queryer, issueKeys []string) (map[string]architectRoute, error) {
	if len(issueKeys) == 0 {
		return nil, nil
	}
	rows, err := db.Query(ctx, issueArchitectRoutesSQL, issueKeys)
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

const privateArchitectProjectsQuery = `select key from projects where key = any($1::text[]) and visibility = 'private'`

func loadPrivateArchitectProjects(ctx context.Context, db store.Queryer, scopes map[childArchitectScope]string) (map[string]bool, error) {
	keys := make(map[string]struct{}, len(scopes))
	for scope := range scopes {
		parent, _ := contracts.IssueProject(scope.issue)
		keys[parent], keys[scope.childProject] = struct{}{}, struct{}{}
	}
	rows, err := db.Query(ctx, privateArchitectProjectsQuery, slices.Collect(maps.Keys(keys)))
	if err != nil {
		return nil, fmt.Errorf("read private projects for architect notices: %w", err)
	}
	private := make(map[string]bool)
	var key string
	if _, err := pgx.ForEachRow(rows, []any{&key}, func() error {
		private[key] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read private projects for architect notices: %w", err)
	}
	return private, nil
}

func (l *lookups) checkChildArchitectScopes(ctx context.Context, readScope func(context.Context, string) architectSessionScope, scopes map[childArchitectScope]string) {
	if len(l.privateArchitectProjects) == 0 {
		return
	}
	registered := make(map[string]architectSessionScope)
	l.childFactReaders = make(map[childArchitectScope]childFactReaders)
	for scope, routeSession := range scopes {
		parent, _ := contracts.IssueProject(scope.issue)
		privateParent, privateChild := l.privateArchitectProjects[parent], l.privateArchitectProjects[scope.childProject]
		if !privateParent && !privateChild {
			continue
		}
		outsideScope := func(holder string) bool {
			if holder == "" {
				return false
			}
			entry, read := registered[holder]
			if !read {
				entry = readScope(ctx, holder)
				registered[holder] = entry
			}
			return !entry.registeredService && ((privateParent && !slices.Contains(entry.projects, parent)) ||
				(privateChild && !slices.Contains(entry.projects, scope.childProject)))
		}
		l.childFactReaders[scope] = childFactReaders{
			architectOutsideScope: outsideScope(l.architects[scope.issue].session),
			routeOutsideScope:     outsideScope(routeSession),
		}
	}
}

func addIssueArchitect(item *batchEvent, look lookup, d *destinations) error {
	event := item.event
	if event.IssueKey == nil || !event.Notify {
		return nil
	}
	comment := false
	var childProject string
	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		if payloadString(event.Payload, "ask_id") != "" {
			return nil
		}
		comment = true
	case "artifact.human_edited":
	case contracts.DispatchChildStatus, contracts.DispatchChildAdded, contracts.DispatchChildRemoved:
		childProject, _ = contracts.IssueProject(payloadString(event.Payload, contracts.DispatchChildKeyField))
	default:
		return nil
	}
	replyTo := payloadString(event.Payload, "reply_to")
	topLevelComment := comment && replyTo == ""
	if topLevelComment && d.want != nil {
		d.want.copyPolicy = true
	}
	var routeSession string
	if childProject != "" && !item.architectOnly && item.routing.route != nil {
		if session, named := strings.CutPrefix(*item.routing.route, "session:"); named {
			routeSession = session
		}
	}
	route, err := look.issueArchitect(*event.IssueKey, childProject, routeSession)
	if item.routing.route != nil && ((childProject != "" && err != nil) || route.routeOutsideScope) {
		address := *item.routing.route
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.id == address })
	}
	if err != nil {
		return err
	}
	if replyTo != "" && !item.architectOnly && comment && !route.primary && commentedDocument(event) == "" {
		if _, err := uuid.Parse(replyTo); err != nil {
			return nil
		}
		root, err := look.rootComment(replyTo)
		if err != nil {
			return err
		}
		if !root.document {
			return nil
		}
	}
	switch {
	case route.session == "":
		if route.managed || item.architectOnly {
			d.awaitingArchitect = architectVacant
		}
	case event.Actor.SameAs(model.Actor{Kind: "session", ID: route.session}):
		return nil
	case route.scopePending:
		d.awaitingArchitect = architectScopePending
		subject := contracts.LegacyAgentSubject(route.session)
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.subject == subject })
	case topLevelComment && !d.allowsRoutineSession(route.session):
		if d.copyErr == nil {
			d.awaitingArchitect = architectControllerPending
		}
	default:
		d.addDirectSession(route.session, "publish issue architect notice to", route.session)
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
