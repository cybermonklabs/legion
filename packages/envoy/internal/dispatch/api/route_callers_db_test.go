package api

// route_callers_db_test.go is the part of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit that
// reads each route's caller rule (route_callers.go), which the base's routes do not declare: the
// rows of the base's table a decision changed, and passes (b) and (c), which hold the router to
// keeping each caller its rule does not admit away from the handler, and to refusing a caller the
// rule's early part refuses before any layer reads the request's query.

import (
	"cmp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	callerRuleChecks = &callerRuleCheck{decided: callerDecided, judge: callerJudge, passes: []string{passGate, passMalformed}}
}

const (
	passGate      = "pass (b): no caller its rule refuses reaches the handler"
	passMalformed = "pass (c): a caller the early part of its rule refuses is answered its refusal whatever its query"
)

// callerDecided states why the base's answer want changed to got for kind on mount, by the
// decided difference it falls under and the mount, so the pass counts the rows each one matched
// by route; and is false where no decided difference holds it. The rows are the request of the restricted member
// or of the full member who does not see the row, where the base answered the sight gate's 404 or
// 403 RESTRICTED_MEMBER and the head answers the route's caller-rule refusal (refusedByRule),
// which the caller gate gives before the sight gate; and the request of alice's personal token
// that holds person on a Legion daemon's route, where the base answered 404 and the head answers
// the rule's own code, which the rule's early part gives a credential that holds person before
// the project check.
func callerDecided(mount callerMount, kind capturedCaller, want callerAnswer, got callerReply) (string, bool) {
	rule := mount.rule()
	switch kind.id {
	case "restricted", "outsider":
		sight := want.Status == http.StatusNotFound ||
			want.Status == http.StatusForbidden && want.Code == mount.codeName(apicode.RestrictedMember)
		atABrowser := func() callerCredential { return callerCredential{human: true, person: true} }
		if sight && mount.refusedByRule(got, atABrowser) != "" {
			return "a member the sight gate refused is refused by the route's caller rule, which the caller gate answers first, on " + mount.name(), true
		}
	case "personal-person", "personal-person-approve":
		daemon := rule.Kind == callerLegionDaemon || rule.Kind == callerRoleHolderDaemon
		if daemon && want.Status == http.StatusNotFound && got.status == http.StatusForbidden && got.code == mount.codeName(rule.Refusal) {
			return "a personal token holding person is refused by a Legion daemon's rule, which the caller gate answers before the project check, on " + mount.name(), true
		}
	}
	return "", false
}

// rule is the mount's caller rule: its row's, or its socket's declaration's (socketMounts).
func (mount callerMount) rule() callerRule {
	if mount.socket {
		return declaredSocket(mount.pattern).Caller
	}
	return mount.route.Caller
}

// codeName is code as the mount's version names it.
func (mount callerMount) codeName(code apicode.Code) string {
	name, _, _ := codePair(cmp.Or(mount.route.Version, apiV1), code)
	return name
}

// callerCredential is what the caller gate reads of a caller's credential: whether it is a person
// at a browser, and whether it holds the person scope.
type callerCredential struct{ human, person bool }

// credentialOf is kind's credential as the caller gate resolves it on w (optionalActor), and the
// zero credential for one that resolves to nobody.
func (w *callerWorld) credentialOf(t *testing.T, kind capturedCaller, built callerBuilt) callerCredential {
	t.Helper()
	actor, human, err := w.served.optionalActor(kind.present(t, w, built.send.rekeyed(), built.target))
	if err != nil {
		return callerCredential{}
	}
	return callerCredential{human: human, person: actor.Credential.Holds(model.ScopePerson)}
}

// refusedByRule is how the mount's rule refused an answer of reply to a caller of credential, and
// "" for an answer no rule refused: 401, the refusal of a caller that resolves to nobody; 403
// OAUTH_SCOPE_REQUIRED of a scope the rule implies; 403 SESSION_SCOPE on a route of the caller's
// own session; and 403 with the rule's own code, given to a caller of a kind the rule refuses. A
// callerBearer rule refuses a person at a browser and a callerBrowser rule every other caller, so
// where the route's handler gives the same code to a caller the rule admits, for a value it reads
// (a browser that holds no verified principal), no rule refused it.
func (mount callerMount) refusedByRule(reply callerReply, credential func() callerCredential) string {
	rule := mount.rule()
	switch {
	case reply.status == http.StatusUnauthorized:
		return "401"
	case reply.status != http.StatusForbidden:
		return ""
	case reply.code == mount.codeName(apicode.OAuthScopeRequired):
		for _, scope := range rule.scopes() {
			if reply.challenge == insufficientScopeChallenge(scope) {
				return "403 OAUTH_SCOPE_REQUIRED"
			}
		}
	case reply.code == mount.codeName(apicode.SessionScope) && rule.Kind == callerOwnSession:
		return "403 SESSION_SCOPE"
	case !rule.Refusal.IsZero() && reply.code == mount.codeName(rule.Refusal):
		if rule.Kind == callerBearer && !credential().human || rule.Kind == callerBrowser && credential().human {
			return ""
		}
		return "403 " + reply.code + ", the rule's own"
	}
	return ""
}

