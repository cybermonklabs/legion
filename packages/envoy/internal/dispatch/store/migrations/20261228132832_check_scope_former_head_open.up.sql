-- check_scope_owe_former_head (20261227102834_check_scope_input_wakes) marked the holders of a
-- former head's pull request on each write of the row, whatever the pull request's state, and on
-- an update that changed no value. The settler reads the former heads of the open pull requests
-- alone (checkStateSubjects). So, as check_states_owe_former_head (20261206090012_check_states)
-- does, a former head marks only while the winning row of its pull request is open; the close
-- that deletes them marks through the row's own trigger. A duplicate push delivery writes the
-- row again with the values it holds (delivery.recordFormerHead's `on conflict ... do update`),
-- so the update trigger fires only where repo, number, head_sha or event_at moved.
--
-- Its own migration, so the transaction holds pull_request_former_heads' SHARE ROW EXCLUSIVE
-- alone, for the catalog write.
create function check_scope_owe_former_head() returns trigger language plpgsql as $$
declare
  pull record;
begin
  for pull in
    select distinct f.repo, f.number
    from (select old.repo, old.number where tg_op <> 'INSERT'
          union all
          select new.repo, new.number where tg_op <> 'DELETE') f (repo, number)
    where (select w.state from pull_request_heads w
           where lower(w.repo) = any(check_states_repo_spellings(f.repo)) and w.number = f.number
           order by case when lower(w.repo) = (check_states_repo_spellings(f.repo))[1] then 0 else 1 end, w.repo
           limit 1) = 'open'
    order by f.repo, f.number
  loop
    perform check_scope_owe_pull(pull.repo, pull.number);
  end loop;
  return null;
end $$;

create or replace trigger check_scope_owe_former_head after insert or delete on pull_request_former_heads
  for each row execute function check_scope_owe_former_head();
create trigger check_scope_owe_former_head_update after update of repo, number, head_sha, event_at
  on pull_request_former_heads
  for each row when ((old.repo, old.number, old.head_sha, old.event_at)
    is distinct from (new.repo, new.number, new.head_sha, new.event_at))
  execute function check_scope_owe_former_head();
