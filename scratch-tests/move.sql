\set ON_ERROR_STOP 1
select id as a from comments order by md5(id::text) limit 1 \gset
select id as b from comments order by md5(id::text) offset 1 limit 1 \gset
delete from table_copy_open;
insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values (:'a','m1','n','issue','MOV-1'), (:'a','m2','n','issue','MOV-2'), (:'b','m3','n','issue','MOV-3');
select 'before', count(*) filter (where from_id = :'a') as a, count(*) filter (where from_id = :'b') as b from text_links where to_id like 'MOV-%';
begin;
update comment_block_refs set created_at = '2026-10-02Z' where comment_id = :'a' and to_id = 'MOV-1';
update comment_block_refs set comment_id = :'b' where comment_id = :'a' and to_id = 'MOV-2';
commit;
select 'after the move', string_agg(case when from_id = :'a' then 'A' else 'B' end || ' ' || to_id, ', ' order by to_id) from text_links where to_id like 'MOV-%';
begin;
update comment_block_refs set created_at = '2026-10-03Z' where comment_id = :'a' and to_id = 'MOV-1';
update comment_block_refs set created_at = '2026-10-03Z' where comment_id = :'b' and to_id = 'MOV-3';
update comment_block_refs set comment_id = :'a' where comment_id = :'b' and to_id = 'MOV-2';
commit;
select 'moved back', string_agg(case when from_id = :'a' then 'A' else 'B' end || ' ' || to_id, ', ' order by to_id) from text_links where to_id like 'MOV-%';
select 'open', count(*) from table_copy_open;
