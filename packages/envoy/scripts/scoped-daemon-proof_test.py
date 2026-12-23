import importlib.util
import io
import json
from pathlib import Path
import subprocess
import unittest
from types import SimpleNamespace
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('scoped_daemon_proof', Path(__file__).with_name('scoped-daemon-proof.py'))
proof = importlib.util.module_from_spec(spec)
spec.loader.exec_module(proof)


class ScratchProofTest(unittest.TestCase):
    def run_proof(self, *, scoped=True, foreign_refused=True):
        revision = 'a' * 40
        account = 'system:serviceaccount:legion:proof'
        prefix = '_INBOX.system_3aserviceaccount_3alegion_3aproof'
        args = SimpleNamespace(server='nats://127.0.0.1:4222', monitor='http://127.0.0.1:8222',
                               scratch_name='legion-scoped-proof-example', revision=revision,
                               account=account, nats_account='$G', project='ACME', peer='PEER',
                               private=True, peer_private=True, consumer='legion-go-ACME-wake-project',
                               scratch_admin_seed='fake-seed', scratch_token_file=SimpleNamespace(read_text=lambda: 'scratch'))
        own = 'private.ACME.notifications.legion.acme.wake'
        peer = 'private.PEER.notifications.legion.peer.wake'
        stored = []

        def http(url, timeout):
            if url.endswith('/varz'):
                value = {'server_name': args.scratch_name, 'port': 4222}
            else:
                value = {'total': 1, 'connections': [{'name': 'legion-daemon ACME legion@' + revision,
                         'authorized_user': 'daemon/' + account, 'account': '$G',
                         'subscriptions_list': [prefix + '.fixture.*' if scoped else '_INBOX.legacy.*']}]}
            return io.BytesIO(json.dumps(value).encode())

        def cli(_args, env, argv):
            subject = argv[-2] if 'request' in argv else argv[-1]
            if env.get('NATS_USER') == 'service':
                action = 'Subscription' if 'subscribe' in argv else 'Publish'
                return subprocess.CompletedProcess(argv, 1 if foreign_refused else 0, '',
                           f'Permissions Violation for {action} to "{subject}"' if foreign_refused else '')
            if subject.startswith('$JS.API.STREAM.INFO.'):
                value = {'state': {'messages': len(stored)}}
            elif subject.startswith('$JS.API.CONSUMER.INFO.'):
                value = {'config': {'filter_subject': own}, 'ack_floor': {'stream_seq': len(stored)}}
            elif subject.endswith('.' + peer):
                value = stored[0]
            else:
                stored.append(json.loads(argv[-1]))
                value = {'stream': 'ENVOY_NOTIFICATIONS', 'seq': len(stored)}
            return subprocess.CompletedProcess(argv, 0, json.dumps(value), '')

        stdout = io.StringIO()
        with patch.object(proof.urllib.request, 'build_opener', return_value=SimpleNamespace(open=http)), \
             patch.object(proof, 'run', side_effect=cli), patch('sys.stdout', stdout):
            proof.prove(args)
        return json.loads(stdout.getvalue()), stored

    def test_pass_requires_own_delivery_and_foreign_refusals(self):
        verdict, stored = self.run_proof()
        self.assertEqual(verdict['wake_acknowledged_through'], 2)
        self.assertEqual(verdict['foreign_wake_read'], 'refused')
        self.assertEqual(verdict['foreign_reply_subscription'], 'refused')
        self.assertEqual([m['topic'] for m in stored], ['private.PEER.notifications.legion.peer.wake',
                                                         'private.ACME.notifications.legion.acme.wake'])

    def test_old_release_without_scoped_replies_fails(self):
        with self.assertRaisesRegex(ValueError, 'did not subscribe for replies under its scoped inbox'):
            self.run_proof(scoped=False)

    def test_foreign_read_that_was_not_refused_fails(self):
        with self.assertRaisesRegex(ValueError, 'no broker permission refusal for Publish'):
            self.run_proof(foreign_refused=False)

    def test_non_loopback_address_fails_before_scratch_requests(self):
        with self.assertRaises(ValueError):
            proof.loopback('nats://192.0.2.1:4222', 'nats')


if __name__ == '__main__':
    unittest.main()
