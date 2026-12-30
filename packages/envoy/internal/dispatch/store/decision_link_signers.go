package store

// decisionLinkSigners is the step of the key fill that signs the link from a decision to the agent that made it with that agent,
// where somebody else signed it. A reader sees the link by the project of the agent's own entry, which the stamp of
// graph_tuples takes from the link's signer (projectOfAgent).
//
// The entry stands among the authors of the first version that holds the decision and names the agent: in the decision's
// document, or in the one that the decision moved from. An entry without a project hides nothing, so its link keeps its
// signer. No answer, event or page shows a link's signer.
//
// The stamp holds the node of each decision against every save that changes it until the transaction ends, so the links are
// signed in batches and not by a migration. A server from before the one that signs these links itself (refs/typed_facts.go) would
// write further ones after the last pass, so this step comes a release later than that server.
var decisionLinkSigners = keyFill{table: "graph_tuples", over: "graph_nodes", progress: "decision_link_signers", writes: []string{"who"}, statement: `with signed as (
	update public.graph_tuples link set who = entry.author
	from public.graph_nodes decision
	cross join lateral (
		select t.seq, t.to_id from public.graph_tuples t
		where t.from_kind = 'block' and t.from_id = decision.id and t.kind = 'decided_by' and t.to_kind = 'session' and t.asserted
			and t.who ->> 'id' is distinct from t.to_id
		offset 0
	) signed_by_another
	cross join lateral (
		select author from (
			select decision.id as address
			union all
			select moved.from_id from public.graph_tuples moved
			where moved.to_kind = 'block' and moved.to_id = decision.id and moved.kind = 'moved_to' and moved.from_kind = 'block' and moved.asserted
		) place
		join public.artifacts document on document.ref_key = split_part(place.address, '#', 1)
		cross join lateral (select min(held.version) as first from public.document_block_texts held
			where held.artifact_id = document.id and held.block_id = substr(place.address, length(document.ref_key) + 2)) held
		join public.artifact_versions version on version.artifact_id = document.id and version.number >= held.first
		cross join lateral jsonb_array_elements(case when jsonb_typeof(version.authors) = 'array' then version.authors else '[]' end) author
		where author ->> 'kind' = 'session' and author ->> 'id' = signed_by_another.to_id
		order by version.created_at, version.number limit 1
	) entry
	where decision.ctid >= $1::tid and decision.ctid < $2::tid and decision.kind = 'block' and decision.supertag = 'decision'
		and link.seq = signed_by_another.seq and entry.author ->> 'project' is not null
	returning 1
) select count(*), count(*), 0 from signed`}
