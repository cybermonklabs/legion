import json
import os
import shutil
import subprocess
import sys
import unittest
from copy import deepcopy
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from native_replay import reconstruct_native
from rerun import RequestCapture, Uncaptured

ORIGIN = 'https://replay.invalid'
MODEL = 'claude-opus-5-5'
AT = '2000-01-01T00:00:00Z'
PROMPT = ['Fixture policy: use café labels.', 'Independent fixture instruction.']


def encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':')).encode()


def case_for(journal, line=2):
    return {
        'journal': str(journal), 'entry_id': 'turn', 'session_id': 'fixture', 'decisive_raw_line': line,
        'provider_options': {
            'api': 'anthropic-messages', 'provider': 'anthropic', 'model': MODEL,
            'headers': {'anthropic-version': '2023-06-01'},
            'body': {'stream': False, 'max_tokens': 128},
            'prompt_format': 'system', 'developer_messages': 'user',
        },
        'proof': {'prompt_sha256': sha256(encode(PROMPT)).hexdigest(), 'loaded_passages': list(PROMPT)},
    }


class CallerTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.journal = self.root / 'journal with spaces.jsonl'
        self.journal.touch()
        self.case = case_for(self.journal)

    def reconstruct(self, *, origin=ORIGIN):
        return reconstruct_native(self.case, origin, omp_root=self.root, bun=sys.executable)

    def test_rejects_nonphysical_cut_before_launch(self):
        for value in (True, 1, -1, '2', 2**53):
            with self.subTest(value=value), patch('native_replay.subprocess.run') as launch:
                self.case['decisive_raw_line'] = value
                with self.assertRaisesRegex(Uncaptured, 'ancestry_incomplete'):
                    self.reconstruct()
                launch.assert_not_called()

    def test_requires_nonempty_passages_and_exact_sha_format(self):
        for key, value in [('loaded_passages', []), ('loaded_passages', ['  ']), ('prompt_sha256', 'bad')]:
            with self.subTest(key=key, value=value):
                self.case = case_for(self.journal)
                self.case['proof'][key] = value
                with self.assertRaisesRegex(Uncaptured, 'proof_missing'):
                    self.reconstruct()
                del self.case['proof'][key]
                with self.assertRaisesRegex(Uncaptured, 'proof_missing'):
                    self.reconstruct()

    def test_rejects_mismatched_optional_binding(self):
        for container in ('proof', 'provider_options'):
            for field in ('session_id', 'decisive_id'):
                with self.subTest(container=container, field=field):
                    self.case = case_for(self.journal)
                    self.case[container][field] = 'not-this-entry'
                    with self.assertRaisesRegex(Uncaptured, 'binding_mismatch'):
                        self.reconstruct()

    def test_refuses_secret_headers_and_passages_without_echoing(self):
        credential = 'Bearer ' + 'x' * 32
        self.case['provider_options']['headers']['authorization'] = credential
        with self.assertRaisesRegex(Uncaptured, '^content_sensitive$'):
            self.reconstruct()
        self.case = case_for(self.journal)
        self.case['proof']['loaded_passages'] = [credential]
        with self.assertRaisesRegex(Uncaptured, '^content_sensitive$'):
            self.reconstruct()

    def test_refuses_route_with_credentials_or_path(self):
        for suffix in ('/v1/messages', '?name=value', '#anchor', '\n', ' '):
            with self.subTest(suffix=suffix), self.assertRaisesRegex(Uncaptured, 'origin_invalid'):
                self.reconstruct(origin=ORIGIN + suffix)
        with self.assertRaisesRegex(Uncaptured, 'origin_invalid'):
            self.reconstruct(origin='https://user:password@replay.invalid')

    def test_refuses_replay_when_linux_namespace_tool_is_absent(self):
        with (patch('native_replay.shutil.which', return_value=None),
              patch('native_replay.subprocess.run') as launch):
            with self.assertRaisesRegex(Uncaptured, 'native_isolation_unavailable'):
                self.reconstruct()
            launch.assert_not_called()

    def test_failed_isolation_never_retries_unisolated(self):
        for launcher in (FileNotFoundError(), subprocess.CompletedProcess([], 1, b'private details')):
            with self.subTest(launcher=type(launcher).__name__):
                kwargs = {'side_effect': launcher} if isinstance(launcher, OSError) else {'return_value': launcher}
                with (patch('native_replay.sys.platform', 'linux'),
                      patch('native_replay.shutil.which', return_value='/usr/bin/unshare'),
                      patch('native_replay.subprocess.run', **kwargs) as launch):
                    with self.assertRaisesRegex(Uncaptured, '^native_launch_failed$'):
                        self.reconstruct()
                    self.assertEqual(launch.call_count, 1)
                    self.assertEqual(launch.call_args.kwargs['env'], {})
                    self.assertEqual(launch.call_args.kwargs['stderr'], subprocess.DEVNULL)
                    self.assertEqual(launch.call_args.args[0][:5],
                                     ['/usr/bin/unshare', '--user', '--map-root-user', '--net', '--'])

    def test_does_not_echo_an_unknown_child_response(self):
        reply = subprocess.CompletedProcess([], 0, b'excluded\nprivate child output')
        with (
            patch('native_replay.sys.platform', 'linux'),
            patch('native_replay.shutil.which', return_value='/usr/bin/unshare'),
            patch('native_replay.subprocess.run', return_value=reply),
            self.assertRaisesRegex(Uncaptured, '^native_bridge_error$'),
        ):
            self.reconstruct()


class NativeSmokeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root, bun = os.environ.get('NATIVE_REPLAY_OMP_ROOT'), os.environ.get('NATIVE_REPLAY_BUN')
        if not root and not bun:
            raise unittest.SkipTest('set both NATIVE_REPLAY_OMP_ROOT and NATIVE_REPLAY_BUN to run native controls')
        if not root or not bun:
            raise ValueError('native controls require both Oh My Pi and Bun pins')
        unshare = shutil.which('unshare', path=os.defpath)
        executable = shutil.which(bun)
        if not unshare or not executable:
            raise ValueError('native controls require Linux unshare and the pinned Bun executable')
        cls.root, cls.bun = Path(root), str(Path(executable).resolve())
        with TemporaryDirectory() as work:
            cls.digest = subprocess.check_output(
                [unshare, '--user', '--map-root-user', '--net', '--', cls.bun,
                 '--no-install', '--no-env-file', '-e',
                 ('const blocks = JSON.parse(await Bun.stdin.text()); '
                  'let digest = BigInt(blocks.length); '
                  'for (const block of blocks) digest = Bun.hash.wyhash(block, digest); '
                  'console.log(digest.toString(16));')],
                cwd=work, input=encode(PROMPT), stderr=subprocess.DEVNULL, env={}, timeout=10,
            ).decode().strip()

    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.journal = Path(directory.name) / 'fixture journal.jsonl'
        self.rows = self.entries()

    def entries(self):
        def record(kind, ident, parent, **detail):
            return dict(type=kind, id=ident, parentId=parent, timestamp=AT, **detail)

        def assistant(content, stop='toolUse', **detail):
            usage = {
                'input': 1, 'output': 1, 'cacheRead': 0, 'cacheWrite': 0, 'totalTokens': 2,
                'cost': {'input': 0, 'output': 0, 'cacheRead': 0, 'cacheWrite': 0, 'total': 0},
            }
            return dict(role='assistant', content=content, provider='anthropic', api='anthropic-messages',
                        model=MODEL, stopReason=stop, usage=usage, timestamp=3, **detail)

        title = {'type': 'title', 'v': 1, 'title': 'Synthetic title', 'source': 'user', 'updatedAt': AT, 'pad': ''}
        title['pad'] = ' ' * (255 - len(encode(title)))
        required = {
            'type': 'object', 'properties': {'key': {'type': 'string'}}, 'required': ['key'],
            'additionalProperties': False,
        }
        optional = {
            'type': 'object', 'properties': {f'item{i}': {'type': 'string'} for i in range(25)},
            'required': [], 'additionalProperties': False,
        }
        names = ['edit', 'python']
        return [
            title,
            {'type': 'session', 'id': 'fixture', 'version': 3, 'timestamp': AT, 'cwd': '/fixture'},
            record('custom', 'marker', None, customType='system-prompt-digest', data=self.digest),
            record('custom', 'prompt', 'marker', customType='system-prompt',
                   data={'digest': self.digest, 'blocks': PROMPT}),
            record('custom', 'tools', 'prompt', customType='tool-definitions', data=[
                {'name': 'edit', 'description': 'Small fixture declaration.', 'parameters': required, 'strict': True},
                {'name': 'python', 'description': 'Large fixture declaration.', 'parameters': optional, 'strict': True},
            ]),
            record('message', 'old', 'tools', message={'role': 'user', 'content': 'Discarded history.', 'timestamp': 1}),
            record('compaction', 'cut', 'old', summary='Literal compaction summary.', firstKeptEntryId='old',
                   tokensBefore=9),
            record('message', 'question', 'cut', message={'role': 'user', 'content': 'Fix the note.', 'timestamp': 2}),
            record('message', 'call', 'question', message=assistant([
                {'type': 'toolCall', 'id': 'call_fixture', 'name': 'edit', 'arguments': {'key': 'note'}},
            ])),
            record('message', 'result', 'call', message={
                'role': 'toolResult', 'toolCallId': 'call_fixture', 'toolName': 'edit',
                'content': [{'type': 'text', 'text': 'Original tool output.'}], 'isError': False, 'timestamp': 4,
            }),
            record('custom', 'prune', 'result', customType='tool_result_prune', data={'results': [
                {'entryId': 'result', 'notice': 'Pruned fixture output.', 'prunedAt': 5},
            ]}),
            record('message', 'user', 'prune', message={'role': 'user', 'content': 'Old request.', 'timestamp': 6}),
            record('custom', 'patch', 'user', customType='entry_patch', data={'patches': [
                {'entryId': 'user', 'message': {'content': 'Patched request.'}},
            ]}),
            record('message', 'turn', 'patch', message=assistant([{'type': 'text', 'text': 'Future reply.'}],
                   'stop', requestControls={'messageIndex': 4,
                                            'tools': {'declared': names, 'active': names, 'deferred': []}})),
        ]

    def save(self):
        prefix = b'\n'.join([*(encode(row) for row in self.rows[:-1]),
                             json.dumps(self.rows[-1], indent=2).encode()])
        self.journal.write_bytes(prefix + b'\n\nnot part of this journal cut\n')
        return case_for(self.journal, prefix.count(b'\n') + 1)

    def reconstruct(self, case):
        return reconstruct_native(case, ORIGIN, omp_root=self.root, bun=self.bun)

    def test_binds_native_title_and_spanning_turn_without_future_bytes(self):
        case = self.save()
        request = self.reconstruct(case)
        self.assertIsInstance(request, RequestCapture)
        self.assertEqual((request.api, request.provider, request.model, request.target, request.transport),
                         ('anthropic-messages', 'anthropic', MODEL, ORIGIN + '/v1/messages', 'http'))
        self.assertEqual(request.headers, {'anthropic-version': '2023-06-01'})
        body = json.loads(request.body)
        self.assertEqual(body['system'], [{'type': 'text', 'text': block} for block in PROMPT])
        messages = json.dumps(body['messages'])
        for text in ('Literal compaction summary.', 'Patched request.', 'Pruned fixture output.'):
            self.assertIn(text, messages)
        for text in ('Discarded history.', 'Old request.', 'Original tool output.', 'Future reply.', 'Synthetic title'):
            self.assertNotIn(text, messages)
        for wrong in (-1, 1):
            with self.subTest(offset=wrong), self.assertRaises(Uncaptured):
                self.reconstruct({**case, 'decisive_raw_line': case['decisive_raw_line'] + wrong})

    def test_wrong_session_and_incorrect_passage_or_prompt_proof_are_refused(self):
        case = self.save()
        with self.assertRaisesRegex(Uncaptured, '^ancestry_incomplete$'):
            self.reconstruct({**case, 'session_id': 'other-session'})
        wrong_sha = sha256(encode(['Wrong fixture prompt.'])).hexdigest()
        with self.assertRaisesRegex(Uncaptured, '^proof_mismatch$'):
            self.reconstruct({**case, 'proof': {**case['proof'], 'prompt_sha256': wrong_sha}})
        with self.assertRaisesRegex(Uncaptured, '^passage_missing$'):
            self.reconstruct({**case, 'proof': {**case['proof'], 'loaded_passages': ['Future reply.']}})

    def test_secret_in_a_patched_message_is_refused(self):
        self.rows[-2]['data']['patches'][0]['message']['content'] = 'Bearer ' + 'x' * 32
        with self.assertRaisesRegex(Uncaptured, '^content_sensitive$'):
            self.reconstruct(self.save())

    def test_allow_sensitive_redacts_each_line_the_native_detector_flags(self):
        header, claims = 'eyJhbGciOiJIUzI1NiJ9', 'eyJzdWIiOiIxMjM0NTY3ODkwIn0'
        token = f'{header}.{claims}.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U'
        self.rows[-2]['data']['patches'][0]['message']['content'] = f'Keep this line.\nsession {token}'
        with self.assertRaisesRegex(Uncaptured, '^content_sensitive$'):
            self.reconstruct(self.save())
        body = self.reconstruct({**self.save(), 'allow_sensitive': True}).body.decode()
        self.assertNotIn(token, body)
        self.assertIn('Keep this line.', body)
        self.assertIn('[redacted credential]', body)

    def test_allow_sensitive_redacts_values_under_secret_named_keys(self):
        call = next(row for row in self.rows if row.get('id') == 'call')
        call['message']['content'][0]['arguments'] = {'signature': 'plainvalue', 'key': 'note'}
        with self.assertRaisesRegex(Uncaptured, '^content_sensitive$'):
            self.reconstruct(self.save())
        body = self.reconstruct({**self.save(), 'allow_sensitive': True}).body.decode()
        self.assertNotIn('plainvalue', body)
        self.assertIn('[REDACTED:named_secret]', body)
        self.assertIn('note', body)

    def test_native_strict_optional_budget_is_shared_by_active_and_deferred_tools(self):
        case = self.save()
        options = case['provider_options']
        options['body'].update(thinking={'type': 'adaptive', 'display': 'omitted'}, output_config={'effort': 'high'})
        options['headers']['anthropic-beta'] = 'mid-conversation-tool-changes-2026-07-01'
        active = json.loads(self.reconstruct(case).body)
        self.assertEqual({key: active[key] for key in options['body']}, options['body'])
        edit, python = active['tools']
        self.assertTrue(edit['strict'])
        self.assertTrue(python['strict'])
        schema = python['input_schema']
        self.assertEqual(list(schema['properties']), [f'item{i}' for i in range(25)])
        self.assertEqual(schema['required'], ['item24'])
        self.assertEqual(schema['properties']['item23'], {'type': 'string'})
        self.assertEqual(schema['properties']['item24'], {'anyOf': [{'type': 'string'}, {'type': 'null'}]})
        self.assertNotIn('defer_loading', python)

        roster = self.rows[-1]['message']['requestControls']['tools']
        roster.update(active=['edit'], deferred=['python'])
        deferred_case = self.save()
        deferred_case['provider_options'] = deepcopy(options)
        self.assertEqual(json.loads(self.reconstruct(deferred_case).body)['tools'],
                         [edit, {**python, 'defer_loading': True}])
        del deferred_case['provider_options']['headers']['anthropic-beta']
        with self.assertRaisesRegex(Uncaptured, '^unsupported_tool_roster$'):
            self.reconstruct(deferred_case)


if __name__ == '__main__':
    unittest.main()
