-- places-end.sql: takes the large documents of places.sql out again
set session_replication_role = replica;
delete from public.document_search where artifact_id in (select id from public.artifacts where slug like 'z-large-%');
delete from public.artifacts where slug like 'z-large-%';
select 'large documents left', count(*) from public.artifacts where slug like 'z-large-%';
