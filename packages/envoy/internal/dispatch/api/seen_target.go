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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withinSeenTarget marks a request whose path names an ask, or for a comment's create an issue, that
// its caller does not see (hidesPathTarget). The owner reads the row, since the request role finds no
// hidden one, and a hidden row then answers by the handler as a missing one does.
func (s *server) withinSeenTarget(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	seen, hidden := s.seenTargetOf(route, handler)
	if seen == nil {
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
		var found, sees bool
		err = store.AsOwnerIn(r.Context(), s.deps.Store.Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
			var err error
			found, sees, err = seen(asof.WithoutCut(r.Context()), q, r, viewer)
			return err
		})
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
	seenAskStatement    = `select ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from public.asks a where a.id = $1`
	seenIssueStatement  = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	unseenAsksStatement = `select a.id::text from public.asks a where a.id = any($1::uuid[]) and not ` +
		access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2")
)

type seenResolver func(ctx context.Context, q store.Queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

func seenAsk(ctx context.Context, q store.Queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	return readAskSeen(ctx, q, r.PathValue("id"), viewer)
}

func seenMarkedAsk(ctx context.Context, q store.Queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	if kind := r.PathValue("kind"); kind != "ask" && kind != "thread" {
		return false, false, nil
	}
	return seenAsk(ctx, q, r, viewer)
}

func seenIssue(ctx context.Context, q store.Queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, seenIssueStatement, r.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+r.PathValue("key"))
}

func readAskSeen(ctx context.Context, q store.Queryer, id string, viewer model.Viewer) (bool, bool, error) {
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
func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (seenResolver, http.HandlerFunc) {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return seenIssue, func(w http.ResponseWriter, r *http.Request) { handler(w, markPathKeyHidden(r)) }
	case route.IDs != nil && route.IDs.Kind == "ask", holdsSegments(route.Pattern, "/me/threads/{id}"):
		return seenAsk, markedByID(handler, missingAskAnswer(route))
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return seenMarkedAsk, markedByID(handler, missingAskAnswer(route))
	}
	return nil, nil
}

// heldByTheHiddenTargetCheck reports whether withinSeenTarget holds route (seenTargetOf), the one
func (s *server) heldByTheHiddenTargetCheck(route apiRoute) bool {
	seen, _ := s.seenTargetOf(route, nil)
	return seen != nil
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
	held, _ := r.Context().Value(hiddenKey{}).(hiddenNames)
	return r.WithContext(context.WithValue(r.Context(), hiddenKey{}, hiddenNames{
		ids: slices.Concat(held.ids, ids), issues: slices.Concat(held.issues, issues),
	}))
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
func hidesPathTarget(r *http.Request) bool {
	return hidesID(r.Context(), r.PathValue("id")) || hidesIssue(r.Context(), r.PathValue("key"))
}
