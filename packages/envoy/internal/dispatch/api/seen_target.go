package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// withinSeenTarget holds a request for the ask, or for a comment's create the issue, that its path
// names to what its caller sees, the rule withinSeenDocument holds a document to: one its caller
func (s *server) withinSeenTarget(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	target, hidden := s.seenTargetOf(route, handler)
	if target == seenNothing {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r = s.withResolvedCaller(r)
		caller, _, err := s.optionalActor(r)
		if err != nil {
			handler(w, r)
			return
		}
		r = requestWithViewer(r, caller)
		viewer, err := s.requestViewer(r.Context())
		if err != nil {
			s.writeAuthenticationError(w, r, viewerReadRefusal(err))
			return
		}
		if viewerSeesEveryRow(viewer) {
			handler(w, r)
			return
		}
		found, sees, err := readSeenTarget(asof.WithoutCut(r.Context()), s.deps.Store.Pool, target, r, viewer)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, err)
		case found && !sees:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

func viewerSeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

var (
	seenAskStatement    = `select ` + access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2") + ` from public.asks a where a.id = $1`
	seenIssueStatement  = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	unseenAsksStatement = `select a.id::text from public.asks a where a.id = any($1::uuid[]) and not ` +
		access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2")
)

type seenTarget int

const (
	seenNothing seenTarget = iota
	seenTargetAsk
	seenTargetMarkedAsk
	seenTargetIssue
)

func readSeenTarget(ctx context.Context, q queryer, target seenTarget, path pathValues, viewer model.Viewer) (found, sees bool, err error) {
	switch target {
	case seenTargetAsk:
		return seenAsk(ctx, q, path, viewer)
	case seenTargetMarkedAsk:
		return seenMarkedAsk(ctx, q, path, viewer)
	case seenTargetIssue:
		return seenIssue(ctx, q, path, viewer)
	}
	return false, false, nil
}

func seenAsk(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, bool, error) {
	return readAskSeen(ctx, q, path.PathValue("id"), viewer)
}

func seenMarkedAsk(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, bool, error) {
	if kind := path.PathValue("kind"); kind != "ask" && kind != "thread" {
		return false, false, nil
	}
	return seenAsk(ctx, q, path, viewer)
}

func seenIssue(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, seenIssueStatement, path.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+path.PathValue("key"))
}

func readAskSeen(ctx context.Context, q queryer, id string, viewer model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, seenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

func scanSeen(row pgx.Row, what string) (bool, bool, error) {
	var sees bool
	if err := row.Scan(&sees); err != nil {
		if unaddressed(err) {
			return false, false, nil
		}
		return false, false, fmt.Errorf("read whether the caller sees %s: %w", what, err)
	}
	return true, sees, nil
}

// withinSeenTarget holds it to, and what the route answers a request for one its caller does not
func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (seenTarget, http.HandlerFunc) {
	switch target := seenTargetRule(route); target {
	case seenNothing:
		return seenNothing, nil
	case seenTargetIssue:
		return target, func(w http.ResponseWriter, r *http.Request) { handler(w, markPathKeyHidden(r)) }
	default:
		return target, markedByID(handler, missingAskAnswer(route))
	}
}

func seenTargetRule(route apiRoute) seenTarget {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return seenTargetIssue
	case route.IDs != nil && route.IDs.Kind == "ask", holdsSegments(route.Pattern, "/me/threads/{id}"):
		return seenTargetAsk
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return seenTargetMarkedAsk
	}
	return seenNothing
}

func seenStepTarget(ctx context.Context, q queryer, route *apiRoute, path pathValues, viewer model.Viewer) (context.Context, error) {
	target := seenTargetRule(*route)
	if target == seenNothing || viewerSeesEveryRow(viewer) {
		return ctx, nil
	}
	hidden := hiddenNames{issues: []string{path.PathValue("key")}}
	if target != seenTargetIssue {
		id, ok := postgresUUID(path.PathValue("id"))
		if !ok {
			return ctx, nil
		}
		hidden = hiddenNames{ids: []string{id}}
	}
	found, sees, err := readSeenTarget(asof.WithoutCut(ctx), q, target, path, viewer)
	if err != nil || !found || sees {
		return ctx, err
	}
	return withHidden(ctx, hidden.ids, hidden.issues), nil
}

