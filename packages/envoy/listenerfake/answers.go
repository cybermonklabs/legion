package listenerfake

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/fakeanswers"
)

// Answer describes one distinct HTTP answer shape written by the fake listener: the id of its row
// in testdata/answer-inventory.tsv, the route as the real listener names it, its status and what
// its body holds. TestEveryAnswerOfTheFakeHasARow holds this table and that file to each other,
// and every row's id to the test that brings the answer about: a contract row's to
// TestTheFakeListenerAnswersAsTheListenerDoes (cmd/listener/fake_listener_contract_test.go), a
// fake-only row's to fake_test.go.
type Answer = fakeanswers.Answer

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
	{ID: "sessions-refilling", Route: routeSessions, Status: http.StatusServiceUnavailable, Description: "{code: refilling, error}, Retry-After the lists state's seconds (5 unless set)"},
	{ID: "sessions-down", Route: routeSessions, Status: http.StatusServiceUnavailable, Description: "{error} with no code and no Retry-After (lists state down)"},
	{ID: "sessions-empty", Route: routeSessions, Status: http.StatusOK, Description: "[]"},
	{ID: "sessions-live", Route: routeSessions, Status: http.StatusOK, Description: "[listenerwire.SessionInfo] of a live session"},
	{ID: "sessions-tmux-place", Route: routeSessions, Status: http.StatusOK, Description: "a row with tmux_place"},
	{ID: "sessions-unresponsive", Route: routeSessions, Status: http.StatusOK, Description: "a row with state unresponsive, listed with include=unresponsive"},
	{ID: "sessions-no-host", Route: routeSessions, Status: http.StatusOK, Description: "a row whose seed names no host: host is its machine_id"},
	{ID: "sessions-minimal", Route: routeSessions, Status: http.StatusOK, Description: "a row whose seed sets nothing but its id and title"},
	{ID: "role-unclaimed", Route: routeRole, Status: http.StatusNotFound, Description: "listenerwire.RoleRefusal {error, reason: unclaimed, claim_revision: 0}"},
	{ID: "role-holder-lapsed", Route: routeRole, Status: http.StatusNotFound, Description: "listenerwire.RoleRefusal of an unresponsive holder, reason holder_lapsed"},
	{ID: "role-holder-live", Route: routeRole, Status: http.StatusOK, Description: "listenerwire.RoleHolder of a live holder"},
	{ID: "role-holder-unresponsive", Route: routeRole, Status: http.StatusNotFound, Description: "an unresponsive holder read with include=unresponsive: the holder_lapsed 404"},
	{ID: "registry-unreadable", Route: routeRegistry, Status: http.StatusServiceUnavailable, Description: "{error} of a bus that did not answer, Retry-After: 1"},
	{ID: "registry-no-live-session", Route: routeRegistry, Status: http.StatusNotFound, Description: "listenerwire.NoLiveSessionRefusal {error, state: gone, last_seen} of a seeded session the store holds no entry for"},
	{ID: "registry-never-seen", Route: routeRegistry, Status: http.StatusNotFound, Description: "listenerwire.NoLiveSessionRefusal {error, state: gone} of an id never seeded"},
	{ID: "registry-unresponsive-refused", Route: routeRegistry, Status: http.StatusNotFound, Description: "listenerwire.NoLiveSessionRefusal {error, state: unresponsive, last_seen}"},
	{ID: "registry-stopped", Route: routeRegistry, Status: http.StatusOK, Description: "listenerwire.StoppedSessionInfo, read with include=stopped"},
	{ID: "registry-live", Route: routeRegistry, Status: http.StatusOK, Description: "listenerwire.SessionInfo, state live"},
	{ID: "registry-unresponsive", Route: routeRegistry, Status: http.StatusOK, Description: "listenerwire.SessionInfo, state unresponsive, read with include=unresponsive"},
	{ID: "legion-agents-issue-required", Route: routeIssueAgents, Status: http.StatusBadRequest, Description: "{error: issue is required, expected: [issue]}"},
	{ID: "legion-agents-unopened", Route: routeIssueAgents, Status: http.StatusServiceUnavailable, Description: "{error} of an unopened registry, no Retry-After"},
	{ID: "legion-agents-unreadable", Route: routeIssueAgents, Status: http.StatusServiceUnavailable, Description: "{error} of a registry that did not answer, Retry-After: 1"},
	{ID: "legion-agents-empty", Route: routeIssueAgents, Status: http.StatusOK, Description: "{entries: []}"},
	{ID: "legion-agents-newest", Route: routeIssueAgents, Status: http.StatusOK, Description: "{entries: [listenerwire.LegionAgentAnswer]} of a token's newest entry"},
	{ID: "legion-agents-replaced", Route: routeIssueAgents, Status: http.StatusOK, Description: "an entry a later session of its token replaced"},
	{ID: "legion-role-unopened", Route: routeRoleAgents, Status: http.StatusServiceUnavailable, Description: "{error} of an unopened registry, no Retry-After"},
	{ID: "legion-role-unreadable", Route: routeRoleAgents, Status: http.StatusServiceUnavailable, Description: "{error} of a registry that did not answer, Retry-After: 1"},
	{ID: "legion-role-empty", Route: routeRoleAgents, Status: http.StatusOK, Description: "listenerwire.LegionRoleAgentList {entries: [], answering: false}"},
	{ID: "legion-role-newest", Route: routeRoleAgents, Status: http.StatusOK, Description: "{entries: [entry], answering} of the newest entry"},
	{ID: "legion-role-replaced", Route: routeRoleAgents, Status: http.StatusOK, Description: "a replaced entry"},
	{ID: "legion-session-unopened", Route: routeAgent, Status: http.StatusServiceUnavailable, Description: "{error} of an unopened registry, no Retry-After"},
	{ID: "legion-session-unreadable", Route: routeAgent, Status: http.StatusServiceUnavailable, Description: "{error} of a registry that did not answer, Retry-After: 1"},
	{ID: "legion-session-unknown", Route: routeAgent, Status: http.StatusNotFound, Description: "{error: unknown legion agent <id>}"},
	{ID: "legion-session-newest", Route: routeAgent, Status: http.StatusOK, Description: "listenerwire.LegionAgentAnswer of the newest entry"},
	{ID: "legion-session-replaced", Route: routeAgent, Status: http.StatusOK, Description: "listenerwire.LegionAgentAnswer of a replaced entry"},
	{ID: "send-service-starting", Route: routeSend, Status: http.StatusServiceUnavailable, Description: "{error: service starting}, send_status 503"},
	{ID: "send-no-live-session", Route: routeSend, Status: http.StatusNotFound, Description: "listenerwire.NoLiveSessionRefusal {error, state: gone} of a target never seeded"},
	{ID: "send-no-live-session-seen", Route: routeSend, Status: http.StatusNotFound, Description: "listenerwire.NoLiveSessionRefusal {error, state: gone, last_seen} of a seeded target refused"},
	{ID: "send-session-stopped", Route: routeSend, Status: http.StatusConflict, Description: "{error: the session is stopped}, a stopped target of a connected_only send"},
	{ID: "send-connected", Route: routeSend, Status: http.StatusOK, Description: "listenerwire.SendResponse, state connected"},
	{ID: "send-duplicate", Route: routeSend, Status: http.StatusOK, Description: "listenerwire.SendResponse with duplicate: true and the key-taken envelope"},
	{ID: "send-stopped-entry", Route: routeSend, Status: http.StatusOK, Description: "listenerwire.SendResponse, state stopped, of an entry a test stopped"},
	{ID: "send-stopped-record", Route: routeSend, Status: http.StatusOK, Description: "listenerwire.SendResponse, state stopped, recipient_state gone, of a session known only by its record"},
	{ID: "interests-refilling", Route: routeInterests, Status: http.StatusServiceUnavailable, Description: "{code: refilling, error}, Retry-After the lists state's seconds"},
	{ID: "interests-down", Route: routeInterests, Status: http.StatusServiceUnavailable, Description: "{error} with no code (lists state down)"},
	{ID: "interests-empty", Route: routeInterests, Status: http.StatusOK, Description: "[]"},
	{ID: "interests-row", Route: routeInterests, Status: http.StatusOK, Description: "[listenerwire.InterestRow] with last_seen"},
	{ID: "interests-row-no-last-seen", Route: routeInterests, Status: http.StatusOK, Description: "a row with no last_seen"},
	{ID: "interest-not-found", Route: routeInterest, Status: http.StatusNotFound, Description: "{error: nats: key not found}"},
	{ID: "interest-row", Route: routeInterest, Status: http.StatusOK, Description: "listenerwire.InterestRow with last_seen"},
	{ID: "interest-row-no-last-seen", Route: routeInterest, Status: http.StatusOK, Description: "listenerwire.InterestRow with no last_seen"},
	{ID: "unsubscribe", Route: routeUnsubscribe, Status: http.StatusOK, Description: "{removed: the topics named that the row no longer holds, [] for a session with no row}"},
	{ID: "control-put-reset", Route: "PUT /__fixture/reset", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-get-bus-frames-no-bus", Route: routeBusFrames, Status: http.StatusConflict, Description: "{error} of a fake with no bus"},
	{ID: "control-get-bus-frames-empty", Route: routeBusFrames, Status: http.StatusOK, Description: "[]"},
	{ID: "control-get-bus-frames-rows", Route: routeBusFrames, Status: http.StatusOK, Description: "[BusFrame]"},
	{ID: "control-put-sessions", Route: "PUT /__fixture/sessions", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-role-claims-no-holder", Route: routeClaimRole, Status: http.StatusNotFound, Description: "{error: no live holder for role <role>}"},
	{ID: "control-put-role-claims-no-bus", Route: routeClaimRole, Status: http.StatusConflict, Description: "{error} of a fake with no bus"},
	{ID: "control-put-role-claims-ok", Route: routeClaimRole, Status: http.StatusOK, Description: "RoleClaim {holder, previous, role}"},
	{ID: "control-delete-role-claims-no-bus", Route: routeReleaseRole, Status: http.StatusConflict, Description: "{error} of a fake with no bus"},
	{ID: "control-delete-role-claims-ok", Route: routeReleaseRole, Status: http.StatusOK, Description: "RoleRelease {released, role}"},
	{ID: "control-put-legion-agents", Route: "PUT /__fixture/legion-agents", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-put-legion-registry-bad-state", Route: routeLegionRegistry, Status: http.StatusBadRequest, Description: "{error: state must be ok, unopened or unreadable}"},
	{ID: "control-put-legion-registry-ok", Route: routeLegionRegistry, Status: http.StatusOK, Description: "{state}"},
	{ID: "control-put-lists-bad-state", Route: routeLists, Status: http.StatusBadRequest, Description: "{error: state must be ok, refilling or down}"},
	{ID: "control-put-lists-bad-retry-after", Route: routeLists, Status: http.StatusBadRequest, Description: "{error: retry_after_seconds must be a whole number of seconds, 1 or more}"},
	{ID: "control-put-lists-ok", Route: routeLists, Status: http.StatusOK, Description: "ListsAnswer {retry_after_seconds, state}"},
	{ID: "control-patch-session-unknown", Route: routePatchSession, Status: http.StatusNotFound, Description: "{error: unknown fixture session <id>}"},
	{ID: "control-patch-session-bad-send-status", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: send_status must be 200, 404 or 503}"},
	{ID: "control-patch-session-bad-send-hold", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: send_hold must be true or false}"},
	{ID: "control-patch-session-bad-record", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: record must be present, absent or unreadable}"},
	{ID: "control-patch-session-bad-send-state", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: send_state must be connected or stopped}"},
	{ID: "control-patch-session-bad-state", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: state must be live or unresponsive}"},
	{ID: "control-patch-session-bad-last-seen", Route: routePatchSession, Status: http.StatusBadRequest, Description: "{error: last_seen must be a positive whole number of epoch milliseconds}"},
	{ID: "control-patch-session-ok-with-last-seen", Route: routePatchSession, Status: http.StatusOK, Description: "SessionFixture with last_seen"},
	{ID: "control-patch-session-ok-no-last-seen", Route: routePatchSession, Status: http.StatusOK, Description: "SessionFixture with no last_seen"},
	{ID: "control-get-sends", Route: "GET /__fixture/sends", Status: http.StatusOK, Description: "[SentMessage], each with held"},
	{ID: "control-put-interests", Route: "PUT /__fixture/interests", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "control-get-unsubscribe-calls", Route: "GET /__fixture/unsubscribe-calls", Status: http.StatusOK, Description: "[listenerwire.UnsubscribeRequest]"},
	{ID: "healthz", Route: "/healthz (any method)", Status: http.StatusOK, Description: "{ok: true}"},
	{ID: "catch-all-404", Route: "any other method and path", Status: http.StatusNotFound, Description: "plain text not found"},
	{ID: "successors-none", Route: routeSuccessors, Status: http.StatusOK, Description: "listenerwire.SessionSuccessors {session_id, principal: \"\", successors: []}"},
	{ID: "control-invalid-body", Route: "PUT or PATCH /__fixture/*", Status: http.StatusBadRequest, Description: "{code: invalid_fixture, error}: a control body that does not decode, the error naming an unknown member"},
	{ID: "healthz-bus-unreachable", Route: "/healthz (any method)", Status: http.StatusServiceUnavailable, Description: "{error} naming the bus New could not reach"},
	{ID: "control-bus-failed", Route: "GET /__fixture/bus-frames, PUT or DELETE /__fixture/role-claims/{role}", Status: http.StatusServiceUnavailable, Description: "{error} naming the bus call that failed"},
}
