package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
)

const eventCopyProject = `coalesce(e.project_key, i.project_key, ar.project_key)`

// A kept envelope can predate the project's current access rules. Its topic is
// a role, not an owner; recover the origin from the stored event before replay.
var keptCopyProjectSQL = `
	select coalesce(` + eventCopyProject + `, ''),
	       ` + accessrule.SightMayWithholdSQL("p") + `, ` + accessrule.AnySightMayWithholdSQL() + `
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id
	left join projects p on p.key = ` + eventCopyProject + `
	where e.id = $1`

func prepareKeptDelivery(ctx context.Context, deps Deps, item contracts.Envelope, forward *roleForward) (contracts.Envelope, bool, error) {
	id, err := keptOutboxEventID(item.SourceEventID)
	if err != nil {
		return item, false, err
	}
	if deps.Store == nil {
		return item, false, fmt.Errorf("no store for kept outbox event %d", id)
	}
	var project string
	var judged, masks bool
	if err := deps.lanes.statement(func() error {
		return deps.Store.Pool.QueryRow(ctx, keptCopyProjectSQL, id).Scan(&project, &judged, &masks)
	}); err != nil {
		return item, false, fmt.Errorf("read the origin of kept event %d: %w", id, err)
	}
	if judged && project != "" {
		forward.requireKnownHolder()
		withholdFromUnseenHolder(ctx, deps, forward, id, project)
		if forward.err != nil || forward.skip == heldUnseen {
			return item, forward.skip == heldUnseen, forward.err
		}
	}
	if masks {
		return maskOneCopy(ctx, deps, item, copyReaderFor(item.Topic, forward, project))
	}
	return item, false, nil
}

// A shared copy cannot assume another project's private credential. Public
// references also have to be visible to any limited member reading the origin.
var copyReferenceSightSQL = `
	select r.kind, r.id, r.reader, r.origin
	from jsonb_to_recordset($1::jsonb) r(kind text, id text, reader text, origin text)
	left join agent_sessions named_session on r.kind = 'session' and named_session.id = r.id
	left join issues named_issue on r.kind = 'issue' and named_issue.key = r.id
	left join asks named_ask on r.kind = 'ask' and named_ask.id = case when pg_input_is_valid(r.id, 'uuid') then r.id::uuid end
	left join issues ask_issue on ask_issue.key = named_ask.issue_key
	left join artifacts named_artifact on named_artifact.id = case
		when r.kind = 'artifact' and pg_input_is_valid(r.id, 'uuid') then r.id::uuid else named_ask.artifact_id end
	left join projects target on target.key = coalesce(named_session.project_key, named_issue.project_key,
		ask_issue.project_key, named_artifact.project_key)
	left join projects origin on origin.key = r.origin
	where (r.kind = 'session' and r.id = r.reader)
	   or (target.key is not null and case when r.reader <> '' then ` + accessrule.SessionSeesProjectClause("r.reader", "target") + `
	      else target.key = r.origin or (target.visibility = 'public' and not exists (
		select 1 from people person where person.member_kind = 'restricted'
		  and (origin.key is null or ` + accessrule.PersonSeesProjectSQL("person.email", "person.member_kind", "origin") + `)
		  and not ` + accessrule.PersonSeesProjectSQL("person.email", "person.member_kind", "target") + `)) end)`

type issueCopyFields struct {
	values   map[string]any
	sees     func(kind, id string) bool
	withheld []string
}

// A hidden ancestor cuts off the remainder of the chain even if a later
// ancestor would be visible on its own.
func (f *issueCopyFields) maskIssueReferences() {
	priorityHidden := false
	for _, field := range [...]string{"parent", "priority_from"} {
		if id, _ := f.values[field].(string); id != "" && !f.sees("issue", id) {
			f.values[field] = nil
			f.withheld = append(f.withheld, field)
			priorityHidden = priorityHidden || field == "priority_from"
		}
	}
	for _, field := range [...]string{"ancestors", "blocked_by", "needs"} {
		list, _ := f.values[field].([]any)
		if len(list) == 0 {
			continue
		}
		kept := list[:0]
		for _, item := range list {
			if id, ok := item.(string); ok && !f.sees("issue", id) {
				if field == "ancestors" {
					priorityHidden = true
					break
				}
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) != len(list) {
			f.values[field] = kept
			f.withheld = append(f.withheld, field)
		}
	}
	if priorityHidden {
		if f.values["priority_from"] != nil {
			f.values["priority_from"] = nil
			f.withheld = append(f.withheld, "priority_from")
		}
		if f.values["resolved_priority"] != nil {
			f.values["resolved_priority"] = nil
			f.withheld = append(f.withheld, "resolved_priority")
		}
	}
	if list, _ := f.values["references_changed"].([]any); len(list) > 0 {
		kept := list[:0]
		for _, item := range list {
			kind, id := changedCopyReference(item)
			if kind != "" && !f.sees(kind, id) {
				continue
			}
			kept = append(kept, item)
		}
		if len(kept) != len(list) {
			if len(kept) == 0 {
				delete(f.values, "references_changed")
			} else {
				f.values["references_changed"] = kept
			}
			f.withheld = append(f.withheld, "references_changed")
		}
	}
}

func appendIssueReferences(fields map[string]any, appendRef func(kind, id string)) {
	for _, field := range [...]string{"parent", "priority_from"} {
		id, _ := fields[field].(string)
		appendRef("issue", id)
	}
	for _, field := range [...]string{"ancestors", "blocked_by", "needs"} {
		list, _ := fields[field].([]any)
		for _, item := range list {
			id, _ := item.(string)
			appendRef("issue", id)
		}
	}
	if list, _ := fields["references_changed"].([]any); len(list) > 0 {
		for _, item := range list {
			kind, id := changedCopyReference(item)
			appendRef(kind, id)
		}
	}
}

func changedCopyReference(item any) (kind, id string) {
	ref, _ := item.(map[string]any)
	kind = copyString(ref, "kind")
	switch kind {
	case "issue":
		return kind, copyString(ref, "id")
	case "ask", "artifact":
		return kind, canonicalID(copyString(ref, "id"))
	case "block":
		return "artifact", canonicalID(copyString(ref, "artifact_id"))
	default:
		return "", ""
	}
}

func dependentIssueMember(eventType string) string {
	switch eventType {
	case "child.added", "child.removed", "child.status":
		return "child_key"
	case "result.recorded", "result.retracted":
		return "issue"
	default:
		return ""
	}
}
