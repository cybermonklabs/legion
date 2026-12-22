package api

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Auth names who may call a route. It describes the check the handler performs; the
// handler stays the enforcement point.
type Auth string

const (
	// AuthPublic needs no credential.
	AuthPublic Auth = "public"
	// AuthAny accepts any authenticated caller: a browser cookie or a bearer token. What such a
	// caller may do there is the route's own scopes' to decide (routeDecl.OAuthScopes), which a
	// person's credential holds and a credential the deployment configured holds none of.
	AuthAny Auth = "any"
	// AuthBearer accepts a bearer token only.
	AuthBearer Auth = "bearer"
)

// WriteScope is what a mutating route's write belongs to, which is what lets one check decide a
// caller whose credential names one project (project_scope.go). Unlike Auth, which
// describes a check its handler makes, this is the enforcement point itself: register wraps
// every mutating route in it.
type WriteScope string

const (
	// ScopeProject is a write to an object that belongs to one project: the issue-key rows, the
	// project-key rows, the artifact-id rows, the ask-id rows, the comment-id rows, and the
	// message rows that carry an issue. A caller whose credential names one project may write
	// such an object of any project. The one exception is a private project it does not name
	// (access.CredentialCovers). A target that resolves to no project or to nothing is refused.
	ScopeProject WriteScope = "project"
	// ScopeSession is a write that belongs to the calling session rather than to any project:
	// an agent conversation's own artifact, messages and stream frames, the two routes a
	// session answers its own delivery on, the caller-private `me` rows, and the hit a caller
	// opened from its own search. There is no project to compare, and each row is held to its
	// caller another way, each one read:
	//
	//   - The rows whose path names a session — the `agents/{session_id}` writes and
	//     `PUT /api/v1/me/agents/{session_id}/state` — are held to it by withinSessionScope,
	//     which refuses a credential that proved another session (project_scope.go). Only a
	//     broker-issued token proves one; `POST /api/v1/agents/{session_id}/messages` and
	//     `POST /api/v2/agents/{session_id}/messages`, the stream publish and the `me` state row
	//     need the `person` scope besides, since a person writing to a session is writing to
	//     someone else's conversation by design, and that scope is what lets their own
	//     credential past the session check (withinSessionScope).
	//   - `POST /api/v1/messages/{id}/deliveries/{attempt}/accept` and
	//     `POST /api/v1/messages/{id}/reply`, and their /api/v2 routes
	//     `PUT /api/v2/messages/{id}/deliveries/{attempt}/state` and
	//     `POST /api/v2/messages/{id}/replies`, take the session from the caller's own credential
	//     or `actor` and refuse an attempt that is not that session's, `403 ACCEPT_FORBIDDEN`
	//     and `403 REPLY_FORBIDDEN`.
	//   - The `me` token rows name no session at all: they are the calling person's, read and
	//     written by a credential holding the `person` scope and keyed on that person.
	//   - `POST /api/v1/search-records/{id}/opened-hits` and its /api/v2 path name a search,
	//     which may span every project and whose record names none, and refuse a search whose
	//     record names another caller than the one reporting the hit, `403 SEARCH_RECORD_NOT_YOURS`
	//     (search_opened_hits.go).
	ScopeSession WriteScope = "session"
	// ScopeDeployment is a write that belongs to the deployment rather than to any project: a
	// credential that names one project may not create another or change a deployment-wide
	// setting, so a project-scoped caller is refused these by name.
	ScopeDeployment WriteScope = "deployment"
	// ScopeProjectInBody is a write that belongs to one project the request's body names rather
	// than its path: the issue create, whose project comes from the body, and the question of an
	// answer run. There is no object to resolve before the handler runs. So createIssueFrom, the
	// create both versions make, and createGoingRequestFrom each read that project's visibility and
	// ask access.CredentialCovers once they have read that project. Each answers a private project
	// that the credential does not name, and a project that does not exist, with one answer at that
	// one step: createIssueFrom 404 NOT_FOUND, and createGoingRequestFrom 404 PROJECT_NOT_FOUND.
	// The delivery rank of issues of any projects (POST /api/v1/delivery-rank) is a read whose
	// body names those issues, so there is no path object to resolve.
	// withinProjectScope passes the row through by this class rather than by a name it compares.
	ScopeProjectInBody WriteScope = "project-in-body"
	// ScopeNoWrite is a row that writes nothing and reads no row: its answer is computed from
	// its own body alone. There is no object whose project could be resolved and no session the
	// answer belongs to, so the project check passes it through (withinProjectScope) and this
	// class is what says the row was decided rather than forgotten. POST
	// /api/v1/projects/{key}/related writes nothing either and is scopeProject, because it
	// reads the project its path names; this class is for a row that reads nothing at all.
	ScopeNoWrite WriteScope = "no-write"
)

// IDRoute is what the id wildcards of one route's pattern name, which is what the prefix layer
// reads before the scope checks and the handler see those values (resolveIDPrefixes).
//
// Kind is the kind the pattern's {id} names — ask, comment, message or artifact, as
// refs.ResolvePrefix reads a kind — and WithinIssue whether a prefix of it is looked for among
// the items of the issue the pattern's {key} names rather than among every item of that kind.
// Blocks is whether the pattern's {block_id} is a block of the document its {id} names, matched
// among that document's blocks once the {id} itself is resolved.
//
// NotFound is the code of the 404 this route already answers for a whole id of its kind that
// names no item, which is the answer a prefix that names none gets too: a short id resolves
// wherever a whole one does, so it fails where a whole one fails. It is read from the route
// rather than assumed, and the routes disagree — a document's read answers ARTIFACT_NOT_FOUND,
// a comment's thread NOT_FOUND and a comment's delivery COMMENT_NOT_FOUND — so it is written
// per route and not per kind. BlockNotFound is the same for the {block_id}. NoNotFound marks the
// route that answers no 404 at all for an id it does not hold, which names no NotFound: a prefix
// that names nothing is left as written there, and the route answers what it always answers. Only
// DELETE /api/v1/me/asks/{id}/snooze is one: un-snoozing a row nobody snoozed is the state the
// caller asked for, and it answers 204 whatever ask the id names. NotFoundMessage is the words of
// that 404 where the route answers words of its own rather than the ones that name the prefix:
// only the by-id text read has them, the words that say a browser's saved edits are kept
// (textNotFoundMessage), which its handler answers a whole id with too, a document of a project
// the caller does not read among them (loadArtifactRowByID).
//
// Reason is why a route looks up no prefix, written exactly where Kind is empty and Blocks is
// false: an id of a kind refs.ResolvePrefix does not read, so nothing is looked for and the
// handler makes of the value what it always made of it. Such a route is wrapped all the same,
// because its {id} is still rewritten to the canonical spelling where it is a whole uuid
// written another of uuid.Parse's ways, as it is on every route that takes an id
// (canonicalizeUUIDPath).
type IDRoute struct {
	Kind            string
	WithinIssue     bool
	Blocks          bool
	NotFound        apicode.Code
	NotFoundMessage string
	NoNotFound      bool
	BlockNotFound   apicode.Code
	Reason          string
}

