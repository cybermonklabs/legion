package refs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// IssuePriorityReadTerms resolves numeric priorities for a caller without disclosing hidden
// ancestors. A read at a cut derives its retained values from that cut, never today's projection.
func IssuePriorityReadTerms(ctx context.Context, subjects, resolved string) string {
	walk := resolved + "_read"
	return IssuePriorityTermsOver(subjects, walk) + ", " + retainedPriorityTerms(ctx, walk, resolved)
}

// IssuePriorityReadTermsOn resolves numeric priorities over an existing issue chain while
// retaining values whose inheritance passes through an ancestor the caller cannot read.
func IssuePriorityReadTermsOn(ctx context.Context, chain string) string {
	return IssuePriorityReadTermsOnto(ctx, chain, "priority_resolved")
}

// IssuePriorityReadTermsOnto is IssuePriorityReadTermsOn under the term name resolved, for a statement that resolves
// the priorities of two chains.
func IssuePriorityReadTermsOnto(ctx context.Context, chain, resolved string) string {
	walk := resolved + "_read"
	return walk + `_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from ` + chain + ` c where c.priority_open
	), ` + issuePriorityAnswer(walk) + ", " + retainedPriorityTerms(ctx, walk, resolved)
}

func retainedPriorityTerms(ctx context.Context, walk, resolved string) string {
	truncated := resolved + "_truncated"
	retained := `select r.issue_key, r.priority,
		(select shown.key from issues shown where shown.key = r.priority_source) as source
		from issue_resolved r where r.issue_key in (select start from ` + truncated + `)`
	if cut, held := asof.CutFrom(ctx); held {
		retained = `select r.issue_key, r.priority, r.source
		from public.dispatch_issue_priorities_at(array(select start from ` + truncated + `), ` + cut.Literal() + `) r`
	}
	return truncated + ` as materialized (
		select distinct c.start
		from ` + walk + `_chain c
		where c.priority is null and c.parent_key is not null and c.depth < ` + issueDepthCapSQL + `
			and not exists (
				select 1 from ` + walk + `_chain above
				where above.start = c.start and above.depth = c.depth + 1)
	), ` + resolved + ` as (
		select w.key, w.priority, w.source from ` + walk + ` w
		union all
		select r.issue_key as key, r.priority, r.source from (` + retained + `) r
		where r.priority is not null
			and not exists (select 1 from ` + walk + ` w where w.key = r.issue_key)
	)`
}
