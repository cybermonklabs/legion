package asof

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueRecordKinds are the kinds of the work records of an issue, as a list of SQL: each one but the priority.
var issueRecordKinds = store.QuoteLiterals(slices.DeleteFunc(slices.Clone(store.WorkRecordKinds[:]), func(kind string) bool {
	return kind == "priority"
}))

// WithWorkflowRecords is c for a read of an issue's own work records: their nodes and facts, which
// hold no row at any other cut, read as they stood at c. A fact is never changed after its insert,
// and each write of a node states a fact for every attribute it sets, so a node at the cut holds the
// newest value of each attribute that a fact gives by then.
func (c Cut) WithWorkflowRecords() Cut {
	c.workflowRecords = true
	return c
}

var workflowRecordShadows = [...]shadow{
	{Table: "graph_tuples", Definition: graphTuplesWithRecordsShadow},
	{Table: "graph_nodes", Definition: graphNodesWithRecordsShadow},
}

var workflowRecordTemplates = func() (templates [len(shadows)]*shadowTemplate) {
	for _, recorded := range workflowRecordShadows {
		template := templateOf(recorded)
		templates[shadowNamed(recorded.Table, true)] = &template
	}
	return templates
}()

func (c Cut) template(index int) *shadowTemplate {
	if recorded := workflowRecordTemplates[index]; c.workflowRecords && recorded != nil {
		return recorded
	}
	return &shadowTemplates[index]
}

func graphNodesShadow(string) string {
	return "select * from public.graph_nodes where kind not in (" + issueRecordKinds + ")"
}

func graphTuplesWithRecordsShadow(cut string) string {
	return "select * from public.graph_tuples where at <= " + cut + " and (" + factOfAPriority + " or from_kind in (" + issueRecordKinds + "))"
}

func graphNodesWithRecordsShadow(cut string) string {
	return `select n.kind, n.id, n.supertag, n.visibility, n.state, held.attributes, n.made_at, n.made_by, n.source_event,
		n.project_key, n.parties, n.subject_project, n.owner, n.subject_parties, n.target_project_keys, n.target_owner_required,
		n.target_parties, n.copied_project_keys, n.copied_owner_required, n.copied_parties
	from public.graph_nodes n
	cross join lateral (
		select case when n.kind not in (` + issueRecordKinds + `) then n.attributes else (
			select coalesce(jsonb_object_agg(fact.kind, case jsonb_typeof(n.attributes->fact.kind)
				when 'string' then to_jsonb(fact.to_id) else fact.to_id::jsonb end), '{}'::jsonb)
			from (
				select distinct on (v.kind) v.kind, v.to_id
				from public.graph_tuples v
				where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value' and v.asserted
					and n.attributes ? v.kind and v.at <= ` + cut + `
				order by v.kind, v.seq desc
			) fact
		) end as attributes
		offset 0
	) held
	where n.kind not in (` + issueRecordKinds + `) or n.made_at <= ` + cut
}
