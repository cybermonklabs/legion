import hashlib
import json
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

BASE = Path('/work/.tmp/launcher-cut7.FbasE488')
PRIOR = Path('/work/.tmp/launcher-cut5.TPsm1mTS')
ORIGINAL = PRIOR / 'round5-race/test-target-52583742734-1'
SHA = '9f304521bb85751fb77d83ea694fa38d96069f05'
PACKAGE = 'packages/daemon/internal/launcher'
LABEL = f'//{PACKAGE}:launcher_test_shard_4'
REPORTS = Path('test-reports') / PACKAGE
ATTEMPT = 'run-1-shard-1-attempt-1'
STATE = b'/srv/TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOt175749345/003/fixed-root/state'
PRIVATE = STATE.removesuffix(b'state') + b'private'
READERS = {
    'before': (BASE / 'race_result.before-ownership.py', BASE / 'prepare_plants.before-ownership.py'),
    'after': (PRIOR / 'race_result.py', BASE / 'prepare_plants.py'),
}

# Redirect the same two input bindings in both versions of the report generator.
RUN_PREPARE = '''
import sys
from pathlib import Path
script, prior, reader = map(Path, sys.argv[1:])
source = script.read_text()
for original, replacement in (
    ("prior = Path('/work/.tmp/launcher-cut5.TPsm1mTS')", f"prior = Path({str(prior)!r})"),
    ("reader = runpy.run_path(str(prior / 'race_result.py'))", f"reader = runpy.run_path({str(reader)!r})"),
):
    if source.count(original) != 1:
        sys.exit(f'control wiring failed for {script}: {original}')
    source = source.replace(original, replacement, 1)
sys.argv = [str(script), '--race-only']
exec(compile(source, str(script), 'exec'), {'__file__': str(script), '__name__': '__main__'})
'''


def fixture(root, name):
    prior = root / name
    bundle = prior / 'round5-race' / ORIGINAL.name
    bundle.mkdir(parents=True)
    shutil.copyfile(ORIGINAL.parent / 'cache-receipt.txt', bundle.parent / 'cache-receipt.txt')
    for filename in ('proof.json', 'bep.json', 'command.json', 'testlogs-path'):
        shutil.copyfile(ORIGINAL / filename, bundle / filename)
    for path in (ORIGINAL / 'test-reports').rglob('test.log'):
        target = bundle / path.relative_to(ORIGINAL)
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(path, target)
    return prior, bundle


def packed_log(bundle, shard):
    return bundle / REPORTS / f'launcher_test_shard_{shard}' / ATTEMPT / 'test.log'


def rebind_manifest(bundle, raw, size_delta=0, *, omit_digest=False):
    manifest = bundle / 'proof.json'
    proof = json.loads(manifest.read_text())
    entry, = (row for row in proof['unverified_reports']
              if row['label'] == LABEL and row['source'] == f'{PACKAGE}/launcher_test_shard_4/test.log')
    if omit_digest:
        del entry['sha256']
    else:
        entry['sha256'] = hashlib.sha256(raw).hexdigest()
    entry['size_bytes'] = len(raw) + size_delta
    manifest.write_text(json.dumps(proof))


def swap_or_copy(bundle, swap):
    fourth, eighth = packed_log(bundle, 4), packed_log(bundle, 8)
    left, right = fourth.read_bytes(), eighth.read_bytes()
    if left == right or b'PLANT shard index 3 plant swap-late' not in left or b'PLANT shard index 7 plant swap-late' not in right:
        raise RuntimeError('expected distinct zero-based shard 3 and 7 logs')
    fourth.write_bytes(right)
    if swap:
        eighth.write_bytes(left)