// resolves reports whether route looks a prefix up at all, which is what makes Reason required.
// It does not decide the wrapping: register wraps every route that states an ID, since one that
// resolves nothing still has its {id} canonicalized there (resolveIDPrefixes).
func resolves(route IDRoute) bool { return route.Kind != "" || route.Blocks }

// hasIDWildcard reports whether a pattern carries an id the prefix layer could resolve.
func hasIDWildcard(pattern string) bool {
	return strings.Contains(pattern, "{id}") || strings.Contains(pattern, "{block_id}")
}

// undecidedIDRoutes names every route whose ID leaves its id undecided: a route whose pattern
// carries an id wildcard and that states no ID, one that resolves nothing and gives no reason,
// one that names a kind and a reason at once, one that resolves an id or a block without saying
// what 404 that route answers for one it does not hold, one that says it answers no 404 for an id
// it does not hold and names one anyway, one that resolves nothing and names such an answer
// anyway, and one that states an ID for a pattern that carries no id. A route file states its ID
// in its declaration (routeDecl.ID) and a routeRow in its IDs column; both reach the mounted
// route's IDs, so a v2 route whose column is missing refuses to mount (register) where a v1
// route's missing ID does.
func undecidedIDRoutes(routes []apiRoute) []string {
	var undecided []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		entry := route.IDs
		// A route file's declaration states its ID, and a routeRow states it in its IDs column.
		source := "its ID"
		if route.columns {
			source = "its IDs column"
		}
		if !hasIDWildcard(route.Pattern) {
			if entry != nil {
				undecided = append(undecided, name+": "+source+" says what an id names there, and its pattern carries no id")
			}
			continue
		}
		switch {
		case entry == nil && route.columns:
			undecided = append(undecided, name+": its IDs column says neither what its id names nor why no prefix is resolved there")
		case entry == nil:
			undecided = append(undecided, name+": it states no ID, which says neither what its id names nor why no prefix is resolved there")
		case resolves(*entry) && entry.Reason != "":
			undecided = append(undecided, name+": "+source+" names a kind to resolve and a reason not to")
		case !resolves(*entry) && strings.TrimSpace(entry.Reason) == "":
			undecided = append(undecided, name+": "+source+" resolves no prefix there and gives no reason")
		case entry.Kind != "" && entry.NotFound.IsZero() && !entry.NoNotFound:
			undecided = append(undecided, name+": "+source+" resolves an id there and does not say what 404 the route answers for one it does not hold")
		case entry.NoNotFound && !entry.NotFound.IsZero():
			undecided = append(undecided, name+": "+source+" says the route answers no 404 for an id it does not hold and names one anyway")
		case entry.Blocks && entry.BlockNotFound.IsZero():
			undecided = append(undecided, name+": "+source+" resolves a block id there and does not say what 404 the route answers for one the document does not hold")
		case !resolves(*entry) && (!entry.NotFound.IsZero() || !entry.BlockNotFound.IsZero() || entry.NoNotFound):
			undecided = append(undecided, name+": "+source+" resolves nothing there and names a not-found answer anyway")
		}
	}
	sort.Strings(undecided)
	return slices.Compact(undecided)
}

// Scopes is the OAuth scopes one route needs of the credential that calls it, every one
// of which that credential must hold (gateRouteScopes). An empty set is a route any authenticated
// caller may reach.
type Scopes []string

// v2PersonScope and v2SettlesScope are the OAuth scope sets /api/v2 row files share: person for
// routes acting as the caller's person, and person plus approve for routes that settle what a
// person settles.
var (
	v2PersonScope  = routeScopeSet{model.ScopePerson}
	v2SettlesScope = routeScopeSet{model.ScopePerson, model.ScopeApprove}
)

