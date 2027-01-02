"""Lay the INFRA-204 acceptance overlay over a Dispatch tree (scripts/e2e/docs/answer-orders.md).

usage: python3 -I apply_overlay.py ROOT

It copies the *.go.txt files beside this script into ROOT's conversations package as *.go, and routes
seven calls of that package through the hooks in answer_gate_hook.go. Each edit names the exact text it
replaces and must find it exactly once, so a tree whose code moved fails here, before any build,
and says which anchor moved. It writes ROOT/answer-orders-overlay.json with what it changed.
The untagged build of the overlaid tree behaves like the tree it came from.
"""
import json
import shutil
import sys
from pathlib import Path

PACKAGE = Path('packages/envoy/internal/dispatch/api/conversations')


def gate_call(route, target):
    return (
        '\tif answerGate != nil {\n'
        f'\t\tgw, gr, done, stop := answerGate(w, r, answerGateRequest{{Route: listenerwire.{route}, Origin: r.PathValue("id"), '
        f'Target: {target}, Attempt: input.Attempt, Caller: caller, Actor: actor, Answer: input.AnswerRequest, Body: input.Body}})\n'
        '\t\tif stop {\n\t\t\treturn\n\t\t}\n'
        '\t\tw, r = gw, gr\n'
        '\t\tif done != nil {\n\t\t\tdefer done()\n\t\t}\n'
        '\t}\n'
    )


MESSAGE_PRECHECK = ('\tif s.precheckAnswer(w, r, caller, actor, input.AnswerRequest, listenerwire.AnswerMessageReply, nil, '
                    'input.Attempt, plain) {\n')
COMMENT_PRECHECK = ('\tif s.precheckAnswer(w, r, caller, actor, input.AnswerRequest, listenerwire.AnswerCommentReply, '
                    'input.Target, input.Attempt, plain) {\n')

# (file, what, old, new): old must occur exactly once.
EDITS = [
    ('message_delivery.go', 'the gate before the message reply\'s first lock',
     MESSAGE_PRECHECK, gate_call('AnswerMessageReply', 'nil') + MESSAGE_PRECHECK),
    ('comment_delivery_reply.go', 'the gate before the comment reply\'s first lock',
     COMMENT_PRECHECK, gate_call('AnswerCommentReply', 'input.Target') + COMMENT_PRECHECK),
    ('answer_replies.go', 'the reservation of a keyed reply',
     '\treplay, err := answerstore.Reserve(ctx, tx, a.grant, a.key, post)\n',
     '\treplay, err := answerGateReserve(ctx, tx, a.grant, a.key, post)\n'),
    ('answer_replies.go', 'the replay of a keyed reply at an answered attempt',
     '\treplay, err := answerstore.Replay(ctx, tx, a.grant, a.key)\n',
     '\treplay, err := answerGateReplay(ctx, tx, a.grant, a.key)\n'),
    ('answer_replies.go', 'the replay that authorizeAnswer returns',
     '\treplay, err := answerstore.Replay(ctx, tx, grant, key)\n\treturn grantedAnswer{grant: grant, key: key, replay: replay}',
     '\treplay, err := answerGateReplay(ctx, tx, grant, key)\n\treturn grantedAnswer{grant: grant, key: key, replay: replay}'),
    ('answer_delivery.go', 'the grant and frame of a stopped answer worker',
     '\tg := d.answerGrant()\n\tframe, err := withAnswerOrigin(d.frame, g)\n\tif err != nil {\n\t\treturn SendOutcome{failure: err.Error()}, true\n',
     '\tg := answerGateGrant(d.answerGrant(), registration.SessionID)\n\tframe, err := answerGateFrame(d.frame, g)\n'
     '\tif err != nil {\n\t\treturn SendOutcome{failure: err.Error()}, true\n'),
    ('answer_delivery.go', 'the evidence of a move',
     '\tevidence := s.Deps.AnswerTransfer\n\tif evidence == nil {\n',
     '\tevidence := answerGateEvidence(s.Deps.AnswerTransfer)\n\tif evidence == nil {\n'),
    ('answer_delivery.go', 'the settlement of earlier attempts in a move',
     '\t\tif old.keyed {\n\t\t\tcontinue\n\t\t}\n\t\tvar outcome answerstore.UnkeyedAnswerSettlement\n',
     '\t\tif old.keyed && !answerGateDrainsKeyed(g, old.number) {\n\t\t\tcontinue\n\t\t}\n'
     '\t\tvar outcome answerstore.UnkeyedAnswerSettlement\n'),
]

FILES = {
    'answer_gate_hook.go.txt': 'answer_gate_hook.go',
    'answer_gate_acceptance.go.txt': 'answer_gate_acceptance.go',
    'answer_controls_acceptance.go.txt': 'answer_controls_acceptance.go',
    'answer_fixture_acceptance.go.txt': 'answer_fixture_acceptance.go',
}


def main():
    if len(sys.argv) != 2:
        raise SystemExit(__doc__)
    root = Path(sys.argv[1])
    package = root / PACKAGE
    here = Path(__file__).resolve().parent
    if not package.is_dir():
        raise SystemExit(f'apply_overlay: {package} is not a directory')
    texts = {}
    for name, what, old, new in EDITS:
        text = texts.setdefault(name, (package / name).read_text())
        count = text.count(old)
        if count != 1:
            raise SystemExit(f'apply_overlay: {name}: the anchor of {what} occurs {count} times, want 1; '
                             'the overlay needs the Dispatch head it was written for, or a new anchor')
        texts[name] = text.replace(old, new)
    for name, text in texts.items():
        (package / name).write_text(text)
    for source, target in FILES.items():
        if (package / target).exists():
            raise SystemExit(f'apply_overlay: {package / target} exists already')
        shutil.copyfile(here / source, package / target)
    record = {'package': str(PACKAGE), 'edits': [[name, what] for name, what, _, _ in EDITS], 'files': sorted(FILES.values())}
    (root / 'answer-orders-overlay.json').write_text(json.dumps(record, indent=2) + '\n')
    print(f'apply_overlay: {len(EDITS)} edits and {len(FILES)} files in {package}')


if __name__ == '__main__':
    main()
