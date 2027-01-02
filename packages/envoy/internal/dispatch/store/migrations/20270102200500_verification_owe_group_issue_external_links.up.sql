-- 20270102200500_verification_owe_group_issue_external_links.up.sql: an issue link that names a
-- pull request marks the merge groups that merge it, or merge a member at its head.
--
-- The issue that owns a pull request can come from an issue link that names it (verification_pr_issue
-- reads check_states_link_holders). So a link that comes, goes, or changes its issue or address
-- changes which issue decides that pull request, at its head and in every group that merges it. The
-- verification writer's own trigger marks the issues, and a group that the writer could find from
-- neither a current owner nor its last decision would wait with no mark. So each link before and
-- after the write that names a pull request (/pull/<n>) or an imported issue (/issues/<n>) marks, in
-- the same statement, each live group with a member of that number in that repository, and each
-- live group with a member queued at the head Dispatch stores for that pull request.
--
-- Locks: create trigger takes SHARE ROW EXCLUSIVE on issue_external_links alone.
-- The way back is an image rollback and this file's rollback.
set local lock_timeout = '3s';

create function public.verification_owe_group_on_issue_external_links() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  named constant text := '^https://github\.com/([a-z0-9][a-z0-9_-]{0,38}/[a-z0-9._-]+)/(pull|issues)/([1-9][0-9]{0,8})$';
  link text;
  parts text[];
  grouped record;
begin
  foreach link in array array[case when tg_op <> 'INSERT' then old.url end, case when tg_op <> 'DELETE' then new.url end] loop
    parts := regexp_match(lower(link), named);
    continue when parts is null;
    for grouped in
      select b.repo, array_agg(distinct b.head_sha) as heads
        from public.verification_group_members b
        join public.merge_window_merge_groups g on g.repo = b.repo and g.head_sha = b.head_sha and g.destroyed_at is null
       where lower(b.repo) = parts[1]
         and (b.number = parts[3]::integer
              or b.member_head in (select h.head_sha from public.pull_request_heads h
                                    where lower(h.repo) = parts[1] and h.number = parts[3]::integer))
       group by b.repo
       order by b.repo
    loop
      perform public.verification_owe_group(grouped.repo, grouped.heads);
    end loop;
  end loop;
  return null;
end
$$;
revoke all on function public.verification_owe_group_on_issue_external_links() from public;

create trigger verification_owe_group_issue_external_links_insert
  after insert on public.issue_external_links
  for each row execute function public.verification_owe_group_on_issue_external_links();
create trigger verification_owe_group_issue_external_links_update
  after update on public.issue_external_links
  for each row when ((old.issue_key, old.url) is distinct from (new.issue_key, new.url))
  execute function public.verification_owe_group_on_issue_external_links();
create trigger verification_owe_group_issue_external_links_delete
  after delete on public.issue_external_links
  for each row execute function public.verification_owe_group_on_issue_external_links();
