#!/usr/bin/env python3
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
from datetime import datetime, timedelta, timezone
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET
import zipfile


OUT = Path('/work/catalog-proof')
TABLES = 'packages/envoy/internal/dispatch/tables'
RECORDS = TABLES + '/records'
MIGRATIONS = 'packages/envoy/internal/dispatch/store/migrations'
LABEL = '//' + TABLES + '/catalogstore:catalogstore_test'
GENERATOR = '//' + TABLES + '/cmd/tables:tables'
STORE = '//packages/envoy/internal/dispatch/store:store'
TREE = '//packages/envoy/internal/dispatch/store:go_tree_srcs'
REQUIRED = (
    'TestEveryTableHasOneRecord',
    'TestEveryFunctionHasOneOwner',
    'TestEveryViewSequenceAndTypeHasOneOwner',
    'TestEveryTriggerAndNotifyIsRecorded',
    'TestEveryOwnerHasAModuleNote',
    'TestEveryOneTimeTableNamesItsRetireCondition',
    'TestEveryAsOfTreatmentMatchesTheAsofLists',
)


class Proof:
    def __init__(self, source, bazel):
        self.source = source.resolve()
        if not str(self.source).startswith('/work/'):
            raise RuntimeError('Run the proof in the remote checkout under /work.')
        self.scratch = Path(tempfile.mkdtemp(prefix='catalog-proof-checkout-', dir='/work/tmp'))
        self.repo = self.scratch / 'repo'
        self.bazel = [str(bazel), '--host_jvm_args=-Xmx1536m',
                      '--output_user_root=' + str(self.scratch / 'bazel')]
        self.flags = ['--config=ci', '--jobs=4', '--local_test_jobs=1',
                      '--local_resources=cpu=4', '--local_resources=memory=4096']
        self.env = dict(os.environ)
        for key in ('OMP_SESSION_SQL_DSN_FILE', 'LEGION_TEST_PG_DSN', 'LEGION_E2E_PG_DSN',
                    'DISPATCH_TEST_DATABASE_URL', 'BROKER_TEST_DATABASE_URL',
                    'DISPATCH_TEST_DATABASE_URL_FROM', 'DISPATCH_PG_STAT_DATABASE_URL',
                    'DATABASE_URL', 'PGHOST', 'PGPORT', 'PGUSER', 'PGPASSWORD', 'PGDATABASE',
                    'PGSERVICE', 'PGSERVICEFILE', 'PGOPTIONS', 'PGPASSFILE'):
            self.env.pop(key, None)
        self.env['GITHUB_WORKSPACE'] = str(self.repo)
        self.env['GIT_TERMINAL_PROMPT'] = '0'
        self.rows = []
        self.base = ''
        self.sequence = 0

    def command(self, directory, name, argv, expected=0, cwd=None, env=None):
        directory.mkdir(parents=True, exist_ok=True)
        self.sequence += 1
        log = directory / (name + '.log')
        started = time.monotonic()
        with log.open('wb') as output:
            result = subprocess.run([str(a) for a in argv], cwd=cwd or self.repo,
                                    env=env or self.env, stdin=subprocess.DEVNULL,
                                    stdout=output, stderr=subprocess.STDOUT)
        row = dict(sequence=self.sequence, name=name, cwd=str(cwd or self.repo),
                   command=shlex.join([str(a) for a in argv]), exit=result.returncode,
                   seconds=round(time.monotonic() - started, 3), log=str(log))
        with (OUT / 'commands.jsonl').open('a') as stream:
            stream.write(json.dumps(row) + '\n')
        (directory / (name + '.command.json')).write_text(json.dumps(row, indent=2) + '\n')
        print(json.dumps(row), flush=True)
        text = log.read_text(errors='replace')
        if expected is not None and result.returncode != expected:
            raise RuntimeError(f'{name}: exit {result.returncode}, expected {expected}. Read {log}.')
        return result.returncode, text

    def git(self, directory, name, *args, expected=0):
        return self.command(directory, name, ['git', '-C', str(self.repo), *args], expected)

    def bazel_command(self, directory, name, action, *args, expected=0):
        flags = [] if action == 'query' else self.flags
        return self.command(directory, name, [*self.bazel, action, *flags, *args], expected)

    def reset(self, directory):
        if self.repo.parent != self.scratch or not str(self.scratch).startswith('/work/tmp/catalog-proof-checkout-'):
            raise RuntimeError('Refuse to reset a checkout the proof did not create.')
        self.git(directory, 'reset', 'reset', '--hard', self.base)
        _, status = self.git(directory, 'clean-state', 'status', '--porcelain', '--untracked-files=all')
        if status.strip():
            raise RuntimeError('The throwaway checkout is not clean after its reset.')

    def prepare(self):
        directory = OUT / 'setup'
        _, head = self.command(directory, 'source-head',
                               ['git', '-C', str(self.source), 'rev-parse', 'HEAD'], cwd=self.source)
        self.base = head.strip()
        self.command(directory, 'clone', ['git', 'clone', '--shared', '--no-checkout',
                                          str(self.source), str(self.repo)], cwd=self.source)
        self.git(directory, 'checkout', 'checkout', '--detach', self.base)
        for key, value in (('user.name', 'Catalog proof'), ('user.email', 'catalog-proof@example.invalid'),
                           ('commit.gpgsign', 'false'), ('core.hooksPath', '/dev/null')):
            self.git(directory, 'config-' + key, 'config', key, value)
        self.reset(directory)
        (OUT / 'provenance.json').write_text(json.dumps(dict(
            base=self.base, source=str(self.source), throwaway_checkout=str(self.repo), label=LABEL,
            generator=GENERATOR, bazel_flags=self.flags), indent=2) + '\n')
        _, small = self.bazel_command(directory, 'small-label', 'query',
                                      'attr(size, small, ' + LABEL + ')', '--output=label')
        if LABEL not in small.splitlines():
            raise RuntimeError('The catalog label is not small.')
        _, dependency = self.bazel_command(directory, 'migration-dependency', 'query',
                                           'somepath(' + LABEL + ', ' + STORE + ')', '--output=label')
        if STORE not in dependency.splitlines():
            raise RuntimeError('The catalog test does not depend on the migrated store.')
        versions = [int(path.name.split('_', 1)[0])
                    for path in (self.repo / MIGRATIONS).glob('*.up.sql')]
        self.max_version = max(versions)
        self.migration_count = len(versions)
        instants = [datetime.strptime(str(version), '%Y%m%d%H%M%S').replace(tzinfo=timezone.utc)
                    for version in versions if len(str(version)) == 14]
        self.version = (max([datetime.now(timezone.utc), *instants]) + timedelta(seconds=1)).strftime('%Y%m%d%H%M%S')

    def source_evidence(self, directory, paths):
        directory.mkdir(parents=True, exist_ok=True)
        evidence = dict(mutations=paths, migration_sources=self.migration_count)
        if any(path.startswith(MIGRATIONS + '/') for path in paths):
            _, embedded = self.bazel_command(directory, 'embedded-migrations', 'query',
                                             'labels(embedsrcs, ' + STORE + ')', '--output=label')
            _, tree = self.bazel_command(directory, 'migration-go-tree', 'cquery', TREE, '--output=files')
            for path in paths:
                if path.startswith(MIGRATIONS + '/'):
                    package, filename = path.rsplit('/migrations/', 1)
                    if '//' + package + ':migrations/' + filename not in embedded.splitlines():
                        raise RuntimeError('The store embedsrcs omit the scratch migration: ' + path)
                    if path not in tree.splitlines():
                        raise RuntimeError('The store go_tree_srcs omit the scratch migration: ' + path)
            evidence['migration_sources'] += 1
        if any(path.startswith(RECORDS + '/') for path in paths):
            _, embedded = self.bazel_command(directory, 'embedded-records', 'query',
                                             'labels(embedsrcs, //' + TABLES + ':tables)', '--output=label')
            for path in paths:
                if path.startswith(RECORDS + '/'):
                    filename = path.removeprefix(TABLES + '/')
                    if '//' + TABLES + ':' + filename not in embedded.splitlines():
                        raise RuntimeError('The tables embedsrcs omit the scratch record: ' + path)
        evidence['record_files'] = len(list((self.repo / RECORDS).glob('*.yaml')))
        (directory / 'source-counts.json').write_text(json.dumps(evidence, indent=2) + '\n')

    def collect_test(self, directory):
        files = {}
        statuses = []
        summary = None
        for line in (directory / 'bep.json').read_text().splitlines():
            event = json.loads(line)
            if event.get('id', {}).get('testResult', {}).get('label') == LABEL:
                statuses.append(event['testResult'].get('status'))
                for output in event['testResult'].get('testActionOutput', []):
                    uri = urlparse(output.get('uri', ''))
                    if uri.scheme == 'file':
                        source = Path(unquote(uri.path))
                        if source.is_file():
                            target = directory / ('artifact-' + str(len(files)) + '-' + source.name)
                            shutil.copy2(source, target)
                            files[output['name']] = str(target)
            if event.get('id', {}).get('testSummary', {}).get('label') == LABEL:
                summary = event['testSummary']
        logs = [Path(path).read_text(errors='replace') for name, path in files.items() if name.endswith('test.log')]
        reports = [Path(path).read_bytes() for name, path in files.items() if name.endswith('test.xml')]
        ledgers = []
        for path in files.values():
            if path.endswith('.zip'):
                with zipfile.ZipFile(path) as archive:
                    for member in archive.namelist():
                        if member.startswith('casecap/') and member.endswith('.jsonl'):
                            ledgers.append(dict(member=member, contents=archive.read(member).decode(errors='replace')))
        cases = []
        for report in reports:
            for case in ET.fromstring(report).iter('testcase'):
                status = 'fail' if case.find('failure') is not None or case.find('error') is not None else 'pass'
                if case.find('skipped') is not None:
                    status = 'skip'
                cases.append(dict(name=case.get('name'), classname=case.get('classname'),
                                  seconds=case.get('time'), status=status))
        counts = {status: sum(case['status'] == status for case in cases) for status in ('pass', 'fail', 'skip')}
        evidence = dict(label=LABEL, statuses=statuses, summary=summary, files=files,
                        counts=counts, total_cases=len(cases))
        (directory / 'test-evidence.json').write_text(json.dumps(evidence, indent=2) + '\n')
        (directory / 'cases.json').write_text(json.dumps(cases, indent=2) + '\n')
        (directory / 'go-ledgers.json').write_text(json.dumps(ledgers, indent=2) + '\n')
        return evidence, '\n'.join(logs)

    def test(self, name, paths=(), diagnostic=(), failing_test=None):
        directory = OUT / name
        self.source_evidence(directory, list(paths))
        _, commit = self.git(directory, 'test-head', 'rev-parse', 'HEAD')
        code, _ = self.bazel_command(directory, 'catalogstore-test', 'test', LABEL,
                                     '--nocache_test_results', '--test_output=all',
                                     '--test_arg=-test.v',
                                     '--build_metadata=COMMIT_SHA=' + commit.strip(),
                                     '--build_event_json_file=' + str(directory / 'bep.json'),
                                     '--nobuild_event_json_file_path_conversion', expected=None)
        evidence, log = self.collect_test(directory)
        expected_status = 'FAILED' if failing_test else 'PASSED'
        correct = code == (3 if failing_test else 0) and evidence['statuses'] == [expected_status]
        correct = correct and evidence['summary'] is not None and evidence['total_cases'] > 0
        correct = correct and evidence['counts']['skip'] == 0 and '--- SKIP:' not in log
        if failing_test:
            correct = correct and all(text in log for text in diagnostic)
            correct = correct and '--- FAIL: ' + failing_test in log
        else:
            correct = correct and evidence['counts']['fail'] == 0
            correct = correct and all('--- PASS: ' + name in log for name in REQUIRED)
            correct = correct and all('=== RUN   ' + name + '/migrated_schema' in log for name in (
                'TestEveryTableHasOneRecord', 'TestEveryFunctionHasOneOwner',
                'TestEveryViewSequenceAndTypeHasOneOwner'))
        row = dict(case=name, expected_exit=3 if failing_test else 0, exit=code,
                   expected_diagnostic=list(diagnostic), expected_failing_test=failing_test,
                   counts=evidence['counts'], passed=bool(correct), directory=str(directory))
        self.record(row)
        return correct

    def record(self, row):
        self.rows.append(row)
        (OUT / 'results.json').write_text(json.dumps(self.rows, indent=2) + '\n')
        print(json.dumps(row), flush=True)

    def mutation(self, name, changes, diagnostic, failing_test):
        directory = OUT / name
        self.reset(directory)
        for name, content in changes.items():
            target = self.repo / name
            if target.exists():
                raise RuntimeError('A scratch mutation would replace an existing file: ' + name)
            target.write_bytes(content)
        self.git(directory, 'add', 'add', '--', *changes)
        self.git(directory, 'commit', 'commit', '-m', 'test: catalog record proof ' + directory.name)
        _, commit = self.git(directory, 'case-head', 'rev-parse', 'HEAD')
        _, status = self.git(directory, 'committed-state', 'status', '--porcelain', '--untracked-files=all')
        if status.strip():
            raise RuntimeError('The case commit is not clean.')
        (directory / 'commit.txt').write_text(commit)
        self.git(directory, 'mutation', 'diff', '--binary', self.base, 'HEAD', '--', *changes)
        try:
            self.test(directory.name, changes, diagnostic, failing_test)
        finally:
            self.reset(directory / 'restore')

    def output_file(self, directory, name, label):
        _, output = self.bazel_command(directory, name, 'cquery', label, '--output=files')
        paths = [line for line in output.splitlines() if line.startswith(('bazel-out/', 'external/'))]
        if len(paths) != 1:
            raise RuntimeError(f'{label}: expected one output file, got {paths!r}.')
        _, root = self.bazel_command(directory, name + '-root', 'info', 'execution_root')
        roots = [line for line in root.splitlines() if line.startswith('/')]
        if len(roots) != 1:
            raise RuntimeError('Bazel did not report one execution root.')
        return Path(roots[0]) / paths[0], paths[0]

    def records(self):
        return {str(path.relative_to(self.repo)): path.read_bytes()
                for path in sorted((self.repo / RECORDS).glob('*.yaml'))}

    def record_manifest(self, directory, name, records):
        manifest = {path: dict(bytes=len(data), sha256=hashlib.sha256(data).hexdigest())
                    for path, data in records.items()}
        (directory / (name + '.json')).write_text(json.dumps(manifest, indent=2) + '\n')
        with tarfile.open(directory / (name + '.tar'), 'w') as archive:
            for path in records:
                archive.add(self.repo / path, arcname=path)

    def generator(self):
        directory = OUT / 'generator'
        self.reset(directory)
        self.bazel_command(directory, 'build-tools', 'build', GENERATOR,
                           '//bazel/postgres:postgres', '//bazel/postgres:pg_server', '@postgresql//:psql')
        server, _ = self.output_file(directory, 'server-output', '//bazel/postgres:pg_server')
        postgres, postgres_path = self.output_file(directory, 'postgres-output', '//bazel/postgres:bin_postgres')
        _, locale_path = self.output_file(directory, 'locale-output', '//bazel/postgres:locale_ctype')
        _, psql_path = self.output_file(directory, 'psql-output', '@postgresql//:psql')
        # A source file of an external repository is linked into the execution root only when an action
        # reads it, so this one is read from the output base, where the repository was fetched.
        _, base_output = self.bazel_command(directory, 'psql-output-base', 'info', 'output_base')
        psql = Path([line for line in base_output.splitlines() if line.startswith('/')][-1]) / psql_path
        if not psql.is_file():
            raise RuntimeError('The pinned psql wrapper is not in the output base: ' + str(psql))
        runfiles = Path(str(server) + '.runfiles')
        if not runfiles.is_dir():
            raise RuntimeError('The built pg_server has no runfiles directory: ' + str(runfiles))
        if os.geteuid() == 0:
            raise RuntimeError('pg_server requires the native runner to execute the script as a non-root user.')
        env = dict(self.env)
        with socket.socket() as port:
            port.bind(('127.0.0.1', 0))
            number = port.getsockname()[1]
        env.update(PORT=str(number), POSTGRES=postgres_path.removeprefix('external/'),
                   LOCALE_CTYPE=locale_path.removeprefix('external/'), RUNFILES_DIR=str(runfiles),
                   TEST_TMPDIR=str(self.scratch / 'postgres'), TEST_UNDECLARED_OUTPUTS_DIR=str(directory))
        Path(env['TEST_TMPDIR']).mkdir()
        server_log = (directory / 'server-launch.log').open('wb')
        process = subprocess.Popen([str(server)], cwd=self.repo, env=env, stdin=subprocess.DEVNULL,
                                   stdout=server_log, stderr=subprocess.STDOUT, start_new_session=True)
        (directory / 'server-command.json').write_text(json.dumps(dict(
            command=str(server), environment={key: env[key] for key in (
                'PORT', 'POSTGRES', 'LOCALE_CTYPE', 'RUNFILES_DIR', 'TEST_TMPDIR',
                'TEST_UNDECLARED_OUTPUTS_DIR')}), indent=2) + '\n')
        before = self.records()
        self.record_manifest(directory, 'records-before', before)
        passed = False
        try:
            end = time.monotonic() + 60
            readiness = []
            while time.monotonic() < end and process.poll() is None:
                result = subprocess.run([str(postgres.parent / 'pg_isready'), '-h', '127.0.0.1',
                                         '-p', str(number), '-U', 'postgres'], env=env,
                                        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
                readiness.append(dict(exit=result.returncode, output=result.stdout.decode(errors='replace')))
                if result.returncode == 0:
                    break
                time.sleep(0.1)
            (directory / 'readiness.json').write_text(json.dumps(readiness, indent=2) + '\n')
            if not readiness or readiness[-1]['exit'] != 0:
                raise RuntimeError('The owned PostgreSQL 18 did not become ready. Read the generator service logs.')
            database_env = dict(env, PGPASSWORD='ci')
            connection = ['-h', '127.0.0.1', '-p', str(number), '-U', 'postgres']
            self.command(directory, 'createdb', [postgres.parent / 'createdb', *connection, 'catalog_proof'], env=database_env)
            dsn = f'postgres://postgres:ci@127.0.0.1:{number}/catalog_proof?sslmode=disable&search_path=public'
            self.bazel_command(directory, 'update', 'run', GENERATOR, '--', '-update', '-migrate',
                               '-dsn', dsn, '-records-dir', str(self.repo / RECORDS),
                               '-owners-dir', str(self.repo / TABLES / 'owners'))
            _, version = self.command(directory, 'postgres-major', [psql,
                *connection, '-d', 'catalog_proof', '-XAt', '-v', 'ON_ERROR_STOP=1', '-c',
                "select current_setting('server_version_num')::int / 10000"], env=database_env)
            _, migrations = self.command(directory, 'migrated-database', [psql,
                *connection, '-d', 'catalog_proof', '-XAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-c',
                'select count(*), max(version) from schema_migrations'], env=database_env)
            observed = migrations.strip().split('\t')
            after = self.records()
            self.record_manifest(directory, 'records-after', after)
            code, _ = self.git(directory, 'records-diff', 'diff', '--exit-code', '--', RECORDS, expected=None)
            full_code, _ = self.git(directory, 'all-files-diff', 'diff', '--exit-code', expected=None)
            changed = sorted(path for path in before.keys() | after.keys() if before.get(path) != after.get(path))
            passed = (before == after and code == 0 and full_code == 0 and version.strip() == '18'
                      and len(observed) == 2 and int(observed[0]) == self.migration_count
                      and int(observed[1]) == self.max_version)
            (directory / 'records-unchanged.json').write_text(json.dumps(dict(
                unchanged=before == after, changed=changed, record_files=len(before),
                records_diff_exit=code, all_files_diff_exit=full_code,
                postgres_major=version.strip(), applied_migrations=observed,
                expected_migration_count=self.migration_count,
                expected_highest_version=self.max_version), indent=2) + '\n')
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGTERM)
            try:
                server_exit = process.wait(timeout=30)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, signal.SIGKILL)
                server_exit = process.wait()
                passed = False
            server_log.close()
            (directory / 'server-exit.txt').write_text(str(server_exit) + '\n')
            if server_exit != 0:
                passed = False
            self.record(dict(case='generator-update', passed=passed, server_exit=server_exit,
                             directory=str(directory), record_files=len(before)))
            self.reset(directory / 'restore')

    def run(self):
        self.prepare()
        if not self.test('head'):
            raise RuntimeError('The unmodified head did not pass. Negative controls were not run.')
        self.generator()
        migration = lambda name: MIGRATIONS + '/' + self.version + '_catalog_proof_' + name + '.up.sql'
        header = '-- owner: platform\n'
        self.mutation('missing-table-record', {migration('table'): (header +
            'create table catalog_proof_missing_record (id bigint primary key);\n').encode()},
            ('tables without records: catalog_proof_missing_record',), 'TestEveryTableHasOneRecord')
        self.mutation('record-without-table', {RECORDS + '/catalog_proof_absent_table.yaml':
            b'table: catalog_proof_absent_table\nowner: platform\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\ntriggers: []\nfunctions: []\nwritten_by: []\n'},
            ('records without tables: catalog_proof_absent_table',), 'TestEveryTableHasOneRecord')
        self.mutation('duplicate-table-record', {RECORDS + '/catalog_proof_duplicate_events.yaml':
            (self.repo / RECORDS / 'events.yaml').read_bytes()},
            ('records/catalog_proof_duplicate_events.yaml', 'file name must be <table>.yaml for table "events"'),
            'TestEveryRecordLoads')
        self.mutation('function-without-owner', {migration('function'): (header +
            'create function catalog_proof_unowned_function() returns integer language sql immutable as $$ select 1 $$;\n').encode()},
            ('functions without owner files: catalog_proof_unowned_function',), 'TestEveryFunctionHasOneOwner')
        self.mutation('trigger-without-update', {migration('trigger'): (header +
            'create trigger catalog_proof_events_notify after insert on events for each statement execute function events_notify();\n').encode()},
            ('records/events.yaml has stale generated fields', 'catalog_proof_events_notify', 'dispatch_events'),
            'TestEveryTriggerAndNotifyIsRecorded')
        failures = sum(not row['passed'] for row in self.rows)
        print(f'CATALOG_PROOF_CASES={len(self.rows)} FAILURES={failures}', flush=True)
        return 1 if failures else 0


def main():
    OUT.mkdir(parents=True, exist_ok=True)
    proof = None
    try:
        if len(sys.argv) != 3:
            raise RuntimeError('usage: catalog-records-proof.py <remote-checkout> <pinned-bazel>')
        proof = Proof(Path(sys.argv[1]), Path(sys.argv[2]))
        return proof.run()
    except Exception as error:
        (OUT / 'fatal.txt').write_text(f'{type(error).__name__}: {error}\n')
        print(f'CATALOG_PROOF_ERROR: {error}', file=sys.stderr, flush=True)
        return 1
    finally:
        if proof is not None and proof.repo.is_dir():
            proof.command(OUT / 'shutdown', 'bazel-shutdown', [*proof.bazel, 'shutdown'], expected=None)


if __name__ == '__main__':
    sys.exit(main())
