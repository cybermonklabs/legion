package api

import (
	"context"
	"errors"
	"fmt"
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

type SightClass int

const (
	SightUnset SightClass = iota
	SightPath
	SightFiltered
	SightUntilPrivate
	SightOpenOnly
	SightOwn
	SightDeployment
	SightProjectSettings
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class SightClass) String() string {
	switch class {
	case SightPath:
		return "sightPath"
	case SightFiltered:
		return "sightFiltered"
	case SightUntilPrivate:
		return "sightUntilPrivate"
	case SightOpenOnly:
		return "sightOpenOnly"
	case SightOwn:
		return "sightOwn"
	case SightDeployment:
		return "sightDeployment"
	case SightProjectSettings:
		return "sightProjectSettings"
	}
	return "sightUnset"
}

func viewerFrom(ctx context.Context) (model.Viewer, bool) {
	return cachedViewerFrom(ctx, true)
}

func cachedViewerFrom(ctx context.Context, includeWriteScope bool) (model.Viewer, bool) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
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
	if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
		holdListed(lazy, viewer, listed)
	}
}

func holdListed(lazy *lazyViewer, viewer model.Viewer, listed string) {
	lazy.listed.Store(&listed)
	if access.SeesEveryRow(viewer) {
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

func viewerHidesRows(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && !access.SeesEveryRow(viewer)
}

func projectSeen(ctx context.Context) func(project string) bool {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return func(string) bool { return true }
	}
	return func(project string) bool { return project == "" || slices.Contains(viewer.Sees, project) }
}

func seenIssueKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(keys) == 0 {
		return keys, nil
	}
	rows, err := q.Query(ctx, `select k.key from unnest($1::text[]) with ordinality k(key, ordinality)
		where not `+access.IssueKeyHiddenClause("k.key", "$2")+`
		order by k.ordinality`, keys, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which issues the caller sees: %w", err)
	}
	return seen, nil
}

func askSeen(ctx context.Context, q store.Queryer, id string) (bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return true, nil
	}
	var sees bool
	err := q.QueryRow(ctx, `select `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2")+` from asks a where a.id::text = $1`,
		id, access.VisibilityArgument(viewer)).Scan(&sees)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees the ask %s: %w", id, err)
	}
	return sees, nil
}

func asksSeen(ctx context.Context, q store.Queryer, reader model.Viewer, ids []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return seen, nil
	}
	rows, err := q.Query(ctx, `select named.id from unnest($1::text[]) named(id) join asks a on a.id = `+store.CastableUUID("named.id")+`
		where `+access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2"), ids, access.VisibilityArgument(reader))
	if err != nil {
		return nil, fmt.Errorf("read which asks the caller sees: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which asks the caller sees: %w", err)
	}
	for _, id := range found {
		seen[id] = true
	}
	return seen, nil
}

func seenIssues(ctx context.Context, q store.Queryer, keys []string) (map[string]bool, error) {
	keys, err := seenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		seen[key] = true
	}
	return seen, nil
}

