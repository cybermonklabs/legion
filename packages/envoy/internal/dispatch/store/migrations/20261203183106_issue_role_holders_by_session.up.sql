-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:2d108b540f3c78ba8cfcb9e91c0c2f15278c1c51edaa952a21d92f9062b0aff7
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:920ee6b55481804c2ea1d6951cc3814f20826c931d57b3452804d29a82d1cec0
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:0314a183e0c4439ef5dc0178c5d5fca227c6c84dcfb19c072fff3897e7d793a4
-- replaces: 20261203183106_issue_role_holders_by_session.up.sql sha256:a3d240df37364a513b21ee77bdacb87ed8dada648f506c7598b01801e19f9fc1
-- There is no down file. The way back is the one transaction that closes this header, run against
-- Dispatch's database with this release's servers stopped,
-- through psql '<DATABASE_URL>' -X -v ON_ERROR_STOP=1, and before the way back of any earlier
-- migration. It drops the trigger, its function and the new table, and deletes this migration's
-- version row, so the roll forward runs this file again. It costs nothing the release before holds:
-- issue_role_holders is untouched, so the sessions it names and their roles stand.
--
-- begin;
-- drop trigger role_holders_mirror on issue_role_holders;
-- drop function role_holders_mirror();
-- drop table issue_role_session_holders;
-- delete from schema_migrations where version = 20261203183106;
-- commit;
lock table issue_role_holders in share row exclusive mode;

create table issue_role_session_holders (
  issue_key text not null references issues(key) on delete cascade,
  role text not null check (role ~ '^[a-z][a-z0-9-]{0,31}$' and role <> 'controller'),
  session text not null check (btrim(session) <> ''),
  claim text not null default '',
  works_step boolean not null default false,
  recorded_at timestamptz not null default now(),
  primary key (issue_key, session)
);

insert into issue_role_session_holders (issue_key, role, session, recorded_at)
select issue_key, role, session, recorded_at from issue_role_holders;

create function role_holders_mirror() returns trigger language plpgsql as $$
begin
  if current_setting('legion.role_holders_by_session', true) is distinct from 'on' then
    if tg_op = 'DELETE' then
      delete from issue_role_session_holders
        where issue_key = old.issue_key and session = old.session;
      return old;
    end if;
    insert into issue_role_session_holders (issue_key, role, session, recorded_at)
      values (new.issue_key, new.role, new.session, new.recorded_at)
      on conflict (issue_key, session) do update
        set role = excluded.role, recorded_at = excluded.recorded_at,
            claim = '', works_step = false;
  end if;
  if tg_op = 'DELETE' then
    return old;
  end if;
  return new;
end $$;
create trigger role_holders_mirror after insert or update or delete on issue_role_holders
  for each row execute function role_holders_mirror();
