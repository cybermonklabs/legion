"""Shows that verify_orders.py and verify_controls.py can fail: each control's evidence, built here in
memory from one passing case, fails at its own assertion, and the passing case passes.

usage: python3 -I -m unittest verify_orders_test   (from this directory)

The evidence here is made up by this test. It holds no run's data, and no credential.
"""
import copy
import json
from pathlib import Path
import tempfile
import unittest
import uuid

import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))  # run with python3 -I, which drops the script's folder

import verify_controls as controls
import verify_orders as orders
from verify_stock import BINARIES

ENGINE = {'session': 'c0ffee00-0000-4000-8000-000000000001', 'principal': 'worker/architect-1'}
HARNESS = {'session': 'c0ffee00-0000-4000-8000-000000000002', 'principal': 'harness/architect-2'}
ENGINE_BODY, HARNESS_BODY = 'The engine answer.', "The original recipient's answer."


BUILT = {'legion': 'a' * 64, 'legiond': 'b' * 64}


def case(kind, order, matrix='release-qualification'):
    origin = str(uuid.uuid4())
    recipient, delivery = 'role:architect', f'{origin}:steer'
    route = orders.ROUTES[kind]
    key = orders.answer_key(recipient, delivery, route, origin)
    grant = {'recipient': recipient, 'delivery': delivery, 'route': route, 'origin': origin, 'revoked_at': None}
    path = f'/api/v1/{kind}s/{origin}/reply'
    post = str(uuid.uuid4())
    seq = iter(range(1, 100))

    def call(writer, n, attempt, body, held):
        who = ENGINE if writer == 'engine' else HARNESS
        return {'writer': writer, 'n': n, 'method': 'POST', 'path': path, 'attempt': attempt, 'key': key,
                'recipient': recipient, 'delivery': delivery, 'target': recipient if kind == 'comment' else None,
                'session': who['session'], 'principal': who['principal'], 'actor': {'kind': 'session', 'id': who['session']},
                'authenticated': True, 'held': held, 'request_body': body, 'client_gone': False, 'hold_ms': 0}

    engine = call('engine', 1, 1, ENGINE_BODY, order in ('engine-held', 'simultaneous'))
    harness = call('harness', 1, 2, HARNESS_BODY, order in ('harness-held', 'simultaneous'))
    retry = call('harness', 2, 2, HARNESS_BODY, False)
    want = orders.MATRICES[matrix]
    exe = BINARIES if want['engine'] == 'stock-60b21e0b' else BUILT
    trace = {'schema': 'answer-orders/v1', 'synthetic': False, 'adapter': want['adapter'], 'matrix': matrix,
             'label': want['label'], 'heads': {name: 'f' * 40 for name in orders.HEADS},
             'terminal_reads': {'source': 'dispatch log: answer terminal evidence read', 'count': 0},
             'kind': kind, 'order': order, 'control': None, 'origin': origin, 'recipient': recipient,
             'delivery': delivery, 'route': route, 'database': 'dispatch',
             'engine': dict(ENGINE, release=want['engine'], exe_sha256=exe, built_sha256=exe,
                             frame_answer_origin={'recipient': recipient}),
             'harness': dict(HARNESS, role_holder={'role': 'architect', 'session': HARNESS['session']},
                             token_session=HARNESS['session'], token_principal=HARNESS['principal'], exit=0),
             'calls': [engine, harness, retry], 'transfer_refusal': None}
    trace['before_read'] = next(seq)

    def begin(c):
        c['begin'] = next(seq)
        if c['held']:
            c['gate'] = c['begin']

    def finish(c, status, replay):
        c['finish'] = next(seq)
        c['status'], c['post'], c['response_body'] = status, post, first_body[0]
        c['replay_header'] = '?1' if replay else None

    first_body = [None]
    if order == 'engine-held':
        begin(engine)
        trace['transfer_committed'], trace['successor_submitted'] = next(seq), next(seq)
        begin(harness)
        first_body[0] = HARNESS_BODY
        finish(harness, 201, False)
        trace['during_read'] = next(seq)
        engine['release'] = next(seq)
        finish(engine, 200, True)
        winner = harness
    elif order == 'harness-held':
        trace['transfer_committed'], trace['successor_submitted'] = next(seq), next(seq)
        begin(harness)
        begin(engine)
        first_body[0] = ENGINE_BODY
        finish(engine, 201, False)
        trace['during_read'] = next(seq)
        harness['release'] = next(seq)
        finish(harness, 200, True)
        winner = engine
    else:
        begin(engine)
        trace['transfer_committed'], trace['successor_submitted'] = next(seq), next(seq)
        begin(harness)
        trace['during_read'] = next(seq)
        engine['release'] = harness['release'] = next(seq)
        engine['barrier'] = harness['barrier'] = 'b1'
        first_body[0] = ENGINE_BODY
        finish(engine, 201, False)
        finish(harness, 200, True)
        winner = engine
    begin(retry)
    finish(retry, 200, True)
    trace['after_read'] = next(seq)
    binding_rows = [{'recipient': recipient, 'delivery': delivery, 'session': w['session'], 'principal': w['principal'],
                     'revoked_at': None} for w in (ENGINE, HARNESS)]
    attempt_rows = [dict(grant, target=recipient, attempt=a) for a in (1, 2)]

    def snapshot(posts, with_transfer):
        return {'database': 'dispatch', 'origin': origin, 'recipient': recipient, 'kind': kind, 'route': route,
                'intents': [{'attempt': a, 'target': recipient} for a in (1, 2)],
                'grants': [grant], 'runtime_bindings': binding_rows if with_transfer else binding_rows[:1],
                'authorized_attempts': attempt_rows if with_transfer else attempt_rows[:1],
                'reservations': [dict(grant, key=key, post_id=post)] if posts else [],
                'callback_receipts': [{'post_id': post, 'session': winner['session'], 'keyed': True}] if posts else [],
                'posts': [{'id': post, 'body': first_body[0], 'author': {'kind': 'session', 'id': winner['session']},
                           'deleted_at': None}] if posts else []}

    return trace, {'before': snapshot(False, False), 'during': snapshot(order != 'simultaneous', True),
                   'after': snapshot(True, True)}


