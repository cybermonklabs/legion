import argparse
from pathlib import Path
import re

modes = ('listener-send', 'listener-publish', 'dispatch-agent-mention', 'dispatch-agent-reply', 'agent-task')
parser = argparse.ArgumentParser()
parser.add_argument('mode', choices=modes)
parser.add_argument('evidence', type=Path)
args = parser.parse_args()
mode = re.escape(args.mode)


def read(name):
    path = args.evidence / name
    if not path.is_file() or path.stat().st_size == 0:
        raise SystemExit(f'UNKNOWN: no {name} in {args.evidence}')
    return path.read_text(errors='replace')


def require(pattern, text, evidence):
    if len(re.findall(pattern, text, re.M)) != 1:
        raise SystemExit(f'UNKNOWN: {args.mode} did not record one {evidence}')


proof = read('proof.log')
transcript = read('transcript.log')
require(r'^--- FAIL: TestControllerInboundLive \(', proof, 'failed live driver')
require(r'^        --- FAIL: TestControllerInboundLive/keep-addressed-contact/' + mode + r' \(',
        proof, 'failure of the named route')
require(r'\baddressed refusal witnessed ' + mode +
        r' in holder \S+: zero inbox envelopes, zero transcript inputs, zero model requests; seven other inputs started one turn each$',
        proof, 'same-holder route delta')
require(r'^   the driver exited 1$', transcript, 'driver exit 1')
require(r'^ok teardown \(', transcript, 'teardown completion')
if args.mode.startswith('listener-') or args.mode == 'agent-task':
    require(r'\bfrom the bound agent returned 403: [^\n]+\bTask E restored refusal ' + mode + r'\b[^\n]*$',
            proof, 'HTTP 403 for the bound sender')
else:
    activation = 'Task E restored refusal ' + args.mode
    if activation not in read('dispatch.log'):
        raise SystemExit(f'UNKNOWN: no Dispatch activation receipt for {args.mode}')
print(f'{args.mode}: restored refusal fired, seven other messages started turns, driver exit 1 and teardown complete')
