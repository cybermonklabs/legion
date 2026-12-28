import os
from difflib import unified_diff
from pathlib import Path
import subprocess
import sys

ROOT = Path(os.environ['W17_REPO'])
TREE = sys.argv[1] if len(sys.argv) > 1 else '9bb921ef08f21dade2e826e17cb938e5f884e8f6'
assert len(TREE) == 40 and all(c in '0123456789abcdef' for c in TREE)
OUT = Path(__file__).with_suffix(f'.{TREE[:8]}.patch') if len(sys.argv) > 1 else Path(__file__).with_suffix('.patch')


def repair(path, edits):
    original = subprocess.check_output(['git', 'show', f'{TREE}:{path}'], text=True, cwd=ROOT)
    changed = original
    for before, after in edits:
        assert changed.count(before) == 1, (path, before)
        changed = changed.replace(before, after)
    return ''.join(unified_diff(
        original.splitlines(keepends=True), changed.splitlines(keepends=True),
        fromfile=f'a/{path}', tofile=f'b/{path}',
    ))


browser = repair('packages/dispatch/e2e/children-rows.e2e.ts', [(
    '''      await sql(
        "update projects set owner = 'alice', visibility = 'private' where key = 'VAULT' returning key"
      )''',
    '''      await sql(`
        with hidden as (
          update projects set owner = 'alice', visibility = 'private'
          where key = 'VAULT' returning key
        )
        select key from hidden
      `)''',
)])

api = repair('packages/envoy/internal/dispatch/api/event_parent_visibility_test.go', [
    ('readThroughMarker := func(t *testing.T, client *socketClient) []feedEvent {',
     'readThroughMarker := func(t *testing.T, client *socketClient) ([]feedEvent, []LiveEventFrame) {'),
    ('\t\tvar leaked []feedEvent\n\t\tfor _, want := range allowedEvents {',
     '\t\tvar leaked []feedEvent\n\t\tvar visible []LiveEventFrame\n\t\tfor _, want := range allowedEvents {'),
    ('\t\t\t\trequireChild(t, want.Type, event.Payload, allowed)\n\t\t\t\tbreak',
     '\t\t\t\trequireChild(t, want.Type, event.Payload, allowed)\n\t\t\t\tvisible = append(visible, frame)\n\t\t\t\tbreak'),
    ('\t\treturn leaked\n\t}\n\trequireHidden', '\t\treturn leaked, visible\n\t}\n\trequireHidden'),
    ('liveLeak := readThroughMarker(t, live)', 'liveLeak, visibleFrames := readThroughMarker(t, live)'),
    ('\t\trequireHidden(t, readThroughMarker(t, client))',
     '\t\treplayLeak, _ := readThroughMarker(t, client)\n\t\trequireHidden(t, replayLeak)'),
    ('\t\tvisibleFrames := append([]queuedLiveEvent(nil), frames[len(kinds):]...)\n', ''),
    ('frames[i+len(kinds)].wire, visibleFrames[i].wire;', 'frames[i+len(kinds)].wire, visibleFrames[i];'),
])

with OUT.open('x') as handle:
    handle.write(browser + api)
