"""Exercise owned batch state with a synthetic provider and an append-only store."""

import json
import sqlite3
import subprocess
import sys
import unittest
from contextlib import closing, contextmanager
from datetime import UTC, datetime, timedelta
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from unseen_gateway import GatewayStop
from weekly_batches import OwnedBatches

BASE = 'https://gateway.example.invalid'
TOKEN = 'synthetic-gateway-token'
STAGE = 'frozen-labels'
CASE_TEXT = 'private synthetic case text'
MODEL = 'claude-opus-5-5'
BATCH = 'msgbatch_fixture1'
REQUESTS = [
    {'custom_id': ident, 'params': {'model': MODEL, 'max_tokens': 100,
                                  'system': 'synthetic system', 'messages': [
                                      {'role': 'user', 'content': CASE_TEXT},
                                  ]}}
    for ident in ('one', 'two')
]
REPLIES = {
    'one': {'type': 'succeeded', 'message': {
        'id': 'msg_fixture', 'type': 'message', 'role': 'assistant', 'model': MODEL,
        'content': [{'type': 'text', 'text': '{"matches":false}'}],
        'stop_reason': 'end_turn', 'stop_sequence': None,
        'usage': {'input_tokens': 20, 'output_tokens': 4},
    }},
    'two': {'type': 'errored', 'error': {'type': 'error', 'error': {
        'type': 'invalid_request_error', 'message': CASE_TEXT,
    }}},
}


class Store:
    def __init__(self, path=':memory:'):
        self.db = sqlite3.connect(path)
        self.db.execute('create table if not exists objects (name text primary key, data blob not null)')
        self.lose_next_write = False

    def close(self):
        self.db.close()

    def read(self, name):
        row = self.db.execute('select data from objects where name = ?', (name,)).fetchone()
        return row[0] if row else None

    def create(self, name, data):
        if self.lose_next_write:
            self.lose_next_write = False
            raise OSError(f'{TOKEN}: {CASE_TEXT}')
        if name.startswith('/'):
            raise AssertionError('absolute store name')
        with self.db:
            return self.db.execute('insert or ignore into objects values (?, ?)', (name, data)).rowcount == 1


class Payload(dict):
    def model_dump(self, **_options):
        return dict(self)


class Provider:
    def __init__(self):
        self.calls = []
        self.tokens = []
        self.requests = {}
        self.rows = None
        self.after_post = None
        self.retrieve_error = None
        self.waiting = False

    @contextmanager
    def open(self, _base_url, token, _routes, _scope):
        self.tokens.append(token)
        yield self

    def meta(self, batch_id, status):
        requests = self.requests[batch_id]
        count = len(requests)
        errors = sum(request['custom_id'] == 'two' for request in requests)
        ended = status == 'ended'
        now = datetime.now(UTC)
        at = now.isoformat()
        return Payload(id=batch_id, type='message_batch', processing_status=status, created_at=at,
                       expires_at=(now + timedelta(days=1)).isoformat(), ended_at=at if ended else None,
                       archived_at=None, cancel_initiated_at=None,
                       results_url=f'{BASE}/v1/messages/batches/{batch_id}/results' if ended else None,
                       request_counts={'processing': 0 if ended else count,
                                       'succeeded': count - errors if ended else 0,
                                       'errored': errors if ended else 0, 'canceled': 0, 'expired': 0})

    def create(self, *, requests, timeout):
        batch_id = f'msgbatch_fixture{len(self.requests) + 1}'
        self.calls.append(('POST', batch_id))
        self.requests[batch_id] = requests
        if self.after_post:
            self.after_post()
        return self.meta(batch_id, 'in_progress')

    def retrieve(self, batch_id, *, timeout):
        self.calls.append(('status', batch_id))
        if self.retrieve_error:
            raise self.retrieve_error
        return self.meta(batch_id, 'in_progress' if self.waiting else 'ended')

    def results(self, batch_id, *, timeout):
        self.calls.append(('results', batch_id))
        rows = self.rows
        if rows is None:
            rows = [Payload(custom_id=ident, result=REPLIES[ident])
                    for ident in reversed([request['custom_id'] for request in self.requests[batch_id]])]
        yield from rows


def resume_in_fresh_process(path):
    provider = Provider()
    provider.requests[BATCH] = REQUESTS
    with closing(Store(path)) as store, patch('weekly_batches.open_batches', provider.open):
        replies = OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
    print(json.dumps({'replies': replies, 'calls': provider.calls}))


