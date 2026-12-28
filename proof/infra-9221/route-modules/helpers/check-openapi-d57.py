import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import traceback

SOURCE = Path.cwd()
INPUT = Path(__file__).parent
OUTPUT = Path('/work/route-output')
WORK = Path(tempfile.mkdtemp(dir='/work/tmp', prefix='openapi-final-'))
PIN = json.loads((INPUT / 'binding.json').read_bytes())
CONTRACTS = Path('packages/contracts')
ENVOY = Path('packages/envoy')
DOCS = [CONTRACTS / 'generated' / f'dispatch-api-v{v}/openapi.json' for v in (1, 2)]
TYPES = [CONTRACTS / 'src/dispatch-api.generated.ts', CONTRACTS / 'src/dispatch-api-v2.generated.ts']
OUTPUTS = DOCS + TYPES
RETIRED = ['packages/contracts/schemas/dispatch-openapi', 'packages/contracts/schemas/dispatch-openapi-v2', 'packages/envoy/internal/dispatch/openapifiles', 'packages/contracts/scripts/openapi-files.ts', 'packages/contracts/scripts/adopt-api-layout.sh']
ROUTE = '/api/v2/openapi'
HOOK = '/api/v2/_test/agents/{session_id}/stream/publish'
SENTENCE = (
    "Edit those, never this document: it is committed so a client's types can be rendered from it, and `envoy-dispatch openapi --check` refuses a tree where it is stale.",
    'Edit those, never this document: the build writes it, and git does not track it.',
)
OPENING = (
    "Read the OpenAPI 3.1 document of this server's mounted /api/v2 routes, from the emitter that writes the committed entries: a server without test hooks lists none, and one with DISPATCH_TEST_HOOKS=1 answers the document its committed entries assemble to, byte for byte.",
    "Read the OpenAPI 3.1 document of this server's mounted /api/v2 routes. A server without test hooks omits them. With DISPATCH_TEST_HOOKS=1, the response matches the v2 build output byte for byte.",
)
VERDICTS = {}


def sha(value):
    return hashlib.sha256(value).hexdigest()


def run(tag, cwd, *argv, expect=0, contains=None, env=None):
    proc = subprocess.run(argv, cwd=cwd, env={**os.environ, **(env or {})}, capture_output=True)
    log = proc.stdout + proc.stderr
    (OUTPUT / f'{tag}.log').write_bytes(log)
    print(tag, 'exit', proc.returncode, 'bytes', len(log), 'sha256', sha(log), flush=True)
    if (expect is not None and proc.returncode != expect) or (expect is None and proc.returncode == 0) or (contains is not None and contains not in log):
        raise RuntimeError(f'{tag}: expected exit {expect}, got {proc.returncode}: {log[-1600:].decode(errors="replace")}')
    return proc.stdout


def git(cwd, *argv, env=None):
    return subprocess.check_output(['git', *argv], cwd=cwd, env={**os.environ, **(env or {})}).decode().strip()


def checkout(name, ref):
    path = WORK / name
    git(SOURCE, 'worktree', 'add', '--quiet', '--detach', str(path), ref)
    assert git(path, 'rev-parse', 'HEAD') == ref
    return path


def probe(name, check):
    try:
        VERDICTS[name] = {'status': 'RAN', **(check() or {})}
    except Exception as err:
        traceback.print_exc()
        VERDICTS[name] = {'status': 'FAILED', 'detail': str(err)}
    (OUTPUT / 'result.json').write_text(json.dumps({'pin': PIN, 'probes': VERDICTS}, indent=2) + '\n')


assert git(SOURCE, 'rev-parse', 'HEAD') == PIN['base']
index = {'GIT_INDEX_FILE': str(WORK / 'candidate-index')}
git(SOURCE, 'read-tree', PIN['base'], env=index)
git(SOURCE, 'apply', '--cached', '--check', str(INPUT / 'openapi.patch'), env=index)
git(SOURCE, 'apply', '--cached', str(INPUT / 'openapi.patch'), env=index)
assert git(SOURCE, 'write-tree', env=index) == PIN['tree']
identity = {'GIT_AUTHOR_NAME': 'Verification', 'GIT_AUTHOR_EMAIL': 'verification@example.invalid', 'GIT_COMMITTER_NAME': 'Verification', 'GIT_COMMITTER_EMAIL': 'verification@example.invalid'}
proof_commit = git(SOURCE, 'commit-tree', PIN['tree'], '-p', PIN['base'], '-m', 'Verify the private Dispatch OpenAPI tree', env=identity)
HEAD = checkout('candidate', proof_commit)
BASE = checkout('base', PIN['base'])
(OUTPUT / 'binding.json').write_text(json.dumps({**PIN, 'worker_commit': proof_commit}, indent=2) + '\n')


