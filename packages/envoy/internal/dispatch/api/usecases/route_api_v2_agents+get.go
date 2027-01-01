package usecases

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightOpenOnly,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsPodMetrics},
		Read:        core.ReadNoHistoryNoted("Writes nothing, except with include=pod, which GET /api/v2/agents/pods answers too: " + apilegion.AgentPodsRead.WriteNote),
		Description: agentsV2Description,
		Handler:     (&Server{Server: s}).listAgentsV2,
		Resource:    "agents", Kind: routing.KindCollection, Key: "{session_id}",
		Query: agentsV2Query{},
		List:  routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: agentsPage{}},
		Authorities: []routing.AuthorityRule{{
			Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: agentsIncludeAsks, Scopes: routing.Scopes{model.ScopePerson},
		}},
		Refusals: core.ListRefusals(core.EnvoyListenerRefusals(
			core.ValuePastBoundRefusal,
			apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			apicode.Refusal{Condition: apicode.AgentPodsReadOnly, Code: apicode.ReadOnlyToken},
			apicode.Refusal{Condition: apicode.AgentPodsDelegated, Code: apicode.DelegationOnlyToken},
		)...),
		RefusalForm: routing.RefusalProblem,
	}
})

var agentsV2Description = fmt.Sprintf("The agent sessions that the caller may read. With no ids and no role: each session of "+
	"Dispatch's copy of the Envoy listener's session list, at most 5 s old. ids=<session_id>,<session_id>... answers those "+
	"sessions alone, also one that has ended: a session that is not in the copy is listed where Dispatch holds a record of "+
	"it. role=<role>, which repeats, answers the sessions that hold one of those roles. ids and role together answer each "+
	"session that one of them names, once; they take %[1]d values in all. A session that the caller may not read, one that "+
	"Dispatch does not know and a role that nobody holds have no item and change nothing else in the answer, so an answer "+
	"with no item is 200 and not 404. "+core.AgentRosterScope+" Each item has the session as the listener describes it, with open_asks, the "+
	"open asks it asked on open issues and on documents that the caller can open, and last_activity, the time of its "+
	"newest event other than a check-in reminder (check_in.reminded, which Dispatch records under the session that it "+
	"reminds), null for none. "+core.AgentFromRecordText+" "+core.SessionHeldText+" "+
	"state is live or unresponsive for a session that runs, as the listener judges its last registration; gone for one "+
	"that has ended, which the copy no longer holds; and unknown where the listener has not answered, so Dispatch cannot "+
	"tell. A session that is gone or unknown has its last title, last_seen 0, and no dir, machine, host, role or "+
	"capability. include=pod, only with ids and not for a read-only or a delegated token, gives each item whose session "+
	"runs in a pod its pod, with the fields of GET /api/v2/agents/pods. The state of each item is then from before the "+
	"read of the pods, which can take up to about 65 s, so a reader who needs fresh states asks for the pods in a "+
	"request of its own. include=asks, only with the person scope, gives "+
	"each item asks: waiting_on_you, waiting_on_agent and issue_keys, as GET /api/v2/me/asks/by-session counts them for "+
	"the caller. Where one source fails, the list still answers and unread names the part that it lacks: state, role, pod "+
	"or asks. Where it names state, the listener has not answered, and a named session of which Dispatch holds no record "+
	"has no item, though it may run. Where it names role, the listener has not answered, and the sessions that hold the "+
	"named roles are missing. unread names a source that failed for this answer. It does not say why a named session has "+
	"no item: such a session may still exist, and the answer does not tell why it has none. "+
	"sort=session_id (the default) lists by session_id in byte order; sort=-last_seen lists the newest heartbeat first, "+
	"then by session_id; sort=-session_id and sort=last_seen reverse every term of those. A heartbeat moves a session in "+
	"the order of last_seen, and with offset a session that leaves moves those behind it, so a reader of several pages in "+
	"that order or with offset can miss a session. In the order of session_id, "+
	"after=<the last session_id of a page> starts the next page: it keeps the sessions whose session_id is above it, and "+
	"it may name a session that has left or never was. after with another sort, or with an offset above 0, is 400 "+
	"INVALID_INPUT. limit 0 to 200 (default 50, also with ids and role, so a request that names more sends a higher limit) "+
	"and offset; limit=0 answers the count alone. total is the number of sessions in the list, also with after. More than "+
	"%[1]d values and one longer than %[2]d bytes are 400 CAP_EXCEEDED, an empty value and include=pod without ids are 400 "+
	"INVALID_INPUT, and an unknown name in include is 400 INVALID_QUERY. With no ids: 503 ENVOY_UNAVAILABLE where Dispatch has no listener configured, 503 ENVOY_REFILLING "+
	"with a Retry-After while the listener refills its list, and 503 for as long as the listener has not answered.", contracts.KnownSessionsMax, core.KnownSessionIDMax)
