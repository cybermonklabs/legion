set statement_timeout=0;
begin;
\set ON_ERROR_STOP on
do $$ declare c record; begin
  for c in select conrelid::regclass t, conname from pg_constraint where contype='f' and connamespace='public'::regnamespace and conparentid=0 loop execute format('alter table %s drop constraint if exists %I', c.t, c.conname); end loop;
  for c in select distinct tgrelid::regclass t from pg_trigger where not tgisinternal loop execute format('alter table %s disable trigger user', c.t); end loop;
end $$;
select setseed(0.7284);
create temp table own_c as select gen_random_uuid() id, n from generate_series(1,4698) n;
create temp table own_d as select gen_random_uuid() id, 'HUB-1/own-doc-'||n as ref_key, n from generate_series(1,439) n;
create temp table own_a as select gen_random_uuid() id, n from generate_series(1,199) n;
create temp table noise_c as select gen_random_uuid() id, n, 'NOISE-'||(1+n%2000) as issue_key from generate_series(1,100000) n;
create temp table noise_d as select gen_random_uuid() id, n, 'NOISE-'||(1+n%2000) as issue_key, 'NOISE-'||(1+n%2000)||'/doc-'||n as ref_key from generate_series(1,20000) n;
insert into comments (id,author,body,issue_key) select id,'{"kind":"session","id":"s1"}','b '||repeat('word ',40),'HUB-1' from own_c;
insert into comments (id,author,body,issue_key) select id,'{"kind":"session","id":"s1"}','b '||repeat('word ',40),issue_key from noise_c;
insert into artifacts (id,slug,name,kind,created_by,issue_key,ref_key,project_key) select id,'own-doc-'||n,'own-doc-'||n||'.md','doc','{"kind":"user","id":"alice"}','HUB-1',ref_key,'HUB' from own_d;
insert into artifacts (id,slug,name,kind,created_by,issue_key,ref_key,project_key) select id,'doc-'||n,'doc-'||n||'.md','doc','{"kind":"user","id":"alice"}',issue_key,ref_key,'NOISE' from noise_d;
insert into asks (id,author,question,issue_key) select id,'{"kind":"user","id":"alice"}','q',  'HUB-1' from own_a;
-- blocks of every comment: three each, all current but one in a hundred
insert into comment_blocks (comment_id,block_id,node_id,type,text_sha256,excerpt,changed_revision,changed_at,position,removed_at)
  select c.id,'b'||b,'comment/'||c.id||'#b'||b,'paragraph','x','excerpt of a block',1,now(),case when gone then null else b end,case when gone then now() end
  from (select id from own_c union all select id from noise_c) c, generate_series(1,3) b, lateral (select random()<0.01 and b=b and c.id is not null as gone) g;
insert into document_blocks (artifact_id,block_id,node_id,type,text_sha256,excerpt,changed_version,changed_at,position)
  select d.id,'b'||b,d.ref_key||'#b'||b,'paragraph','x','excerpt of a block',1,now(),b from (select id,ref_key from own_d union all select id,ref_key from noise_d) d, generate_series(1,20) b;
-- the hub's targets, the issue four times in five
create index on own_c(n); create index on own_d(n); create index on own_a(n); create index on noise_c(n); create index on noise_d(n); create index on noise_d(id); analyze own_c; analyze own_d; analyze noise_c; analyze noise_d;
create temp table hub_t as select row_number() over () as t, k.kind, k.id from (select 'comment' kind, id::text id from own_c union all select 'artifact', ref_key from own_d union all select 'ask', id::text from own_a) k;
create index on hub_t(t); analyze hub_t;
create temp table cites as
  select c.id, c.n, p.part, case when p.part=1 then null else (1+floor(random()*5336))::int end as t
  from (select * from noise_c where n<=13000) c, lateral (select 1 as part union all select 2 where c.n%2=0) p;
insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind,created_at)
  select c.id,'b'||b.b,'comment/'||c.id||'#b'||b.b,coalesce(h.kind,'issue'),coalesce(h.id,'HUB-1'),'mentions',now()-c.n*interval '1 minute'
  from cites c left join hub_t h on h.t=c.t, lateral (select 1 as b union all select 2 where c.part=1 and c.n%3=0) b on conflict do nothing;
create temp table cites_d as
  select d.id, d.n, p.part, case when p.part=1 then null else (1+floor(random()*5336))::int end as t
  from (select * from noise_d where n<=2300) d, lateral (select 1 as part union all select 2 where d.n%2=0) p;
insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version,created_at)
  select d.id,'b'||b.b,a.ref_key||'#b'||b.b,coalesce(h.kind,'issue'),coalesce(h.id,'HUB-1'),'mentions',1,now()-d.n*interval '1 minute'
  from cites_d d join noise_d a on a.id=d.id left join hub_t h on h.t=d.t, generate_series(1,2+(d.n%2)::int) b on conflict do nothing;
-- links out of the hub's own content, to noise
insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version)
  select o.id,'b'||(1+b%20),o.ref_key||'#b'||(1+b%20),x.kind,x.id,'mentions',1 from own_d o, generate_series(1,21) b,
  lateral (select case when (o.n+b)%3=0 then 'comment' when (o.n+b)%3=1 then 'issue' else 'artifact' end kind, case when (o.n+b)%3=0 then (select id::text from noise_c where n=1+(o.n*b)%3000) when (o.n+b)%3=1 then 'NOISE-'||(1+(o.n*b)%957) else (select ref_key from noise_d where n=3000+(o.n*b)%600) end id) x on conflict do nothing;
insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
  select o.id,'b1','comment/'||o.id||'#b1',x.kind,x.id,'mentions' from own_c o, generate_series(1,2) b,
  lateral (select case when (o.n+b)%2=0 then 'comment' else 'issue' end kind, case when (o.n+b)%2=0 then (select id::text from noise_c where n=1+(o.n*b)%3000) else 'NOISE-'||(1+(o.n*b)%957) end id) x where o.n%2=0 on conflict do nothing;
-- noise links
insert into comment_block_refs (comment_id,block_id,from_node,to_kind,to_id,kind)
  select c.id,'b3','comment/'||c.id||'#b3','issue','NOISE-'||(1+(c.n*b)%2000),'mentions' from noise_c c, generate_series(1,2) b on conflict do nothing;
insert into block_refs (artifact_id,block_id,from_node,to_kind,to_id,kind,created_version)
  select d.id,'b'||b,d.ref_key||'#b'||b,'issue','NOISE-'||(1+(d.n*b)%2000),'mentions',1 from noise_d d, generate_series(4,9) b on conflict do nothing;
-- refs is the roll-up of the block links
insert into refs (from_kind,from_id,to_kind,to_id,kind,created_at) select 'comment',comment_id::text,to_kind,to_id,'mentions',min(created_at) from comment_block_refs where comment_id in (select id from own_c union all select id from noise_c) group by 1,2,3,4 on conflict do nothing;
insert into refs (from_kind,from_id,to_kind,to_id,kind,created_at) select 'artifact',artifact_id::text,to_kind,to_id,'mentions',min(created_at) from block_refs where artifact_id in (select id from own_d union all select id from noise_d) group by 1,2,3,4 on conflict do nothing;
insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event) select 'interaction','n'||n,'x',case when n%50=0 then 'author' else 'project' end,'live',now(),'{}',n from generate_series(1,60000) n on conflict do nothing;
commit;
vacuum (analyze);
select relname, reltuples::int from pg_class where relname in ('refs','comment_block_refs','block_refs','comment_blocks','document_blocks','graph_nodes','artifacts','comments') order by 1;
select 'in by key', count(*) from comment_block_refs where to_kind='issue' and to_id='HUB-1' union all select 'refs to hub', count(*) from refs where to_kind='issue' and to_id='HUB-1';