// routeDecl is one route as the file that declares it states it. A route is one operation file in
// its module's operation package and one binding in its module's handler package; its policy
// comes from the operation or the module's defaults, and its entries go in the module's own test
// files. A route still in this package keeps its route file here until its module moves: a file of
// its own, route_<path>+<method>.go, named by the rule that the code-rule analyzer routefiles
// holds, and that file holds one declaration, `var _ = declareRoute(routeDecl{...})` for /api/v1
// or `var _ = declareRow(func(s *server) routeRow { ... })` for /api/v2 (for both, in a row file
// that states OfINFRA979: true), whose fields are every fact Dispatch knows of the route: two
// changes that add different routes touch no file in common.
// routeDecl is a /api/v1 route as /api/v2 began, or one another pull request merged into main
// before /api/v2 merged, each naming the /api/v2 route that answers it (Successor) but a test
// hook, whose successor is its own /api/v2/_test path (testHookRoutes), and a route a merge on
// main added after /api/v2's freeze, which testdata/v1-awaiting-v2-routes.txt holds: it names
// none until its /api/v2 route lands (Successor). A route added to this package is a routeRow in a
// row file route_api_v2_<path>+<method>.go holding one declareRow, never a routeDecl file (but a
// test hook, which is one) and never a mux.HandleFunc line (routes()).
type routeDecl struct {
	Method      string
	Pattern     string
	Auth        routeAuth
	Description string
	// Handler is the server's method that serves the route, as a method expression:
	// (*server).getIssue. routes() binds it to the server it builds the table for.
	Handler func(*server, http.ResponseWriter, *http.Request)

	VariesOnAsks bool

	// Successor is the /api/v2 route that answers this /api/v1 route, or that a client moves to
	// where this route is deleted when /api/v1 ends (successorIs, deletedFor): its Link header
	// names it (linkSuccessor), and the map tests hold every /api/v1 route to one. Every route
	// file but two kinds states one: a test hook's successor is its own /api/v2/_test path
	// (testHookRoutes), and a route a merge on main added after /api/v2's freeze names none until
	// its /api/v2 route lands, which testdata/v1-awaiting-v2-routes.txt holds it to, and its Link
	// names GET /api/v2. A route added here is served at /api/v1 alone, but a test hook, which is
	// served at its /api/v1 path and at its /api/v2/_test path (testHookRoutes): a route added for
	// both versions is a routeRow in a row file route_api_v2_<path>+<method>.go holding one
	// declareRow (routes()).
	Successor successor

	// TestHook is a route mounted only with Deps.TestHooksEnabled: a hook a test arms or reads,
	// which no deployment serves. What each hook does, and whether it acts on every process
	// serving the database or on the one its call lands on, is its own file's to say.
	TestHook bool

	// WriteClass is what a mutating route's write belongs to, which Register's project-scope
	// check reads (project_scope.go). Every route whose method is not GET states one and a GET
	// route states none: a mutating route with no class is one that check cannot decide, which
	// undecidableWrites names, TestEveryMutatingRouteIsClassed fails on and register refuses to
	// mount.
	WriteClass writeScope
	// ProjectOf is the object of the path whose project a scopeProject write belongs to, which
	// every scopeProject declaration names (undecidableWrites): the issue of /api/v1/issues/{key},
	// the project of /api/v1/projects/{key}, and the artifact, ask, comment, message or check
	// result of /api/v1/<kind>/{id}, each with anything under it.
	ProjectOf projectPath
	// SessionPath is the path value that names the one session a scopeSession write belongs to
	// (`session_id`), which withinSessionScope holds a credential that proved a session to; empty
	// where the path names none.
	SessionPath string

	// ID is what the {id} and {block_id} of a route whose pattern carries one name: the kind
	// whose prefix is resolved into it and the 404 that route answers for an id of that kind it
	// does not hold, or the reason it resolves none (idRoute). It is stated per route and not
	// per kind or per pattern, because two methods of one pattern can answer a missing row
	// differently: PUT /api/v1/me/asks/{id}/snooze answers 404 and DELETE answers 204. Every
	// route with an id wildcard states one and no other route does, which undecidedIDRoutes
	// holds each declaration to (TestEveryIDRouteIsNamed), so a route added later cannot
	// silently stop resolving prefixes.
	//
	// The ids this layer never sees are no part of it: an id a request's body carries
	// (reply_to, ask_id, in_reply_to) and the ?artifact= filters are in no path value, and the
	// resolver that rewrites a body's short ids as its text is indexed is their one reader
	// (refs.Reader).
	ID *idRoute

	// OAuthScopes is the set the route needs of the credential that calls it, which
	// gateRouteScopes enforces; GET /api/v1 and `envoy-dispatch routes` list it.
	//
	// The routes that name any are the routes Dispatch refused every bearer token on until
	// INFRA-1017, and two scopes decide them now: `person`, "this credential acts as its
	// person", which every one of them needs, and `approve`, the right to settle what a person
	// settles, which the routes that decide a credential, a sign-in, a review, a decision's
	// Keep or a token need as well. A person's browser holds both and `p0` besides, which no
	// route needs: a write that makes work P0 needs it, and the write itself checks it, since a
	// route's declaration names a route and not what a request writes. Such a write names a
	// priority of 0 on an issue whose own priority is not 0 (refuseP0WithoutScope or decidePatchP0),
	// moves an issue under another parent or clears its own priority so that it, or an issue under
	// it that takes its priority from it, goes to P0 (decidePatchP0), or files a new issue with
	// no priority under a parent that reads P0 from a session that is not that parent's architect
	// (refuseNewChildP0WithoutScope). Their personal tokens hold the set each token's row
	// names. A broker-issued token that acts for its person holds `person` alone
	// (brokerTokenActor), except three: an approve-only token, which holds `person` and `approve`
	// and may call the routes of the approve list and caller-introspection routes; a confirmed
	// box sign-in's token, which holds `person` and `approve` (brokerSignInApproveScopes) and is
	// refused 403 BROWSER_SIGN_IN_REQUIRED on the routes that create or approve a credential
	// (CreatesCredential, refuseLimitedToken); and a Dispatch sign-in's token, which holds the ones
	// of `person`, `p0` and `issue-create` its person approved; no other broker-issued token holds
	// `p0` or `issue-create`. The shared token, a pod's service-account token, a project-scoped
	// session's token and a broker-issued token that names a service and no person hold none of them.
	//
	// The scope `read` a read-only token holds is never one of these: a scope here is one the
	// caller must hold, and no person holds that one. The limited-token gate (refuseLimitedToken)
	// admits a read-only credential on the GET routes classed as reads (Read) and on
	// caller-introspection routes. The scope `results` is not an OAuthScopes value either: the
	// same gate admits a results token on routes that state ResultsScope or CallerIntrospection.
	//
	// A route that takes an id written short needs no scope of its own for it: the prefix layer
	// (resolveIDPrefixes, ID) runs inside this gate - register wraps the gate around it, so a
	// credential that holds none of the route's scopes is refused before any id is read, and
	// the one check a request meets ahead of the route's scopes is whether a read-only token may
	// call the route at all, or a results token may call it (refuseLimitedToken) - and it only
	// rewrites the path value, so a short id reaches exactly the scopes the whole id reaches, and
	// a route that needs none with a whole id needs none with a prefix.
	OAuthScopes routeScopeSet

	// Read is the read class of a GET route: what it writes when it serves a request, the note
	// that says so, and how it answers a read at a past time, its as_of kind (AsOf) with what it
	// answers at a cut (AtACut) (readEntry, read_classes.go). The limited-token gate
	// (refuseLimitedToken) admits a read-only credential on a readWritesNothing route or a
	// caller-introspection route. Every other route answers 403 READ_ONLY_TOKEN before anything
	// else the route does, so a route added later is closed to it until someone has read the
	// handler and classed it here. On a caller-introspection POST the token can reach the write
	// layers, where signInRequired returns false. Both sockets beside the table, GET /ws/live and
	// GET /ws/doc/{room}, refuse a read-only token the broker issued before the upgrade
	// (refuseLimitedToken): 403 AS_OF_TOKEN_NOT_SERVED for one that carries a cut, 403
	// READ_ONLY_TOKEN for any other. GET /ws/live answers a read-only personal token 403
	// READ_ONLY_TOKEN too, while GET /ws/doc/{room} answers one with no sign-in 401
	// DOC_SOCKET_CREDENTIAL_REFUSED, as it answers every personal token
	// (refuseDocumentSocketCredential).
	//
	// Every GET route states a class and a kind, and no other route states either: a write is not
	// a read whatever its handler does, and register refuses to mount a table that breaks either
	// rule (readClassRefusals). The class is not a scope, so the route index (GET /api/v1), the
	// OpenAPI document and the reference generated from it do not carry it. The
	// limited-token gate and the as_of gate read it (refuseLimitedToken, asOfGate), and routes()
	// writes what it says of as_of into the route's description (asOfDescription) as it builds the
	// table.
	Read readEntry

	// ResultsScope is a route a results token may call: a token the secrets broker minted from a
	// result entry for one CI run, which holds the scope results alone and names a person, one
	// project and the run (model.Credential.ResultsOnly). Every route that states neither
	// ResultsScope nor CallerIntrospection, and GET /ws/live and GET /ws/doc/{room} beside them,
	// answers such a token 403 RESULTS_ONLY_TOKEN before anything else the route does
	// (refuseLimitedToken), so a route added later stays closed to it until its declaration admits
	// it. It is no value of OAuthScopes: a scope there is one the caller must hold, and no person
	// holds results, so ResultsScope says what a credential that holds results alone may still call
	// rather than what a route requires; for the same reason the route index (GET /api/v1), the
	// OpenAPI document and the reference generated from it do not carry it.
	ResultsScope bool

	// CreatesCredential marks a route that a box sign-in with approve cannot call
	// (refuseLimitedToken). Lookup is included with the credential decisions it prepares.
	CreatesCredential bool

	// ApproveOnly is a route an approve-only token may call: the token the secrets broker mints
	// for a person's approve grant, binds to its own pod's key and spends through its proxy, never
	// released (model.Credential.ApproveOnly). It acts as its person with the scopes person and
	// approve (brokerApproveOnlyScopes). Every route that states neither ApproveOnly nor
	// CallerIntrospection, and GET /ws/live and GET /ws/doc/{room} beside them, answers it 403
	// APPROVE_ONLY_TOKEN before anything else the route does (refuseLimitedToken), so a route added
	// later stays closed to it until its declaration admits it.
	//
	// The routes that state it are the routes whose OAuthScopes name approve, the routes that
	// settle what a person settles, less two: the mint and the change of a personal token, since a
	// token they made or widened would be an approve credential written to the box the session
	// runs on, which is what the proxy exists to keep off it. The revoke of a personal token
	// states it. Beside them is the answer of an ask, which checks approve in its handler for an
	// approval request and refuses an approve-only token the answer of every other ask, 403
	// APPROVE_ONLY_TOKEN, once the ask's kind is read (ask_transitions.go). Like Read, it is no
	// scope: the route index and the OpenAPI document do not carry it, and only the
	// limited-token gate reads it.
	ApproveOnly bool
	// ApproveState is, on a route that states ApproveOnly and whose /api/v2 successor takes
	// several operations by the body's `state`, the one state of that successor that answers
	// this route, which is the state an approve-only token may send the successor
	// (applyApprovePolicy, gateApproveOnlyStates); empty on every other route.
	ApproveState string
	// ApproveApprovalAsks is, on the answer of an ask, that an approve-only token may answer an
	// approval request alone, on both versions (gateApproveOnlyAskAnswer).
	ApproveApprovalAsks bool

	// Delegation admits one text answer operation on this route and its Successor.
	// DelegationState holds a successor with several states to the one this operation names.
	Delegation      delegationWrite
	DelegationState string
	// DelegationRead admits a pure computation read, not a command or credential lookup.
	DelegationRead bool

	// Shape is what the route takes and answers, in the Go types the OpenAPI document is
	// reflected out of (routeShape, routes_shapes.go). Every route states one, which
	// shapelessRoutes holds the table to; the OpenAPI emitter is what reads it.
	Shape routeShape

	// HandlerKey names this route's handler where a module serves it in place of Handler: the
	// composition binds the key to that module's exported handler. Empty on every route whose
	// handler is the server's own method.
	HandlerKey HandlerKey

	// BodyLimit is the largest body the route reads and its answer to one byte past it, where that
	// is not a JSON body's (jsonBodyLimit): an upload's, a handoff write's or a round trip's.
	BodyLimit routeBodyLimit
	// Replay is how a repeat of the route's keyed write is answered where the write commits a
	// recovery point, built for the server that mounts the route (keyedReplay): a write that also
	// delivers to sessions, whose deliveries a repeat finishes, an upload, whose stored version a
	// repeat can read, and the status change, whose steps a repeat finishes. Nil for every other
	// route.
	Replay func(*server) keyedReplay
	// Resumes and RefuseKey describe a keyed write with individually committed steps: the status
	// change, whose refusals of a key name the steps it stored.
	Resumes   bool
	RefuseKey func(s *server, w http.ResponseWriter, r *http.Request, err error, recovery json.RawMessage)
	// Reread is how a repeat of a keyed write whose kept answer is one comment or one issue message
	// is answered (keyedReread): the post read again as it stands now, so an edit or a delete since
	// is in the answer. The creates are not among them: each commits a recovery point (Replay).
	Reread keyedReread
	// AnswerHoldsSecret is a route whose answer carries a credential, which an Idempotency-Key never
	// keeps (keyedWrites): request_keys would hold the plaintext for a day where the route's own
	// table holds only its hash.
	AnswerHoldsSecret bool

	// StatusChangeForm is a route whose refusals name what changed (addChangedToRefusals).
	StatusChangeForm bool
	// AnswersLatency is a read the keyword fill's pause times (Deps.AnswersLatency), from the
	// moment it enters the route's chain.
	AnswersLatency bool
	// RefusesClosedOwner is an upload the owner's closed state refuses before its body is spooled
	// (refuseUploadToAClosedIssue).
	RefusesClosedOwner bool
	// SeenTarget is what the route's path names that withinSeenTarget holds to what its caller
	// sees: the issue of a comment's create, an ask, a thread or a mark's ask.
	SeenTarget SeenTarget
	// DocumentOwner is whose documents the path looks a document up among by its slug or filename
	// (loadArtifactForRequest): an issue's under /api/v1/issues/{key}/artifacts/{slug}, a
	// project's under /api/v1/projects/{key}/artifacts/{slug}; zero for a route that looks up none.
	DocumentOwner documentOwnerKind
	// DocumentPath is the document the route's path names that withinSeenDocument holds to the
	// projects its caller reads.
	DocumentPath DocumentPath
	// AbsentFields are the members the route's answer at a past time can leave out, each a JSON
	// Pointer in which * stands for each member of an array, with its reason: every route of kind
	// answers (asOfAnswers) states its own, and the as_of layer writes them in
	// Dispatch-As-Of-Absent.
	AbsentFields []asof.AbsentField
	// Freshness and Deadline are the route's freshness and deadline classes.
	Freshness Freshness
	Deadline  Deadline
	// DecisionBlockExempt is why a keyed route whose request carries a person's prose leaves an ask
	// block in it unrefused, where its handler runs no blockBoundError(itemblocks.Check(...)); empty
	// on every other route. The code-rule analyzer decisionblock reads it, and reports it where the
	// route reaches the check after all.
	DecisionBlockExempt string
}

