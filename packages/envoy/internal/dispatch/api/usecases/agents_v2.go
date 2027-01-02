package usecases

import (
	"context"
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
	ctx, answer, err := s.agentsPageOf(w, r, roster, query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r = r.WithContext(ctx)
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

// agentsPageOf answers the page, and the context that carries the caller's projects by which it was decided. To read the
// pods of the page can take many seconds, so it decides the page again where it waited for them.
func (s *Server) agentsPageOf(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, query agentsV2Query) (_ context.Context, answer agentsPage, err error) {
	ctx, seen, visibility, err := s.decideAgents(r.Context(), w, roster, query, nil)
	if err != nil {
		return ctx, answer, err
	}
	place := placeOfAgent(roster, query.Sort)
	page, next := core.SortedPage(r, query.PageQuery, seen, place)
	withPods := query.includes(agentsIncludePods) && s.Deps.PodView != nil
	var pods map[string]*apilegion.AgentPod
	if running := slices.DeleteFunc(slices.Clone(page.Items), func(id string) bool { return !roster.Lists(id) }); withPods && len(running) > 0 {
		var waited bool
		if pods, waited = s.readPods(ctx, w, &visibility, running); waited {
			if ctx, err = s.CallerAfterWait(ctx); err == nil {
				ctx, seen, _, err = s.decideAgents(ctx, w, roster, query, &visibility)
			}
			if err != nil {
				return ctx, answer, err
			}
			page, next = core.SortedPage(r, query.PageQuery, seen, place)
		}
	}
	told, err := apiaccess.Of(s.Server).AgentRows(ctx, roster, page.Items)
	if err != nil {
		return ctx, answer, err
	}
	rows, podUnread := make([]agentRow, len(told)), withPods && !roster.Answered
	for index, agent := range told {
		pod, read := pods[agent.SessionID]
		rows[index] = agentRow{AgentResponse: agent, Pod: pod}
		podUnread = podUnread || withPods && !read && roster.Lists(agent.SessionID)
	}
	answer.Page, answer.Next = core.NewPage(rows, page.Total, query.PageQuery), next
	if !roster.Answered {
		answer.Unread = append(answer.Unread, "state")
		if len(query.Role) > 0 {
			answer.Unread = append(answer.Unread, "role")
		}
	}
	if podUnread {
		answer.Unread = append(answer.Unread, agentsIncludePods)
	}
	return ctx, answer, nil
}

// decideAgents answers the sessions of the list for the caller that ctx carries. before is what an earlier decision held,
// whose pod bindings it does not wait for again.
func (s *Server) decideAgents(ctx context.Context, w http.ResponseWriter, roster core.RouteRoster, query agentsV2Query, before *core.RosterVisibility) (_ context.Context, seen []string, visibility core.RosterVisibility, err error) {
	agents := apiaccess.Of(s.Server)
	if query.named() {
		named, err := agents.NamedSessions(ctx, roster, query.IDs, query.Role)
		if err != nil {
			return ctx, seen, visibility, err
		}
		if before != nil {
			visibility, err = s.RosterVisibilityAfterWait(ctx, named, *before)
		} else {
			var after context.Context
			after, visibility, err = s.AgentRosterVisibility(ctx, w, named, nil)
			if err == nil && after != ctx && len(query.Role) > 0 {
				// A role names a session only while the caller sees the project of the role.
				named, err = agents.NamedSessions(after, roster, query.IDs, query.Role)
			}
			ctx = after
		}
		if err != nil {
			return ctx, seen, visibility, err
		}
		seen = slices.DeleteFunc(named, func(id string) bool { return !visibility.Seen[id] })
	} else if ctx, seen, err = agents.SeenAgents(ctx, w, roster, query.Sort); err != nil {
		return ctx, seen, visibility, err
	}
	return ctx, seen, visibility, nil
}

// readPods answers the pod of each running session that it could ask for, nil for one that has none, and whether it waited
// for the bindings or for the series.
func (s *Server) readPods(ctx context.Context, w http.ResponseWriter, visibility *core.RosterVisibility, running []string) (map[string]*apilegion.AgentPod, bool) {
	waitedForBindings := s.ReadPodBindings(ctx, w, visibility)
	rows, waitedForSeries, err := apilegion.Of(s.Server).PodsOf(ctx, w, *visibility, running)
	if err != nil {
		s.logUnread(ctx, w, "dispatch: cannot read the pods of the listed agents", err)
	}
	pods := make(map[string]*apilegion.AgentPod, len(running))
	for _, id := range running {
		if _, bound := visibility.Bindings[id]; err == nil || visibility.BindingErr == nil && !bound {
			pods[id] = nil
		}
	}
	for _, row := range rows {
		pods[row.SessionID] = &row.AgentPod
	}
	return pods, waitedForBindings || waitedForSeries
}

// logUnread logs a part that the answer names in unread, unless the read failed because the caller left.
func (s *Server) logUnread(ctx context.Context, w http.ResponseWriter, failed string, err error) {
	if !accesslog.ClosedByClient(w, err) {
		s.Log().WarnContext(ctx, failed, append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	}
}

func (s *Server) addAsks(w http.ResponseWriter, r *http.Request, person model.Actor, rows []agentRow) (read bool) {
	sessions := make([]string, len(rows))
	for index, row := range rows {
		sessions[index] = row.SessionID
	}
	counts, err := apiinbox.Of(s.Server).SessionAskCounts(r, person, sessions)
	if err != nil {
		s.logUnread(r.Context(), w, "dispatch: cannot count the open asks of a person by session", err)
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
