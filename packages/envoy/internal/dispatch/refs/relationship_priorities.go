package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// IssuePriorityReadTerms is IssuePriorityTermsOver for a reader who may not see every issue. A
// climb that ends below a parent the reader cannot see keeps the priority it inherits from above
// that parent, and names its source only where the reader sees it. The term is materialized, so a
// statement that joins it to each of its rows asks for the values above hidden parents once.
func IssuePriorityReadTerms(subjects, resolved string) string {
	walk := resolved + "_read"
	return IssuePriorityTermsOver(subjects, walk) + `, ` + retainedPriorityTerms(walk, resolved, resolved+" as materialized")
}

// IssuePriorityReadTermsOfRows is IssuePriorityReadTerms over the rows of IssuePriorityTermsOfRows,
// with a term that is not materialized.
func IssuePriorityReadTermsOfRows(rows, resolved string) string {
	walk := resolved + "_read"
	return IssuePriorityTermsOfRows(rows, walk) + `, ` + retainedPriorityTerms(walk, resolved, resolved+" as")
}

// ReadPastHiddenParents gives a statement that resolves priorities with IssuePriorityTerms the form
// for a reader who may not see every issue. A reader who sees every issue is sent the statement as
// it is, so its plan does not depend on the other form. A statement that does not hold those terms
// would read on without the priorities from above a hidden parent, so it is refused.
func ReadPastHiddenParents(statement string) string {
	if !strings.Contains(statement, IssuePriorityTerms) {
		panic("refs: a statement for a reader who may not see every issue resolves no priority with IssuePriorityTerms")
	}
	return strings.ReplaceAll(statement, IssuePriorityTerms, issueReaderPriorityTerms)
}

var issueReaderPriorityTerms = IssuePriorityReadTerms("subjects", "priority_resolved")

// IssuePriorityReadTermsOn is IssuePriorityReadTerms over an issue chain the statement already
// walks, with a term that is not materialized.
func IssuePriorityReadTermsOn(chain, resolved string) string {
	walk := resolved + "_read"
	return IssuePriorityTermsNamed(walk, chain) + `, ` + retainedPriorityTerms(walk, resolved, resolved+" as")
}

func retainedPriorityTerms(walk, resolved, term string) string {
	cut := resolved + "_truncated"
	return belowHiddenParentTerm(cut, walk+"_chain", "c.priority is null and ") + `, ` + term + ` (
		select w.key, w.priority, w.source from ` + walk + ` w
		union all
		select ` + InheritedPriority(cut) + `
	)`
}

// BelowHiddenParentTerm is a term called name whose one row lists in starts the issues whose climb
// in chain, a term of IssueChainTerm, ends below a parent the reader cannot see.
func BelowHiddenParentTerm(name, chain string) string {
	return belowHiddenParentTerm(name, chain, "")
}

func belowHiddenParentTerm(name, chain, only string) string {
	return name + ` as materialized (
		select array_agg(c.start) as starts
		from ` + chain + ` c
		where ` + only + `c.parent_key is not null and c.depth < ` + issueDepthCapSQL + `
		  and not exists (
			select 1 from ` + chain + ` above
			where above.start = c.start and above.depth = c.depth + 1
		  )
	)`
}

// InheritedPriority selects the key, priority and shown source of each issue that the one row of
// term lists in starts and that inherits a priority. A row that lists none calls no function.
func InheritedPriority(term string) string {
	return `v.issue_key, v.priority, v.priority_source
		from ` + term + ` cut
		cross join lateral dispatch_issue_inherited_values(cut.starts, ` + asof.CutArgument + `) v
		where cut.starts is not null and v.priority is not null`
}
