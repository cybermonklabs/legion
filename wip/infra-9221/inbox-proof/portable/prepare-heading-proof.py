import os
from pathlib import Path
import subprocess
import tempfile

work = Path(__file__).resolve().parent
repo = Path(os.environ["W19_SOURCE_ROOT"])
base = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
pre_control = 'ff3bd5a622af8b8357c63e0cf4021787dc7d62e9'
visible = '62a4b9c86dfc0e1fede3b28c6b14c046c5af5dd5'
spec = 'packages/dispatch/e2e/inbox-threads.e2e.ts'


def git(*args, data=None, env=None):
    return subprocess.check_output(['git', *args], input=data, env=env, cwd=repo)


def replace(text, before, after):
    assert text.count(before) == 1, before
    return text.replace(before, after)


with tempfile.TemporaryDirectory(prefix='heading-proof-', dir=work) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'))
    git('read-tree', visible, env=env)
    text = git('show', f':{spec}', env=env).decode()
    text = replace(text, '''    const owner = pane.getByRole("link", { name: `${issue.key} Replay budget`, exact: true });
    await expect(owner, `visible issue heading at ${width} px`).toBeVisible();
    const head = owner.locator("xpath=ancestor::header[1]");''', '''    const head = pane
      .locator("header")
      .filter({ has: listTrigger(page, `Priority of ${issue.key}`) });
    const owner = head.getByRole("link", { name: `${issue.key} Replay budget`, exact: true });
    await expect(owner, `visible issue heading at ${width} px`).toBeVisible();''')
    blob = git('hash-object', '-w', '--stdin', data=text.encode()).decode().strip()
    git('update-index', '--cacheinfo', f'100644,{blob},{spec}', env=env)
    tree = git('write-tree', env=env).decode().strip()
    git('diff', '--cached', '--check', base, env=env)
    (work / 'heading-proof.patch').write_bytes(git('diff', '--binary', '--cached', base, env=env))
    (work / 'heading-proof-test.patch').write_bytes(git('diff', '--binary', '--cached', pre_control, '--', spec, env=env))
    (work / 'heading-proof.tree').write_text(tree + '\n')
    print(tree)
    print(git('diff', '--cached', '--stat', visible, env=env).decode(), end='')

browser = (work / 'check-heading-visible.sh').read_text().replace('heading-visible', 'heading-proof')
browser = replace(browser, 'browser chromium chromium || phase=1\nbrowser iphone iphone || phase=1\nfor row in chromium:11 iphone:3; do', '''case_name='an issue thread.s expanded Inbox header can change its issue priority'
browser chromium chromium -g "$case_name" || phase=1
browser iphone iphone -g "$case_name" || phase=1
for row in chromium:1 iphone:1; do''')
trailer = browser.index('(cd packages/dispatch && bun x --no-install tsc')
browser = browser[:trailer] + '''if ! git diff --exit-code --stat; then phase=1; fi
[[ $(git write-tree) == "$final_tree" ]]
cat "$out/verdict"
exit "$phase"
'''
(work / 'check-heading-proof.sh').write_text(browser)
launcher = (work / 'run-heading-visible.sh').read_text().replace('heading-visible', 'heading-proof').replace('W19_HEADING_VISIBLE_INPUT', 'W19_HEADING_PROOF_INPUT')
(work / 'run-heading-proof.sh').write_text(launcher)

metadata = (work / 'check-heading-metadata.sh').read_text().replace('heading-visible', 'heading-proof')
metadata = replace(metadata, 'out=/work/heading-metadata-results', 'out=${1:?}')
metadata = replace(metadata, '--output_user_root=/work/w19-bazel', '--output_user_root="$stage/bazel-output"')
(work / 'check-heading-proof-gazelle.sh').write_text(metadata)
launcher = (work / 'run-heading-metadata.sh').read_text().replace('heading-metadata', 'heading-proof-gazelle').replace('heading-visible', 'heading-proof')
launcher = replace(launcher, 'bash "$file"\'', 'bash "$file" /work/heading-proof-gazelle-results\'')
(work / 'run-heading-proof-gazelle.sh').write_text(launcher)
