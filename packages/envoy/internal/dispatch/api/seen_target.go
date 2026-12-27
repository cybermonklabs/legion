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
<<<<<<< 05a4f6ee
		if id := r.PathValue("id"); id != "" {
			if _, addressed := postgresUUID(id); !addressed {
				handler(w, r)
				return
			}
		}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
		if id := r.PathValue("id"); route.IDs != nil && route.IDs.Kind == "ask" && id != "" {
			if _, addressed := postgresUUID(id); !addressed {
				handler(w, r)
				return
			}
		}
>>>>>>> origin/legion/i19-e812
		found, sees, err := seen(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, err)
		case !found || !sees:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

func viewerSeesEveryRow(viewer model.Viewer) bool {
	return viewer.SeesEveryRow()
}

var (
	seenAskStatement       = `select true from public.asks a where a.id = $1 and $2::jsonb is not null`
	seenIssueStatement     = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	unseenThreadsStatement = `select named.id::text from unnest($1::uuid[]) named(id)
		where $2::jsonb is not null and not (` + threadRootExists("named.id") + `)`
)

type seenResolver func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

func seenAsk(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	return readAskSeen(ctx, q, r.PathValue("id"), viewer)
}

func seenThread(ctx context.Context, q queryer, r *http.Request, _ model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, threadExistsStatement, r.PathValue("id")), "the thread "+r.PathValue("id"))
}

func seenSearchRecord(ctx context.Context, q queryer, r *http.Request, _ model.Viewer) (bool, bool, error) {
	if _, valid := postgresUUID(r.PathValue("id")); !valid {
		return false, false, nil
	}
	return scanSeen(q.QueryRow(ctx, `select true from public.search_records where id = $1`, r.PathValue("id")), "the search record "+r.PathValue("id"))
}

func seenMarkTarget(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	switch r.PathValue("kind") {
	case "ask":
		return seenAsk(ctx, q, r, viewer)
	case "thread":
		return seenThread(ctx, q, r, viewer)
	case "message":
		return scanSeen(q.QueryRow(ctx, sightMessageStatement, r.PathValue("id"), access.VisibilityArgument(viewer)), "the message "+r.PathValue("id"))
	default:
		return true, true, nil
	}
}

func seenIssue(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		found, sees, err = scanSeen(q.QueryRow(ctx, seenIssueStatement, r.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+r.PathValue("key"))
		return err
	})
	return found, sees, err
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

func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (seenResolver, http.HandlerFunc) {
	switch {
	case route.Method == http.MethodPost && holdsSegments(route.Pattern, "/search-records/{id}/opened-hits"):
		return seenSearchRecord, s.missingSeenTargetAnswer(route, handler)
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return seenIssue, s.missingSeenIssueAnswer(route)
	case route.IDs != nil && route.IDs.Kind == "ask":
		return seenAsk, s.missingSeenTargetAnswer(route, handler)
	case holdsSegments(route.Pattern, "/me/threads/{id}"):
		return seenThread, s.missingSeenTargetAnswer(route, handler)
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return seenMarkTarget, s.missingSeenTargetAnswer(route, handler)
	}
	return nil, nil
}

func (s *server) missingSeenIssueAnswer(route apiRoute) http.HandlerFunc {
	missing := func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
	}
	held := s.withinProjectScope(route, missing)
	held = s.withinSessionScope(route, held)
	held = s.writeNeedsASignedInPerson(route, held)
	held = s.refuseChangedLogin(held)
	return func(w http.ResponseWriter, r *http.Request) {
		held(w, markPathKeyHidden(r))
	}
}

func (s *server) missingSeenTargetAnswer(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	missing := missingAskAnswer(route)
	if route.Method == http.MethodPost && holdsSegments(route.Pattern, "/search-records/{id}/opened-hits") {
		missing = func(w http.ResponseWriter, r *http.Request) {
			if _, valid := postgresUUID(r.PathValue("id")); !valid {
				writeError(w, r, apicode.SearchRecordNotFound, "no search record has this id, which is no uuid")
				return
			}
			s.writeHandlerError(w, r, searchRecordNotFound(r.PathValue("id")))
		}
	}
	if holdsSegments(route.Pattern, "/marks/{kind}/{id}") {
		other := missing
		missing = func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("kind") == "message" {
				s.requireMessageV2(w, r, r.PathValue("id"))
				return
			}
			other(w, r)
		}
	}
	if route.Method == http.MethodGet {
		return markedByID(handler, missing)
	}
	held := s.withinProjectScope(route, missing)
	held = s.withinSessionScope(route, held)
	held = s.writeNeedsASignedInPerson(route, held)
	held = s.refuseChangedLogin(held)
	return markedByID(held, missing)
}

func (s *server) heldByTheHiddenTargetCheck(route apiRoute) bool {
	seen, _ := s.seenTargetOf(route, nil)
	return seen != nil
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

func missingAskAnswer(route apiRoute) http.HandlerFunc {
	switch {
	case route.IDs != nil && route.IDs.NoNotFound, holdsSegments(route.Pattern, "/me/threads/{id}"):
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return func(w http.ResponseWriter, r *http.Request) {
			missing := askNotFoundV2(r.PathValue("id"))
			if r.PathValue("kind") == "thread" {
				missing = threadNotFoundV2(r.PathValue("id"))
			}
			writeError(w, r, missing.code, missing.message)
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		message := route.IDs.NotFoundMessage
		if message == "" {
			switch {
			case route.Version == apiV2 || holdsSegments(route.Pattern, "/asks/{id}/rewrites") ||
				holdsSegments(route.Pattern, "/asks/{id}/instructed-rewrites"):
				message = askNotFoundV2(r.PathValue("id")).message
			case holdsSegments(route.Pattern, "/me/asks/{id}/snooze"), holdsSegments(route.Pattern, "/asks/{id}/agreement"):
				message = "no ask " + r.PathValue("id")
			default:
				message = "not found"
			}
		}
		writeError(w, r, route.IDs.NotFound, message)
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

func (s *server) markHiddenTargets(r *http.Request, documents, threads []string) (*http.Request, error) {
	if len(documents) == 0 && len(threads) == 0 {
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
	hiddenThreads, err := s.unseenThreads(r.Context(), threads)
	if err != nil {
		return r, err
	}
	if len(hiddenDocuments) == 0 && len(hiddenThreads) == 0 {
		return r, nil
	}
	return markHidden(r, slices.Concat(slices.Sorted(maps.Keys(hiddenDocuments)), hiddenThreads), nil), nil
}

func (s *server) unseenThreads(ctx context.Context, threads []string) ([]string, error) {
	if len(threads) == 0 {
		return nil, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewerSeesEveryRow(viewer) {
		return nil, err
	}
	rows, err := s.deps.Store.Pool.Query(asof.WithoutCut(ctx), unseenThreadsStatement, threads, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which threads a request names its caller does not see: %w", err)
	}
	unseen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which threads a request names its caller does not see: %w", err)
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

func hidesPathTarget(r *http.Request) bool {
	return hidesID(r.Context(), r.PathValue("id")) || hidesIssue(r.Context(), r.PathValue("key"))
}
