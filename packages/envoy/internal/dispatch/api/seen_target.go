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

func (s *server) withinSeenTarget(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hides, hidden := s.seenTargetOf(route, handler)
	if hides == nil {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		r = requestWithViewer(r, caller)
		viewer, err := s.requestViewer(r.Context())
		if err != nil {
			s.writeAuthenticationError(w, r, viewerReadRefusal(err))
			return
		}
		if access.SeesEveryRow(viewer) {
			handler(w, r)
			return
		}
		hide, err := hides(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, err)
		case hide:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

var (
	seenAskStatement    = `select ` + access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2") + ` from public.asks a where a.id = $1`
	seenIssueStatement  = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	unseenAsksStatement = `select a.id::text from public.asks a where a.id = any($1::uuid[]) and not ` +
		access.ItemOwnerClause("a.issue_key", "coalesce(a.artifact_id, a.block_artifact_id)", "$2")
)

type hidingResolver func(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, error)

func askUnseen(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, error) {
	found, sees, err := readAskSeen(ctx, q, path.PathValue("id"), viewer)
	return found && !sees, err
}

func markedAskUnseen(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, error) {
	if kind := path.PathValue("kind"); kind != "ask" && kind != "thread" {
		return false, nil
	}
	return askUnseen(ctx, q, path, viewer)
}

func issueMissingOrUnseen(ctx context.Context, q queryer, path pathValues, viewer model.Viewer) (bool, error) {
	found, sees, err := scanSeen(q.QueryRow(ctx, seenIssueStatement, path.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+path.PathValue("key"))
	return !found || !sees, err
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

var issueTargetRows = map[string]string{"/issues/{key}/comments": http.MethodPost, "/issues/{key}/notice-comments": http.MethodPost}

func misplacedIssueTargets(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.TargetsPathIssue && !rowHeld(issueTargetRows, route.Method, strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (hidingResolver, http.HandlerFunc) {
	switch {
	case holdsSegments(route.Pattern, "/me/threads/{id}"):
		return askUnseen, markedByID(handler, noContentAnswer)
	case route.IDs != nil && route.IDs.Kind == "ask":
		return askUnseen, markedByID(handler, missingAskAnswer(*route.IDs))
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return markedAskUnseen, markedByID(handler, missingMarkAnswer)
	case route.TargetsPathIssue:
		return issueMissingOrUnseen, func(w http.ResponseWriter, r *http.Request) { handler(w, markPathKeyHidden(r)) }
	}
	return nil, nil
}

func (s *server) seenStepTarget(ctx context.Context, q queryer, route *apiRoute, path pathValues, viewer model.Viewer) (context.Context, error) {
	hides, _ := s.seenTargetOf(*route, nil)
	if hides == nil || access.SeesEveryRow(viewer) {
		return ctx, nil
	}
	hide, err := hides(asof.WithoutCut(ctx), q, path, viewer)
	if err != nil || !hide {
		return ctx, err
	}
	if id, named := postgresUUID(path.PathValue("id")); named {
		return withHidden(ctx, []string{id}, nil), nil
	}
	return withHidden(ctx, nil, []string{path.PathValue("key")}), nil
}

func (s *server) heldByTheHiddenTargetCheck(route apiRoute) bool {
	hides, _ := s.seenTargetOf(route, nil)
	return hides != nil
}

func markedByID(handler, missing http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if marked, ok := markPathIDHidden(r); ok {
			handler(w, marked)
			return
		}
		missing(w, r)
	}
}

func missingAskAnswer(ids idRoute) http.HandlerFunc {
	if ids.NoNotFound {
		return noContentAnswer
	}
	return func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, ids.NotFound, askNotFoundV2(r.PathValue("id")).message)
	}
}

func noContentAnswer(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func missingMarkAnswer(w http.ResponseWriter, r *http.Request) {
	code := apicode.AskNotFound
	if r.PathValue("kind") == "thread" {
		code = apicode.ThreadNotFound
	}
	writeError(w, r, code, askNotFoundV2(r.PathValue("id")).message)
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
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return r, errNoAdmittedCaller
	}
	r = requestWithViewer(r, caller)
	hiddenDocuments, err := s.hiddenDocuments(r.Context(), documents)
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
	if err != nil || access.SeesEveryRow(viewer) {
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

func hidesPathTarget(ctx context.Context, path pathValues) bool {
	return hidesID(ctx, path.PathValue("id")) || hidesIssue(ctx, path.PathValue("key"))
}
