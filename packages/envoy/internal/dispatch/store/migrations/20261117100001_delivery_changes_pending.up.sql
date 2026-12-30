-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:5d1762be7f6724a7c7c034817cb3b6f0310984613ab021f990e3a8680757641c
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:ebce374f3174ba1e82719cb80626ff8295c52412140bd0b87c54d93b4e13d6dd
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:7c3cb86513450e411a3b0a55baaa8b46bce75e71114d096979e93f6900c75f47
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:fe57b98bf805a2439618cfb47a21b77a8a569920012471a740947408b14be0b7
-- replaces: 20261117100001_delivery_changes_pending.up.sql sha256:101001eb5a1970a044a82867ba1ec2fd7bee9cb36bf990b3b58d5b0484011d9d
alter table delivery_changes drop constraint delivery_changes_kind_check;
alter table delivery_changes add constraint delivery_changes_kind_check check (
  kind in ('pull_request', 'run', 'run_job', 'session_group', 'settings', 'issue_facts',
           'eval_readings', 'eval_versions', 'eval_days', 'issue_filings')
) not valid;

create table delivery_changes_pending (
  id       bigserial primary key,
  at       timestamptz not null default clock_timestamp(),
  kind     text not null check (kind in ('issue_facts', 'eval_readings', 'eval_versions', 'eval_days', 'issue_filings')),
  run_kind text,
  repo     text,
  ref      text,
  t_old    timestamptz,
  t_new    timestamptz
);

create function delivery_change_log_pending(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamptz, p_new timestamptz)
returns bigint language plpgsql as $$
declare
  pending_id bigint;
begin
  insert into delivery_changes_pending (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new)
    returning id into pending_id;
  perform pg_notify('delivery_changes', '');
  return pending_id;
end $$;

create function delivery_changes_drain(p_batch integer) returns bigint language plpgsql as $$
declare
  moved bigint;
begin
  if not exists (select 1 from delivery_changes_pending) then
    return 0;
  end if;
  perform pg_advisory_xact_lock(6900, 0);
  with taken as (
    delete from delivery_changes_pending
    where id in (select id from delivery_changes_pending order by id limit p_batch)
    returning *
  )
  insert into delivery_changes (at, kind, run_kind, repo, ref, t_old, t_new)
  select at, kind, run_kind, repo, ref, t_old, t_new from taken order by id;
  get diagnostics moved = row_count;
  if moved > 0 then
    perform pg_notify('delivery_changes', '');
  end if;
  return moved;
end $$;
