-- 20261229071434_document_block_text_ranges.up.sql
--
-- The history view gives a shortened text from its document version. The pass that shortens texts
-- starts paused, so no row has a range before this view can read one.
--
-- A shortened text whose version is missing or whose digest differs raises an error. Returning
-- NULL would make a reader report that the block was removed.
--
-- The function follows only the bytes of the block back through the stored changes, since
-- artifact_version_text hashes the whole document once for each change. What it cannot follow
-- goes to artifact_version_text, which names what is wrong with the version.
set local lock_timeout = '500ms';

create function public.document_block_history_text(
  p_artifact uuid, p_version integer, p_offset integer, p_length integer, p_sha256 text)
returns text language plpgsql stable parallel safe as $$
declare
  step record;
  base bytea;
  cut bytea;
  op jsonb;
  literal bytea;
  source integer;
  size integer;
  place integer;
  piece integer;
  starts integer;
  ends integer;
  kept bytea[] := array[null::bytea];
  froms integer[] := array[p_offset - 1];
  sizes integer[] := array[p_length];
  next_kept bytea[];
  next_froms integer[];
  next_sizes integer[];
begin
  if p_artifact is null or p_version is null or p_sha256 is null
    or coalesce(p_offset not between 1 and 1073741823, true)
    or coalesce(p_length not between 0 and 1073741823, true) then
    raise exception 'invalid shortened block text range for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;

  <<follow>>
  for step in
    with recursive chain (hop, number, markdown, delta, delta_base) as (
      select 0, v.number, v.markdown, f.delta, f.delta_base
      from public.artifact_versions v
      left join public.artifact_version_forms f on f.version_id = v.id
      where v.artifact_id = p_artifact and v.number = p_version
      union all
      select chain.hop + 1, v.number, v.markdown, f.delta, f.delta_base
      from chain
      join public.artifact_versions v on v.artifact_id = p_artifact and v.number = chain.delta_base
      left join public.artifact_version_forms f on f.version_id = v.id
      where chain.markdown is null and chain.delta_base > chain.number and chain.hop < 15
    )
    select chain.markdown, chain.delta from chain order by chain.hop
  loop
    exit follow when array_position(kept, null::bytea) is null;
    if step.markdown is not null then
      base := convert_to(step.markdown, 'UTF8');
      exit follow;
    end if;
    exit follow when jsonb_typeof(step.delta) is distinct from 'array';
    next_kept := '{}';
    next_froms := '{}';
    next_sizes := '{}';
    place := 0;
    piece := 1;
    for op in select value from jsonb_array_elements(step.delta) loop
      if jsonb_typeof(op) = 'string' then
        literal := convert_to(op #>> '{}', 'UTF8');
        source := 0;
        size := octet_length(literal);
      else
        exit follow when not op @? 'strict $ ? (@.size() == 2 && @[0] >= 0 && @[0] <= 1073741823 && @[1] >= 0 && @[1] <= 1073741823)';
        literal := null;
        source := (op -> 0)::integer;
        size := (op -> 1)::integer;
      end if;
      while piece <= cardinality(froms) loop
        if kept[piece] is not null then
          next_kept := array_append(next_kept, kept[piece]);
          next_froms := array_append(next_froms, 0);
          next_sizes := array_append(next_sizes, 0);
        else
          starts := greatest(froms[piece] - place, 0);
          ends := least(froms[piece] + sizes[piece] - place, size);
          if starts < ends then
            next_kept := array_append(next_kept, substring(literal from starts + 1 for ends - starts));
            next_froms := array_append(next_froms, source + starts);
            next_sizes := array_append(next_sizes, ends - starts);
          end if;
          exit when froms[piece] + sizes[piece] > place + size;
        end if;
        piece := piece + 1;
      end loop;
      place := place + size;
      exit when piece > cardinality(froms) or place > 1073741823;
    end loop;
    kept := next_kept;
    froms := next_froms;
    sizes := next_sizes;
  end loop;
  select string_agg(coalesce(p.kept, substring(base from p.start + 1 for p.size)), ''::bytea order by p.ordinality) into cut
    from unnest(kept, froms, sizes) with ordinality as p (kept, start, size, ordinality);
  if octet_length(cut) = p_length and encode(sha256(cut), 'hex') = p_sha256 then
    return convert_from(cut, 'UTF8');
  end if;

  base := convert_to(public.artifact_version_text(p_artifact, p_version), 'UTF8');
  if base is null then
    raise exception 'missing version for shortened block text of artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  cut := substring(base from p_offset for p_length);
  if octet_length(cut) <> p_length or encode(sha256(cut), 'hex') <> p_sha256 then
    raise exception 'shortened block text SHA-256 mismatch for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  return convert_from(cut, 'UTF8');
end $$;

create or replace view public.document_block_history
  (artifact_id, block_id, version, present, text, text_sha256, opening)
  with (security_invoker = on) as
  select b.artifact_id, b.block_id, b.version,
         b.kept_text is not null or b.shortened_version is not null,
         case when b.shortened_version is not null
           then public.document_block_history_text(b.artifact_id, b.shortened_version,
             b.shortened_offset, b.shortened_length, b.shortened_sha256)
           else b.kept_text end,
         case when b.shortened_version is not null then b.shortened_sha256
           else encode(sha256(convert_to(b.kept_text, 'UTF8')), 'hex') end,
         case when b.shortened_version is not null then b.shortened_opening else left(b.kept_text, 300) end
  from public.document_block_texts b;

create table public.document_block_text_compaction (
  singleton boolean primary key default true check (singleton),
  paused boolean not null default true,
  changed_since timestamptz,
  changed_due_at timestamptz,
  changed_began timestamptz,
  changed_artifact uuid,
  whole_due_at timestamptz,
  whole_artifact uuid,
  whole_block text,
  -- squawk-ignore prefer-bigint-over-int
  whole_version integer,
  constraint document_block_text_compaction_changed_place
    check (num_nulls(changed_began, changed_artifact) in (0, 2)),
  constraint document_block_text_compaction_whole_place
    check (num_nulls(whole_artifact, whole_block, whole_version) in (0, 3))
);
insert into public.document_block_text_compaction (singleton, paused) values (true, true);
alter table only public.document_block_text_compaction enable row level security;
create policy dispatch_row_security on public.document_block_text_compaction to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.document_block_text_compaction using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.document_block_text_compaction from dispatch_app;

comment on view public.document_block_text_store is
  'Write block texts through kept_text. kept_text omits shortened past texts. Read document_block_history for whole text and removals. Qualify columns by their relation alias.';
comment on table public.document_block_text_compaction is
  'Holds the switch and the two places of the pass that shortens past block texts. Nearest: artifact_version_pass_sweep, whose one row holds one document that a sweep reached; that sweep ends once and has no switch, while this pass keeps two places by document, block and version, never ends and can be paused. The server migration role owns this table and may update paused. dispatch_reader can only read it. Start: UPDATE public.document_block_text_compaction SET paused = false WHERE singleton. Stop: UPDATE public.document_block_text_compaction SET paused = true WHERE singleton. The update waits for a running batch, at most about six seconds. The server keeps the other columns. changed_due_at and whole_due_at: when the next pass over the changed documents and over the whole table starts. changed_since: that pass reads each document whose document_block_versions.texts_written_at is after this time less 13 hours. changed_began and changed_artifact: when the unfinished pass over the changed documents began, and the last document that it finished. whole_artifact, whole_block and whole_version: the last row that the unfinished pass over the whole table judged.';


do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (singleton, paused, changed_since, changed_due_at, changed_began, changed_artifact, whole_due_at, whole_artifact, whole_block, whole_version)
      on public.document_block_text_compaction to dispatch_reader;
  end if;
end $$;
