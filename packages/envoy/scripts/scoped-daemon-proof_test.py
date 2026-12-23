import importlib.util
import io
import json
from pathlib import Path
import sqlite3
import subprocess
import unittest
from types import SimpleNamespace
from urllib.request import Request
from unittest.mock import patch


ABSENT = object()

spec = importlib.util.spec_from_file_location('scoped_daemon_proof', Path(__file__).with_name('scoped-daemon-proof.py'))
proof = importlib.util.module_from_spec(spec)
spec.loader.exec_module(proof)


class ScratchFixture:
    own = 'private.ACME.notifications.legion.acme.wake'
    peer = 'private.PEER.notifications.legion.peer.wake'

    def __init__(self, test, *, shown_account=ABSENT, expected_account='$G', scoped=True,
                 acknowledged_by='release', applies=True, foreign_read='refused', foreign_subscription='refused'):
        self.test = test
        self.args = SimpleNamespace(server='nats://127.0.0.1:4222', monitor='http://127.0.0.1:8222',
                                    scratch_name='legion-scoped-proof-example', revision='a' * 40,
                                    account='system:serviceaccount:legion:proof', nats_account=expected_account,
                                    project='ACME', peer='PEER', private=True, peer_private=True,
                                    consumer='legion-go-ACME-wake-project', scratch_admin_seed='fake-seed',
                                    scratch_token_file=SimpleNamespace(read_text=lambda: 'scratch'),
                                    scratch_db_port=55432, scratch_db_user='proof_reader', scratch_db_passfile=None)
        self.prefix = '_INBOX.system_3aserviceaccount_3alegion_3aproof'
        self.connection = {'name': 'legion-daemon ACME legion@' + self.args.revision,
                           'authorized_user': 'daemon/' + self.args.account,
                           'subscriptions_list': [self.prefix + '.fixture.*' if scoped else '_INBOX.legacy.*']}
        if shown_account is not ABSENT:
            self.connection['account'] = shown_account
        self.acknowledged_by = acknowledged_by
        self.applies = applies
        self.foreign_read = foreign_read
        self.foreign_subscription = foreign_subscription
        self.broker_floor = 0
        self.stored = []
        self.now = 0
        self.readbacks = []
        self.db_error = None
        self.slow_final_consumer_reply = False
        self.stdout = io.StringIO()
        self.db = sqlite3.connect(':memory:')
        test.addCleanup(self.db.close)
        self.db.execute("attach database ':memory:' as public")
        self.db.execute('create table public.processed_events (source text not null, event_id text not null, '
                        'primary key (source, event_id))')

    def http(self, url, timeout):
        if url.endswith('/varz'):
            value = {'server_name': self.args.scratch_name, 'port': 4222}
        else:
            value = {'total': 1, 'connections': [self.connection]}
        return io.BytesIO(json.dumps(value).encode())

    def nats(self, _args, env, argv, *, timeout=4):
        self.test.assertGreater(timeout, 0)
        self.test.assertLessEqual(timeout, 4)
        subject = argv[-2] if 'request' in argv else argv[-1]
        if env.get('NATS_USER') == 'service':
            self.test.assertIn(self.prefix, argv)
            is_sub = 'subscribe' in argv
            if is_sub:
                self.test.assertTrue(subject.startswith('_INBOX.scoped-proof-peer.'))
            else:
                self.test.assertIn(subject, (
                    '$JS.API.DIRECT.GET.ENVOY_NOTIFICATIONS.' + self.peer,
                    '$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS',
                    '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-go-PEER-wake-project.' + self.peer,
                ))
            outcome = self.foreign_subscription if is_sub else self.foreign_read
            action = 'Subscription' if is_sub else 'Publish'
            if outcome == 'refused':
                return subprocess.CompletedProcess(argv, 1, '', f'Permissions Violation for {action} to "{subject}"')
            if outcome == 'timed out':
                return subprocess.CompletedProcess(argv, 1, '', 'request timed out')
            return subprocess.CompletedProcess(argv, 0, json.dumps(self.stored[0]), '')
        if subject == '$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS':
            value = {'state': {'messages': len(self.stored)}}
        elif subject == '$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project':
            if self.slow_final_consumer_reply and timeout < 0.2:
                self.now += timeout
                return subprocess.CompletedProcess(argv, 124, '', '')
            value = {'config': {'filter_subject': self.own, 'ack_policy': 'explicit'},
                     'ack_floor': {'stream_seq': self.broker_floor}}
        elif subject == '$JS.API.DIRECT.GET.ENVOY_NOTIFICATIONS.' + self.peer:
            value = self.stored[0]
        else:
            self.test.assertIn(subject, (self.peer, self.own))
            event = json.loads(argv[-1])
            self.test.assertEqual(event['source'], 'envoy')
            self.test.assertEqual(event['topic'], subject)
            self.test.assertEqual(json.loads(event['payload'])['kind'], 'agent_message')
            self.test.assertTrue(event.get('payload_summary'))
            self.test.assertTrue(event.get('trace_id'))
            self.stored.append(event)
            if subject == self.own:
                # A different client can advance the durable with no write to this database.
                if self.acknowledged_by == 'admin':
                    self.broker_floor = 2
                self.db.executemany('insert into public.processed_events values (?, ?)',
                                    [('envoy', self.stored[0]['event_id']), ('dispatch', event['event_id'])])
            value = {'stream': 'ENVOY_NOTIFICATIONS', 'seq': len(self.stored)}
        return subprocess.CompletedProcess(argv, 0, json.dumps(value), '')

    def postgres(self, argv, *, input, env, check, capture_output, text, timeout):
        self.test.assertEqual(argv[0], 'psql')
        for flag, expected in (('-h', '127.0.0.1'), ('-p', '55432'), ('-U', 'proof_reader'),
                               ('-d', 'legion_scoped_proof_example')):
            self.test.assertEqual(argv[argv.index(flag) + 1], expected)
        self.test.assertIn('default_transaction_read_only=on', env['PGOPTIONS'])
        self.test.assertEqual(env['PGPASSFILE'], '/dev/null')
        self.test.assertNotIn('PGPASSWORD', env)
        self.test.assertNotIn('PGHOSTADDR', env)
        self.test.assertNotIn('PGSERVICE', env)
        self.test.assertGreater(timeout, 0)
        self.test.assertLessEqual(timeout, 4)
        if self.db_error:
            return subprocess.CompletedProcess(argv, 1, '', self.db_error)
        event = next(arg.split('=', 1)[1] for arg in argv if arg.startswith('event_id='))
        # Execute the actual predicate; only adapt psql's SQL-literal parameter syntax.
        present, = self.db.execute(input.replace(":'event_id'", ':event_id'), {'event_id': event}).fetchone()
        self.readbacks.append((len(self.stored), event, bool(present)))
        return subprocess.CompletedProcess(argv, 0, 't\n' if present else 'f\n', '')

    def sleep(self, interval):
        self.now += interval
        self.test.assertLessEqual(self.now, 15)
        if self.applies:
            # Model the release committing after the first unsuccessful observation.
            event = self.stored[-1]['event_id']
            self.db.execute('insert or ignore into public.processed_events values (?, ?)', ('envoy', event))
            if self.acknowledged_by == 'release':
                self.broker_floor = 2

    def prove(self):
        with patch.object(proof.urllib.request, 'build_opener', return_value=SimpleNamespace(open=self.http)), \
             patch.object(proof, 'run', side_effect=self.nats), \
             patch.object(proof.subprocess, 'run', side_effect=self.postgres), \
             patch.object(proof.time, 'monotonic', side_effect=lambda: self.now), \
             patch.object(proof.time, 'sleep', side_effect=self.sleep), \
             patch.dict(proof.os.environ, {'PGHOSTADDR': '192.0.2.1', 'PGSERVICE': 'external',
                                          'PGPASSWORD': 'ambient-fixture-password'}), \
             patch('sys.stdout', self.stdout):
            proof.prove(self.args)
        return json.loads(self.stdout.getvalue())


