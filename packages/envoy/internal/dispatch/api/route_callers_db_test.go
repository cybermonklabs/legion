package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() {
	callerRuleChecks = &callerRuleCheck{decided: callerDecided, judge: callerJudge,
		witnesses: callerWitnesses, unreached: callerWitnessUnreached, passes: []string{passGate, passMalformed, passRuleTable}}
}

const (
	passGate      = "pass (b): each refusal is the router's, before the handler, or a listed check of a request value"
	passMalformed = "pass (c): a caller the router refuses before reading its request is refused whatever its query, body and path ids"
	passRuleTable = "pass (d): each route's rule admits and refuses each caller as callerRuleTable states"
)

const (
	decisionBeforeSight = "decided difference at point 4 of dispatch://INFRA-7328/comment/1ab99368-fa98-42ea-a453-4dfe23f33cbc: " +
		"the caller gate answers a member before the sight gate"
	decisionFollowerHidden = "decided difference in class 1 of R1 of spec v11, at dispatch://INFRA-7328/comment/a38bc0d2-13ac-4fdd-9e65-305ba71f0504: " +
		"the follower rule refuses an ask that E1 marked hidden as it refuses a missing one"
	decisionDaemonPerson = "decided difference in class 2 of R1 of spec v11 (dispatch://INFRA-7328/spec#b-r-declared), " +
		"for the reason of dispatch://INFRA-7328/comment/34617589-2345-432c-9cc5-f5ea40a93c36: a Legion daemon's rule refuses " +
		"a credential that holds person before E1's layers"
	decisionBeforeActorCheck = "decided difference in class 2 of R1 of spec v11 (dispatch://INFRA-7328/spec#b-r-declared): " +
		"an early check of the rule refuses before the base's actor check"
	decisionNodeHidden = "decided difference in R1 of dispatch://INFRA-9882/spec: " +
		"the whole references read and the list of a node's lenses answer a node the caller may not read as one nobody holds"
	decisionUnkeyed = "decided difference at dispatch://INFRA-7328/comment/9c6bc8d8-141c-4c4c-98ac-8d83f33fb022: " +
		"a request with no credential gets the rule's 401 whether or not it carries an Idempotency-Key"
	decisionKeyUnnamed = "decided difference at dispatch://INFRA-7328/comment/0a781c73-b398-4c8a-aac7-f7e1500fd7e7: " +
		"the router's refusal of a keyed write names no key and stores nothing under it"
	decisionHiddenIssue = "decided difference in R3 of dispatch://INFRA-10018/spec#b-r3: " +
		"row security answers an issue that the caller does not see as a missing one"
	decisionHiddenItem = "decided difference in R6 of dispatch://INFRA-10019/spec#b-r-answers-order: " +
		"row security answers an item that the caller does not see as a missing one"
	decisionHiddenSession = "decided difference in R6 (d) of dispatch://INFRA-10019/spec#b-r-answers-order: " +
		"an upload to a session that the caller does not see is answered as one to an id that nobody has"
	decisionUnknownFollower = "decided difference in R6 (i) of dispatch://INFRA-10019/spec#b-r-answers-order: " +
		"nobody adds a follower that they see nowhere, also while every project is public"
	decisionSessionProject = "decided difference in R2 of dispatch://INFRA-10019/spec#b-r-session-writers: " +
		"what a session writes or is sent follows the project that a token of its own gave the session, and has none before"
	decisionLimitedMember = "decided difference in R1 of dispatch://INFRA-10018/spec#b-r1 and in R6 of dispatch://INFRA-10019/spec#b-r-answers-order: " +
		"a limited member reads and writes what it sees, and anything else is missing for it"
	decisionLimitedTransport = "decided difference in R3 and R7 of dispatch://INFRA-10021/spec#b-r3: " +
		"a socket admits a limited member and sends what it sees, and a session that others used does not answer it"
	decisionHiddenTranscript = "decided difference in R3 of dispatch://INFRA-10021/spec#b-r3: " +
		"a session that a credential used for a project that the caller does not see answers as one that is not there"
	decisionHiddenPerson = "decided difference in R2 of dispatch://INFRA-10020/spec#b-r-answers: " +
		"a person whom nothing that the caller sees names is answered as one whom nobody knows"
	decisionUnseenAgentMark = "decided difference in R2 of dispatch://INFRA-10020/spec#b-r-answers: " +
		"a person's mark on an agent is taken only where the writer can see that agent"
)

type callerOutcome struct {
	status int
	code   apicode.Code
	keyed  bool
}

var callersOutsideTheProject = []string{"account-entry", "daemon-other", "outsider", "personal-noscope", "personal-person",
	"personal-person-approve", "personal-person-login", "service-only", "service-only-login", "shared"}

var callersUnderAToken = []string{"personal-noscope", "personal-person", "personal-person-approve", "personal-person-login", "shared"}

