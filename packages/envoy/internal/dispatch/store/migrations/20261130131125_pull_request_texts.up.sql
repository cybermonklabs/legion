-- replaces: 20261130131125_pull_request_texts.up.sql sha256:6ba6cddaf101fe1b87797c9f4f33dac1979ce5689ec0c469df58f021bace615b
-- replaces: 20261130131125_pull_request_texts.up.sql sha256:c08103504e563c2cd3fd80c1e7301de952067b217c654c247c37608b9aa61b6f
-- 20261130131125_pull_request_texts.up.sql
--
-- The texts of a pull request as a read of GitHub answers them, and the stamps of a refused read
-- of a pull request's facts.
--
--   pull_request_texts   at most one row per pull_request_heads row, keyed (repo, number) as that
--                        row is, which it follows on a rename (on update cascade) and goes with on
--                        a delete (on delete cascade). A row is meant to hold the head, the
--                        branch, the head repository ('' where GitHub names none, a deleted fork),
--                        the base, the title, the body and the commit messages of one read of
--                        GitHub, with GitHub's updated_at of that read and the moment it was
--                        stored; commit_messages null where the read did not read the messages.
--                        The six key columns and `reading` take their defaults here; the trigger
--                        of 20261130131127_attribution_reading sets them from the row's own texts.
--                        No statement inserts a row, and no Go code outside tests names the
--                        table, so it holds no row.
--   pull_request_heads.attribution_refused_at, .attribution_absent_at
--                        meant to hold when a read of the pull request's facts was last refused,
--                        and when GitHub answered that no such pull request exists. No statement
--                        writes either, so both are null on every row.
--   delivery_pull_requests.facts_refused_at
--                        meant to hold the same refusal stamp for a timeline row. No statement
--                        writes it, so it is null on every row.
--
-- The guard comes first. The keys of a text are read under the collation "C"
-- (20261130131127_attribution_reading), and a reader of pull_request_heads that compares
-- repository names in any letter case compares them with lower() under the database's own
-- collation. The two answer alike only where the database is UTF8 and its collation folds each
-- ASCII letter as "C" does, so attribution_database_refusal() answers the line that names the
-- encoding or the collation of any other database, and null for this one; it stays after this
-- migration. attribution_database_refuse() raises that line, so a refused database stores nothing
-- of this migration; the migration selects it and then drops it. A refused database fails this
-- migration and the boot applying it; there is no separate pre-deploy refusal.
--
-- pull_request_heads_unread_write, as 20261130131124 left it, is replaced with the same body
-- without issue_key and attribution_source in its two tuples: an update of the issue alone neither
-- takes the row's mark away nor owes a read, and neither does a foreign key's `on delete set null`
-- of issue_key; an update of the head, its branch, the base, the state, the title, the URL or the
-- time still does both. pull_request_heads_older_read does not name the issue and stays as it is.
-- delivery_pull_requests_changed, as 0100 wrote it, is replaced with facts_refused_at beside the
-- two columns it already ignores, so a stamp of facts_refused_at logs no change. A write of any
-- other column logged one until 20261203200310 and 20261215043907 added attribution_tried_at,
-- attribution_gone_since and attribution_retry_after to the columns it ignores; a write of a
-- column outside those six still does.
--
-- The indexes: pull_request_texts_keys (GIN over the branch, title and commit keys and the cited
-- issues) and pull_request_texts_reading on the new table; pull_request_heads_number and
-- delivery_pull_requests_number on the number alone; and delivery_pull_requests_issue on the
-- issue_key of the timeline rows that hold one. number is an integer, so an entry of either index
-- on it holds 4 bytes. Each issue key of a timeline row is the key of an issue (0080's foreign
-- key), which the primary key of issues already holds in a btree of the same type.
--
-- No stored row can fail a statement here; only the guard can refuse the migration, over the
-- database itself. Each column added is nullable with no default, so its statement writes the
-- catalog alone. A function replaced reads no row. pull_request_texts is new and empty, and the
-- primary key (repo, number) its foreign key references exists.
--
-- Locks: the guard and the functions lock no table. The alter table statements come before the
-- index builds, so no statement takes ACCESS EXCLUSIVE on a table after a build took SHARE on it:
-- pull_request_heads and delivery_pull_requests are each held ACCESS EXCLUSIVE for the catalog
-- write from their alter table to the commit, and each index on them reads the table once under
-- that lock. The foreign key takes SHARE ROW EXCLUSIVE on pull_request_heads, which the migration
-- already holds.
--
-- The release before this migration names neither the table nor the new columns, and its writes
-- of a head row run the narrowed trigger, so it serves beside this one unchanged. Rolling back
-- past this migration is an image rollback alone.
create function attribution_database_refusal() returns text
language plpgsql stable
set search_path = pg_catalog
as $guard$
declare
  db pg_catalog.pg_database%rowtype;
