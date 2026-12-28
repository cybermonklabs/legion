import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import uuid

source_dir = Path(__file__).resolve().parent
checkout = Path(subprocess.check_output(['git', 'rev-parse', '--show-toplevel'], text=True).strip())
root = Path(subprocess.check_output(['git', 'rev-parse', '--absolute-git-dir'], text=True).strip())
old_restore = Path(os.environ['RESTORE_PROOF_INPUT_DIR']).resolve()
old_reverse = Path(os.environ['REVERSE_PROOF_INPUT_DIR']).resolve()
prior = json.loads((old_restore / 'command.json').read_text())
reverse = json.loads((old_reverse / 'trees.json').read_text())
base = prior[prior.index('--ref') + 1]
assert reverse['base'] == base
assert len(sys.argv) == 2
prepared = Path(tempfile.mkdtemp(prefix='proof-restore-followup-', dir=root))
print(prepared, flush=True)


def git(*args, env=None, source=None):
    return subprocess.run(['git', *args], cwd=checkout, env=env, input=source,
                          stdout=subprocess.PIPE, check=True).stdout


def apply_patch(name, onto, patch):
    env = os.environ | {'GIT_INDEX_FILE': str(prepared / (name + '.index'))}
    git('read-tree', onto, env=env)
    git('apply', '--cached', '--3way', '--whitespace=error', env=env, source=patch)
    assert not git('ls-files', '--unmerged', env=env)
    git('diff', '--cached', '--check', base, env=env)
    return git('write-tree', env=env).decode().strip()


def diff(start, finish):
    return git('diff', '--no-ext-diff', '--binary', '--full-index', start, finish)


def upload(name, tree):
    patch = prepared / name
    data = diff(base, tree)
    digest = hashlib.sha256(data).hexdigest()
    patch.write_bytes(data)
    prefix = os.environ['PROOF_INPUT_PREFIX'].strip('/')
    key = f'{prefix}/{uuid.uuid4().hex}/{name}'
    uri = f'gs://{os.environ["PROOF_BUILD_BUCKET"]}/in/{key}'
    subprocess.run(['gcloud', 'storage', 'cp', '--if-generation-match=0', str(patch), uri], check=True)
    generation = subprocess.check_output(['gcloud', 'storage', 'objects', 'describe', uri,
                                          '--format=value(generation)'], text=True).strip()
    assert generation.isdecimal()
    assert hashlib.sha256(subprocess.check_output(['gcloud', 'storage', 'cat', f'{uri}#{generation}'])).hexdigest() == digest
    return f'{name}={key}#{generation}@{digest}'


staged = git('write-tree').decode().strip()
assert staged == sys.argv[1]
restore = apply_patch('restore', base, diff('HEAD', staged))
reverse_patch = (old_reverse / 'reverse.patch').read_bytes()
assert hashlib.sha256(reverse_patch).hexdigest() == reverse['reverse_pin'].split('@')[-1]
composition = apply_patch('composition', restore, reverse_patch)
restore_pin, composition_pin = upload('restore.patch', restore), upload('composition.patch', composition)
check_bep, = (arg for arg in prior if arg.startswith('check-bep.py='))
shell = prior[-1].split('apply_proof restore', 1)[0]
shell, n = re.subn(r'^restore_tree=[0-9a-f]{40}$', f'restore_tree={restore}', shell, flags=re.M)
assert n == 1
shell, n = re.subn(r'^composition_tree=[0-9a-f]{40}$', f'composition_tree={composition}', shell, flags=re.M)
assert n == 1
shell += 'apply_proof restore "$restore_tree"\n' + (source_dir / 'restore-review-controls.sh').read_text() + '\n'
restore_targets = ('//packages/envoy/scripts:corpus_copy_test', '//scripts/search-measure:unittest_copy_test',
                   '//scripts/search-measure:unittest_judge_test', '//scripts/search-measure:unittest_measure_test')
for name, tree in [('restore', 'restore_tree'), ('composition', 'composition_tree')]:
    if name == 'composition':
        shell += f'apply_proof {name} "${tree}"\n'
    targets = ' '.join(restore_targets)
    shell += (f'run_bazel test --config=ci --nocache_test_results --jobs=4 --test_output=errors '
              f'--build_event_json_file="$proof/{name}.bep" --nobuild_event_json_file_path_conversion {targets}\n'
              f'python3 -B "$RT_INPUTS/check-bep.py" "$proof/{name}.bep" {targets}\n'
              'git diff-files --quiet\n'
              f'printf "PROOF_{name.upper()} %s\\n" "${tree}"\n')
command = prior[:prior.index('--input')] + ['--input', restore_pin, '--input', composition_pin,
                                           '--input', check_bep, '--sh', shell]
command[command.index('--out') + 1] = str(prepared / 'proof.log')
(prepared / 'command.json').write_text(json.dumps(command, indent=2) + '\n')
(prepared / 'dry-command.json').write_text(json.dumps(command[:-2] + ['--dry-run', *command[-2:]], indent=2) + '\n')
receipt = {'base': base, 'staged': staged, 'restore': restore, 'reverse': reverse['reverse'],
           'composition': composition, 'restore_pin': restore_pin, 'composition_pin': composition_pin}
(prepared / 'trees.json').write_text(json.dumps(receipt, indent=2) + '\n')
print(json.dumps(receipt, indent=2), flush=True)
