package search

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.WebPage}, Method: http.MethodPatch, Pattern: "/search-records/{id}"},
		Sight:    routing.SightFiltered, OnRequestPool: true, OwnerRules: []ownerrule.Rule{OwnerLocksOwnSearchRecord},
		Description: "Record a hit the caller opened from one of its own searches, the search whose answer carried " +
			"search_id {id}: kind and id name the hit as the answer named it, and rank is its 1-based place in the " +
			"answer's results plus the answer's offset, not its place on screen. Answers 201 the stored hit, one row " +
			"for each request it takes; the command bar sends one for each result a person opens. 404 " +
			"SEARCH_RECORD_NOT_FOUND for an id no search record has, which the id of a search whose record is not " +
			"stored yet gets too: a search stores its record once it has answered, so a hit opened at once may be sent " +
			"again a moment later, under a new Idempotency-Key. The same 404, with the same message, answers an id " +
			"of a record that the list of search records does not hold for the caller, its own search among them where " +
			"it named a project, or read an issue key directly, that the caller may not see now; a search with no project " +
			"filter, neither " +
			"project nor number_project, is taken as listed when the caller is the session that made it, the person " +
			"who made it at their own sign-in, or the personal token or service account that made it, since its maker " +
			"has seen its answer already, and a search that read an issue key directly still has to name only projects " +
			"the caller sees; a " +
			"record does not say which personal token made it, so another personal token of the same person is taken " +
			"as its maker too. " +
			"403 SEARCH_RECORD_NOT_YOURS for a listed " +
			"search another caller made, and 409 OPENED_HIT_NOT_AT_RANK for a hit the search's record does not hold at that rank, " +
			"and with the same message for one it holds there that the caller may not see now: an item this " +
			"credential may not read, or one gone since the search; each refusal stores nothing." +
			" Send {kind, id, rank} for a hit in the caller's own search, with its search_id in the path. rank is " +
			"the hit's 1-based position in results plus offset. The response is 201 with {search_id, rank, kind, " +
			"id, opened_at}. A hit belongs to the caller's search, not to a project. A project-scoped credential " +
			"can report, from its own searches, the hits it may read.",
		Handler:     (&Server{Server: s}).createSearchOpenedHit,
		GoingExempt: "the command bar's own report of a hit a person opened from a search's answer",
		Resource:    "opened-hits", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: searchOpenedHitInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: searchOpenedHit{}},
		Scope: routing.ScopeSession,
		IDs:   &routing.IDRoute{Reason: "a search record id: the search_id one search's answer carried"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.SearchRecordMissing, Code: apicode.SearchRecordNotFound},
			{Condition: apicode.SearchRecordOfAnotherCaller, Code: apicode.SearchRecordNotYours},
			{Condition: apicode.OpenedHitNotAtItsRank, Code: apicode.OpenedHitNotAtRank},
		},
	}
})