def write(root, name, kind, order, evidence):
    trace, snaps = evidence
    directory = root / name / kind / order if name else root / kind / order
    directory.mkdir(parents=True)
    for file, value in [('trace', trace), *snaps.items()]:
        (directory / f'{file}.json').write_text(json.dumps(value))
    return directory


def bypass(kind, order):
    trace, snaps = case(kind, order)
    by = {c['writer']: c for c in orders.request_records(trace['calls'])}
    second = str(uuid.uuid4())
    held = [c for c in by.values() if c['status'] == 200]
    for c in held:
        c['status'], c['post'], c['replay_header'], c['response_body'] = 201, second, None, c['request_body']
    snaps['after']['posts'].append({'id': second, 'body': held[0]['request_body'],
                                    'author': {'kind': 'session', 'id': held[0]['session']}, 'deleted_at': None})
    return trace, snaps


def drop(kind, order):
    trace, snaps = case(kind, order)
    held = 'engine' if order == 'engine-held' else 'harness'
    for c in trace['calls']:
        if c['writer'] == held:
            c['dropped'], c['status'] = True, None
    return trace, snaps


def drain(kind, order):
    trace, snaps = case(kind, order)
    snaps['during'] = copy.deepcopy(snaps['before'])
    trace['drained_by_transfer'] = True
    trace['terminal_reads']['count'] = 1
    return trace, snaps


def substituted(kind, order):
    trace, snaps = case(kind, order)
    for snap in snaps.values():
        for g in snap['grants']:
            g['recipient'] = ENGINE['session']
    trace['engine']['frame_answer_origin'] = {'recipient': ENGINE['session']}
    return trace, snaps


def refused(gate, matrix='release-qualification'):
    def make(kind, order):
        trace, snaps = case(kind, order, matrix)
        snaps['during'] = copy.deepcopy(snaps['before'])
        snaps['after']['runtime_bindings'] = snaps['after']['runtime_bindings'][:1]
        trace['transfer_refusal'] = {'release': 'engine registration declares no answer_key/v1 capability',
                                     'target': 'dispatch target psql has no process identity'}[gate]
        trace['calls'] = [c for c in trace['calls'] if c['writer'] == 'engine']
        return trace, snaps
    return make


