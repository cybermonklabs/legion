\set ON_ERROR_STOP on
set statement_timeout = 0;
set session_replication_role = replica;
set maintenance_work_mem = '3GB';
set max_parallel_maintenance_workers = 7;

select pg_get_indexdef('public.embeddings_cosine_ask_part'::regclass) as shared_index \gset
drop index public.embeddings_cosine_ask_part;

select project_key as project from public.issues group by 1 order by count(*) desc, 1 limit 1 \gset

create temp table pieces as
select v.id, v.owner_id, row_number() over (order by v.id) as n
  from public.meaning_vectors v
 where v.project_key = :'project' and v.kind = 'ask_part';
create unique index on pieces (n);
analyze pieces;

create temp table added as
select p.id as piece, p.id || 'x' || extra as id, 1 + (p.n * 7919 + extra * 104729) % (select max(n) from pieces) as beside
  from pieces p
  join public.asks a on a.id = p.owner_id::uuid
 cross join lateral generate_series(1, case when a.kind = 'question' and a.state = 'answered' then 1 + (p.n % 9 < 2)::int else 5 end) extra;
analyze added;

insert into public.meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
select v.project_key, v.kind, added.id, v.owner_id, v.author_kind, v.model, l2_normalize(v.embedding + other.embedding)
  from added
  join pieces on pieces.n = added.beside
  join public.meaning_vectors v on v.project_key = :'project' and v.kind = 'ask_part' and v.id = added.piece
  join public.meaning_vectors other on other.project_key = :'project' and other.kind = 'ask_part' and other.id = pieces.id;

select format('insert into public.embeddings (%s) select %s from added
    join pieces on pieces.n = added.beside
    join public.embeddings e on e.kind = ''ask_part'' and e.id = added.piece
    join public.embeddings other on other.kind = ''ask_part'' and other.id = pieces.id',
  string_agg(quote_ident(attname), ', ' order by attnum),
  string_agg(case attname when 'id' then 'added.id' when 'embedding' then 'l2_normalize(e.embedding + other.embedding)' else 'e.' || quote_ident(attname) end, ', ' order by attnum))
  from pg_attribute
 where attrelid = 'public.embeddings'::regclass and attnum > 0 and not attisdropped and attgenerated = '' \gexec

:shared_index;

select count(*) as pieces, count(distinct owner_id) as asks from public.meaning_vectors where project_key = :'project' and kind = 'ask_part';
analyze public.meaning_vectors, public.embeddings;
