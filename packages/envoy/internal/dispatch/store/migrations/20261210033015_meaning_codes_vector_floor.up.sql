-- 20261210033015_meaning_codes_vector_floor.up.sql — refuses a database whose vector extension is
-- older than 0.7.0, or whose server is older than PostgreSQL 17, before the meaning codes
-- migrations after it use what those added.
--
-- The meaning codes (20261210033016) keep each comment and document window's binary key as
-- bit(n), made by binary_quantize and compared by the Hamming operator <~>, and its
-- half-precision vector as halfvec(n). pgvector added all four in 0.7.0. On an older extension
-- Postgres would refuse the first halfvec column with "type halfvec does not exist"; this names
-- the version and the floor instead, and nothing of the meaning codes applies.
--
-- The version is compared as numbers, part by part, since a text compare puts 0.10.0 below 0.7.0.
-- extversion is the version of the extension's SQL objects in this database, which is what the
-- later migrations' types and functions are; no migration here upgrades the extension.
--
-- The meaning codes' update trigger tells a vector an update set from one it kept by
-- pg_column_toast_chunk_id, which PostgreSQL 17 added; on an older server the trigger would fail
-- at the first update of embeddings rather than at the migration. Production's Cloud SQL, CI's
-- service and the development image run 18.
--
-- The function goes again at the end: it is the check of this one migration. Its select names no
-- table, and the census reads no function's body, so the migration touches no table and its census
-- answers 0.
create function public.meaning_codes_vector_floor() returns void
language plpgsql as $$
declare
  v_version text;
begin
  if pg_catalog.current_setting('server_version_num')::integer < 170000 then
    raise exception 'the meaning codes need PostgreSQL 17 or later (pg_column_toast_chunk_id), and this server is %', pg_catalog.current_setting('server_version')
      using errcode = 'feature_not_supported';
  end if;
  select e.extversion into v_version from pg_catalog.pg_extension e where e.extname = 'vector';
  if v_version is null then
    raise exception 'the meaning codes need the vector extension at 0.7.0 or later, and this database has none installed'
      using errcode = 'feature_not_supported';
  end if;
  if pg_catalog.string_to_array(pg_catalog.regexp_replace(v_version, '[^0-9.].*$', ''), '.')::integer[]
       < array[0, 7, 0] then
    raise exception 'the meaning codes need the vector extension at 0.7.0 or later (bit keys, binary_quantize, <~> and halfvec), and this database has %', v_version
      using errcode = 'feature_not_supported';
  end if;
end;
$$;

select public.meaning_codes_vector_floor();

drop function public.meaning_codes_vector_floor();
