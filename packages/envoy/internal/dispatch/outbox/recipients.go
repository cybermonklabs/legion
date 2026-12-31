package outbox

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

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
	alternates        []string
	managed           bool
	scopePending      bool
	routeOutsideScope bool
}

type architectWait uint8

const (
	architectAvailable architectWait = iota
	architectVacant
	architectScopePending
	architectControllerPending
	architectCustodyPending
)

type childArchitectScope struct {
	issue, childProject string
}

type childFactReaders struct {
	outsideScope      map[string]bool
	reofferAllowed    map[string]bool
	routeOutsideScope bool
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
		select i.key, holder.sessions,
		       case when cardinality(holder.sessions) = 0 then (` + refs.LegionManagedIssueSQL(`
		         select i.key, i.parent_key, i.labels, i.project_key, 0 as depth
		       `) + `) else false end
		from issues i
		cross join lateral (select array(` + selectIssueArchitect + `i.key` + eligibleIssueArchitect + `
			order by h.works_step desc, h.recorded_at desc, h.session collate "C" desc
		) as sessions) holder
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
	var sessions []string
	var managed bool
	if _, err := pgx.ForEachRow(rows, []any{&issue, &sessions, &managed}, func() error {
		route := architectRoute{managed: managed}
		if len(sessions) != 0 {
			route.session, route.alternates = sessions[0], slices.Clone(sessions[1:])
		}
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
	if len(l.privateArchitectProjects) == 0 && len(l.reofferScopes) == 0 {
		return
	}
	registered := make(map[string]architectSessionScope)
	l.childFactReaders = make(map[childArchitectScope]childFactReaders)
	for scope, routeSession := range scopes {
		parent, named := contracts.IssueProject(scope.issue)
		privateParent, privateChild := l.privateArchitectProjects[parent], l.privateArchitectProjects[scope.childProject]
		checkReoffer := l.reofferScopes[scope] && named
		if !privateParent && !privateChild && !checkReoffer {
			continue
		}
		reofferAllowed := make(map[string]bool)
		outsideScope := func(holder string) bool {
			if holder == "" {
				return false
			}
			entry, read := registered[holder]
			if !read {
				entry = readScope(ctx, holder)
				registered[holder] = entry
			}
			if checkReoffer {
				reofferAllowed[holder] = entry.registeredService || (slices.Contains(entry.projects, parent) &&
					(scope.childProject == "" || slices.Contains(entry.projects, scope.childProject)))
			}
			return !entry.registeredService && ((privateParent && !slices.Contains(entry.projects, parent)) ||
				(privateChild && !slices.Contains(entry.projects, scope.childProject)))
		}
		route := l.architects[scope.issue]
		outside := make(map[string]bool)
		if outsideScope(route.session) {
			outside[route.session] = true
		}
		for _, candidate := range route.alternates {
			if outsideScope(candidate) {
				outside[candidate] = true
			}
		}
		l.childFactReaders[scope] = childFactReaders{
			outsideScope: outside, reofferAllowed: reofferAllowed, routeOutsideScope: outsideScope(routeSession),
		}
	}
}

func addIssueArchitect(item *batchEvent, look lookup, d *destinations) error {
	event := item.event
	if event.IssueKey == nil || !event.Notify {
		return nil
	}
	var childProject string
	switch event.Type {
	case "comment.created", "comment.edited", "comment.deleted":
		if comment, _ := commentOf(event); textOf(comment.AskID) != "" {
			return nil
		}
	case "artifact.human_edited":
	case contracts.DispatchChildStatus, contracts.DispatchChildAdded, contracts.DispatchChildRemoved:
		childProject, _ = contracts.IssueProject(model.StoredPayloadString(event.Payload, contracts.DispatchChildKeyField))
	default:
		return nil
	}
	if d.want != nil {
		d.want.copyPolicy = true
	}
	var routeSession string
	if childProject != "" && !item.architectOnly && item.routing.route != nil {
		if session, named := strings.CutPrefix(*item.routing.route, "session:"); named {
			routeSession = session
		}
	}
	excluded := item.architectHandoverSubjects
	if len(item.architectReoffers) != 0 {
		excluded = slices.Clone(excluded)
		for _, copy := range item.architectReoffers {
			excluded = append(excluded, copy.Subject)
		}
	}
	route, err := look.issueArchitect(*event.IssueKey, childProject, routeSession, excluded...)
	if item.routing.route != nil && ((childProject != "" && err != nil) || route.routeOutsideScope) {
		address := *item.routing.route
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.id == address })
	}
	if err != nil {
		return err
	}
	var reoffer *architectReoffer
	if len(item.architectReoffers) != 0 && (route.session == "" || route.scopePending || !d.allowsRoutineSession(route.session)) {
		if fallback, eligible := look.reofferArchitect(*event.IssueKey, childProject, item.architectReoffers, item.architectHandoverSubjects); eligible != nil {
			route, reoffer = fallback, eligible
		} else if route.session == "" {
			route.scopePending = true
		}
	}
	switch {
	case route.session == "" && route.scopePending:
		d.awaitingArchitect = architectScopePending
	case route.session == "":
		if route.managed || item.architectOnly || len(item.architectHandoverSubjects) != 0 {
			d.awaitingArchitect = architectVacant
		}
	case event.Actor.SameAs(model.Actor{Kind: "session", ID: route.session}):
		return nil
	case route.scopePending:
		d.awaitingArchitect = architectScopePending
		subject := d.sessionSubject(route.session)
		d.list = slices.DeleteFunc(d.list, func(dest destination) bool { return dest.subject == subject })
	case item.architectCustodyUnavailable:
		d.awaitingArchitect = architectCustodyPending
	case !d.allowsRoutineSession(route.session):
		if d.copyErr == nil {
			d.awaitingArchitect = architectControllerPending
		}
	default:
		if dest := d.addDirectSession(route.session, "publish issue architect notice to", route.session, true); dest != nil {
			dest.architectNotice = true
			dest.architectReoffer = reoffer
		}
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
	if kind == model.NodeChangedEventType {
		return event.Notify && event.IssueKey != nil
	}
	if !event.Notify || (kind != "comment.created" && kind != "comment.edited" && kind != "comment.deleted" && !asksAgents(event)) {
		return false
	}
	return event.IssueKey != nil && threadreach.ReachesSpecCredits(routing.route, routing.claimant)
}

func takesClaimantRoute(event model.Event, claimant string) bool {
	if event.IssueKey == nil || event.Actor.Kind != "user" || claimant == "" {
		return false
	}
	if event.Type == model.NodeChangedEventType {
		return event.Notify
	}
	switch event.Type {
	case "ask.answered", "ask.handed_back", "ask.resolved",
		"comment.created", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened",
		"message.created", "message.answered", "message.edited", "message.deleted":
		return true
	}
	return asksAgents(event)
}

func asksAgents(event model.Event) bool {
	if event.Type != model.AskOpened.Type() || event.Actor.Kind != "user" {
		return false
	}
	opened, err := model.AskOpened.Payload(event)
	return err == nil && opened.Under != "" && textOf(opened.AskedOf) == ""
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
