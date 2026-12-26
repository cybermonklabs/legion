# A serial restore avoids several BM25 index builds competing for background-worker slots.
# Keep the dump's complete TOC: no index, constraint or other archive entry is filtered out.

# restore_copy <db>: the pinned dump (COPY_DUMP) restored into a new db, its catalog held to the
# dump's TOC.
restore_copy() {
  local db=$1 started=$SECONDS schema restore_status
  fetch_object "$COPY_DUMP" /work/copy.dump
  pg_restore --list /work/copy.dump > /work/copy-dump.toc || fail "read the dump TOC"
  pg_restore --schema-only --file=/work/restore-expected-schema.sql /work/copy.dump ||
    fail "read every schema definition from the dump"
  q postgres "create database $db" > /dev/null || fail "create $db"
  q "$db" "select jsonb_object_agg(name, setting) from pg_settings where name in
    ('max_worker_processes', 'max_parallel_workers', 'max_parallel_maintenance_workers')" > /work/restore-server-settings.json ||
    fail "read restore server settings"
  PGOPTIONS='-c max_parallel_maintenance_workers=0' psql -X -q -tA -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$db" \
    -c "select jsonb_object_agg(name, setting) from pg_settings where name in
      ('max_worker_processes', 'max_parallel_workers', 'max_parallel_maintenance_workers')" > /work/restore-session-settings.json ||
    fail "read restore session settings"
  say "RESTORE settings server=$(cat /work/restore-server-settings.json) session=$(cat /work/restore-session-settings.json) jobs=1"
  restore_status=0
  PGOPTIONS='-c max_parallel_maintenance_workers=0' pg_restore --exit-on-error --verbose --jobs=1 \
    -h 127.0.0.1 -U postgres -d "$db" /work/copy.dump > /work/restore.stdout 2> /work/restore.stderr ||
    restore_status=$?
  printf '%s\n' "$restore_status" > /work/restore.exit
  say "RESTORE exit=$restore_status seconds=$((SECONDS - started))"
  if [ "$restore_status" != 0 ]; then
    cat /work/restore.stderr
    fail "restore the complete drained copy"
  fi
  psql -X -q -tA -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$db" -c "
    select jsonb_build_object(
      'indexes', (select coalesce(jsonb_agg(jsonb_build_object('schema', ns.nspname, 'name', idx.relname,
        'valid', i.indisvalid, 'ready', i.indisready, 'live', i.indislive,
        'definition', pg_get_indexdef(i.indexrelid)) order by idx.relname), '[]')
        from pg_index i join pg_class idx on idx.oid = i.indexrelid join pg_namespace ns on ns.oid = idx.relnamespace
        where ns.nspname = 'public'),
      'constraints', (select coalesce(jsonb_agg(jsonb_build_object('schema', ns.nspname, 'table', tab.relname,
        'name', c.conname, 'validated', c.convalidated,
        'definition', pg_get_constraintdef(c.oid)) order by tab.relname, c.conname), '[]')
        from pg_constraint c join pg_class tab on tab.oid = c.conrelid join pg_namespace ns on ns.oid = tab.relnamespace
        where ns.nspname = 'public'))" > /work/restore-catalog.json || fail "inventory the restored catalog"
  pg_dump --schema-only -h 127.0.0.1 -U postgres -d "$db" -f /work/restore-actual-schema.sql ||
    fail "read restored schema definitions"
  python3 - <<'INVENTORY' || fail "the restored catalog differs from the dump TOC"
import json
import pathlib
import shlex
import re

catalog = json.loads(pathlib.Path('/work/restore-catalog.json').read_text())
indexes = {(row['schema'], row['name']): row for row in catalog['indexes']}
constraints = {(row['schema'], row['table'], row['name']): row for row in catalog['constraints']}
missing = []
expected_indexes = expected_constraints = 0
for line in pathlib.Path('/work/copy-dump.toc').read_text().splitlines():
    if not line or line.startswith(';'):
        continue
    words = shlex.split(line)
    if words[3:5] == ['INDEX', 'public']:
        expected_indexes += 1
        key = tuple(words[4:6])
        if key not in indexes:
            missing.append({'kind': 'index', 'key': key})
    elif words[3:5] == ['CONSTRAINT', 'public'] or words[3:6] == ['FK', 'CONSTRAINT', 'public']:
        expected_constraints += 1
        offset = 5 if words[3] == 'FK' else 4
        key = tuple(words[offset:offset + 3])
        if key not in constraints:
            missing.append({'kind': 'constraint', 'key': key})
invalid = [row for row in catalog['indexes'] if not (row['valid'] and row['ready'] and row['live'])]
unvalidated = [row for row in catalog['constraints'] if not row['validated']]
def definitions(path):
    text = pathlib.Path(path).read_text()
    indexes = re.findall(r'^CREATE (?:UNIQUE )?INDEX .*?;\n', text, re.MULTILINE | re.DOTALL)
    constraints = re.findall(r'^ALTER TABLE (?:ONLY )?[^\n]+\n\s+ADD CONSTRAINT .*?;\n', text, re.MULTILINE | re.DOTALL)
    return set(statement.strip() for statement in indexes + constraints if 'public.' in statement)

expected_ddl = definitions('/work/restore-expected-schema.sql')
actual_ddl = definitions('/work/restore-actual-schema.sql')
missing_ddl = sorted(expected_ddl - actual_ddl)
unexpected_ddl = sorted(actual_ddl - expected_ddl)
result = {'expected_explicit_indexes': expected_indexes, 'expected_constraints': expected_constraints,
          'restored_indexes_including_constraint_indexes': len(indexes), 'restored_constraints': len(constraints),
          'expected_definitions': len(expected_ddl), 'restored_definitions': len(actual_ddl),
          'missing': missing, 'invalid_indexes': invalid, 'unvalidated_constraints': unvalidated,
          'missing_or_changed_definitions': missing_ddl, 'unexpected_definitions': unexpected_ddl}
pathlib.Path('/work/restore-inventory-result.json').write_text(json.dumps(result, indent=2) + '\n')
print(json.dumps(result))
if not expected_indexes or not expected_constraints or not expected_ddl or missing or invalid or missing_ddl or unexpected_ddl:
    raise SystemExit(1)
INVENTORY
  schema=$(q "$db" 'select max(version) from schema_migrations')
  say "COPY-DUMP restored $db schema=$schema dump='$COPY_DUMP' seconds=$((SECONDS - started))"
}

build_copy_templates() {
  restore_copy copy
  copy_gate copy
  start_server settle-base /work/dispatch-base copy 8801
  settle copy
  stop_server settle-base
  q copy 'vacuum analyze' > /dev/null || fail "vacuum analyze copy"
  df -B1 /work > /work/disk-restored.txt
  clone copy copy_head
  start_server settle-head /work/dispatch-head copy_head 8802
  settle copy_head fill
  stop_server settle-head
  say "FILL template $(q copy_head "select id || ' fill_started_at=' || fill_started_at || ' fill_ended_at=' || fill_ended_at from issue_backlink_count_definitions")"
}
