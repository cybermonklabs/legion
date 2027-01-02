-- words-unfilled.sql: the documents' own table of the last form of W with the projects as they stand in document_search of this copy. Production's key fill has not begun, so almost no stored row names its project there either.
\set ON_ERROR_STOP on
\pset footer off
set max_parallel_workers_per_gather = 8;
select count(*) = 1 as asks from pg_proc where oid = to_regprocedure('public.dispatch_request_role()') \gset
\if :asks
\else
  select 1 / 0;
\endif
set work_mem = '1GB';
set maintenance_work_mem = '4GB';
set max_parallel_maintenance_workers = 8;
drop table if exists z_places.behind, z_places.documents_unfilled;
create table z_places.documents_unfilled (like z_places.documents including defaults including storage);
insert into z_places.documents_unfilled (artifact_id, number, created_at, search, project_key, owner, parties, words_no, words_version)
  select d.artifact_id, d.number, d.created_at, d.search, p.project_key, p.owner, p.parties, d.words_no, d.words_version from z_places.documents d join public.document_search p on p.artifact_id = d.artifact_id order by d.words_no;
select (select count(*) from z_places.documents) as before, count(*) as now, count(*) filter (where project_key is null) as without_project, count(*) filter (where words_version is distinct from number) as behind from z_places.documents_unfilled;
drop table z_places.documents cascade;
alter table z_places.documents_unfilled rename to documents;
alter table z_places.documents add constraint documents_pkey primary key (artifact_id);
create index documents_words on z_places.documents using gin (search);
vacuum (analyze) z_places.documents;
