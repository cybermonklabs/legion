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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) withinSeenTarget(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	hides, hidden := s.seenTargetOf(route, handler)
	if hides == nil {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		r = core.RequestWithViewer(r, caller)
		viewer, err := s.RequestViewer(r.Context())
		if err != nil {
			s.WriteAuthenticationError(w, r, core.ViewerReadRefusal(err))
			return
		}
		if access.SeesEveryRow(viewer) {
			handler(w, r)
			return
		}
		hide, err := hides(asof.WithoutCut(r.Context()), s.Deps.Store.Pool, r, viewer)
		switch {
		case err != nil:
			s.WriteHandlerError(w, r, err)
		case hide:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

var (
	seenIssueStatement     = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	threadExistsStatement  = `select ` + threadRootExists("$1")
	unseenThreadsStatement = `select named.id::text from unnest($1::uuid[]) named(id)
		where $2::jsonb is not null and not (` + threadRootExists("named.id") + `)`
)

type hidingResolver func(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error)

func threadRootExists(id string) string {
	return `(exists (select 1 from ` + askrows.Judged(askrows.ID) + ` a where a.id = ` + id + `)
		or exists (select 1 from comments where id = ` + id + ` and ask_id is null and reply_to is null)
		or exists (select 1 from messages where id = ` + id + ` and in_reply_to is null))`
}

func threadNotFoundV2(id string) error {
	return core.Errorf(apicode.ThreadNotFound, "no ask, root comment or root message has the id %s", id)
}

func missingOrUnseen(found, sees bool, err error) (bool, error) {
	return !found || !sees, err
}

func askMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	if _, addressed := access.CanonicalID(path.PathValue("id")); !addressed {
		return false, nil
	}
	return missingOrUnseen(core.ReadAskSeen(ctx, q, path.PathValue("id"), viewer))
}

func threadMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, _ model.Viewer) (bool, error) {
	return missingOrUnseen(core.ScanSeen(q.QueryRow(ctx, threadExistsStatement, path.PathValue("id")), "the thread "+path.PathValue("id")))
}

func searchRecordMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, _ model.Viewer) (bool, error) {
	if _, addressed := access.CanonicalID(path.PathValue("id")); !addressed {
		return false, nil
	}
	return missingOrUnseen(core.ScanSeen(q.QueryRow(ctx, `select true from public.search_records where id = $1`, path.PathValue("id")), "the search record "+path.PathValue("id")))
}

func markTargetMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	switch path.PathValue("kind") {
	case "ask":
		return askMissingOrUnseen(ctx, q, path, viewer)
	case "thread":
		return threadMissingOrUnseen(ctx, q, path, viewer)
	case "message":
		return missingOrUnseen(core.ReadSightRow(ctx, q, core.ProjectPathMessageForAPI, path, viewer))
	}
	return false, nil
}

func issueMissingOrUnseen(ctx context.Context, q core.Queryer, path core.PathValues, viewer model.Viewer) (bool, error) {
	return missingOrUnseen(core.ScanSeen(q.QueryRow(ctx, seenIssueStatement, path.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+path.PathValue("key")))
}

var issueTargetRows = map[string]string{"/issues/{key}/comments": http.MethodPost, "/issues/{key}/notice-comments": http.MethodPost}

func misplacedIssueTargets(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		if route.TargetsPathIssue && !rowHeld(issueTargetRows, route.Method, strings.TrimPrefix(route.Pattern, core.VersionPrefix(route.Version))) {
			refused = append(refused, route.Method+" "+route.Pattern)
		}
	}
	return refused
}

func (s *server) seenTargetOf(route core.ApiRoute, handler http.HandlerFunc) (hidingResolver, http.HandlerFunc) {
	switch {
	case route.Method == http.MethodPost && holdsSegments(route.Pattern, "/search-records/{id}/opened-hits"):
		return searchRecordMissingOrUnseen, s.missingSeenTargetAnswer(route, handler, s.missingSearchRecordAnswer)
	case holdsSegments(route.Pattern, "/me/threads/{id}"):
		return threadMissingOrUnseen, s.missingSeenTargetAnswer(route, handler, noContentAnswer)
	case route.IDs != nil && route.IDs.Kind == "ask":
		return askMissingOrUnseen, s.missingSeenTargetAnswer(route, handler, missingAskAnswer(route))
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return markTargetMissingOrUnseen, s.missingSeenTargetAnswer(route, handler, s.missingMarkAnswer)
	case route.TargetsPathIssue:
		return issueMissingOrUnseen, s.missingSeenIssueAnswer(route)
	}
	return nil, nil
}

