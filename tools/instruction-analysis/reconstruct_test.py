import json
import unittest
from copy import deepcopy
from hashlib import sha256
from pathlib import Path
from tempfile import TemporaryDirectory

from sources import read_rows

BLOCKS = ['Follow the recorded rule.\nUse café spelling.', 'Keep a separate rule.']
ORIGIN = 'https://replay.example.invalid'
SCHEMA = {'type': 'object', 'properties': {'key': {'type': 'string'}}, 'required': ['key'],
          'additionalProperties': False}


def entry(kind, ident, parent=None, **fields):
    return {'type': kind, 'id': ident, 'parentId': parent, 'timestamp': '2000-01-01T00:00:00Z', **fields}


def custom(ident, parent, kind, data):
    return entry('custom', ident, parent, customType=kind, data=data)


def text(value):
    return {'type': 'text', 'text': value}


def fixture(anthropic=False):
    provider = 'anthropic' if anthropic else 'openai'
    api = 'anthropic-messages' if anthropic else 'openai-responses'
    model = 'fixture-claude' if anthropic else 'fixture-gpt'
    route = {'provider': provider, 'api': api, 'model': model}
    call_id = 'toolu_fixture' if anthropic else 'call_fixture|fc_fixture'
    def assistant(ident, parent, content, reason):
        return entry('message', ident, parent, message={
            'role': 'assistant', 'timestamp': 2 if ident == 'call' else 4, **route,
            'stopReason': reason, 'content': content, 'responseId': 'resp_old_fixture',
        })

    entries = [
        {'type': 'session', 'id': 'fixture-session', 'version': 3},
        {'type': 'title', 'title': 'Fixture title'},
        custom('prompt-digest', None, 'system-prompt-digest', 'abc123'),
        custom('prompt', 'prompt-digest', 'system-prompt', {'digest': 'abc123', 'blocks': BLOCKS.copy()}),
        custom('tools', 'prompt', 'tool-definitions', [
            {'name': 'lookup', 'description': 'Look up a fixture key.', 'parameters': deepcopy(SCHEMA)},
        ]),
        entry('custom_message', 'hidden', 'tools', customType='fixture-hidden', content='A hidden notice.',
              display=False, attribution='agent'),
        entry('message', 'user', 'hidden', message={'role': 'user', 'content': [text('Find the key.')],
                                                  'timestamp': 1}),
        assistant('call', 'user', [text('Checking.'), {'type': 'toolCall', 'id': call_id, 'name': 'lookup',
                                                     'arguments': {'key': 'fixture'}}], 'toolUse'),
        entry('message', 'result', 'call', message={'role': 'toolResult', 'toolCallId': call_id,
              'toolName': 'lookup', 'isError': False, 'content': [text('Fixture result.')], 'timestamp': 3}),
        custom('sibling-prompt', 'call', 'system-prompt-digest', 'f00'),
        custom('sibling-tools', 'call', 'tool-definitions', [
            {'name': 'lookup', 'description': 'Not the recorded declaration.', 'parameters': {}},
        ]),
        assistant('decisive', 'result', [text('Do not include the answer.')], 'stop'),
        entry('message', 'future', 'decisive', message={'role': 'user', 'content': 'Do not include the future.'}),
    ]
    turn = {'session_id': 'fixture-session', 'decisive_id': 'decisive'}
    proof = {**turn, 'prompt_digest': 'abc123',
             'prompt_sha256': sha256('["Follow the recorded rule.\\nUse café spelling.","Keep a separate rule."]'
                                     .encode()).hexdigest(),
             'loaded_passages': ['Follow the recorded rule.', 'Keep a separate rule.']}
    if anthropic:
        entries[-2]['message']['requestControls'] = {
            'messageIndex': 4, 'tools': {'declared': ['lookup'], 'active': ['lookup'], 'deferred': []},
            'effort': {'topLevel': 'high', 'tail': 'high'},
        }
        options = {**turn, **route, 'prompt_format': 'system', 'developer_messages': 'user',
                   'headers': {'anthropic-version': '2023-06-01'}, 'tools': [{'name': 'lookup', 'strict': True}],
                   'body': {'stream': True, 'max_tokens': 4096, 'thinking': {'type': 'adaptive'},
                            'output_config': {'effort': 'high'}}}
    else:
        options = {**turn, **route, 'prompt_format': 'instructions', 'headers': {},
                   'tools': [{'name': 'lookup', 'strict': False}],
                   'body': {'stream': True, 'reasoning': {'effort': 'high'}, 'max_output_tokens': 2048,
                            'service_tier': 'priority', 'previous_response_id': 'resp_old_fixture', 'store': True}}
    return entries, options, proof