class OwnedBatchesTest(unittest.TestCase):
    def test_collects_provider_envelopes_by_id_and_refreshes_token(self):
        provider = Provider()
        tokens = iter(('synthetic-create', 'synthetic-status', 'synthetic-results'))
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            replies = OwnedBatches(store, BASE, lambda: next(tokens)).run(STAGE, REQUESTS)
        self.assertEqual(replies, REPLIES)
        self.assertEqual(list(replies), ['one', 'two'])
        self.assertEqual(provider.requests, {BATCH: REQUESTS})
        self.assertEqual(provider.tokens, ['synthetic-create', 'synthetic-status', 'synthetic-results'])
        self.assertEqual(provider.calls, [('POST', BATCH), ('status', BATCH), ('results', BATCH)])

    def test_repeat_reads_stored_results_without_post_or_token(self):
        provider = Provider()
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
            provider.calls.clear()

            def no_token():
                self.fail('stored results must not open the provider')

            self.assertEqual(OwnedBatches(store, BASE, no_token).run(STAGE, REQUESTS), REPLIES)
        self.assertEqual(provider.calls, [])

    def test_lost_durable_acceptance_receipt_never_resubmits(self):
        provider = Provider()
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            provider.after_post = lambda: setattr(store, 'lose_next_write', True)
            with self.assertRaises(GatewayStop) as lost:
                OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
            self.assertNotIn(TOKEN, str(lost.exception))
            self.assertNotIn(CASE_TEXT, str(lost.exception))
            with self.assertRaisesRegex(GatewayStop, 'batch_submission_uncertain'):
                OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
        self.assertEqual(provider.calls, [('POST', BATCH)])

    def test_definite_provider_refusal_does_not_poison_next_invocation(self):
        provider = Provider()
        real_create = provider.create

        def refused(*, requests, timeout):
            raise GatewayStop('http_error', http_status=403)

        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            runner = OwnedBatches(store, BASE, TOKEN)
            with patch.object(provider, 'create', side_effect=refused), self.assertRaises(GatewayStop) as denied:
                runner.run(STAGE, REQUESTS)
            self.assertEqual(denied.exception.http_status, 403)
            self.assertEqual(provider.requests, {})
            self.assertEqual(provider.create, real_create)
            self.assertEqual(runner.run(STAGE, REQUESTS), REPLIES)
        self.assertEqual(provider.calls.count(('POST', BATCH)), 1)

    def test_lost_create_response_never_resubmits(self):
        provider = Provider()

        def disconnect():
            raise GatewayStop('transport_error')

        provider.after_post = disconnect
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            for _ in range(2):
                with self.assertRaisesRegex(GatewayStop, 'batch_submission_uncertain'):
                    OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
        self.assertEqual(provider.calls, [('POST', BATCH)])

    def test_losing_the_atomic_claim_never_posts(self):
        provider = Provider()
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            create = store.create

            def another_owner_wins(name, data):
                self.assertTrue(create(name, data))
                return False

            with patch.object(store, 'create', another_owner_wins), \
                    self.assertRaisesRegex(GatewayStop, 'batch_submission_uncertain'):
                OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
        self.assertEqual(provider.calls, [])

    def test_wrong_missing_duplicate_or_malformed_results_do_not_settle(self):
        first = Payload(custom_id='one', result=REPLIES['one'])
        cases = (
            ('foreign ID', [first, Payload(custom_id='foreign', result=REPLIES['two'])], 'batch_result_ids_mismatch'),
            ('missing ID', [first], 'batch_result_ids_mismatch'),
            ('duplicate ID', [first, first], 'batch_result_ids_mismatch'),
            ('malformed success', [first, Payload(custom_id='two', result={'type': 'succeeded', 'message': CASE_TEXT})],
             'invalid_response'),
            ('malformed error', [first, Payload(custom_id='two', result={'type': 'errored', 'error': {}})],
             'invalid_response'),
        )
        for case, bad_rows, reason in cases:
            provider = Provider()
            provider.rows = bad_rows
            with self.subTest(case=case), closing(Store()) as store, \
                    patch('weekly_batches.open_batches', provider.open):
                with self.assertRaisesRegex(GatewayStop, reason) as caught:
                    OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
                self.assertNotIn(CASE_TEXT, str(caught.exception))
                provider.rows = None
                self.assertEqual(OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS), REPLIES)
                self.assertEqual(provider.calls.count(('POST', BATCH)), 1)
                self.assertEqual(provider.calls.count(('results', BATCH)), 2)

    def test_fresh_process_continues_the_accepted_provider_id(self):
        provider = Provider()
        provider.retrieve_error = GatewayStop('transport_error')
        with TemporaryDirectory() as directory:
            path = Path(directory) / 'owned-batches.db'
            with closing(Store(path)) as store, patch('weekly_batches.open_batches', provider.open), \
                    self.assertRaisesRegex(GatewayStop, 'transport_error'):
                OwnedBatches(store, BASE, TOKEN).run(STAGE, REQUESTS)
            child = subprocess.run(
                [sys.executable, '-B', '-c',
                 ('from weekly_batches_test import resume_in_fresh_process; '
                  'import sys; resume_in_fresh_process(sys.argv[1])'), str(path)],
                cwd=Path(__file__).resolve().parent, capture_output=True, text=True, timeout=15, check=False,
            )
        self.assertEqual(child.returncode, 0, child.stderr)
        self.assertEqual(json.loads(child.stdout), {
            'replies': REPLIES, 'calls': [['status', BATCH], ['results', BATCH]],
        })
        self.assertEqual(provider.calls, [('POST', BATCH), ('status', BATCH)])

    def test_stage_and_exact_request_content_bind_storage(self):
        provider = Provider()
        changed = [{**REQUESTS[0], 'params': {**REQUESTS[0]['params'], 'system': 'changed'}}, REQUESTS[1]]
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open):
            owner = OwnedBatches(store, BASE, TOKEN)
            for stage, requests in ((STAGE, REQUESTS), ('audit', REQUESTS), (STAGE, changed), (STAGE, REQUESTS)):
                self.assertEqual(owner.run(stage, requests), REPLIES)
        self.assertEqual(list(provider.requests.values()), [REQUESTS, REQUESTS, changed])

    def test_chunks_settle_serially_and_replay_in_the_same_groups(self):
        for limits in ({'_MAX_REQUESTS': 1}, {'_MAX_BODY_BYTES': 250}):
            provider = Provider()
            with self.subTest(limits=limits), closing(Store()) as store, \
                    patch('weekly_batches.open_batches', provider.open), patch.multiple('weekly_batches', **limits):
                owner = OwnedBatches(store, BASE, TOKEN)
                self.assertEqual(owner.run(STAGE, REQUESTS), REPLIES)
                self.assertEqual(owner.run(STAGE, REQUESTS), REPLIES)
            self.assertEqual(list(provider.requests.values()), [[REQUESTS[0]], [REQUESTS[1]]])
            self.assertEqual(provider.calls, [('POST', BATCH), ('status', BATCH), ('results', BATCH),
                                             ('POST', 'msgbatch_fixture2'), ('status', 'msgbatch_fixture2'),
                                             ('results', 'msgbatch_fixture2')])

    def test_oversized_request_is_rejected_before_any_post(self):
        provider = Provider()
        requests = [REQUESTS[0], {**REQUESTS[1], 'params': {**REQUESTS[1]['params'], 'system': 'X' * 4096}}]
        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open), \
                patch('weekly_batches._MAX_BODY_BYTES', 1024), \
                self.assertRaisesRegex(GatewayStop, 'batch_request_too_large'):
            OwnedBatches(store, BASE, TOKEN).run(STAGE, requests)
        self.assertEqual(provider.calls, [])

    def test_pending_provider_wait_ends_at_deadline_without_resubmitting(self):
        provider = Provider()
        provider.waiting = True
        clock = 0.0

        def tick(seconds):
            nonlocal clock
            clock += seconds

        with closing(Store()) as store, patch('weekly_batches.open_batches', provider.open), \
                patch('weekly_batches.monotonic', lambda: clock), patch('weekly_batches.sleep', tick), \
                patch('weekly_batches._RUN_SECONDS', 1), patch('weekly_batches._POLL_SECONDS', 0.75):
            owner = OwnedBatches(store, BASE, TOKEN)
            with self.assertRaisesRegex(GatewayStop, 'batch_deadline'):
                owner.run(STAGE, REQUESTS)
            self.assertEqual(clock, 1.0)
            provider.waiting = False
            self.assertEqual(owner.run(STAGE, REQUESTS), REPLIES)
        self.assertEqual(provider.calls.count(('POST', BATCH)), 1)
        self.assertEqual(provider.calls.count(('results', BATCH)), 1)


if __name__ == '__main__':
    unittest.main()
