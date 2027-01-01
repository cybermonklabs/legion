-- words-projects.sql: the documents' own table of the last form of W once more, with each document's project. It changes nothing else: the same rows, the same numbers, the same words.
\set ON_ERROR_STOP on
\pset footer off
set max_parallel_workers_per_gather = 8;
select 'PROJECT OF THE STORED WORDS' as what, count(*) as documents, count(*) filter (where d.project_key is null) as none, count(*) filter (where d.project_key is null and a.project_key is not null) as none_though_the_document_has_one,
       count(*) filter (where d.project_key is distinct from a.project_key and d.project_key is not null) as another, count(*) filter (where a.project_key is null) as documents_without_project
  from public.document_search d join public.artifacts a on a.id = d.artifact_id;
select 'IN THE LAST FORM' as what, count(*) as documents, count(*) filter (where d.project_key is null) as none, count(*) filter (where d.project_key is null and a.slug like 'z-large-%') as none_among_the_large_ones, count(*) filter (where a.slug like 'z-large-%') as large_ones
  from z_places.documents d join public.artifacts a on a.id = d.artifact_id;
select count(*) filter (where d.project_key is null and a.project_key is not null) > 0 as owed, count(*) filter (where d.words_version is distinct from d.number) = 0 as even from z_places.documents d join public.artifacts a on a.id = d.artifact_id \gset
\if :owed
\else
  select 'PROVES NOTHING: every document names its project, so this is not why the answers differ' as said;
  select 1 / 0;
\endif
select string_agg(attname, ' ' order by attnum) = 'artifact_id number created_at search project_key owner parties words_no words_version' as columns from pg_attribute where attrelid = 'z_places.documents'::regclass and attnum > 0 and not attisdropped \gset
\if :columns
\else
  select 1 / 0;
\endif
set work_mem = '1GB';
set maintenance_work_mem = '4GB';
set max_parallel_maintenance_workers = 8;
drop table if exists z_places.behind, z_places.documents_with_projects;
create table z_places.documents_with_projects (like z_places.documents including defaults including storage);
insert into z_places.documents_with_projects (artifact_id, number, created_at, search, project_key, owner, parties, words_no, words_version)
  select d.artifact_id, d.number, d.created_at, d.search, coalesce(d.project_key, a.project_key), d.owner, d.parties, d.words_no, d.words_version from z_places.documents d join public.artifacts a on a.id = d.artifact_id order by d.words_no;
select (select count(*) from z_places.documents) as before, count(*) as now, count(*) filter (where project_key is null) as without_project, count(*) filter (where words_version is distinct from number) as behind from z_places.documents_with_projects;
drop table z_places.documents cascade;
alter table z_places.documents_with_projects rename to documents;
alter table z_places.documents add constraint documents_pkey primary key (artifact_id);
create index documents_words on z_places.documents using gin (search);
vacuum (analyze) z_places.documents;
