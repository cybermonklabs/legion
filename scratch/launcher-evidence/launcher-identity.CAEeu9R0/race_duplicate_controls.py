from hashlib import sha256
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent
PREVIOUS = Path('/work/.tmp/launcher-cut7.FbasE488')
PRIOR = Path('/work/.tmp/launcher-cut5.TPsm1mTS')
ARCHIVE = PRIOR / 'round6-race/test-target-52597555574-1'
SHA = '8bbde71ee9a48c8ed79e6120cb65de2c8f24b946'
PACKAGE = 'packages/daemon/internal/launcher'
BLOCK = re.compile(rb'^PLANT (swap-late(?:-nocheck)?) output follows\n(.*?)\nPLANT \1 output ends$', re.M | re.S)
PREPARE = '''
import sys
from pathlib import Path
script, prior, reader = map(Path, sys.argv[1:])
source = script.read_text()
for original, replacement in (
    ("prior = Path('/work/.tmp/launcher-cut5.TPsm1mTS')", f"prior = Path({str(prior)!r})"),
    ("reader = runpy.run_path(str(prior / 'race_result.py'))", f"reader = runpy.run_path({str(reader)!r})"),
):
    assert source.count(original) == 1
    source = source.replace(original, replacement, 1)
sys.argv = [str(script), 'round6', '--race-only']
exec(compile(source, str(script), 'exec'), {'__file__': str(script), '__name__': '__main__'})
'''


def log_path(bundle, shard):
    return bundle / 'test-reports' / PACKAGE / f'launcher_test_shard_{shard}' / 'run-1-shard-1-attempt-1/test.log'


def write_log(bundle, shard, log):
    path = log_path(bundle, shard)
    assert log != path.read_bytes()
    path.write_bytes(log)
    manifest = bundle / 'proof.json'
    proof = json.loads(manifest.read_text())
    label = f'//{PACKAGE}:launcher_test_shard_{shard}'
    entry, = (row for row in proof['unverified_reports']
              if row['label'] == label and row['source'] == f'{PACKAGE}/launcher_test_shard_{shard}/test.log')
    entry['sha256'] = sha256(log).hexdigest()
    entry['size_bytes'] = len(log)
    manifest.write_text(json.dumps(proof))


def alias_target(bundle):
    raw = log_path(bundle, 4).read_bytes()
    source, = (block for arm, block in BLOCK.findall(raw) if arm == b'swap-late')
    target, = set(re.findall(rb'mode="gVisor" target="([^"\n]+/fixed-root/gh)" path="[^"\n]*/racer-victim-00/sub"', source))
    duplicate = target.removesuffix(b'/gh') + b'/private'
    assert b'target="' + duplicate + b'"' in source
    assert source.count(b'the swap to ' + target + b' landed in none') == 1
    changed = source.replace(target, target.removesuffix(b'/gh') + b'/./private')
    assert changed != source and raw.count(source) == 1
    write_log(bundle, 4, raw.replace(source, changed, 1))


def copy_sections(bundle, mode):
    left = dict(BLOCK.findall(log_path(bundle, 4).read_bytes()))
    right = log_path(bundle, 8).read_bytes()
    assert tuple(left) == tuple(name for name, _ in BLOCK.findall(right)) == (b'swap-late', b'swap-late-nocheck')
    assert all(left[name] != original for name, original in BLOCK.findall(right))
    if mode == 'copy-sections-edited':
        left = {name: body + b'\nNOTE: independent harmless line\n' for name, body in left.items()}
    modified, count = BLOCK.subn(lambda m: m[0].replace(m[2], left[m[1]], 1), right)
    assert count == 2 and b'PLANT shard index 7 plant swap-late' in modified
    write_log(bundle, 8, modified)


def check(folder, bundle, reader, expected):
    python = [sys.executable, '-I', '-B']
    prepare = PREVIOUS / 'prepare_plants.py'
    steps = {'race_result': [str(reader), str(bundle), SHA, '--targeted'],
             'prepare_plants': ['-c', PREPARE, str(prepare), str(folder), str(reader)]}
    for name, arguments in steps.items():
        result = subprocess.run([*python, *arguments], capture_output=True, text=True, timeout=25)
        output = result.stdout + result.stderr
        if expected is None:
            assert result.returncode == 0 and 'UNKNOWN' not in output, (name, output)
            print(name, 'accepted', flush=True)
        else:
            assert result.returncode != 0 and expected in output, (name, output)
            print(name, next(line for line in output.splitlines() if expected in line), flush=True)


def main():
    mode, reader_path = sys.argv[1:]
    assert mode in {'before', 'after'}
    reader = Path(reader_path)
    with tempfile.TemporaryDirectory(prefix='race-duplicates-', dir=ROOT) as parent:
        base = Path(parent)
        for name, error in (('alias-target', 'noncanonical late target'),
                            ('copy-sections', 'does not match the shard scratch origin'),
                            ('copy-sections-edited', 'does not match the shard scratch origin'),
                            ('original', None)):
            folder = base / name
            bundle = folder / 'round6-race' / ARCHIVE.name
            shutil.copytree(ARCHIVE, bundle, ignore=shutil.ignore_patterns('diagnostics', 'unverified-reports'))
            shutil.copyfile(ARCHIVE.parent / 'cache-receipt.txt', bundle.parent / 'cache-receipt.txt')
            if name == 'alias-target':
                alias_target(bundle)
            elif name.startswith('copy-sections'):
                copy_sections(bundle, name)
            print(name, mode, flush=True)
            check(folder, bundle, reader, error if mode == 'after' else None)


if __name__ == '__main__':
    main()
