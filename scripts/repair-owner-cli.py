#!/usr/bin/env python3
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time

binary, postgres = sys.argv[1:3]
owner_lines_only = sys.argv[3:] == ['--owner-lines-only']
stores = [
    'packages/envoy/internal/dispatch/store/migrations',
    'packages/envoy/internal/cipher/store/migrations',
    'packages/envoy/internal/dispatch/telemetry/schema',
]
former = 'packages/envoy/internal/broker/store/migrations'
tables = 'packages/envoy/internal/dispatch/tables'
schema = '''
create table a_table(id bigserial primary key,n int default 0);
create table a_log(id bigint);
create table b_table(id bigserial primary key,n int default 0);
create table b_log(id bigint);
create index b_idx on b_table(n);
create sequence b_free;
create function b_purge() returns int language plpgsql as $$ begin delete from b_table; return 1; end $$;
create function b_touch() returns trigger language plpgsql as $$ begin insert into b_log values(new.id); return new; end $$;
create trigger b_on_a after insert on a_table for each row execute function b_touch();
create function a_touch() returns trigger language plpgsql as $$ begin insert into a_log values(new.id); return new; end $$;
create trigger a_on_b after insert on b_table for each row execute function a_touch();
create trigger b_on_b after update on b_table for each row execute function b_touch();
create function a_locks() returns int language plpgsql as $$ begin perform 1 from b_table for key share; delete from a_log; return 1; end $$;
create function a_listed() returns int language plpgsql as $$ begin delete from b_log; return 1; end $$;
'''
cases = [
    ('delete other table', 'delete from b_table', 'b_table'),
    ('alter other table', 'alter table b_table add column extra int', 'b_table'),
    ('drop other index', 'drop index b_idx', 'b_idx'),
    ('replace other function', 'create or replace function b_purge() returns int language sql as $$ select 1 $$', 'b_purge'),
    ('empty loop', 'do $$ declare r record; begin for r in select * from a_table loop delete from b_table; end loop; end $$', 'b_table'),
    ('constant execute', "do $$ begin execute 'delete from b_table'; end $$", 'b_table'),
    ('untaken alter', 'do $$ begin if exists(select from a_table) then alter table b_table add column extra int; end if; end $$', 'b_table'),
    ('untaken dynamic table', "do $$ begin if exists(select from a_table) then execute format('delete from %I', 'b_table'); end if; end $$", 'EXECUTE'),
    ('new writing function', 'create function later() returns int language plpgsql as $$ begin delete from b_table; return 1; end $$', 'b_table'),
    ('new function calls writer', 'create function later() returns int language sql as $$ select b_purge() $$', 'b_table'),
    ('transient helper writes', 'create function helper() returns int language sql as $$ delete from b_table returning 1 $$; select helper(); drop function helper()', 'b_table'),
    ('drop cascade', 'drop table a_table cascade', 'cascade'),
    ('grant other table', 'grant insert on b_table to owner_alpha', 'no privileges were granted'),
    ('drop other trigger', 'drop trigger b_on_b on b_table', 'b_table'),
    ('disable trigger all', 'alter table b_table disable trigger all', 'b_table'),
    ('disable trigger user', 'alter table b_table disable trigger user', 'b_table'),
    ('wrong new owner', 'create table wrong_owner(id int)', 'wrong_owner'),
    ('missing record', 'create table no_record(id int)', 'tables/records/no_record.yaml'),
    ('volatile default', 'alter table a_table add column extra int default b_purge()', 'b_purge'),
    ('foreign sequence', "alter table a_table add column extra bigint default nextval('b_free')", 'b_free'),
    ('check writer', 'alter table a_table add constraint extra_check check(b_purge()>0) not valid', 'b_purge'),
    ('view writer', 'create view alpha_view as select b_purge() as n', 'b_purge'),
    ('trigger when writer', 'create trigger a_when before insert on a_table for each row when(b_purge()>0) execute function a_touch()', 'b_purge'),
    ('generated expression writer', 'alter table a_table add column extra int generated always as (b_purge()) stored', 'immutable'),
    ('create rule', 'create rule cross_rule as on insert to a_table do also insert into b_table(n) values(1)', 'create rule'),
    ('own insert foreign trigger', 'insert into a_table(n) values(1)', ''),
    ('old and new when', 'create trigger a_when before update on a_table for each row when(old.n is distinct from new.n) execute function a_touch()', ''),
    ('foreign key', 'create table new_table(id bigint references b_table(id))', ''),
    ('own trigger on foreign table', 'create trigger a_other after update on b_table for each row execute function a_touch()', ''),
    ('format fixed table', "do $$ begin execute format('update a_table set n=%s', 1); end $$", ''),
    ('format alter fixed table', "do $$ begin execute format('alter table a_table add constraint ceiling check(n<%s) not valid', 4); end $$", ''),
    ('drop own foreign trigger', 'drop trigger a_on_b on b_table', ''),
    ('enable own foreign trigger', 'alter table b_table enable always trigger a_on_b', ''),
    ('replace own trigger function', 'create or replace function a_touch() returns trigger language plpgsql as $$ begin insert into a_log values(new.id); return new; end $$', ''),
    ('own new function', 'create function later() returns int language sql as $$ insert into a_log values(1) returning 1 $$', ''),
    ('own transient helper', 'create function helper() returns int language sql as $$ insert into a_log values(1) returning 1 $$; select helper(); drop function helper()', ''),
    ('foreign row lock function', 'select a_locks()', ''),
    ('replace row lock function', 'create or replace function a_locks() returns int language plpgsql as $$ begin perform 1 from b_table for key share; return 1; end $$; select a_locks()', ''),
    ('call listed function', 'select a_listed()', ''),
    ('replace listed function', 'create or replace function a_listed() returns int language plpgsql as $$ begin delete from b_log; return 2; end $$; select a_listed()', ''),
    ('listed rights isolated from login', 'delete from b_log', 'b_log'),
    ('listed function outside list', 'create or replace function a_listed() returns int language plpgsql as $$ begin delete from b_table; return 2; end $$', 'b_table'),
    ('own concurrent index', '-- pgmigrate:non-transactional\ncreate index concurrently if not exists a_idx on a_table(n)', ''),
    ('foreign concurrent index', '-- pgmigrate:non-transactional\ncreate index concurrently if not exists b_idx2 on b_table(n)', 'b_table'),
]

