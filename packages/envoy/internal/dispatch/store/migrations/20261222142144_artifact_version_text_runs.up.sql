-- 20261222142144_artifact_version_text_runs.up.sql — artifact_version_text follows each delta
-- row's delta_base, so a run of versions with equal text is one step.
--
-- The version pass (versions.Pass) keeps the newest version of a document whole and stores each
-- older version as a delta. A run of versions with equal text stores one body, held by the run's
-- highest version (its top); every other version of the run (a member) stores one copy of that
-- text ([[0, L]], or [] for an empty text) whose delta_base names the top. A top below the newest
-- is a delta against the version after it, or whole. So a read of a member takes one step to its
-- top, whatever the run's length, and a read walks at most 15 steps to a whole row: a step to the
-- version after it, or a member's step to its top.
--
-- The function reads one row for each step, by the (artifact_id, number) key, and refuses with
-- XX001 a step whose base is not above it, a step whose base is not the version after it and whose
-- delta is not one copy of its base, a base that is missing or a file, and a 16th step. It then
-- applies the deltas from the whole row down and checks each step's length and SHA-256.
--
-- It replaces 20261222010749's function in place, with create or replace function, the same name
-- and argument types and language plpgsql, so the release that carries 20261222010749, the
-- rollback build, calls this body through versions.TextOf and reads every row the pass writes;
-- that release's own body refuses a delta whose base is not the version after it. Replacing a
-- plpgsql function takes no lock on artifact_versions, since its body is not parsed against the
-- table until it runs. It stays strict and parallel safe, with no exception block, as
-- 20261222010749 says why.
create or replace function artifact_version_text(p_artifact uuid, p_number integer)
returns text language plpgsql stable strict parallel safe as $$
declare
  v_row record;
  v_number integer := p_number;
  v_hops integer := 0;
  v_base_bytes bytea;
  v_nums integer[] := '{}';
  v_deltas jsonb[] := '{}';
  v_shas bytea[] := '{}';
  v_lengths integer[] := '{}';
  v_idx integer;
  v_step_num integer;
  v_delta jsonb;
  v_want_sha bytea;
  v_want_len integer;
  v_base_len integer;
  v_op jsonb;
  v_op_type text;
  v_off_num numeric;
  v_len_num numeric;
  v_off integer;
  v_len integer;
  v_chunk bytea;
  v_chunks bytea[];
  v_built bigint;
  v_out bytea;
  v_text text;
