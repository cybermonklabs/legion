#!/usr/bin/env bash
set -euo pipefail
export SQL_LINT_PROOF_OUT=${SQL_LINT_PROOF_OUT:-$RUNNER_TEMP/sql-lint-cases}
mkdir -p "$SQL_LINT_PROOF_OUT/bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$SQL_LINT_PROOF_OUT/bin/bazel"
chmod 755 "$SQL_LINT_PROOF_OUT/bin/bazel"
export PATH=$SQL_LINT_PROOF_OUT/bin:$PATH
exec python3 - "$@" <<'PY'
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

ROOT = Path.cwd()
OUT = Path(os.environ['SQL_LINT_PROOF_OUT'])
LABEL = '//packages/envoy/internal/dispatch/tables/sqllint:sqllint_test'
T = 'packages/envoy/internal/dispatch/tables/'
D = 'packages/envoy/internal/dispatch/sqlproof/'
API = D + 'api/listed.go'
MOVE = D + 'api/move.go'
STORE = D + 'store/store.go'
BASELINE = T + 'baseline/sqlproof/'
B = ['bazel', '--host_jvm_args=-Xmx1536m']
# The repository's code rules would also judge the fixture packages, and a finding there is no answer of this label.
TEST = ['test', '--config=ci', '--norun_validations', '--jobs=4', '--local_test_jobs=1', '--local_resources=memory=4096', '--test_output=all', '--nocache_test_results', LABEL]
RUN = ['go', '-C', 'packages/envoy', 'run', './internal/dispatch/tables/cmd/sqllint']


def command(args, **kwargs):
    return subprocess.run(args, check=True, text=True, **kwargs)


def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()


def write(name, text):
    target = ROOT / name
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text)


def append(name, text):
    with (ROOT / name).open('a') as target:
        target.write(text)


def commit(name):
    command(['git', 'add', '-A'], stdout=subprocess.DEVNULL)
    command(['git', '-c', 'user.name=Proof', '-c', 'user.email=proof@example.invalid', 'commit', '-q', '--no-verify', '-m', name])
    return git('rev-parse', 'HEAD')


def init_rule(*rules):
    for rule in rules:
        command(RUN + ['-baseline-init', rule], stdout=subprocess.DEVNULL)


def set_number(number, key='place func Added', name=BASELINE + 'api.txt'):
    target = ROOT / name
    lines = target.read_text().splitlines()
    target.write_text('\n'.join(re.sub(r' pr=\d+$', '', line) + f' pr={number}' if line.startswith(key + ' ') else line for line in lines) + '\n')


def new_site():
    append(API, '\nfunc Added(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, "select * from sqlproof_a") }\n')


def new_listed(number):
    new_site()
    init_rule('place')
    set_number(number)


def rewrite(name, old, new):
    file = ROOT / name
    text = file.read_text()
    if old not in text:
        raise RuntimeError(f'{name}: missing {old!r}')
    file.write_text(text.replace(old, new))