cases.extend([('deferred alter cascade', 'do $$ begin if false then alter table a_table drop column n cascade; end if; end $$', 'cascade'), ('deferred constant cascade', "do $$ begin if false then execute 'alter table a_table drop column n cascade'; end if; end $$", 'cascade'), ('deferred format cascade', "do $$ begin if false then execute format('alter table a_table drop column n cascade, add column extra int default %s', 1); end if; end $$", 'cascade'), ('function alter cascade', 'create function later() returns int language plpgsql as $$ begin if false then alter table a_table drop column n cascade; end if; return 1; end $$', 'cascade'), ('drop owned cascade', 'drop owned by owner_alpha cascade', 'cascade'), ('own deferred restrict', 'do $$ begin if false then alter table a_table drop column n restrict; end if; end $$', ''), ('own foreign key cascade', 'create table new_table(id bigint references b_table(id) on delete cascade on update cascade)', '')])

def write(root, name, text):
    p = root / name
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(text)

with tempfile.TemporaryDirectory(prefix='owner-cli-') as temporary:
    scratch = Path(temporary)
    head = scratch / 'head'
    base = scratch / 'base'
    metadata = {
        tables + '/owners/alpha.yaml': 'owner: alpha\nfunctions: [a_touch, later, helper, a_locks, a_listed]\nviews: [alpha_view]\n',
        tables + '/owners/beta.yaml': 'owner: beta\nfunctions: [b_purge, b_touch]\nsequences: [b_free]\n',
        tables + '/baseline/_cutoff.txt': 'pull-request=100\nmigration=1000000\n',
        tables + '/baseline/_functions.txt': 'owner function a_listed writes=b_log\n',
    }
    for table, owner in {'a_table':'alpha','a_log':'alpha','b_table':'beta','b_log':'beta','schema_migrations':'alpha','new_table':'alpha','wrong_owner':'beta'}.items():
        metadata[tables + '/records/' + table + '.yaml'] = 'table: %s\nowner: %s\nclass: entity\nlifecycle: lasting\nas_of: shadowed\n' % (table, owner)
    for directory in stores:
        name = directory + '/0001_init.up.sql'
        text = schema if directory == stores[0] else 'select 1;'
        write(head, name, text)
        write(base, 'files/' + name, text)
    for name, text in metadata.items():
        write(head, name, text)
        write(base, 'files/' + name, text)
    write(base, 'state', 'base\n')
    write(base, 'tables-state', 'base\n')
    write(base, 'paths', '\n'.join(x+'/' for x in stores+[former])+'\n')
    write(base, 'names', '*.up.sql\n')
    (base/'named').write_bytes(b''.join((x+'/0001_init.up.sql').encode()+b'\0' for x in stores))
    env = os.environ.copy()
    env['DISPATCH_PREVIOUS_RELEASE_TAG'] = 'legion-envoy-v45.0.3'
    env.pop('DISPATCH_CHANGE_PULL_REQUESTS', None)
    failed = 0
    for name, sql, expected in ([] if owner_lines_only else cases):
        if sql.startswith('-- pgmigrate:non-transactional\n'):
            sql = sql.replace('\n', '\n-- owner: alpha\n', 1)
        else:
            sql = '-- owner: alpha\n' + sql
        candidate = head / stores[0] / '0002_candidate.up.sql'
        candidate.write_text(sql)
        peer_candidate = head / stores[0] / '0003_peer.up.sql'
        if name == 'replace own trigger function':
            peer_candidate.write_text('-- owner: beta\ninsert into b_table(n) values(1);')
        began = time.monotonic()
        result = subprocess.run([binary, '--base-state', str(base/'state'), '--tables-base-state', str(base/'tables-state'), '--postgres', postgres], cwd=head, env=env, capture_output=True, text=True)
        output = result.stdout + result.stderr
        passed = result.returncode == (1 if expected else 0) and (not expected or expected in output and '0002_candidate.up.sql' in output and 'alpha' in output)
        print(json.dumps({'case':name, 'exit':result.returncode, 'passed':passed, 'seconds':round(time.monotonic()-began,3), 'expected':expected, 'output':output}), flush=True)
        if not passed:
            failed += 1
            print(output, flush=True)
        candidate.unlink()
        if peer_candidate.exists():
            peer_candidate.unlink()
    runtime_count = 0 if owner_lines_only else len(cases)
    print('Runtime CLI cases=%d failures=%d' % (runtime_count, failed), flush=True)
    owner_cases = [
        ('added missing owner below cutoff', '0002_candidate.up.sql', 'select 1;', '', False, False, 'line 1'),
        ('added missing owner at cutoff', '0100_candidate.up.sql', 'select 1;', '', False, False, 'line 1'),
        ('added unknown owner', '0100_candidate.up.sql', '-- owner: unknown\nselect 1;', '', False, False, 'unknown owner'),
        ('base-held missing owner above cutoff', '0101_candidate.up.sql', 'select 1;', '', True, False, 'line 1'),
        ('head first cutoff below migration', '0101_candidate.up.sql', '-- owner: alpha\nselect 1;', '', False, True, '_cutoff.txt'),
        ('nontransactional missing line 2', '0100_candidate.up.sql', '-- pgmigrate:non-transactional\ncreate index concurrently if not exists a_idx on a_table(n);', '', False, False, 'line 2'),
        ('nontransactional valid line 2', '0100_candidate.up.sql', '-- pgmigrate:non-transactional\n-- owner: alpha\ncreate index concurrently if not exists a_idx on a_table(n);', '', False, False, ''),
        ('old PR old version', '0002_candidate.up.sql', 'select 1;', '99\n', False, False, ''),
        ('old PR new version', '0100_candidate.up.sql', 'select 1;', '99\n', False, False, 'line 1'),
        ('new PR old version', '0002_candidate.up.sql', 'select 1;', '100\n', False, False, 'line 1'),
    ]
    checksum = hashlib.sha256(schema.encode()).hexdigest()
    baseline = '-- pgmigrate:baseline\n-- pgmigrate:from {commit}\n-- pgmigrate:release {commit}\n-- pgmigrate:covers 0001_init.up.sql sha256:{checksum} applied sha256:{checksum}\n{schema}'.format(commit='a'*40, checksum=checksum, schema=schema)
    owner_cases.append(('baseline without owner starts no database', '0102_candidate.up.sql', baseline, '', False, False, ''))
    initial_named = (base/'named').read_bytes()
    for name, filename, sql, numbers, landed, first_cutoff, expected in owner_cases:
        candidate = head / stores[0] / filename
        base_candidate = base / 'files' / stores[0] / filename
        candidate.write_text(sql)
        write(head, tables + '/baseline/_cutoff.txt', 'pull-request=100\nmigration=100\n')
        write(base, 'files/' + tables + '/baseline/_cutoff.txt', 'pull-request=100\nmigration=100\n')
        write(base, 'tables-state', 'none\n' if first_cutoff else 'base\n')
        write(scratch, 'pull_requests', numbers)
        env['DISPATCH_CHANGE_PULL_REQUESTS'] = str(scratch/'pull_requests')
        if landed:
            write(base, 'files/' + stores[0] + '/' + filename, sql)
            (base/'named').write_bytes(initial_named + (stores[0]+'/'+filename).encode()+b'\0')
        runtime = not expected and name != 'baseline without owner starts no database'
        began = time.monotonic()
        result = subprocess.run([binary, '--base-state', str(base/'state'), '--tables-base-state', str(base/'tables-state'), '--postgres', postgres if runtime else '/not-a-program'], cwd=head, env=env, capture_output=True, text=True)
        output = result.stdout + result.stderr
        passed = result.returncode == (1 if expected else 0) and (not expected or expected in output and filename in output)
        print(json.dumps({'case':name, 'exit':result.returncode, 'passed':passed, 'seconds':round(time.monotonic()-began,3), 'expected':expected, 'output':output}), flush=True)
        if not passed:
            failed += 1
        candidate.unlink()
        if landed:
            base_candidate.unlink()
            (base/'named').write_bytes(initial_named)
    print('CLI cases=%d failures=%d' % (runtime_count + len(owner_cases), failed), flush=True)
    sys.exit(1 if failed else 0)
