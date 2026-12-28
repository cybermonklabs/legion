from pathlib import Path
import os
import re
import subprocess
import tempfile

MAIN = '7c29a8211264f074d26696e7b12e3a79ab7ef2c5'
WEBKIT = '6bc2dacbd4627300762cb4652dcaf1e9e4d6a370'
BROWSER = 'bazel/chromium.bzl'
BUILD = 'packages/dispatch/BUILD.bazel'
SPEC = 'packages/dispatch/e2e/webkit-media-runtime.stub.e2e.ts'
STABLE = Path(os.environ['LEGION_VIEWER_WORKDIR'])


def git(*args, text=None, index=None):
    env = os.environ.copy()
    env.pop('GIT_INDEX_FILE', None)
    if index is not None:
        env['GIT_INDEX_FILE'] = str(index)
    result = subprocess.run(['git', *args], input=text, text=True, env=env, check=True, stdout=subprocess.PIPE)
    return result.stdout


def replace_once(source, old, new):
    if source.count(old) != 1:
        raise ValueError(f'Expected one occurrence of {old!r}')
    return source.replace(old, new, 1)


merge = subprocess.run(['git', 'merge-tree', '--write-tree', '--name-only', MAIN, WEBKIT], text=True, capture_output=True, check=False)
lines = merge.stdout.splitlines()
if merge.returncode != 1 or lines[1:3] != [BROWSER, '']:
    raise ValueError(f'Unexpected merge result: {merge.returncode} {merge.stdout} {merge.stderr}')
base_tree = lines[0]
marked = git('show', f'{base_tree}:{BROWSER}')
conflict = re.compile(rf'^<<<<<<< {MAIN}\n(.*?)^=======\n(.*?)^>>>>>>> {WEBKIT}\n', re.MULTILINE | re.DOTALL)
conflicts = list(conflict.finditer(marked))
if len(conflicts) != 2:
    raise ValueError(f'Expected two browser-runtime conflicts, found {len(conflicts)}')
font_data = replace_once(conflicts[0][2], 'runtime/usr/share/fonts/**/*.ttf', '{fonts}/**/*.ttf')
format_args = replace_once(conflicts[1][2], '        included = json.encode(included),',
                           '        included = json.encode(included),\n        fonts = fonts,')
resolved = marked[:conflicts[0].start()] + font_data + marked[conflicts[0].end():conflicts[1].start()] + format_args + marked[conflicts[1].end():]
if re.search(r'^(<<<<<<<|=======|>>>>>>>)', resolved, re.MULTILINE):
    raise ValueError('Unresolved browser-runtime marker')

build = replace_once(git('show', f'{base_tree}:{BUILD}'),
                     '    "stub-webkit": [_STUB_ENGINE_SPEC, "e2e/webkit-media-runtime.stub.e2e.ts"],',
                     '    "stub-webkit": [\n        _STUB_ENGINE_SPEC,\n        "e2e/webkit-media-runtime.stub.e2e.ts",\n    ],')
spec = replace_once(git('show', f'{base_tree}:{SPEC}'), '@stack stub:', '@stack stub')

with tempfile.TemporaryDirectory(prefix='viewer-webkit-index-', dir=os.environ.get('TMPDIR')) as scratch:
    index = Path(scratch) / 'index'
    git('read-tree', base_tree, index=index)
    for path, source in {BROWSER: resolved, BUILD: build, SPEC: spec}.items():
        blob = git('hash-object', '-w', '--stdin', text=source).strip()
        git('update-index', '--add', '--cacheinfo', f'100644,{blob},{path}', index=index)
    tree = git('write-tree', index=index).strip()

candidate = git('commit-tree', tree, '-p', MAIN, '-p', WEBKIT,
                '-m', 'test(dispatch): qualify WebKit audio on current main').strip()
print(f'WEBKIT_REVIEW_MAIN={MAIN} PREVIOUS={WEBKIT} CANDIDATE={candidate} TREE={tree}')
print(git('diff', '--stat', MAIN, candidate), end='')
(STABLE / 'webkit-review-current-main.patch').write_text(git('diff', '--binary', MAIN, candidate))
(STABLE / 'webkit-review-candidate.txt').write_text(candidate + '\n' + tree + '\n')
