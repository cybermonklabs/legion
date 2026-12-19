package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// withinSeenTarget holds a request for the ask, or for a comment's create the issue, that its path
// names to the projects its caller reads, the rule withinSeenDocument holds a document to: one of
// a project the caller does not read now answers exactly as one that does not exist - the status,
// every byte of the body and every header - and a write to it changes nothing. The request reaches
// the route's layers and handler as before, marked with what its path names (seenTargetOf), and
// every read of it by that name answers it as a name no row has (hidesID, hidesIssue). So every
// refusal a layer or a handler makes before that read, of the credential, the body or the input,
// is the one a missing name gets, and the 404 is the missing name's own, by construction.
// TestARequestForAPrivateProjectsAskAnswersAsAMissingOne walks every route it holds.
//
// It sits just inside the prefix layer, so the name it resolves is the whole one the handler reads,
// and outside every other layer, so the approve-only gate's read and the project check see the mark
// too. A credential that does not resolve, a name that resolves to no project, and a project the
// caller reads pass unmarked, to be answered as they were. A read of a past cut answers what the
// caller reads now (projectHiddenFrom), and a failed read is a 500.
func (s *server) withinSeenTarget(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	resolve, hidden := s.seenTargetOf(route, handler)
	if resolve == nil {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		r = s.withResolvedCaller(r)
		caller, _, err := s.optionalActor(r)
		if err != nil {
			handler(w, r)
			return
		}
		r, hides, err := s.projectHiddenFrom(r, caller, resolve)
		switch {
		case err != nil:
			s.writeHandlerError(w, r, err)
		case hides:
			hidden(w, r)
		default:
			handler(w, r)
		}
	}
}

// seenTargetOf is the resolver of what route's path names that withinSeenTarget holds to its
// project, and what the route answers a request for one its caller does not read; nil for a route
// it does not hold. An ask its path names by the {id} - of a route whose {id} is an ask's
// (idRoute.Kind), of a mark of an ask or of its thread, and of a thread's read mark, whose {id} is
// a thread's root and so an ask's where it names an ask (projectOfAsk resolves no comment and no
// message) - is marked by its id (markedByID). An issue the {key} of a comment's create names is
// marked by its key (markPathKeyHidden), and the comment write's reads of the issue answer it as a
// key no issue has (issueStatus, requireIssueV2).
func (s *server) seenTargetOf(route apiRoute, handler http.HandlerFunc) (projectResolver, http.HandlerFunc) {
	switch {
	case route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments"):
		return s.projectOfIssue, func(w http.ResponseWriter, r *http.Request) { handler(w, markPathKeyHidden(r)) }
	case route.IDs != nil && route.IDs.Kind == "ask", holdsSegments(route.Pattern, "/me/threads/{id}"):
		return s.projectOfAsk, markedByID(handler, missingAskAnswer(route))
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return s.projectOfMarkedAsk, markedByID(handler, missingAskAnswer(route))
	}
	return nil, nil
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

// hiddenKey is the request-context key of what a request names that its caller does not read now
// (hiddenNames).
type hiddenKey struct{}

// hiddenNames is what a request names whose project its caller does not read now, as the check
// that read it marked it: ids, the asks and documents it names by id, each in canonical form
// (postgresUUID), and issues, the issues it names by key, as written. A read of one of them by that
// name answers it as a name no row has (hidesID, hidesIssue).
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
// that belong to a project r's caller does not read now (hiddenFromCaller, documentProjectsByID
// and askProjectsByID), for a request that names them in its body: a read of one of them by its id
// then answers it as an id no row has. The caller is r's credential as optionalActor resolves it,
// and its projects are read once for the request (requestWithViewer), only where one of the ids
// belongs to a project. Each read names its statement as a constant, so the keyed-write guard
// reads it (TestEveryKeyedWriteCommitsInsideATransactionTheMarkHooks).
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
	hiddenAsks, err := s.hiddenFromCaller(r.Context(), askProjectsByID, asks)
	if err != nil {
		return r, err
	}
	if len(hiddenDocuments) == 0 && len(hiddenAsks) == 0 {
		return r, nil
	}
	return markHidden(r, slices.Concat(slices.Sorted(maps.Keys(hiddenDocuments)), slices.Sorted(maps.Keys(hiddenAsks))), nil), nil
}

// hidesID answers whether ctx carries a mark on the ask or document id names, in any spelling
// Postgres reads as a uuid: whether the request it belongs to names that object and its caller does
// not read the object's project.
func hidesID(ctx context.Context, id string) bool {
	held, marked := ctx.Value(hiddenKey{}).(hiddenNames)
	if !marked || len(held.ids) == 0 {
		return false
	}
	canonical, ok := postgresUUID(id)
	return ok && slices.Contains(held.ids, canonical)
}

// hidesIssue answers whether ctx carries a mark on the issue key names: whether the request it
// belongs to names that issue and its caller does not read the issue's project.
func hidesIssue(ctx context.Context, key string) bool {
	held, _ := ctx.Value(hiddenKey{}).(hiddenNames)
	return slices.Contains(held.issues, key)
}

// hidesPathTarget answers whether r carries a mark on what its path names by its {id} or its {key}
// (withinSeenTarget).
func hidesPathTarget(r *http.Request) bool {
	return hidesID(r.Context(), r.PathValue("id")) || hidesIssue(r.Context(), r.PathValue("key"))
}
