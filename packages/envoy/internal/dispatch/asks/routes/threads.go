package routes

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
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

// ListThreadsV2 lists the asks on the issue with the key by the last activity in their threads, on
// /api/v2.
func (h *Routes) ListThreadsV2(w http.ResponseWriter, r *http.Request, key string, seen asking.SeenIssue, query AskThreadsV2Query) {
	caller, ok := h.caller(w, r)
	if !ok {
		return
	}
	page, err := query.Page()
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	page.Author, err = h.Kit.AuthorAsked(r.Context(), caller.Actor, page.Author)
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	include := including{threads: slices.Contains(query.Include, "thread")}
	listed, err := h.Asks.ListByActivity(r.Context(), include.reader(caller.Actor), asking.ActivityList{
		Issue: key, Seen: seen, State: query.State, Page: page, Threads: include.threads,
	})
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	rows, err := h.finishedV2(r.Context(), caller.Actor, listed.Shown, include, h.Kit.Trees(r.Context(), texttrees.Wanted(r)))
	if err != nil {
		h.Kit.Refuse(w, r, err)
		return
	}
	items := make([]AskThreadV2, len(rows))
	for index, row := range rows {
		items[index] = AskThreadV2{AskV2: row, LastActivityAt: listed.Positions[index].Activity()}
	}
	h.Kit.Answer(w, http.StatusOK, routing.NewPage(items, listed.Total, query.PageQuery))
}
