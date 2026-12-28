-- A reader sees the link from a decision to the agent that made it by the project of the agent's own entry, which the stamp of
-- graph_tuples takes from the link's signer (projectOfAgent in store/row_security_graph.go). Where somebody else signed the link,
-- the entry stands among the authors of the first version that holds the decision and names the agent: in the decision's document,
-- or in the one that the decision moved from.
--
-- An entry without a project hides nothing, so its link keeps its signer. No answer, event or page shows a link's signer.
--
-- The stamp gives each changed link its keys, so this file comes after the one that installs the stamp's last form. A link that is
-- signed by its agent is not read again, so a second run changes nothing.
set local lock_timeout = '500ms';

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
  join public.artifact_versions version on version.artifact_id = document.id and version.number >= (
    select min(held.version) from public.document_block_texts held
    where held.artifact_id = document.id and held.block_id = substr(place.address, length(document.ref_key) + 2))
  cross join lateral jsonb_array_elements(case when jsonb_typeof(version.authors) = 'array' then version.authors else '[]' end) author
  where author ->> 'kind' = 'session' and author ->> 'id' = signed_by_another.to_id
  order by version.created_at, version.number limit 1
) entry
where decision.kind = 'block' and decision.supertag = 'decision' and link.seq = signed_by_another.seq
  and entry.author ->> 'project' is not null;