def rebuilt(entries, options, proof, origin=ORIGIN):
    from reconstruct import reconstruct
    return reconstruct(entries, 'decisive', origin, provider_options=options, proof=proof)


def named(entries, ident):
    return next(row for row in entries if row.get('id') == ident)


class ReconstructTest(unittest.TestCase):
    def test_responses_uses_only_the_decisive_branch_and_a_fresh_chain(self):
        entries, options, proof = fixture()
        request = rebuilt(entries, options, proof)
        body = json.loads(request.pop('body'))
        self.assertEqual(request, {'api': 'openai-responses', 'provider': 'openai', 'model': 'fixture-gpt',
                                   'headers': {'content-type': 'application/json'}, 'transport': 'http',
                                   'target': ORIGIN + '/v1/responses'})
        self.assertEqual(body, {
            'model': 'fixture-gpt', 'instructions': 'Follow the recorded rule.\nUse café spelling.\n\nKeep a separate rule.',
            'input': [
                {'role': 'user', 'content': [{'type': 'input_text', 'text': 'A hidden notice.'}]},
                {'role': 'user', 'content': [{'type': 'input_text', 'text': 'Find the key.'}]},
                {'role': 'assistant', 'type': 'message', 'status': 'completed',
                 'content': [{'type': 'output_text', 'text': 'Checking.', 'annotations': []}]},
                {'type': 'function_call', 'call_id': 'call_fixture', 'name': 'lookup',
                 'arguments': '{"key":"fixture"}'},
                {'type': 'function_call_output', 'call_id': 'call_fixture', 'output': 'Fixture result.'},
            ],
            'tools': [{'type': 'function', 'name': 'lookup', 'description': 'Look up a fixture key.',
                       'parameters': SCHEMA, 'strict': False}],
            'stream': True, 'store': False, 'reasoning': {'effort': 'high'}, 'max_output_tokens': 2048,
            'service_tier': 'priority',
        })
        self.assertEqual(options['body']['previous_response_id'], 'resp_old_fixture')

    def test_anthropic_preserves_system_blocks_tool_error_and_recorded_settings(self):
        entries, options, proof = fixture(anthropic=True)
        named(entries, 'result')['message']['isError'] = True
        options['headers']['anthropic-beta'] = 'fixture-beta-2000-01-01'
        request = rebuilt(entries, options, proof)
        self.assertEqual(request['target'], ORIGIN + '/v1/messages')
        self.assertEqual(request['headers'], {'content-type': 'application/json', 'anthropic-version': '2023-06-01',
                                              'anthropic-beta': 'fixture-beta-2000-01-01'})
        self.assertEqual(json.loads(request['body']), {
            'model': 'fixture-claude', 'stream': True, 'max_tokens': 4096,
            'thinking': {'type': 'adaptive'}, 'output_config': {'effort': 'high'},
            'system': [text('Follow the recorded rule.\nUse café spelling.'), text('Keep a separate rule.')],
            'messages': [
                {'role': 'user', 'content': [text('A hidden notice.')]},
                {'role': 'user', 'content': [text('Find the key.')]},
                {'role': 'assistant', 'content': [text('Checking.'), {'type': 'tool_use', 'id': 'toolu_fixture',
                                                                   'name': 'lookup', 'input': {'key': 'fixture'}}]},
                {'role': 'user', 'content': [{'type': 'tool_result', 'tool_use_id': 'toolu_fixture',
                                              'content': [text('Fixture result.')], 'is_error': True}]},
            ],
            'tools': [{'name': 'lookup', 'description': 'Look up a fixture key.', 'input_schema': SCHEMA,
                       'strict': True}],
        })

    def test_append_only_prompt_uses_matching_model_key_and_preserves_phase(self):
        entries, options, proof = fixture()
        options['prompt_format'] = 'developer'
        named(entries, 'decisive')['message']['promptCacheModelKey'] = 'fixture-provider-model-route'
        named(entries, 'prompt')['data'].update(modelKey='fixture-provider-model-route', built=['Wrong pre-hook text.'])
        named(entries, 'hidden')['customType'] = 'system-prompt-change'
        named(entries, 'call')['message']['content'][0]['textSignature'] = (
            '{"v":1,"id":"msg_fixture","phase":"commentary"}')
        body = json.loads(rebuilt(entries, options, proof)['body'])
        self.assertNotIn('instructions', body)
        self.assertEqual(body['input'][:2], [
            {'role': 'developer', 'content': 'Follow the recorded rule.\nUse café spelling.'},
            {'role': 'developer', 'content': 'Keep a separate rule.'},
        ])
        self.assertEqual(body['input'][2], {
            'role': 'developer', 'content': [{'type': 'input_text', 'text': 'A hidden notice.'}],
        })
        self.assertEqual(body['input'][4]['phase'], 'commentary')
        self.assertNotIn('id', body['input'][4])
        named(entries, 'decisive')['message']['promptCacheModelKey'] = 'other-model-route'
        with self.assertRaisesRegex(ValueError, '^prompt_missing$'):
            rebuilt(entries, options, proof)

    def test_prompt_change_without_its_append_only_prompt_is_not_sent_as_a_user_message(self):
        entries, options, proof = fixture()
        named(entries, 'hidden')['customType'] = 'system-prompt-change'
        with self.assertRaisesRegex(ValueError, '^context_controls_unknown$'):
            rebuilt(entries, options, proof)

    def test_oauth_route_cannot_be_substituted_with_an_api_key_route(self):
        entries, options, proof = fixture(anthropic=True)
        named(entries, 'call')['parentId'] = 'pin'
        entries.insert(7, entry('credential_pin', 'pin', 'user', provider='anthropic', hash='fixture'))
        with self.assertRaisesRegex(ValueError, '^route_unsupported$'):
            rebuilt(entries, options, proof)

    def test_date_reminder_goes_on_its_recorded_turn_not_at_record_position(self):
        entries, options, proof = fixture()
        named(entries, 'call')['parentId'] = 'date'
        entries.insert(7, custom('date', 'user', 'date-cwd-reminder', {
            'conversation': 'user:1:user', 'turn': 'user:1:user', 'placement': 'prefix',
            'firstTurn': '9cd', 'reminder': 'Original fixture date and directory.',
        }))
        body = json.loads(rebuilt(entries, options, proof)['body'])
        self.assertEqual(body['input'][1]['content'], [
            {'type': 'input_text', 'text': 'Original fixture date and directory.'},
            {'type': 'input_text', 'text': 'Find the key.'},
        ])
        named(entries, 'date')['data']['turn'] = 'user:99:user'
        with self.assertRaisesRegex(ValueError, '^context_controls_unknown$'):
            rebuilt(entries, options, proof)

    def test_missing_ancestry_and_duplicate_ids_are_not_replaced_with_the_current_leaf(self):
        for change, reason in (
            (lambda rows: named(rows, 'decisive').update(parentId='missing'), 'ancestry_incomplete'),
            (lambda rows: named(rows, 'user').update(parentId='result'), 'ancestry_invalid'),
            (lambda rows: rows.append(dict(named(rows, 'user'))), 'ancestry_invalid'),
            (lambda rows: named(rows, 'hidden').pop('parentId'), 'ancestry_incomplete'),
        ):
            with self.subTest(reason=reason):
                entries, options, proof = fixture()
                change(entries)
                with self.assertRaisesRegex(ValueError, f'^{reason}$'):
                    rebuilt(entries, options, proof)

    def test_preceding_off_branch_patch_can_rewrite_the_decisive_history(self):
        entries, options, proof = fixture()
        prune = custom('prune', 'call', 'tool_result_prune', {'results': [
            {'entryId': 'result', 'notice': 'Pruned fixture.', 'prunedAt': 4},
        ]})
        entries.insert(-2, prune)
        with self.assertRaisesRegex(ValueError, '^history_rewritten$'):
            rebuilt(entries, options, proof)
        entries.remove(prune)
        entries.append(prune)
        self.assertIn('Fixture result.', rebuilt(entries, options, proof)['body'].decode())

    def test_malformed_entries_and_non_actions_report_categorical_errors(self):
        entries, options, proof = fixture()
        named(entries, 'hidden').pop('type')
        with self.assertRaisesRegex(ValueError, '^ancestry_invalid$'):
            rebuilt(entries, options, proof)
        entries, options, proof = fixture()
        named(entries, 'decisive')['message']['content'] = [{'type': 'thinking', 'thinking': 'Fixture thought.'}]
        with self.assertRaisesRegex(ValueError, '^decisive_not_completed$'):
            rebuilt(entries, options, proof)

    def test_missing_prompt_is_not_filled_from_session_init_or_other_branch(self):
        entries, options, proof = fixture()
        named(entries, 'prompt').update(type='session_init', systemPrompt=BLOCKS.copy())
        named(entries, 'sibling-prompt').update(customType='system-prompt', data={'digest': 'abc123', 'blocks': BLOCKS})
        with self.assertRaisesRegex(ValueError, '^prompt_missing$'):
            rebuilt(entries, options, proof)

    def test_prompt_and_passage_evidence_are_checked_independently(self):
        for field, value, reason in (
            ('session_id', 'different-session', 'proof_mismatch'),
            ('decisive_id', 'call', 'proof_mismatch'),
            ('prompt_digest', 'fff', 'proof_mismatch'),
            ('prompt_sha256', '0' * 64, 'proof_mismatch'),
            ('loaded_passages', ['This did not occur.'], 'passage_missing'),
            ('loaded_passages', [], 'proof_missing'),
        ):
            with self.subTest(field=field):
                entries, options, proof = fixture()
                proof[field] = value
                with self.assertRaisesRegex(ValueError, f'^{reason}$'):
                    rebuilt(entries, options, proof)
        entries, options, proof = fixture()
        named(entries, 'prompt')['data']['blocks'][0] = 'Changed prompt.'
        with self.assertRaisesRegex(ValueError, '^proof_mismatch$'):
            rebuilt(entries, options, proof)

    def test_rejects_opaque_images_compaction_and_rewritten_results(self):
        for ident, change, reason in (
            ('hidden', lambda row: row.update(type='compaction', summary='Display summary.'), 'history_compacted'),
            ('hidden', lambda row: row.update(content=[{'type': 'image', 'data': 'ZmFrZQ==', 'mimeType': 'image/png'}]),
             'content_unsupported'),
            ('call', lambda row: row['message'].update(providerPayload={'type': 'openaiResponsesHistory', 'items': []}),
             'provider_history_unsupported'),
            ('call', lambda row: row['message']['content'].insert(0, {'type': 'thinking', 'thinking': 'opaque',
                                                                     'thinkingSignature': 'fixture'}),
             'provider_history_unsupported'),
            ('result', lambda row: row['message'].update(prunedAt=4), 'history_rewritten'),
        ):
            with self.subTest(ident=ident, reason=reason):
                entries, options, proof = fixture()
                change(named(entries, ident))
                with self.assertRaisesRegex(ValueError, f'^{reason}$'):
                    rebuilt(entries, options, proof)

    def test_rejects_unrecorded_schema_and_mismatched_tool_pair(self):
        entries, options, proof = fixture()
        named(entries, 'tools')['data'][0].pop('parameters')
        with self.assertRaisesRegex(ValueError, '^tools_missing$'):
            rebuilt(entries, options, proof)
        entries, options, proof = fixture()
        named(entries, 'result')['message']['toolName'] = 'another_tool'
        with self.assertRaisesRegex(ValueError, '^tool_history_invalid$'):
            rebuilt(entries, options, proof)

    def test_rejects_missing_settings_changed_roster_or_unknown_channel_controls(self):
        for change, reason in (
            (lambda rows, opts: opts['body'].pop('max_tokens'), 'provider_options_missing'),
            (lambda rows, opts: opts['body'].update(context_management={'edits': []}), 'provider_options_unsupported'),
            (lambda rows, opts: opts['tools'][0].update(type='fixture_hosted_tool'), 'tools_unsupported'),
            (lambda rows, opts: opts.pop('developer_messages'), 'context_controls_unknown'),
            (lambda rows, opts: opts['tools'].clear(), 'tool_controls_mismatch'),
            (lambda rows, opts: opts['body']['output_config'].update(effort='max'), 'effort_controls_mismatch'),
            (lambda rows, opts: named(rows, 'decisive')['message']['requestControls']['effort'].update(tail='low'),
             'context_controls_unknown'),
            (lambda rows, opts: opts.update(model='fixture-other'), 'provider_options_mismatch'),
        ):
            with self.subTest(reason=reason):
                entries, options, proof = fixture(anthropic=True)
                change(entries, options)
                with self.assertRaisesRegex(ValueError, f'^{reason}$'):
                    rebuilt(entries, options, proof)

    def test_rejects_secret_headers_body_values_and_masked_text_without_echo(self):
        entries, options, proof = fixture()
        options['headers']['Authorization'] = 'fixture-secret'
        with self.assertRaisesRegex(ValueError, '^headers_unsupported$'):
            rebuilt(entries, options, proof)
        del options['headers']['Authorization']
        named(entries, 'user')['message']['content'] = 'Bearer ' + 'x' * 32
        with self.assertRaisesRegex(ValueError, '^content_sensitive$'):
            rebuilt(entries, options, proof)
        named(entries, 'user')['message']['content'] = 'masked [REDACTED:fixture] input'
        with self.assertRaisesRegex(ValueError, '^content_sensitive$'):
            rebuilt(entries, options, proof)
        with self.assertRaisesRegex(ValueError, '^origin_invalid$'):
            rebuilt(entries, options, proof, 'https://fixture-secret@replay.example.invalid')


