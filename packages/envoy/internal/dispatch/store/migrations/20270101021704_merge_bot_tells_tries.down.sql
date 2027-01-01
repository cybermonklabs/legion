-- 20270101021704_merge_bot_tells_tries.down.sql
--
-- The rollback an operator runs by hand, against a build that writes no try rows into
-- merge_bot_tells. It makes merge_bot_tell_attempts again, moves each try of merge_bot_tells, a row
-- whose told_at is null, into it with its write time, and restores the columns, the trigger and
-- the trigger's function that the up file changed. The time and the error of a failed try are lost.
create table merge_bot_tell_attempts (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    staging uuid not null,
    attempted_at timestamptz,
    primary key (repo, number, head, staging)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, number, head, staging, attempted_at) on public.merge_bot_tell_attempts to dispatch_reader;
  end if;
end
$$;

insert into merge_bot_tell_attempts (repo, number, head, staging, attempted_at)
select repo, number, head, staging, attempted_at from merge_bot_tells where told_at is null;
delete from merge_bot_tells where told_at is null;

drop trigger merge_bot_notice_told on merge_bot_tells;
create trigger merge_bot_notice_told after insert on merge_bot_tells
    for each row execute function merge_bot_mark_notice_told();

create or replace function public.merge_bot_mark_notice_told() returns trigger
    language plpgsql
    as $$
begin
    update merge_bot_staging_left set told_at=new.told_at
    where repo=new.repo and staging=new.staging and number=new.number and head=new.head and told_at is null;
    update merge_bot_stagings s set told_members=array_append(s.told_members,new.number)
    where s.repo=new.repo and s.id=new.staging and s.verdict in ('unknown','stalled')
      and not new.number=any(s.told_members)
      and exists(select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=new.number and m->>'head'=new.head);
    return new;
end
$$;

alter table merge_bot_tells alter column told_at set not null;
alter table merge_bot_tells drop column attempted_at, drop column failed_at, drop column failure;