var refusedLimitedMember = []callerOutcome{{status: http.StatusForbidden, code: apicode.RestrictedMember}}

var callerRowSecurityChanges = []struct {
	decision        string
	mounts, callers []string
	whilePublic     bool
	answered        []callerOutcome
	answers         callerOutcome
}{
	{decision: decisionHiddenIssue, callers: callersOutsideTheProject, mounts: []string{"GET /api/v1/issues/resolve"},
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionHiddenIssue, callers: callersOutsideTheProject,
		mounts:   []string{"PUT /api/v1/me/issues/{key}/state"},
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionHiddenIssue, callers: callersOutsideTheProject,
		mounts:   []string{"PATCH /api/v2/me/marks/{kind}/{id}"},
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.IssueNotFound}},
	{decision: decisionHiddenIssue, callers: callersOutsideTheProject, mounts: []string{"PATCH /api/v2/me/marks"},
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.AskNotFound}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.IssueNotFound, keyed: true}},
	{decision: decisionHiddenIssue, callers: slices.Concat(callersUnderAToken, []string{"account-entry", "outsider"}),
		mounts: []string{"POST /api/v1/issues/{key}/comments"},
		answered: []callerOutcome{{status: http.StatusBadRequest, code: apicode.ActorKind},
			{status: http.StatusNotFound, code: apicode.NotFound}},
		answers: callerOutcome{status: http.StatusNotFound, code: apicode.IssueNotFound}},
	{decision: decisionHiddenPerson, callers: callersOutsideTheProject, mounts: []string{"GET /api/v1/people/{login}/nodes"},
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionHiddenItem, callers: callersOutsideTheProject,
		mounts: []string{"GET /api/v1/agents/{session_id}/artifacts/{slug}",
			"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}"},
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.ArtifactNotFound}},
	{decision: decisionHiddenItem, callers: callersOutsideTheProject, mounts: callerOnBothVersions(http.MethodGet, "/handoffs/{id}"),
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.HandoffNotFound}},
	{decision: decisionHiddenItem, callers: callersOutsideTheProject, mounts: callerOnBothVersions(http.MethodGet, "/near-copy-checks/{id}"),
		answered: []callerOutcome{{status: http.StatusOK}}, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NearCopyCheckNotFound}},
	{decision: decisionHiddenItem, callers: callersUnderAToken,
		mounts: []string{"PATCH /api/v1/asks/{id}", "POST /api/v1/asks/{id}/resolve",
			"PUT /api/v1/asks/{id}/followers/{session_id}", "DELETE /api/v1/asks/{id}/followers/{session_id}"},
		answered: []callerOutcome{{status: http.StatusBadRequest, code: apicode.ActorKind}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionHiddenItem, callers: []string{"account-entry", "personal-noscope", "shared"},
		mounts:   []string{"PATCH /api/v2/asks/{id}", "PUT /api/v2/asks/{id}/state"},
		answered: []callerOutcome{{status: http.StatusForbidden, code: apicode.OAuthScopeRequired}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.AskNotFound}},
	{decision: decisionSessionProject, callers: []string{"session-own", "session-other"}, mounts: callerOnBothVersions(http.MethodPost, "/broadcasts"),
		answered: []callerOutcome{{status: http.StatusCreated}},
		answers:  callerOutcome{status: http.StatusForbidden, code: apicode.SessionProjectHidden, keyed: true}},
	{decision: decisionSessionProject, callers: []string{"session-other"}, mounts: []string{"POST /api/v2/agents/{session_id}/messages"},
		answered: []callerOutcome{{status: http.StatusCreated}},
		answers:  callerOutcome{status: http.StatusForbidden, code: apicode.SessionProjectHidden, keyed: true}},
	{decision: decisionSessionProject, callers: callersUnderAToken, mounts: []string{"POST /api/v1/messages/{id}/deliveries/{attempt}/accept"},
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.MessageNotFound}},
		answers:  callerOutcome{status: http.StatusOK, keyed: true}},
	{decision: decisionSessionProject, callers: []string{"daemon", "job", "session-other"},
		mounts:   []string{"POST /api/v1/messages/{id}/deliveries/{attempt}/accept"},
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.MessageNotFound}},
		answers:  callerOutcome{status: http.StatusForbidden, code: apicode.ActorSessionMismatch, keyed: true}},
	{decision: decisionHiddenSession, callers: []string{"cookie", "iap", "outsider"},
		mounts:   callerOnBothVersions(http.MethodPost, "/agents/{session_id}/artifacts"),
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.NotFound}},
		answers:  callerOutcome{status: http.StatusCreated, keyed: true}},
	{decision: decisionHiddenSession, callers: callersUnderAToken,
		mounts:   callerOnBothVersions(http.MethodPost, "/agents/{session_id}/artifacts"),
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.NotFound}},
		answers:  callerOutcome{status: http.StatusBadRequest, code: apicode.ActorKind, keyed: true}},
	{decision: decisionUnknownFollower, whilePublic: true, mounts: []string{"PUT /api/v1/asks/{id}/followers/{session_id}"},
		callers:  []string{"cookie", "iap", "outsider", "personal-person", "personal-person-approve", "personal-person-login"},
		answered: []callerOutcome{{status: http.StatusNoContent}},
		answers:  callerOutcome{status: http.StatusBadRequest, code: apicode.FollowerInput}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: []string{"GET /api/v1/issues"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusOK}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts: slices.Concat([]string{"GET /api/v1/issues/resolve", "PUT /api/v1/me/asks/{id}/snooze",
			"GET /api/v1/block-links", "GET /api/v1/people/{login}/nodes"},
			callerOnBothVersions(http.MethodGet, "/references"), callerOnBothVersions(http.MethodGet, "/lenses")),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: []string{"PUT /api/v1/asks/{id}/asked-of"},
		answered: []callerOutcome{{status: http.StatusBadRequest, code: apicode.AssigneeNotAllowed}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: callerOnBothVersions(http.MethodPost, "/definitions"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound, keyed: true}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts:   []string{"PUT /api/v1/me/issues/{key}/state"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts:   []string{"PATCH /api/v2/me/marks/{kind}/{id}"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.IssueNotFound}},
	{decision: decisionUnseenAgentMark, callers: []string{"restricted"}, whilePublic: true,
		mounts:   []string{"PUT /api/v1/me/agents/{session_id}/state", "PATCH /api/v2/me/marks"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusBadRequest, code: apicode.InvalidState}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: []string{"POST /api/v1/issues/{key}/comments"},
		answered: []callerOutcome{{status: http.StatusNotFound, code: apicode.NotFound}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.IssueNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts: []string{"GET /api/v1/agents/{session_id}/artifacts/{slug}", "GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
			"GET /api/v1/me/documents/{id}/read", "PUT /api/v1/me/documents/{id}/read", "GET /api/v2/me/marks/{kind}/{id}",
			"GET /api/v2/block-links"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.ArtifactNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts:   []string{"GET /api/v1/priorities/{id}/history", "GET /api/v2/priorities/{id}/acts"},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.PriorityNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: callerOnBothVersions(http.MethodGet, "/broadcasts/{id}"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.BroadcastNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: callerOnBothVersions(http.MethodGet, "/handoffs/{id}"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.HandoffNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts:   callerOnBothVersions(http.MethodGet, "/near-copy-checks/{id}"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound, code: apicode.NearCopyCheckNotFound}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true, mounts: callerOnBothVersions(http.MethodPost, "/broadcasts"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusBadRequest, code: apicode.BroadcastEmpty, keyed: true}},
	{decision: decisionLimitedMember, callers: []string{"restricted"}, whilePublic: true,
		mounts:   callerOnBothVersions(http.MethodPost, "/search-records/{id}/opened-hits"),
		answered: []callerOutcome{{status: http.StatusForbidden, code: apicode.SearchRecordNotYours}},
		answers:  callerOutcome{status: http.StatusNotFound, code: apicode.SearchRecordNotFound}},
	{decision: decisionHiddenTranscript, callers: []string{"outsider"},
		mounts:   callerOnBothVersions(http.MethodPost, "/agents/{session_id}/interrupts"),
		answered: []callerOutcome{{status: http.StatusOK}},
		answers:  callerOutcome{status: http.StatusConflict, code: apicode.AgentNoAnswer, keyed: true}},
	{decision: decisionHiddenTranscript, callers: []string{"outsider"},
		mounts:   callerOnBothVersions(http.MethodGet, "/agents/{session_id}/stream/history"),
		answered: []callerOutcome{{status: http.StatusOK}},
		answers:  callerOutcome{status: http.StatusConflict, code: apicode.AgentHistoryNoAnswer}},
	{decision: decisionLimitedTransport, callers: []string{"restricted"}, whilePublic: true,
		mounts:   callerOnBothVersions(http.MethodPost, "/agents/{session_id}/interrupts"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusConflict, code: apicode.AgentNoAnswer, keyed: true}},
	{decision: decisionLimitedTransport, callers: []string{"restricted"}, whilePublic: true,
		mounts:   callerOnBothVersions(http.MethodGet, "/agents/{session_id}/stream/history"),
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusConflict, code: apicode.AgentHistoryNoAnswer}},
	{decision: decisionLimitedTransport, callers: []string{"restricted"}, whilePublic: true, mounts: []string{liveSocketRoute},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusSwitchingProtocols}},
	{decision: decisionLimitedTransport, callers: []string{"restricted"}, whilePublic: true, mounts: []string{documentSocketRoute},
		answered: refusedLimitedMember, answers: callerOutcome{status: http.StatusNotFound}},
}

func callerOnBothVersions(method, pattern string) []string {
	return []string{method + " /api/v1" + pattern, method + " /api/v2" + pattern}
}

func (mount callerMount) answered(want callerAnswer, outcomes []callerOutcome) bool {
	return slices.ContainsFunc(outcomes, func(outcome callerOutcome) bool {
		return want.Status == outcome.status && want.Code == mount.outcomeCode(outcome)
	})
}

func (mount callerMount) outcomeCode(outcome callerOutcome) string {
	if outcome.code.IsZero() {
		return ""
	}
	return mount.codeName(outcome.code)
}

func (mount callerMount) changedTo(reply callerReply, outcome callerOutcome) callerReply {
	changed := callerReply{status: outcome.status, code: mount.outcomeCode(outcome), connection: reply.connection,
		namesKey: outcome.keyed, namesExpiry: reply.namesExpiry}
	if outcome.status < http.StatusBadRequest {
		changed.cacheControl = reply.cacheControl
	}
	if outcome.status == http.StatusSwitchingProtocols {
		changed.connection = "Upgrade"
	}
	return changed
}

func callerDecided(mount callerMount, kind capturedCaller, want callerAnswer, got callerReply, base, public, backlinks func(string) (callerAnswer, bool)) (string, callerReply, bool) {
	for _, change := range callerRowSecurityChanges {
		if slices.Contains(change.mounts, mount.name()) && slices.Contains(change.callers, kind.id) &&
			(change.whilePublic || want.Projects == "") && mount.answered(want, change.answered) {
			return change.decision, mount.changedTo(want.reply(), change.answers), true
		}
	}
	if kind.id == "restricted" && mount.route.Sight == sightFiltered && mount.answered(want, refusedLimitedMember) {
		if outsider, ok := base("outsider"); ok {
			return decisionLimitedMember, outsider.reply(), true
		}
	}
	rule := mount.rule()
	if slices.Contains(readsOfANamedNode, mount.name()) && want.Status == http.StatusOK {
		if issue, ok := backlinks(kind.id); ok && issue.Status == http.StatusNotFound {
			missing := want.reply().refusedAs(callerReply{status: http.StatusNotFound, code: mount.codeName(apicode.NotFound)})
			missing.cacheControl = ""
			return decisionNodeHidden, missing, true
		}
	}
	switch kind.id {
	case "restricted", "outsider":
		sight := want.Status == http.StatusNotFound ||
			want.Status == http.StatusForbidden && want.Code == mount.codeName(apicode.RestrictedMember)
		if browser, refused := mount.refusesAlicesBrowser(base); sight && refused {
			return decisionBeforeSight, want.reply().refusedAs(browser), true
		}
	case "personal-person", "personal-person-login", "personal-person-approve", "person-elsewhere":
		decision := ""
		switch {
		case want.Status == http.StatusForbidden && want.Code == mount.codeName(apicode.ActorSessionMismatch):
			decision = decisionBeforeActorCheck
		case want.Status == http.StatusNotFound && want.Code == mount.codeName(apicode.IssueNotFound):
			decision = decisionDaemonPerson
		}
		if browser, refused := mount.refusesAlicesBrowser(base); daemonRule(rule.Kind) && decision != "" && refused {
			return decision, want.reply().refusedAs(browser), true
		}
	case "none-unkeyed":
		if keyed, ok := base("none"); ok && keyed.Status == http.StatusUnauthorized && keyed.reply() != want.reply() {
			return decisionUnkeyed, want.reply().refusedAs(keyed.reply()), true
		}
	}
	if code := rule.refusalCode(); want.Status == http.StatusNotFound && want.Projects == "" && !code.IsZero() && new(server).heldByTheHiddenTargetCheck(mount.route) {
		if seen, ok := public(kind.id); ok && seen.Status == http.StatusForbidden && seen.Code == mount.codeName(code) {
			if rule.Kind == callerFollower {
				return decisionFollowerHidden, want.reply().refusedAs(seen.reply()), true
			}
			return decisionBeforeSight, want.reply().refusedAs(seen.reply()), true
		}
	}
	if expected := want.reply(); expected.namesKey && expected.status >= http.StatusBadRequest {
		expected.namesKey = false
		if got == expected {
			return decisionKeyUnnamed, expected, true
		}
	}
	return "", callerReply{}, false
}

const backlinksPattern = "/api/v1/issues/{key}/references"

var readsOfANamedNode = []string{"GET /api/v1/references", "GET /api/v2/references", "GET /api/v1/lenses", "GET /api/v2/lenses"}

func (reply callerReply) refusedAs(refusal callerReply) callerReply {
	reply.status, reply.code, reply.namesKey = refusal.status, refusal.code, false
	return reply
}

func (mount callerMount) refusesAlicesBrowser(base func(string) (callerAnswer, bool)) (callerReply, bool) {
	rule := mount.rule()
	code := rule.refusalCode()
	browser, ok := base("cookie")
	if !ok || code.IsZero() || rule.refusalIsLate(true) || browser.Status != http.StatusForbidden || browser.Code != mount.codeName(code) {
		return callerReply{}, false
	}
	return browser.reply(), true
}

func (mount callerMount) rule() callerRule {
	if mount.socket {
		return declaredSocket(mount.pattern).Caller
	}
	return mount.route.Caller
}

func (mount callerMount) codeName(code apicode.Code) string {
	name, _, _ := codePair(cmp.Or(mount.route.Version, apiV1), code)
	return name
}

type callerCredential struct {
	resolves, person, hidden bool
	session                  bool
	admission, ruleAdmission callerAdmission
	unasked                  error
}

func (w *callerWorld) credentialOf(t *testing.T, mount callerMount, kind capturedCaller, built callerBuilt) callerCredential {
	t.Helper()
	call, resolves := w.callOf(t, mount, kind, built.send, built.target)
	if !resolves {
		return callerCredential{}
	}
	credential := callerCredential{resolves: true, person: call.holds(model.ScopePerson), hidden: call.hidden, session: provesControllerSession(call.actor)}
	credential.admission = call.admission(w, mount)
	asked := kind.present(t, w, built.send.rekeyed(), built.target)
	for name, value := range call.path {
		asked.SetPathValue(name, value)
	}
	route := mount.route
	if mount.socket {
		route = apiRoute{routeRow: routeRow{Method: mount.method, Pattern: mount.pattern, Caller: mount.rule()}}
	}
	if route.decoded() {
		decoded, err := decodeV2Request(asked, route)
		if err != nil {
			credential.unasked = fmt.Errorf("the route's decoder refuses the request: %w", err)
			return credential
		}
		asked = decoded
	}
	credential.ruleAdmission = callerExpect(w.served.callerRuleAdmits(route, asked, call.actor, call.human))
	return credential
}

// hiddenMessage reads the message that an attempt's path names as the tables' owner, and names its project where the
// caller does not see it. Which caller comes before in the walk decides whether the addressed session has a project.
func (w *callerWorld) hiddenMessage(t *testing.T, mount callerMount, kind capturedCaller, built callerBuilt) (string, bool) {
	t.Helper()
	if !mount.acceptsAttempt() {
		return "", false
	}
	call, resolves := w.callOf(t, mount, kind, built.send, built.target)
	if !resolves {
		return "", false
	}
	var project *string
	if err := w.database.Pool.QueryRow(context.Background(), `select project_key from messages where id = $1::uuid`,
		mount.pathValue(built.send.target, "{id}")).Scan(&project); err != nil {
		t.Fatalf("read the project of the message that %s names: %v", built.send.target, err)
	}
	return deref(project), project != nil && !viewerReads(call.viewer, *project)
}

var limitedTokenRefusals = []apicode.Code{apicode.ReadOnlyToken, apicode.AsOfTokenNotServed, apicode.ResultsOnlyToken, apicode.ApproveOnlyToken, apicode.DeploysOnlyToken}

func (mount callerMount) routerRefusal(reply callerReply, credential callerCredential) (string, bool) {
	switch {
	case !credential.resolves && reply.status == http.StatusUnauthorized:
		return "a credential that does not resolve, 401", true
	case !credential.resolves:
		return "", false
	case reply.status == http.StatusConflict && reply.code == mount.codeName(apicode.LoginChanged):
		return "the login check of a write, 409 " + reply.code, true
	case reply.status == http.StatusForbidden && reply.code == mount.codeName(apicode.SignInRequired):
		return "the sign-in check of a write, 403 " + reply.code, true
	case reply.status == http.StatusForbidden && reply.code == mount.codeName(apicode.ApproveOnlyToken) && mount.route.ApproveOnly:
		return "the approve-only gate of a state or an ask's kind, 403 " + reply.code, false
	case reply.status == http.StatusForbidden && slices.ContainsFunc(limitedTokenRefusals, func(code apicode.Code) bool { return reply.code == mount.codeName(code) }):
		return "the limited-token gate, 403 " + reply.code, true
	}
	if refusal, own := mount.refusedByRule(reply, credential); refusal != "" {
		return refusal, !own || credential.admission != callerRefusesLate
	}
	switch {
	case reply.status != http.StatusForbidden:
	case reply.code == mount.codeName(apicode.ProjectScope) || reply.code == mount.codeName(apicode.ProjectScopeDeployment):
		return "the project check, 403 " + reply.code, false
	case reply.code == mount.codeName(apicode.RestrictedMember):
		return "the sight gate, 403 " + reply.code, false
	}
	return "", false
}

func (mount callerMount) refusedByRule(reply callerReply, credential callerCredential) (string, bool) {
	rule := mount.rule()
	switch {
	case reply.status == http.StatusUnauthorized && mount.socket && mount.pattern == documentSocketPath.Pattern() && credential.admission != callerAdmits:
		return "the caller rule, 401", false
	case reply.status != http.StatusForbidden:
		return "", false
	}
	switch {
	case reply.code == mount.codeName(apicode.OAuthScopeRequired) && rule.alternative() == controllerRule && credential.session:
		return "the caller rule's controller gate, 403 " + reply.code + " of a scope it needs", true
	case reply.code == mount.codeName(apicode.OAuthScopeRequired):
		for _, scope := range rule.scopes() {
			if reply.challenge == insufficientScopeChallenge(scope) {
				return "the caller rule, 403 " + reply.code + " of a scope it needs", false
			}
		}
	case reply.code == mount.codeName(apicode.SessionScope) && rule.Kind == callerOwnSession:
		return "the caller rule, 403 " + reply.code, false
	}
	if code := rule.refusalCode(); !code.IsZero() && reply.code == mount.codeName(code) {
		if credential.admission == callerAdmits {
			return "", false
		}
		return "the caller rule, its own 403 " + reply.code, true
	}
	if reply.code == mount.codeName(apicode.OAuthScopeRequired) && rule.Kind == callerPersonalCredential &&
		reply.challenge == insufficientScopeChallenge(model.ScopePerson) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.code + " of the person scope its late part needs", true
	}
	if reply.code == mount.codeName(apicode.IssueCreateScopeRequired) && rule.Kind == callerProjectDaemon &&
		reply.challenge == insufficientScopeChallenge(model.ScopeIssueCreate) && credential.admission != callerAdmits {
		return "the caller rule, 403 " + reply.code + " of the issue-create scope its late part needs", true
	}
	return "", false
}

type callerVerified struct {
	identity.PrincipalIdentity
	login string
}

func (i callerVerified) Principal(r *http.Request, email string) (auth.Principal, bool, error) {
	if email == i.login {
		return auth.Principal{Issuer: callerPrincipal.Issuer, Subject: "callers-subject-" + email}, true, nil
	}
	return i.PrincipalIdentity.Principal(r, email)
}

func callerJudge(t *testing.T, run *callerRun, w *callerWorld, mount callerMount, kind capturedCaller, built callerBuilt, want callerReply) {
	t.Helper()
	rule := mount.rule()
	row := callerAnswer{Method: mount.method, Pattern: mount.pattern, Caller: kind.id,
		Hooks: callerSetting(w.server.hooks), IssueCreateScope: w.server.issueCreateScopeSetting(), Projects: w.server.projectsSetting()}
	where := row.where()
	var probed struct {
		sent  bool
		reply callerReply
		ran   int
		key   string
	}
	probe := func() (callerReply, int, string) {
		if !probed.sent {
			request := kind.present(t, w, built.send.rekeyed(), built.target)
			probed.sent, probed.key = true, request.Header.Get(contracts.IdempotencyKeyHeader)
			probed.reply, probed.ran = w.probe(t, mount, request)
		}
		return probed.reply, probed.ran, probed.key
	}
	credential := w.credentialOf(t, mount, kind, built)
	unclaimed := false
	if keyedMethod(mount.route) && want.status >= http.StatusBadRequest {
		reply, ran, key := probe()
		base, _ := run.baseOf(row)(kind.id)
		switch {
		case key == "":
		case ran == 0:
			if !w.keyless(t, want, built.sentKey) || !w.keyless(t, reply, key) {
				run.fail(passGate, "%s: the router refuses it, %s, and its refusal through the route's own chain, %s, names a key or leaves a row under the key its request sent",
					where, want, reply)
			} else {
				run.count(passGate, "a refusal of the router's of a keyed write, naming no key and leaving no row, "+rule.Kind.String())
			}
		case base.NamesKey && credential.hidden && w.keyless(t, want, built.sentKey):
			unclaimed = true
			run.count(passGate, "a hidden target's refusal, naming no key and leaving no row, "+rule.Kind.String())
		case base.NamesKey && !want.namesKey:
			run.fail(passGate, "%s: the base answered %s and the head %s, naming no key, which only a refusal of the router's or of a hidden target does; the route's own chain ran the handler %d times",
				where, base.reply(), want, ran)
		}
	}
	if credential.resolves {
		switch _, inTable := callerRuleTable[rule.Kind]; {
		case !inTable:
			run.fail(passRuleTable, "%s: callerRuleTable states no rule of the kind %s", where, rule.Kind)
		case credential.unasked != nil:
			run.fail(passRuleTable, "%s: the head's %s rule could not be asked: %v", where, rule.Kind, credential.unasked)
		case credential.admission != credential.ruleAdmission:
			run.fail(passRuleTable, "%s: callerRuleTable says the %s rule %s, and the head's rule %s", where, rule.Kind, credential.admission, credential.ruleAdmission)
		default:
			run.count(passRuleTable, rule.Kind.String()+" "+credential.admission.String())
		}
	}
	if kind.id != "session-own" && (want.succeeded() || want.code == mount.codeName(apicode.ActorSessionMismatch)) {
		if project, hidden := w.hiddenMessage(t, mount, kind, built); hidden {
			run.fail(passGate, "%s: it was answered %s for a message of the project %s, which the caller does not see", where, want, project)
		}
	}
	if credential.hidden && (credential.admission != callerAdmits || unclaimed) && strings.Contains(mount.pattern, "{id}") {
		id := mount.pathValue(built.send.target, "{id}")
		missing := built.send.rekeyed()
		missing.target = strings.Replace(missing.target, id, uuid.NewString(), 1)
		request := kind.present(t, w, missing, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		switch reply := w.send(t, mount, request); {
		case reply != want:
			run.fail(passGate, "%s: on an ask the caller does not see it was answered %s, and on one nobody holds (%s) %s", where, want, missing.target, reply)
		case keyedMethod(mount.route) && !w.keyless(t, reply, key):
			run.fail(passGate, "%s: on an ask nobody holds (%s) it was answered %s and left a row under the key its request sent", where, missing.target, reply)
		default:
			run.count(passGate, "a hidden ask answered as a missing one, "+rule.Kind.String())
		}
	}
	refused := want.status == http.StatusUnauthorized || want.status == http.StatusForbidden ||
		want.status == http.StatusConflict && want.code == mount.codeName(apicode.LoginChanged)
	if !refused {
		run.count(passGate, "no refusal of a caller, not judged")
		return
	}
	refusal, early := mount.routerRefusal(want, credential)
	if refusal == "" {
		vary := callerVary{w: w, mount: mount, kind: kind, built: built, sent: &callerSent{}}
		if entry, check, listed := mount.valueCheck(want); listed {
			if credential.hidden && !w.server.public && !mount.hook {
				run.count(passGate, "a check of a request value, varied where the caller sees the ask its path names")
				return
			}
			if check.unvaried != nil {
				if why := check.unvaried(t, vary); why != "" {
					run.count(passGate, "a check of a request value, not varied: "+why)
					return
				}
			}
			maker := "a handler's"
			if check.layer != nil && check.layer(mount, credential) {
				maker = "a router layer's"
				if reply, ran, _ := probe(); ran > 0 || reply != want {
					run.fail(passGate, "%s: the base answered %s, which %s gives in a layer of the router, and the route's own chain answered %s and ran the handler %d times",
						where, want, check.check, reply, ran)
					return
				}
			}
			moved := check.vary(t, vary)
			if vary.sent.unsent != "" {
				run.fail(passGate, "%s: the base answered %s, which %s gives for %s, and its value cannot be changed to one it admits: %s",
					where, want, check.check, check.value, vary.sent.unsent)
				return
			}
			answer, moves := vary.moved(t, check, moved)
			if !moves {
				run.fail(passGate, "%s: the base answered %s, which %s gives for %s, and sent with that value changed to one it admits it is answered %s, want %s",
					where, want, check.check, check.value, moved, answer)
				return
			}
			run.reach(entry, w, mount)
			run.count(passGate, maker+" check of a request value, answered "+answer+" once its value changes, "+check.check)
			return
		}
		if entry, check, listed := mount.handlerCheck(want); listed {
			if admitted := check.admit(t, vary); !admitted.succeeded() {
				run.fail(passGate, "%s: the base answered %s, which %s gives, and on a server whose state it admits it is answered %s, want a 2xx",
					where, want, check.check, admitted)
				return
			}
			run.reach(entry, w, mount)
			run.count(passGate, "a decided check of the server's own state, answered a 2xx once that state admits the caller, "+check.check)
			return
		}
		whose := "whose credential resolves"
		if !credential.resolves {
			whose = "whose credential does not resolve"
		}
		run.fail(passGate, "%s: the base answered %s to a caller %s, which is neither a refusal of the router's "+
			"(the limited-token gate, the login and sign-in checks of a write, the route's caller rule %s, the project check, the sight gate), "+
			"nor a check that callerValueChecks or callerHandlerChecks names, nor a decided difference", where, want, whose, rule.Kind)
		return
	}
	reply, ran, _ := probe()
	switch {
	case ran > 0:
		run.fail(passGate, "%s: the base answered %s, %s, and the handler ran %d times through the route's own chain", where, want, refusal, ran)
	case reply != want:
		run.fail(passGate, "%s: the base answered %s, %s, and the route's own chain answered %s", where, want, refusal, reply)
	}
	run.count(passGate, "refused by "+refusal)
	if !early {
		return
	}
	for _, spoil := range callerSpoils {
		spoiled, applies := spoil.spoil(mount, built.send.rekeyed())
		if !applies {
			continue
		}
		request := kind.present(t, w, spoiled, built.target)
		key := request.Header.Get(contracts.IdempotencyKeyHeader)
		answer, ran := w.probe(t, mount, request)
		switch {
		case ran > 0 || answer != want:
			run.fail(passMalformed, "%s with %s (%s %s): answered %s and ran its handler %d times, want %s, %s",
				where, spoil.name, spoiled.method, spoiled.target, answer, ran, want, refusal)
		case keyedMethod(mount.route) && !w.keyless(t, answer, key):
			run.fail(passMalformed, "%s with %s (%s %s): answered %s and left a row under the key its request sent", where, spoil.name, spoiled.method, spoiled.target, answer)
		}
		run.count(passMalformed, spoil.name+", "+rule.Kind.String())
	}
}

var callerSpoils = []struct {
	name  string
	spoil func(mount callerMount, send callerSend) (callerSend, bool)
}{
	{name: "a query that does not decode", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		path, query, _ := strings.Cut(send.target, "?")
		send.target = path + "?" + callerMalformedQuery
		if query != "" {
			send.target += "&" + query
		}
		return send, true
	}},
	{name: "a body that is no JSON", spoil: func(_ callerMount, send callerSend) (callerSend, bool) {
		send.body, send.raw, send.contentType = nil, []byte(callerMalformedBody), "application/json"
		return send, true
	}},
	{name: "path ids that name nothing", spoil: func(mount callerMount, send callerSend) (callerSend, bool) {
		spoiled := mount.spoiledPath(send.target)
		if spoiled == send.target {
			return send, false
		}
		send.target = spoiled
		return send, true
	}},
}

const callerMalformedQuery = asOfParameter + "=%zz&zz_undeclared=1"

const callerMalformedBody = `{"zz`

const callerSpoiledID = "zz-spoiled-0"

func (mount callerMount) spoiledPath(target string) string {
	facts := mount.rule().Kind.facts()
	decides := facts.ownSession || facts.path == "session_id"
	path, query, queried := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	for at, segment := range strings.Split(mount.pattern, "/") {
		if at >= len(values) || !strings.HasPrefix(segment, "{") || decides && segment == "{session_id}" {
			continue
		}
		if strings.HasSuffix(segment, "...}") {
			values = append(values[:at], callerSpoiledID)
			break
		}
		values[at] = callerSpoiledID
	}
	spoiled := strings.Join(values, "/")
	if queried {
		spoiled += "?" + query
	}
	return spoiled
}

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
		mux.Handle(mount.name(), w.served.documentSocketHandler(callerProbedDocuments{documentSocket: w.deps.Docs.(documentSocket), serve: counter}))
	}
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key), ran
}

