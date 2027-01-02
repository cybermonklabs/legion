"""Check replay transport and action decoding against a loopback gateway."""
import json
import unittest
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from importlib.util import find_spec
from threading import Thread

from replay_gateway import GatewayStop, ReplayGateway

TOKEN = 'synthetic-replay-bearer'
GPT = 'gpt-fixture'
CLAUDE = 'claude-sonnet-fixture'
OPUS = 'claude-opus-fixture'
RESPONSES = '/v1/responses'
CHAT = '/v1/chat/completions'
MESSAGES = '/v1/messages'
BATCHES = MESSAGES + '/batches'
BATCH = 'msgbatch_fixture'
ITEM = f'{BATCHES}/{BATCH}'


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def exchange(self):
        body = self.rfile.read(int(self.headers.get('Content-Length', '0')))
        self.server.calls.append((self.command, self.path, self.headers, body))
        status, headers, payload = self.server.routes.get((self.command, self.path), (404, {}, b''))
        if status is None:
            # Close after receiving the body, without telling the caller whether it ran.
            return
        self.send_response(status)
        for name, value in headers.items():
            self.send_header(name, value)
        self.send_header('Content-Length', str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    do_POST = do_GET = exchange


@contextmanager
def loopback(routes):
    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        server.calls, server.routes = [], routes
        worker = Thread(target=server.serve_forever, kwargs={'poll_interval': .01}, daemon=True)
        worker.start()
        try:
            yield f'http://127.0.0.1:{server.server_port}', server.calls
        finally:
            server.shutdown()
            worker.join()


def reply(payload):
    data = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
    return 200, {'Content-Type': 'application/json'}, data


def event_stream(*events):
    lines = ['data: ' + (value if isinstance(value, str) else json.dumps(value)) for value in events]
    return 200, {'Content-Type': 'text/event-stream; charset=utf-8'}, ('\r\n\r\n'.join(lines) + '\r\n\r\n').encode()


def responses_output(model=GPT):
    return {'id': 'resp_fixture', 'object': 'response', 'model': model, 'status': 'completed',
            'output': [{'type': 'reasoning', 'summary': []},
                       {'type': 'function_call', 'name': 'lookup', 'arguments': '{"item":7}', 'status': 'completed'},
                       {'type': 'message', 'role': 'assistant',
                        'content': [{'type': 'output_text', 'text': 'Later text is not the action.'}]}],
            'usage': {'input_tokens': 16, 'output_tokens': 9, 'total_tokens': 25,
                      'input_tokens_details': {'cached_tokens': 4, 'private': 'omit'},
                      'bogus': 'omit'}}


def chat_chunk(choices, *, model=GPT, **fields):
    return {'id': 'chatcmpl_fixture', 'object': 'chat.completion.chunk', 'model': model,
            'choices': choices, **fields}


def chat_delta(delta, reason=None):
    return {'index': 0, 'delta': delta, 'finish_reason': reason}


def message(model, blocks, reason='end_turn'):
    return {'id': 'msg_fixture', 'type': 'message', 'role': 'assistant', 'model': model, 'content': blocks,
            'stop_reason': reason, 'stop_sequence': None, 'usage': {'input_tokens': 18, 'output_tokens': 6}}


class ReplayLiveTest(unittest.TestCase):
    def test_responses_sends_original_bytes_and_returns_only_first_action(self):
        original = b'{ "model" : "gpt-fixture", "input": "Ask  \\u003f", "stream":true }\n'
        envelope = responses_output()
        events = event_stream({'type': 'response.created', 'response': {'model': GPT}},
                              {'type': 'response.completed', 'response': envelope})
        with loopback({('POST', RESPONSES): events}) as (base, calls):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                original, {'content-type': 'application/json; charset=UTF-8', 'openai-beta': 'fixture=One, two'},
                'openai-responses', GPT)
        [(method, path, headers, body)] = calls
        self.assertEqual((method, path, body), ('POST', RESPONSES, original))
        self.assertEqual(headers['Content-Type'], 'application/json; charset=UTF-8')
        self.assertEqual(headers['OpenAI-Beta'], 'fixture=One, two')
        self.assertEqual(headers['Authorization'], 'Bearer ' + TOKEN)
        self.assertIsNone(headers['X-Api-Key'])
        self.assertEqual(row, {'status': 'ok', 'model': GPT, 'action': row['action'], 'response_id': 'resp_fixture',
                               'usage': {'input_tokens': 16, 'output_tokens': 9, 'total_tokens': 25,
                                         'input_tokens_details': {'cached_tokens': 4}}})
        self.assertEqual(json.loads(row['action']), {'name': 'lookup', 'arguments': {'item': 7}})

    def test_chat_stream_assembles_only_first_tool_and_keeps_final_usage(self):
        stream = event_stream(
            chat_chunk([chat_delta({'role': 'assistant', 'content': ''})]),
            chat_chunk([chat_delta({'tool_calls': [
                {'index': 0, 'id': 'call_first', 'type': 'function',
                 'function': {'name': 'lookup', 'arguments': '{"item":'}},
                {'index': 1, 'id': 'call_later', 'type': 'function',
                 'function': {'name': 'later', 'arguments': '{}'}}]})]),
            chat_chunk([chat_delta({'tool_calls': [
                {'index': 0, 'function': {'arguments': '7}'}},
                {'index': 1, 'function': {'arguments': 'ignored'}}]})]),
            chat_chunk([chat_delta({}, 'tool_calls')]),
            chat_chunk([], usage={'prompt_tokens': 11, 'completion_tokens': 4, 'total_tokens': 15,
                                  'prompt_tokens_details': {'cached_tokens': 3}, 'input_tokens': True}),
            '[DONE]',
        )
        with loopback({('POST', CHAT): stream}) as (base, calls):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                b'{"model":"gpt-fixture","messages":[],"stream":true}', {}, 'openai-completions', GPT)
        self.assertEqual([path for _, path, _, _ in calls], [CHAT])
        self.assertEqual((row['status'], row['model']), ('ok', GPT))
        self.assertEqual(row['response_id'], 'chatcmpl_fixture')
        self.assertEqual(json.loads(row['action']), {'name': 'lookup', 'arguments': {'item': 7}})
        self.assertEqual(row['usage'], {'prompt_tokens': 11, 'completion_tokens': 4, 'total_tokens': 15,
                                        'prompt_tokens_details': {'cached_tokens': 3}})

    def test_chat_json_returns_the_message_without_later_tool_calls(self):
        answer = {'id': 'chatcmpl_fixture', 'object': 'chat.completion', 'model': GPT,
                  'choices': [{'index': 0, 'finish_reason': 'tool_calls', 'message': {
                      'role': 'assistant', 'content': 'First text.',
                      'tool_calls': [{'type': 'function', 'function': {'name': 'later', 'arguments': '{}'}}]}}]}
        with loopback({('POST', CHAT): reply(answer)}) as (base, _):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                b'{"model":"gpt-fixture","messages":[]}', {}, 'openai-completions', GPT)
        self.assertEqual((row['status'], row['action']), ('ok', 'First text.'))

    def test_chat_json_with_null_content_returns_the_first_tool_call(self):
        answer = {'id': 'chatcmpl_fixture', 'object': 'chat.completion', 'model': GPT,
                  'choices': [{'index': 0, 'finish_reason': 'tool_calls', 'message': {
                      'role': 'assistant', 'content': None, 'tool_calls': [
                          {'type': 'function', 'function': {'name': 'first', 'arguments': '{}'}},
                          {'type': 'function', 'function': {'name': 'later', 'arguments': '{"n":5}'}}]}}]}
        with loopback({('POST', CHAT): reply(answer)}) as (base, _):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                b'{"model":"gpt-fixture","messages":[]}', {}, 'openai-completions', GPT)
        self.assertEqual(row['status'], 'ok')
        self.assertEqual(json.loads(row['action']), {'name': 'first', 'arguments': {}})

    def test_opus_live_override_keeps_supported_live_options_and_same_wire_bytes(self):
        body = (b'{"model":"claude-opus-fixture","max_tokens":128,"messages":[],'
                b'"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]}}')
        heads = {'anthropic-beta': 'context-management-2025-06-27'}
        with loopback({('POST', MESSAGES): reply(message(OPUS, [{'type': 'text', 'text': 'First.'}]))}) as (base, calls):
            client = ReplayGateway(base, lambda: TOKEN)
            self.assertEqual(client.sample(body, heads, 'anthropic-messages', OPUS)['status'], 'batch_required')
            row = client.sample(body, heads, 'anthropic-messages', OPUS, allow_live_anthropic=True)
        self.assertEqual(row['action'], 'First.')
        self.assertEqual(len(calls), 1)
        _, _, headers, sent = calls[0]
        self.assertEqual(sent, body)
        self.assertEqual(headers['anthropic-beta'], heads['anthropic-beta'])

    def test_anthropic_stream_collects_first_text_block_and_final_usage(self):
        stream = event_stream(
            {'type': 'message_start', 'message': message(CLAUDE, [], None)},
            {'type': 'content_block_start', 'index': 0, 'content_block': {'type': 'thinking', 'thinking': ''}},
            {'type': 'content_block_delta', 'index': 0, 'delta': {'type': 'thinking_delta', 'thinking': 'omit'}},
            {'type': 'content_block_stop', 'index': 0},
            {'type': 'content_block_start', 'index': 1, 'content_block': {'type': 'text', 'text': ''}},
            {'type': 'content_block_delta', 'index': 1, 'delta': {'type': 'text_delta', 'text': 'First'}},
            {'type': 'content_block_delta', 'index': 1, 'delta': {'type': 'text_delta', 'text': ' text.'}},
            {'type': 'content_block_stop', 'index': 1},
            {'type': 'content_block_start', 'index': 2, 'content_block': {
                'type': 'tool_use', 'id': 'toolu_later', 'name': 'later', 'input': {}}},
            {'type': 'content_block_stop', 'index': 2},
            {'type': 'message_delta', 'delta': {'stop_reason': 'tool_use', 'stop_sequence': None},
             'usage': {'output_tokens': 12}},
            {'type': 'message_stop'},
        )
        original = b'{ "model": "claude-sonnet-fixture", "stream":true,"messages":[] }'
        with loopback({('POST', MESSAGES): stream}) as (base, calls):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                original, {'anthropic-version': '2023-06-01', 'anthropic-beta': 'fixture-one,fixture-two'},
                'anthropic-messages', CLAUDE)
        [(_, path, headers, body)] = calls
        self.assertEqual((path, body), (MESSAGES, original))
        self.assertEqual(headers['Anthropic-Beta'], 'fixture-one,fixture-two')
        self.assertEqual(headers['Anthropic-Version'], '2023-06-01')
        self.assertEqual(row, {'status': 'ok', 'action': 'First text.', 'model': CLAUDE, 'response_id': 'msg_fixture',
                               'usage': {'input_tokens': 18, 'output_tokens': 12}})

    def test_anthropic_stream_assembles_first_tool_arguments(self):
        stream = event_stream(
            {'type': 'message_start', 'message': message(CLAUDE, [], None)},
            {'type': 'content_block_start', 'index': 0, 'content_block': {
                'type': 'tool_use', 'id': 'toolu_fixture', 'name': 'lookup', 'input': {}}},
            {'type': 'content_block_delta', 'index': 0, 'delta': {'type': 'input_json_delta', 'partial_json': '{"n":'}},
            {'type': 'content_block_delta', 'index': 0, 'delta': {'type': 'input_json_delta', 'partial_json': '9}'}},
            {'type': 'content_block_stop', 'index': 0},
            {'type': 'message_delta', 'delta': {'stop_reason': 'tool_use'}, 'usage': {'output_tokens': 12}},
            {'type': 'message_stop'},
        )
        with loopback({('POST', MESSAGES): stream}) as (base, _):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                b'{"model":"claude-sonnet-fixture","stream":true}', {}, 'anthropic-messages', CLAUDE)
        self.assertEqual(row['status'], 'ok')
        self.assertEqual(json.loads(row['action']), {'name': 'lookup', 'arguments': {'n': 9}})

    def test_gateway_neither_follows_redirects_nor_retries_ambiguous_failures(self):
        for response, status in [((307, {'Location': '/redirect-target'}, b''), 'http_307'),
                                 ((503, {}, b'synthetic response text'), 'http_503'),
                                 ((None, {}, b''), 'transport_error')]:
            with self.subTest(status=status), loopback({('POST', RESPONSES): response}) as (base, calls):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"gpt-fixture","input":"hello"}', {}, 'openai-responses', GPT)
                expected = {'status': status, 'action': None, 'model': None, 'usage': {}}
                if response[0] is not None:
                    expected['http_status'] = response[0]
                self.assertEqual(row, expected)
                self.assertEqual([(method, path) for method, path, _, _ in calls], [('POST', RESPONSES)])

    def test_incompatible_requests_never_get_a_credential_or_hit_the_network(self):
        def no_credential():
            self.fail('invalid request fetched the runtime credential')

        for body, headers, api, model, status in (
            (b'{"model":"gpt-fixture"}', {}, 'openai-codex-responses', GPT, 'unsupported_api'),
            (b'{"model":"other"}', {}, 'openai-responses', GPT, 'request_model_mismatch'),
            (b'{"model":"gpt-fixture"}', {'Host': 'fixture.invalid'}, 'openai-responses', GPT, 'invalid_headers'),
            (b'{"model":"gpt-fixture","tools":[{"type":"web_search"}]}', {}, 'openai-responses', GPT,
             'unsupported_tool'),
            (b'{"model":"gpt-fixture","input":[{"type":"additional_tools","tools":[{"type":"mcp"}]}]}',
             {}, 'openai-responses', GPT, 'unsupported_tool'),
            (b'{"model":"claude-opus-fixture"}', {}, 'anthropic-messages', OPUS, 'batch_required'),
            (b'{"model":"claude-opus-fixture"}', {}, 'openai-completions', OPUS, 'model_api_mismatch'),
        ):
            with self.subTest(status=status), loopback({}) as (base, calls):
                row = ReplayGateway(base, no_credential).sample(body, headers, api, model)
                self.assertEqual((row['status'], row['action']), (status, None))
                self.assertEqual(calls, [])
        for base in ('https://user@fixture.invalid', 'https://fixture.invalid/v1', 'http://fixture.invalid'):
            with self.subTest(base=base), self.assertRaises(GatewayStop) as caught:
                ReplayGateway(base, no_credential)
            self.assertEqual(caught.exception.reason, 'invalid_gateway_url')

    def test_unsafe_wire_payloads_are_refused_before_authentication_or_send(self):
        from replay_gateway import validate_replay_payload

        def no_credential():
            self.fail('unsafe wire request read a credential')

        for api, model, fields, status in (
            ('anthropic-messages', OPUS, {'mcp_servers': [{'type': 'url', 'url': 'https://fixture.invalid/mcp'}]},
             'unsupported_tool'),
            ('anthropic-messages', OPUS, {'container': 'fixture-runtime'}, 'unsupported_tool'),
            ('anthropic-messages', OPUS, {'tools': [{'type': 'mcp_toolset'}]}, 'unsupported_tool'),
            ('openai-completions', GPT, {'web_search_options': {}}, 'unsupported_tool'),
            ('openai-completions', GPT, {'tools': [{'type': 'custom'}]}, 'unsupported_tool'),
            ('openai-responses', GPT, {'prompt': {'id': 'pmpt_fixture'}}, 'unsupported_provider_state'),
            ('openai-responses', GPT, {'conversation': 'conv_fixture'}, 'unsupported_provider_state'),
            ('openai-responses', GPT, {'previous_response_id': 'resp_before'}, 'unsupported_provider_state'),
            ('openai-responses', GPT, {'input': [{'type': 'item_reference', 'id': 'item_fixture'}]},
             'unsupported_provider_state'),
            ('openai-responses', GPT, {'input': [{'type': 'mcp_list_tools', 'id': 'mcpl_fixture'}]}, 'unsupported_tool'),
            ('openai-responses', GPT, {'input': [{'type': 'mcp_approval_response', 'approval_request_id': 'fixture'}]},
             'unsupported_tool'),
            ('openai-responses', GPT, {'background': True}, 'unsupported_provider_state'),
            ('openai-responses', GPT, {'background': 0}, 'unsupported_provider_state'),
        ):
            with self.subTest(api=api, fields=tuple(fields), status=status), loopback({}) as (base, calls):
                payload = {'model': model, **fields}
                with self.assertRaises(GatewayStop) as stopped:
                    validate_replay_payload(payload, api)
                self.assertEqual(stopped.exception.reason, status)
                result = ReplayGateway(base, no_credential).sample(
                    json.dumps(payload).encode(), {}, api, model, allow_live_anthropic=True)
                self.assertEqual((result['status'], result['action']), (status, None))
                self.assertEqual(calls, [])

    def test_fresh_responses_request_keeps_local_tool_history(self):
        from replay_gateway import validate_replay_payload

        payload = {'model': GPT, 'store': False, 'background': False,
                   'tools': [{'type': 'function', 'name': 'lookup', 'parameters': {'type': 'object'}}],
                   'input': [{'role': 'user', 'content': 'Look up one fixture.'},
                             {'type': 'function_call', 'id': 'fc_fixture', 'call_id': 'call_fixture',
                              'name': 'lookup', 'arguments': '{}'},
                             {'type': 'function_call_output', 'call_id': 'call_fixture', 'output': '7'}]}
        body = json.dumps(payload).encode()
        validate_replay_payload(payload, 'openai-responses')
        with loopback({('POST', RESPONSES): reply(responses_output())}) as (base, calls):
            row = ReplayGateway(base, lambda: TOKEN).sample(body, {}, 'openai-responses', GPT)
        self.assertEqual(row['status'], 'ok')
        self.assertEqual([call[3] for call in calls], [body])

    def test_live_http_errors_keep_categorical_reason_and_status_without_body(self):
        refused = {'type': 'error', 'error': {'type': 'refusal', 'message': TOKEN}}
        for code, data, reason in (
            (400, refused, 'gateway_refusal'),
            (403, {'error': {'type': 'invalid_request_error', 'code': 'request_refused', 'message': TOKEN}},
             'gateway_refusal'),
            (400, {'error': {'type': 'invalid_request_error', 'message': 'Prompt is too long: ' + TOKEN}},
             'context_limit'),
            (400, {'error': {'type': 'invalid_request_error', 'code': 'context_length_exceeded', 'message': TOKEN}},
             'context_limit'),
            (422, {'error': {'type': 'invalid_request_error', 'message': TOKEN}}, 'http_422'),
            (400, b' ' * 8192 + json.dumps(refused).encode(), 'http_400'),
        ):
            _, headers, raw = reply(data)
            with self.subTest(code=code, reason=reason), loopback({('POST', RESPONSES): (code, headers, raw)}) as (
                base, calls,
            ):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"gpt-fixture","input":"hello"}', {}, 'openai-responses', GPT)
            self.assertEqual(row, {'status': reason, 'http_status': code, 'action': None, 'model': None, 'usage': {}})
            self.assertEqual([(method, path) for method, path, _, _ in calls], [('POST', RESPONSES)])

    def test_live_anthropic_message_stops_are_not_gateway_refusals(self):
        for stop, expected in (('refusal', 'model_refusal'), ('model_context_window_exceeded', 'context_limit'),
                               ('max_tokens', 'incomplete_response')):
            result = reply(message(CLAUDE, [{'type': 'text', 'text': TOKEN}], stop))
            with self.subTest(stop=stop), loopback({('POST', MESSAGES): result}) as (base, _):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"claude-sonnet-fixture","messages":[]}', {}, 'anthropic-messages', CLAUDE)
            self.assertEqual((row['status'], row['action'], row['response_id']), (expected, None, 'msg_fixture'))
            self.assertNotIn(TOKEN, str(row))

    def test_live_stream_errors_distinguish_gateway_and_model_refusals(self):
        for stream, expected in (
            (event_stream({'type': 'error', 'error': {'type': 'refusal', 'message': TOKEN}}), 'gateway_refusal'),
            (event_stream(chat_chunk([chat_delta({'role': 'assistant', 'refusal': TOKEN})]),
                          chat_chunk([chat_delta({}, 'stop')]), '[DONE]'), 'model_refusal'),
            (event_stream(chat_chunk([chat_delta({}, 'content_filter')]), '[DONE]'), 'model_refusal'),
        ):
            with self.subTest(expected=expected), loopback({('POST', CHAT): stream}) as (base, _):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"gpt-fixture","stream":true}', {}, 'openai-completions', GPT)
            self.assertEqual((row['status'], row['action']), (expected, None))
            self.assertNotIn(TOKEN, str(row))

    def test_missing_malformed_or_reflected_response_id_does_not_escape(self):
        for ident in (None, {'id': TOKEN}, 'resp_line\nbreak', 'resp_' + TOKEN, 'resp_' + 'a' * 129):
            output = {**responses_output(), 'id': ident}
            with self.subTest(ident=ident), loopback({('POST', RESPONSES): reply(output)}) as (base, _):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"gpt-fixture","input":"hello"}', {}, 'openai-responses', GPT)
            self.assertEqual(row['status'], 'ok')
            self.assertNotIn('response_id', row)

    def test_incompatible_or_failed_response_never_yields_an_action(self):
        for response, status in (
            (reply(responses_output(model='different-gpt')), 'model_mismatch'),
            (reply(b'not JSON: synthetic private response'), 'invalid_json'),
            (reply(message(GPT, [{'type': 'text', 'text': 'Not a Responses reply.'}])), 'invalid_response'),
            (reply({**responses_output(), 'status': 'incomplete'}), 'incomplete_response'),
            (reply({**responses_output(), 'status': 'incomplete', 'incomplete_details': {'reason': 'content_filter'}}),
             'model_refusal'),
            (reply({**responses_output(), 'output': [{'type': 'function_call', 'name': 'lookup', 'arguments': '{'}]}),
             'invalid_json'),
            (reply({**responses_output(), 'output': [{'type': 'message', 'role': 'assistant',
                                                     'content': [{'type': 'refusal', 'refusal': 'Not for scoring.'}]}]}),
             'model_refusal'),
            (reply({**responses_output(), 'status': 'failed', 'error': {
                'code': 'context_length_exceeded', 'message': TOKEN}}), 'context_limit'),
            (reply({**responses_output(), 'output': [{'type': 'message', 'role': 'assistant',
                                                     'content': [{'type': 'output_text', 'text': TOKEN}]}]}),
             'invalid_response'),
        ):
            with self.subTest(status=status), loopback({('POST', RESPONSES): response}) as (base, _):
                row = ReplayGateway(base, lambda: TOKEN).sample(
                    b'{"model":"gpt-fixture","input":"hello"}', {}, 'openai-responses', GPT)
                self.assertEqual((row['status'], row['action']), (status, None))
                self.assertNotIn(TOKEN, str(row))
                self.assertNotIn('synthetic private response', str(row))

    def test_chat_stream_needs_complete_terminal_even_after_valid_text(self):
        stream = event_stream(chat_chunk([chat_delta({'content': 'Do not count.'})]),
                              chat_chunk([chat_delta({}, 'stop')]))
        with loopback({('POST', CHAT): stream}) as (base, _):
            row = ReplayGateway(base, lambda: TOKEN).sample(
                b'{"model":"gpt-fixture","stream":true}', {}, 'openai-completions', GPT)
        self.assertEqual((row['status'], row['action']), ('incomplete_response', None))


