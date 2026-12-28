\set ON_ERROR_STOP 1
\pset tuples_only on
\pset format unaligned
set client_min_messages = warning;
create schema if not exists recall_load;
create table if not exists recall_load.census (census jsonb not null);
create temp table computed as
select jsonb_build_object(
         'corpus', :'corpus'::text,
         'issues', (select count(*) from issues),
         'versions', (select count(*) from artifact_versions),
         'search_items', (select count(*) from search_items),
         'queued', (select count(*) from search_items_queue),
         'text', (select md5(
                    (select string_agg(to_jsonb(i)::text, '' order by i.key) from issues i) ||
                    (select string_agg(to_jsonb(v)::text, '' order by v.artifact_id, v.number) from artifact_versions v) ||
                    (select string_agg(to_jsonb(d)::text, '' order by d.artifact_id) from document_search d))),
         'search_rows', (select md5(coalesce(string_agg(kind || ':' || id || ':' || search::text, '|' order by kind, id), ''))
                           from search_items)) as census;
insert into recall_load.census select census from computed where not exists (select from recall_load.census);
select 'recorded census: ' || census::text from recall_load.census;
select 'this database:   ' || census::text from computed;
do $$
begin
  if (select count(*) from recall_load.census) <> 1 then
    raise exception 'recall_load.census holds % censuses, want 1', (select count(*) from recall_load.census);
  end if;
  if (select census from recall_load.census) <> (select census from computed) then
    raise exception 'the recorded census is not this database''s census';
  end if;
end $$;
select 'census: recorded and equal to this database''s';