// heldByTheHiddenTargetCheck reports whether withinSeenTarget holds route (seenTargetOf), the one
func (s *server) heldByTheHiddenTargetCheck(route apiRoute) bool {
	return seenTargetRule(route) != seenNothing
}

// for a route whose handler reads that object by its id: the hidden answer of withinSeenTarget and
// withinSeenDocument. A path {id} the mark cannot read as a uuid, which no resolver finds an object
func markedByID(handler, missing http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if marked, ok := markPathIDHidden(r); ok {
			handler(w, marked)
			return
		}
		missing(w, r)
	}
}

func missingAskAnswer(route apiRoute) http.HandlerFunc {
	switch {
	case route.IDs != nil && route.IDs.NoNotFound, holdsSegments(route.Pattern, "/me/threads/{id}"):
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return func(w http.ResponseWriter, r *http.Request) {
			code := apicode.AskNotFound
			if r.PathValue("kind") == "thread" {
				code = apicode.ThreadNotFound
			}
			writeError(w, r, code, askNotFoundV2(r.PathValue("id")).message)
		}
	}
	code := route.IDs.NotFound
	return func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, code, askNotFoundV2(r.PathValue("id")).message)
	}
}

type hiddenKey struct{}

type hiddenNames struct {
	ids, issues []string
}

func markHidden(r *http.Request, ids, issues []string) *http.Request {
	return r.WithContext(withHidden(r.Context(), ids, issues))
}

func withHidden(ctx context.Context, ids, issues []string) context.Context {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return context.WithValue(ctx, hiddenKey{}, hiddenNames{
		ids: slices.Concat(held.ids, ids), issues: slices.Concat(held.issues, issues),
	})
}

func markPathIDHidden(r *http.Request) (*http.Request, bool) {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		return r, false
	}
	return markHidden(r, []string{id}, nil), true
}

func markPathKeyHidden(r *http.Request) *http.Request {
	return markHidden(r, nil, []string{r.PathValue("key")})
}

func (s *server) markHiddenTargets(r *http.Request, documents, asks []string) (*http.Request, error) {
	if len(documents) == 0 && len(asks) == 0 {
		return r, nil
	}
	caller, _, err := s.optionalActor(r)
	if err != nil {
		return r, err
	}
	r = requestWithViewer(r, caller)
	hiddenDocuments, err := s.hiddenFromCaller(r.Context(), documentProjectsByID, documents)
	if err != nil {
		return r, err
	}
	hiddenAsks, err := s.unseenAsks(r.Context(), asks)
	if err != nil {
		return r, err
	}
	if len(hiddenDocuments) == 0 && len(hiddenAsks) == 0 {
		return r, nil
	}
	return markHidden(r, slices.Concat(slices.Sorted(maps.Keys(hiddenDocuments)), hiddenAsks), nil), nil
}

func (s *server) unseenAsks(ctx context.Context, asks []string) ([]string, error) {
	if len(asks) == 0 {
		return nil, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewerSeesEveryRow(viewer) {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(asof.WithoutCut(ctx), unseenAsksStatement, asks, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which asks a request names its caller does not see: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which asks a request names its caller does not see: %w", err)
	}
	return unseen, nil
}

func hidesID(ctx context.Context, id string) bool {
	held, marked := ctx.Value(hiddenKey{}).(hiddenNames)
	if !marked || len(held.ids) == 0 {
		return false
	}
	canonical, ok := postgresUUID(id)
	return ok && slices.Contains(held.ids, canonical)
}

func hidesIssue(ctx context.Context, key string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return slices.Contains(held.issues, key)
}

// (withinSeenTarget).
func hidesPathTarget(ctx context.Context, path pathValues) bool {
	return hidesID(ctx, path.PathValue("id")) || hidesIssue(ctx, path.PathValue("key"))
}
