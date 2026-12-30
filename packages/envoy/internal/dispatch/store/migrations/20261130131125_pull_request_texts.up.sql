-- replaces: 20261130131125_pull_request_texts.up.sql sha256:6ba6cddaf101fe1b87797c9f4f33dac1979ce5689ec0c469df58f021bace615b
-- replaces: 20261130131125_pull_request_texts.up.sql sha256:c08103504e563c2cd3fd80c1e7301de952067b217c654c247c37608b9aa61b6f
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
