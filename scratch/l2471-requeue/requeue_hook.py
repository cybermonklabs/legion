#!/usr/bin/env python3
# LINUX-2471 requeue rows (scratch, not product code): the UserPromptSubmit hook. It logs each call
# with the machine's monotonic clock, which the drivers share, and acts on a marker in the prompt:
#   RH_SLOWHOOK  sleeps RQ_SLOW_HOOK_SECONDS (default 4) the first time it sees that prompt, so an
#                interrupt lands inside Claude Code's prompt check; a later call for the same prompt
#                answers at once, so a frame Claude Code puts back is not stalled a second time.
#   RH_BLOCK     answers a block, so Claude Code drops the prompt.
import json
import os
import sys
import time

event = json.load(sys.stdin)
prompt = event.get('prompt') or ''
log = os.environ.get('RQ_HOOK_LOG') or os.path.join(os.environ['E6_DIR'], 'hooks.jsonl')


def record(phase, **fields):
    with open(log, 'a') as f:
        f.write(json.dumps(dict(phase=phase, mono=time.monotonic(), wall=time.time(), pid=os.getpid(), prompt=prompt[:300],
                                event=event.get('hook_event_name'), session=event.get('session_id'), **fields)) + '\n')


def seen_before():
    try:
        with open(log) as f:
            lines = f.read().splitlines()
    except FileNotFoundError:
        return False
    for line in lines:
        try:
            row = json.loads(line)
        except ValueError:
            continue
        if row.get('phase') == 'start' and row.get('prompt') == prompt[:300]:
            return True
    return False


again = seen_before()
record('start', again=again)
if 'RH_SLOWHOOK' in prompt and not again:
    time.sleep(float(os.environ.get('RQ_SLOW_HOOK_SECONDS', '4')))
if 'RH_BLOCK' in prompt:
    record('end', answer='block')
    print(json.dumps({'decision': 'block', 'reason': 'the requeue rig blocks this prompt'}))
else:
    record('end', answer='allow')
