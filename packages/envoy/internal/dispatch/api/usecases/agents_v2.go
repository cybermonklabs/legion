package usecases

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	agentsIncludePods = "pod"
	agentsIncludeAsks = "asks"
)

type agentsV2Query struct {
	routing.PageQuery `dispatch:"private"`
	PageToken         *string           `query:"page_token"`
	Sort              routing.QuerySort `query:"sort" enum:"last_seen,session_id" default:"session_id"`
	IDs               []string          `query:"ids,comma"`
	Role              []string          `query:"role"`
	Include           []string          `query:"include,comma" enum:"asks,pod"`
}

func (query agentsV2Query) named() bool { return len(query.IDs)+len(query.Role) > 0 }

func (query agentsV2Query) includes(part string) bool { return slices.Contains(query.Include, part) }

func (query agentsV2Query) check() error {
	if query.includes(agentsIncludePods) && len(query.IDs) == 0 {
		return core.Errorf(apicode.InvalidInput, "include=pod brings the pods of named sessions: name 1 to %d of them in ids", contracts.KnownSessionsMax)
	}
	return core.CheckNamedAgents("ids", query.IDs, query.Role, apicode.InvalidInput, apicode.CapExceeded)
}

func (query agentsV2Query) shape() (shape core.ReadShape) {
	shape.Given("ids", len(query.IDs) > 0)
	shape.Given("role", len(query.Role) > 0)
	shape.List("include", query.Include)
	return shape
}

var agentsBySessionID = keyset.Order{Name: "session_id", Fixed: true, Columns: []keyset.Column{{Type: keyset.Text}}}

// agentsByLastSeen has the higher session_id first of two sessions with one heartbeat, so that the newest heartbeat
// first, which is this order read backwards, has the lower one first.
var agentsByLastSeen = keyset.Order{Name: "last_seen", Columns: []keyset.Column{{Type: keyset.Integer}, {Type: keyset.Text, Descending: true}}}

func placeOfAgent(roster core.RouteRoster, sort routing.QuerySort) func(sessionID string) keyset.Place {
	if sort.Field == agentsBySessionID.Name {
		return func(sessionID string) keyset.Place { return keyset.Place{keyset.TextValue(sessionID)} }
	}
	return func(sessionID string) keyset.Place {
		return keyset.Place{keyset.IntegerValue(roster.LastSeen(sessionID)), keyset.TextValue(sessionID)}
	}
}

type agentRow struct {
	core.AgentResponse
	Pod  *apilegion.AgentPod `json:"pod,omitempty"`
	Asks *apiinbox.AskCounts `json:"asks,omitempty"`
}

