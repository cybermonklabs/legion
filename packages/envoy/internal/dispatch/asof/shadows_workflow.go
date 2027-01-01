package asof

// WithWorkflowRecords is c for a read of the workflow's own records: workflow_nodes and
// workflow_tuples, which hold no row at any other cut, read as they stood at c. A tuple is never
// changed after its insert, and each write of a node appends a value tuple for every attribute it
// sets, so a node at the cut holds the newest value of each attribute that a tuple gives by then.
func (c Cut) WithWorkflowRecords() Cut {
	c.workflowRecords = true
	return c
}

var workflowRecordShadows = [...]shadow{
	{Table: "workflow_tuples", Definition: workflowTuplesShadow},
	{Table: "workflow_nodes", Definition: workflowNodesShadow},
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

func workflowTuplesShadow(cut string) string {
	return "select * from public.workflow_tuples where at <= " + cut
}

func workflowNodesShadow(cut string) string {
	return `select n.kind, n.id, n.supertag, n.visibility, n.state, held.attributes, n.made_at, n.made_by, n.source_event,
		n.plan_cancellation_answers, n.project_key, n.owner, n.parties, n.writer_project, n.writer_person, n.writer_recorded,
		n.writer_decides, n.writer_project_known, n.writer_origin, n.recipient_project
	from public.workflow_nodes n
	cross join lateral (
		select coalesce(jsonb_object_agg(fact.kind, case jsonb_typeof(n.attributes->fact.kind)
			when 'string' then to_jsonb(fact.to_id) else fact.to_id::jsonb end), '{}'::jsonb) as attributes
		from (
			select distinct on (v.kind) v.kind, v.to_id
			from public.workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value' and v.asserted
				and n.attributes ? v.kind and v.at <= ` + cut + `
			order by v.kind, v.seq desc
		) fact
	) held
	where n.made_at <= ` + cut
}