def setup():
    for pkg in ['api', 'store', 'moved', 'audit', 'otheraudit', 'pairstore']:
        write(D + pkg + '/BUILD.bazel', '''load("//bazel/go:defs.bzl", "go_library")
go_library(name = "%s", srcs = glob(["*.go"]), importpath = "github.com/sjawhar/envoy/internal/dispatch/sqlproof/%s", visibility = ["//packages/envoy:__subpackages__"], deps = ["@com_github_jackc_pgx_v5//:pgx"])
''' % (pkg, pkg))
        write(D + pkg + '/empty.go', 'package ' + pkg + '\n')
    write('.dispatch/architecture/dispatch-sqlproof.md', '---\ntitle: SQL proof\nparent: dispatch-server\npaths:\n  - ' + D.rstrip('/') + '\n---\n')
    write('.dispatch/architecture/dispatch-sqlproof-other.md', '---\ntitle: SQL proof other\nparent: dispatch-server\npaths:\n  - ' + D + 'pairstore/beta.go\n---\n')
    write(T + 'owners/sqlproof.yaml', 'owner: sqlproof\n')
    write(T + 'owners/sqlproof-other.yaml', 'owner: sqlproof-other\nfunctions: [sqlproof_write_b]\n')
    for table in ['a', 'b', 'c']:
        owner = 'sqlproof' if table == 'a' else 'sqlproof-other'
        text = f'table: sqlproof_{table}\nowner: {owner}\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\n'
        if table == 'b':
            text += 'written_by: [sqlproof_write_b]\nreaders:\n  - package: ' + D + 'audit\n    reason: Read the proof rows.\n'
        write(T + f'records/sqlproof_{table}.yaml', text)
    write(API, '''package api
import "context"
import "github.com/jackc/pgx/v5"
func Listed(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, "select * from sqlproof_a") }
func TableLoss() { _ = "truncate sqlproof_b, sqlproof_c" }
''')
    write(MOVE, '''package api
import "context"
import "github.com/jackc/pgx/v5"
type Before struct{}
func (Before) Move(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, "select * from sqlproof_a") }
''')
    write(STORE, '''package store
import "context"
import "github.com/jackc/pgx/v5"
func Own(ctx context.Context, tx pgx.Tx, suffix string) { _, _ = tx.Exec(ctx, "insert into sqlproof_a values (1)") }
''')
    write(D + 'pairstore/alpha.go', 'package pairstore\nfunc Alpha(){ _ = "insert into sqlproof_a values(1)" }\n')
    write(D + 'pairstore/beta.go', 'package pairstore\nfunc Beta(){ _ = "insert into sqlproof_b values(1)" }\n')
    write(D + 'audit/read.go', 'package audit\nfunc Read(){ _ = "select * from sqlproof_b" }\n')
    write(T + 'baseline/_cutoff.txt', 'pull-request=100\nmigration=20261229000000\n')
    command(RUN + ['-baseline-write'])


def stages(base, name):
    dest = OUT / 'snapshots' / base
    if dest.exists():
        return dest
    dest.mkdir(parents=True)
    for repository in ['dispatch_tables_base', 'dispatch_sql_sources_base']:
        staged = OUT / ('staging-' + repository)
        command(['python3', 'bazel/stage-change-base.py', base, str(staged), '--repository', repository], stdout=subprocess.DEVNULL)
        shutil.move(str(staged / (repository + '.tar')), dest / (repository + '.tar'))
        shutil.rmtree(staged)
    return dest


def check(name, base, passed, patterns=(), numbers=()):
    directory = OUT / name
    directory.mkdir(parents=True, exist_ok=True)
    snapshots = stages(base, name)
    env = dict(os.environ, LEGION_BASE_SHA=base, LEGION_BASE_SNAPSHOTS=str(snapshots), LEGION_PULL_REQUESTS=' '.join(map(str, numbers)))
    flags = ['--repo_env=LEGION_BASE_SHA=' + base, '--repo_env=LEGION_BASE_SNAPSHOTS=' + str(snapshots), '--repo_env=LEGION_PULL_REQUESTS=' + env['LEGION_PULL_REQUESTS']]
    with (directory / 'bazel.log').open('w') as log:
        result = subprocess.run(B + TEST[0:1] + flags + TEST[1:], env=env, text=True, stdout=log, stderr=subprocess.STDOUT)
    text = (directory / 'bazel.log').read_text()
    found = all(re.search(pattern, text, re.I | re.M) for pattern in patterns)
    if name != 'unedited-head':
        found = found and 'read package ' + D + 'api' in text and 'read package ' + D + 'store' in text
    # A compilation/setup failure is no successful negative control.
    refused = result.returncode != 0 and ('--- FAIL: TestLint' in text) and found
    ok = result.returncode == 0 and found if passed else refused
    row = {'case': name, 'expected': 'pass' if passed else 'refusal', 'exit': result.returncode, 'messages_match': found, 'proof': 'PASS' if ok else 'FAIL'}
    print(json.dumps(row), flush=True)
    if not ok:
        print(text[-20000:], flush=True)
    if passed:
        for line in text.splitlines():
            if 'SQL sites=' in line:
                print(line, flush=True)
    return ok

