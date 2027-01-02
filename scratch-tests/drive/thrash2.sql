\set ON_ERROR_STOP 1
create temporary table many as select id, row_number() over (order by md5(id::text)) as n from comments order by md5(id::text) limit :texts;
begin;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) select id, 't1', 'n', 'issue', 'THR-' || k from generate_series(1, :links) k, many order by n, k;
\timing on
commit;
\timing off
