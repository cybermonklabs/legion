create or replace function public.document_block_history_text(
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
drop function public.artifact_version_bytes(uuid, integer, integer, integer);
delete from public.schema_migrations where version = 20270102131500;
