-- replaces: 20270101021704_merge_bot_tells_tries.up.sql sha256:2f6ec838bbdb79be2273c122bb9751476e7917bf39fb4178c406521ef5a5458e
-- A database that ran the first text has the same schema: the two texts differ in comments alone.
--
-- 20270101021704_merge_bot_tells_tries.up.sql: merge_bot_tells holds the merge bot's tries at
-- telling a departure or a unit member as well as its tells, and merge_bot_tell_attempts goes.
--
-- A row whose told_at is null is a try. attempted_at is the time of the bot's last write of a
-- comment on a pull request with no issue (mergebotstore.ClaimTellPostTx); failed_at and failure
-- are the time and the error of its last failed try (mergebotstore.RecordTellFailureTx).
-- mergebotstore.InsertTellTx sets told_at on that row, and comment_id where a comment tells it; a
-- comment that GitHub refuses for good is told with no comment. A reader that means told asks for
-- told_at is not null. told_at keeps its default, now(), so an insert that names no told_at still
-- records a tell. The read role reads the new columns, as it reads the row's other columns: an
-- error from GitHub is no credential.
--
-- merge_bot_mark_notice_told does nothing while told_at is null, and its trigger also runs when an
-- update sets told_at. So the markers that Store.UntoldLeft reads, merge_bot_staging_left.told_at
-- and merge_bot_stagings.told_members, change when a try becomes a tell and not before. The
-- function changes before the copy below, so a copied try marks nothing.
--
-- The release before this one has no try rows and reads each row of merge_bot_tells as a tell.
-- During the roll its InsertTellTx, an insert with on conflict do nothing, inserts nothing over a
-- try row and answers that the departure is told, so that release writes no comment for it. The
-- markers stay untold, and this release tells the departure. The release before never reads or
-- writes merge_bot_tell_attempts and holds no 20261231034229, the migration that makes it. A
-- database that ran that migration keeps its rows here as tries.
--
-- merge_bot_tells is no held relation. Each alteration takes its ACCESS EXCLUSIVE lock for the
-- time of a catalog change and rewrites no row.
alter table merge_bot_tells add column attempted_at timestamptz, add column failed_at timestamptz, add column failure text;

-- squawk-ignore ban-drop-not-null
alter table merge_bot_tells alter column told_at drop not null;

create or replace function public.merge_bot_mark_notice_told() returns trigger
    language plpgsql
    as $$
begin
    if new.told_at is null then
        return new;
    end if;
    update merge_bot_staging_left set told_at=new.told_at
    where repo=new.repo and staging=new.staging and number=new.number and head=new.head and told_at is null;
    update merge_bot_stagings s set told_members=array_append(s.told_members,new.number)
    where s.repo=new.repo and s.id=new.staging and s.verdict in ('unknown','stalled')
      and not new.number=any(s.told_members)
      and exists(select 1 from jsonb_array_elements(s.members) m where (m->>'number')::int=new.number and m->>'head'=new.head);
    return new;
end
$$;

drop trigger merge_bot_notice_told on merge_bot_tells;
create trigger merge_bot_notice_told after insert or update of told_at on merge_bot_tells
    for each row execute function merge_bot_mark_notice_told();

insert into merge_bot_tells (repo, number, head, staging, attempted_at, told_at)
select repo, number, head, staging, attempted_at, null from merge_bot_tell_attempts
on conflict (repo, number, head, staging) do nothing;

-- No release reads or writes merge_bot_tell_attempts.
-- squawk-ignore ban-drop-table
drop table merge_bot_tell_attempts;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (attempted_at, failed_at, failure) on public.merge_bot_tells to dispatch_reader;
  end if;
end
$$;