def tracking():
    guard = HEAD / '.github/scripts/check-dispatch-openapi-tracking.sh'
    real_old = [git(BASE, 'ls-files', '--', p).splitlines()[0] for p in RETIRED[:2]]
    injected = real_old + [str(CONTRACTS / f'schemas/{name}.json') for name in ('dispatch-openapi', 'dispatch-openapi-v2')] + [str(DOCS[0]), *map(str, TYPES)]
    fixture = WORK / 'tracking-control'
    fixture.mkdir()
    git(fixture, 'init', '--quiet')
    for name in injected:
        path = fixture / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text('{}\n')
    git(fixture, 'add', '--force', '--', *injected)
    run('tracking-seven-control', fixture, 'bash', str(guard), expect=1, contains=b'build outputs')
    output = (OUTPUT / 'tracking-seven-control.log').read_bytes()
    assert all(name.encode() in output for name in injected)
    run('tracking-clean', HEAD, 'bash', str(guard))
    tracked = git(HEAD, 'ls-files').splitlines()
    assert len(tracked) == PIN['tracked_paths'] and not git(HEAD, 'ls-files', '--', *RETIRED, *map(str, OUTPUTS))
    return {'control_files': len(injected), 'tracked_population': len(tracked)}


def missing_outputs():
    present = [str(path) for path in OUTPUTS if (HEAD / path).exists()]
    assert not present, present


def install_and_compile():
    missing_outputs()
    run('fresh-install', HEAD, '/work/bin/rt-npm-cache', 'bun', 'install', '--frozen-lockfile')
    missing_outputs()
    run('compile-base', BASE / ENVOY, 'go', 'build', '-p', '5', '-o', str(WORK / 'base-bin'), './cmd/dispatch')
    run('compile-head', HEAD / ENVOY, 'go', 'build', '-p', '5', '-o', str(WORK / 'head-bin'), './cmd/dispatch')
    run('old-cli-form-control', HEAD / ENVOY, str(WORK / 'head-bin'), 'openapi', expect=2, contains=b'name the API version')
    assert not git(HEAD, 'status', '--porcelain', '--ignored', '--', str(CONTRACTS / 'schemas'))
    run('baseline-openapi-check', BASE / ENVOY, str(WORK / 'base-bin'), 'openapi', '--check')
    run('generate', HEAD / CONTRACTS, 'bun', 'run', 'gen:api', env={'DISPATCH_OPENAPI_PREBUILT': '0'})
    for path in OUTPUTS:
        assert (HEAD / path).stat().st_size > 0
        git(HEAD, 'check-ignore', '-q', str(path))
        run('untracked-' + str(path).replace('/', '_'), HEAD, 'git', 'ls-files', '--error-unmatch', str(path), expect=1)
    return {'document_paths': [len(json.loads((HEAD / p).read_bytes())['paths']) for p in DOCS], 'output_paths': list(map(str, OUTPUTS))}


def substitute(baseline, live, version):
    for old, new in [SENTENCE] + ([OPENING] if version == 2 else []):
        assert baseline.count(old.encode()) == 1 and live.count(new.encode()) == 1 and old.encode() not in live
        baseline = baseline.replace(old.encode(), new.encode())
    return baseline


def compare_cli():
    records = []
    for version in (1, 2):
        for side in ('base', 'head'):
            run(f'emit-{side}-{version}', WORK, str(WORK / f'{side}-bin'), 'openapi', '--version', str(version), '--out', str(OUTPUT / f'{side}-v{version}.json'))
        base_file, head_file = [OUTPUT / f'{side}-v{version}.json' for side in ('base', 'head')]
        baseline, live = base_file.read_bytes(), head_file.read_bytes()
        parsed = json.loads(live)
        assert str(parsed['info']['version']) == str(version) and len(parsed['paths']) > 100
        adjusted = substitute(baseline, live, version)
        copy = WORK / f'adjusted-v{version}.json'
        copy.write_bytes(adjusted)
        mutant = WORK / f'control-v{version}.json'
        if version == 1:
            mutant.write_bytes(live.replace(SENTENCE[1].encode(), SENTENCE[0].encode()))
            try:
                substitute(baseline, mutant.read_bytes(), version)
            except AssertionError:
                print('CONTROL rejected old v1 description', flush=True)
            else:
                raise AssertionError('the old v1 description passed')
            run('missing-document-control', WORK, 'cmp', str(WORK / 'absent-base-v1.json'), str(head_file), expect=2, contains=b'absent-base-v1.json')
        else:
            start = live.index(b'"schemas": {', live.index(b'"components": {'))
            anchor = live.index(b'"type": "object"', start)
            changed = live[:anchor] + live[anchor:].replace(b'"type": "object"', b'"type": "objeXt"', 1)
            assert len(changed) == len(live) and sum(a != b for a, b in zip(changed, live)) == 1
            mutant.write_bytes(changed)
            run('schema-control', WORK, 'cmp', str(copy), str(mutant), expect=1)
            mutant.write_bytes(live.replace(OPENING[1].encode(), OPENING[0].encode()))
            try:
                substitute(baseline, mutant.read_bytes(), version)
            except AssertionError:
                print('CONTROL rejected old v2 OpenAPI route description', flush=True)
            else:
                raise AssertionError('the old v2 route description passed')
        run(f'compare-cli-v{version}', WORK, 'cmp', str(copy), str(head_file))
        run(f'compare-generated-v{version}', WORK, 'cmp', str(head_file), str(HEAD / DOCS[version-1]))
        run(f'check-file-v{version}', WORK, str(WORK / 'head-bin'), 'openapi', '--version', str(version), '--check', '--out', str(head_file))
        records.append({'version': version, 'paths': len(parsed['paths']), 'base_sha256': sha(baseline), 'head_sha256': sha(live)})
    return {'documents': records}


