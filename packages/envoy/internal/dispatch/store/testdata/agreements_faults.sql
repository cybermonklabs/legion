create view agreement_faults as
with places as (
  select n.id as address, a.id as artifact_id, split_part(n.id, '#', 2) as block_id
  from graph_nodes n join artifacts a on a.ref_key = split_part(n.id, '#', 1)
  where n.kind = 'block' and n.supertag = 'decision'
), links as (
  select distinct on (from_id, to_id) from_id as address, to_id as login, asserted, coalesce(writer -> 'act' ->> 'token_id', writer -> 'act' ->> 'session') as agent
  from graph_tuples, coalesce(who, public.dispatch_event_actor(source_event)) writer where from_kind = 'block' and kind = 'kept_by' order by from_id, to_id, seq desc
), words as (
  select distinct on (from_id) from_id as address, case when asserted then to_id end as text_sha256
  from graph_tuples where from_kind = 'block' and kind = 'kept_text_sum' order by from_id, seq desc
)
select 'an agreement is lost, or one stands that nobody made' as fault, coalesce(w.login, g.login) || ' ' || coalesce(w.block_id, g.block_id) || ' ' || coalesce(w.text_sha256, g.text_sha256) as at
from wanted w full join (select * from agreements where artifact_id is not null) g using (login, artifact_id, block_id, text_sha256)
where w.login is null or g.id is null
union all
select 'an agreement names another maker', w.login || ' ' || w.block_id || ' ' || w.text_sha256
from wanted w join agreements g using (login, artifact_id, block_id, text_sha256) where coalesce(g.token_id, g.session) is distinct from w.agent
union all
select 'an old row names no agreement', k.block_id || ' ' || k.kept_by || ' ' || k.text_sha256
from decision_keeps k where not exists (select from agreements g
  where (g.login, g.artifact_id, g.block_id, g.text_sha256, g.changed_version, g.agreed_at) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256, k.changed_version, k.kept_at))
union all
select 'an agreement has no old row', g.block_id || ' ' || g.login
from agreements g where g.artifact_id is not null and not exists (select from decision_keeps k where (k.artifact_id, k.block_id) = (g.artifact_id, g.block_id))
union all
select 'the links name other people than the old row', p.address
from places p left join decision_keeps k using (artifact_id, block_id)
where array(select l.login from links l where l.address = p.address and l.asserted) is distinct from array_remove(array[k.kept_by], null)
union all
select 'the link names another maker than the agreement', p.address
from places p join decision_keeps k using (artifact_id, block_id) join links l on (l.address, l.login) = (p.address, k.kept_by) and l.asserted
join agreements g on (g.login, g.artifact_id, g.block_id, g.text_sha256) = (k.kept_by, k.artifact_id, k.block_id, k.text_sha256)
where l.agent is distinct from coalesce(g.token_id, g.session)
union all
select 'the value is another text than the old row has', p.address
from places p left join decision_keeps k using (artifact_id, block_id) left join words w on w.address = p.address
where w.text_sha256 is distinct from nullif(k.text_sha256, '')
union all
select 'a link names a person without a node', l.login from links l where not exists (select from graph_nodes n where n.kind = 'person' and n.id = l.login)
union all
select 'a heading has a link', address from links where address like '%#h%';
