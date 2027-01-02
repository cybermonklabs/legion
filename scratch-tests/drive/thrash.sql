\set ON_ERROR_STOP 1
\timing on
-- Many texts in one transaction, whose rows come in turn: the list of the WHEN condition holds the last 20 or so.
create temporary table many as select id, row_number() over (order by md5(id::text)) as n from comments order by md5(id::text) limit :texts;
select count(*) as texts from many;
\echo on: interleaved insert
begin;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select id, 't1', 'n', 'issue', 'THR-' || k from generate_series(1, :links) k, many order by k, n;
commit;
\echo on: interleaved update
begin;
update comment_block_refs r set source_seq = 5 from many where r.comment_id = many.id and r.to_id like 'THR-%';
commit;
\echo on: interleaved delete
begin;
delete from comment_block_refs r where r.to_id like 'THR-%';
commit;
select why, detail, count(*) from table_copy_open where copy = 'text_links' group by 1, 2;
\echo off
do $$ declare t record; begin for t in select c.relname, g.tgname from pg_trigger g join pg_class c on c.oid = g.tgrelid where g.tgname ~ '^text_links_(follow|changed)' loop execute format('alter table %I disable trigger %I', t.relname, t.tgname); end loop; end $$;
begin;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select id, 't1', 'n', 'issue', 'THR-' || k from generate_series(1, :links) k, many order by k, n;
commit;
begin;
update comment_block_refs r set source_seq = 5 from many where r.comment_id = many.id and r.to_id like 'THR-%';
commit;
begin;
delete from comment_block_refs r where r.to_id like 'THR-%';
commit;
do $$ declare t record; begin for t in select c.relname, g.tgname from pg_trigger g join pg_class c on c.oid = g.tgrelid where g.tgname ~ '^text_links_(follow|changed)' loop execute format('alter table %I enable always trigger %I', t.relname, t.tgname); end loop; end $$;
