"""Checks that each INFRA-204 keyed-race control fails its own assertion of verify_orders.py.

usage: python3 -I verify_controls.py CONTROLS [--control NAME ...] [--matrix MATRIX]

CONTROLS holds NAME/KIND/ORDER/ for each control below, with the files of verify_orders.py. A
control passes only when verify_orders.py fails that case at the control's own assertion and the
control's own observation holds (for example, the refusal that post-without-key reads). A control
whose case passes, fails at another assertion, or is UNKNOWN makes the exit code 1 (3 if only
UNKNOWN). bypass-answer-key must also pass verify_orders.py --bypass: the reader sees two stored
replies, so its count of one in the clean cases is evidence.
"""
import argparse
from pathlib import Path
import sys


sys.path.insert(0, str(Path(__file__).resolve().parent))  # run with python3 -I, which drops the script's folder

import verify_orders as orders

BOTH = ('message', 'comment')
RQ, REFUSAL = 'release-qualification', 'refusal-control'
REFUSED = 'no transfer record while the engine post was held (the move was refused: '
# name -> (matrix, kinds, orders, the assertion text that must start the failure, own observation)
CONTROLS = {
    'bypass-answer-key': (RQ, BOTH, orders.ORDERS, ('permanent reservation stored 2 replies',), 'bypass'),
    'drop-held-post': (RQ, BOTH, ('engine-held', 'harness-held'), ('request records hold 1 request(s)',), 'dropped'),
    # A drained keyed attempt either makes the move refuse, or lets it through with a terminal read
    # in a keyed cell; both are the control failing on its own guarantee.
    'drain-keyed-post': (RQ, BOTH, ('engine-held',), ('no transfer record while the engine post was held',
                                                      'Dispatch made '), 'drained'),
    'post-without-key': (RQ, BOTH, ('engine-held', 'harness-held'),
                         ('request records do not carry one recipient-derived key: engine request has no answer_key',
                          "request records hold 1 request(s) ['harness']"), 'unkeyed'),
    'wrong-original-recipient': (RQ, BOTH, ('engine-held',), ('grant recipient ',), 'substituted'),
    # The release gate: the stock 60b21e0b pair declares no answer-key capability, so the production
    # gate refuses the move. The target gate: a Dispatch-role database session with no process
    # identity makes DispatchTargets unreadable.
    'stock-release-gate': (REFUSAL, ('message',), ('engine-held',), (REFUSED,), 'release'),
    'target-gate': (RQ, BOTH, ('engine-held',), (REFUSED,), 'target'),
}
GATE_WORDS = {'release': ('capabilit', 'release'), 'target': ('target', 'instance', 'process')}


def observed(kind_of, directory):
    """The control's own observation, read from the same evidence; a string names what is missing."""
    trace = orders.read(directory, 'trace')
    after = orders.read(directory, 'after')
    calls = trace['calls']
    engine_calls = [call for call in calls if call['writer'] == 'engine']
    if kind_of == 'bypass':
        return None
    if kind_of == 'dropped':
        dropped = [call for call in calls if call.get('dropped')]
        return None if dropped else 'the gate recorded no dropped held post'
    if kind_of == 'drained':
        if not trace.get('drained_by_transfer'):
            return 'the control recorded no drain of the held keyed post'
        # The drain is the one place Dispatch reads terminal evidence: the counter that reads 0 in
        # every keyed cell must read at least 1 here, or it cannot see a read.
        if trace['terminal_reads']['count'] < 1:
            return 'the terminal-evidence read counter saw no read in the drain'
        return None
    if kind_of == 'unkeyed':
        if trace['engine'].get('frame_answer_origin') is not None:
            return 'the engine frame still carried answer_origin'
        engine_posts = [post for post in after['posts'] if post['author'].get('id') == trace['engine']['session']]
        if engine_posts:
            return f'Dispatch stored {len(engine_posts)} reply(s) from the unkeyed engine'
        refused = [call for call in engine_calls if call['status'] == 403 and call.get('code') == 'REPLY_FORBIDDEN']
        if engine_calls and not refused:
            return f'the unkeyed engine posts were answered {[call["status"] for call in engine_calls]}, want 403 REPLY_FORBIDDEN'
        return None
    if kind_of == 'substituted':
        frame = trace['engine'].get('frame_answer_origin') or {}
        return None if frame.get('recipient') == trace['engine']['session'] else 'the frame recipient was not the executing session'
    if kind_of in ('release', 'target'):
        refusal = (trace.get('transfer_refusal') or '').lower()
        if not any(word in refusal for word in GATE_WORDS[kind_of]):
            return f'the transfer refusal {refusal!r} does not name the {kind_of} gate'
        during = orders.read(directory, 'during')
        if any(row['session'] == trace['harness']['session'] for row in after['runtime_bindings'] + during['runtime_bindings']):
            return 'the successor holds a runtime binding after a refused move'
        if any(call['writer'] == 'harness' and call['status'] == 201 for call in calls):
            return 'the successor stored a reply after a refused move'
        return None
    raise ValueError(kind_of)


def check(root, name, matrix=None):
    own, kinds, order_list, wanted, kind_of = CONTROLS[name]
    matrix = matrix or own
    results = []
    for kind in kinds:
        for order in order_list:
            directory = root / name / kind / order
            cell = f'{name} {kind}/{order}'
            try:
                orders.verify(directory, kind, order, False, matrix)
                results.append(('FAIL', f'{cell}: the case passed; the control did not fail'))
                continue
            except orders.Unknown as err:
                results.append(('UNKNOWN', f'{cell}: {err}'))
                continue
            except ValueError as err:
                failure = str(err)
            except (KeyError, TypeError, IndexError) as err:
                results.append(('FAIL', f'{cell}: malformed evidence: {err!r}'))
                continue
            if not failure.startswith(wanted):
                results.append(('FAIL', f'{cell}: failed another assertion: {failure}'))
                continue
            try:
                missing = observed(kind_of, directory)
                if kind_of == 'bypass':
                    orders.verify(directory, kind, order, True, matrix)
            except orders.Unknown as err:
                results.append(('UNKNOWN', f'{cell}: {err}'))
                continue
            except (KeyError, ValueError, TypeError, IndexError) as err:
                results.append(('FAIL', f'{cell}: own observation failed: {err}'))
                continue
            if missing:
                results.append(('FAIL', f'{cell}: own observation failed: {missing}'))
            else:
                results.append(('PASS', f'{cell}: failed its own assertion: {failure}'))
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('controls', type=Path)
    parser.add_argument('--control', action='append', choices=sorted(CONTROLS))
    parser.add_argument('--matrix', choices=sorted(orders.MATRICES),
                        help="read every named control in this matrix instead of the control's own")
    args = parser.parse_args()
    outcomes = set()
    for name in args.control or CONTROLS:
        for outcome, line in check(args.controls, name, args.matrix):
            print(f'{outcome} {line}')
            outcomes.add(outcome)
    sys.exit(1 if 'FAIL' in outcomes else 3 if 'UNKNOWN' in outcomes else 0)


if __name__ == '__main__':
    main()
