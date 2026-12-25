#!/usr/bin/env python3
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time

checker, contracts, postgres = sys.argv[1:]
M = 'packages/envoy/internal/dispatch/store/migrations'
T = 'packages/envoy/internal/dispatch/tables'
STORES = [M, 'packages/envoy/internal/cipher/store/migrations', 'packages/envoy/internal/dispatch/telemetry/schema']
FORMER = 'packages/envoy/internal/broker/store/migrations'
OUT = Path(os.environ.get('REPAIR_CONTRACT_OUT','/work/rules-repair/contract'))
OUT.mkdir(parents=True, exist_ok=True)
SCHEMA = 'create table entries(id bigint primary key, label varchar(80)); create table entries_fill(id bigint);'
ENV = dict(os.environ, DISPATCH_PREVIOUS_RELEASE_TAG='legion-envoy-v45.0.3')
ENV.pop('DISPATCH_CHANGE_PULL_REQUESTS', None)
rows = []

def put(root, name, text):
    p = root / name
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text)


def tar(path, files):
    with tarfile.open(path, 'w') as archive:
        for name, text in sorted(files.items()):
            data = text.encode()
            info = tarfile.TarInfo(name)
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))


def fixture(directory, schema=SCHEMA, pinned_schema=None, pinned_sources=None, base_sources=None):
    head, base = directory / 'head', directory / 'base'
    head.mkdir(parents=True)
    for store in STORES:
        text = schema if store == M else 'select 1;'
        put(head, store + '/0001_init.up.sql', text)
        put(base, 'files/' + store + '/0001_init.up.sql', text)
    metadata = {
        T + '/owners/alpha.yaml': 'owner: alpha\n',
        T + '/baseline/_cutoff.txt': 'pull-request=100\nmigration=1000000\n',
        T + '/records/entries.yaml': 'table: entries\nowner: alpha\nclass: entity\nlifecycle: lasting\nas_of: shadowed\n',
        T + '/records/entries_fill.yaml': 'table: entries_fill\nowner: alpha\nclass: backfill\nlifecycle: one-time\nretire: After the fill finishes.\nas_of: refused-under-cut\n',
        T + '/records/schema_migrations.yaml': 'table: schema_migrations\nowner: alpha\nclass: machinery\nlifecycle: lasting\nas_of: machinery\n',
        T + '/records/old_entries.yaml': 'table: old_entries\nowner: alpha\nclass: entity\nlifecycle: lasting\nas_of: shadowed\n',
    }
    for name, text in metadata.items():
        put(head, name, text)
        put(base, 'files/' + name, text)
    put(base, 'state', 'base\n')
    put(base, 'tables-state', 'base\n')
    put(base, 'paths', '\n'.join(p + '/' for p in STORES + [FORMER]) + '\n')
    put(base, 'names', '*.up.sql\n')
    (base / 'named').write_bytes(b''.join((p + '/0001_init.up.sql').encode() + b'\0' for p in STORES))
    pinned = {M + '/0001_init.up.sql': schema if pinned_schema is None else pinned_schema}
    pinned['packages/envoy/empty.go'] = 'package envoy\n'
    pinned.update(pinned_sources or {})
    tar(directory / 'pinned.tar', pinned)
    put(directory, 'sources', 'base\n')
    sources = directory / 'archive'
    for name, text in {'packages/envoy/empty.go': 'package envoy\n', **(base_sources or {})}.items():
        put(sources, 'files/' + name, text)
    subprocess.run(['bash', 'bazel/change-base-archive.sh', str(sources)], check=True)
    shutil.move(str(sources / 'files.tar'), directory / 'files.tar')
    return head, base


