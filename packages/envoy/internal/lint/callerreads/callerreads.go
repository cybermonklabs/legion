// Package callerreads holds the rule that, in the Dispatch server's package api
// (internal/dispatch/api), only the caller gate and what runs before it or around it resolves a
// request's caller, and a layer behind it resolves only what the caller it admitted does not
// carry. The router runs the gate before every handler of the route table (gateCallerScopes,
// gateCallerRule), and the gate carries the caller it admitted to every layer behind it
// (admittedCallerOf, admittedCaller). A layer behind the gate that resolves the caller again can
// reach a caller other than the one the gate admitted, and one that decides a caller rule again
// can answer otherwise than the route's rule did. What outlasts its first answer resolves the same
// credential again only to stop where it has ended, and takes no caller from it: a write's late body
// (callerResolvesAgain) and an open socket or event stream (callerStillResolves,
// documentSocketStillResolves).
//
// In a non-test file of the package, a site that resolves the caller is:
//
//   - a value of type resolvedCallerKey, the context key of a caller decided before the gate,
//     however it is spelled: the key ctx.Value reads or context.WithValue writes, a variable of the
//     type, or a composite literal;
//   - a selector of a field that verifies a credential: Identity, the identity resolver, and
//     IdentityCache, AgentTokens, OIDC and BrokerTokens of Deps, but for the identity cache's calls
//     that drop what it keeps (ForgetToken, ForgetAll), which read no credential, and
//     brokerTokenCheck of server, the sockets' check of a broker token;
//   - a call or a method value of a function Allowed names.
//
// Each site is reported unless Allowed names the top-level declaration that holds it, a function
// literal's being the function it is written in: the gate, a layer that runs before it or around
// it, or the one read of what the admitted caller does not carry, each with the reason it may.
// Each entry's Reads holds its function's own reads of the key and of the verifiers to those
// kinds; an empty Reads permits no direct reads. Each entry also names the functions that may call
// it (CalledBy), and a call or a method value of a function Allowed names is reported anywhere else.
// A function its callee's entry names there holds an entry of its own, so its own callers are held
// to that entry in turn, unless Exempt names it (Exempt's comment says which functions it may name).
// So a chain of calls, however long, resolves the caller only through the callers each entry names.
// A function of RuleDecisions decides a caller rule the gate decides, so only the functions its
// entry names may call it. A name of any of the lists that names no declaration of the package's
// non-test files, an entry of Allowed whose function holds no site, a name of Exempt that no entry
// names as a caller, and a caller that does not call the function its entry names, is reported, so
// the lists do not outlive the code.
//
// A function is named as it goes by in its package: "F", or "Recv.M" for a method. The rule reads
// the non-test files of package api in each pass of the package; the pass of every other package
// reports nothing.
package callerreads

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each site of package api that resolves the request's caller outside the
// functions Allowed names or the direct reads their entries permit, each call of a function of
// Allowed or RuleDecisions outside the callers its entry names, each caller an entry names that
// neither Allowed nor Exempt names, and each name of the lists the code no longer bears out.
var Analyzer = newAnalyzer(Allowed, Exempt, RuleDecisions)

func newAnalyzer(allowed, exempt, decisions []Entry) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "callerreads",
		Doc:  "reports, in a non-test file of internal/dispatch/api, a read of the request's caller (a value of type resolvedCallerKey, a read of a credential verifier, or a call of a function callerreads.Allowed names) outside the functions callerreads.Allowed names or the direct reads their entries permit, a call of a function of callerreads.Allowed or callerreads.RuleDecisions outside the callers its entry names, a caller that neither callerreads.Allowed nor callerreads.Exempt names, and a name of the lists the code no longer bears out",
		Run: func(pass *analysis.Pass) (any, error) {
			run(pass, allowed, exempt, decisions)
			return nil, nil
		},
	}
}

// Entry is a function of package api, the functions that may call it, and the reason it is listed.
// An entry of Allowed holds its function's own reads to the kinds Reads names:
// "resolvedCallerKey" for the key, "Deps.Identity", "Deps.IdentityCache", "Deps.AgentTokens",
// "Deps.OIDC" and "Deps.BrokerTokens" for the verifiers of Deps, and "server.brokerTokenCheck" for
// the sockets' check. An empty Reads permits no direct reads. Its calls are held by the entries of
// their callees.
type Entry struct {
	Function string
	CalledBy []string
	Reads    []string
	Reason   string
}

const (
	limitedTokenCheck = "the limited-token gate's check (refuseLimitedToken), outside the caller gate, of the caller decided before it (resolvedActor)"
	documentSocket    = "the document socket (GET /ws/doc/{room}), mounted beside the route table"
	agentMessage      = "the agent listener's answer to a command-bar agent's message, which no route's gate runs: the listener's gate (authorizeCall, authorizeCallOn) decides its caller from the run's grant, and a read it sends through the route chain passes that chain's gate (serveRead)"
)

