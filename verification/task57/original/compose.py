from pathlib import Path
import os
import subprocess

root = Path('/work/src/legion/ReminderView')
proof = root / 'proof'
main = 'd35464678be344a105d69a5cf625af175ad43b3f'
accepted = '709e452eadc3dc77f12219d859285237cb2ccfe9'
startup = 'ec4bbb447ac4f8d652dbbfa481db45644e930e8a'

def git(*args, data=None, env=None):
    return subprocess.check_output(['git', '-C', str(root), *args], input=data, env=env).decode().strip()

time = git('show', '-s', '--format=%cI', main)
env = dict(os.environ, GIT_AUTHOR_DATE=time, GIT_COMMITTER_DATE=time,
           GIT_AUTHOR_NAME='Dispatch private verification', GIT_AUTHOR_EMAIL='verify@localhost',
           GIT_COMMITTER_NAME='Dispatch private verification', GIT_COMMITTER_EMAIL='verify@localhost')
def commit(tree, parents, message):
    return git('commit-tree', tree, *sum((['-p', p] for p in parents), []), '-m', message, env=env)

main_task_tree = git('merge-tree', '--write-tree', main, accepted).splitlines()[0]
main_task = commit(main_task_tree, [main, accepted], 'Private current-main integration of accepted task 57')
startup_tree = git('merge-tree', '--write-tree', main_task, startup).splitlines()[0]
integrated = commit(startup_tree, [main_task, startup], 'Private task 57 integration with approved startup correction')

file = 'packages/dispatch/BUILD.bazel'
source = git('show', f'{integrated}:{file}') + '\n'
anchor = '    name = "count_filters_reads",'
start = source.index(anchor)
end = source.index('    visibility = ["//packages/envoy/scripts:__pkg__"],', start)
block = source[start:end]
assert block.count('    ),\n') == 1
replacement = block.replace('    ),\n', '    ) + ["//packages/design:contrast_inputs"],\n')
updated = source[:start] + replacement + source[end:]
blob = git('hash-object', '-w', '--stdin', data=updated.encode())
index_env = dict(os.environ, GIT_INDEX_FILE=str(proof / 'integration.index'))
git('read-tree', integrated, env=index_env)
git('update-index', '--cacheinfo', f'100644,{blob},{file}', env=index_env)
final_tree = git('write-tree', env=index_env)
final = commit(final_tree, [integrated], 'Private task 57 qualification with existing Design runfile correction')
git('update-ref', 'refs/heads/private/reminder-current', final)
(proof / 'candidate-ref').write_text(final + '\n')
(proof / 'candidate-tree').write_text(final_tree + '\n')
print(f'main {main}\naccepted {accepted}\nstartup {startup}\nmain_task {main_task} tree {main_task_tree}\ncandidate {final} tree {final_tree}')
print(git('diff', '--stat', main, final))
print(git('diff', startup_tree, final_tree, '--', file))
with (proof / 'integration.patch').open('wb') as output:
    subprocess.run(['git', '-C', str(root), 'diff', '--binary', main, final], check=True, stdout=output)
print(git('diff', '--exit-code', main, final, '--', '.bazelversion', '.github/ci-tools.yaml', '.bazelrc', 'packages/dispatch/web/route-budgets.json', 'packages/dispatch/web/scripts/bundle-budget.ts'))
