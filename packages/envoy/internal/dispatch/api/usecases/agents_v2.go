package usecases

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	agentsIncludePods = "pod"
	agentsIncludeAsks = "asks"
)

type agentsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Sort           core.QuerySort `query:"sort" enum:"last_seen,session_id" default:"session_id"`
	After          *string        `query:"after"`
	IDs            []string       `query:"ids,comma"`
	Role           []string       `query:"role"`
	Include        []string       `query:"include,comma" enum:"asks,pod"`
}

func (query agentsV2Query) named() bool { return len(query.IDs)+len(query.Role) > 0 }

func (query agentsV2Query) includes(part string) bool { return slices.Contains(query.Include, part) }

func (query agentsV2Query) check() error {
	if query.includes(agentsIncludePods) && len(query.IDs) == 0 {
		return core.Errorf(apicode.InvalidQuery, "include=pod brings the pods of named sessions: name 1 to %d of them in ids", contracts.KnownSessionsMax)
	}
	return core.CheckNamedAgents("ids", query.IDs, query.Role)
}

func (query agentsV2Query) shape() (shape core.ReadShape) {
	shape.Given("ids", len(query.IDs) > 0)
	shape.Given("role", len(query.Role) > 0)
	shape.List("include", query.Include)
	return shape
}

type agentRow struct {
	core.AgentResponse
	Pod  *apilegion.AgentPod `json:"pod,omitempty"`
	Asks *apiinbox.AskCounts `json:"asks,omitempty"`
}

type agentsPage struct {
	core.Page[agentRow] `dispatch:"private"`
	Unread              []string `json:"unread,omitempty" enum:"state,pod,asks"`
}

func (s *Server) listAgentsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[agentsV2Query](r)
	if decoded, _ := core.DecodedV2(r); query.named() && decoded.Values["limit"] == nil {
		query.Limit = contracts.KnownSessionsMax
	}
	position, err := core.SessionListQuery{PageQuery: query.PageQuery, Sort: query.Sort, After: query.After}.Position()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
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
	answer, visibility, err := s.agentsPageOf(r.Context(), w, roster, query, position)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !roster.Answered {
		answer.Unread = append(answer.Unread, "state")
	}
	if query.includes(agentsIncludePods) && !s.addPods(w, r, roster, visibility, answer.Items) {
		answer.Unread = append(answer.Unread, agentsIncludePods)
	}
	if query.includes(agentsIncludeAsks) && !s.addAsks(r, person, answer.Items) {
		answer.Unread = append(answer.Unread, agentsIncludeAsks)
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

// admitAgentsV2 refuses what the query may not ask for, and answers the person whose asks it counts.
func (s *Server) admitAgentsV2(r *http.Request, query agentsV2Query) (person model.Actor, err error) {
	if err := query.check(); err != nil {
		return person, err
	}
	if query.includes(agentsIncludePods) {
		caller, _, _ := core.AdmittedCallerOf(r)
		facts := core.PolicyTokenFacts(core.Policy{Read: apilegion.AgentPodsRead}, http.MethodGet)
		if err := core.LimitedCallerRefusal(caller, facts, s.LimitedTokenMessages(), http.MethodGet, r); err != nil {
			return person, err
		}
	}
	if query.includes(agentsIncludeAsks) {
		return s.PersonOf(r)
	}
	return person, nil
}

func (s *Server) agentsPageOf(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, query agentsV2Query, position core.SessionPosition) (answer agentsPage, visibility core.RosterVisibility, err error) {
	agents, sessionID := apiaccess.Of(s.Server), func(id string) string { return id }
	var page core.Page[string]
	if query.named() {
		named, seen, err := agents.NamedAgents(ctx, w, roster, query.IDs, query.Role, query.includes(agentsIncludePods))
		if err != nil {
			return answer, visibility, err
		}
		page, visibility = core.SessionPage(named, position, sessionID), seen
	} else {
		seen, err := agents.SeenAgents(ctx, w, roster, query.Sort)
		if err != nil {
			return answer, visibility, err
		}
		page = core.OrderedSessionPage(seen, position, sessionID)
	}
	if query.Limit == 0 { // To cut a page, a limit of 0 is the whole list.
		page.Items = nil
	}
	told, err := agents.AgentRows(ctx, roster, page.Items)
	if err != nil {
		return answer, visibility, err
	}
	rows := make([]agentRow, len(told))
	for index, agent := range told {
		rows[index].AgentResponse = agent
	}
	answer.Page = core.NewPage(rows, page.Total, query.PageQuery)
	return answer, visibility, nil
}

func (s *Server) addPods(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, visibility core.RosterVisibility, rows []agentRow) (read bool) {
	if s.Deps.PodView == nil {
		return true
	}
	if !roster.Answered {
		return false
	}
	var running []string
	for _, row := range rows {
		if roster.Lists(row.SessionID) {
			running = append(running, row.SessionID)
		}
	}
	if len(running) == 0 {
		return true
	}
	pods, unavailable := apilegion.Of(s.Server).PodsOf(w, r, visibility, running)
	for _, pod := range pods {
		index := slices.IndexFunc(rows, func(row agentRow) bool { return row.SessionID == pod.SessionID })
		rows[index].Pod = &pod.AgentPod
	}
	return unavailable == ""
}

func (s *Server) addAsks(r *http.Request, person model.Actor, rows []agentRow) (read bool) {
	counts, err := apiinbox.Of(s.Server).SessionAskCounts(r, person)
	if err != nil {
		s.Log().WarnContext(r.Context(), "dispatch: cannot count the open asks of a person by session",
			append([]any{"operation", core.RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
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
