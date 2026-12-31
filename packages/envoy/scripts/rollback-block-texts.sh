#!/usr/bin/env bash
set -euo pipefail

batch_size=100
snapshot_wait=300
while (($#)); do
  case $1 in
    --batch-size)
      (($# >= 2)) || { echo 'rollback-block-texts: --batch-size requires a positive integer' >&2; exit 2; }
      batch_size=$2
      shift 2
      ;;
    --snapshot-wait)
      (($# >= 2)) || { echo 'rollback-block-texts: --snapshot-wait requires a number of seconds' >&2; exit 2; }
      snapshot_wait=$2
      shift 2
      ;;
    --help)
      echo 'usage: rollback-block-texts.sh [--batch-size <positive integer>] [--snapshot-wait <seconds>]'
      echo 'Connect with libpq environment variables. Pause the block-text pass before rollback.'
      exit 0
      ;;
    *) echo "rollback-block-texts: unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ $batch_size =~ ^[1-9][0-9]{0,5}$ ]] || {
  echo 'rollback-block-texts: --batch-size must be an integer from 1 to 999999' >&2
  exit 2
}
[[ $snapshot_wait =~ ^[1-9][0-9]{0,5}$ ]] || {
  echo 'rollback-block-texts: --snapshot-wait must be a number of seconds from 1 to 999999' >&2
  exit 2
}
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
migrations=$script_dir/../internal/dispatch/store/migrations
exec psql -X --no-password -v ON_ERROR_STOP=1 -v batch_size="$batch_size" -v snapshot_wait="$snapshot_wait" \
  -v rename_down="$migrations/20261229071433_document_block_texts_kept_text.down.sql" \
  -v ranges_down="$migrations/20261229071434_document_block_text_ranges.down.sql" \
  -v validation_down="$migrations/20261229071436_document_block_text_validate_key.down.sql" \
  -v key_down="$migrations/20261229071435_document_block_text_version_key.down.sql" <<'SQL'
set statement_timeout = 0;
set lock_timeout = '5s';
set client_connection_check_interval = '1s';
set plan_cache_mode = force_custom_plan;
set search_path = public, pg_catalog;
select pg_advisory_lock(728803::bigint);
select exists (select from information_schema.columns
  where table_schema = 'public' and table_name = 'document_block_texts' and column_name = 'kept_text') as needs_rollback \gset
\if :needs_rollback
  do $$
  begin
    if to_regclass('public.document_block_text_compaction') is not null then
      if (select paused from public.document_block_text_compaction where singleton) is distinct from true then
        raise exception 'Pause the block-text pass before rollback: update public.document_block_text_compaction set paused = true where singleton';
      end if;
    end if;
  end
  $$;
  create procedure pg_temp.restore_block_texts(batch_size integer) language plpgsql as $$
  declare
    after_artifact uuid;
    after_block text;
    after_version integer;
    artifacts uuid[];
    blocks text[];
    versions integer[];
    restored integer;
  begin
    loop
      select array_agg(artifact_id order by artifact_id, block_id, version),
             array_agg(block_id order by artifact_id, block_id, version),
             array_agg(version order by artifact_id, block_id, version)
        into artifacts, blocks, versions
      from (
        select artifact_id, block_id, version
        from public.document_block_texts
        where shortened_version is not null
          and (after_artifact is null or (artifact_id, block_id, version) > (after_artifact, after_block, after_version))
        order by artifact_id, block_id, version limit batch_size for update
      ) held;
      exit when artifacts is null;
      update public.document_block_texts t set kept_text = h.text
      from unnest(artifacts, blocks, versions) selected(artifact_id, block_id, version)
      join public.document_block_history h using (artifact_id, block_id, version)
      where (t.artifact_id, t.block_id, t.version) = (selected.artifact_id, selected.block_id, selected.version)
        and t.shortened_version is not null;
      get diagnostics restored = row_count;
      after_artifact := artifacts[cardinality(artifacts)];
      after_block := blocks[cardinality(blocks)];
      after_version := versions[cardinality(versions)];
      commit;
      raise notice 'restored % block text(s)', restored;
    end loop;
  end
  $$;
  call pg_temp.restore_block_texts(:batch_size);
  create function pg_temp.wait_for_older_snapshots(seconds integer) returns void language plpgsql as $$
  declare
    restored xid := pg_snapshot_xmax(pg_current_snapshot())::xid;
    deadline timestamptz := clock_timestamp() + make_interval(secs => seconds);
    holders text;
  begin
    loop
      perform pg_stat_clear_snapshot();
      select string_agg(format('pid %s (%s, %s)', pid, datname, coalesce(nullif(application_name, ''), 'no application name')),
          ', ' order by xact_start nulls first, pid)
        into holders
      from pg_catalog.pg_stat_activity
      where pid <> pg_backend_pid() and backend_type is distinct from 'autovacuum worker'
        and ((datname = current_database() and age(backend_xmin) > age(restored)) or age(backend_xid) > age(restored));
      exit when holders is null;
      if clock_timestamp() >= deadline then
        raise exception 'Transactions from before the restore are still open after % s: %', seconds, holders
          using hint = 'The texts are restored and the schema is unchanged. End these transactions or wait for them, then run this command again.';
      end if;
      perform pg_sleep(0.2);
    end loop;
  end
  $$;
  select pg_temp.wait_for_older_snapshots(:snapshot_wait);
  create function pg_temp.lock_block_text_views() returns void language plpgsql as $$
  declare
    deadline timestamptz := clock_timestamp() + interval '30 seconds';
  begin
    loop
      begin
        lock table public.document_block_history, public.document_block_text_store,
          public.document_block_texts, public.artifact_versions in access exclusive mode nowait;
        return;
      exception when lock_not_available then
        if clock_timestamp() >= deadline then
          raise;
        end if;
      end;
      perform pg_sleep(0.2);
    end loop;
  end
  $$;
  begin;
  select pg_temp.lock_block_text_views();
  do $$
  begin
    if not exists (select from pg_constraint
      where conrelid = 'public.document_block_texts'::regclass and conname = 'document_block_texts_rollback_whole') then
      alter table public.document_block_texts add constraint document_block_texts_rollback_whole
        check (shortened_version is null) not valid;
    end if;
  end
  $$;
  commit;
  alter table public.document_block_texts validate constraint document_block_texts_rollback_whole;
  begin;
  select pg_temp.lock_block_text_views();
  set local constraint_exclusion = on;
  do $$
  begin
    if exists (select from public.document_block_texts where shortened_version is not null) then
      raise exception 'A marked block text remains. Restore every marked text before renaming the column';
    end if;
  end
  $$;
  select exists (select from public.schema_migrations where version = 20261229071436) as validation_applied,
         exists (select from public.schema_migrations where version = 20261229071435) as key_applied,
         exists (select from public.schema_migrations where version = 20261229071434) as ranges_applied,
         exists (select from public.schema_migrations where version = 20261229071433) as rename_applied \gset
  \if :validation_applied
    \ir :validation_down
  \endif
  \if :key_applied
    \ir :key_down
  \endif
  \if :ranges_applied
    \ir :ranges_down
  \endif
  \if :rename_applied
    \ir :rename_down
  \endif
  commit;
  \echo 'Block texts restored. The column is text. A later upgrade will apply all four migrations again.'
\else
  do $$
  begin
    if not exists (select from information_schema.columns
      where table_schema = 'public' and table_name = 'document_block_texts' and column_name = 'text')
      or exists (select from public.schema_migrations where version in (20261229071433, 20261229071434, 20261229071435, 20261229071436)) then
      raise exception 'The block-text schema is incomplete. Check its columns and migration records before rollback';
    end if;
  end
  $$;
  \echo 'Block texts already use the original column.'
\endif
SQL