def batch_status(status, url=None):
    at = '2000-01-01T00:00:00Z'
    return {'id': BATCH, 'type': 'message_batch', 'processing_status': status, 'results_url': url,
            'created_at': at, 'expires_at': at, 'ended_at': at if status == 'ended' else None,
            'archived_at': None, 'cancel_initiated_at': None,
            'request_counts': {'processing': 0, 'succeeded': 2, 'errored': 1, 'canceled': 0, 'expired': 0}}


def result_lines(*rows):
    return 200, {'Content-Type': 'application/x-jsonl'}, b''.join(json.dumps(row).encode() + b'\n' for row in rows)


@unittest.skipUnless(find_spec('anthropic') and find_spec('httpx2'), 'install the pinned batch SDK dependencies')
class ReplayBatchTest(unittest.TestCase):
    def test_batch_refuses_unsafe_wire_payload_before_authentication_or_send(self):
        def no_credential():
            self.fail('unsafe batch read a credential')

        good = {'custom_id': 'good', 'params': {'model': OPUS, 'messages': [], 'max_tokens': 64}}
        unsafe = {'custom_id': 'unsafe', 'params': {**good['params'], 'container': 'fixture-runtime'}}
        with loopback({}) as (base, calls), self.assertRaises(GatewayStop) as caught:
            ReplayGateway(base, no_credential).submit_batch([good, unsafe], {})
        self.assertEqual(caught.exception.reason, 'unsupported_tool')
        self.assertEqual(calls, [])

    def test_submit_and_resume_batches_with_the_scoped_sdk(self):
        success = {'custom_id': 'first', 'result': {'type': 'succeeded', 'message': message(OPUS, [
            {'type': 'tool_use', 'id': 'toolu_fixture', 'name': 'lookup', 'input': {'item': 7}},
            {'type': 'text', 'text': 'Later message.'},
        ], 'tool_use')}}
        wrong_model = {'custom_id': 'wrong_model', 'result': {
            'type': 'succeeded', 'message': message(CLAUDE, [{'type': 'text', 'text': 'Wrong route.'}])}}
        failed = {'custom_id': 'errored', 'result': {'type': 'errored', 'error': {
            'type': 'error', 'error': {'type': 'invalid_request_error', 'message': 'Synthetic private error.'}}}}
        routes = {('POST', BATCHES): reply(batch_status('in_progress')),
                  ('GET', ITEM): reply(batch_status('ended', ITEM + '/results')),
                  ('GET', ITEM + '/results'): result_lines(wrong_model, failed, success)}
        params = {'model': OPUS, 'messages': [{'role': 'user', 'content': 'A synthetic input.'}], 'max_tokens': 64,
                  'system': [{'type': 'text', 'text': 'A synthetic instruction.'}]}
        requests = [{'custom_id': name, 'params': params} for name in ('first', 'wrong_model', 'errored')]
        with loopback(routes) as (base, calls):
            batch_id = ReplayGateway(base, lambda: TOKEN).submit_batch(
                requests, {'anthropic-version': '2023-06-01', 'anthropic-beta': 'fixture-beta'})
            self.assertEqual(batch_id, BATCH)
            self.assertEqual(ReplayGateway(base, lambda: TOKEN).batch_status(batch_id), 'ended')
            rows = ReplayGateway(base, lambda: TOKEN).batch_results(batch_id, OPUS)
        self.assertEqual([(method, path) for method, path, _, _ in calls],
                         [('POST', BATCHES), ('GET', ITEM), ('GET', ITEM), ('GET', ITEM + '/results')])
        self.assertEqual(json.loads(calls[0][3]), {'requests': requests})
        self.assertEqual(calls[0][2]['Anthropic-Beta'], 'fixture-beta')
        for _, _, headers, _ in calls:
            self.assertEqual(headers.get_all('Anthropic-Version'), ['2023-06-01'])
            self.assertEqual(headers['Authorization'], 'Bearer ' + TOKEN)
            self.assertIsNone(headers['X-Api-Key'])
        self.assertEqual(set(rows), {'first', 'wrong_model', 'errored'})
        self.assertEqual((rows['first']['status'], rows['first']['model']), ('ok', OPUS))
        self.assertEqual(json.loads(rows['first']['action']), {'name': 'lookup', 'arguments': {'item': 7}})
        self.assertEqual(rows['first']['usage'], {'input_tokens': 18, 'output_tokens': 6})
        self.assertEqual(rows['first']['response_id'], 'msg_fixture')
        self.assertEqual((rows['wrong_model']['status'], rows['wrong_model']['action']), ('model_mismatch', None))
        self.assertEqual((rows['errored']['status'], rows['errored']['action']), ('batch_request_failed', None))
        self.assertNotIn('Synthetic private error.', str(rows))

    def test_batch_items_distinguish_refusals_from_context_limit_and_keep_successes(self):
        def error_row(ident, kind, **fields):
            return {'custom_id': ident, 'result': {'type': 'errored', 'error': {
                'type': 'error', 'error': {'type': kind, 'message': TOKEN, **fields}}}}

        rows = (
            error_row('gateway', 'refusal', code='request_refused'),
            error_row('context', 'invalid_request_error', message='prompt is too long: ' + TOKEN),
            {'custom_id': 'model', 'result': {
                'type': 'succeeded', 'message': message(OPUS, [{'type': 'text', 'text': TOKEN}], 'refusal')}},
            {'custom_id': 'ok', 'result': {'type': 'succeeded', 'message': {
                **message(OPUS, [{'type': 'text', 'text': 'First.'},
                                 {'type': 'tool_use', 'id': 'toolu_later', 'name': 'later', 'input': {}}], 'tool_use'),
                'id': 'msg_' + TOKEN}}},
        )
        ended = batch_status('ended', ITEM + '/results')
        ended['request_counts'].update(succeeded=2, errored=2)
        routes = {('GET', ITEM): reply(ended), ('GET', ITEM + '/results'): result_lines(*rows)}
        with loopback(routes) as (base, _):
            results = ReplayGateway(base, lambda: TOKEN).batch_results(BATCH, OPUS)
        self.assertEqual({key: (value['status'], value['action']) for key, value in results.items()}, {
            'gateway': ('gateway_refusal', None), 'context': ('context_limit', None), 'model': ('model_refusal', None),
            'ok': ('ok', 'First.'),
        })
        self.assertEqual(results['model']['response_id'], 'msg_fixture')
        self.assertNotIn('response_id', results['ok'])
        self.assertNotIn(TOKEN, str(results))

    def test_batch_results_refuses_a_provider_supplied_url_outside_its_scope(self):
        with (loopback({('GET', ITEM): reply(batch_status('ended', '/not-the-results'))}) as (base, calls),
              self.assertRaises(GatewayStop) as caught):
            ReplayGateway(base, lambda: TOKEN).batch_results(BATCH, OPUS)
        self.assertEqual(caught.exception.reason, 'invalid_batch_results_url')
        self.assertEqual([(method, path) for method, path, _, _ in calls], [('GET', ITEM)])

    def test_batch_submit_does_not_resend_after_redirect(self):
        with (loopback({('POST', BATCHES): (307, {'Location': '/redirect-target'}, b'synthetic error')}) as (base, calls),
              self.assertRaises(GatewayStop) as caught):
            ReplayGateway(base, lambda: TOKEN).submit_batch([{'custom_id': 'first', 'params': {
                'model': 'claude-fable-fixture', 'messages': [], 'max_tokens': 64}}], {})
        self.assertEqual(caught.exception.reason, 'http_307')
        self.assertEqual(caught.exception.http_status, 307)
        self.assertEqual([(method, path) for method, path, _, _ in calls], [('POST', BATCHES)])


if __name__ == '__main__':
    unittest.main()
