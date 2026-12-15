#!/usr/bin/env python3
# Offsets, in both pinned Claude Code binaries, of the code that decides what a second stdin line
# with an already-used uuid does after a cancel_async_message. Each match is past byte 200,000,000
# (the readable source copy). Writes rehand_offsets.json beside this file with a +-200-byte
# excerpt range and its SHA-256 per match, and prints one line per topic.
import hashlib
import json
import pathlib
import re

BIN = '/legion/scratch/tmp/l2471-e6.crbf/tools/claude-'
W = rb'[$\w]+'
QUERIES = {
    # cancel_async_message: removal, then on a miss forgoRequeue and markCancelPending
    'cancel-function': rb'\{targetUuid:' + W + rb',sender:' + W + rb',messageQueue:' + W + rb',prewaitLatch:' + W + rb',io:' + W + rb'\}\)\{let ' + W + rb'=' + W + rb'\.isFoldInFlight\(',
    'cancel-miss-forgo-mark': rb'if\(' + W + rb'\.length===0&&' + W + rb'==="host"\)' + W + rb'\.forgoRequeue\(' + W + rb'\);let ' + W + rb'=!1;if\(' + W + rb'\.length===0&&!' + W + rb'\)switch\(' + W + rb'\)\{case"host":' + W + rb'\.markCancelPending\(' + W + rb'\);break;',
    # the message queue's cancel-pending set and its three accessors
    'pending-set-decl': rb'=new Set,' + W + rb'=new Set,Se=256;',
    'mark-cancel-pending': rb'function ' + W + rb'\(' + W + rb',' + W + rb'\)\{if\(' + W + rb'\.delete\(' + W + rb'\)\)' + W + rb'\.add\(' + W + rb'\);else\{if\(' + W + rb'\?\.terminalEmitted!==!0&&' + W + rb'\.size>=Se\)',
    'consume-cancel-pending': rb'\}function ' + W + rb'\(' + W + rb'\)\{return ' + W + rb'\.delete\(' + W + rb'\)\}function ' + W + rb'\(' + W + rb'\)\{return ' + W + rb'\.delete\(' + W + rb'\)\}function ' + W + rb'\(' + W + rb'\)\{return ' + W + rb'\.has\(' + W + rb'\)\}let ' + W + rb'=new Set;function',
    'forgo-requeue': rb'function ' + W + rb'\(' + W + rb'\)\{if\(' + W + rb'\?\.uuid===' + W + rb'\)' + W + rb'\.withinMs=void 0;for\(let ' + W + rb' of ' + W + rb'\)if\(' + W + rb'\.uuid===' + W + rb'\)delete ' + W + rb'\.requeueIfInterruptedWithinMs\}',
    'requeue-taken-reads-withinMs': rb'function ' + W + rb'\(\)\{let ' + W + rb'=' + W + rb';if\(' + W + rb'=void 0,' + W + rb'\?\.uuid===void 0\|\|' + W + rb'\.withinMs===void 0',
    'queue-exports': rb'forgoRequeue:' + W + rb',requeueTaken:',
    # the drop at dequeue consumes (deletes) the mark it used
    'drop-at-dequeue': rb'let ' + W + rb'=' + W + rb'\.filter\(\(' + W + rb'\)=>' + W + rb'\.uuid!==void 0&&this\.messageQueue\.consumeCancelPending\(' + W + rb'\.uuid\)\);if\(' + W + rb'\.length>0\)\{this\.revokeCodeliveredFollowups\(',
    'finish-consumes-and-tracks': rb'finish\(' + W + rb',' + W + rb'\)\{this\.forget\(' + W + rb'\),this\.receivedMessageUuids\.track\(' + W + rb'\),this\.messageQueue\.consumeCancelPending\(',
    # the per-process set of received user-line uuids
    'received-set-class': rb'var ' + W + rb'=1e4;class ' + W + rb'\{uuids=new Set;order=\[\];has\(' + W + rb'\)\{return this\.uuids\.has\(' + W + rb'\)\}track\(',
    # intake of each stdin user line
    'stdin-loop': rb'for await\(let ' + W + rb' of ' + W + rb'\)\{if\(' + W + rb'&&!' + W + rb'&&' + W + rb'\.type!=="user"&&!' + W + rb'\(\)\)' + W + rb'\(\);',
    'stdin-user-calls-skipDuplicate': rb'=' + W + rb'\.skipDuplicate\(' + W + rb'\.uuid,\(\)=>\{if\(' + W + rb'\.replayUserMessages\)\{t\(`Sending acknowledgment for duplicate user message: ',
    'stdin-skipped-line-continue': rb'\)\.then\(\(' + W + rb'\)=>\{if\(' + W + rb'\)' + W + rb'\?\.\(\)\}\)\.catch\(l\);else ' + W + rb'\?\.\(\),' + W + rb'\?\.\(\);if\(' + W + rb'\)continue\}',
    'skipDuplicate-start': rb'async skipDuplicate\(' + W + rb',' + W + rb',' + W + rb'\)\{let ' + W + rb'=this\.transcriptForFrame\(\)',
    'skipDuplicate-runtime-dup': rb'=await ' + W + rb'\.persisted\(' + W + rb'\),' + W + rb'=this\.receivedMessageUuids\.has\(' + W + rb'\),',
    'skipDuplicate-skip-branch': rb'\}else if\(' + W + rb'\|\|' + W + rb'\)\{let ' + W + rb'=' + W + rb'&&\(this\.drain\.pendingDispatchUuids\.includes\(',
    'skipDuplicate-skipped-event': rb'"cli_user_message_dedup_skipped",\{exists_in_session:' + W + rb',runtime_dup:' + W,
    'skipDuplicate-ack-call': rb't\(`Skipping duplicate user message: \$\{' + W + rb'\}`\),!' + W + rb'&&!' + W + rb'&&!this\.declinedRedeliveries\.takeCancelledLine\(' + W + rb'\)\)' + W + rb'\(\);',
    'skipDuplicate-tracks-new': rb'return this\.receivedMessageUuids\.track\(' + W + rb'\),!1\}askWhetherTakenInAtAPrompt',
    # schema text
    'schema-cancel-result': rb'cancelled=false means the message was not in the queue \(already dequeued or never enqueued\)',
    'schema-lifecycle-cancelled': rb'caught by a pending cancel just before dispatch',
}

out = {}
for version in ['2.1.310', '2.1.311']:
    data = pathlib.Path(BIN + version).read_bytes()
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
pathlib.Path(__file__).with_name('rehand_offsets.json').write_text(json.dumps(out, indent=2) + '\n')
for topic in QUERIES:
    a = [m['offset'] for m in out['2.1.310']['matches'][topic]]
    b = [m['offset'] for m in out['2.1.311']['matches'][topic]]
    print('%-34s 310:%s 311:%s' % (topic, a, b))
