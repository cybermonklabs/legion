-- 20270101105524_search_text_versions_both_kinds.up.sql
--
-- A message can become the comment with its id. Its versions from before then are of kind message, and its later ones of
-- kind comment, or of kind message again after a rollback. So the rows of both kinds with one id are the versions of one
-- item, in the order of their event_seq, and ended_at is the earliest start among the later ones of either kind. Two rows
-- of one event, one of each kind, end each other at no time.
--
-- An insert looks once whether its id has rows of the other kind. Where it has none, the ends change as 20261230191500
-- describes. Where it has some, the trigger computes every end of the id from the starts and writes those that differ. It
-- trusts no stored end there: the first write of the ends (textversions.endsPass) goes by kind and id, so it can have
-- passed over the rows of one kind and not yet over the other's, and a walk down would stop between them.
--
-- That first write looks at the rows of one kind, so for such an id it finds later ends than the insert wrote.
-- search_text_versions_end_kept keeps the stored end then. It is right for every writer, because an end never moves later:
-- versions are added, or deleted all at once, so the earliest start among the later ones only falls.
--
-- 20270101113000 writes the ends of the rows of both kinds that are stored before this migration.
--
-- The lock keeps every insert out until the commit, because one that runs while search_text_versions_beside is replaced
-- would fail. Reads go on. An image rollback needs no statement: the release before writes the same columns.
lock table public.search_text_versions in share row exclusive mode;

-- Called only by the trigger function that is replaced below. It is made again with two more results, which create or
-- replace refuses.
-- squawk-ignore ban-drop-function
drop function public.search_text_versions_beside(text, text, integer, timestamptz);

-- search_text_versions_beside answers, for a version to insert, whether it is stored already, its end, and the kind, the
-- event_seq, the start and the new end of each stored version whose end changes with it.
create function public.search_text_versions_beside(
  p_kind text, p_id text, p_event_seq integer, p_started_at timestamptz,
  out stored boolean, out ends_at timestamptz,
  out ended_kinds text[], out ended_seqs integer[], out ended_starts timestamptz[], out ended_ends timestamptz[])
language plpgsql
set enable_seqscan = off
set enable_bitmapscan = off
set enable_sort = off
set search_path = pg_catalog
as $$
declare
  other text := case p_kind when 'comment' then 'message' when 'message' then 'comment' end;
  later record;
  earlier record;
  newest boolean;
begin
  select v.event_seq, v.started_at, v.ended_at into later
    from public.search_text_versions v
   where v.kind = p_kind and v.id = p_id and v.event_seq >= p_event_seq
   order by v.event_seq
   limit 1;
  newest := not found;
  stored := not newest and later.event_seq = p_event_seq;
  if stored then
    return;
  end if;
  if other is not null and exists (select from public.search_text_versions v where v.kind = other and v.id = p_id) then
    with item as (
      select v.kind, v.event_seq, v.started_at, v.ended_at
        from public.search_text_versions v where v.kind = p_kind and v.id = p_id
      union all
      select v.kind, v.event_seq, v.started_at, v.ended_at
        from public.search_text_versions v where v.kind = other and v.id = p_id
      union all
      select p_kind, p_event_seq, p_started_at, null
    ), ends as (
      select i.*, coalesce(min(i.started_at) over (order by i.event_seq desc groups between unbounded preceding and 1 preceding),
                           'infinity') as right_end
        from item i
    )
    select max(e.right_end) filter (where e.ended_at is null),
           array_agg(e.kind) filter (where e.ended_at <> e.right_end),
           array_agg(e.event_seq) filter (where e.ended_at <> e.right_end),
           array_agg(e.started_at) filter (where e.ended_at <> e.right_end),
           array_agg(e.right_end) filter (where e.ended_at <> e.right_end)
      into ends_at, ended_kinds, ended_seqs, ended_starts, ended_ends
      from ends e;
    return;
  end if;
  ends_at := case when newest then 'infinity' else least(later.started_at, later.ended_at) end;
  for earlier in
    select v.event_seq, v.started_at, v.ended_at
      from public.search_text_versions v
     where v.kind = p_kind and v.id = p_id and v.event_seq < p_event_seq
     order by v.event_seq desc
  loop
    exit when earlier.ended_at <= p_started_at or (earlier.ended_at = 'infinity' and not newest);
    ended_kinds := ended_kinds || p_kind;
    ended_seqs := ended_seqs || earlier.event_seq;
    ended_starts := ended_starts || earlier.started_at;
    ended_ends := ended_ends || p_started_at;
    newest := false;
  end loop;
end
$$;

create or replace function public.search_text_versions_inserted() returns trigger
language plpgsql
set search_path = pg_catalog
as $$
declare
  beside record;
begin
  perform set_config('lock_timeout',
    (greatest(1, floor(extract(epoch from current_setting('deadlock_timeout')::interval) * 250))::bigint)::text, true);
  select * into beside from public.search_text_versions_beside(new.kind, new.id, new.event_seq, new.started_at);
  if beside.stored then
    return new;
  end if;
  new.ended_at := beside.ends_at;
  for at in 1 .. coalesce(cardinality(beside.ended_seqs), 0) loop
    execute 'update public.search_text_versions v set ended_at = $1
              where v.kind = $2 and v.id = $3 and v.event_seq = $4 and v.started_at = $5'
      using beside.ended_ends[at], beside.ended_kinds[at], new.id, beside.ended_seqs[at], beside.ended_starts[at];
  end loop;
  return new;
end
$$;

create function public.search_text_versions_end_kept() returns trigger
language plpgsql
set search_path = pg_catalog
as $$
begin
  new.ended_at := old.ended_at;
  return new;
end
$$;

revoke execute on function public.search_text_versions_end_kept() from public;

create trigger search_text_versions_end_kept
  before update of ended_at on public.search_text_versions
  for each row when (new.ended_at > old.ended_at) execute function public.search_text_versions_end_kept();