def run(name, argv, cwd, expected, patterns=()):
    began = time.monotonic()
    result = subprocess.run(argv, cwd=cwd, env=ENV, capture_output=True, text=True)
    text = result.stdout + result.stderr
    (OUT / (name + '.log')).write_text(text)
    matched = all(pattern in text for pattern in patterns)
    ok = result.returncode == expected and matched
    row = dict(case=name, exit=result.returncode, expected_exit=expected, messages_match=matched,
               seconds=round(time.monotonic() - began, 3), passed=ok)
    print(json.dumps(row), flush=True)
    if not ok:
        print(text, flush=True)
    rows.append(row)
    return result


with tempfile.TemporaryDirectory(prefix='contract-cli-') as tmp:
    root = Path(tmp)
    common = '-- contract: legion-envoy-v45.0.3\n'
    contract_cases = [
        ('drop-column-no-contract', 'alter table entries drop column label', 1, ['contraction needs']),
        ('rename-table-no-contract', 'alter table entries rename to old_entries', 1, ['contraction needs']),
        ('retype-column-no-contract', 'alter table entries alter column label type text', 1, ['contraction needs']),
        ('shorter-varchar-no-contract', 'alter table entries alter column label type varchar(40)', 1, ['contraction needs']),
        ('rename-and-replace-column', 'alter table entries rename column label to old_label; alter table entries add column label varchar(80)', 1, ['contraction needs']),
        ('drop-and-recreate-table', 'drop table entries; create table entries(id bigint primary key,label varchar(80))', 1, ['contraction needs']),
        ('future-contract-release', '-- contract: legion-envoy-v45.0.4\nalter table entries drop column label', 1, ['newer than pinned']),
        ('file-wide-squawk-exemption', '-- squawk-ignore-file\nalter table entries add column extra text', 1, ['squawk-ignore-file']),
        ('released-unused-column', common + 'alter table entries drop column label', 0, ['edited-migrations: ok']),
        ('added-and-dropped-column', common + 'alter table entries add column scratch text; alter table entries drop column scratch', 0, ['edited-migrations: ok']),
        ('old-table-becomes-partition', "alter table entries rename to entries_legacy; create table entries(id bigint primary key,label varchar(80)) partition by range(id); alter table entries attach partition entries_legacy for values from (minvalue) to (maxvalue)", 0, ['edited-migrations: ok']),
    ]
    for name, sql, expected, patterns in contract_cases:
        directory = root / name
        head, base = fixture(directory)
        put(head, M + '/0002_candidate.up.sql', '-- owner: alpha\n' + sql + ';')
        run(name, [checker, '--base-state', str(base / 'state'), '--tables-base-state', str(base / 'tables-state'), '--postgres', postgres], head, expected, patterns)

    schema_go = 'package store\nimport _ "embed"\n//go:embed all:migrations\nvar migrations embed.FS\n'
    static_cases = [
        ('post-pin-column-refused', SCHEMA, 'create table entries(id bigint primary key);create table entries_fill(id bigint);', {}, {}, 'alter table entries drop column label', 1, ['created after the pinned previous release', 'entries.label']),
        ('pinned-write-only-table-refused', SCHEMA, None, {'packages/envoy/internal/dispatch/store/write.go': 'package store\nconst q=`insert into entries_fill(id) values(1)`\n'}, {}, 'drop table entries_fill', 1, ['pinned previous release', 'entries_fill']),
        ('unvisited-route-column-refused', SCHEMA, None, {'packages/envoy/internal/dispatch/api/other_route.go': 'package api\nconst q=`select label from entries`\n'}, {}, 'alter table entries drop column label', 1, ['pinned previous release', 'entries.label']),
        ('select-star-column-refused', SCHEMA, None, {'packages/envoy/internal/dispatch/api/other_route.go': 'package api\nconst q=`select e.* from entries e`\n'}, {}, 'alter table entries drop column label', 1, ['pinned previous release', 'entries.label']),
        ('embedded-operational-column-refused', SCHEMA, None, {'packages/envoy/internal/dispatch/deliveryaudit/read.go': 'package deliveryaudit\nimport _ "embed"\n//go:embed comments.sql\nvar query string\n', 'packages/envoy/internal/dispatch/deliveryaudit/comments.sql': "select label from entries where id=:'entry'"}, {}, 'alter table entries drop column label', 1, ['comments.sql', 'entries.label']),
        ('historical-migration-only-column-passes', SCHEMA, None, {'packages/envoy/internal/dispatch/store/schema.go': schema_go}, {'packages/envoy/internal/dispatch/store/schema.go': schema_go, M + '/0001_init.up.sql': SCHEMA}, 'alter table entries drop column label', 0, ['verified against pinned release and base']),
        ('base-view-dropped-before-column-refused', SCHEMA + ' create view entry_labels as select label from entries;', SCHEMA, {}, {}, 'drop view entry_labels;alter table entries drop column label', 1, ['base\'s schema', 'view entry_labels', 'entries.label']),
        ('base-only-source-refused', SCHEMA, None, {}, {'packages/envoy/internal/dispatch/store/read.go': 'package store\nconst q=`select label from entries`\n'}, 'alter table entries drop column label', 1, ['change base', 'entries.label']),
        ('pinned-function-only-column-refused', SCHEMA, SCHEMA + ' create function entry_label() returns text language sql as $$select label from entries limit 1$$;', {}, {}, 'alter table entries drop column label', 1, ['function entry_label()', 'entries.label']),
        ('same-change-scratch-column-passes', SCHEMA, None, {}, {}, 'alter table entries add column scratch text; alter table entries drop column scratch', 0, ['0 contractions']),
        ('seed-completion-mark-exception', SCHEMA, None, {'packages/envoy/cmd/dispatch-seed/mark.go': 'package main\nconst q=`insert into entries_fill(id) values(1)`\n'}, {}, 'drop table entries_fill', 0, ['verified against pinned release and base']),
    ]

    static_cases.extend([
        ('runtime-filter-concatenation', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nfunc query(filter string) string { return `select label from entries where ` + filter }\n'}, {}, 'alter table entries drop column label', 2, ['pinned previous release', 'entries.label']),
        ('runtime-projection-format', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nimport "fmt"\nfunc query(projection string) string { return fmt.Sprintf(`select %s from entries`, projection) }\n'}, {}, 'alter table entries drop column label', 2, ['pinned previous release', 'entries.label']),
        ('runtime-table-format', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nimport "fmt"\nfunc query(table string) string { return fmt.Sprintf(`select label from %s`, table) }\n'}, {}, 'alter table entries drop column label', 2, ['pinned previous release', 'entries.label']),
        ('other-table-dynamic-filter', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nfunc query(filter string) string { return `select label from other_entries where ` + filter }\n'}, {}, 'alter table entries drop column label', 0, ['verified against pinned release and base']),
        ('unrelated-prose', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nconst prose="select the table to update"\n'}, {}, 'alter table entries drop column label', 0, ['verified against pinned release and base']),
    ])
    static_cases.append(('runtime-table-and-projection', SCHEMA, None, {'packages/envoy/internal/dispatch/api/runtime.go': 'package api\nfunc query(table, projection string) string { return `select ` + projection + ` from ` + table }\n'}, {}, 'alter table entries drop column label', 2, ['pinned previous release', 'entries.label']))
    for name, schema, pinned, source, base_source, sql, expected, patterns in static_cases:
        directory = root / name
        head, base = fixture(directory, schema, pinned, source, base_source)
        put(head, M + '/0002_candidate.up.sql', common + sql + ';')
        run(name, [contracts, '--edited-migrations', checker, '--postgres', postgres,
                   '--migrations-base', str(base / 'state'), '--contract-base', str(directory / 'sources'),
                   '--pinned-source', str(directory / 'pinned.tar')], head, expected, patterns)

(OUT / 'results.json').write_text(json.dumps(rows, indent=2))
print('CONTRACT_CLI_CASES=%d FAILURES=%d' % (len(rows), sum(not r['passed'] for r in rows)), flush=True)
sys.exit(1 if any(not r['passed'] for r in rows) else 0)