var routeDescriptionNumbers = message.NewPrinter(language.English)

// wholeDurationUnits refuses a duration that would be truncated in a route description.
func wholeDurationUnits(d, unit time.Duration) int {
	if d%unit != 0 {
		panic(fmt.Sprintf("route description: %s is not a whole number of %s units", d, unit))
	}
	return int(d / unit)
}

// countInWords spells out a small count and pluralizes a regular unit.
func countInWords(n int, unit string) string {
	if n != 1 {
		unit += "s"
	}
	return countWord(n) + " " + unit
}

// countWord spells out a small count.
func countWord(n int) string {
	words := [...]string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve", "thirteen"}
	if n >= 0 && n < len(words) {
		return words[n]
	}
	return strconv.Itoa(n)
}

// intervalInWords omits "one" after "every" or "the last."
func intervalInWords(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return countInWords(n, unit)
}

func countAsFrequency(n int) string {
	switch n {
	case 1:
		return "once"
	case 2:
		return "twice"
	default:
		return countInWords(n, "time")
	}
}

// declaredRoute is the declaration of one route of the package's registries, by "<method>
// <pattern>", test hooks included, and false where no route file declares it: a routeRow that
// shares a core with a /api/v1 route copies a fact of that route's declaration through it
// (declaredRead).
func declaredRoute(name string) (routeDecl, bool) {
	return packageRegistries().declared(name)
}

// declared is the declaration of one route of either registry, by "<method> <pattern>".
func (pair routeRegistries) declared(name string) (routeDecl, bool) {
	for _, registry := range []*routeRegistry{pair.api, pair.v1Legacy} {
		declarations := registry.declarations()
		for index := range declarations {
			if route := &declarations[index]; namesRoute(name, route.Method, route.Pattern) {
				return *route, true
			}
		}
	}
	return routeDecl{}, false
}

// namesRoute reports whether name is "<method> <pattern>". The rows that copy a declaration's
// read class ask declaredRoute each time a server is built, and joining the name of every
// declaration it walks past would allocate for each.
func namesRoute(name, method, pattern string) bool {
	return len(name) == len(method)+1+len(pattern) && name[len(method)] == ' ' &&
		strings.HasPrefix(name, method) && strings.HasSuffix(name, pattern)
}