begin
  select * into db from pg_catalog.pg_database d where d.datname = pg_catalog.current_database();
  if db.encoding <> pg_catalog.pg_char_to_encoding('UTF8') then
    return pg_catalog.format('dispatch: database %s has encoding %s, and the attribution of a pull request needs UTF8',
      pg_catalog.current_database(), pg_catalog.pg_encoding_to_char(db.encoding));
  end if;
  if pg_catalog.lower('ABCDEFGHIJKLMNOPQRSTUVWXYZ') <> 'abcdefghijklmnopqrstuvwxyz'
     or pg_catalog.upper('abcdefghijklmnopqrstuvwxyz') <> 'ABCDEFGHIJKLMNOPQRSTUVWXYZ' then
    return pg_catalog.format('dispatch: database %s has collation %s (provider %s, ctype %s, locale %s), which folds an ASCII letter in another way than "C" does',
      pg_catalog.current_database(), db.datcollate, db.datlocprovider, db.datctype, coalesce(pg_catalog.to_jsonb(db)->>'datlocale', pg_catalog.to_jsonb(db)->>'daticulocale', ''));
  end if;
  return null;
end
$guard$;

create function attribution_database_refuse() returns void
language plpgsql
set search_path from current
as $guard$
declare
  refusal text := attribution_database_refusal();
begin
  if refusal is not null then
    raise exception '%', refusal;
  end if;
end
$guard$;

select attribution_database_refuse();

drop function attribution_database_refuse();

alter table pull_request_heads
  add column attribution_refused_at timestamptz,
  add column attribution_absent_at timestamptz;

alter table delivery_pull_requests add column facts_refused_at timestamptz;

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
  end if;
  return null;
end $$;

create or replace function pull_request_heads_unread_write() returns trigger language plpgsql as $$
begin
  if old.github_read_at is not null
     and new.github_read_at is not distinct from old.github_read_at
     and (new.head_sha, new.head_ref, new.base_ref, new.state, new.title, new.url, new.event_at)
         is distinct from
         (old.head_sha, old.head_ref, old.base_ref, old.state, old.title, old.url, old.event_at)
  then
    new.github_read_at := null;
    new.checked_at := null;
    new.attribution_rule := 0;
    insert into pull_request_reads_owed (repo, number, reason) values (new.repo, new.number, 'failure')
    on conflict (repo, number) do update
      set reason = excluded.reason, owed_at = excluded.owed_at, revision = excluded.revision;
  end if;
  return new;
end $$;

create table pull_request_texts (
  repo text not null,
  number integer not null,
  head_sha text not null,
  head_ref text not null,
  head_repo text not null,
  base_ref text not null,
  title text not null,
  body text not null,
  commit_messages text[],
  updated_at timestamptz,
  read_at timestamptz not null default clock_timestamp(),
  title_keys text[] not null default '{}',
  cited_issues text[] not null default '{}',
  branch_keys text[] not null default '{}',
  commit_keys text[] not null default '{}',
  body_trailer_keys text[] not null default '{}',
  commit_trailer_keys text[] not null default '{}',
  reading text not null default '',
  primary key (repo, number),
  foreign key (repo, number) references pull_request_heads (repo, number) on delete cascade on update cascade
);

create index pull_request_texts_keys on pull_request_texts
  using gin (branch_keys, title_keys, commit_keys, cited_issues);
create index pull_request_texts_reading on pull_request_texts (reading);
create index pull_request_heads_number on pull_request_heads (number);
create index delivery_pull_requests_number on delivery_pull_requests (number);
create index delivery_pull_requests_issue on delivery_pull_requests (issue_key) where issue_key is not null;
