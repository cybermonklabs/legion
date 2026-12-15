#!/usr/bin/env python3
# Offsets, in both pinned Claude Code binaries, of the code that decides whether a frame cut at its
# prompt check, or dropped by a UserPromptSubmit hook, goes back on the queue. Each match is past
# byte 200,000,000 (the readable source copy). requeue_offsets.py <dir holding claude-2.1.310 and
# claude-2.1.311> writes requeue_offsets.json beside this file with a +-200-byte excerpt range and
# its SHA-256 per match, and prints one line per topic.
import hashlib
import json
import pathlib
import re
import sys

W = rb'[$\w]+'
QUERIES = {
    # the stdin interrupt: send_now goes to the send-now path, anything else to the plain stop
    'interrupt-dispatch': rb'else if\(' + W + rb'\.request\.subtype==="interrupt"\)' + W + rb'\(' + W + rb',' + W + rb'\.request\);',
    'send-now-predicate': rb'return ' + W + rb'\.send_now===!0&&' + W + rb'\.cancel_queued!==!0\}',
    'send-now-cut': W + rb'\.sendNowCutTurn=!0,' + W + rb'\.abort\(' + W + rb'\("remote-cancel"\)\),' + W + rb'\(\{cancelQueued:!1,',
    'plain-stop-aborts-remote-cancel': rb'if\(' + W + rb'\(\),' + W + rb'\.abortController\)\{if\(!' + W + rb'\.lateBind\)' + W + rb'\(\);return ' + W + rb'\.abortController\.abort\(' + W + rb'\("remote-cancel"\)\)',
    'plain-stop-then-requeueTaken': rb'let ' + W + rb'=' + W + rb'\(\{drain:' + W + rb',prewaitLatch:' + W + rb',aim:' + W + rb',cancelQueued:' + W + rb'\.cancel_queued===!0,lateBind:' + W + rb'\}\);(?:if\()?' + W + rb'\(\{cancelQueued:',
    # a remote-cancel abort of the turn marks the stop as having reached it, unless send-now cut it
    'remote-cancel-marks-stop-reached': rb'if\(this\.drain\.abortController===' + W + rb'&&' + W + rb'\(' + W + rb'\)==="remote-cancel"&&!\(this\.drain\.sendNowCutTurn&&!' + W + rb'\.signal\.aborted\)\)this\.drain\.stopReachedTurn=!0',
    # the prompt check cut: the flag, the put-back call, and the result it withholds when it put any back
    'prompt-check-flag': rb'onPromptCheckInterrupted:\(\)=>\{' + W + rb'=!0\}',
    'put-back-call': W + rb'&&this\.drain\.abortController\)' + W + rb'=' + W + rb'\(\{batch:' + W + rb',turnSignal:this\.drain\.abortController\.signal,isStopped:this\.drain\.stopReachedTurn,isSentNow:this\.drain\.sendNowCutTurn,',
    'put-back-only-unstopped': rb'\(\{batch:' + W + rb',turnSignal:' + W + rb',isStopped:' + W + rb',isSentNow:' + W + rb',conversation:' + W + rb',messageQueue:' + W + rb'\}\)\{let ' + W + rb'=new Set,' + W + rb'=0;if\(!\(!' + W + rb'&&\(' + W + rb'\|\|' + W + rb'\(' + W + rb'\.reason\)==="interrupt"\)\)\)return',
    'put-back-log': rb'\[headless\] a prompt check cut for a message to run: ',
    'put-back-withholds-result': rb'let ' + W + rb'=' + W + rb'\.count>0;if\(!' + W + rb'\)' + W + rb'=' + W + rb';',
    'put-back-skips-onResult': rb'=' + W + rb'\?void 0:this\.onResult\(' + W + rb',' + W + rb'\)',
    'prompt-check-result': rb'errors:\["prompt_check: the turn was stopped before its prompt was checked"\]',
    # a cut prompt's uuid goes on the turn's interruption marker row as droppedPromptUuids
    'cut-prompt-marked-dropped': rb'let ' + W + rb'=' + W + rb'\.findLast\(' + W + rb'\);if\(' + W + rb'\.size>0&&' + W + rb'\?\.type==="user"\)' + W + rb'\.droppedPromptUuids=\[\.\.\.' + W + rb'\]',
    # requeueTaken: only a command consumed absorbed_mid_turn becomes the candidate, and only with
    # the SDK field requeue_if_interrupted_within_ms does it carry withinMs
    'requeue-candidate-absorbed-only': rb'\.reason==="absorbed_mid_turn"\)for\(let ' + W + rb' of ' + W + rb'\)\{if\(' + W + rb'\.mode!=="prompt"',
    'requeueTaken-needs-withinMs': rb'function ' + W + rb'\(\)\{let ' + W + rb'=' + W + rb';if\(' + W + rb'=void 0,' + W + rb'\?\.uuid===void 0\|\|' + W + rb'\.withinMs===void 0',
    'requeue-field-from-stdin': rb'\(' + W + rb'\.requeue_if_interrupted_within_ms\):void 0;return',
    'schema-requeue-field': rb'Asks the CLI to put this prompt back in its queue, instead of losing it, when an interrupt crosses with a running turn taking the prompt in',
    # the hook's drop of a screened command
    'hook-drop-remove': rb'if\("dropped"in ' + W + rb'\)return ' + W + rb'\(\[' + W + rb'\],\{reason:"dropped_by_hook"\}\),!0;',
}

root = pathlib.Path(sys.argv[1])
out = {}
for version in ['2.1.310', '2.1.311']:
    data = (root / ('claude-' + version)).read_bytes()
    out[version] = {'sha256': hashlib.sha256(data).hexdigest(), 'matches': {}}
    for topic, pattern in QUERIES.items():
        found = []
        for m in re.finditer(pattern, data):
            if m.start() < 200_000_000:
                continue
            lo, hi = m.start() - 200, m.end() + 200
            found.append({'offset': m.start(), 'excerpt_range': [lo, hi], 'excerpt_sha256': hashlib.sha256(data[lo:hi]).hexdigest(),
                          'match': data[m.start():m.end()].decode('utf-8', 'replace')})
        out[version]['matches'][topic] = found
pathlib.Path(__file__).with_name('requeue_offsets.json').write_text(json.dumps(out, indent=2) + '\n')
for topic in QUERIES:
    a = [m['offset'] for m in out['2.1.310']['matches'][topic]]
    b = [m['offset'] for m in out['2.1.311']['matches'][topic]]
    print('%-34s 310:%s 311:%s' % (topic, a, b))
