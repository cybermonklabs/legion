from pathlib import Path
import re
import runpy
import shutil
import sys
import tempfile

ROOT = Path(__file__).resolve().parent
helpers = runpy.run_path(str(ROOT / 'race_duplicate_controls.py'))
ARCHIVE, check, log_path, write_log = (helpers[name] for name in ('ARCHIVE', 'check', 'log_path', 'write_log'))
BLOCK = re.compile(rb'^PLANT (no-deletions) output follows\n(.*?)\nPLANT \1 output ends$', re.M | re.S)
SCRATCH = re.compile(rb'^launcher scratch: TEST_TMPDIR [^\n]+/execroot/_main/_tmp/[^\n]+$', re.M)


def copy_section(bundle, fake_origin):
    donor, = BLOCK.finditer(log_path(bundle, 2).read_bytes())
    raw = log_path(bundle, 6).read_bytes()
    recipient, = BLOCK.finditer(raw)
    copied = donor[2]
    assert copied != recipient[2]
    if fake_origin:
        original, = SCRATCH.findall(copied)
        replacement, = SCRATCH.findall(recipient[2])
        assert original != replacement
        copied = copied.replace(original, replacement, 1)
    edited = raw[:recipient.start(2)] + copied + b'\nNOTE: a harmless extra line\n' + raw[recipient.end(2):]
    assert b'PLANT shard index 5 plant no-deletions' in edited
    write_log(bundle, 6, edited)


def main():
    mode, file = sys.argv[1:]
    assert mode in {'before', 'after'}
    with tempfile.TemporaryDirectory(prefix='nonlate-copies-', dir=ROOT) as directory:
        for name, original, fake_origin, error in (
            ('original', True, False, None),
            ('edited-no-deletions', False, False, 'does not match the shard scratch origin'),
            ('edited-no-deletions-rewritten-origin', False, True, 'duplicate replica fixture root'),
        ):
            root = Path(directory) / name
            bundle = root / 'round6-race' / ARCHIVE.name
            shutil.copytree(ARCHIVE, bundle, ignore=shutil.ignore_patterns('diagnostics', 'unverified-reports'))
            shutil.copyfile(ARCHIVE.parent / 'cache-receipt.txt', bundle.parent / 'cache-receipt.txt')
            if not original:
                copy_section(bundle, fake_origin)
            print(name, mode, 'alone', flush=True)
            check(root, bundle, Path(file), error if mode == 'after' else None)


if __name__ == '__main__':
    main()
