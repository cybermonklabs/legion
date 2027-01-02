-- 20270101220000_text_links.up.sql — one row for each link that stands in a text.
--
-- Today a link stands in up to two of five tables: refs names it for the whole text, and block_refs,
-- comment_block_refs, ask_block_refs or message_block_refs for each block that holds it. text_links
-- holds the links of all four kinds of text once. from_kind and from_id name the text. block_id is
-- the block that holds the link, and is empty for a mention of the whole text, which no block names.
--
-- The rows of a text are its rows in the table of its kind of block, without decided_by, and each row
-- of refs for a target that no such row has. A row of block_refs that names its node takes created_at,
-- source_seq and source_event from the newest fact of its link in graph_tuples, the one with the
-- highest seq, since the API answers those. Every other row keeps its own created_at and source_seq,
-- and its source_event is the event of that number: for references.published the event of the version
-- that it published. created_version is a document's alone.
--
-- text_links_follow makes the rows of one text right again and writes only what differs. The triggers
-- of the five tables call it at the commit (the five migrations text_links_follow_*), and so does the
-- job that copies the rows from before the triggers. An error in it refuses no save: it marks the text
-- in table_copy_open with the code of the error, and the job does the text again. It lets through the
-- errors of a server that is short of something or ends a statement, and those that end a transaction
-- for good.
--
-- A save waits for none of the large texts (text_links_large): it marks the text as to_build and copies
-- nothing. The job then calls text_links_follow for a text of any size, under the lock that a save takes.
-- One call removes at most 5,000 rows, and changes and adds at most 5,000 together. It answers true where
-- more can be left. The rows that still differ say what the next call has to do, so a save between two calls
-- changes nothing about it.
--
-- One save can change hundreds of thousands of links of one text, and a deferred call for each of them makes
-- the commit wait for seconds. PostgreSQL reads the WHEN condition of a deferred trigger before it queues the
-- call, so the triggers of the five tables let a row through only where no call waits for its text. The
-- setting dispatch.text_links_queued names those texts. CASE keeps the order there: a text is looked up before
-- it is added. text_links_follow_row takes its texts off the setting before it follows them, so a later write
-- of the transaction queues a call again. A savepoint that is rolled back takes the calls and the names back
-- together. Each changed row reads the setting, so it keeps no more than its last 1,000 characters, about 10 to
-- 20 texts. A text that fell out of it gets a second call when another of its rows changes.
--
-- All texts of one commit share half a second, since a save of a document can change the links of each question
-- in it. Once their follows took longer, text_links_follow_row only marks each further text as to_build. The
-- setting dispatch.table_copies_spent holds the milliseconds that a transaction has used, with their fraction. The
-- triggers of every copy add to it, so a save that fills two new tables waits for half a second in all.
--
-- text_links_follow updates a row that stands and inserts only one that is missing. A row's insert runs its
-- triggers before PostgreSQL looks for a conflict, and a row-security stamp locks the text there. A delete or
-- a move of the text would hold that lock while it waits for the old rows that the save has changed.
--
-- text_links_follow brings two lists of the links of one text together by hash joins alone, since only
-- those use the whole key whatever the planner expects. Where it expects few links, it also takes a nested
-- loop, or a merge join on to_kind alone, and both compare each link with each other one: minutes for
-- 20,000 links. The function reads no table whole either, because a connection keeps the plans that it
-- made while a table was small.
--
-- No answer reads the table in this release. It has no foreign key to the five tables, since those
-- rows come and go in the same transactions, and the row of its copy in table_copies stands before the
-- first trigger that can mark a text.
--
-- The table is new, and the release before names it nowhere, so a rollback is an image rollback. The
-- triggers go on then.
set local lock_timeout = '500ms';

create table public.text_links (
  from_kind text not null check (from_kind in ('artifact', 'ask', 'comment', 'message')),
  from_id uuid not null,
  block_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  created_at timestamptz not null,
  -- block_refs.created_version, which this column copies, is an integer.
  -- squawk-ignore prefer-bigint-over-int
  created_version integer,
  source_seq bigint,
  source_event bigint,
  project_key text,
  owner text,
  parties text[],
  target_project_keys text[],
  target_owner_required boolean,
  target_parties text[],
  copied_project_keys text[],
  copied_owner_required boolean,
  copied_parties text[],
  primary key (from_kind, from_id, block_id, kind, to_kind, to_id),
  constraint text_links_without_block_mentions check (block_id <> '' or kind = 'mentions')
);

create index text_links_to on public.text_links
  (to_kind, to_id collate "C", from_kind, from_id, block_id, kind) include (created_at, source_seq);
create index text_links_stated_to on public.text_links
  (to_kind, to_id collate "C", from_kind, from_id, block_id, kind) include (created_at, source_seq)
  where kind <> 'mentions';