def current_fixture():
    entries, options, proof = fixture(anthropic=True)
    # The first summary, a pre-cut user turn, and the hidden notice all end up
    # below the latest compaction. A sibling compaction isn't on this branch.
    old_summary = entry('compaction', 'old-summary', 'hidden', summary='Old summary.')
    old_user = entry('message', 'old-user', 'old-summary', message={
        'role': 'user', 'content': 'Raw pre-compaction text.', 'timestamp': 0,
    })
    latest = entry('compaction', 'summary', 'old-user', summary='Exact stored summary.\nKeep this line.',
                   shortSummary='Not the literal summary.', preserveData={'fixture': 'opaque prior state'})
    named(entries, 'user')['parentId'] = 'summary'
    entries[6:6] = [old_summary, old_user, latest, entry('compaction', 'sibling-summary', 'old-user',
                                                        summary='Off-branch summary.')]
    # The execution trace is not another copy of the tool call or tool result.
    before_result = next(index for index, row in enumerate(entries) if row.get('id') == 'result')
    entries[before_result:before_result] = [
        {'type': 'tool_execution_start', 'toolCallId': 'toolu_fixture'},
        entry('tool_execution_end', 'execution', 'call', toolCallId='toolu_fixture', result='Trace only.'),
    ]
    named(entries, 'result')['parentId'] = 'execution'
    call = named(entries, 'call')['message']
    call['content'][0:0] = [
        {'type': 'thinking', 'thinking': 'Private reasoning fixture.', 'thinkingSignature': 'sealed-fixture'},
        {'type': 'redactedThinking', 'data': 'sealed-fixture'},
        {'type': 'thinking', 'thinking': 'User-visible narration.', 'thinkingSignature': 'sealed-narration',
         'narration': True},
    ]
    call['requestControls'] = {'messageIndex': 2, 'effort': {'topLevel': 'medium', 'tail': 'high'}}
    options['body']['output_config'] = {'effort': 'max'}
    del options['tools']
    return entries, options, proof


