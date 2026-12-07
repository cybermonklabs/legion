-- 20261203203221_artifact_version_text_functions.up.sql — SQL accessor functions and trigger
-- updates for stored document version forms.
--
-- Only create function and create or replace function statements, so the pre-deploy census
-- exempts the migration from the table-size limit and no lock is taken on artifact_versions.
--
-- Each function reads a version's form from artifact_version_forms (20261203203220) by the version
-- row's id: a version row whose markdown is not null is a whole row whatever its form row holds, one
-- whose markdown is null and whose form row holds text_form 2 is a delta row, and one whose markdown
-- is null with no form row, or a form row whose text_form is null, is a file version.
--
-- - artifact_version_text takes the version's artifact and number rather than a composite row, so
--   reads at a past time through the as-of shadow CTE (whose row is a record) can pass the
--   visible version's key and reconstruct delta chains from public.artifact_versions and
--   public.artifact_version_forms. It is strict, so a version row a left join leaves null reads
--   as no text, as its null markdown does.
-- - artifact_version_text is parallel safe, so a statement that calls it, as each statement that
--   composes versions.TextOf does, can still get a parallel plan. It therefore has no exception
--   block, which would open a subtransaction a parallel worker cannot run: a step whose bytes
--   match its recorded length and SHA-256 but are not valid UTF-8 fails with convert_from's own
--   character_not_in_repertoire (SQLSTATE 22021), while every other corrupt step raises XX001.
-- - artifact_version_text raises XX001 as soon as the bytes a step's copies and inserts add pass
--   the step's recorded text_length, before it appends them, so a corrupt delta never builds a
--   value longer than its row records.
-- - artifact_version_search is the single SQL accessor for a version's stored search vector,
--   inlined by Postgres.
-- - artifact_version_text_sha256 returns the SHA-256 hex digest of markdown for whole rows, the
--   stored text_sha256 for delta rows, and null for file rows.
-- - artifact_versions_search preserves old.search when an UPDATE turns a whole row into a delta
--   row (markdown set null where it held text), rather than blanking the vector, so the row keeps
--   the vector of its text.
-- - artifact_versions_issues_search treats delta rows as document versions alongside whole rows
--   when checking whether a higher-numbered document version exists.

create function artifact_version_text(p_artifact uuid, p_number integer)
returns text language plpgsql stable strict parallel safe as $$
declare
  v_row record;
  v_expected integer := p_number;
  v_hops integer := 0;
  v_found_base boolean := false;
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
  for v_row in
    select v.number, v.markdown, f.text_form, f.delta, f.delta_base, f.text_sha256, f.text_length
    from public.artifact_versions v
    left join public.artifact_version_forms f on f.version_id = v.id
    where v.artifact_id = p_artifact
      and v.number >= p_number
      and v.number <= p_number + 16
    order by v.number
  loop
    if v_row.number <> v_expected then
      if v_expected = p_number then
        -- No version p_number: no text.
        return null;
      end if;
      raise exception 'corrupt version text for artifact % version %: missing successor version %',
        p_artifact, p_number, v_expected
        using errcode = 'XX001';
    end if;

    if v_row.markdown is not null then
      if v_row.number = p_number then
        return v_row.markdown;
      end if;
      v_base_bytes := convert_to(v_row.markdown, 'UTF8');
      v_found_base := true;
      exit;
    end if;

    if v_row.text_form is null then
      if v_row.number = p_number then
        -- A file version holds no document text.
        return null;
      end if;
      raise exception 'corrupt version text for artifact % version %: successor version % is a file row',
        p_artifact, p_number, v_row.number
        using errcode = 'XX001';
    end if;

    if v_row.text_form <> 2 then
      raise exception 'corrupt version text for artifact % version %: unsupported text_form % at version %',
        p_artifact, p_number, v_row.text_form, v_row.number
        using errcode = 'XX001';
    end if;

    if v_row.delta is null or v_row.delta_base <> v_row.number + 1 or v_row.text_sha256 is null or v_row.text_length is null then
      raise exception 'corrupt version text for artifact % version %: malformed delta metadata at version %',
        p_artifact, p_number, v_row.number
        using errcode = 'XX001';
    end if;

    v_hops := v_hops + 1;
    if v_hops > 15 then
      raise exception 'corrupt version text for artifact % version %: delta chain exceeds 15 hops',
        p_artifact, p_number
        using errcode = 'XX001';
    end if;

    v_nums := array_append(v_nums, v_row.number);
    v_deltas := array_append(v_deltas, v_row.delta);
    v_shas := array_append(v_shas, v_row.text_sha256);
    v_lengths := array_append(v_lengths, v_row.text_length);
    v_expected := v_row.number + 1;
  end loop;

  if v_expected = p_number then
    -- No version p_number: no text.
    return null;
  end if;
  if not v_found_base then
    raise exception 'corrupt version text for artifact % version %: missing successor version %',
      p_artifact, p_number, v_expected
      using errcode = 'XX001';
  end if;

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

create function artifact_version_search(p_search tsvector)
returns tsvector language sql immutable parallel safe as $$
  select $1
$$;

create or replace function artifact_version_text_sha256(artifact uuid, version integer)
returns text language sql stable parallel safe as $$
  select case
    when v.markdown is not null then encode(sha256(convert_to(v.markdown, 'UTF8')), 'hex')
    when f.text_form = 2 then encode(f.text_sha256, 'hex')
    else null
  end
  from public.artifact_versions v
  left join public.artifact_version_forms f on f.version_id = v.id
  where v.artifact_id = $1 and v.number = $2
$$;

create or replace function artifact_versions_search() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and new.markdown is null and old.markdown is not null then
    new.search := old.search;
    return new;
  end if;
  new.search := search_vector('', search_document_text(new.markdown));
  return new;
end $$;

create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
      and (v.markdown is not null
           or exists (select 1 from public.artifact_version_forms f where f.version_id = v.id and f.text_form is not null))
  ) then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;