begin
  loop
    select v.number, v.markdown, f.text_form, f.delta, f.delta_base, f.text_sha256, f.text_length
      into v_row
      from public.artifact_versions v
      left join public.artifact_version_forms f on f.version_id = v.id
     where v.artifact_id = p_artifact and v.number = v_number;

    if not found then
      if v_number = p_number then
        -- No version p_number: no text.
        return null;
      end if;
      raise exception 'corrupt version text for artifact % version %: missing base version %',
        p_artifact, p_number, v_number
        using errcode = 'XX001';
    end if;

    if v_row.markdown is not null then
      if v_number = p_number then
        return v_row.markdown;
      end if;
      v_base_bytes := convert_to(v_row.markdown, 'UTF8');
      exit;
    end if;

    if v_row.text_form is null then
      if v_number = p_number then
        -- A file version holds no document text.
        return null;
      end if;
      raise exception 'corrupt version text for artifact % version %: base version % is a file row',
        p_artifact, p_number, v_number
        using errcode = 'XX001';
    end if;

    if v_row.text_form <> 2 then
      raise exception 'corrupt version text for artifact % version %: unsupported text_form % at version %',
        p_artifact, p_number, v_row.text_form, v_number
        using errcode = 'XX001';
    end if;

    if v_row.delta is null or v_row.delta_base is null or v_row.text_sha256 is null or v_row.text_length is null
      or v_row.delta_base <= v_number
      or (v_row.delta_base <> v_number + 1
          and v_row.delta is distinct from
            case when v_row.text_length = 0 then '[]'::jsonb
                 else jsonb_build_array(jsonb_build_array(0, v_row.text_length)) end)
    then
      raise exception 'corrupt version text for artifact % version %: malformed delta metadata at version %',
        p_artifact, p_number, v_number
        using errcode = 'XX001';
    end if;

    v_hops := v_hops + 1;
    if v_hops > 15 then
      raise exception 'corrupt version text for artifact % version %: delta chain exceeds 15 steps',
        p_artifact, p_number
        using errcode = 'XX001';
    end if;

    v_nums := array_append(v_nums, v_number);
    v_deltas := array_append(v_deltas, v_row.delta);
    v_shas := array_append(v_shas, v_row.text_sha256);
    v_lengths := array_append(v_lengths, v_row.text_length);
    v_number := v_row.delta_base;
  end loop;

  for v_idx in reverse array_length(v_deltas, 1) .. 1 loop
    v_step_num := v_nums[v_idx];
    v_delta := v_deltas[v_idx];
    v_want_sha := v_shas[v_idx];
    v_want_len := v_lengths[v_idx];
    v_base_len := octet_length(v_base_bytes);

    if jsonb_typeof(v_delta) <> 'array' then
      raise exception 'corrupt version text for artifact % version %: step % delta is not a JSON array',
        p_artifact, p_number, v_step_num
        using errcode = 'XX001';
    end if;

    v_chunks := '{}';
    v_built := 0;
    for v_op in select value from jsonb_array_elements(v_delta) loop
      v_op_type := jsonb_typeof(v_op);
      if v_op_type = 'string' then
        v_chunk := convert_to(v_op #>> '{}', 'UTF8');
      elsif v_op_type = 'array' then
        if jsonb_array_length(v_op) <> 2
          or jsonb_typeof(v_op -> 0) <> 'number'
          or jsonb_typeof(v_op -> 1) <> 'number'
        then
          raise exception 'corrupt version text for artifact % version %: step % invalid copy operation',
            p_artifact, p_number, v_step_num
            using errcode = 'XX001';
        end if;
        v_off_num := (v_op ->> 0)::numeric;
        v_len_num := (v_op ->> 1)::numeric;
        if v_off_num <> trunc(v_off_num) or v_len_num <> trunc(v_len_num)
          or v_off_num < 0 or v_len_num < 0
          or v_off_num > v_base_len or v_len_num > v_base_len - v_off_num
        then
          raise exception 'corrupt version text for artifact % version %: step % copy range [%, %] out of bounds for base length %',
            p_artifact, p_number, v_step_num, v_off_num, v_len_num, v_base_len
            using errcode = 'XX001';
        end if;
        v_off := v_off_num::integer;
        v_len := v_len_num::integer;
        v_chunk := substring(v_base_bytes from v_off + 1 for v_len);
      else
        raise exception 'corrupt version text for artifact % version %: step % unsupported operation type %',
          p_artifact, p_number, v_step_num, coalesce(v_op_type, 'null')
          using errcode = 'XX001';
      end if;

      v_built := v_built + octet_length(v_chunk);
      if v_built > v_want_len then
        raise exception 'corrupt version text for artifact % version %: step % builds more than its recorded length %',
          p_artifact, p_number, v_step_num, v_want_len
          using errcode = 'XX001';
      end if;
      v_chunks := array_append(v_chunks, v_chunk);
    end loop;

    select coalesce(string_agg(c, ''::bytea order by ord), ''::bytea)
      into v_out
      from unnest(v_chunks) with ordinality as t(c, ord);

    if octet_length(v_out) <> v_want_len then
      raise exception 'corrupt version text for artifact % version %: step % length mismatch (got %, want %)',
        p_artifact, p_number, v_step_num, octet_length(v_out), v_want_len
        using errcode = 'XX001';
    end if;

    if sha256(v_out) <> v_want_sha then
      raise exception 'corrupt version text for artifact % version %: step % sha256 mismatch',
        p_artifact, p_number, v_step_num
        using errcode = 'XX001';
    end if;

    v_text := convert_from(v_out, 'UTF8');

    v_base_bytes := v_out;
  end loop;

  return v_text;
end $$;