create index text_links_stated_from on public.text_links
  (from_kind, from_id, block_id, kind, to_kind, to_id) include (created_at, source_seq)
  where kind <> 'mentions';

insert into public.table_copies (copy) values ('text_links');

create function public.text_links_large(of_kind text, of_id uuid) returns boolean
language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp
set enable_seqscan = off as $$
declare
  most constant integer := 2000;
begin
  return exists (select from public.refs r where r.from_kind = of_kind and r.from_id = of_id::text offset most)
    or exists (select from public.text_links l where l.from_kind = of_kind and l.from_id = of_id offset most)
    or case of_kind
      when 'artifact' then exists (select from public.block_refs r where r.artifact_id = of_id offset most)
      when 'comment' then exists (select from public.comment_block_refs r where r.comment_id = of_id offset most)
      when 'ask' then exists (select from public.ask_block_refs r where r.ask_id = of_id offset most)
      when 'message' then exists (select from public.message_block_refs r where r.message_id = of_id offset most)
    end;
end;
$$;

create function public.text_links_follow(of_kind text, of_id uuid, of_any_size boolean) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set enable_nestloop = off set enable_mergejoin = off set enable_seqscan = off as $$
declare
  most constant integer := 5000;
  removed integer;
  written integer;
  refused_column text;
  refused_constraint text;
begin
  if not of_any_size and public.text_links_large(of_kind, of_id) then
    insert into public.table_copy_open as held (copy, kind, id, why, detail)
    values ('text_links', of_kind, of_id::text, 'to_build', 'large')
    on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
      where held.why <> 'differs';
    return false;
  end if;
  with block_link as materialized (
    select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, r.created_version, r.source_seq, r.node_kind, r.node_address
    from public.block_refs r
    where of_kind = 'artifact' and r.artifact_id = of_id and r.kind <> 'decided_by'
    union all
    select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
    from public.comment_block_refs r
    where of_kind = 'comment' and r.comment_id = of_id and r.kind <> 'decided_by'
    union all
    select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
    from public.ask_block_refs r
    where of_kind = 'ask' and r.ask_id = of_id and r.kind <> 'decided_by'
    union all
    select r.block_id, r.kind, r.to_kind, r.to_id, r.created_at, null, r.source_seq, null, null
    from public.message_block_refs r
    where of_kind = 'message' and r.message_id = of_id and r.kind <> 'decided_by'
  ),
  link as (
    select b.block_id, b.kind, b.to_kind, b.to_id, b.created_at, b.created_version, b.source_seq, b.node_kind, b.node_address
    from block_link b
    union all
    select '', 'mentions', f.to_kind, f.to_id, f.created_at, null, f.source_seq, null, null
    from public.refs f
    where f.from_kind = of_kind and f.from_id = of_id::text
      and not exists (select from block_link b where b.to_kind = f.to_kind and b.to_id = f.to_id)
  ),
  want as materialized (
    select l.block_id, l.kind, l.to_kind, l.to_id, l.created_version,
      case when fact.seq is null then l.created_at else fact.at end as created_at,
      case when fact.seq is null then l.source_seq else fact.legacy_source_seq end as source_seq,
      nullif(case when fact.seq is null then coalesce((
          select case when e.type = 'references.published'
                      then coalesce((e.payload ->> 'version_event_id')::bigint, 0) else e.id end
          from public.events e where e.id = l.source_seq), l.source_seq)
        else fact.source_event end, 0) as source_event
    from link l
    left join lateral (
      select g.seq, g.at, g.legacy_source_seq, g.source_event
      from public.graph_tuples g
      where g.from_kind = l.node_kind and g.from_id = l.node_address and g.kind = l.kind
        and g.to_kind = l.to_kind and g.to_id = l.to_id and g.to_kind <> 'value' and g.kind <> 'delivered_to'
      order by g.seq desc limit 1
    ) fact on l.node_kind is not null
  ),
  gone as (
    delete from public.text_links held
    using (
      select h.block_id, h.kind, h.to_kind, h.to_id from public.text_links h
      where h.from_kind = of_kind and h.from_id = of_id
        and not exists (select from want w where w.block_id = h.block_id and w.kind = h.kind
          and w.to_kind = h.to_kind and w.to_id = h.to_id)
      limit most
    ) old
    where held.from_kind = of_kind and held.from_id = of_id and held.block_id = old.block_id and held.kind = old.kind
      and held.to_kind = old.to_kind and held.to_id = old.to_id
    returning held.kind
  ),
  differ as materialized (
    select w.block_id, w.kind, w.to_kind, w.to_id, w.created_at, w.created_version, w.source_seq, w.source_event, h.from_id is not null as stands
    from want w
    left join public.text_links h on h.from_kind = of_kind and h.from_id = of_id
      and h.block_id = w.block_id and h.kind = w.kind and h.to_kind = w.to_kind and h.to_id = w.to_id
    where h.from_id is null or (h.created_at, h.created_version, h.source_seq, h.source_event)
      is distinct from (w.created_at, w.created_version, w.source_seq, w.source_event)
    limit most
  ),
  changed as (
    update public.text_links held set
      created_at = d.created_at, created_version = d.created_version, source_seq = d.source_seq, source_event = d.source_event
    from differ d
    where d.stands and held.from_kind = of_kind and held.from_id = of_id and held.block_id = d.block_id and held.kind = d.kind
      and held.to_kind = d.to_kind and held.to_id = d.to_id
  ),
  put as (
    insert into public.text_links
      (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, source_event)
    select of_kind, of_id, d.block_id, d.kind, d.to_kind, d.to_id, d.created_at, d.created_version, d.source_seq, d.source_event
    from differ d where not d.stands
    on conflict (from_kind, from_id, block_id, kind, to_kind, to_id) do update set
      created_at = excluded.created_at, created_version = excluded.created_version,
      source_seq = excluded.source_seq, source_event = excluded.source_event
  )
  select (select count(*) from gone), (select count(*) from differ) into removed, written;
  if removed = most or written = most then
    return true;
  end if;
  delete from public.table_copy_open o
  where o.copy = 'text_links' and o.kind = of_kind and o.id = of_id::text and o.why <> 'differs';
  return false;
