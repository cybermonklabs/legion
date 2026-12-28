package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type sightClass int

const (
	sightUnset sightClass = iota
	sightPath
	sightFiltered
	sightUntilPrivate
	sightOpenOnly
	sightOwn
	sightDeployment
	sightProjectSettings
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class sightClass) String() string {
	switch class {
	case sightPath:
		return "sightPath"
	case sightFiltered:
		return "sightFiltered"
	case sightUntilPrivate:
		return "sightUntilPrivate"
	case sightOpenOnly:
		return "sightOpenOnly"
	case sightOwn:
		return "sightOwn"
	case sightDeployment:
		return "sightDeployment"
	case sightProjectSettings:
		return "sightProjectSettings"
	}
	return "sightUnset"
}

func viewerFrom(ctx context.Context) (model.Viewer, bool) {
	return cachedViewerFrom(ctx, true)
}

func cachedViewerFrom(ctx context.Context, includeWriteScope bool) (model.Viewer, bool) {
	lazy, carried := requestViewerIn(ctx)
	if !carried || !lazy.read.Load() {
		return model.Viewer{}, false
	}
	if lazy.err != nil {
		return model.Viewer{}, true
	}
	if includeWriteScope {
		if hold := lazy.hold.Load(); hold != nil {
			return *hold, true
		}
	}
	return lazy.viewer, true
}

func holdListedProject(ctx context.Context, viewer model.Viewer, listed string) {
	if lazy, carried := requestViewerIn(ctx); carried {
		holdListed(lazy, viewer, listed)
	}
}

func holdListed(lazy *lazyViewer, viewer model.Viewer, listed string) {
	lazy.listed.Store(&listed)
	if viewerSeesEveryRow(viewer) {
		return
	}
	at, seen := slices.BinarySearch(viewer.Sees, listed)
	if seen {
		return
	}
	viewer.Sees = slices.Insert(slices.Clone(viewer.Sees), at, listed)
	lazy.hold.Store(&viewer)
}

func listedCredential(ctx context.Context, caller string) access.Credential {
	viewer, _ := viewerFrom(ctx)
	return access.Credential{Listed: []string{caller}, Restricted: viewer.Restricted}
}

// seesEveryProject reports whether the viewer sees every project that exists. viewerSeesEveryRow answers
// another question: it is false for everybody while any project is private.
func seesEveryProject(ctx context.Context, q store.Queryer, viewer model.Viewer) (bool, error) {
	if viewerSeesEveryRow(viewer) {
		return true, nil
	}
	var every bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&every)
	}); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return every, nil
}

func viewerHidesRows(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && !viewerSeesEveryRow(viewer)
}

// contextSeesEveryRow is false where ctx names no viewer, as viewerHidesRows is, so a check that it skips still runs there.
func contextSeesEveryRow(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && viewerSeesEveryRow(viewer)
}

// seesEveryProject reports whether the viewer sees every project that exists. viewerSeesEveryRow answers
// another question: it is false for everybody while any project is private.
func seesEveryProject(ctx context.Context, q store.Queryer, viewer model.Viewer) (bool, error) {
	if viewerSeesEveryRow(viewer) {
		return true, nil
	}
	var every bool
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
		return q.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&every)
	}); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return every, nil
}

func priorityStatement(ctx context.Context, statement string) string {
	if viewerHidesRows(ctx) {
		return refs.ReadPastHiddenParents(statement)
	}
	return statement
}

func projectSeen(ctx context.Context) func(project string) bool {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project == "" || slices.Contains(viewer.Sees, project) }
}

func nodeSeenBy(ctx context.Context, node model.GraphNode) bool {
	return projectSeen(ctx)(node.Project)
}

func issueKeyHiddenSQL(keyExpr, viewerParam string) string {
	return `(case when exists (select 1 from issues held_issue where held_issue.key = ` + keyExpr + `)
		then not ` + access.IssueProjectClause(keyExpr, viewerParam) + `
		else exists (select 1 from projects named
			where named.key = substring(` + keyExpr + ` from '^(.*)-[^-]*$') and not ` + access.ProjectClause("named.key", viewerParam) + `) end)`
}

func seenIssueKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || len(keys) == 0 {
		return keys, nil
	}
	var seen []string
	err := store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) with ordinality k(key, ordinality)
		where not `+issueKeyHiddenSQL("k.key", "$2")+`
		order by k.ordinality`, keys, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		seen, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	return seen, nil
}

func canonicalIDs(param string) string {
	return `any(array(select ` + store.CanonicalUUID("named.id") + ` from unnest(` + param + `::text[]) named(id)))`
}

func askSeen(ctx context.Context, q store.Queryer, id string) (bool, error) {
	seen, err := asksSeen(ctx, q, []string{id})
	return seen[id], err
}

// asksSeen says of each id whether the caller sees its ask.
func asksSeen(ctx context.Context, q store.Queryer, ids []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	viewer, held := viewerFrom(ctx)
	if !held {
		return nil, errNoRequestViewer
	}
	if viewerSeesEveryRow(viewer) {
		for _, id := range ids {
			seen[id] = true
		}
		return seen, nil
	}
	if len(ids) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx, `select a.id::text from asks a where a.id = `+canonicalIDs("$1")+` and $2::jsonb is not null`,
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which asks the caller sees: %w", err)
	}
	var id string
	if _, err := pgx.ForEachRow(rows, []any{&id}, func() error {
		seen[id] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which asks the caller sees: %w", err)
	}
	return seen, nil
}

func documentSeen(ctx context.Context, q store.Queryer, id string) (bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held {
		return false, errNoRequestViewer
	}
	if viewerSeesEveryRow(viewer) {
		return true, nil
	}
	var sees bool
	err := q.QueryRow(ctx, `select `+access.DocumentClause("a", "$2")+` from artifacts a where a.id::text = $1`,
		id, access.VisibilityArgument(viewer)).Scan(&sees)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the document %s: %w", id, err)
	}
	return sees, nil
}

func specFormAnswerFor(ctx context.Context, q store.Queryer, read string, root *string, findings []specFormFinding, list specFormList) (*string, []specFormFinding, specFormList, error) {
	return specFormHeldFrom(ctx, q, read, root, findings, list, "you")
}

func specFormHeldFrom(ctx context.Context, q store.Queryer, read string, root *string, findings []specFormFinding, list specFormList, reader string) (*string, []specFormFinding, specFormList, error) {
	if !viewerHidesRows(ctx) {
		return root, findings, list, nil
	}
	var named []string
	if root != nil && *root != "" {
		named = append(named, *root)
	}
	for _, term := range list.Terms {
		named = append(named, term.Issue)
	}
	for _, unread := range list.Unread {
		named = append(named, unread.Issue)
	}
	for _, finding := range findings {
		if finding.Issue != "" {
			named = append(named, finding.Issue)
		}
	}
	hidden, err := hiddenIssueKeys(ctx, q, named)
	if err != nil {
		return nil, nil, specFormList{}, err
	}
	if root != nil && hidden[*root] {
		root = nil
	}
	list.Terms = slices.DeleteFunc(slices.Clone(list.Terms), func(term specFormTerm) bool { return hidden[term.Issue] })
	list.Unread = slices.DeleteFunc(slices.Clone(list.Unread), func(unread specFormUnread) bool { return hidden[unread.Issue] })
	findings = slices.Clone(findings)
	for index, finding := range findings {
		if hidden[finding.Issue] {
			findings[index].Finding = finding.WithheldFrom(reader)
		}
	}
	var ids []string
	for _, finding := range findings {
		if finding.ArtifactID != read && !slices.Contains(ids, finding.ArtifactID) {
			ids = append(ids, finding.ArtifactID)
		}
	}
	if len(ids) == 0 {
		return root, findings, list, nil
	}
	viewer, _ := viewerFrom(ctx)
	// The statement names its viewer itself: heldToAskReaders judges for the readers of a question in the transaction of
	// the caller who writes it, whose own view the row policy applies.
	rows, err := q.Query(ctx, `select a.id::text from artifacts a where a.id = `+canonicalIDs("$1")+` and `+access.ProjectClause("a.project_key", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, specFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, specFormList{}, fmt.Errorf("read which documents of the spec form's findings the caller sees: %w", err)
	}
	return root, slices.DeleteFunc(findings, func(finding specFormFinding) bool {
		return finding.ArtifactID != read && !slices.Contains(visible, finding.ArtifactID)
	}), list, nil
}

func hiddenIssueKeys(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	slices.Sort(keys)
	keys = slices.Compact(keys)
	seen, err := seenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	hidden := make(map[string]bool, len(keys)-len(seen))
	for _, key := range keys {
		if !slices.Contains(seen, key) {
			hidden[key] = true
		}
	}
	return hidden, nil
}

func withheldIssueKeys(ctx context.Context, q store.Queryer, keys []string) func(string) bool {
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue keys from an answer", "route", routeName(ctx), "error", err)
	}
	return func(key string) bool { return err != nil || hidden[key] }
}

func seenDescendants(ctx context.Context, q store.Queryer, root string, descendants []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || len(descendants) == 0 {
		return descendants, nil
	}
	rows, err := q.Query(ctx, `
		with recursive seen as (
			select c.key, 1 as depth from issues c where c.parent_key = $1 and `+access.IssueProjectClause("c.key", "$3")+`
			union
			select c.key, s.depth + 1 from issues c join seen s on c.parent_key = s.key
			where s.depth < $4 and `+access.IssueProjectClause("c.key", "$3")+`
		)
		select key from seen where key = any($2)`, root, descendants, access.VisibilityArgument(viewer), refs.IssueDepthCap)
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues below %s the caller sees: %w", root, err)
	}
	seen := make(map[string]bool, len(reached))
	for _, key := range reached {
		seen[key] = true
	}
	return slices.DeleteFunc(slices.Clone(descendants), func(key string) bool { return !seen[key] }), nil
}

func farEndUnseen(ctx context.Context, q store.Queryer, kind, address string) (bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) || kind != refs.BlockNodeKind {
		return false, nil
	}
	refKey, _, _ := strings.Cut(address, "#")
	var sees bool
	err := q.QueryRow(ctx, `select true from artifacts a where a.ref_key = $1 and $2::jsonb is not null`,
		refKey, access.VisibilityArgument(viewer)).Scan(&sees)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the document of %s: %w", address, err)
	}
	return !sees, nil
}

func seenReferences(ctx context.Context, q store.Queryer, read refs.References) (refs.References, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return read, nil
	}
	seen := referenceSeen(ctx)
	link := func(link model.ReferenceLink) bool { return !seen(link.Node.Project) }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), link)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), link)
	if len(read.Members) == 0 {
		return read, nil
	}
	refKeys := make([]string, len(read.Members))
	for index, member := range read.Members {
		refKeys[index] = member.RefKey
	}
	rows, err := q.Query(ctx, `select a.ref_key from artifacts a where a.ref_key = any($1) and $2::jsonb is not null`,
		refKeys, access.VisibilityArgument(viewer))
	if err != nil {
		return refs.References{}, fmt.Errorf("read which documents of the references the caller sees: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return refs.References{}, fmt.Errorf("read which documents of the references the caller sees: %w", err)
	}
	read.Members = slices.DeleteFunc(slices.Clone(read.Members), func(member refs.Member) bool {
		return !slices.Contains(visible, member.RefKey)
	})
	return read, nil
}

func referenceSeen(ctx context.Context) func(project string) bool {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project != "" && slices.Contains(viewer.Sees, project) }
}

func seenOutgoing(ctx context.Context, outgoing []model.OutgoingReference) []model.OutgoingReference {
	seen := referenceSeen(ctx)
	return slices.DeleteFunc(outgoing, func(edge model.OutgoingReference) bool {
		return edge.Artifact != nil && !seen(edge.Artifact.Project)
	})
}

func seenReferencedBy(ctx context.Context, referencedBy []model.ReferencedBy) []model.ReferencedBy {
	seen := referenceSeen(ctx)
	return slices.DeleteFunc(referencedBy, func(edge model.ReferencedBy) bool { return !seen(edge.Project) })
}

// RestrictedMember reports whether login is a restricted member, for the router's routes beside
// the table, which resolve no viewer of the table's: the GitHub proxy refuses such a member.
func RestrictedMember(ctx context.Context, database *store.Store, login string) (bool, error) {
	kind, err := access.MemberKind(ctx, database.Pool, login)
	return kind == model.MemberRestricted, err
}

func (s *server) requestViewerOf(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if lazy, carried := requestViewerIn(r.Context()); carried && lazy.read.Load() {
		if lazy.err != nil {
			return r, model.Viewer{}, false, viewerReadRefusal(lazy.err)
		}
		return r, lazy.viewer, true, nil
	}
	if s.deps.System == nil || s.deps.System.Pool == nil {
		return r, model.Viewer{}, false, nil
	}
	actor, _, ok := admittedCallerOf(r)
	if !ok {
		return r, model.Viewer{}, false, errNoAdmittedCaller
	}
	r = requestWithViewer(r, actor)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		return r, model.Viewer{}, false, viewerReadRefusal(err)
	}
	return r, viewer, true, nil
}

func viewerReadRefusal(err error) error {
	if errors.Is(err, access.ErrUnresolvedActor) {
		return fmt.Errorf("%w: %w", identity.ErrNoIdentity, err)
	}
	return err
}

func (s *server) holdToSight(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	held := s.holdToSightClass(route, next)
	if holdsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, scoped, err := s.callerProject(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if scoped {
			r, viewer, resolved, err := s.requestViewerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if resolved {
				holdListedProject(r.Context(), viewer, listed)
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}

func holdsEveryCaller(route apiRoute) bool {
	return route.Method == http.MethodGet || route.Scope != scopeProject || route.Sight == sightOwn || route.Sight == sightDeployment
}

func (s *server) holdToSightClass(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case sightOwn, sightDeployment:
		return next
	case sightFiltered:
		return s.carryViewer(next)
	case sightUntilPrivate:
		return s.holdUntilPrivate(name, s.requestViewerOf, s.writeAuthenticationError, next)
	case sightOpenOnly:
		return s.holdOpenViewer(name+" is served to no restricted member", next)
	case sightPath, sightProjectSettings:
		if s.heldByTheHiddenTargetCheck(route) {
			// The hidden-target check outside (withinSeenTarget) holds the row this path names to
			return s.carryViewer(next)
		}
		read, addressed := s.sightOf(route.ProjectOf)
		if !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				s.writeHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, sightPath))
			}
		}
		notFound, noun := sightNotFound(route)
		browserLate := route.Caller.Kind.facts().browserLate
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, _ := admittedCallerOf(r)
			if browserLate && human {
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.requestViewerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if route.PrivacyStoresReach && s.privacyStoreOf(caller) != "" {
				next(w, r)
				return
			}
			if visible, removed, err := s.removedArtifactReplayVisible(r); removed {
				if err != nil {
					s.writeHandlerError(w, r, err)
				} else if visible {
					next(w, r)
				} else {
					writeError(w, r, notFound, noun+" not found")
				}
				return
			}
			if !resolved || viewerSeesEveryRow(viewer) || route.AdminsReach && s.adminReaches(r, viewer, r.PathValue("key")) ||
				route.AccessAccountsReach && listsServiceAccount(caller, s.deps.AccessAccounts) {
				next(w, r)
				return
			}
			found, sees, err := read(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !found || !sees {
				received, admitted, err := s.admitReceiver(r, route)
				if err != nil {
					s.writeHandlerError(w, r, err)
					return
				}
				if !admitted {
					writeError(w, r, notFound, noun+" not found")
					return
				}
				r = received
			}
			next(w, r)
		}
	}
	return next
}

func (s *server) holdOpenViewer(message string, next http.HandlerFunc) http.HandlerFunc {
	return holdForFullMembers(message, s.requestViewerOf, s.writeAuthenticationError, next)
}

func (s *server) carryViewer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) holdUntilPrivate(what string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return holdForFullMembers(what+" does not yet hold what it answers to the projects its caller sees, "+
		"so it answers no restricted member", viewerOf, refuse, next)
}

func holdForFullMembers(message string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := viewerOf(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		if resolved && viewer.Restricted {
			writeError(w, r, apicode.RestrictedMember, message)
			return
		}
		next(w, r)
	}
}

func (s *server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.System == nil {
		return r, model.Viewer{}, false, nil
	}
	epoch := s.socketAccess.Epoch()
	r = requestWithViewer(r, reader.actor)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		if ended := socketCheckEndOf(r); ended != nil && r.Context().Err() != nil {
			return r, model.Viewer{}, false, socketCheckRefusal(ended)
		}
		return r, model.Viewer{}, false, err
	}
	return r.WithContext(context.WithValue(r.Context(), liveSocketReadKey{}, liveSocketRead{epoch, &viewer})), viewer, true, nil
}

type sightResolver func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

var (
	sightIssueStatement     = `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`
	sightProjectStatement   = `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`
	sightArtifactStatement  = `select true from artifacts a where a.id = $1 and $2::jsonb is not null`
	sightAskStatement       = `select true from asks a where a.id = $1 and $2::jsonb is not null`
	sightCommentStatement   = `select true from comments c where c.id = $1 and $2::jsonb is not null`
	sightMessageStatement   = `select true from messages m where m.id = $1 and $2::jsonb is not null`
	sightSessionStatement   = `select ` + access.SessionClause("$1", "$2")
	sightResultStatement    = `select true from check_results c where c.id = $1 and $2::jsonb is not null`
	sightHandoffStatement   = `select true from handoffs h where h.id = $1 and $2::jsonb is not null`
	sightBroadcastStatement = `select true from broadcasts b where b.id = $1 and $2::jsonb is not null`
)

var sightStatements = map[projectPath]sightRow{
	projectPathIssue:     {value: "key", code: apicode.IssueNotFound, noun: "issue", statement: sightIssueStatement},
	projectPathProject:   {value: "key", code: apicode.ProjectNotFound, noun: "project", statement: sightProjectStatement},
	projectPathArtifact:  {value: "id", kind: "artifact", code: apicode.ArtifactNotFound, noun: "document", statement: sightArtifactStatement},
	projectPathAsk:       {value: "id", kind: "ask", code: apicode.NotFound, noun: "ask", statement: sightAskStatement},
	projectPathComment:   {value: "id", kind: "comment", code: apicode.CommentNotFound, noun: "comment", statement: sightCommentStatement},
	projectPathMessage:   {value: "id", kind: "message", code: apicode.MessageNotFound, noun: "message", statement: sightMessageStatement},
	projectPathSession:   {value: "session_id", code: apicode.NotFound, noun: "session", statement: sightSessionStatement},
	projectPathResult:    {value: "id", code: apicode.ResultNotFound, noun: "result", statement: sightResultStatement},
	projectPathHandoff:   {value: "id", code: apicode.HandoffNotFound, noun: "handoff", statement: sightHandoffStatement},
	projectPathBroadcast: {value: "id", code: apicode.BroadcastNotFound, noun: "broadcast", statement: sightBroadcastStatement},
}

type sightRow struct {
	value, kind string
	code        apicode.Code
	noun        string
	statement   string
}

func sightNotFound(route apiRoute) (apicode.Code, string) {
	row, held := sightStatements[route.ProjectOf]
	if !held {
		return apicode.NotFound, "row"
	}
	if ids := route.IDs; ids != nil && row.kind != "" && ids.Kind == row.kind && !ids.NotFound.IsZero() {
		return ids.NotFound, row.noun
	}
	return row.code, row.noun
}

// lostPathRow answers for the row that the request's path names as the path's gate does, where the caller lost sight of
// it after that gate: a body can take minutes to arrive.
func (s *server) lostPathRow(r *http.Request) (code apicode.Code, noun string, lost bool) {
	ctx := refusalContext(r)
	route, mounted := mountedRoute(ctx)
	if !mounted || s.nothingRestricted() {
		return apicode.Code{}, "", false
	}
	read, addressed := s.sightOf(route.ProjectOf)
	viewer, err := s.requestViewer(ctx)
	if !addressed || err != nil || viewerSeesEveryRow(viewer) {
		return apicode.Code{}, "", false
	}
	found, sees, err := read(ctx, s.deps.Store.Pool, r, viewer)
	code, noun = sightNotFound(*route)
	return code, noun, err == nil && !(found && sees)
}

func (s *server) sightOf(of projectPath) (sightResolver, bool) {
	read, held := sightStatements[of]
	if !held {
		return nil, false
	}
	return func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
		if of == projectPathArtifact && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/versions") {
			var visible bool
			err := q.QueryRow(ctx, `select true where $2::jsonb is not null and (
				exists (select 1 from artifacts where id = $1) or
				exists (select 1 from artifact_versions where artifact_id = $1)
			)`, r.PathValue("id"), access.VisibilityArgument(viewer)).Scan(&visible)
			if unaddressed(err) {
				return false, false, nil
			}
			return err == nil, visible, err
		}
		if of == projectPathArtifact && r.Method == http.MethodGet && r.PathValue("number") != "" &&
			strings.HasSuffix(r.URL.Path, "/versions/"+r.PathValue("number")) {
			if number, valid := parseVersionNumber(r.PathValue("number")); valid {
				if _, err := s.artifactVersionAddress(ctx, q, r, number); err != nil {
					if isArtifactNotFound(err) || unaddressed(err) {
						return false, false, nil
					}
					return false, false, err
				}
				return true, true, nil
			}
		}
		var sees bool
		if err := q.QueryRow(ctx, read.statement, r.PathValue(read.value), access.VisibilityArgument(viewer)).Scan(&sees); err != nil {
			if unaddressed(err) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("read whether the caller sees what %s names: %w", r.URL.Path, err)
		}
		return true, sees, nil
	}, true
}

func sightClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := sightStatements[route.ProjectOf]
		pathHeld := route.Sight == sightPath || route.Sight == sightProjectSettings
		switch {
		case route.Sight == sightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == sightProjectSettings && (route.Method == http.MethodGet || route.ProjectOf != projectPathProject):
			refused = append(refused, name+": classed sightProjectSettings, but is not a write addressed to a project")
		case pathHeld && !addressed:
			refused = append(refused, name+": classed "+route.Sight.String()+", and its path names no row whose sight is read (ProjectOf)")
		case route.Caller.Kind.facts().noCredential && route.Sight != sightDeployment:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == scopeProject && !pathHeld:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && (route.Sight == sightOwn || route.Sight == sightDeployment):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == sightOpenOnly || route.Sight == sightFiltered) &&
			(route.Sight != sightOpenOnly || !slices.Contains(serviceAnswerRoutes, name)):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		case route.AdminsReach && !reachRow(route, adminsReachRows):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !reachRow(route, accessAccountsReachRows):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.PrivacyStoresReach && !slices.Contains(privacyStoreRoutes, name):
			refused = append(refused, name+": PrivacyStoresReach is permitted only for a project's privacy-state and acknowledgement routes")
		}
	}
	return refused
}

var (
	adminsReachRows         = []string{"/projects/{key}/access", "/projects/{key}/access/persons/{email}"}
	accessAccountsReachRows = []string{"/projects/{key}/membership"}
	serviceAnswerRoutes     = []string{http.MethodGet + " /api/v2/projects/{key}/exclusion-roster"}
)

func reachRow(route apiRoute, paths []string) bool {
	path, ok := strings.CutPrefix(route.Pattern, versionPrefix(route.Version))
	return ok && route.Sight == sightPath && route.ProjectOf == projectPathProject && slices.Contains(paths, path)
}
