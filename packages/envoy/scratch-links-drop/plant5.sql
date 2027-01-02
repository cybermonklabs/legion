begin; set local session_replication_role = replica;
insert into messages (id, issue_key, author, body) values
 ('00000000-0000-4000-8000-000000000001','A-1','{}','one'),('00000000-0000-4000-8000-000000000002','A-1','{}','two'),
 ('00000000-0000-4000-8000-000000000003','A-1','{}','three'),('00000000-0000-4000-8000-000000000005','A-1','{}','five');
insert into messages (id, issue_key, target, author, body) values ('00000000-0000-4000-8000-000000000004',null,'session:x','{}','four');
insert into comments (id, issue_key, author, body) select id, 'A-1', '{}', case when body = 'three' then 'other' else body end from messages where body in ('one','two','three','four','five');
insert into refs (from_kind, from_id, to_kind, to_id, kind) select 'message', id::text, 'issue', 'B-1', 'mentions' from messages where body in ('one','two','three','four');
insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind) select id, 'b1', 'x', 'issue', 'B-1', 'mentions' from messages where body in ('one','five');
insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ('comment','00000000-0000-4000-8000-000000000001','b1','mentions','issue','B-1',now());
-- name: message_links_without_their_comment
-- A link of a message that the comment of the same id does not state in text_links, though both have the same text.
select count(*) filter (where issue_key is not null and same_text) as not_at_the_comment,
  count(*) filter (where issue_key is null) as without_an_issue
from (
  select m.issue_key, c.body is not distinct from m.body as same_text
  from public.messages m
  join public.refs r on r.from_kind = 'message' and r.from_id = m.id::text
  left join public.comments c on c.id = m.id
  where not exists (
    select from public.text_links l
    where l.from_kind = 'comment' and l.from_id = m.id and l.to_kind = r.to_kind and l.to_id = r.to_id)
  union all
  select m.issue_key, c.body is not distinct from m.body
  from public.messages m
  join public.message_block_refs b on b.message_id = m.id
  left join public.comments c on c.id = m.id
  where not exists (
    select from public.text_links l
    where l.from_kind = 'comment' and l.from_id = m.id and l.block_id = b.block_id and l.kind = b.kind
      and l.to_kind = b.to_kind and l.to_id = b.to_id)
) link;
rollback;
