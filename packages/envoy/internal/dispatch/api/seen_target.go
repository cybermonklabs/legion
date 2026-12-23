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
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// withinSeenTarget holds a request for the ask, or for a comment's create the issue, that its path
// names to what its caller sees, the rule withinSeenDocument holds a document to: one its caller
// does not see answers exactly as one that does not exist - the status, every byte of the body and
// every header - and a write to it changes nothing. Whether the caller sees it is the access
// package's rule of that row. When the path names a stored conversation ask, it checks the
// file's session parties without requiring access to the file. The request reaches the
// route's layers and handler marked with what its path names (seenTargetOf), and every read of it
// by that name answers as a name no row has (hidesID, hidesIssue). So every refusal before that read,
// of the credential, the body or the input, is the one a missing name gets, and the 404 is the
// missing name's own, by construction. TestARequestForAPrivateProjectsAskAnswersAsAMissingOne walks
// every route it holds.
//
// It sits just inside the prefix layer, so the name it resolves is the whole one the handler reads,
// and outside every other layer, so the approve-only gate's read and the project check see the mark
// too. It reads the caller's viewer first (requestViewer, once for the request), and nothing more
// for a viewer that sees every row (viewerSeesEveryRow). A credential that does not resolve, a name
// no row holds and a row the caller sees pass unmarked, to be answered as they were. A caller whose
// viewer read fails is refused as the sight gate refuses it (viewerReadRefusal): one that carries
// no credential 401 NO_IDENTITY, any other failure as it is. The row is read as it stands now
// (asof.WithoutCut), whatever cut the request reads at, since nothing moves an ask or an issue
// between projects, and a failed read of it is a 500.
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
		found, sees, err := seen(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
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

// viewerSeesEveryRow reports whether viewer sees every row without a statement reading one: the
// server's own viewer, and an open viewer of a deployment that holds no private project (R9).
func viewerSeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

// Keep each statement in a named variable so the module's static guards read its text.
var (
	seenAskStatement             = `select ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from public.asks a where a.id = $1`
	seenConversationAskStatement = `select case when ` + access.OpenClause("$2") + ` then ` +
		inboxsql.InboxAskVisibleByLookup("$2") + ` else coalesce((
			select ` + access.ConversationAskPartyClause("file.session_id", "$2") + `
			from public.artifacts file
			where a.issue_key is null and file.id = a.artifact_id and file.session_id is not null
		), ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + `) end
		from public.asks a left join public.issues i on i.key = a.issue_key
		where a.id = $1`
	// seenIssueStatement is whether the viewer sees the issue $1 names, and no row for a key no
	// issue has.
	seenIssueStatement = `select ` + access.IssueProjectClause("i.key", "$2") + ` from public.issues i where i.key = $1`
	// unseenAsksStatement is each of the asks $1 names that the viewer does not see.
	unseenAsksStatement = `select a.id::text from public.asks a where a.id = any($1::uuid[]) and not ` +
		access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2")
)

// seenResolver reads whether viewer sees what r's path names: found is false for a name no row
// holds, and for a path value Postgres reads as no id (unaddressed).
type seenResolver func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

// seenAsk reads whether the viewer sees the ask named by the route.
func seenAsk(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	return readAskSeen(ctx, q, r.PathValue("id"), viewer)
}

// seenConversationAsk is for reads and the viewer's own marks, not writes of the ask.
func seenConversationAsk(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	id := r.PathValue("id")
	return scanSeen(q.QueryRow(ctx, seenConversationAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

// seenMarkedAsk reads whether viewer sees the ask a mark's path names, as an ask or as its thread
// and finds nothing for a mark of any other kind.
func seenMarkedAsk(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	if kind := r.PathValue("kind"); kind != "ask" && kind != "thread" {
		return false, false, nil
	}
	return seenConversationAsk(ctx, q, r, viewer)
}

// seenIssue reads whether viewer sees the issue r's path {key} names (seenIssueStatement).
func seenIssue(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, seenIssueStatement, r.PathValue("key"), access.VisibilityArgument(viewer)), "the issue "+r.PathValue("key"))
}

// readAskSeen checks the ordinary owner rule for writes and for asks named in the body.
// It reports no row for an unknown or invalid UUID.
func readAskSeen(ctx context.Context, q queryer, id string, viewer model.Viewer) (bool, bool, error) {
	return scanSeen(q.QueryRow(ctx, seenAskStatement, id, access.VisibilityArgument(viewer)), "the ask "+id)
}

// scanSeen reads one row's answer of whether its viewer sees what, and no row as nothing found.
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

// seenTargetOf is the resolver of whether a caller sees what route's path names, which
// withinSeenTarget holds it to, and what the route answers a request for one its caller does not
// see; nil for a route it does not hold. An ask its path names by the {id} - of a route whose {id}
// is an ask's (idRoute.Kind), of a mark of an ask or of its thread, and of a thread's read mark,
// whose {id} is a thread's root and so an ask's where it names an ask - is marked by its id
// (markedByID). An issue the {key} of a comment's create names is marked by its key
// (markPathKeyHidden), and the comment write's reads of the issue answer it as a key no issue has
// (issueStatus, requireIssueV2). It is the one check of that row for every caller: on a sightPath
// route the sight gate reads no second one (holdToSightClass), and the project check refuses a
// project-scoped token's write to a row this marked (hidesPathTarget).
func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (seenResolver, http.HandlerFunc) {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return seenIssue, func(w http.ResponseWriter, r *http.Request) { handler(w, markPathKeyHidden(r)) }
	case route.Method == http.MethodGet && (route.Pattern == "/api/v1/asks/{id}" ||
		route.Pattern == "/api/v2/asks/{id}" || route.Pattern == "/api/v1/asks/{id}/followers"),
		route.Method == http.MethodPut && holdsSegments(route.Pattern, "/me/threads/{id}"):
		return seenConversationAsk, markedByID(handler, missingAskAnswer(route))
	case route.IDs != nil && route.IDs.Kind == "ask":
		return seenAsk, markedByID(handler, missingAskAnswer(route))
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return seenMarkedAsk, markedByID(handler, missingAskAnswer(route))
	}
	return nil, nil
}

// heldByTheHiddenTargetCheck reports whether withinSeenTarget holds route (seenTargetOf), the one
// check of the row its path names, which the sight gate then reads no second check of.
func (s *server) heldByTheHiddenTargetCheck(route apiRoute) bool {
	seen, _ := s.seenTargetOf(route, nil)
	return seen != nil
}

// markedByID is handler handed a request marked with the id its path's {id} names (markPathIDHidden),
// for a route whose handler reads that object by its id: the hidden answer of withinSeenTarget and
// withinSeenDocument. A path {id} the mark cannot read as a uuid, which no resolver finds an object
// under today, gets missing, the route's answer of an object that does not exist, rather than the
// handler, so the check fails closed: a mark that named no id would hide nothing from the handler's
// read by id.
func markedByID(handler, missing http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if marked, ok := markPathIDHidden(r); ok {
			handler(w, marked)
			return
		}
		missing(w, r)
	}
}

// missingAskAnswer writes what route answers an ask that does not exist, from its declaration: 204
// where it answers no 404 for an id it does not hold (idRoute.NoNotFound) and on a thread's read
// mark, which writes nothing for a thread its caller holds no row of; a mark's 404 of its kind,
// ASK_NOT_FOUND or THREAD_NOT_FOUND; and every other route's declared 404 (idRoute.NotFound). Its
// words are the /api/v2 ask read's (askNotFoundV2).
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

// hiddenKey is the request-context key of what a request names that its caller does not see
// (hiddenNames).
type hiddenKey struct{}

// hiddenNames is what a request names that its caller does not see, as the check that read it
// marked it: ids, the asks and documents it names by id, each in canonical form (postgresUUID),
// and issues, the issues it names by key, as written. A read of one of them by that name answers it
// as a name no row has (hidesID, hidesIssue).
type hiddenNames struct {
	ids, issues []string
}

// markHidden is r marked with ids, each in canonical form, and issues, beside what r is marked with
// already.
func markHidden(r *http.Request, ids, issues []string) *http.Request {
	held, _ := r.Context().Value(hiddenKey{}).(hiddenNames)
	return r.WithContext(context.WithValue(r.Context(), hiddenKey{}, hiddenNames{
		ids: slices.Concat(held.ids, ids), issues: slices.Concat(held.issues, issues),
	}))
}

// markPathIDHidden is r marked with the id its path's {id} names, in canonical form
// (postgresUUID), as the handler's read by id parses it, and false, with r as it was, for an {id}
// postgresUUID does not read as a uuid.
func markPathIDHidden(r *http.Request) (*http.Request, bool) {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		return r, false
	}
	return markHidden(r, []string{id}, nil), true
}

// markPathKeyHidden is r marked with the issue its path's {key} names, as written: the key the
// handler reads the issue by.
func markPathKeyHidden(r *http.Request) *http.Request {
	return markHidden(r, nil, []string{r.PathValue("key")})
}

// markHiddenTargets is r marked with those of documents and asks, each an id in canonical form,
// that r's caller does not see, for a request that names them in its body: a read of one of them
// by its id then answers it as an id no row has. A document is hidden where it belongs to a
// project the caller does not read now (hiddenFromCaller, documentProjectsByID), and an ask where
// the access package's rule of an ask refuses the caller (unseenAsks). The caller is r's credential
// as optionalActor resolves it, and its projects are read once for the request
// (requestWithViewer). Each read names its statement as a constant, so the keyed-write guard reads
// it (TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks).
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

// unseenAsks is each of asks, each an id in canonical form, that the viewer ctx carries
// (requestViewer) does not see (unseenAsksStatement), read as the asks stand now
// (asof.WithoutCut); none for a viewer that sees every row, which reads nothing.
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

// hidesID answers whether ctx carries a mark on the ask or document id names, in any spelling
// Postgres reads as a uuid: whether the request it belongs to names that object and its caller does
// not see it.
func hidesID(ctx context.Context, id string) bool {
	held, marked := ctx.Value(hiddenKey{}).(hiddenNames)
	if !marked || len(held.ids) == 0 {
		return false
	}
	canonical, ok := postgresUUID(id)
	return ok && slices.Contains(held.ids, canonical)
}

// hidesIssue answers whether ctx carries a mark on the issue key names: whether the request it
// belongs to names that issue and its caller does not see it.
func hidesIssue(ctx context.Context, key string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return slices.Contains(held.issues, key)
}

// hidesPathTarget answers whether r carries a mark on what its path names by its {id} or its {key}
// (withinSeenTarget).
func hidesPathTarget(r *http.Request) bool {
	return hidesID(r.Context(), r.PathValue("id")) || hidesIssue(r.Context(), r.PathValue("key"))
}