func (s *server) missingSeenIssueAnswer(route core.ApiRoute) http.HandlerFunc {
	held := s.withinProjectScope(route, func(w http.ResponseWriter, r *http.Request) {
		if route.Version == core.ApiV2 {
			s.RequireIssueV2(w, r, r.PathValue("key"))
			return
		}
		core.WriteError(w, r, apicode.NotFound, "not found")
	})
	return func(w http.ResponseWriter, r *http.Request) { held(w, markPathKeyHidden(r)) }
}

func (s *server) missingSeenTargetAnswer(route core.ApiRoute, handler, missing http.HandlerFunc) http.HandlerFunc {
	// A late caller rule judges the decoded body, and answers before the handler looks for the row.
	if route.Method == http.MethodGet || core.CallerKindFactsOf(route.Caller.Kind).LateGate != nil {
		return markedByID(handler, missing)
	}
	return markedByID(s.withinProjectScope(route, missing), missing)
}

func (s *server) seenStepTarget(ctx context.Context, q core.Queryer, route *core.ApiRoute, path core.PathValues, viewer model.Viewer) (context.Context, error) {
	hides, _ := s.seenTargetOf(*route, nil)
	if hides == nil || access.SeesEveryRow(viewer) {
		return ctx, nil
	}
	hide, err := hides(asof.WithoutCut(ctx), q, path, viewer)
	if err != nil || !hide {
		return ctx, err
	}
	if id, named := access.CanonicalID(path.PathValue("id")); named {
		return access.Hide(ctx, []string{id}, nil), nil
	}
	return access.Hide(ctx, nil, []string{path.PathValue("key")}), nil
}

func (s *server) heldByTheHiddenTargetCheck(route core.ApiRoute) bool {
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

func missingAskAnswer(route core.ApiRoute) http.HandlerFunc {
	if route.IDs.NoNotFound {
		return noContentAnswer
	}
	namesTheID := route.Version == core.ApiV2 ||
		holdsSegments(route.Pattern, "/asks/{id}/rewrites") || holdsSegments(route.Pattern, "/asks/{id}/instructed-rewrites")
	return func(w http.ResponseWriter, r *http.Request) {
		message := route.IDs.NotFoundMessage
		switch {
		case message != "":
		case namesTheID:
			message = askroutes.NoAsk(r.PathValue("id")).Message
		default:
			message = "not found"
		}
		core.WriteError(w, r, route.IDs.NotFound, message)
	}
}

func noContentAnswer(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) missingMarkAnswer(w http.ResponseWriter, r *http.Request) {
	switch id := r.PathValue("id"); r.PathValue("kind") {
	case "thread":
		s.WriteHandlerError(w, r, threadNotFoundV2(id))
	case "message":
		s.RequireMessageV2(w, r, id)
	default:
		core.WriteError(w, r, apicode.AskNotFound, askroutes.NoAsk(id).Message)
	}
}

func (s *server) missingSearchRecordAnswer(w http.ResponseWriter, r *http.Request) {
	s.WriteHandlerError(w, r, searchRecordNotFound(r.PathValue("id")))
}

func markPathIDHidden(r *http.Request) (*http.Request, bool) {
	id, ok := access.CanonicalID(r.PathValue("id"))
	if !ok {
		return r, false
	}
	return core.MarkHidden(r, []string{id}, nil), true
}

func markPathKeyHidden(r *http.Request) *http.Request {
	return core.MarkHidden(r, nil, []string{r.PathValue("key")})
}

func (s *server) markHiddenTargets(r *http.Request, documents, threads []string) (*http.Request, error) {
	if len(documents) == 0 && len(threads) == 0 {
		return r, nil
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return r, core.ErrNoAdmittedCaller
	}
	r = core.RequestWithViewer(r, caller)
	hiddenDocuments, err := s.hiddenDocuments(r.Context(), documents)
	if err != nil {
		return r, err
	}
	hiddenThreads, err := s.unseenThreads(r.Context(), threads)
	if err != nil {
		return r, err
	}
	if len(hiddenDocuments) == 0 && len(hiddenThreads) == 0 {
		return r, nil
	}
	return core.MarkHidden(r, slices.Concat(slices.Sorted(maps.Keys(hiddenDocuments)), hiddenThreads), nil), nil
}

func (s *server) unseenThreads(ctx context.Context, threads []string) ([]string, error) {
	if len(threads) == 0 {
		return nil, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil || access.SeesEveryRow(viewer) {
		return nil, err
	}
	rows, err := s.Deps.Store.Pool.Query(asof.WithoutCut(ctx), unseenThreadsStatement, threads, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which threads a request names its caller does not see: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which threads a request names its caller does not see: %w", err)
	}
	return unseen, nil
}
