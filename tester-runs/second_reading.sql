set local statement_timeout = '20s';
\pset format unaligned
\pset tuples_only on
select 'AT '||now();
select 'OLD TABLE '||coalesce(to_regclass('public.decision_keeps')::text,'gone');
select 'COMPARED '||count(*)||' decisions with an agreement or an old row' from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) c;
select 'APART '||count(*)  from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
  left join decision_keeps k on k.artifact_id = thing.artifact_id and k.block_id = thing.block_id
  left join lateral (
    select g.text_sha256, g.changed_version, g.login, g.agreed_at from agreements g
    where g.artifact_id = thing.artifact_id and g.block_id = thing.block_id
    order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
  where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at);
select 'APART AT '||thing.artifact_id||' '||thing.block_id||': old row '||(k.artifact_id is not null)||', agreement '||(newest.login is not null)||', same words '||(k.text_sha256 is not distinct from newest.text_sha256)||', same version '||(k.changed_version is not distinct from newest.changed_version)||', same person '||(k.kept_by is not distinct from newest.login)||', same time '||(k.kept_at is not distinct from newest.agreed_at)  from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
  left join decision_keeps k on k.artifact_id = thing.artifact_id and k.block_id = thing.block_id
  left join lateral (
    select g.text_sha256, g.changed_version, g.login, g.agreed_at from agreements g
    where g.artifact_id = thing.artifact_id and g.block_id = thing.block_id
    order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
  where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at) order by 1 limit 20;
select 'COUNT agreements with an answer '||count(*) filter (where ask_id is not null)||', with a decision '||count(*) filter (where artifact_id is not null)||', with both or neither '||count(*) filter (where (ask_id is not null) = (artifact_id is not null))||', all '||count(*) from agreements;
select 'COUNT decision_keeps '||(select count(*) from decision_keeps)||', answer_agreements '||(select count(*) from answer_agreements);
select 'NEWER than the migration: '||count(*) from agreements where agreed_at > (select applied_at from schema_migrations where version::text='20270101183002');
select 'FILL paused '||paused||', stopped because '||coalesce('"'||stopped_because||'"','nothing')||', waits for '||coalesce('"'||waits_for||'"','nothing')||', first started '||coalesce(first_started_at::text,'never')||', duty '||duty||', wal/s '||wal_bytes_per_second||', watched until '||coalesce(watched_until::text,'none')||', go_on '||go_on from key_fill_control;
select 'STEPS '||count(*)||', started '||count(started_at)||', done '||count(done_at)||', open '||count(*) filter (where done_at is null)||', open without a table '||count(*) filter (where done_at is null and to_regclass('public.'||table_name) is null) from key_fills;
select 'STEP '||table_name||': started '||coalesce(started_at::text,'never')||', done '||coalesce(done_at::text,'no')||', filled '||filled||', stale '||stale||', unsourced '||coalesce(unsourced::text,'null') from key_fills where table_name ~ 'agreements|decision_keeps' order by 1;
select 'STARTED or DONE: '||coalesce(string_agg(table_name||case when done_at is null then ' (open)' else ' (done)' end, ', ' order by table_name),'none') from key_fills where started_at is not null or done_at is not null;
select 'APART answers, agreements without view '||(select count(*) from (select login,ask_id,answer_event_id,answer_at,agreed_at,token_id,session from agreements where ask_id is not null except select login,ask_id,answer_event_id,answer_at,agreed_at,token_id,session from answer_agreements) x)||', view without agreements '||(select count(*) from (select login,ask_id,answer_event_id,answer_at,agreed_at,token_id,session from answer_agreements except select login,ask_id,answer_event_id,answer_at,agreed_at,token_id,session from agreements where ask_id is not null) x);
select 'LINKS people '||people||', with_a_link '||with_a_link||', with_a_link_and_no_node '||with_a_link_and_no_node from (
with recursive person(id) as (
  (select to_id from graph_tuples where to_kind = 'person' order by to_id limit 1)
  union all
  select (select t.to_id from graph_tuples t where t.to_kind = 'person' and t.to_id > person.id order by t.to_id limit 1) from person where person.id is not null)
select count(*) as people, count(link.seq) as with_a_link,
  count(link.seq) filter (where not exists (select from graph_nodes n where n.kind = 'person' and n.id = person.id)) as with_a_link_and_no_node
from person
left join lateral (select seq from graph_tuples where to_kind = 'person' and to_id = person.id and kind = 'kept_by' limit 1) link on true
where person.id is not null) x;
select 'SEARCHED '||count(*) filter (where kind='person')||' people and '||count(*) filter (where supertag='decision')||' decisions' from graph_nodes where kind='person' or (kind='block' and supertag='decision');
with links as materialized (
  select link.* from graph_nodes person cross join lateral (
    select seq, from_id, to_id, asserted from graph_tuples where to_kind='person' and to_kind<>'value' and to_id=person.id and kind='kept_by') link
  where person.kind='person'),
current_links as (select distinct on (from_id,to_id) * from links order by from_id,to_id,seq desc),
blocks as materialized (select id from graph_nodes where kind='block' and supertag='decision' union select from_id from links),
vals as materialized (
  select v.* from blocks cross join lateral (
    select seq, from_id, to_id, asserted from graph_tuples where from_kind='block' and from_id=blocks.id and kind='kept_text_sum' and to_kind='value') v),
current_vals as (select distinct on (from_id) * from vals order by from_id,seq desc),
said as materialized (select a.ref_key||'#'||g.block_id as address, g.login, g.text_sha256 from agreements g join artifacts a on a.id=g.artifact_id where g.artifact_id is not null)
select 'agreements with a decision '||(select count(*) from agreements where artifact_id is not null)
 ||' | rows of decision_keeps '||(select count(*) from decision_keeps)
 ||' | apart by the migration''s comparison '||(select count(*) from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
   left join decision_keeps k on k.artifact_id=thing.artifact_id and k.block_id=thing.block_id
   left join lateral (select g.text_sha256,g.changed_version,g.login,g.agreed_at from agreements g where g.artifact_id=thing.artifact_id and g.block_id=thing.block_id
     order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
   where (k.text_sha256,k.changed_version,k.kept_by,k.kept_at) is distinct from (newest.text_sha256,newest.changed_version,newest.login,newest.agreed_at))
 ||' | stored links '||(select count(*) from links)||', in force '||(select count(*) from current_links where asserted)
 ||', of these without an agreement '||(select count(*) from current_links l where asserted and not exists (select from said where said.address=l.from_id and said.login=l.to_id))
 ||' | stored values '||(select count(*) from vals)||', in force '||(select count(*) from current_vals where asserted)
 ||', of these without an agreement '||(select count(*) from current_vals v where asserted and not exists (select from said where said.address=v.from_id and said.text_sha256=v.to_id));
