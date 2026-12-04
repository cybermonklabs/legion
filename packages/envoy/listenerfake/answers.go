package listenerfake

import (
	"net/http"
	"slices"
)

// Answer describes one distinct HTTP answer shape written by the fake listener: the id of its row
// in testdata/answer-inventory.tsv, the route as the real listener names it, its status and what
// its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each other,
// and every row's id to the test that brings the answer about: a contract row's to
// TestTheFakeListenerAnswersAsTheListenerDoes (cmd/listener/fake_listener_contract_test.go), a
// fake-only row's to fake_test.go.
type Answer struct {
	ID          string
	Route       string
	Status      int
	Description string
}

// Answers is every answer the fake writes (fakeAnswers), for the contract test outside the
// package, which holds each answer the fake gives to the status declared for its row.
func Answers() []Answer {
	return slices.Clone(fakeAnswers)
}

// The routes of the rows below, as the real listener names them.
const (
	routeSessions       = "GET /v1/sessions"
	routeRole           = "GET /v1/roles/{role}"
	routeRegistry       = "GET /v1/registry/{session_id}"
	routeIssueAgents    = "GET /v1/legion/agents"
	routeRoleAgents     = "GET /v1/legion/agents/roles/{role_token}"
	routeAgent          = "GET /v1/legion/agents/sessions/{session_id}"
	routeSend           = "POST /v1/messages/send"
	routeInterests      = "GET /v1/interests/"
	routeInterest       = "GET /v1/interests/{session_id}"
	routeUnsubscribe    = "POST /v1/interests/unsubscribe"
	routeSuccessors     = "GET /v1/sessions/{session_id}/successors"
	routeBusFrames      = "GET /__fixture/bus-frames"
	routeClaimRole      = "PUT /__fixture/role-claims/{role}"
	routeReleaseRole    = "DELETE /__fixture/role-claims/{role}"
	routeLegionRegistry = "PUT /__fixture/legion-registry"
	routeLists          = "PUT /__fixture/lists"
	routePatchSession   = "PATCH /__fixture/sessions/{id}"
)