// readClassRefusals names, sorted, the table's invalid read classes and caller-introspection
// marks, each line naming its route. For read classes it names a GET route stating no class, one
// whose Writes is no class at all, a GET that writes (readWritesState) stating no WriteNote to
// name what it writes, a GET route stating no as_of kind (AsOf) or one that is no kind at all,
// asOfCaller on a route but GET /api/v1/whoami and GET /api/v2/me (asOfCallerRows),
// asOfMemberReads on a route but the two mounts of the read of several records
// (asOfMemberReadsRows), a route of kind answers stating no AtACut, a route of another kind
// stating one, and a route that is not a GET stating any of it, which would open a write to a
// credential minted only to read. It also names a route stating
// CallerIntrospection that callerIntrospectionRoutes does not name, and one stating it beside
// CreatesCredential or CreatesCredentialStates, since the mark admits every credential class past
// the limited-token gate (refuseLimitedToken); it does not refuse one of those routes without the
// mark, which only refuses limited tokens there. register refuses to mount a table this
// names anything for, so a GET route added later is served to no read-only credential and
// answers no as_of until someone has read its handler and classed it.
//
// A route's class is a field of its own declaration - a route file's routeDecl.Read, or a GET
// routeRow's Read in its row file - so it cannot name a route that is not there.
func readClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name, entry := route.Method+" "+route.Pattern, route.Read
		if route.CallerIntrospection {
			if !callerIntrospectionRoutes(name) {
				refused = append(refused, name+": this route may not state CallerIntrospection")
			}
			if route.CreatesCredential || len(route.CreatesCredentialStates) > 0 {
				refused = append(refused, name+": a caller-introspection route may not create a credential")
			}
		}
		if route.Method != http.MethodGet {
			if entry != (readEntry{}) {
				refused = append(refused, name+": a route that is not a GET states a read class, and a write is no read")
			}
			continue
		}
		switch {
		case entry.Writes == ReadWritesUnset:
			refused = append(refused, name+": a GET route stating no read class")
		case entry.Writes != readWritesNothing && entry.Writes != readWritesState:
			refused = append(refused, name+": its read class is "+strconv.Itoa(int(entry.Writes))+", which is neither readWritesNothing nor readWritesState")
		case entry.Writes == readWritesState && strings.TrimSpace(entry.WriteNote) == "":
			refused = append(refused, name+": a GET that writes (readWritesState) stating no WriteNote naming what it writes")
		}
		switch entry.AsOf {
		case asOfAnswers, asOfNoHistory:
		case asOfCaller:
			if !asOfCallerRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfCaller, which only "+asOfCallerRow+" and "+asOfCallerV2Row+" may hold: the route would answer a read-only token's cut with the present")
			}
		case asOfMemberReads:
			if !asOfMemberReadsRows(name) {
				refused = append(refused, name+": its read class's AsOf is asOfMemberReads, which only "+asOfMemberReadsRow+" and "+asOfMemberReadsV2Row+" may hold: the route must leave each single read to answer a read-only token's cut")
			}
		case asOfUnset:
			refused = append(refused, name+": a GET route whose read class leaves AsOf unset")
		default:
			refused = append(refused, name+": its read class's AsOf is "+strconv.Itoa(int(entry.AsOf))+", which is neither asOfAnswers, asOfNoHistory, asOfCaller nor asOfMemberReads")
		}
		switch {
		case entry.AsOf == asOfAnswers && strings.TrimSpace(entry.AtACut) == "":
			refused = append(refused, name+": a route of kind asOfAnswers whose read class has no AtACut saying what it answers at a cut")
		case entry.AsOf != asOfAnswers && entry.AtACut != "":
			refused = append(refused, name+": its read class has an AtACut, and the route is not of kind asOfAnswers")
		}
	}
	sort.Strings(refused)
	return refused
}

// routeIndexEntry is the public shape of a route in GET /api/v1. Scopes is left out of a route
// that needs none, so the index describes each route exactly as the table declares it.
type routeIndexEntry struct {
	Method      string    `json:"method"`
	Path        string    `json:"path"`
	Auth        routeAuth `json:"auth"`
	Scopes      []string  `json:"scopes,omitempty"`
	Description string    `json:"description"`
}

// routeIndexDocs names the agent-facing guide for the routes below.
const routeIndexDocs = "skills/using-dispatch/SKILL.md"

func searchRefusalDescription() string {
	return fmt.Sprintf("Each keyword and meaning statement has a %s time limit. ", searchStatementBound) +
		fmt.Sprintf("After a meaning statement times out, a single bounded keyword read can return hits with degraded=%s. ", contracts.SearchDegradedMeaningTimeout) +
		"Otherwise a statement timeout returns 503 SEARCH_TIMEOUT: the search did not finish, so its result is unknown, and it is not an empty result; a narrower query may finish inside the bound. " +
		fmt.Sprintf("A search that finds every meaning slot held waits up to %s for one; if none comes free it searches by keywords alone and returns hits with degraded=%s, as when no query embedding came back, ", meaningSlotWait, contracts.SearchDegradedEmbedderUnavailable) +
		fmt.Sprintf("or 503 SEARCH_BUSY with Retry-After: %d where that keyword search found nothing, since its meaning half never ran and its result is unknown. ", searchBusyRetryAfterSeconds) +
		"A search of the present asked while the search table is still filling with the items written before it existed, or while the fill's record of its progress is missing, returns 503 SEARCH_ITEMS_NOT_FILLED; try again in a few minutes. " +
		fmt.Sprintf("While the table's search indexes are still being built after a deploy, which can take over an hour at production's size, a search of the present answers from the indexes that are built and returns its hits with degraded=%s, unless its meaning half already marked them: its keywords may then miss the items of a kind whose index is not built yet, the title list, the exact count or the ranking across kinds. ", contracts.SearchDegradedIndexesBuilding) +
		"A q Postgres's query parser cannot hold, more than about 30 dashes before one word, returns 400 INVALID_QUERY."
}

// searchOwnWindowBudgetDescription is the paragraph the two search rows, their /api/v2 successor
// and both related-item rows give of how a meaning search of the present ranks comments and
// documents until those kinds have vector indexes of their own (searchOwnWindowLegs): one
// definition, so no description words the budget or its rule apart from the others.
func searchOwnWindowBudgetDescription() string {
	return fmt.Sprintf("Until comments and documents have vector indexes of their own, a meaning search of the present, the related-item check's included, finds them by their words only: it takes the comments and documents its keyword arms keep in keyword order, each kind apart, and ranks each whose windows the reader may see, with every earlier one's of its kind, fit within its kind's budget - %d document windows, %d comment windows - with the cosine of its own nearest window the reader may see, and its hit names that window's block (block_id); the first of a kind that does not fit, and every later one of the same kind, ranks on its words alone and names none, whatever the offset and limit are, so a document that does not fit stops no comment's term. A window over a block the reader may not see counts for nothing.",
		searchOwnWindowDocumentWindows, searchOwnWindowCommentWindows)
}