command(['bash', 'bazel/fetch-main-history.sh'])
head = git('rev-parse', 'HEAD')
base0 = git('merge-base', 'HEAD', 'origin/main')
all_ok = check('unedited-head', base0, True)
setup()
base = commit('SQL lint proof base')
all_ok = check('fixture-base', base, True) and all_ok


def reset(commit_id):
    shutil.rmtree(ROOT / D, ignore_errors=True)
    command(['git', 'reset', '--hard', commit_id], stdout=subprocess.DEVNULL)


def extra_statement():
    rewrite(API, 'func Listed(ctx context.Context, tx pgx.Tx) {', 'func Listed(ctx context.Context, tx pgx.Tx) { _, _ = tx.Exec(ctx, "select 2");')


def move(receiver):
    text = (ROOT / MOVE).read_text().replace('package api', 'package moved')
    if receiver:
        text = text.replace('Before', 'After')
    (ROOT / MOVE).unlink()
    write(D + 'moved/move.go', text)
    init_rule('place', 'import')


def stale():
    rewrite(BASELINE + 'api.txt', 'place func Listed sites=1', 'place func Listed sites=2')


def reowner():
    rewrite(T + 'records/sqlproof_a.yaml', 'owner: sqlproof\n', 'owner: sqlproof-other\n')
    init_rule('owner')


def new_rule(first):
    rewrite(STORE, '"insert into sqlproof_a values (1)"', '"select " + suffix')
    init_rule('dynamic')


def with_new_rule_base():
    reset(base)
    text = (ROOT / (T + 'baseline/_rules.txt')).read_text()
    write(T + 'baseline/_rules.txt', text.replace('dynamic\n', ''))
    for file in (ROOT / (T + 'baseline')).rglob('*.txt'):
        if file.name.startswith('_'):
            continue
        lines = [line for line in file.read_text().splitlines() if not line.startswith('dynamic ')]
        if lines:
            file.write_text('\n'.join(lines) + '\n')
        else:
            file.unlink()
    commit_id = commit('SQL proof base without dynamic rule')
    return commit_id




def foreign_insert():
    append(STORE, '\nfunc Foreign(){ _ = "insert into sqlproof_b values(1)" }\n')


def mixed_owner():
    append(D + 'pairstore/beta.go', '\nfunc OtherWrite(){ _ = "insert into sqlproof_a values(1)" }\n')


def reader_write():
    append(D + 'audit/read.go', '\nfunc Write(){ _ = "delete from sqlproof_b" }\n')


def foreign_call():
    append(STORE, '\nfunc ForeignFunction(){ _ = "select sqlproof_write_b()" }\n')


