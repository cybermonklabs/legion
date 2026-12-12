
		select t.to_id, n.id, n.attributes, (select count(*) from (select 1 from workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = n.kind and r.from_id = n.id and r.to_kind <> 'value') own)
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = 'issue' and t.to_id = any($1) and t.kind = 'part_of'
			and t.from_kind = 'step' and t.asserted
	