// fakeAnswers is every answer the fake writes, in the order of testdata/answer-inventory.tsv.
var fakeAnswers = []Answer{
	{"sessions-refilling", routeSessions, http.StatusServiceUnavailable, "{code: refilling, error}, Retry-After the lists state's seconds (5 unless set)"},
	{"sessions-down", routeSessions, http.StatusServiceUnavailable, "{error} with no code and no Retry-After (lists state down)"},
	{"sessions-empty", routeSessions, http.StatusOK, "[]"},
	{"sessions-live", routeSessions, http.StatusOK, "[listenerwire.SessionInfo] of a live session"},
	{"sessions-tmux-place", routeSessions, http.StatusOK, "a row with tmux_place"},
	{"sessions-unresponsive", routeSessions, http.StatusOK, "a row with state unresponsive, listed with include=unresponsive"},
	{"sessions-no-host", routeSessions, http.StatusOK, "a row whose seed names no host: host is its machine_id"},
	{"sessions-minimal", routeSessions, http.StatusOK, "a row whose seed sets nothing but its id and title"},
	{"role-unclaimed", routeRole, http.StatusNotFound, "listenerwire.RoleRefusal {error, reason: unclaimed, claim_revision: 0}"},
	{"role-holder-lapsed", routeRole, http.StatusNotFound, "listenerwire.RoleRefusal of an unresponsive holder, reason holder_lapsed"},
	{"role-holder-live", routeRole, http.StatusOK, "listenerwire.RoleHolder of a live holder"},
	{"role-holder-unresponsive", routeRole, http.StatusNotFound, "an unresponsive holder read with include=unresponsive: the holder_lapsed 404"},
	{"registry-unreadable", routeRegistry, http.StatusServiceUnavailable, "{error} of a bus that did not answer, Retry-After: 1"},
	{"registry-no-live-session", routeRegistry, http.StatusNotFound, "listenerwire.NoLiveSessionRefusal {error, state: gone, last_seen} of a seeded session the store holds no entry for"},
	{"registry-never-seen", routeRegistry, http.StatusNotFound, "listenerwire.NoLiveSessionRefusal {error, state: gone} of an id never seeded"},
	{"registry-unresponsive-refused", routeRegistry, http.StatusNotFound, "listenerwire.NoLiveSessionRefusal {error, state: unresponsive, last_seen}"},
	{"registry-stopped", routeRegistry, http.StatusOK, "listenerwire.StoppedSessionInfo, read with include=stopped"},
	{"registry-live", routeRegistry, http.StatusOK, "listenerwire.SessionInfo, state live"},
	{"registry-unresponsive", routeRegistry, http.StatusOK, "listenerwire.SessionInfo, state unresponsive, read with include=unresponsive"},
	{"legion-agents-issue-required", routeIssueAgents, http.StatusBadRequest, "{error: issue is required, expected: [issue]}"},
	{"legion-agents-unopened", routeIssueAgents, http.StatusServiceUnavailable, "{error} of an unopened registry, no Retry-After"},
	{"legion-agents-unreadable", routeIssueAgents, http.StatusServiceUnavailable, "{error} of a registry that did not answer, Retry-After: 1"},
	{"legion-agents-empty", routeIssueAgents, http.StatusOK, "{entries: []}"},
	{"legion-agents-newest", routeIssueAgents, http.StatusOK, "{entries: [listenerwire.LegionAgentAnswer]} of a token's newest entry"},
	{"legion-agents-replaced", routeIssueAgents, http.StatusOK, "an entry a later session of its token replaced"},
	{"legion-role-unopened", routeRoleAgents, http.StatusServiceUnavailable, "{error} of an unopened registry, no Retry-After"},
	{"legion-role-unreadable", routeRoleAgents, http.StatusServiceUnavailable, "{error} of a registry that did not answer, Retry-After: 1"},
	{"legion-role-empty", routeRoleAgents, http.StatusOK, "listenerwire.LegionRoleAgentList {entries: [], answering: false}"},
	{"legion-role-newest", routeRoleAgents, http.StatusOK, "{entries: [entry], answering} of the newest entry"},
	{"legion-role-replaced", routeRoleAgents, http.StatusOK, "a replaced entry"},
	{"legion-session-unopened", routeAgent, http.StatusServiceUnavailable, "{error} of an unopened registry, no Retry-After"},
	{"legion-session-unreadable", routeAgent, http.StatusServiceUnavailable, "{error} of a registry that did not answer, Retry-After: 1"},
	{"legion-session-unknown", routeAgent, http.StatusNotFound, "{error: unknown legion agent <id>}"},
	{"legion-session-newest", routeAgent, http.StatusOK, "listenerwire.LegionAgentAnswer of the newest entry"},
	{"legion-session-replaced", routeAgent, http.StatusOK, "listenerwire.LegionAgentAnswer of a replaced entry"},
	{"send-service-starting", routeSend, http.StatusServiceUnavailable, "{error: service starting}, send_status 503"},
	{"send-no-live-session", routeSend, http.StatusNotFound, "listenerwire.NoLiveSessionRefusal {error, state: gone} of a target never seeded"},
	{"send-no-live-session-seen", routeSend, http.StatusNotFound, "listenerwire.NoLiveSessionRefusal {error, state: gone, last_seen} of a seeded target refused"},
	{"send-session-stopped", routeSend, http.StatusConflict, "{error: the session is stopped}, a stopped target of a connected_only send"},
	{"send-connected", routeSend, http.StatusOK, "listenerwire.SendResponse, state connected"},
	{"send-duplicate", routeSend, http.StatusOK, "listenerwire.SendResponse with duplicate: true and the key-taken envelope"},
	{"send-stopped-entry", routeSend, http.StatusOK, "listenerwire.SendResponse, state stopped, of an entry a test stopped"},
	{"send-stopped-record", routeSend, http.StatusOK, "listenerwire.SendResponse, state stopped, recipient_state gone, of a session known only by its record"},
	{"interests-refilling", routeInterests, http.StatusServiceUnavailable, "{code: refilling, error}, Retry-After the lists state's seconds"},
	{"interests-down", routeInterests, http.StatusServiceUnavailable, "{error} with no code (lists state down)"},
	{"interests-empty", routeInterests, http.StatusOK, "[]"},
	{"interests-row", routeInterests, http.StatusOK, "[listenerwire.InterestRow] with last_seen"},
	{"interests-row-no-last-seen", routeInterests, http.StatusOK, "a row with no last_seen"},
	{"interest-not-found", routeInterest, http.StatusNotFound, "{error: nats: key not found}"},
	{"interest-row", routeInterest, http.StatusOK, "listenerwire.InterestRow with last_seen"},
	{"interest-row-no-last-seen", routeInterest, http.StatusOK, "listenerwire.InterestRow with no last_seen"},
	{"unsubscribe", routeUnsubscribe, http.StatusOK, "{removed: the topics named that the row no longer holds, [] for a session with no row}"},
	{"control-put-reset", "PUT /__fixture/reset", http.StatusOK, "{ok: true}"},
	{"control-get-bus-frames-no-bus", routeBusFrames, http.StatusConflict, "{error} of a fake with no bus"},
	{"control-get-bus-frames-empty", routeBusFrames, http.StatusOK, "[]"},
	{"control-get-bus-frames-rows", routeBusFrames, http.StatusOK, "[BusFrame]"},
	{"control-put-sessions", "PUT /__fixture/sessions", http.StatusOK, "{ok: true}"},
	{"control-put-role-claims-no-holder", routeClaimRole, http.StatusNotFound, "{error: no live holder for role <role>}"},
	{"control-put-role-claims-no-bus", routeClaimRole, http.StatusConflict, "{error} of a fake with no bus"},
	{"control-put-role-claims-ok", routeClaimRole, http.StatusOK, "RoleClaim {holder, previous, role}"},
	{"control-delete-role-claims-no-bus", routeReleaseRole, http.StatusConflict, "{error} of a fake with no bus"},
	{"control-delete-role-claims-ok", routeReleaseRole, http.StatusOK, "RoleRelease {released, role}"},
	{"control-put-legion-agents", "PUT /__fixture/legion-agents", http.StatusOK, "{ok: true}"},
	{"control-put-legion-registry-bad-state", routeLegionRegistry, http.StatusBadRequest, "{error: state must be ok, unopened or unreadable}"},
	{"control-put-legion-registry-ok", routeLegionRegistry, http.StatusOK, "{state}"},
	{"control-put-lists-bad-state", routeLists, http.StatusBadRequest, "{error: state must be ok, refilling or down}"},
	{"control-put-lists-bad-retry-after", routeLists, http.StatusBadRequest, "{error: retry_after_seconds must be a whole number of seconds, 1 or more}"},
	{"control-put-lists-ok", routeLists, http.StatusOK, "ListsAnswer {retry_after_seconds, state}"},
	{"control-patch-session-unknown", routePatchSession, http.StatusNotFound, "{error: unknown fixture session <id>}"},
	{"control-patch-session-bad-send-status", routePatchSession, http.StatusBadRequest, "{error: send_status must be 200, 404 or 503}"},
	{"control-patch-session-bad-send-hold", routePatchSession, http.StatusBadRequest, "{error: send_hold must be true or false}"},
	{"control-patch-session-bad-record", routePatchSession, http.StatusBadRequest, "{error: record must be present, absent or unreadable}"},
	{"control-patch-session-bad-send-state", routePatchSession, http.StatusBadRequest, "{error: send_state must be connected or stopped}"},
	{"control-patch-session-bad-state", routePatchSession, http.StatusBadRequest, "{error: state must be live or unresponsive}"},
	{"control-patch-session-bad-last-seen", routePatchSession, http.StatusBadRequest, "{error: last_seen must be a positive whole number of epoch milliseconds}"},
	{"control-patch-session-ok-with-last-seen", routePatchSession, http.StatusOK, "SessionFixture with last_seen"},
	{"control-patch-session-ok-no-last-seen", routePatchSession, http.StatusOK, "SessionFixture with no last_seen"},
	{"control-get-sends", "GET /__fixture/sends", http.StatusOK, "[SentMessage], each with held"},
	{"control-put-interests", "PUT /__fixture/interests", http.StatusOK, "{ok: true}"},
	{"control-get-unsubscribe-calls", "GET /__fixture/unsubscribe-calls", http.StatusOK, "[listenerwire.UnsubscribeRequest]"},
	{"healthz", "/healthz (any method)", http.StatusOK, "{ok: true}"},
	{"catch-all-404", "any other method and path", http.StatusNotFound, "plain text not found"},
	{"successors-none", routeSuccessors, http.StatusOK, "listenerwire.SessionSuccessors {session_id, principal: \"\", successors: []}"},
	{"control-invalid-body", "PUT or PATCH /__fixture/*", http.StatusBadRequest, "{code: invalid_fixture, error}: a control body that does not decode, the error naming an unknown member"},
	{"healthz-bus-unreachable", "/healthz (any method)", http.StatusServiceUnavailable, "{error} naming the bus New could not reach"},
	{"control-bus-failed", "GET /__fixture/bus-frames, PUT or DELETE /__fixture/role-claims/{role}", http.StatusServiceUnavailable, "{error} naming the bus call that failed"},
}