func (w *callerWorld) keyless(t *testing.T, reply callerReply, key string) bool {
	t.Helper()
	if reply.namesKey {
		return false
	}
	if key == "" {
		return true
	}
	var rows int
	if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&rows); err != nil {
		t.Fatalf("count the rows under the key %s: %v", key, err)
	}
	return rows == 0
}

type callerProbedDocuments struct {
	documentSocket
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }

func daemonRule(kind callerKind) bool {
	return kind == callerLegionDaemon || kind == callerRoleHolderDaemon
}

func TestCallerDaemonMountsMatchRouteRules(t *testing.T) {
	t.Parallel()
	var daemon []string
	for _, mount := range callerMounts(t) {
		if daemonRule(mount.rule().Kind) {
			daemon = append(daemon, mount.name())
		}
	}
	slices.Sort(daemon)
	if listed := slices.Sorted(slices.Values(callerDaemonMounts)); !slices.Equal(listed, daemon) {
		t.Errorf("callerDaemonMounts names %v, and the routes whose rule is a Legion daemon's are %v", listed, daemon)
	}
}

func callerWitnesses() []callerWitness {
	var witnesses []callerWitness
	for at, check := range callerValueChecks {
		witnesses = append(witnesses, callerWitness{callerReach{callerValueEntry(at), check.witness},
			fmt.Sprintf("%s, %s (%s)", check.code.Name(), check.check, check.value)})
	}
	for at, check := range callerHandlerChecks {
		witnesses = append(witnesses, callerWitness{callerReach{callerHandlerEntry(at), check.witness},
			fmt.Sprintf("%s, %s", check.code.Name(), check.check)})
	}
	return witnesses
}

func callerWitnessUnreached(run *callerRun, witness callerWitness) {
	run.fail(passGate, "%s lists %s, and its witness, %s, held no request to it", witness.entry, witness.lists, witness.at)
}
