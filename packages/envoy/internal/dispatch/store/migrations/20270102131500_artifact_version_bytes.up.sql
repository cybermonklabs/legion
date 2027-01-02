-- 20270102131500_artifact_version_bytes.up.sql
--
-- artifact_version_bytes gives p_length bytes of a version's Markdown from p_offset, the first byte
-- being 1. It follows only those bytes back through the stored changes, since artifact_version_text
-- hashes the whole document once for each change. It gives NULL for what it cannot follow, and it
-- does not check the bytes: its caller compares their SHA-256. A change of how a version is stored
-- changes this function and artifact_version_text together.
create function public.artifact_version_bytes(
  p_artifact uuid, p_version integer, p_offset integer, p_length integer)
returns bytea language plpgsql stable parallel safe as $$
declare
  step record;
  base bytea;
  cut bytea;
  op jsonb;
  literal bytea;
  source integer;
  size integer;
  place bigint;
  piece integer;
  starts bigint;
  ends bigint;
  kept bytea[] := array[null::bytea];
  froms bigint[] := array[p_offset::bigint - 1];
  sizes bigint[] := array[p_length::bigint];
  next_kept bytea[];
  next_froms bigint[];
  next_sizes bigint[];
begin
  return null;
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
    if step.markdown is not null then
      base := convert_to(step.markdown, 'UTF8');
      exit;
    end if;
    if jsonb_typeof(step.delta) is distinct from 'array' then
      return null;
    end if;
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
      elsif op @? 'strict $ ? (@.size() == 2
          && @[0] >= 0 && @[0] <= 1073741823 && @[0].floor() == @[0]
          && @[1] >= 0 && @[1] <= 1073741823 && @[1].floor() == @[1])' then
        literal := null;
        source := (op -> 0)::integer;
        size := (op -> 1)::integer;
      else
        return null;
      end if;
      while piece <= cardinality(froms) loop
        if kept[piece] is not null then
          next_kept := array_append(next_kept, kept[piece]);
          next_froms := array_append(next_froms, 0::bigint);
          next_sizes := array_append(next_sizes, 0::bigint);
        else
          starts := greatest(froms[piece] - place, 0);
          ends := least(froms[piece] + sizes[piece] - place, size);
          if starts < ends then
            next_kept := array_append(next_kept, substring(literal from starts::integer + 1 for (ends - starts)::integer));
            next_froms := array_append(next_froms, source + starts);
            next_sizes := array_append(next_sizes, ends - starts);
          end if;
          exit when froms[piece] + sizes[piece] > place + size;
        end if;
        piece := piece + 1;
      end loop;
      place := place + size;
      exit when piece > cardinality(froms);
    end loop;
    kept := next_kept;
    froms := next_froms;
    sizes := next_sizes;
    exit when array_position(kept, null::bytea) is null;
  end loop;
  select string_agg(coalesce(p.kept, substring(base from p.start::integer + 1 for p.size::integer)), ''::bytea order by p.ordinality) into cut
    from unnest(kept, froms, sizes) with ordinality as p (kept, start, size, ordinality);
  return case when octet_length(cut) = p_length then cut end;
end $$;

create or replace function public.document_block_history_text(
  p_artifact uuid, p_version integer, p_offset integer, p_length integer, p_sha256 text)
returns text language plpgsql stable parallel safe as $$
declare
  cut bytea;
  whole bytea;
begin
  if p_artifact is null or p_version is null or p_sha256 is null
    or coalesce(p_offset not between 1 and 1073741823, true)
    or coalesce(p_length not between 0 and 1073741823, true) then
    raise exception 'invalid shortened block text range for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  cut := public.artifact_version_bytes(p_artifact, p_version, p_offset, p_length);
  if encode(sha256(cut), 'hex') = p_sha256 then
    return convert_from(cut, 'UTF8');
  end if;
  whole := convert_to(public.artifact_version_text(p_artifact, p_version), 'UTF8');
  if whole is null then
    raise exception 'missing version for shortened block text of artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  cut := substring(whole from p_offset for p_length);
  if octet_length(cut) <> p_length or encode(sha256(cut), 'hex') <> p_sha256 then
    raise exception 'shortened block text SHA-256 mismatch for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  return convert_from(cut, 'UTF8');
end $$;