cases = [
 ('new-api-function', lambda: new_site(), False, [r'api/listed.go.*place.*Added'], []),
 ('extra-listed-statement', extra_statement, False, [r'api/listed.go.*place.*Listed'], []),
 ('dynamic-store-call', lambda: rewrite(STORE, '"insert into sqlproof_a values (1)"', '"select " + suffix'), False, [r'store/store.go.*dynamic.*Own'], []),
 ('new-pgx-import-file', lambda: write(D + 'api/import.go', 'package api\nimport _ "github.com/jackc/pgx/v5"\n'), False, [r'api/import.go.*import'], []),
 ('unnumbered-added-line', lambda: (new_site(), init_rule('place')), False, [r'Added', r'base.*no pull request number'], []),
 ('raised-listed-count', lambda: (extra_statement(), init_rule('place')), False, [r'Listed', r'base'], []),
 ('raised-cutoff', lambda: rewrite(T + 'baseline/_cutoff.txt', 'pull-request=100', 'pull-request=101'), False, [r'_cutoff.txt.*cutoff rose'], []),
 ('stale-line', stale, False, [r'api.txt.*Listed.*more than'], []),
 ('moved-function', lambda: move(False), True, [], []),
 ('moved-new-receiver', lambda: move(True), True, [], []),
 ('same-name-second-function', lambda: (write(D + 'moved/other.go', 'package moved\nfunc Listed(){_="select * from sqlproof_a"}\n'), init_rule('place')), False, [r'moved/other.go.*place.*Listed'], []),
 ('lost-one-table', lambda: (rewrite(API, 'truncate sqlproof_b, sqlproof_c', 'truncate sqlproof_c'), init_rule('place', 'owner')), True, [], []),
 ('changed-table-owner', reowner, True, [], []),
 ('own-older-pr', lambda: new_listed(42), True, [], [42]),
 ('wrong-pr-number', lambda: new_listed(41), False, [r'Added', r'pr=41 is no pull request'], [42]),
 ('above-cutoff-own-number', lambda: new_listed(101), False, [r'Added', r'pr=101 is not below', r'baseline-add-files'], [101]),
 ('no-run-number', lambda: new_listed(42), False, [r'Added', r'pr=42 is no pull request'], []),
 ('staged-group-member', lambda: new_listed(42), True, [], [40, 42]),
 ('main-range-member', lambda: new_listed(42), True, [], [41, 42, 43]),
 ('declared-reader', lambda: append(D + 'audit/read.go', '\nfunc More(){ _ = "select * from sqlproof_b" }\n'), True, [], []),
 ('same-module-not-reader', lambda: write(D + 'otheraudit/read.go', 'package otheraudit\nfunc Read(){ _ = "select * from sqlproof_b" }\n'), False, [r'otheraudit/read.go.*place.*Read'], []),
 ('foreign-store-insert', foreign_insert, False, [r'store/store.go.*owner.*Foreign', r'sqlproof-other', r'module .sqlproof.'], []),
 ('mixed-module-store-write', mixed_owner, False, [r'pairstore/beta.go.*owner.*OtherWrite', r'sqlproof-other', r'owner .sqlproof.'], []),
 ('reader-cannot-write', reader_write, False, [r'audit/read.go.*owner.*Write', r'sqlproof-other'], []),
 ('SQL-function-writes-foreign-table', foreign_call, False, [r'store/store.go.*owner.*ForeignFunction', r'sqlproof_b'], []),
]

for name, apply, passed, patterns, numbers in cases:
    reset(base)
    apply()
    commit('SQL lint case ' + name)
    all_ok = check(name, base, passed, patterns, numbers) and all_ok

# The unchanged-file case has an exact head list. Its base deliberately lacks that one line, so the
# refusal must be the changed-file limit rather than an overlarge stale allowance.
reset(base)
rewrite(BASELINE + 'api.txt', 'place func Listed sites=1 writes=\n', '')
unchanged_base = commit('SQL proof base lacks Listed allowance')
append(BASELINE + 'api.txt', 'place func Listed sites=1 writes= pr=42\n')
commit('SQL proof number for unchanged source')
all_ok = check('unchanged-file-numbered-line', unchanged_base, False, [r'Listed', r'equals the base'], [42]) and all_ok

# A rule's first lines pass; adding another line on a later change does not.
no_rule = with_new_rule_base()
new_rule(True)
commit('SQL proof first dynamic lines')
all_ok = check('first-lines-new-rule', no_rule, True) and all_ok
new_rule_base = git('rev-parse', 'HEAD')
append(STORE, '\nfunc Later(ctx context.Context, tx pgx.Tx, sql string){_,_ = tx.Exec(ctx,sql)}\n')
init_rule('dynamic')
commit('SQL proof second dynamic lines')
all_ok = check('second-change-new-rule', new_rule_base, False, [r'store/store.go.*dynamic.*Later']) and all_ok

# The untyped rule is future-owned. The SQL scan has no such sites, and neither its stale line nor
# its number may make it pass.
reset(base)
append(T + 'baseline/_rules.txt', 'untyped\n')
untyped_base = commit('SQL proof base knows untyped')
append(BASELINE + 'api.txt', 'untyped func Listed sites=1 writes= pr=42\n')
commit('SQL proof untyped cannot use PR number')
all_ok = check('untyped-never-numbered', untyped_base, False, [r'untyped func Listed', r'no number admits'], [42]) and all_ok
reset(head)
print('SQL_LINT_REAL_SURFACE=' + ('PASS' if all_ok else 'FAIL'), flush=True)
sys.exit(0 if all_ok else 1)
PY
