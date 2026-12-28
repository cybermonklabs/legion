import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile


legion = Path(os.environ["W15_WORKSPACE"])
saved = Path(os.environ["W15_SAVED_CHECKOUT"])
patches = Path(os.environ.get("W15_PATCH_DIR", Path(__file__).parent / "original"))
manifest = json.loads(Path(__file__).with_name('original-source.json').read_bytes())
root = Path(tempfile.mkdtemp(prefix='infra-9221-w15-index-replay-', dir=legion / '.worktrees'))
print(f'Private replay: {root}', flush=True)
env = {
    key: value
    for key, value in os.environ.items()
    if not key.startswith('GIT_')
}
env.update(GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null', GIT_NO_LAZY_FETCH='1', GIT_INDEX_FILE=str(root / 'replay.index'))


def git(*args, check=True):
    completed = subprocess.run(['git', *args], cwd=root, env=env, text=True, capture_output=True, check=False)
    if check and completed.returncode:
        raise RuntimeError(f'git {args}: exit {completed.returncode}\n{completed.stdout}\n{completed.stderr}')
    return completed


def output(*args):
    return git(*args).stdout.strip()


def require_tree(expected):
    observed = output('write-tree')
    assert observed == expected, (expected, observed)


git('init', '-q')
(root / '.git/objects/info/alternates').write_text(f'{saved}/.git/objects\n{legion}/.git/objects\n')
base = manifest['trees']['main']
git('reset', '--hard', base)
require_tree(output('rev-parse', f'{base}^{{tree}}'))
assert output('diff-files', '--name-only') == ''
assembly = manifest['assembly']
negative = manifest['negativeOnly']
for name in [*assembly, negative]:
    source = manifest['patches'][name]
    patch = (patches / f'{name}.patch').read_bytes()
    assert len(patch) == source['bytes']
    assert hashlib.sha256(patch).hexdigest() == source['sha256']
print(f'Base {base}; five patch lengths and SHA-256 digests match', flush=True)
first = manifest['patches'][assembly[0]]
changed = output('diff', '--name-only', '--diff-filter=M', first['base'], first['tree'], '--', '*.ts').splitlines()
selected = next(path for path in changed if (root / path).is_file() and not (root / path).is_symlink())
file = root / selected
original_stat = file.stat()
os.utime(file, ns=(original_stat.st_atime_ns, original_stat.st_mtime_ns + 5_000_000_000))
assert output('rev-parse', f':{selected}') == output('hash-object', '--path', selected, selected)
first_patch = patches / f'{assembly[0]}.patch'
control = git('apply', '--index', '--check', str(first_patch), check=False)
print(f'Stale stat control: {selected}; unchanged blob; exit {control.returncode}\n{control.stderr}', flush=True)
assert control.returncode != 0 and f'{selected}: does not match index' in control.stderr

git('update-index', '--refresh')
assert output('diff-files', '--name-only') == ''
for name in [*assembly, negative]:
    patch = patches / f'{name}.patch'
    git('apply', '--index', str(patch))
    require_tree(manifest['patches'][name]['tree'])
    assert output('diff-files', '--name-only') == ''
    print(f'{name}: {output("write-tree")}', flush=True)

git('apply', '--index', '--reverse', str(patches / f'{negative}.patch'))
require_tree(manifest['trees']['corrected'])
print(f'Restored candidate: {output("write-tree")}', flush=True)