exception when others then
  if left(sqlstate, 2) in ('40', '53', '55', '57', '58', 'XX') then
    raise;
  end if;
  get stacked diagnostics refused_column = column_name, refused_constraint = constraint_name;
  insert into public.table_copy_open as held (copy, kind, id, why, detail)
  values ('text_links', of_kind, of_id::text, 'failed',
    concat_ws(' ', sqlstate, nullif(refused_column, ''), nullif(refused_constraint, '')))
  on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
    where held.why <> 'differs';
  return false;
end;
$$;

create function public.text_links_follow_row() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
as $$
declare
  most_milliseconds constant numeric := 500;
  old_text text;
  new_text text;
  of_text text;
  spent numeric;
  began timestamptz;
begin
  case tg_table_name
    when 'refs' then
      if tg_op <> 'INSERT' then old_text := old.from_kind || ' ' || old.from_id; end if;
      if tg_op <> 'DELETE' then new_text := new.from_kind || ' ' || new.from_id; end if;
    when 'block_refs' then
      if tg_op <> 'INSERT' then old_text := 'artifact ' || old.artifact_id; end if;
      if tg_op <> 'DELETE' then new_text := 'artifact ' || new.artifact_id; end if;
    when 'comment_block_refs' then
      if tg_op <> 'INSERT' then old_text := 'comment ' || old.comment_id; end if;
      if tg_op <> 'DELETE' then new_text := 'comment ' || new.comment_id; end if;
    when 'ask_block_refs' then
      if tg_op <> 'INSERT' then old_text := 'ask ' || old.ask_id; end if;
      if tg_op <> 'DELETE' then new_text := 'ask ' || new.ask_id; end if;
    when 'message_block_refs' then
      if tg_op <> 'INSERT' then old_text := 'message ' || old.message_id; end if;
      if tg_op <> 'DELETE' then new_text := 'message ' || new.message_id; end if;
  end case;
  foreach of_text in array case when old_text = new_text then array[new_text] else array_remove(array[old_text, new_text], null) end loop
    perform set_config('dispatch.text_links_queued',
      replace(current_setting('dispatch.text_links_queued', true), ',' || of_text || ',', ''), true);
    continue when of_text !~ '^(artifact|ask|comment|message) [0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$';
    spent := coalesce(nullif(current_setting('dispatch.table_copies_spent', true), ''), '0')::numeric;
    if spent > most_milliseconds then
      insert into public.table_copy_open as held (copy, kind, id, why, detail)
      values ('text_links', split_part(of_text, ' ', 1), split_part(of_text, ' ', 2), 'to_build', 'commit')
      on conflict (copy, kind, id) do update set why = excluded.why, detail = excluded.detail, at = excluded.at
        where held.why <> 'differs' and (held.why, held.detail, held.at) is distinct from (excluded.why, excluded.detail, excluded.at);
    else
      began := clock_timestamp();
      perform public.text_links_follow(split_part(of_text, ' ', 1), split_part(of_text, ' ', 2)::uuid, false);
      perform set_config('dispatch.table_copies_spent', (spent + 1000 * extract(epoch from clock_timestamp() - began))::text, true);
    end if;
  end loop;
  return null;
end;
$$;

revoke execute on function public.text_links_large(text, uuid), public.text_links_follow(text, uuid, boolean), public.text_links_follow_row() from public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, source_event,
        project_key, owner, parties, target_project_keys, target_owner_required, target_parties,
        copied_project_keys, copied_owner_required, copied_parties)
      on public.text_links to dispatch_reader;
  end if;
end
$$;