// searchDescription is the prose of both search rows, which serve one handler and give one
// answer. It is one definition because a description is no comment: openapi.go emits it as the
// operation's description, so a sentence left behind on one row reaches the committed document
// and every generated client. The rows differ in one paragraph alone, `declares`, which says
// which of the ten members that route declares and why there are two routes.
func searchDescription(declares string) string {
	return fmt.Sprintf("Full-text search ?q= across issues, documents, asks, comments, and messages, within ?project= when given: every match ranked on one list across the kinds, the keyword list ranked by BM25 and the meaning list by cosine similarity, fused by the reciprocal of each hit's place in each list, one page of ?limit= (1-50, default 20) from ?offset=, with total, how many items match: the items that hold a word the query ranks by and meet the conditions it writes, or, where it ranks by no word (the -ferry), the items that meet its conditions, each under every narrowing of the search and the reader's visibility, counted up to %d (a q with neither counts none), and the reachable hits that count leaves out, an issue named by key or a meaning hit, so total may exceed the cap (total_capped says the count stopped at its cap, so more match), and reachable, how many the pages can reach (each list's best %d of each kind). A search at a past time (as_of) counts with no cap and ranks by its own statements: each kind's keyword leg by its length-normalised rank, and the issue, ask and message meaning legs' cosine weighted onto that scale. A comment's, a message's and an ask's hit carries author, the actor that wrote it. ?kind= names one of issue, document, comment, ask and message and is repeated for each kind wanted: those kinds alone are ranked, counted and paged, and with no kind named every kind is. A q that is one issue key in any form a person writes it - CORE-1042, core-1042, CORE 1042, CORE1042, or the number alone, which names that issue of the project the number is read in, or of every project at once, all of them then heading the list in project order - puts that issue first. The number is read in ?project= when the search is narrowed to one, and otherwise in ?number_project=, the project of the page the search was made from: that parameter narrows nothing at all, so a search carrying it answers every project's rows, and a request naming both reads the number in the ?project= it filters by. A q of plain words matches an item holding any of them, and BM25 weighs a rare word above a common one. A q that writes a \"phrase\", a -word or OR matches what Postgres's websearch_to_tsquery matches: OR, in capitals, offers what stands on either side of it as alternatives, and an or in any other case is a word, as in a sentence, the words and phrases written side by side without OR are required together, and each -word and -\"phrase\" is excluded. At a past time the keyword legs read every q so, one of plain words too, which there requires each of its words, and the meaning legs hold their hits to none of q's words. The answer's query {operators, broadened} names the forms it read. Where such a q's conditions leave out every item the search of the present keeps, it reads q's words again as plain words, in half of what the first read left of the bound: any of them matches, no phrase, OR or -word holds an item back, an excluded word ranks nothing, and where that read finds items the answer, ranked, counted and cut into snippets as a q of those words is, says broadened true. broadened is false in every other answer: where that read finds nothing, where it runs out of its time (the search then answers as it would have without it), and at a past time. ?status=, ?author= and ?updated_since= narrow every leg of the search beside ?project=: the status of the issue a row belongs to (a row with no issue, such as a project document, matches none), the actor id that wrote the item a row names (a person's login or a session id; an issue's and a document's is their creator), and the RFC3339 time at or after which that item was last written. The answer's filters echoes those four and never ?number_project=, which narrowed nothing. ?keywords_only=true runs the keyword leg alone and makes no embedding call, whatever embedder the deployment configured; its answer is not stamped degraded, because nothing is unavailable - the caller asked for the words alone. The command bar sends it on every keystroke, so a person typing waits on no model call and no reader of this route should take the bar's type-ahead for the hybrid path. A request leaving it out also searches by meaning wherever an embedder is configured, except for the past-time comment and document searches described below. %s A search of the present whose ?kind= names only comments, documents or both takes a meaning slot only if one is free, and with none answers by keywords alone, unmarked. A search at a past time finds comments and documents by their words alone. Their hits at a past time have no own-window meaning score and no block_id. A search at a past time whose ?kind= names only comments, documents or both runs its keyword statement alone. It takes no meaning slot, makes no embedding call and answers with no degraded marker, even where no embedder is configured. Issues, asks and messages at a past time still match by their words and by meaning. %s A q under 2 characters that is not a single ASCII digit, or a kind outside those five, is 400 INVALID_QUERY. A q over %d characters is 400 CAP_EXCEEDED, a project or number_project that is not a project key 400 INVALID_PROJECT or INVALID_NUMBER_PROJECT, a repeated, blank or unreadable status, author or updated_since 400 INVALID_STATUS, INVALID_AUTHOR or INVALID_UPDATED_SINCE, and a keywords_only that is neither true nor false 400 INVALID_KEYWORDS_ONLY. %s",
		contracts.SearchTotalCap, contracts.SearchKindDepth, searchOwnWindowBudgetDescription(), declares, contracts.SearchQueryMax, searchRefusalDescription()) +
		" Only items of the projects the caller's credential may read now match at all, at a past time too: an item of a project it may not read is in no page, no total and no ranking, so the answer is the one it would be were that project never written."
}

// searchDeclaresFour is the paragraph of GET /api/v1/search: six of the ten members this
// handler reads, and as_of, are declared elsewhere, and a client sends them elsewhere.
const searchDeclaresFour = "This route declares ?q=, ?project=, ?limit= and ?offset= alone, and GET /api/v1/search/results declares all ten and as_of: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= there, because a build released before those five answers this route 200 with the member dropped, which is unnarrowed rows under the filters a person chose, where it answers that path 404 no route. ?kind= is younger than that path, so a build serving it but released before ?kind= answers either route 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for: sending ?kind= there buys no refusal, and a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) there too. This route still reads all ten and as_of, so a page served by an earlier release that sends one of the six here is still answered narrowed."

// searchDeclaresTen is the paragraph of GET /api/v1/search/results, the route that declares
// every member the handler reads.
const searchDeclaresTen = "This route declares all ten members and as_of, and answers exactly what GET /api/v1/search answers, from the same handler: a client sends a search carrying ?number_project=, ?status=, ?author=, ?updated_since= or ?keywords_only= here, because a build released before those five answers this path 404 no route, where it answers GET /api/v1/search 200 with the member dropped, which is unnarrowed rows under the filters a person chose. ?kind= is younger than this path, so a build serving it but released before ?kind= answers both routes 200 with ?kind= dropped, which is every kind's rows where one kind's were asked for; a client that must know the rows are narrowed reads each result's own kind. A client sends a search at a past time (as_of) here too. GET /api/v1/search still reads all ten and as_of, so a page served by an earlier release that sends one of the six there is still answered narrowed."

// commentPartiesDescription is the paragraph both comment-create rows carry: who a comment
// delivers to is part of its contract, and a mention is a reference, so the body itself names
// the parties. It is one definition for the reason searchDescription is: the
// emitter writes a description into the committed OpenAPI document and every generated client,
// where a sentence left behind on one row would stand as the other route's contract.
const commentPartiesDescription = "A party address the body writes names that party, as an entry of mentions does. dispatch://agent/<session id> names a session and dispatch://role/<token> names a role, and the comment is delivered to each in the mode delivery names - btw, aside or steer - and in steer when the request names none. The same address inside a fenced code block, an indented code block or a code span names nobody. A person address, dispatch://person/<login>, names a reader of the record, and nothing is delivered to a person. The array and the body make one party set: over 10 delivering parties in it is 400 MENTION_INPUT. A target of a form no delivery route takes is also 400 MENTION_INPUT, whether the array or the body names it. For example, a session ID that contains a dot or a colon cannot be used as a delivery target."

// unsettledText is what the reads of a document's text say of unsettled (versionOfText).
// A description is no comment, so the sentence is written once.
const unsettledText = "unsettled is true when the markdown answered equals no stored version's markdown: the " +
	"document holds edits no version holds yet, or its newest version was rendered by an older build; version is " +
	"then the newest version, not the version of this text"

