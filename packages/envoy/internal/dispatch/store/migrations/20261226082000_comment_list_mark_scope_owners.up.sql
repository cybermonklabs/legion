-- 20261226082000_comment_list_mark_scope_owners.up.sql
--
-- comment_list_mark_scope (20261221224053) reads the owner of each comment it reaches, its issue or
-- its document, from the row that reached it. The version before read the ids alone and joined them
-- to comments for their owners, a join Postgres can answer by reading the whole table: it cannot
-- estimate how few rows the walk reaches. Each write that marks a comment then cost more as the
-- table grew. The comments marked, each one's owner and the order of the marks are the same: a
-- comment's id names one row, so carrying that row's owner beside it reaches no comment twice.
--
-- It replaces the function alone and locks no table. A build of the release before calls it by the
-- same name and arguments, so both builds of a roll run on it. The comment lists' storage names
-- this function (api's commentListStorageSQL), so each process builds its kept lists once again.
create or replace function public.comment_list_mark_scope(seeds uuid[]) returns void
language plpgsql as $$
declare
  reached record;
begin
  for reached in
    with recursive moved (id, issue_key, artifact_id) as (
      select c.id, c.issue_key, c.artifact_id from public.comments c where c.id = any(seeds)
      union
      select below.id, below.issue_key, below.artifact_id from moved
      cross join lateral (
        select c.id, c.issue_key, c.artifact_id from public.comments c where c.reply_to = moved.id
        union all
        select c.id, c.issue_key, c.artifact_id from public.comments c
        where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = moved.id
      ) below
    )
    select moved.issue_key, moved.artifact_id, moved.id
    from moved
    order by moved.issue_key, moved.artifact_id, moved.id
  loop
    perform public.comment_list_mark(reached.issue_key, reached.artifact_id, reached.id);
  end loop;
end $$;
