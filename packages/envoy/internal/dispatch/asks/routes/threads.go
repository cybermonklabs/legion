package routes

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// AskThreadsV2Query asks for the asks on an issue by the last activity in their threads.
type AskThreadsV2Query struct {
	threadpage.LogQuery
	State   string   `query:"state" closedset:"all_or_ask_state" default:"all"`
	Include []string `query:"include,comma" enum:"thread" renders:"thread"`
}

// AskThreadV2 is an ask and the time of the last activity in its thread.
type AskThreadV2 struct {
	displaymodel.AskV2
	LastActivityAt string `json:"last_activity_at"`
}

// ListThreadsV2 lists the asks on an issue by the last activity in their threads, on /api/v2.
func (h *Routes) ListThreadsV2(w http.ResponseWriter, r *http.Request, owner Owner, query AskThreadsV2Query) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	page, err := query.Page()
	if err == nil {
		err = h.Asks.Check(r.Context(), owner.Held)
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	selected, err := h.Asks.Reads.ThreadPageUnchecked(r.Context(), *owner.IssueKey, query.State, page)
	if err == nil {
		err = page.RequireReached(selected, func(first threadpage.Page) (threadpage.Selected, error) {
			return h.Asks.Reads.ThreadPageUnchecked(r.Context(), *owner.IssueKey, asks.StateAll, first)
		})
	}
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	items := make([]AskThreadV2, len(selected.Positions))
	if len(items) > 0 {
		include := including{threads: slices.Contains(query.Include, "thread")}
		shown, err := h.Asks.Show(r.Context(), nil, include.reader(caller.Actor), asks.Picked(selected.IDs()), include.showing())
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		rows, err := finishedV2(r.Context(), shown, include, h.Kit.Trees(r.Context(), texttrees.Wanted(r)))
		if err != nil {
			h.Kit.Refuse(w, r, err)
			return
		}
		for index, row := range rows {
			items[index] = AskThreadV2{AskV2: row, LastActivityAt: selected.Positions[index].Activity()}
		}
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, selected.Total, query.PageQuery))
}