// resultLineMarksText is what the result record and its dry run, under /api/v1 and /api/v2, say of
// the `…` marks of the line they answer (lineWords).
const resultLineMarksText = "The line marks each run of consecutive dropped words with one … in its place."

// goingCatalogueDescription is the description GET /api/v1/going/catalogue serves. It names no
// count of the tool specs: the description is committed in the OpenAPI documents, where a count
// would change with every tool spec added. The answer's own rows are the count. The tools it
// leaves out, and why, are read from goingToolsLeftOut, so a tool added there changes this text
// and no prose copy of the list is left behind.
func goingCatalogueDescription() string {
	return fmt.Sprintf("The catalogue of operations an agent may propose on Dispatch's graph: every tool spec agents operate Dispatch with that writes but %s, each carried whole - its own name, its own description, the arguments it takes with an example call, the rows of this table it writes, and the graph relations its verbs write. It leaves them out on purpose: %s. The catalogue is a list read whole, so the route takes no query and serves no page. An action the catalogue does not hold is no action at all: nothing serves it.",
		goingToolsLeftOutNames(), goingToolsLeftOutReasons())
}

// replyQuoteDescription is what each of the six rows that write a reply to a block says of the
// words of that block the reply quotes (replyQuoteRefusal, namedBlock.setQuote): field is the
// row's block field and code the code its route gives a bad one. It is one definition, as
// searchDescription is, so that the six rows state one rule.
func replyQuoteDescription(field, code string) string {
	return fmt.Sprintf("Beside %[1]s, quote and occurrence name the words of that block the reply quotes: quote is a run of characters of the block's plain text, its text runs joined with no markdown marks and no heading marker, and occurrence is which match of quote in that one block it is, counted from 0 with overlapping matches counted (0 where none is sent and the block holds quote once); the reply stores both. An occurrence without quote, a quote without %[1]s, an empty quote and an occurrence below 0 are each 400 %[2]s, naming the field. A quote the block's text does not hold, or an occurrence past its last match, is 404 TARGET_NOT_FOUND, and a quote it holds more than once with no occurrence is 409 TARGET_AMBIGUOUS.",
		field, code)
}

// blockIndexOwedDescription is what each of the ten rows whose route names a block of a document
// says of a block of a document whose block index is owed (blockIndexOwed): what is the row's own
// words for the block, which "of a document" follows, and naming what the refusal names, with the
// blocks that answer in its place (blockIndexOwedResolved). Its Retry-After is
// blockIndexOwedRetryAfter, the header the refusal sends. It is one definition, as
// replyQuoteDescription is, so that the ten rows state one rule and one number.
func blockIndexOwedDescription(what, naming string) string {
	return fmt.Sprintf("%s of a document whose block index is owed - its newest version is not indexed - is 409 BLOCK_INDEX_OWED with Retry-After: %d, naming %s",
		what, blockIndexOwedRetryAfter, naming)
}

// blockIndexOwedResolved is what the refusal names on nine of those rows, the blocks that answer in
// its place (owedBlock), and the blocks the caller may not see, which answer it as a block the
// document does not hold does (refs.OwedBlockNode); the pre-mortem conversion's names its entry as
// well, and no decision or reading is a check.
const blockIndexOwedResolved = "the document and that version, but for a decision or a reading whose node the store holds, not gone, and the caller may see, which answers that node: a write of more than 2,000 blocks states one for each decision and reading its version holds. A block the caller may not see, of a document the caller may see, is that 409, as a block the document does not hold is, and once the document is indexed both answer as a block nobody holds"

// referenceBlockIndexOwedDescription is blockIndexOwedDescription as both reference reads state it
// (GET /api/v1/references and GET /api/v2/references), with the decisions and readings they refuse
// that the other rows answer - one the owed version does not hold, whose node an earlier version's
// typed-node pass left standing (blockWithText) - the text and the last change they answer of
// a block that answers, and such a block that a moved_to reaches (movedBlockNode).
func referenceBlockIndexOwedDescription() string {
	return blockIndexOwedDescription("An unpinned reference to a block", blockIndexOwedResolved) +
		". A decision or a reading the owed version does not hold is that 409 as well, though its node stands: a write that runs no typed-node pass, an older build's among them, leaves the nodes an earlier version stated. A decision or a reading that answers carries its text as the owed version holds it and the last change the index records for it when it indexes that version, but for one whose text only another renderer version's respelling moved, whose last change answers the owed version while the index is owed. " +
		"Such a decision or reading that a moved_to reaches answers the same."
}

// threadPageDescription is what each of the three issue thread lists says of its page
// (parseThreadPage, selectThreads): entries is the route's own sentence on what its thread and
// its row are, and filters its own sentences on ?person= and the keys only it takes. It is one
// definition, as replyQuoteDescription is, so that the three rows state one rule.
func threadPageDescription(entries, filters string) string {
	return fmt.Sprintf("?order=activity answers one page of the issue's threads in place of the list, {threads, before, remaining}: the thread with the newest last activity first, and of two with the same last activity the one with the larger id first. %[3]s A row's last_activity_at is the newest time an entry of the thread was written, cut to whole microseconds and written in UTC with six fractional digits; a deleted entry counts and an edit does not. ?limit= is how many threads a page holds at most, an integer from 1 to %[1]d, and %[2]d without it. before is the position of the page's last thread, <last_activity_at>,<id>, and null when no thread follows; ?before= with that value answers the threads that follow the position, in the same order, and a thread written in during a walk moves above it. remaining is the exact number of threads that follow the page under the same filters, counted in the same read, and is 0 only when before is null. ?author= keeps the threads that hold an entry that actor wrote: a person's login, matched with no regard to case, or a session id, matched exactly; remaining counts under it. %[4]s Without ?order= the route answers its list. Each refusal is 400 INVALID_QUERY, names the parameter and the values it takes, and answers no thread: ?limit=, ?before=, ?author= or ?person= without ?order=activity, an order other than activity, a limit that is not an integer from 1 to %[1]d, a before that is not a position this API wrote, an empty author, a person value the route does not take, and any of order, limit, before, author and person given twice.",
		contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit, entries, filters)
}