func missesProject(ctx context.Context, q store.Queryer, reader model.Viewer) (bool, error) {
	if access.SeesEveryRow(reader) {
		return false, nil
	}
	var every bool
	if err := q.QueryRow(ctx, `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(reader)).Scan(&every); err != nil {
		return false, fmt.Errorf("read whether the caller sees every project: %w", err)
	}
	return !every, nil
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
	rows, err := q.Query(ctx, `select a.id::text from artifacts a where a.id::text = any($1) and `+access.DocumentClause("a", "$2"),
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
	hidden := make(map[string]bool, len(keys))
	for _, key := range keys {
		hidden[key] = true
	}
	for _, key := range seen {
		delete(hidden, key)
	}
	return hidden, nil
}

func seenDescendants(ctx context.Context, q store.Queryer, root string, descendants []string) ([]string, error) {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) || len(descendants) == 0 {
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

func seenReferences(ctx context.Context, read refs.References) refs.References {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read
	}
	noProject := func(link model.ReferenceLink) bool { return link.Node.Project == "" }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), noProject)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), noProject)
	return read
}

func referenceSeen(ctx context.Context) func(project string) bool {
	viewer, held := viewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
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
	if lazy, carried := r.Context().Value(requestViewerKey{}).(*lazyViewer); carried && lazy.read.Load() {
		if lazy.err != nil {
			return r, model.Viewer{}, false, viewerReadRefusal(lazy.err)
		}
		return r, lazy.viewer, true, nil
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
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

// check's (withinProjectScope, F0's R-35), and the credential's list decides it, with what its
func (s *server) holdToSight(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	held := s.refuseOwnerlessComment(route, s.holdToSightClass(route, next))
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
	return route.Method == http.MethodGet || route.Scope != scopeProject || sightHoldsNoRow(route.Sight)
}

func sightHoldsNoRow(sight sightClass) bool {
	return sight == sightOwn || sight == sightDeployment
}

func (s *server) holdToSightClass(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case sightOwn, sightDeployment:
		return next
	case sightFiltered:
		return s.carryViewer(next)
	case sightUntilPrivate, sightOpenOnly:
		message, _ := sightClassMessage(route)
		return s.holdOpenViewer(message, next)
	case sightPath, sightProjectSettings:
		if s.heldByTheHiddenTargetCheck(route) {
			// The hidden-target check outside (withinSeenTarget) holds the row this path names to
			return s.carryViewer(next)
		}
		if _, addressed := sightRows[route.ProjectOf]; !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				s.writeHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, sightPath))
			}
		}
<<<<<<< bf1ed2d0ce6f7f199dac6c9d784e3fe325dee2be
		notFound, message := sightNotFound(route.ProjectOf, route.IDs)
		browserLate := callerKindFactsOf(route.Caller.Kind).browserLate
=======
>>>>>>> 3388dfdde7b96ac485f991393d5cef7ceac19159
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, _ := admittedCallerOf(r)
			if browserRefusedLater(route, human) {
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.requestViewerOf(r)
			if err != nil {
				s.writeAuthenticationError(w, r, err)
				return
			}
			if s.sightPassesUnread(route, r.PathValue("key"), caller, human, viewer, resolved) {
				next(w, r)
				return
			}
			refusal, err := sightRowRefusal(r.Context(), s.deps.Store.Pool, route, r, caller, viewer)
			if err == nil {
				err = refusal
			}
			if err != nil {
<<<<<<< bf1ed2d0ce6f7f199dac6c9d784e3fe325dee2be
				s.writeHandlerError(w, r, err)
				return
			}
			if !found && route.SendsOnLaterPost && credentialProvesSession(caller) {
				s.refuseMissingMessage(w, r, s.deps.Store.Pool, errMessageMissing)
				return
			}
			if !found || !sees {
				writeError(w, r, notFound, message)
=======
				s.writeMissingMessage(w, r, err)
>>>>>>> 3388dfdde7b96ac485f991393d5cef7ceac19159
				return
			}
			next(w, r)
		}
	}
	return next
}

func sightReadsPathRow(sight sightClass) bool {
	return sight == sightPath || sight == sightProjectSettings
}

func browserRefusedLater(route apiRoute, human bool) bool {
	return human && callerKindFactsOf(route.Caller.Kind).browserLate
}

func (s *server) sightPassesUnread(route apiRoute, key string, caller model.Actor, human bool, viewer model.Viewer, resolved bool) bool {
	return !resolved || access.SeesEveryRow(viewer) ||
		route.PrivacyStoresReach && s.privacyStoreOf(caller) != "" ||
		route.AdminsReach && adminReachesCaller(viewer, caller, human, key, s.deps.Admins) ||
		route.AccessAccountsReach && listsServiceAccount(caller, s.deps.AccessAccounts)
}

func sightRowRefusal(ctx context.Context, q queryer, route apiRoute, path pathValues, caller model.Actor, viewer model.Viewer) (refusal, err error) {
	found, sees, err := readSightRow(asof.WithoutCut(ctx), q, route.ProjectOf, path, viewer)
	if err != nil || found && sees {
		return nil, err
	}
	code, message := sightNotFound(route.ProjectOf, route.IDs)
	refusal = errorf(code, "%s", message)
	if credentialProvesSession(caller) && slices.Contains(laterPostRoutes, route.Method+" "+route.Pattern) {
		return missingMessageRefusal(ctx, q, path.PathValue("id"), refusal)
	}
	return refusal, nil
}

func (s *server) holdOpenViewer(message string, next http.HandlerFunc) http.HandlerFunc {
	return s.holdForFullMembers(message, s.requestViewerOf, s.writeAuthenticationError, next)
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
	return s.holdForFullMembers(sightUntilPrivateMessage(what), viewerOf, refuse, next)
}

func (s *server) holdForFullMembers(message string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := viewerOf(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		if err := fullMemberRefusal(message, viewer); resolved && err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.deps.Store == nil {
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

func sightClassRefusal(route apiRoute, viewer model.Viewer) error {
	if message, held := sightClassMessage(route); held {
		return fullMemberRefusal(message, viewer)
	}
	return nil
}

func sightClassMessage(route apiRoute) (string, bool) {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case sightUntilPrivate:
		return sightUntilPrivateMessage(name), true
	case sightOpenOnly:
		return name + " is served to no restricted member", true
	}
	return "", false
}

func sightUntilPrivateMessage(what string) string {
	return what + " does not yet hold what it answers to the projects its caller sees, so it answers no restricted member"
}

func fullMemberRefusal(message string, viewer model.Viewer) error {
	if viewer.Restricted {
		return &apiError{code: apicode.RestrictedMember, message: message}
	}
	return nil
}

func adminReachesCaller(viewer model.Viewer, caller model.Actor, ownSignIn bool, key string, admins []string) bool {
	if viewer.Restricted || viewer.Person == "" || !slices.Contains(admins, viewer.Person) {
		return false
	}
	return ownSignIn || key != "" && caller.Credential != nil && slices.Contains(caller.Credential.Projects, key)
}

var (
	sightIssueStatement    = `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`
	sightProjectStatement  = `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`
	sightArtifactStatement = `select ` + access.DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`
	sightAskStatement      = `select ` + access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2") + ` from asks a where a.id = $1`
	sightCommentStatement  = `select ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`
	sightMessageStatement  = `select ` + access.MessageClause("m", "$2") + ` from messages m where m.id = $1`
	sightSessionStatement  = `select ` + access.PartyClause(`array['session:' || $1::text]`, "$2")
	sightResultStatement   = `select ` + access.ResultClause("c", "$2") + ` from check_results c where c.id = $1`
)

var sightRows = map[projectPath]sightRow{
	projectPathIssue:    {value: "key", code: apicode.IssueNotFound, noun: "issue"},
	projectPathProject:  {value: "key", code: apicode.ProjectNotFound, noun: "project"},
	projectPathArtifact: {value: "id", kind: "artifact", code: apicode.ArtifactNotFound, noun: "document"},
	projectPathAsk:      {value: "id", kind: "ask", code: apicode.NotFound, noun: "ask"},
	projectPathComment:  {value: "id", kind: "comment", code: apicode.CommentNotFound, noun: "comment"},
	projectPathMessage:  {value: "id", kind: "message", code: apicode.MessageNotFound, noun: "message"},
	projectPathSession:  {value: "session_id", code: apicode.NotFound, noun: "session"},
	projectPathResult:   {value: "id", code: apicode.ResultNotFound, noun: "result"},
}

type sightRow struct {
	value, kind string
	code        apicode.Code
	noun        string
}

func sightNotFound(of ProjectPath, ids *IDRoute) (apicode.Code, string) {
	row, held := sightRows[of]
	if !held {
		return apicode.NotFound, "row not found"
	}
	code, message := row.code, row.noun+" not found"
	if ids != nil && row.kind != "" && ids.Kind == row.kind && !ids.NotFound.IsZero() {
		code = ids.NotFound
		if ids.NotFoundMessage != "" {
			message = ids.NotFoundMessage
		}
	}
	return code, message
}

func readSightRow(ctx context.Context, q queryer, of projectPath, path pathValues, viewer model.Viewer) (found, sees bool, err error) {
	read, held := sightRows[of]
	if !held {
		return false, false, fmt.Errorf("api: no sight rule for row kind %d", of)
	}
	value := path.PathValue(read.value)
	if read.value == "id" {
		var valid bool
		value, valid = postgresUUID(value)
		if !valid || hidesID(ctx, value) {
			return false, false, nil
		}
	} else if of == projectPathIssue && hidesIssue(ctx, value) {
		return false, false, nil
	}
	var row pgx.Row
	visibility := access.VisibilityArgument(viewer)
	switch of {
	case projectPathIssue:
		row = q.QueryRow(ctx, sightIssueStatement, value, visibility)
	case projectPathProject:
		row = q.QueryRow(ctx, sightProjectStatement, value, visibility)
	case projectPathArtifact:
		row = q.QueryRow(ctx, sightArtifactStatement, value, visibility)
	case projectPathAsk:
		row = q.QueryRow(ctx, sightAskStatement, value, visibility)
	case projectPathComment:
		row = q.QueryRow(ctx, sightCommentStatement, value, visibility)
	case projectPathMessage:
		row = q.QueryRow(ctx, sightMessageStatement, value, visibility)
	case projectPathSession:
		row = q.QueryRow(ctx, sightSessionStatement, value, visibility)
	case projectPathResult:
		row = q.QueryRow(ctx, sightResultStatement, value, visibility)
	default:
		return false, false, fmt.Errorf("api: no sight statement for row kind %d", of)
	}
	return scanSeen(row, "the "+read.noun+" "+value)
}

func sightClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := sightRows[route.ProjectOf]
		pathHeld := sightReadsPathRow(route.Sight)
		switch {
		case route.Sight == sightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == sightProjectSettings && (route.Method == http.MethodGet || route.ProjectOf != projectPathProject):
			refused = append(refused, name+": classed sightProjectSettings, but is not a write addressed to a project")
		case pathHeld && !addressed:
			refused = append(refused, name+": classed "+route.Sight.String()+", and its path names no row whose sight is read (ProjectOf)")
		case callerKindFactsOf(route.Caller.Kind).noCredential && route.Sight != sightDeployment:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == scopeProject && !pathHeld:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && sightHoldsNoRow(route.Sight):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == sightOpenOnly || route.Sight == sightFiltered):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		case route.AdminsReach && !slices.Contains(adminsReachRows, reachPath(route)):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !slices.Contains(accessAccountsReachRows, reachPath(route)):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.PrivacyStoresReach && (route.Caller.Kind != callerPrivacyStore || !rowHeld(privacyStoresReachRows, route.Method, reachPath(route))):
			refused = append(refused, name+": PrivacyStoresReach is permitted only on the read of a project's privacy state and the write of an acknowledgement "+
				"(privacyStoresReachRows) whose caller kind is callerPrivacyStore")
		}
	}
	return refused
}

var (
	adminsReachRows         = []string{"/projects/{key}/access", "/projects/{key}/access/persons/{email}"}
	accessAccountsReachRows = []string{"/projects/{key}/membership"}
	privacyStoresReachRows  = map[string]string{projectPrivacyStatePattern: http.MethodGet, projectPrivacyAckPattern: http.MethodPut}
)

func rowHeld(rows map[string]string, method, path string) bool {
	held, named := rows[path]
	return named && held == method
}

func reachPath(route apiRoute) string {
	path, ok := strings.CutPrefix(route.Pattern, versionPrefix(route.Version))
	if !ok || route.Sight != sightPath || route.ProjectOf != projectPathProject {
		return ""
	}
	return path
}