// refusedEarly is whether the early part of the mount's rule refused a caller of credential with
// reply, before any layer reads the request's query (gateCallerRule, socketGate): every refusal
// refusedByRule names but the rule's own code where a late part gives it: a Legion daemon's rule
// to a credential that holds no person, whose body the late part reads, and a results token's and
// a follower's rule, which wait for the project check.
func (mount callerMount) refusedEarly(reply callerReply, credential func() callerCredential) bool {
	if mount.refusedByRule(reply, credential) == "" {
		return false
	}
	rule := mount.rule()
	if !rule.Refusal.IsZero() && reply.code == mount.codeName(rule.Refusal) {
		switch rule.Kind {
		case callerResultsToken, callerFollower:
			return false
		case callerLegionDaemon, callerRoleHolderDaemon:
			return credential().person
		}
	}
	return true
}

// callerJudge sends built as kind through the mount's own chain, its handler replaced by a counter
// (callerProbe), where the rule refused kind, want being the answer the base gave or the one a
// decision gave: no handler may run, and the chain answers want (pass (b)). Where the early part
// of the rule refused kind, it sends the request again with its query made malformed
// (callerMalformedQuery), which is answered want and runs no handler (pass (c)).
func callerJudge(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply) {
	t.Helper()
	var resolved *callerCredential
	credential := func() callerCredential {
		if resolved == nil {
			resolved = new(w.credentialOf(t, kind, built))
		}
		return *resolved
	}
	refusal := mount.refusedByRule(want, credential)
	where := callerAnswer{Method: mount.method, Pattern: mount.pattern, Caller: kind.id, Hooks: callerSetting(mount.hook)}.where()
	if refusal == "" {
		run.count(passGate, "not refused by the rule, not judged")
		return
	}
	reply, ran := w.probe(t, mount, kind.present(t, w, built.send.rekeyed(), built.target))
	switch {
	case ran > 0:
		run.fail(passGate, "%s: the base answered %s, which the route's rule (%s) refuses, and its handler ran %d times through the route's own chain",
			where, want, mount.rule().Kind, ran)
	case reply != want:
		run.fail(passGate, "%s: the base answered %s, which the route's rule (%s) refuses, and the route's own chain answered %s",
			where, want, mount.rule().Kind, reply)
	}
	run.count(passGate, "refused by the rule, "+refusal)
	if !mount.refusedEarly(want, credential) {
		return
	}
	spoiled := built.send.rekeyed()
	path, query, _ := strings.Cut(spoiled.target, "?")
	spoiled.target = path + "?" + callerMalformedQuery
	if query != "" {
		spoiled.target += "&" + query
	}
	malformed, ran := w.probe(t, mount, kind.present(t, w, spoiled, built.target))
	if ran > 0 || malformed.status != want.status || malformed.code != want.code {
		run.fail(passMalformed, "%s with the query %s: answered %s and ran its handler %d times, want the caller's refusal, %s",
			where, callerMalformedQuery, malformed, ran, want)
	}
	run.count(passMalformed, "refused early, "+refusal)
}

// callerMalformedQuery spoils a request's query twice: an as_of that does not decode, which the
// as_of gate refuses, and a key no route declares, which the decoder refuses.
const callerMalformedQuery = asOfParameter + "=%zz&zz_undeclared=1"

// probe sends request through the mount's own chain on the world's server, as register builds it,
// with the handler, or the socket's upgrade, replaced by a counter that answers 204 and writes
// nothing, as read_only_token_test.go replaces a row's handler, on a mux of its own so the path's
// values reach every layer; it answers what the chain answered and how often the counter ran. A
// socket's chain is answered without an upgrade: no caller its rule refuses reaches the upgrade.
func (w *callerWorld) probe(t *testing.T, mount callerMount, request *http.Request) (callerReply, int) {
	t.Helper()
	ran := 0
	counter := func(rw http.ResponseWriter, _ *http.Request) {
		ran++
		rw.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	switch {
	case !mount.socket:
		route := mount.route
		route.Handler = counter
		mux.HandleFunc(mount.name(), w.served.routeHandler(route))
	case mount.pattern == liveSocketPattern:
		mux.Handle(mount.name(), w.served.liveSocketHandler(counter))
	default:
		mux.Handle(mount.name(), w.served.documentSocketChain(callerProbedDocuments{documentSocket: w.deps.Docs.(documentSocket), serve: counter}))
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(response.Code, response.Header(), response.Body), ran
}

// documentSocketChain is the chain register mounts the document socket behind, around service.
func (s *server) documentSocketChain(service documentSocket) http.HandlerFunc {
	pattern := documentSocketPath.Pattern()
	return s.whileCallerResolves(s.signInStillReadsRoom, s.socketGate(pattern, trackTransactions(s.holdUntilPrivate("GET "+pattern,
		s.browserViewer, s.writeHandlerError, s.refuseUnstorableParameters(pattern, s.seenDocumentSocket(service))))))
}

// callerProbedDocuments is the world's document service with its upgrade replaced by serve, and
// its refusals its own.
type callerProbedDocuments struct {
	documentSocket
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }

func (d callerProbedDocuments) ServeSignedIn(w http.ResponseWriter, r *http.Request, _ string) {
	d.serve(w, r)
}
