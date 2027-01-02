package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ReadPastHiddenParents gives a statement that resolves priorities with IssuePriorityTerms the form for a reader who may not
// see every issue, which needs the rule store.OwnerReadsIssueInheritance. An issue whose climb ends below a parent that the
// reader doesn't see keeps the priority from above it, and the source is named only where the reader sees it. The terms are
// materialized, so a statement that joins them to each of its rows asks for those priorities once. A statement without
// IssuePriorityTerms would read on without them, so it panics.
func ReadPastHiddenParents(statement string) string {
	if !strings.Contains(statement, IssuePriorityTerms) {
		panic("refs: a statement for a reader who may not see every issue resolves no priority with IssuePriorityTerms")
	}
	return strings.ReplaceAll(statement, IssuePriorityTerms, priorityTermsPastHiddenParents)
}

var priorityTermsPastHiddenParents = IssuePriorityTermsOver("subjects", "priority_resolved_seen") + `, priority_resolved_cut as materialized (
		select array_agg(c.start) as starts
		from priority_resolved_seen_chain c
		where c.priority is null and c.parent_key is not null and c.depth < ` + issueDepthCapSQL + `
		  and not exists (
			select 1 from priority_resolved_seen_chain above
			where above.start = c.start and above.depth = c.depth + 1
		  )
	), priority_resolved as materialized (
		select seen.key, seen.priority, seen.source from priority_resolved_seen seen
		union all
		select v.issue_key, v.priority, v.priority_source
		from priority_resolved_cut cut
		cross join lateral dispatch_issue_inherited_values(cut.starts, ` + store.CutArgument + `) v
		where cut.starts is not null and v.priority is not null
	)`