def current_request(entries, options, proof):
    from reconstruct import reconstruct_current

    return reconstruct_current(entries, 'decisive', ORIGIN, provider_options=options, proof=proof)


class CurrentSettingsReplayTest(unittest.TestCase):
    def test_uses_latest_literal_summary_retained_actions_and_current_settings(self):
        entries, options, proof = current_fixture()
        request = current_request(entries, options, proof)
        self.assertEqual(request['model'], 'fixture-claude')
        self.assertEqual(request['target'], ORIGIN + '/v1/messages')
        body = json.loads(request['body'])
        self.assertEqual(body['system'], [text(block) for block in BLOCKS])
        self.assertEqual(body['output_config'], {'effort': 'max'})
        self.assertEqual(body['tools'], [{'name': 'lookup', 'description': 'Look up a fixture key.',
                                         'input_schema': SCHEMA}])
        self.assertEqual(body['messages'], [
            {'role': 'user', 'content': 'Exact stored summary.\nKeep this line.'},
            {'role': 'user', 'content': [text('Find the key.')]},
            {'role': 'assistant', 'content': [text('User-visible narration.'), text('Checking.'), {
                'type': 'tool_use', 'id': 'toolu_fixture', 'name': 'lookup', 'input': {'key': 'fixture'},
            }]},
            {'role': 'user', 'content': [{
                'type': 'tool_result', 'tool_use_id': 'toolu_fixture', 'content': [text('Fixture result.')],
                'is_error': False,
            }]},
        ])
        self.assertEqual(named(entries, 'call')['message']['content'][0]['thinkingSignature'], 'sealed-fixture')

    def test_archival_path_does_not_accept_current_settings_translation(self):
        entries, options, proof = current_fixture()
        entries = [row for row in entries if row['type'] != 'tool_execution_start']
        options['tools'] = [{'name': 'lookup'}]
        with self.assertRaisesRegex(ValueError, '^history_compacted$'):
            rebuilt(entries, options, proof)
        entries, options, proof = fixture(anthropic=True)
        options['body']['output_config']['effort'] = 'max'
        with self.assertRaisesRegex(ValueError, '^effort_controls_mismatch$'):
            rebuilt(entries, options, proof)

    def test_accepts_journal_title_prelude_but_requires_one_session_header(self):
        entries, options, proof = current_fixture()
        title = json.dumps({'type': 'title', 'title': 'Journal index title'}).ljust(1024)
        summary = 'Recorded summary café. ' * 6_000
        named(entries, 'summary')['summary'] = summary
        with TemporaryDirectory() as tmp:
            journal = Path(tmp, 'journal.jsonl')
            journal.write_text(title + '\n' + '\n'.join(map(json.dumps, entries)) + '\n', encoding='utf-8')
            entries = list(read_rows(journal))
        self.assertEqual(entries[1]['type'], 'session')
        self.assertEqual(json.loads(current_request(entries, options, proof)['body'])['messages'][0]['content'], summary)
        wrong = [entries[0], dict(entries[1], id='wrong-session'), *entries[2:]]
        with self.assertRaisesRegex(ValueError, '^proof_mismatch$'):
            current_request(wrong, options, proof)
        doubled = [*entries[:2], dict(entries[1]), *entries[2:]]
        with self.assertRaisesRegex(ValueError, '^ancestry_invalid$'):
            current_request(doubled, options, proof)
        with self.assertRaisesRegex(ValueError, '^ancestry_incomplete$'):
            current_request([entries[0], *entries[2:]], options, proof)

    def test_only_ignores_compaction_metadata_not_a_retained_content_patch(self):
        entries, options, proof = current_fixture()
        position = next(i for i, row in enumerate(entries) if row.get('id') == 'decisive')
        patch = custom('patch', 'result', 'entry_patch', {'patches': [{
            'entryId': 'summary', 'entry': {'warning': 'Fixture warning.', 'tokensAfter': 18, 'preserveData': {}},
        }]})
        entries.insert(position, patch)
        body = json.loads(current_request(entries, options, proof)['body'])
        self.assertEqual(body['messages'][0]['content'], 'Exact stored summary.\nKeep this line.')
        patch['data']['patches'][0]['entry']['content'] = 'An unsupported content change.'
        with self.assertRaisesRegex(ValueError, '^history_rewritten$'):
            current_request(entries, options, proof)

    def test_experiment_receipt_and_unused_anthropic_tool_format_are_not_prompt_content(self):
        entries, options, proof = current_fixture()
        position = next(i for i, row in enumerate(entries) if row.get('id') == 'decisive')
        entries.insert(position, custom('baseline-experiment', 'result', 'experiments', {'fixture': 'receipt'}))
        named(entries, 'decisive')['parentId'] = 'baseline-experiment'
        named(entries, 'tools')['data'][0]['customFormat'] = {'type': 'text'}
        body = json.loads(current_request(entries, options, proof)['body'])
        self.assertNotIn('fixture": "receipt', json.dumps(body))
        self.assertEqual(body['tools'][0]['input_schema'], SCHEMA)
        self.assertNotIn('customFormat', body['tools'][0])

    def test_keeps_observed_anthropic_thinking_binding_and_context_management(self):
        entries, options, proof = current_fixture()
        options['body']['thinking']['block_binding'] = {'prefix_mismatch_behavior': 'drop_block'}
        options['body']['context_management'] = {'edits': [{'type': 'clear_thinking_20251015', 'keep': 'all'}]}
        options['headers']['anthropic-beta'] = 'thinking-binding-controls-2026-08-01,context-management-2025-06-27'
        body = json.loads(current_request(entries, options, proof)['body'])
        self.assertEqual(body['thinking']['block_binding'], options['body']['thinking']['block_binding'])
        self.assertEqual(body['context_management'], options['body']['context_management'])
        options['body']['context_management']['edits'][0]['keep'] = 'none'
        with self.assertRaisesRegex(ValueError, '^provider_options_unsupported$'):
            current_request(entries, options, proof)

    def test_keeps_recorded_strict_tool_schema_without_rewriting_optional_arguments(self):
        entries, options, proof = current_fixture()
        schema = {'type': 'object', 'properties': {'key': {'type': 'string'}}, 'required': [],
                  'additionalProperties': False}
        named(entries, 'tools')['data'][0].update(parameters=schema, strict=True)
        tool = json.loads(current_request(entries, options, proof)['body'])['tools'][0]
        self.assertIs(tool['strict'], True)
        self.assertEqual(tool['input_schema'], schema)

    def test_deferred_declarations_require_the_current_beta_and_a_representable_roster(self):
        entries, options, proof = current_fixture()
        named(entries, 'tools')['data'].append({
            'name': 'retired', 'description': 'A deferred fixture tool.', 'parameters': deepcopy(SCHEMA),
        })
        roster = named(entries, 'decisive')['message']['requestControls']['tools']
        roster.update(declared=['retired', 'lookup'], deferred=['retired'])
        with self.assertRaisesRegex(ValueError, '^context_controls_unknown$'):
            current_request(entries, options, proof)
        options['headers']['anthropic-beta'] = 'mid-conversation-tool-changes-2026-07-01'
        tools = json.loads(current_request(entries, options, proof)['body'])['tools']
        self.assertEqual([tool['name'] for tool in tools], ['retired', 'lookup'])
        self.assertIs(tools[0]['defer_loading'], True)
        self.assertNotIn('defer_loading', tools[1])
        roster['active'].append('retired')
        with self.assertRaisesRegex(ValueError, '^context_controls_unknown$'):
            current_request(entries, options, proof)

    def test_excludes_missing_or_sensitive_retained_inputs(self):
        for change, reason in (
            (lambda rows, opts, proof: named(rows, 'summary').pop('summary'), 'summary_missing'),
            (lambda rows, opts, proof: named(rows, 'summary').update(summary='Bearer ' + 'x' * 32),
             'content_sensitive'),
            (lambda rows, opts, proof: named(rows, 'prompt')['data'].pop('blocks'), 'prompt_missing'),
            (lambda rows, opts, proof: proof.update(loaded_passages=['Raw pre-compaction text.']), 'passage_missing'),
            (lambda rows, opts, proof: opts.update(model='different-fixture-model'), 'provider_options_mismatch'),
            (lambda rows, opts, proof: named(rows, 'tools')['data'][0].pop('parameters'), 'tools_missing'),
            (lambda rows, opts, proof: named(rows, 'decisive')['message'].pop('requestControls'),
             'provider_options_missing'),
            (lambda rows, opts, proof: opts.update(tools=[{'name': 'replacement'}]), 'tool_controls_mismatch'),
            (lambda rows, opts, proof: named(rows, 'result')['message'].update(
                content=[{'type': 'image', 'data': 'ZmFrZQ==', 'mimeType': 'image/png'}]), 'content_unsupported'),
            (lambda rows, opts, proof: named(rows, 'call')['message']['content'].append({
                'type': 'anthropicServerTool', 'block': {'type': 'server_tool_use'},
            }), 'provider_history_unsupported'),
        ):
            with self.subTest(reason=reason):
                entries, options, proof = current_fixture()
                change(entries, options, proof)
                with self.assertRaisesRegex(ValueError, f'^{reason}$'):
                    current_request(entries, options, proof)



if __name__ == '__main__':
    unittest.main()