// Allowed are the functions of package api that may resolve the request's caller, each with the
// direct reads it may make, the functions that may call it and the reason: the gate itself, a layer
// that runs before it or around it, a mount beside the route table, a stored run or approval grant
// reader, or the one read of what the admitted caller does not carry. A mount that holds a site
// itself, as register does with the sockets' check, is listed here. Exempt permits calls alone,
// never direct reads.
var Allowed = []Entry{
	{Function: "server.optionalActor", CalledBy: []string{"server.gateCallerScopes", "server.withResolvedCaller", "server.decideServiceToken", "server.callerStillResolves", "server.refuseDocumentSocketCredential", "server.pageCallerOf"}, Reads: []string{"resolvedCallerKey", "Deps.Identity"}, Reason: "the resolution itself: the caller decided before the gate where the request carries one (resolvedCallerKey), else the credential it presents (presentedCredential, signInLogin)"},
	{Function: "presentedCredential", CalledBy: []string{"server.optionalActor", "server.decideServiceToken", "server.resolvePersonalToken", "server.refuseDocumentSocketCredential", "NameCredential"}, Reads: []string{"Deps.AgentTokens", "Deps.OIDC"}, Reason: "names the kind of the credential the request presents, the deployment's shared token (Deps.AgentTokens) and a JWT the service-account verifier reads (Deps.OIDC) among them, for the resolution (optionalActor) and the decisions outside the caller gate"},
	{Function: "NameCredential", Reads: []string{"Deps.Identity"}, Reason: "names, on the request's timer, the credential that a GitHub account link refuses by its kind before anything resolves it (POST /auth/github/start and POST /auth/github/complete, which the routes package serves outside the route table)"},
	{Function: "server.serviceTokenActor", CalledBy: []string{"server.optionalActor"}, Reads: []string{"Deps.OIDC"}, Reason: "verifies a service-account token (Deps.OIDC) for optionalActor's resolution"},
	{Function: "server.brokerTokenActor", CalledBy: []string{"server.decideBrokerToken", "server.optionalActor"}, Reads: []string{"Deps.BrokerTokens"}, Reason: "verifies a broker-issued token (Deps.BrokerTokens) for the decision outside the caller gate (decideBrokerToken) and optionalActor's resolution"},
	{Function: "server.verifyRefusal", CalledBy: []string{"server.brokerTokenActor", "server.callerResolvesAgain"}, Reads: []string{"Deps.BrokerTokens"}, Reason: "names the wait of a broker-issued token's rate-limit refusal from the verifier (Deps.BrokerTokens.RetryAfter), for brokerTokenActor's refusal outside the caller gate and a late body's (callerResolvesAgain)"},
	{Function: "server.personalTokenActor", CalledBy: []string{"server.optionalActor"}, Reads: []string{"Deps.IdentityCache"}, Reason: "resolves a personal token through the identity cache (Deps.IdentityCache) for optionalActor's resolution"},
	{Function: "server.lookUpPersonalToken", CalledBy: []string{"server.personalTokenActor"}, Reads: []string{"Deps.IdentityCache"}, Reason: "the read of a personal token's row that personalTokenActor hands the identity cache (Deps.IdentityCache)"},
	{Function: "server.trackBrokerSocketKept", CalledBy: []string{"server.liveSocketHandler", "server.documentSocketHandler"}, Reads: []string{"Deps.BrokerTokens"}, Reason: "around a socket's handler for the socket's life: it reads whether a secrets broker is configured (Deps.BrokerTokens) and carries the record in which brokerTokenActor sets how long the broker keeps the upgrade's token"},
	{Function: "server.brokerTokenStillLive", CalledBy: []string{"register"}, Reads: []string{"Deps.BrokerTokens"}, Reason: "the sockets' check, around their handlers for their life: it asks the secrets broker whether it still keeps the upgrade's token (Deps.BrokerTokens)"},
	{Function: "server.signInLogin", CalledBy: []string{"server.optionalActor", "server.documentSocketStillResolves"}, Reads: []string{"Deps.Identity"}, Reason: "reads the browser sign-in through the identity resolver (Deps.Identity): optionalActor's resolution of a sign-in, and the document socket's"},
	{Function: "server.withResolvedCaller", CalledBy: []string{"server.resolvePersonalToken", "server.pageLogin", "server.asOfGate"}, Reads: []string{"resolvedCallerKey"}, Reason: "carries optionalActor's resolution on the context (resolvedCallerKey) where no caller gate has decided the caller: the personal token of the limited-token gate (resolvePersonalToken), the caller of GET /auth/whoami (pageLogin), and asOfGate on a row no caller gate runs"},
	{Function: "server.decideBrokerToken", CalledBy: []string{"server.routeHandler", "server.liveSocketHandler", "server.documentSocketHandler"}, Reads: []string{"resolvedCallerKey"}, Reason: "decides a DPoP presentation once, outside every layer that resolves the caller on a route and on both sockets, and carries the decision (resolvedCallerKey), since its proof is single use"},
	{Function: "server.decideServiceToken", CalledBy: []string{"server.routeHandler"}, Reads: []string{"resolvedCallerKey"}, Reason: "resolves a service-account token before the route does anything and carries the decision (resolvedCallerKey), so a token off its route is refused on a public route too"},
	{Function: "server.routeHandler", CalledBy: []string{"server.mountRouteTable"}, Reason: "builds each route's chain, the token decisions outside its caller gate among them (decideServiceToken, decideBrokerToken)"},
	{Function: "server.refuseLimitedToken", CalledBy: []string{"server.routeLayers", "server.liveSocketHandler", "server.refuseDocumentSocketCredential"}, Reason: "the limited-token gate, outside the caller gate: it resolves a personal token (resolvePersonalToken) before it refuses a limited one"},
	{Function: "server.resolvePersonalToken", CalledBy: []string{"server.refuseLimitedToken"}, Reads: []string{"resolvedCallerKey"}, Reason: "the resolution of a personal token outside the caller gate, by the limited-token gate, carried on the context (withResolvedCaller) so the token is looked up once a request"},
	{Function: "resolvedActor", CalledBy: []string{"isDispatchJudge", "legionPublisherRequest", "resolvedCredential"}, Reads: []string{"resolvedCallerKey"}, Reason: "the one read of the caller decided before the caller gate (resolvedCallerKey), which the limited-token gate's checks share"},
	{Function: "resolvedCredential", CalledBy: []string{"approveOnlyRequest", "delegatedRequest", "deploysOnlyRequest", "readOnlyCredential", "resultsOnlyRequest", "servesDispatchJudge", "setTokenExpiryHeader", "signInApproveRequest", "server.asOfGate"}, Reason: "the credential of the caller decided before the caller gate (resolvedActor), which the limited-token gate's checks and the as_of gate read"},
	{Function: "legionPublisherRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the Legion full-suite publisher's part of " + limitedTokenCheck},
	{Function: "isDispatchJudge", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the broker's model judge's part of " + limitedTokenCheck},
	{Function: "servesDispatchJudge", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the broker's model judge's part of " + limitedTokenCheck},
	{Function: "readOnlyCredential", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the read-only token's part of " + limitedTokenCheck},
	{Function: "approveOnlyRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the approve-only token's part of " + limitedTokenCheck},
	{Function: "delegatedRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the delegation-only token's part of " + limitedTokenCheck},
	{Function: "deploysOnlyRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the deploys-only token's part of " + limitedTokenCheck},
	{Function: "signInApproveRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the confirmed box sign-in token's part of " + limitedTokenCheck},
	{Function: "resultsOnlyRequest", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "the results token's part of " + limitedTokenCheck},
	{Function: "setTokenExpiryHeader", CalledBy: []string{"nameTokenExpiry", "server.pageLogin"}, Reason: "names a personal token's expiry from the caller decided before the caller gate (resolvedCredential); the limited-token gate (nameTokenExpiry) and the page's admission call it before anything is answered"},
	{Function: "nameTokenExpiry", CalledBy: []string{"server.refuseLimitedToken"}, Reason: "names a personal token's expiry (setTokenExpiryHeader) for the limited-token gate, in the 101 of a socket behind it too"},
	{Function: "server.routeLayers", CalledBy: []string{"server.routeHandler", "referenceReadsMux"}, Reason: "builds each route's layers around its handler, the caller gate (gateCallerScopes) and the as_of gate (asOfGate) among them"},
	{Function: "server.gateCallerScopes", CalledBy: []string{"server.routeLayers", "server.socketGate"}, Reason: "the caller gate's scope part: it resolves the caller (optionalActor) and carries the caller it admits (admittedCallerKey)"},
	{Function: "admitCaller", CalledBy: []string{"server.gateCallerScopes", "server.refuseDocumentSocketCredential"}, Reads: []string{"resolvedCallerKey"}, Reason: "carries the caller a gate admitted (admittedCallerKey) and, where no layer outside decided one, that caller as the decided one (resolvedCallerKey)"},
	{Function: "server.socketGate", CalledBy: []string{"server.liveSocketHandler", "server.documentSocketHandler"}, Reason: "builds a socket's caller gate, the gate its rule names or the route table's (gateCallerScopes)"},
	{Function: "server.asOfGate", CalledBy: []string{"server.routeLayers"}, Reads: []string{"resolvedCallerKey"}, Reason: "on a row whose caller rule admits no credential, where no caller gate runs, it reads the caller decided before it (resolvedCredential), or resolves it and carries it (withResolvedCaller) before it binds a cut"},
	{Function: "server.liveSocketHandler", CalledBy: []string{"register"}, Reason: "builds the chain of GET /ws/live, mounted beside the route table, with the broker token's decision (decideBrokerToken) outside its gate"},
	{Function: "server.callerStillResolves", CalledBy: []string{"server.liveSocketHandler", "server.whileCallerStands", "server.streamGoingAnswer", "server.streamGoingRunEvents", "server.sendFrame", "server.callerResolvesAgain"}, Reads: []string{"server.brokerTokenCheck"}, Reason: "the check of a live socket and of an event stream, for as long as it is open, and of a late body with no broker-issued token (callerResolvesAgain): it resolves the opening request's credential again (optionalActor); it gives none of them a caller"},
	{Function: "server.whileCallerStands", CalledBy: []string{"server.streamDefinition", "server.streamAskRewrite"}, Reason: "puts an event stream's question (callerStillResolves) after each read of a model aid's draft"},
	{Function: "server.sendFrame", CalledBy: []string{"server.sendGoingFrame", "server.streamGoingRunEvents"}, Reason: "asks an event stream's question (callerStillResolves) right before it writes and flushes a frame"},
	{Function: "server.sendGoingFrame", CalledBy: []string{"server.streamGoingAnswer"}, Reason: "sends a frame of an answer (sendFrame)"},
	{Function: "withoutResolvedCaller", CalledBy: []string{"server.callerStillResolves", "server.documentSocketStillResolves"}, Reads: []string{"resolvedCallerKey"}, Reason: "drops the decided caller (resolvedCallerKey) from the request a later check resolves again"},
	{Function: "server.callerResolvesAgain", CalledBy: []string{"server.lateBodyAsk"}, Reads: []string{"Deps.BrokerTokens"}, Reason: "judges a write's caller again where its body came late, outside the caller gate: the credential's resolution (callerStillResolves), or the secrets broker's answer about its token (Deps.BrokerTokens); it gives the write no caller"},
	{Function: "server.lateBodyAsk", CalledBy: []string{"server.drainBeforeAnswer"}, Reason: "what a write's body asks where bytes come late (callerResolvesAgain)"},
	{Function: "server.drainBeforeAnswer", CalledBy: []string{"server.routeLayers"}, Reason: "holds each write's body, outside its caller gate, to a credential that still resolves (lateBodyAsk)"},
	{Function: "server.documentSocketHandler", CalledBy: []string{"server.mountDocumentSocket"}, Reason: "builds the chain of " + documentSocket + ", with the broker token's decision (decideBrokerToken) outside its gate"},
	{Function: "server.refuseDocumentSocketCredential", CalledBy: []string{"callerKind.facts"}, Reason: "the gate of " + documentSocket + ": it reads the broker token's decision (optionalActor) or the page's caller (pageCallerOf)"},
	{Function: "server.documentSocketStillResolves", CalledBy: []string{"server.documentSocketHandler"}, Reads: []string{"resolvedCallerKey", "server.brokerTokenCheck"}, Reason: "the check of " + documentSocket + ", around its handler for the socket's life: it reads again the credential that admitted it (signInLogin, pageCallerOf)"},
	{Function: "server.pageCallerOf", CalledBy: []string{"server.refuseDocumentSocketCredential", "server.documentSocketStillResolves", "server.pageLogin"}, Reason: "resolves the person a page presents, a sign-in or a personal token that holds person (optionalActor), for the gate of " + documentSocket + ", its check, and GET /auth/whoami"},
	{Function: "server.pageLogin", CalledBy: []string{"server.background"}, Reason: "answers GET /auth/whoami, which the routes package serves outside the route table, the person its page presents (pageCallerOf), and names the expiry of the personal token it presents (withResolvedCaller, setTokenExpiryHeader)"},
	{Function: "server.goingGrantOf", CalledBy: []string{"server.gateRunGrant", "server.gateSignedRunGrant"}, Reads: []string{"Deps.Identity"}, Reason: "the run-create and signed-in review rules build a grant from the admitted caller's sign-in; no handler rebuilds it"},
	{Function: "server.goingGrantCaller", CalledBy: []string{"AgentListener.authorizeCall"}, Reason: "the agent listener refreshes a stored run grant outside a transaction before it handles a worker call"},
	{Function: "server.goingGrantCallerOn", CalledBy: []string{"AgentListener.authorizeCallOn", "server.keepGoingReview"}, Reason: "worker calls and review check the stored run grant under the transaction that holds the run"},
	{Function: "server.goingGrantCallerChecked", CalledBy: []string{"server.goingGrantCaller", "server.goingGrantCallerOn"}, Reason: "the stored run grant's shared reader, with membership refresh outside transactions and current-membership reads inside"},
	{Function: "server.goingSignInStands", CalledBy: []string{"server.goingGrantCallerChecked", "server.ownGoingSignInStands", "server.renewGoingApproval"}, Reads: []string{"Deps.Identity"}, Reason: "checks a stored run or approval grant's current sign-in generation and membership, including before releasing a kept success"},
	{Function: "server.ownGoingSignInStands", CalledBy: []string{"server.goingReplayReader", "server.confirmGoingSignInOn"}, Reason: "times the check of the requesting person's own sign-in (goingSignInStands) as the request's access work, for a stored reply's release and under a review, write or reversal"},
	{Function: "server.goingMembershipStands", CalledBy: []string{"server.goingGrantCallerChecked", "server.goingSignInStands"}, Reads: []string{"Deps.Identity"}, Reason: "checks the stored grant's membership through the deployment's identity resolver"},
	{Function: "server.browserPrincipal", CalledBy: []string{"server.githubAccount", "server.linkedConnection"}, Reads: []string{"Deps.Identity"}, Reason: "the one read, through the identity resolver (Deps.Identity), of what the admitted caller does not carry: the verified principal that a browser's own credential names for the person the gate admitted, for a GitHub account to link (githubAccount) and for the snippet its account reads (linkedConnection)"},
	{Function: "server.linkedConnection", CalledBy: []string{"server.snippetReader"}, Reason: "reads the GitHub account linked to the verified principal of the person at a browser the gate admitted (browserPrincipal), for the snippet it reads"},
	{Function: "server.currentBrowserSession", CalledBy: []string{"server.postPushSubscription"}, Reads: []string{"Deps.Identity"}, Reason: "the one read, through the identity resolver (Deps.Identity), of what the admitted caller does not carry: whether the browser session the request presents is its person's current one, under which a push subscription is stored"},
	{Function: "register", CalledBy: []string{"Register"}, Reads: []string{"server.brokerTokenCheck"}, Reason: "mounts the routes and sockets of the process's roles, and sets the sockets' check of a broker token (brokerTokenCheck, brokerTokenStillLive)"},
	{Function: "server.mountRouteTable", CalledBy: []string{"register"}, Reason: "mounts every route of the table, each behind its chain (routeHandler), in a process whose roles include api"},
	{Function: "server.mountDocumentSocket", CalledBy: []string{"register"}, Reason: "mounts " + documentSocket + ", behind its chain (documentSocketHandler), in a process whose roles include rooms"},
	{Function: "server.gateRunGrant", CalledBy: []string{"callerKind.facts"}, Reason: "callerPersonalCredential's late part: it builds the run's grant once from the admitted caller (goingGrantOf) and hands it to the run's create"},
	{Function: "server.gateSignedRunGrant", CalledBy: []string{"callerKind.facts"}, Reason: "the sign-in-only rule's late part builds and carries the admitted browser's grant before key lookup and the handler"},
	{Function: "AgentListener.authorizeCall", CalledBy: []string{"AgentListener.claimOne", "AgentListener.step", "AgentListener.call", "AgentListener.decisionCall"}, Reason: "the agent listener's gate of a command-bar agent's calls, which no route's gate runs: it decides the run's caller from its stored grant (authorizeCallOn)"},
	{Function: "AgentListener.authorizeCallOn", CalledBy: []string{"AgentListener.planCall", "AgentListener.callApprovedRow", "AgentListener.finishGoingCall", "AgentListener.refreshGoingRow"}, Reason: "checks a worker call's stored grant under the transaction holding its plan or effects"},
	{Function: "AgentListener.serveRead", CalledBy: []string{"AgentListener.checkSavedRead", "AgentListener.routeCall"}, Reads: []string{"resolvedCallerKey"}, Reason: "serves a command-bar agent's read through the route chain as the run's person: it carries the caller it decided from the run's grant (resolvedCallerKey) to that chain's caller gate, which admits it"},
	{Function: "AgentListener.routeCall", CalledBy: []string{"AgentListener.call"}, Reason: "sends a command-bar agent's read through the route chain as the run's person (serveRead)"},
	{Function: "AgentListener.checkSavedRead", CalledBy: []string{"AgentListener.blockCall", "AgentListener.claimOne"}, Reason: "reads a command-bar agent's saved evidence again through the route chain as the run's person (serveRead)"},
	{Function: "server.serveGoingWrite", CalledBy: []string{"AgentListener.callApprovedRow", "server.undoGoingEffect"}, Reads: []string{"resolvedCallerKey"}, Reason: "carries a stored-grant caller into canonical write routes, whose full routeHandler admits it before the handler"},
	{Function: "server.keepGoingReview", CalledBy: []string{"server.reviewGoingPlan"}, Reason: "checks the original run grant and the approver's current sign-in under the review transaction"},
	{Function: "server.goingReplayReader", CalledBy: []string{"server.authorizeStoredGoingPlan", "server.authorizeStoredGoingReversal"}, Reason: "rechecks the stored reply's owner and current sign-in before a key releases a saved success"},
	{Function: "server.confirmGoingSignInOn", CalledBy: []string{"server.keepGoingReview", "server.confirmGoingApproval", "server.undoGoingEffects", "server.undoGoingEffect"}, Reason: "checks a stored approval's current sign-in while the review, write or reversal holds its locks"},
	{Function: "server.renewGoingApproval", CalledBy: []string{"AgentListener.pendingGoingRows", "AgentListener.callApprovedRow"}, Reason: "refreshes an approval's stored membership outside the mutation transaction"},
	{Function: "server.confirmGoingApproval", CalledBy: []string{"AgentListener.callApprovedRow", "AgentListener.finishGoingCall"}, Reason: "checks a stored approval under the worker write's transaction"},
	{Function: "AgentListener.pendingGoingRows", CalledBy: []string{"AgentListener.claimOne"}, Reason: "checks the stored approval before releasing approved rows to a worker"},
	{Function: "AgentListener.callApprovedRow", CalledBy: []string{"AgentListener.routeCall"}, Reason: "holds the stored run grant and approval current through a canonical write and its commit"},
	{Function: "AgentListener.finishGoingCall", CalledBy: []string{"AgentListener.callApprovedRow"}, Reason: "checks the stored grant and approval before recording a failed or skipped write"},
	{Function: "AgentListener.refreshGoingRow", CalledBy: []string{"AgentListener.callApprovedRow"}, Reason: "checks the stored grant before a changed proposal returns for review"},
	{Function: "server.undoGoingEffects", CalledBy: []string{"server.reverseGoingRun"}, Reason: "checks the approval's current sign-in before releasing reversal results"},
	{Function: "server.undoGoingEffect", CalledBy: []string{"server.undoGoingEffects"}, Reason: "checks the approval's sign-in under the canonical reversal write's locks"},
}

// Exempt are the functions an entry of Allowed names as callers that need no entry of their own,
// each with the reason: a mount that serves no request itself, a helper whose callee's entry
// permits its one read, a terminal route that checks a stored run or approval grant rather than
// the request's credential, an event stream that asks whether the credential that opened it still
// resolves, or the agent listener's own gate for an agent's message.
var Exempt = []Entry{
	{Function: "Register", Reason: "mounts every route and socket on the caller's mux (register)"},
	{Function: "server.background", Reason: "wires the work Register answers beside the routes, GET /auth/whoami's person (pageLogin) among it, and serves no request itself"},
	{Function: "referenceReadsMux", Reason: "mounts each record's single read for the read of several records (routeLayers)"},
	{Function: "callerKind.facts", Reason: "names the document socket's credential rule (refuseDocumentSocketCredential) as the socket gate of callerPageOrBrokerToken, and callerPersonalCredential's late part (gateRunGrant)"},
	{Function: "server.githubAccount", Reason: "links a GitHub account to the verified principal of the person at a browser its route's rule admitted (browserPrincipal)"},
	{Function: "server.snippetReader", Reason: "reads a snippet through the GitHub account linked to the verified principal of the person at a browser the gate admitted (linkedConnection)"},
	{Function: "server.streamDefinition", Reason: "GET /definitions/{id}/stream, which ends once the credential that opened it no longer resolves (whileCallerStands)"},
	{Function: "server.streamAskRewrite", Reason: "the stream of a Rewrite's draft, which ends once the credential that opened it no longer resolves (whileCallerStands)"},
	{Function: "server.streamGoingAnswer", Reason: "the stream of an answer, which ends once the credential that opened it no longer resolves (callerStillResolves)"},
	{Function: "server.streamGoingRunEvents", Reason: "the stream of a command run's events, which ends once the credential that opened it no longer resolves (callerStillResolves)"},
	{Function: "server.postPushSubscription", Reason: "stores a push subscription under the current browser session of the person at a browser its route's rule admitted (currentBrowserSession)"},
	{Function: "AgentListener.claimOne", Reason: agentMessage},
	{Function: "AgentListener.step", Reason: agentMessage},
	{Function: "AgentListener.call", Reason: agentMessage},
	{Function: "AgentListener.decisionCall", Reason: agentMessage},
	{Function: "AgentListener.blockCall", Reason: agentMessage},
	{Function: "AgentListener.planCall", Reason: agentMessage},
	{Function: "server.reviewGoingPlan", Reason: "the route's admitted person reviews the stored run and approval grants, not the request's credential"},
	{Function: "server.authorizeStoredGoingPlan", Reason: "the keyed replay checks the stored run and approval before releasing its saved success"},
	{Function: "server.authorizeStoredGoingReversal", Reason: "the keyed replay checks the stored run and approval before releasing its saved reversal"},
	{Function: "server.reverseGoingRun", Reason: "the route's admitted person reverses effects under the stored approval's current sign-in"},
}

// RuleDecisions are the functions of package api that decide a caller rule, each with the
// functions that may call it: the gate that decides the rule, so no handler decides it again.
var RuleDecisions = []Entry{
	{Function: "listsServiceAccount", CalledBy: []string{"callerKind.facts", "server.holdToSightClass"}, Reason: "callerProjectRepositoryReader, callerAccessAccount and callerSessionMoveConsumer (a service-account token DISPATCH_PROJECT_REPOSITORY_READERS, DISPATCH_ACCESS_ACCOUNTS or DISPATCH_SESSION_MOVE_CONSUMERS lists), and the sight gate's reach of the membership answer for the second"},
	{Function: "provesBoxSession", CalledBy: []string{"callerKind.facts"}, Reason: "callerBoxSession (a session's own box sign-in token)"},
	{Function: "provesServiceAlone", CalledBy: []string{"callerKind.facts"}, Reason: "callerServiceAlone (a verified service-account token, or the broker token of an account entry that names no person and no project)"},
	{Function: "readsExclusionRoster", CalledBy: []string{"callerKind.facts"}, Reason: "callerExclusionRosterReader (the read-only broker token of the service DISPATCH_EXCLUSION_ROSTER_READERS names for the project)"},
	{Function: "server.privacyStoreOf", CalledBy: []string{"callerKind.facts", "server.holdToSightClass"}, Reason: "callerPrivacyStore (a service account DISPATCH_PRIVACY_STORES lists, on an acknowledgement for the {store} it names), and the sight gate's reach of a privacy store"},
	{Function: "refusesAllButAnAdmin", CalledBy: []string{"callerKind.facts"}, Reason: "callerAdmin and callerAdminApprove (an administrator on their own sign-in)"},
}

const (
	apiPackage    = routes.APIPackage
	callerKey     = "resolvedCallerKey"
	deps          = "Deps"
	serverType    = "server"
	identity      = "Identity"
	cacheField    = "IdentityCache"
	packageLevel  = "a package-level declaration"
	keyRead       = "reads " + callerKey + "{} from the request's context"
	keyWritten    = "writes " + callerKey + "{} on the request's context"
	keyNamed      = "names " + callerKey + "{}, the context key of a caller decided before the gate"
	allowedList   = "callerreads.Allowed"
	exemptList    = "callerreads.Exempt"
	decisionsList = "callerreads.RuleDecisions"
)

var (
	verifiers    = []string{identity, cacheField, "AgentTokens", "OIDC", "BrokerTokens"}
	serverChecks = []string{"brokerTokenCheck"}
	cacheDrops   = []string{"ForgetToken", "ForgetAll"}
)

type found struct {
	at     token.Pos
	what   string
	kind   string
	callee *types.Func
	called bool
}

type declaration struct {
	name   string
	at     token.Pos
	object *types.Func
	found  []found
}

func run(pass *analysis.Pass, allowed, exempt, decisions []Entry) {
	if pass.Pkg.Path() != apiPackage {
		return
	}
	key, _ := pass.Pkg.Scope().Lookup(callerKey).(*types.TypeName)
	if key == nil {
		report.Absence(pass, token.NoPos, "package api declares no type %s, so the rule cannot see a caller decided before the gate", callerKey)
	}
	fields := map[*types.Var]string{}
	for owner, names := range map[string][]string{deps: verifiers, serverType: serverChecks} {
		declared := fieldsOf(pass.Pkg, owner)
		for _, name := range names {
			if declared[name] == nil {
				report.Absence(pass, token.NoPos, "package api declares no field %s.%s, so the rule cannot see a read of that credential verifier", owner, name)
				continue
			}
			fields[declared[name]] = owner + "." + name
		}
	}

	var declarations []*declaration
	byName := map[string]*declaration{}
	byObject := map[*types.Func]*declaration{}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, decl := range file.Decls {
			d := &declaration{name: packageLevel}
			if fn, ok := decl.(*ast.FuncDecl); ok {
				d.name, d.at = astread.FuncName(fn), fn.Pos()
				d.object, _ = pass.TypesInfo.Defs[fn.Name].(*types.Func)
				byName[d.name] = d
				if d.object != nil {
					byObject[d.object] = d
				}
			}
			d.found = sitesOf(pass, decl, key, fields)
			declarations = append(declarations, d)
		}
	}

	listOf := func(list []Entry) map[string]Entry {
		named := map[string]Entry{}
		for _, entry := range list {
			named[entry.Function] = entry
		}
		return named
	}
	entries, exempted, decided := listOf(allowed), listOf(exempt), listOf(decisions)
	holdsSite := map[string]bool{}
	for _, d := range declarations {
		entry, listed := entries[d.name]
		for _, f := range d.found {
			if f.callee == nil {
				holdsSite[d.name] = true
				switch {
				case !listed:
					report.Reportf(pass, f.at, "%s resolves the request's caller (%s), and no entry of %s names it: "+
						"a layer behind the caller gate reads the caller it admitted (admittedCallerOf), or the function is the gate, runs before it or around it, or reads what the admitted caller does not carry, and states why in Allowed",
						d.name, f.what, allowedList)
				case len(entry.Reads) == 0:
					report.Reportf(pass, f.at, "%s %s, and its entry of %s permits no direct reads", d.name, f.what, allowedList)
				case !slices.Contains(entry.Reads, f.kind):
					report.Reportf(pass, f.at, "%s %s, and its entry of %s holds it to reading %s", d.name, f.what, allowedList, strings.Join(entry.Reads, ", "))
				}
				continue
			}
			if f.callee == d.object || byObject[f.callee] == nil {
				continue
			}
			callee := byObject[f.callee].name
			what := "takes " + callee + " as a value"
			if f.called {
				what = "calls " + callee
			}
			if decision, ok := decided[callee]; ok && !slices.Contains(decision.CalledBy, d.name) {
				report.Reportf(pass, f.at, "%s %s, which decides the caller rule %s; only %s call it, so no handler decides again what the route's rule decided",
					d.name, what, decision.Reason, strings.Join(decision.CalledBy, ", "))
			}
			calleeEntry, resolves := entries[callee]
			if !resolves {
				continue
			}
			holdsSite[d.name] = true
			_, exemptCaller := exempted[d.name]
			switch {
			case !slices.Contains(calleeEntry.CalledBy, d.name):
				callers := "names no caller"
				if len(calleeEntry.CalledBy) > 0 {
					callers = "names its callers " + strings.Join(calleeEntry.CalledBy, ", ")
				}
				report.Reportf(pass, f.at, "%s %s, which resolves the request's caller, and its entry of %s %s: "+
					"a layer behind the caller gate reads the caller it admitted (admittedCallerOf), or the entry names this function and why it may call it",
					d.name, what, allowedList, callers)
			case !listed && !exemptCaller:
				report.Reportf(pass, f.at, "%s resolves the request's caller (%s), which names it as a caller, and neither %s nor %s names it: "+
					"a caller of a resolver holds an entry of its own, whose callers its entry names, unless callerreads.Exempt names it, as its comment says",
					d.name, what, allowedList, exemptList)
			}
		}
	}

	callersBorneOut := func(list string, entry Entry) {
		d := byName[entry.Function]
		for _, name := range entry.CalledBy {
			caller := byName[name]
			switch {
			case caller == nil:
				report.Absence(pass, token.NoPos, "%s names %s as a caller of %s, which no non-test file of package api declares: drop the name, or name the function it is now", list, name, entry.Function)
			case d != nil && d.object != nil && !slices.ContainsFunc(caller.found, func(f found) bool { return f.callee == d.object }):
				report.Absence(pass, caller.at, "%s names %s as a caller of %s, which it does not call: drop the name", list, name, entry.Function)
			}
		}
	}
	for _, entry := range allowed {
		switch d := byName[entry.Function]; {
		case d == nil:
			report.Absence(pass, token.NoPos, "%s names %s, which no non-test file of package api declares: drop the entry, or name the function that resolves the caller now", allowedList, entry.Function)
			continue
		case !holdsSite[entry.Function]:
			report.Absence(pass, d.at, "%s names %s, which resolves no caller: drop the entry", allowedList, entry.Function)
		}
		callersBorneOut(allowedList, entry)
	}
	named := map[string]bool{}
	for _, entry := range allowed {
		for _, name := range entry.CalledBy {
			named[name] = true
		}
	}
	for _, entry := range exempt {
		switch d := byName[entry.Function]; {
		case d == nil:
			report.Absence(pass, token.NoPos, "%s names %s, which no non-test file of package api declares: drop the name", exemptList, entry.Function)
		case !named[entry.Function]:
			report.Absence(pass, d.at, "%s names %s, which no entry of %s names as a caller: drop the name", exemptList, entry.Function, allowedList)
		}
	}
	for _, decision := range decisions {
		if byName[decision.Function] == nil {
			report.Absence(pass, token.NoPos, "%s names %s, which no non-test file of package api declares: drop the entry, or name the function that decides the rule now", decisionsList, decision.Function)
			continue
		}
		callersBorneOut(decisionsList, decision)
	}
}

func fieldsOf(pkg *types.Package, name string) map[string]*types.Var {
	fields := map[string]*types.Var{}
	named, ok := pkg.Scope().Lookup(name).(*types.TypeName)
	if !ok {
		return fields
	}
	var walk func(types.Type)
	walk = func(of types.Type) {
		structure, ok := of.Underlying().(*types.Struct)
		if !ok {
			return
		}
		for field := range structure.Fields() {
			if field.Embedded() {
				walk(field.Type())
				continue
			}
			fields[field.Name()] = field
		}
	}
	walk(named.Type())
	return fields
}

func sitesOf(pass *analysis.Pass, decl ast.Decl, key *types.TypeName, fields map[*types.Var]string) []found {
	var sites []found
	argument := map[ast.Expr]string{}
	called := map[*ast.Ident]bool{}
	dropped := map[*ast.SelectorExpr]bool{}
	isKey := func(expression ast.Expr) bool {
		return key != nil && types.Identical(pass.TypesInfo.TypeOf(expression), key.Type())
	}
	keySite := func(expression ast.Expr) {
		what, used := argument[expression]
		if !used {
			what = keyNamed
		}
		sites = append(sites, found{at: expression.Pos(), what: what, kind: callerKey})
	}
	ast.Inspect(decl, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if method, ok := ast.Unparen(node.Fun).(*ast.SelectorExpr); ok && slices.Contains(cacheDrops, method.Sel.Name) {
				if receiver, ok := ast.Unparen(method.X).(*ast.SelectorExpr); ok {
					if selection, ok := pass.TypesInfo.Selections[receiver]; ok && fields[asVar(selection.Obj())] == deps+"."+cacheField {
						dropped[receiver] = true
					}
				}
			}
			callee := calledIdent(node.Fun)
			if callee == nil {
				break
			}
			called[callee] = true
			switch {
			case callee.Name == "Value" && len(node.Args) == 1:
				argument[ast.Unparen(node.Args[0])] = keyRead
			case len(node.Args) == 3 && isContextWithValue(pass.TypesInfo.Uses[callee]):
				argument[ast.Unparen(node.Args[1])] = keyWritten
			}
		case *ast.CompositeLit:
			if isKey(node) {
				keySite(node)
			}
		case *ast.SelectorExpr:
			if selection, ok := pass.TypesInfo.Selections[node]; ok && !dropped[node] {
				if name, verifies := fields[asVar(selection.Obj())]; verifies {
					sites = append(sites, found{at: node.Sel.Pos(), what: verifierRead(name), kind: name})
				}
			}
		case *ast.Ident:
			switch object := pass.TypesInfo.Uses[node].(type) {
			case *types.Var:
				if isKey(node) {
					keySite(node)
				}
			case *types.Func:
				if object.Pkg() == pass.Pkg {
					sites = append(sites, found{at: node.Pos(), callee: object.Origin(), called: called[node]})
				}
			}
		}
		return true
	})
	return sites
}

func asVar(object types.Object) *types.Var {
	variable, _ := object.(*types.Var)
	return variable
}

func verifierRead(name string) string {
	switch name {
	case deps + "." + identity:
		return "reads " + name + ", the identity resolver"
	case serverType + ".brokerTokenCheck":
		return "reads " + name + ", the sockets' check of a broker token"
	}
	return "reads " + name + ", a verifier of the request's credential"
}

func calledIdent(fun ast.Expr) *ast.Ident {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return fun
	case *ast.SelectorExpr:
		return fun.Sel
	}
	return nil
}

func isContextWithValue(object types.Object) bool {
	fn, ok := object.(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "context" && fn.Name() == "WithValue"
}