def unkeyed(kind, order):
    trace, snaps = case(kind, order)
    trace['engine']['frame_answer_origin'] = None
    engine = next(c for c in trace['calls'] if c['writer'] == 'engine')
    engine['key'], engine['status'], engine['code'] = None, 403, 'REPLY_FORBIDDEN'
    for snap in snaps.values():
        for post in snap['posts']:
            post['author'], post['body'] = {'kind': 'session', 'id': HARNESS['session']}, HARNESS_BODY
    return trace, snaps


MAKERS = {'bypass-answer-key': bypass, 'drop-held-post': drop, 'drain-keyed-post': drain,
          'post-without-key': unkeyed, 'wrong-original-recipient': substituted,
          'stock-release-gate': refused('release', 'refusal-control'), 'target-gate': refused('target')}


class Readers(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp())

    def test_clean_cases_pass(self):
        for kind in orders.ROUTES:
            for order in orders.ORDERS:
                directory = write(self.root, None, kind, order, case(kind, order))
                orders.verify(directory, kind, order, False)

    def test_stock_interoperability_needs_the_stock_pair_and_its_label(self):
        directory = write(self.root, None, 'message', 'harness-held', case('message', 'harness-held', 'stock-interoperability'))
        orders.verify(directory, 'message', 'harness-held', False, 'stock-interoperability')
        with self.assertRaisesRegex(ValueError, 'belongs to matrix'):
            orders.verify(directory, 'message', 'harness-held', False, 'release-qualification')

    def test_a_terminal_read_in_a_keyed_cell_fails(self):
        trace, snaps = case('comment', 'simultaneous')
        trace['terminal_reads']['count'] = 1
        directory = write(self.root, None, 'comment', 'simultaneous', (trace, snaps))
        with self.assertRaisesRegex(ValueError, 'terminal-evidence read'):
            orders.verify(directory, 'comment', 'simultaneous', False)

    def test_synthetic_is_unknown(self):
        trace, snaps = case('message', 'engine-held')
        trace['synthetic'] = True
        directory = write(self.root, None, 'message', 'engine-held', (trace, snaps))
        with self.assertRaises(orders.Unknown):
            orders.verify(directory, 'message', 'engine-held', False)

    def test_each_control_fails_its_own_assertion(self):
        for name, make in MAKERS.items():
            _, kinds, order_list, _, _ = controls.CONTROLS[name]
            for kind in kinds:
                for order in order_list:
                    write(self.root, name, kind, order, make(kind, order))
            results = controls.check(self.root, name)
            self.assertTrue(results)
            for outcome, line in results:
                self.assertEqual(outcome, 'PASS', line)

    def test_a_clean_case_is_not_a_control(self):
        for order in ('engine-held', 'harness-held'):
            write(self.root, 'drop-held-post', 'message', order, case('message', order))
            write(self.root, 'drop-held-post', 'comment', order, case('comment', order))
        self.assertTrue(all(outcome == 'FAIL' for outcome, _ in controls.check(self.root, 'drop-held-post')))

    def test_engine_hold_past_the_stock_timeout_fails(self):
        trace, snaps = case('message', 'engine-held')
        next(c for c in trace['calls'] if c['writer'] == 'engine')['hold_ms'] = 10_500
        directory = write(self.root, None, 'message', 'engine-held', (trace, snaps))
        with self.assertRaisesRegex(ValueError, '10 s timeout'):
            orders.verify(directory, 'message', 'engine-held', False)

    def test_changed_replay_body_fails(self):
        trace, snaps = case('comment', 'harness-held')
        next(c for c in trace['calls'] if c['status'] == 200)['response_body'] = 'another body'
        directory = write(self.root, None, 'comment', 'harness-held', (trace, snaps))
        with self.assertRaisesRegex(ValueError, 'unchanged'):
            orders.verify(directory, 'comment', 'harness-held', False)


if __name__ == '__main__':
    unittest.main()