def edit_log(bundle, change):
    path = packed_log(bundle, 4)
    original = path.read_bytes()
    if change in {'wrong-digest', 'matching-digest'}:
        old = b'exec ${PAGER:-/usr/bin/less}'
        if original.count(old) != 1:
            raise RuntimeError('expected a single pager line in the original log')
        modified = original.replace(old, b'exec ${PAGER:-/usr/bin/more}', 1)
        path.write_bytes(modified)
        if change == 'matching-digest':
            rebind_manifest(bundle, modified)
    elif change == 'wrong-size':
        rebind_manifest(bundle, original, size_delta=1)
    elif change == 'missing-digest':
        rebind_manifest(bundle, original, omit_digest=True)
    elif change == 'duplicate-target':
        if not re.search(rb'target="' + STATE + rb'" path="[^"\n]*/racer-victim-02/sub"', original):
            raise RuntimeError('expected the fixed-root/state witness for index 2')
        modified = original.replace(STATE, PRIVATE)
        path.write_bytes(modified)
        rebind_manifest(bundle, modified)
    elif change == 'extra-failure':
        failure = re.compile(rb'^([\x0f ]+volumedelete_test\.go:1078: the swap to )' + re.escape(STATE)
                             + rb'( landed in none of [^\n]+)$', re.M)
        modified, count = failure.subn(lambda match: match[0] + b'\n' + match[1] + STATE + b'-extra' + match[2], original)
        if count != 1:
            raise RuntimeError(f'expected one in-arm state failure, found {count}')
        path.write_bytes(modified)
        rebind_manifest(bundle, modified)


def relocate_report(bundle):
    path = packed_log(bundle, 4)
    wrong = path.parent.with_name('run-1-shard-1-attempt-2') / path.name
    wrong.parent.mkdir()
    path.rename(wrong)


def check(name, prior, bundle, before_errors=(None, None), after_error=None):
    for version, (race, prepare) in READERS.items():
        command = [sys.executable, '-I', '-B']
        prepare_args = ['-c', RUN_PREPARE, str(prepare), str(prior), str(race)]
        if version == 'after' and prior == PRIOR:
            prepare_args = [str(prepare), '--race-only']
        cases = (
            ('race_result', [*command, str(race), str(bundle), SHA, '--targeted'],
             '51/51 matching target witnesses, verified'),
            ('prepare_plants', [*command, *prepare_args],
             'two verified copies of each control and assertion arm'),
        )
        errors = before_errors if version == 'before' else (after_error, after_error)
        for (stage, args, success), error in zip(cases, errors, strict=True):
            result = subprocess.run(args, cwd='/work', capture_output=True, text=True)
            output = result.stdout + result.stderr
            passed = result.returncode == 0 and success in output and 'UNKNOWN' not in output
            rejected = error is not None and result.returncode != 0 and error in output
            if (error is None and not passed) or (error is not None and not rejected):
                sys.exit(f'{name} {version} {stage}: unexpected exit {result.returncode}\n{output}')
            detail = next(line for line in output.splitlines() if error in line) if error else 'accepted'
            print(f'{name} {version} {stage}: exit {result.returncode}, {detail}', flush=True)


def main():
    root = Path(tempfile.mkdtemp(prefix='race-ownership-', dir=BASE))
    print(f'Private fixture directory {root}', flush=True)
    for name, swap in (('swapped-logs', True), ('copied-replica', False)):
        prior, bundle = fixture(root, name)
        swap_or_copy(bundle, swap)
        check(name, prior, bundle, after_error='corrupt embedded shard index')
    for name, error in (
        ('wrong-digest', 'corrupt manifest log digest'),
        ('matching-digest', None),
        ('missing-digest', 'missing manifest log sha256'),
        ('wrong-size', 'corrupt manifest log size'),
        ('duplicate-target', 'corrupt late witness ownership: duplicate target'),
        ('extra-failure', 'corrupt late failure ownership'),
    ):
        prior, bundle = fixture(root, name)
        edit_log(bundle, name)
        before = (None, 'AssertionError') if name == 'extra-failure' else (None, None)
        check(name, prior, bundle, before_errors=before, after_error=error)
    prior, bundle = fixture(root, 'relocated-report')
    relocate_report(bundle)
    check('relocated-report', prior, bundle, after_error='corrupt test-report path ownership')
    check('original', PRIOR, ORIGINAL)


if __name__ == '__main__':
    main()
