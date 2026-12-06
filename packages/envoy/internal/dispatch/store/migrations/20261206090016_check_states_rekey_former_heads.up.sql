-- 20261206090016_check_states_rekey_former_heads.up.sql
--
-- check_states_rekey_former_heads(p_old_repo, p_new_repo, p_number) moves what the row
-- (p_old_repo, p_number) of pull_request_heads knows of the pull request's open lifetime onto the
-- row (p_new_repo, p_number) that survives it, before a writer deletes the old row because the
-- surviving one holds the same pull request under another spelling of its repository: the boot's
-- rename pass, before its collisions delete (store/repo_rename_pass.go), and delivery's write of a
-- head under its canonical name, before it deletes the row under the old name
-- (delivery/pull_request_heads.go, upsertHeadUnderCanonicalName). Without it, the delete would
-- cascade each former head of the old row away (20261206090015_pull_request_former_heads), and the
-- closed_at and opened_at of the old row would no longer bound the lifetime. Both arguments are the
-- exact stored keys, so the copies satisfy the foreign key of pull_request_former_heads.
--
-- It sets closed_at and opened_at of the surviving row each to the later of its own and the old
-- row's, copies each former head of the old row to the surviving one, keeping the later event_at
-- and left_at where the surviving row holds that head already, and then, only where the merged
-- cutoff greatest(closed_at, opened_at) is not null, deletes each former head of the surviving row
-- whose event_at is null or not strictly after it, the rule a writer keeps a former head by. With
-- no cutoff on either row, a former head with no event_at stays, as that rule admits it. It does
-- nothing where the two keys are one, or where either row is missing: a missing old row holds no
-- former head, and a missing surviving row could take none. The update of closed_at and opened_at
-- names no state, so neither the closed_at trigger nor an owe trigger of pull_request_heads runs on
-- it; each former head it inserts or deletes marks the issues of its pull request
-- (20261206090024_check_states_owe_pull_request_former_heads). Its parameters carry the p_ prefix
-- so that no column shadows them.
--
-- A new function: it locks no table and reads no row, so the census admits it as catalog-only, and
-- the release before this one never calls it. The census answers 0.
create function check_states_rekey_former_heads(p_old_repo text, p_new_repo text, p_number integer)
returns void language plpgsql as $$
declare
  cutoff timestamptz;
begin
  if p_old_repo = p_new_repo then
    return;
  end if;
  update pull_request_heads s
     set closed_at = greatest(s.closed_at, o.closed_at),
         opened_at = greatest(s.opened_at, o.opened_at)
    from pull_request_heads o
   where s.repo = p_new_repo and s.number = p_number
     and o.repo = p_old_repo and o.number = p_number
  returning greatest(s.closed_at, s.opened_at) into cutoff;
  if not found then
    return;
  end if;
  insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
  select p_new_repo, p_number, f.head_sha, f.event_at, f.left_at
  from pull_request_former_heads f
  where f.repo = p_old_repo and f.number = p_number
  on conflict (repo, number, head_sha) do update
    set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at),
        left_at = greatest(pull_request_former_heads.left_at, excluded.left_at);
  if cutoff is not null then
    delete from pull_request_former_heads f
    where f.repo = p_new_repo and f.number = p_number
      and (f.event_at is null or f.event_at <= cutoff);
  end if;
end $$;