def compare_live():
    hook_membership = {}
    for side in ('base', 'head'):
        for hooks in (0, 1):
            path = OUTPUT / f'served-{side}-{hooks}.json'
            run(f'serve-{side}-{hooks}', HEAD, 'bash', 'packages/envoy/scripts/served-openapi.sh', str(WORK / f'{side}-bin'), str(hooks), str(path), env={'DATABASE_URL': os.environ['DISPATCH_TEST_DATABASE_URL']})
            parsed = json.loads(path.read_bytes())
            assert len(parsed['paths']) > 100 and ('post' in parsed['paths'].get(HOOK, {})) == bool(hooks)
            hook_membership[f'{side}-{hooks}'] = {'paths': len(parsed['paths']), 'sha256': sha(path.read_bytes())}
    controls = WORK / 'serve-adjusted-control.json'
    controls.write_bytes(substitute((OUTPUT / 'served-base-1.json').read_bytes(), (OUTPUT / 'served-head-0.json').read_bytes(), 2))
    run('served-mismatched-hooks-control', WORK, 'cmp', str(controls), str(OUTPUT / 'served-head-0.json'), expect=1)
    for hooks in (0, 1):
        baseline, target = [OUTPUT / f'served-{side}-{hooks}.json' for side in ('base', 'head')]
        adjusted = WORK / f'served-adjusted-{hooks}.json'
        adjusted.write_bytes(substitute(baseline.read_bytes(), target.read_bytes(), 2))
        run(f'compare-served-{hooks}', WORK, 'cmp', str(adjusted), str(target))
    return hook_membership


def reader_control():
    path = HEAD / DOCS[0]
    held = path.read_bytes()
    before = (BASE / RETIRED[0])
    after = (HEAD / RETIRED[0])
    assert before.is_dir() and not after.exists()
    shutil.copytree(before, after)
    path.unlink()
    try:
        directory = HEAD / 'packages/envoy-client'
        bun = ['bun', 'test', 'src/__tests__/dispatch-keyed-resend.test.ts', '-t', "lost to the client's silence cut"]
        run('keyed-missing-document-control', directory, *bun, expect=1, contains=b'generated/dispatch-api-v1/openapi.json')
    finally:
        path.write_bytes(held)
        after.rename(WORK / 'restored-legacy-control')
    out = run('keyed-resend-clean', directory, *bun)
    return {'stdout_sha256': sha(out)}


def controller_readers():
    cwd = HEAD / 'packages/pi-legion'
    cases = cwd / 'scripts/skill-scenarios/testdata/owner-cases.json'
    assert cases.is_file()
    env = {'SKILL_SCENARIOS_OWNER_CASES_LIST': str(cases)}
    test = ('bun', 'test', './scripts/skill-scenarios/controller-p0-api-fields.test.ts', '--timeout=60000')
    path = HEAD / DOCS[1]
    holding = path.rename(WORK / 'controller-v2.json')
    try:
        run('controller-missing-built-v2-control', cwd, *test, expect=1, contains=b'dispatch-api-v2/openapi.json', env=env)
    finally:
        holding.rename(path)
    run('controller-openapi-reader', cwd, *test, env=env)


def merge_bot_readers():
    run('merge-bot-rendered-contract-reader', HEAD / ENVOY, 'go', 'test', '-count=1', '-v', './cmd/merge-bot-check', '-run', '^Test(MirrorShapesHoldDispatchsPublishedContract|TargetReportShapesHoldTheVendoredSchemas)$')


probe('c-no-track-source', tracking)
probe('c-built-cli', install_and_compile)
if VERDICTS['c-built-cli']['status'] == 'RAN':
    probe('c-same-api-cli', compare_cli)
    probe('c-same-api-served', compare_live)
    probe('c-readers-keyed-single', reader_control)
    probe('controller-reader', controller_readers)
    probe('merge-bot-reader', merge_bot_readers)
assert all(row['status'] == 'RAN' for row in VERDICTS.values()), VERDICTS
