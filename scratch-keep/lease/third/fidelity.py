"""Play the judges themselves, and not their copies.

  python3 fidelity.py plays LABEL PLAYS   what both judges know after each event, against what their copies knew.
                                          PLAYS is a file of `compare -plays`

The judges' files come from captures/. Everything is built through an overlay, so nothing is written into another tree.
"""
from pathlib import Path
import json
import os
import subprocess
import sys
import tempfile

import refresh

ROOT = Path(__file__).parent.resolve()
CAPTURES = ROOT / 'captures'
OLD_LIBRARY = Path('/legion/scratch/tmp/t9024/plan360/endings/olds/19397a65/packages/envoy')
# The stand-in for the service that the tester keeps beside its judge.
STAND_IN = refresh.SOURCES['tester'].with_name('service_test.go')
ENV = dict(os.environ, GOWORK='off', GOFLAGS='-p=2 -buildvcs=false', GOMEMLIMIT='1GiB')


def built(scratch, name, module, files):
    """The test binary of a package that stands in the module only for this build."""
    package = f'nativeclient/holder{name}'
    overlay, test = Path(scratch) / f'{name}.json', Path(scratch) / f'{name}.test'
    overlay.write_text(json.dumps({'Replace': {str(module / package / file): str(source) for file, source in files.items()}}))
    subprocess.run(['go', 'test', '-vet=off', '-c', '-o', test, '-overlay', overlay, f'./{package}'], cwd=module, env=ENV, check=True)
    return test


def with_tester(label, judge, test):
    return {'late_orders_test.go': judge, 'late_scripts_test.go': CAPTURES / f'tester-scripts.{label}.txt',
            'late_helpers_test.go': refresh.SOURCES['tester'].with_name('late_helpers_test.go'), 'service_test.go': STAND_IN,
            'played_test.go': ROOT / 'fidelity' / test}


def plays(label, file):
    env = dict(ENV, FIDELITY_PLAYS=str(Path(file).resolve()))
    packages = {
        'library': {'judge_test.go': CAPTURES / f'library.{label}.txt', 'played_test.go': ROOT / 'fidelity/library_test.go.txt'},
        'tester': with_tester(label, CAPTURES / f'tester.{label}.txt', 'tester_test.go.txt'),
    }
    with tempfile.TemporaryDirectory() as scratch:
        for name, files in packages.items():
            test = built(scratch, name, OLD_LIBRARY, files)
            if subprocess.run([test, '-test.v', '-test.run', 'TestTheCopyDecides'], cwd=scratch, env=env).returncode:
                raise SystemExit(f'the copy of the {name} judge does not decide as the judge')


if __name__ == '__main__':
    match sys.argv[1:]:
        case ['plays', label, file]:
            plays(label, file)
        case _:
            raise SystemExit(__doc__)