type agentsPage struct {
	core.Page[agentRow] `dispatch:"private"`
	Next                *string  `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0."`
	Unread              []string `json:"unread,omitempty" enum:"state,role,pod,asks"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	person, err := s.admitAgentsV2(r, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.NoteReadShape(r.Context(), query.shape())
	roster, err := s.AskedRoster(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !roster.Answered && len(query.IDs) == 0 {
		s.WriteUnansweredRoster(w, r, roster)
		return
	}
	var pods *agentPods
	if query.includes(agentsIncludePods) {
		if r, pods, err = s.readAgentPods(w, r, roster, query); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	answer, err := s.agentsPageOf(w, r, roster, query, pods)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !roster.Answered {
		answer.Unread = append(answer.Unread, "state")
		if len(query.Role) > 0 {
			answer.Unread = append(answer.Unread, "role")
		}
	}
	if pods != nil && !s.addPods(roster, pods, answer.Items) {
		answer.Unread = append(answer.Unread, agentsIncludePods)
	}
	if query.includes(agentsIncludeAsks) && !s.addAsks(w, r, person, answer.Items) {
		answer.Unread = append(answer.Unread, agentsIncludeAsks)
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

// admitAgentsV2 refuses what the query may not ask for, and answers the person whose asks it counts.
func (s *Server) admitAgentsV2(r *http.Request, query agentsV2Query) (person model.Actor, err error) {
	if err := query.check(); err != nil {
		return person, err
	}
	if query.includes(agentsIncludePods) {
		caller, _, _ := core.AdmittedCallerOf(r)
		facts := core.PolicyTokenFacts(routing.Policy{Read: apilegion.AgentPodsRead}, http.MethodGet)
		if err := core.LimitedCallerRefusal(caller, facts, s.LimitedTokenMessages(), http.MethodGet, r); err != nil {
			return person, err
		}
	}
	if query.includes(agentsIncludeAsks) {
		return s.PersonOf(r)
	}
	return person, nil
}

func (s *Server) agentsPageOf(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, query agentsV2Query, pods *agentPods) (answer agentsPage, err error) {
	ctx, agents := r.Context(), apiaccess.Of(s.Server)
	var seen []string
	if query.named() {
		named, err := agents.NamedSessions(ctx, roster, query.IDs, query.Role)
		if err != nil {
			return answer, err
		}
		var visibility core.RosterVisibility
		if pods != nil {
			visibility, err = s.RosterVisibilityAfterWait(ctx, named, pods.decided)
		} else {
			visibility, err = s.AgentRosterVisibility(ctx, w, named, nil)
		}
		if err != nil {
			return answer, err
		}
		seen = slices.DeleteFunc(named, func(id string) bool { return !visibility.Seen[id] })
	} else if seen, err = agents.SeenAgents(ctx, w, roster, query.Sort); err != nil {
		return answer, err
	}
	page, next := core.SortedPage(r, query.PageQuery, seen, placeOfAgent(roster, query.Sort))
	told, err := agents.AgentRows(ctx, roster, page.Items)
	if err != nil {
		return answer, err
	}
	rows := make([]agentRow, len(told))
	for index, agent := range told {
		rows[index].AgentResponse = agent
	}
	answer.Page, answer.Next = core.NewPage(rows, page.Total, query.PageQuery), next
	return answer, nil
}

// agentPods are the pods of the named sessions, and what decided who sees those sessions when they were read.
type agentPods struct {
	decided core.RosterVisibility
	of      map[string]*apilegion.AgentPod
	err     error
}

// readAgentPods reads the pods of the named sessions that the caller of r sees, which can take many seconds. The request
// that it answers carries the caller's projects as they stand after that, for all that is decided and read next.
func (s *Server) readAgentPods(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, query agentsV2Query) (*http.Request, *agentPods, error) {
	named, err := apiaccess.Of(s.Server).NamedSessions(r.Context(), roster, query.IDs, query.Role)
	if err != nil {
		return r, nil, err
	}
	var running []string
	if roster.Answered && query.Limit > 0 {
		running = slices.DeleteFunc(slices.Clone(named), func(id string) bool { return !roster.Lists(id) })
	}
	pods := &agentPods{of: make(map[string]*apilegion.AgentPod, len(running))}
	if pods.decided, err = s.AgentRosterVisibility(r.Context(), w, named, running); err != nil {
		return r, nil, err
	}
	if s.Deps.PodView != nil {
		rows, err := apilegion.Of(s.Server).PodsOf(r.Context(), w, pods.decided, running)
		if pods.err = err; err != nil {
			s.logUnread(w, r, "dispatch: cannot read the pods of the listed agents", err)
		}
		for _, row := range rows {
			pods.of[row.SessionID] = &row.AgentPod
		}
	}
	ctx, _, err := s.ViewerAfterWait(r.Context())
	return r.WithContext(ctx), pods, err
}

// logUnread logs a part that the answer names in unread, unless the read failed because the caller left.
func (s *Server) logUnread(w http.ResponseWriter, r *http.Request, failed string, err error) {
	if !accesslog.ClosedByClient(w, err) {
		s.Log().WarnContext(r.Context(), failed, append([]any{"operation", core.RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) addPods(roster core.RouteRoster, pods *agentPods, rows []agentRow) (read bool) {
	if s.Deps.PodView == nil {
		return true
	}
	for index, row := range rows {
		rows[index].Pod = pods.of[row.SessionID]
	}
	return roster.Answered && (pods.err == nil || !slices.ContainsFunc(rows, func(row agentRow) bool { return roster.Lists(row.SessionID) }))
}

func (s *Server) addAsks(w http.ResponseWriter, r *http.Request, person model.Actor, rows []agentRow) (read bool) {
	sessions := make([]string, len(rows))
	for index, row := range rows {
		sessions[index] = row.SessionID
	}
	counts, err := apiinbox.Of(s.Server).SessionAskCounts(r, person, sessions)
	if err != nil {
		s.logUnread(w, r, "dispatch: cannot count the open asks of a person by session", err)
		return false
	}
	bySession := make(map[string]apiinbox.AskCounts, len(counts))
	for _, count := range counts {
		bySession[count.SessionID] = count.AskCounts
	}
	for index, row := range rows {
		asks, asked := bySession[row.SessionID]
		if !asked {
			asks.IssueKeys = []string{}
		}
		rows[index].Asks = &asks
	}
	return true
}
