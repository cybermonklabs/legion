#!/usr/bin/env python3
# Hook witness for the E6 runs: each call records its input and returns a context string unique to
# that call, so a model request shows whether each hook output survived a restart, and how often.
import json, os, sys, time, uuid
event = json.load(sys.stdin)
name = event.get('hook_event_name', 'unknown')
marker = 'E6_HOOK_%s_%s_%s' % (name, event.get('source') or 'prompt', uuid.uuid4().hex[:12])
with open(os.path.join(os.environ['E6_DIR'], 'hooks.jsonl'), 'a') as f:
    f.write(json.dumps({'wall': time.time(), 'marker': marker, 'input': event}) + '\n')
print(json.dumps({'hookSpecificOutput': {'hookEventName': name, 'additionalContext': marker}}))
