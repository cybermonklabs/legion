import os
from pathlib import Path
import subprocess

root = Path.cwd()
import json
assert subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip() == json.loads(Path('/work/in/run-plan.json').read_text())['a']['commit']
assert os.environ['LEGION_TEST_PG_DSN']
migrations = root / 'packages/envoy/internal/dispatch/store/migrations'
reply = migrations / '20261226074650_user_threads_muted.up.sql'
agent = migrations / '20261226074705_user_agent_thread_dismissed_muted.up.sql'
out = Path('/work/thread-mute-server/controls')
out.mkdir(exist_ok=True)


def probe(label, path, old, new, test, marker):
    original = path.read_text()
    assert original.count(old) == 1, f'{label}: replacement target count is not one'
    try:
        path.write_text(original.replace(old, new))
        result = subprocess.run(['go', '-C', 'packages/envoy', 'test', './internal/dispatch/api', '-count=1', '-v', '-run', f'^{test}$'], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        (out / f'{label}.log').write_text(result.stdout)
        assert result.returncode == 1, f'{label}: expected test failure but exit was {result.returncode}'
        assert f'--- FAIL: {test}' in result.stdout and marker in result.stdout, f'{label}: test did not reach the expected failure: {marker}'
        print(f'MUTANT CAUGHT {label} {test}', flush=True)
    finally:
        path.write_text(original)


stays = 'TestMuteKeepsEachKindOfThreadOutWhileSomebodyElseWrites'
probe('reply-arrival-clears-mute', reply, 'dismissed_at = case when muted then dismissed_at end,\n        read_through = case when muted then greatest(read_through, p_at) else read_through end,', 'dismissed_at = null,', stays, 'round 1: no Dismissed row for')
probe('agent-arrival-deletes-mute', agent, 'delete from user_agent_thread_dismissed where message_id = v_root and not muted;', 'delete from user_agent_thread_dismissed where message_id = v_root;', stays, 'round 1: no Dismissed row for')
probe('restore-retains-reply-mute', reply, '''create trigger user_threads_keep_mute before update of dismissed_at, muted on user_threads
  for each row when (old.muted or new.muted)
  execute function user_threads_keep_mute();''', '', 'TestMoveToInboxEndsMuteThroughEitherMarksAPI', 'v2 restore: 200')
subprocess.run(['git', 'diff', '--exit-code', '--', str(reply), str(agent)], check=True)
