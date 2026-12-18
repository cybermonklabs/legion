package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// workflowChangesQuery is the query of GET /api/v2/workflow-changes.
type workflowChangesQuery struct {
	// Day is the UTC day, YYYY-MM-DD: the writes whose time falls in it.
	Day string `query:"day" required:"true"`
}

// workflowChangesV2 is GET /api/v2/workflow-changes's answer: the day's writes, oldest first.
type workflowChangesV2 struct {
	Changes []workflowChangeV2 `json:"changes" nullable:"false"`
}

// workflowChangeV2 is one write of an issue's plan or of a run of its acceptance step: the
// workflow node, which of the two it is, its issue, and the time Dispatch stamped the write with.
type workflowChangeV2 struct {
	Node      string    `json:"node"`
	Kind      string    `json:"kind" enum:"plan,acceptance"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// workflowChangesStatement reads the writes in [$1, $2) of the plans and the acceptance runs of
// the issues whose project the viewer bound at $3 sees, oldest first. A write's tuples share the
// one time its writer stamped (workflowstore.appendTuples), so each distinct time of a node is one
// write.
var workflowChangesStatement = `
	select distinct n.id, case n.kind when 'plan' then 'plan' else 'acceptance' end, i.key, t.at
	from workflow_tuples t
	join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
	join issues i on i.key = n.attributes ->> 'issue'
	where t.at >= $1 and t.at < $2
	  and (n.kind = 'plan' or n.kind = 'step' and n.attributes ->> 'role' = 'acceptance')
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	order by 4, 2, 1`

// getWorkflowChanges answers GET /api/v2/workflow-changes: each write of an issue's plan and of a
// run of its acceptance step in a UTC day that the caller may see, oldest first. Such a write
// appends no event (workflowstore.NoEvent), so this is the read of its time. A caller with no
// identity is refused before the query is read, and a missing day or one that is no date is 400
// INVALID_QUERY. It writes nothing.
func (s *server) getWorkflowChanges(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[workflowChangesQuery](r)
	day, err := time.Parse(time.DateOnly, query.Day)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("day must be a UTC date, YYYY-MM-DD (got %q)", query.Day))
		return
	}
	viewer, err := s.viewerOf(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := s.deps.Store.Pool.Query(r.Context(), workflowChangesStatement, day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	answer := workflowChangesV2{Changes: []workflowChangeV2{}}
	for rows.Next() {
		var change workflowChangeV2
		if err := rows.Scan(&change.Node, &change.Kind, &change.Issue, &change.ChangedAt); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		change.ChangedAt = change.ChangedAt.UTC()
		answer.Changes = append(answer.Changes, change)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
