"""Put everything that job.py needs into one folder, and that folder into one script for the cluster.

  python3 pack.py            with the copies as they stand in compare/
  python3 pack.py --take     take the three files as they are now, and first play their copies against the judges themselves

It writes cluster/third/, which stands by itself, and cluster/job.sh, which unpacks it, builds it and plays everything.
The play against the judges themselves needs the library with all its modules, so it stays here.
"""
from pathlib import Path
import base64
import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile

import refresh
import variants

ROOT = Path(__file__).parent.resolve()
FILES = ['go.mod', 'holder.go', 'holder.frozen.go', 'frozen.txt', 'holder_test.go', 'variants.py', 'job.py', 'compare', 'mutate']
# One argument of a command can have 128 KiB, and the script goes to the cluster as one.
MOST = 128 * 1024 - 1

SCRIPT = '''set -uo pipefail
mkdir -p /work/tmp/third /work/out/third
base64 -d <<'END_OF_FILES' | tar xJ -C /work/tmp/third || exit 3
%s
END_OF_FILES
cd /work/tmp/third && python3 job.py --processors "${THIRD_PROCESSORS:-15}" --minutes "${THIRD_MINUTES:-95}" --out /work/out/third ${THIRD_TRIAL:+--trial}
'''


def plays_the_judges():
    env = dict(os.environ, GOWORK='off', GOFLAGS='-p=2 -buildvcs=false', GOMEMLIMIT='1GiB')
    with tempfile.TemporaryDirectory() as scratch:
        compare, plays = Path(scratch) / 'compare', Path(scratch) / 'plays.jsonl'
        for command in (['go', 'build', '-o', compare, './compare'],
                        [compare, '-answers', '3', '-restores', '-every', '7', '-plays', plays, '-out', Path(scratch) / 'unused'],
                        [sys.executable, ROOT / 'fidelity.py', 'plays', 'newest', plays]):
            subprocess.run(command, cwd=ROOT, env=env, check=True)


def main(*options):
    if options == ('--take',):
        refresh.main('take', 'newest')
        refresh.main('copy', 'newest', ROOT / 'compare')
        plays_the_judges()
    elif options:
        raise SystemExit(__doc__)
    # Each planted change names the line that it changes. A line that is there no more would only show on the cluster.
    for whose, wrong, file, places in variants.PLANTED:
        variants.replaced((ROOT / 'compare' / file).read_text(), places, f'{whose}: {wrong}')
    folder = ROOT / 'cluster/third'
    shutil.rmtree(folder.parent, ignore_errors=True)
    folder.mkdir(parents=True)
    for name in FILES:
        source = ROOT / name
        (shutil.copytree if source.is_dir() else shutil.copy)(source, folder / name)
    packed = io.BytesIO()
    with tarfile.open(fileobj=packed, mode='w:xz', preset=9) as tar:
        tar.add(folder, arcname='.', filter=lambda x: None if x.name.endswith(('.md', '__pycache__')) else x)
    script = SCRIPT % base64.encodebytes(packed.getvalue()).decode().strip()
    if len(script) > MOST:
        raise SystemExit(f'cluster/job.sh would have {len(script)} bytes, and an argument can have {MOST}')
    (folder.parent / 'job.sh').write_text(script)
    print(f'cluster/job.sh has {len(script)} bytes of at most {MOST}. {(ROOT / "compare/state.go").read_text().splitlines()[-1]}')


if __name__ == '__main__':
    main(*sys.argv[1:])