class ScratchProofTest(unittest.TestCase):
    def test_pass_requires_exact_applied_event_and_broker_ack(self):
        fixture = ScratchFixture(self, shown_account='CLIENTS', expected_account='CLIENTS')
        verdict = fixture.prove()
        peer, own = fixture.stored
        self.assertEqual([peer['topic'], own['topic']],
                         ['private.PEER.notifications.legion.peer.wake', 'private.ACME.notifications.legion.acme.wake'])
        self.assertEqual(verdict['wake_acknowledged_through'], 2)
        self.assertEqual(verdict['wake_applied_event_id'], own['event_id'])
        self.assertEqual(fixture.readbacks, [(0, own['event_id'], False), (2, own['event_id'], False),
                                             (2, own['event_id'], True)])
        self.assertEqual(verdict['foreign_wake_read'], 'refused')
        self.assertEqual(verdict['foreign_reply_subscription'], 'refused')

    def test_admin_ack_cannot_stand_in_for_named_release_that_cannot_pull(self):
        fixture = ScratchFixture(self, shown_account='CLIENTS', expected_account='CLIENTS',
                                 acknowledged_by='admin', applies=False)
        with self.assertRaisesRegex(ValueError, 'scratch database did not record the proof wake'):
            fixture.prove()
        self.assertEqual(fixture.broker_floor, 2)
        own = fixture.stored[-1]['event_id']
        self.assertIn((2, own, False), fixture.readbacks)
        self.assertEqual(fixture.stdout.getvalue(), '')

    def test_last_request_cannot_extend_ack_wait_or_hide_the_missing_apply_record(self):
        fixture = ScratchFixture(self, acknowledged_by='admin', applies=False)
        fixture.slow_final_consumer_reply = True
        with self.assertRaisesRegex(ValueError, 'scratch database did not record the proof wake'):
            fixture.prove()
        self.assertEqual(fixture.broker_floor, 2)
        self.assertEqual(fixture.stdout.getvalue(), '')

    def test_no_pull_fails_when_both_observations_are_missing(self):
        fixture = ScratchFixture(self, acknowledged_by=None, applies=False)
        with self.assertRaisesRegex(ValueError, 'broker did not acknowledge the proof wake'):
            fixture.prove()
        self.assertEqual(len(fixture.stored), 2)
        self.assertEqual(fixture.stdout.getvalue(), '')

    def test_applied_event_without_broker_ack_also_fails(self):
        fixture = ScratchFixture(self, acknowledged_by=None)
        with self.assertRaisesRegex(ValueError, 'broker did not acknowledge the proof wake'):
            fixture.prove()
        self.assertIn((2, fixture.stored[-1]['event_id'], True), fixture.readbacks)
        self.assertEqual(fixture.stdout.getvalue(), '')

    def test_connz_omitted_or_empty_account_means_only_global(self):
        for shown in (ABSENT, ''):
            with self.subTest(shown=shown):
                self.assertEqual(ScratchFixture(self, shown_account=shown).prove()['verdict'], 'pass')
                fixture = ScratchFixture(self, shown_account=shown, expected_account='CLIENTS')
                with self.assertRaisesRegex(ValueError, 'own service identity'):
                    fixture.prove()

    def test_connz_named_or_malformed_account_does_not_default_to_global(self):
        for shown in ('CLIENTS', None, False):
            with self.subTest(shown=shown):
                with self.assertRaisesRegex(ValueError, 'own service identity'):
                    ScratchFixture(self, shown_account=shown).prove()

    def test_old_release_without_scoped_replies_fails(self):
        with self.assertRaisesRegex(ValueError, 'did not subscribe for replies under its scoped inbox'):
            ScratchFixture(self, scoped=False).prove()

    def test_foreign_read_must_get_a_broker_refusal(self):
        for outcome in ('allowed', 'timed out'):
            with self.subTest(outcome=outcome):
                with self.assertRaisesRegex(ValueError, 'no broker permission refusal for Publish'):
                    ScratchFixture(self, foreign_read=outcome).prove()

    def test_foreign_subscription_must_get_a_broker_refusal(self):
        with self.assertRaisesRegex(ValueError, 'no broker permission refusal for Subscription'):
            ScratchFixture(self, foreign_subscription='timed out').prove()

    def test_invalid_loopback_addresses_fail_before_any_requests(self):
        for field, url in (('server', 'nats://192.0.2.1:4222'), ('server', 'nats://@127.0.0.1:4222'),
                           ('server', 'nats://127.0.0.1:4222,192.0.2.1:4222'),
                           ('monitor', 'http://127.0.0.1:8222?'), ('monitor', 'http://127.0.0.1:65536'),
                           ('monitor', 'http://127.0.0.1:\n8222')):
            with self.subTest(field=field, url=url), patch.object(proof.urllib.request, 'build_opener') as opener:
                fixture = ScratchFixture(self)
                setattr(fixture.args, field, url)
                with self.assertRaisesRegex(ValueError, 'bare loopback'):
                    proof.prove(fixture.args)
                opener.assert_not_called()

    def test_monitor_cannot_redirect_off_loopback(self):
        redirect = proof.NoRedirect()
        request = Request('http://127.0.0.1:8222/varz')
        self.assertIsNone(redirect.redirect_request(request, None, 302, 'Found', {}, 'http://192.0.2.1/varz'))

    def test_database_rejects_non_scratch_identifiers_before_any_requests(self):
        with patch.object(proof.urllib.request, 'build_opener') as opener:
            fixture = ScratchFixture(self)
            fixture.args.scratch_name = 'production'
            with self.assertRaisesRegex(ValueError, 'scratch hub name'):
                proof.prove(fixture.args)
            opener.assert_not_called()

    def test_failed_database_read_aborts_before_publication_without_printing_stderr(self):
        fixture = ScratchFixture(self)
        fixture.db_error = 'private fixture credential in client diagnostic'
        with self.assertRaisesRegex(ValueError, '^could not read processed_events in the candidate scratch database$'):
            fixture.prove()
        self.assertEqual(fixture.stored, [])
        self.assertEqual(fixture.stdout.getvalue(), '')


if __name__ == '__main__':
    unittest.main()