// routes is every route the server serves, one apiRoute per (version, route), each carrying the
// reference of its declaration: each route file's declaration of v1legacy's registry at its /api/v1
// pattern (v1Route), each routeRow of api's registry (registeredRows) at /api/v2 and, unless it says
// otherwise, at /api/v1 (mountRow), and with Deps.TestHooksEnabled each test hook's declaration of
// api's registry at its two paths (testHookRoutes). Both registries' declarations, sorted together,
// and the rows are walked by
// pattern and then method (byPatternThenMethod, byRowPatternThenMethod), so every reader walks one
// table in one order, whichever order the route files were initialized in. Add a route as a
// routeRow in a row file route_api_v2_<path>+<method>.go holding one declareRow, never as a
// routeDecl file (but a test hook, which is one) and never as a mux.HandleFunc line: /api/v1 alone
// serves a routeDecl file that is no test hook, and TestAV1OnlyRowOutsideTheFrozenListFails
// refuses one testdata/v1-only-routes.txt does not hold. A routeRow served in both versions
// outside the INFRA-979 tree is decoded and gated at both paths, its Query, its Body and its
// Authorities included (apiRoute.decoded), and a row of that tree (OfINFRA979)
// is decoded and gated at neither; one that answers for /api/v1 routes which keep
// their own answer at /api/v1 is served at /api/v2 alone (Versions: onlyV2). register mounts what
// this answers and refuses a table whose facts it cannot decide (undecidableWrites,
// shapelessRoutes, undecidedIDRoutes, undecodableRoutes, readClassRefusals). It refuses an approve
// list that does not map onto the table itself (applyApprovePolicy), by panic as it builds the
// table, with each fault, which names its kind and its route.
func (s *server) routes() []apiRoute {
	declared := s.registries().sortedDeclarations()
	rows := s.registeredRows()
	// The table is sized before it is filled: an apiRoute is about a kilobyte, and growing the
	// table as it fills would throw away about as much again as it holds, for every server built.
	size := 2 * len(rows)
	for index := range declared {
		switch {
		case !declared[index].decl.TestHook:
			size++
		case s.deps.TestHooksEnabled:
			size += 2
		}
	}
	routes := make([]apiRoute, 0, size)
	for _, declaration := range declared {
		switch {
		case !declaration.decl.TestHook:
			route := v1Route(s, declaration.decl)
			route.ref = declaration.ref
			routes = append(routes, route)
		case s.deps.TestHooksEnabled:
			for _, route := range testHookRoutes(s, declaration.decl) {
				route.ref = declaration.ref
				routes = append(routes, route)
			}
		}
	}
	// computations are the rows of kind kindComputation, by method and version-free pattern, as a
	// route file's successor names its /api/v2 route: each stores nothing, and neither does a
	// /api/v1 route file that one of them answers for.
	computations := map[string]bool{}
	for _, row := range rows {
		if row.row.Kind == kindComputation {
			computations[row.row.Method+" "+row.row.Pattern] = true
		}
		for _, route := range mountRow(row.row) {
			route.ref = row.ref
			routes = append(routes, route)
		}
	}
	// What each route's read class says of as_of (asOfDescription), on every route whose query the
	// as_of gate reads.
	// A route whose query the decoder reads (apiRoute.decoded)
	// declares no as_of and answers one 400 QUERY_KEY_UNKNOWN (asOfGate), so its description says
	// nothing of as_of. It is written here, once each route carries its class, so the route
	// index, the OpenAPI document and each client generated from it carry it, and the
	// declarations keep their own text: each route is this table's copy.
	for index, route := range routes {
		routes[index].storesNothing = route.Kind == kindComputation ||
			(!route.columns && computations[route.Successor.Method+" "+route.Successor.Pattern])
		if !route.decoded() {
			routes[index].Description += AsOfDescription(route.Read, route.AbsentFields)
		}
	}
	// The approve-only token's admission is compiled here, once, and the routes carry the result
	// (approve_policy.go).
	if faults := applyApprovePolicy(routes, approveList(declared)); len(faults) > 0 {
		panic("api: the route table's approve list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	if faults := applyDelegationPolicy(routes, declared); len(faults) > 0 {
		panic("api: the route table's delegation list is an invalid mapping: " + strings.Join(faults, "; "))
	}
	return routes
}

// registeredDecl is a route file's declaration with its reference.
type registeredDecl struct {
	decl routeDecl
	ref  RouteRef
}

// registeredRow is a row built with a server, with its reference.
type registeredRow struct {
	row routeRow
	ref RouteRef
}

// sortedDeclarations is every declaration of both registries with its reference, by pattern and
// then method (byPatternThenMethod), whichever order the route files were initialized in.
func (pair routeRegistries) sortedDeclarations() []registeredDecl {
	var declared []registeredDecl
	for _, registry := range []*routeRegistry{pair.api, pair.v1Legacy} {
		for index, decl := range registry.declarations() {
			declared = append(declared, registeredDecl{decl: decl, ref: RouteRef{module: registry.module, index: index}})
		}
	}
	slices.SortFunc(declared, func(left, right registeredDecl) int { return byPatternThenMethod(left.decl, right.decl) })
	return declared
}

// registeredRows is every row of api's registry, each built with s, with its reference, by pattern and
// then method (byRowPatternThenMethod), whichever order the row files were initialized in.
func (s *server) registeredRows() []registeredRow {
	registry := s.registries().api
	builders := registry.rowBuilders()
	rows := make([]registeredRow, 0, len(builders))
	for index, build := range builders {
		rows = append(rows, registeredRow{row: build(s), ref: RouteRef{module: registry.module, row: true, index: index}})
	}
	slices.SortFunc(rows, func(left, right registeredRow) int { return byRowPatternThenMethod(left.row, right.row) })
	return rows
}

// routeRows is every row of api's registry, each built with s, by pattern and then method
// (byRowPatternThenMethod). routes() mounts them, and a test that reads the rows themselves reads
// them here.
func (s *server) routeRows() []routeRow {
	refs := s.registeredRows()
	rows := make([]routeRow, len(refs))
	for index, row := range refs {
		rows[index] = row.row
	}
	return rows
}

// patternThenMethod is the order of the table, which its declarations and its rows are each
// walked in (byPatternThenMethod, byRowPatternThenMethod): by pattern, and by method where one
// pattern has more than one.
func patternThenMethod(leftPattern, leftMethod, rightPattern, rightMethod string) int {
	return cmp.Or(strings.Compare(leftPattern, rightPattern), strings.Compare(leftMethod, rightMethod))
}

// byPatternThenMethod is the order routes() sorts the declarations in (patternThenMethod).
// The results refusal walks the mounted rows in routes() order (resultsOnlyRefusal).
func byPatternThenMethod(left, right routeDecl) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

// byRowPatternThenMethod is the order (patternThenMethod) for routeRow values, which routeRows
// answers them in.
func byRowPatternThenMethod(left, right routeRow) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

// bound is handler, a method of the server, served by s.
func (s *server) bound(handler func(*server, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) }
}

// routeIndexEntries renders the table for GET /api/v1, sorted by path then method.
func routeIndexEntries(routes []apiRoute) []routeIndexEntry {
	entries := make([]routeIndexEntry, len(routes))
	for index, route := range routes {
		entries[index] = routeIndexEntry{
			Method:      route.Method,
			Path:        route.Pattern,
			Auth:        route.Auth,
			Scopes:      route.OAuthScopes,
			Description: route.Description,
		}
	}
	sort.Slice(entries, func(left, right int) bool {
		if entries[left].Path != entries[right].Path {
			return entries[left].Path < entries[right].Path
		}
		return entries[left].Method < entries[right].Method
	})
	return entries
}

// routeIndex is the body GET /api/v1 answers.
type routeIndex struct {
	Docs   string            `json:"docs"`
	Routes []routeIndexEntry `json:"routes"`
}

// routeIndexBody wraps the rendered rows in that body, which is the one place the agent-facing
// guide is named on an answer.
func routeIndexBody(entries []routeIndexEntry) routeIndex {
	return routeIndex{Docs: routeIndexDocs, Routes: entries}
}

func (s *server) getRouteIndex(w http.ResponseWriter, _ *http.Request) {
	WriteJSON(w, http.StatusOK, routeIndexBody(s.routeIndex))
}
