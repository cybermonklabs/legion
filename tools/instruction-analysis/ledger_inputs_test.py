import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import ledger_inputs
from sources import SourceError


START, END = '2026-12-07T00:00:00Z', '2026-12-21T00:00:00Z'
TS = '2026-12-08T01:02:03Z'
HOST, SESSION, FILE = 'fixture-host', 'fixture-session', 'sessions/fixture.jsonl'
KEY = (HOST, SESSION, FILE)


def row(line, **fields):
    return dict(host=HOST, session_id=SESSION, raw_file=FILE, raw_line=line, ts=TS, **fields)


def context(line, kind, payload, *, index=-1, digest=None, entry_id=None, parent_id=None):
    return row(line, kind=kind, payload=json.dumps(payload), block_index=index, digest=digest,
               entry_id=entry_id or f'e{line}', parent_id=parent_id)


def turn(line, kind='assistant'):
    return row(line, kind=kind)


def read_call(call_id, line, result_line, is_error):
    return row(line, call_id=call_id, skill_path='skill://reviewing', result_line=result_line,
               is_error=is_error)


def result(call_id, line, text, *, path=FILE, source='line'):
    return {**row(line, kind='tool_result', tool_call_id=call_id, text=text, text_source=source),
            'raw_file': path}


def entry(entry_type, id, parent, **fields):
    return dict(type=entry_type, id=id, parentId=parent, timestamp=TS, **fields)


def assistant(id, parent, **fields):
    return entry('message', id, parent,
                 message=dict(role='assistant', content=[dict(type='text', text='answer')], **fields))


def skill_call(id, call_id, parent):
    return entry('message', id, parent, message=dict(role='assistant', content=[
        dict(type='toolCall', id=call_id, name='read', arguments={'path': 'skill://reviewing'})]))


def skill_result(id, call_id, parent, content):
    return entry('message', id, parent, message=dict(role='toolResult', toolName='read',
                     toolCallId=call_id, isError=False, content=[dict(type='text', text=content)]))


def local_journal(root, entries):
    path = Path(root) / FILE
    path.parent.mkdir(exist_ok=True)
    path.write_bytes(b''.join(
        (item if isinstance(item, bytes) else json.dumps(item).encode('utf-8')) + b'\n'
        for item in entries))


def header(session_id=SESSION):
    return dict(type='session', id=session_id, timestamp=TS)


def raw_prompt(id='prompt', parent=None):
    return entry('custom', id, parent, customType='system-prompt',
                 data={'blocks': ['recorded prompt'], 'digest': 'd'})


class Store:
    """Only the ClickHouse wire boundary is replaced, not evidence normalization."""

    def __init__(self, *, inventory=(), context_rows=(), messages=(), calls=()):
        self.inventory = inventory
        self.context_rows = context_rows
        self.messages = messages
        self.calls = calls

    def __call__(self, sql):
        if 'FROM sessions_latest' in sql:
            return iter(self.inventory)
        if 'FROM system_prompts' in sql:
            return (r for r in self.context_rows if r['kind'] in {'system-prompt', 'system-prompt-digest'})
        if 'FROM omp_context_entries' in sql:
            return (r for r in self.context_rows if r['kind'] in {'assistant-tools', 'compaction', 'experiments', 'reset_boundary'})
        if 'FROM messages' in sql:
            return iter(self.messages)
        if 'FROM calls' in sql or 'FROM tool_calls' in sql:
            return iter(self.calls)
        raise AssertionError(f'unexpected query: {sql}')

    def sessions(self, **kwargs):
        return list(ledger_inputs.sessions(START, END, [HOST], query=self, **kwargs))


class LedgerInputsTest(unittest.TestCase):
    def test_prompt_metadata_is_not_text_and_blocks_are_indexed(self):
        data = [context(2, 'system-prompt', 'second\n', index=1, digest='d', parent_id='p'),
                context(2, 'system-prompt', {'digest': 'd', 'skills': ['roster only']},
                        digest='d', parent_id='p'),
                context(2, 'system-prompt', ' first ', index=0, digest='d', parent_id='p'),
                context(3, 'system-prompt-digest', None, digest='d', parent_id='e2')]
        [session] = Store(context_rows=data, messages=[turn(5, 'thinking'), turn(5),
                                    turn(5, 'tool_call'), turn(7)]).sessions(target_files={KEY})
        self.assertEqual([(e['line'], e['blocks'], e['digest'], e['entry_id'], e['parent_id'])
                          for e in session['events'] if e['kind'] == 'prompt'],
                         [(2, [' first ', 'second\n'], 'd', 'e2', 'p')])
        self.assertEqual([(e['line'], e['digest']) for e in session['events'] if e['kind'] == 'digest'],
                         [(3, 'd')])
        self.assertEqual([e['line'] for e in session['events'] if e['kind'] == 'turn'], [5, 7])

    def test_partial_prompt_blocks_are_unknown_not_a_shorter_prompt(self):
        [session] = Store(context_rows=[
            context(3, 'system-prompt', {'digest': 'd'}, digest='d'),
            context(3, 'system-prompt', 'missing first', index=1, digest='d'),
        ], messages=[turn(4)]).sessions(target_files={KEY})
        self.assertNotIn('prompt', [e['kind'] for e in session['events']])
        self.assertEqual([e['digest'] for e in session['events'] if e['kind'] == 'digest'], ['d'])

    def test_only_matching_successful_read_results_supply_skill_text(self):
        text = '[Skill file: /fixture/review/SKILL.md]\n# Exact\n\nKeep trailing space. '
        calls = [read_call('failed', 2, 3, True), read_call('absent', 4, None, None),
                 read_call('success', 6, 7, False), read_call('pruned', 8, 9, False),
                 read_call('foreign', 10, 11, False)]
        messages = [result('failed', 3, text), result('absent', 5, text),
                    result('success', 7, text), result('success', 7, text),
                    result('pruned', 9, '[shaken tool result]'),
                    result('foreign', 11, text, path='sessions/other.jsonl'), turn(12)]
        [session] = Store(messages=messages, calls=calls).sessions(target_files={KEY})
        skills = [(e['kind'], e['line'], e['file'], e.get('text')) for e in session['events']
                  if e['kind'].startswith('skill')]
        self.assertEqual(skills, [('skill', 7, '/fixture/review/SKILL.md', '# Exact\n\nKeep trailing space. '),
                                  ('skill_gap', 9, 'skill://reviewing', None),
                                  ('skill_gap', 11, 'skill://reviewing', None)])

    def test_repeat_success_is_a_new_branch_event(self):
        text = '[Skill file: /fixture/review/SKILL.md]\n# Exact'
        [session] = Store(messages=[result('x', 4, text), result('y', 6, text), turn(7)],
                          calls=[read_call('x', 3, 4, False), read_call('y', 5, 6, False)]
                          ).sessions(target_files={KEY})
        self.assertEqual([e['line'] for e in session['events'] if e['kind'] == 'skill'], [4, 6])

    def test_store_only_never_attests_completeness_or_drops_empty_sessions(self):
        [session] = Store(inventory=[row(1, path=FILE)]).sessions()
        self.assertFalse(session['complete'])
        self.assertEqual((session['source'], session['raw_file'], session['events']),
                         ('transcript-store', FILE, []))

    def test_store_errors_are_not_empty_sessions(self):
        def broken(sql):
            raise SourceError('test source unavailable')
        with self.assertRaises(SourceError):
            list(ledger_inputs.sessions(START, END, [HOST], target_files={KEY}, query=broken))

    def test_local_gap_uses_inventoried_file_with_raw_order_and_parentage(self):
        entries = [dict(type='session', id=SESSION, timestamp=TS),
                   entry('custom', 'prompt', None, customType='system-prompt',
                         data={'blocks': ['recorded prompt'], 'digest': 'd'}),
                   skill_call('read', 'call', 'prompt'),
                   skill_result('skill-result', 'call', 'read',
                                '[Skill file: /fixture/review/SKILL.md]\noriginal'),
                   entry('message', 'keep', 'skill-result', message=dict(role='user', content='last user')),
                   entry('compaction', 'compact', 'keep', firstKeptEntryId='keep'),
                   assistant('answer', 'compact', requestCapture={'status': 'UNCAPTURED', 'reason': 'fixture'}),
                   assistant('branch', 'prompt')]
        store = Store(messages=[turn(8), turn(7), turn(3)], calls=[read_call('call', 3, 4, False)])
        with tempfile.TemporaryDirectory() as root:
            local = Path(root) / FILE
            local.parent.mkdir()
            local.write_text(''.join(json.dumps(item) + '\n' for item in entries), encoding='utf-8')
            [session] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        self.assertTrue(session['complete'])
        self.assertEqual(session['raw_file'], FILE)
        self.assertEqual([e['line'] for e in session['events']], sorted(e['line'] for e in session['events']))
        self.assertEqual([(e['line'], e['entry_id'], e['parent_id']) for e in session['events']
                          if e['kind'] == 'turn'], [(3, 'read', 'prompt'), (7, 'answer', 'compact'),
                                                     (8, 'branch', 'prompt')])
        [compaction] = [e for e in session['events'] if e['kind'] == 'compaction']
        self.assertEqual(compaction['first_kept_line'], 5)
        self.assertNotIn('retained_instruction_text', compaction)
        self.assertIn((4, 'skill-result', 'read', 'original'),
                      [(e['line'], e.get('entry_id'), e.get('parent_id'), e.get('text'))
                       for e in session['events'] if e['kind'] == 'skill'])
        self.assertEqual([e['request_capture'] for e in session['events'] if 'request_capture' in e],
                         [{'status': 'UNCAPTURED', 'reason': 'fixture'}])

    def test_missing_store_key_cannot_trigger_local_read(self):
        with tempfile.TemporaryDirectory() as root:
            local = Path(root) / FILE
            local.parent.mkdir()
            local.write_text(json.dumps(dict(type='session', id=SESSION, timestamp=TS)) + '\n' +
                             json.dumps(assistant('answer', None)) + '\n', encoding='utf-8')
            [unknown] = Store().sessions(target_files={KEY}, local_host=HOST, local_root=root)
        self.assertFalse(unknown['complete'])
        self.assertEqual(unknown['events'], [])

    def test_passive_experiment_does_not_mask_prompt_and_live_marker_does(self):
        data = [context(2, 'experiments', {'features': {'skill_gate': {'on': True}}}),
                context(4, 'experiments', {'features': {'system_prompt_override': {'on': True}}}),
                context(6, 'experiments', {'features': {'system_prompt_override': {'on': False}}})]
        [session] = Store(context_rows=data, messages=[turn(3), turn(5), turn(7)]
                          ).sessions(target_files={KEY})
        self.assertEqual([e.get('experiment_unresolved', False)
                          for e in session['events'] if e['kind'] == 'turn'], [False, True, False])

    def test_direct_skill_prompt_is_context_not_a_base_prompt(self):
        text = '# Role instruction\n  Exact recorded text. '
        direct = row(3, kind='system', role='custom:skill-prompt', text=text, text_source='line')
        [session] = Store(messages=[direct, turn(4)]).sessions(target_files={KEY})
        self.assertEqual([(e['kind'], e['line'], e.get('file'), e.get('text'))
                          for e in session['events']],
                         [('skill', 3, 'journal://custom/skill-prompt', text),
                          ('turn', 4, None, None)])

    def test_shaken_journal_result_is_not_recovered_from_old_store_text(self):
        entries = [dict(type='session', id=SESSION, timestamp=TS),
                   entry('custom', 'prompt', None, customType='system-prompt',
                         data={'blocks': ['recorded prompt'], 'digest': 'd'}),
                   skill_call('read', 'call', 'prompt'),
                   skill_result('result', 'call', 'read', '[shaken tool result]'),
                   assistant('answer', 'result')]
        store = Store(messages=[turn(3), turn(5),
                                result('call', 4, '[Skill file: /fixture/review/SKILL.md]\nexact')],
                      calls=[read_call('call', 3, 4, False)])
        with tempfile.TemporaryDirectory() as root:
            local = Path(root) / FILE
            local.parent.mkdir()
            local.write_text(''.join(json.dumps(item) + '\n' for item in entries), encoding='utf-8')
            [session] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        actual = [(e['kind'], e['entry_id'], e.get('text')) for e in session['events'] if e['kind'].startswith('skill')]
        self.assertEqual(actual, [('skill_gap', 'result', None)])

    def test_older_importer_compaction_remains_a_boundary_without_its_summary(self):
        [session] = Store(
            context_rows=[context(2, 'system-prompt', {'digest': 'd'}, digest='d'),
                          context(2, 'system-prompt', 'input', index=0, digest='d'),
                          context(4, 'compaction', {'firstKeptEntryId': 'e2'})],
            messages=[row(4, kind='system', role='compaction', text='not retained instructions'),
                      row(6, kind='system', role='compaction', text='not retained instructions'),
                      turn(7)]).sessions(target_files={KEY})
        self.assertEqual([(event['line'], event['first_kept_line']) for event in session['events']
                          if event['kind'] == 'compaction'], [(4, 2), (6, None)])

    def test_size_limit_splits_batch_and_counts_one_individually_oversized_session(self):
        keys = [(HOST, name, f'sessions/{name}.jsonl') for name in ('a', 'b', 'c')]
        traffic = [
            {**turn(line), 'session_id': key[1], 'raw_file': key[2]}
            for key, count in zip(keys, (2, 5, 2)) for line in range(2, 2 + count)
        ]

        def query(sql):
            if 'm.kind IN' in sql:
                return (row for row in traffic if f"'{row['session_id']}'" in sql)
            return iter(())

        with patch.object(ledger_inputs, '_MAX_STORE_ROWS', 4):
            sessions = list(ledger_inputs.sessions(START, END, [HOST], target_files=keys, query=query))
        self.assertEqual([(s['session_id'], [e['line'] for e in s['events']]) for s in sessions],
                         [('a', [2, 3]), ('b', []), ('c', [2, 3])])
        self.assertFalse(sessions[1]['complete'])
        self.assertEqual([s['session_id'] for s in sessions if s['source_stats'].get('store_error')], ['b'])

    def test_title_prefix_preserves_physical_lines_and_checks_session_id(self):
        for session_id in (SESSION, 'wrong-session'):
            with self.subTest(session_id=session_id), tempfile.TemporaryDirectory() as root:
                title = json.dumps({'type': 'title', 'title': 'fixture'}).ljust(1024).encode()
                local_journal(root, [title, header(session_id), raw_prompt(),
                                     assistant('answer', 'prompt')])
                [session] = Store(messages=[turn(4)]).sessions(
                    target_files={KEY}, local_host=HOST, local_root=root)
                if session_id == SESSION:
                    self.assertTrue(session['complete'])
                    self.assertEqual([(e['kind'], e['line']) for e in session['events']],
                                     [('prompt', 3), ('turn', 4)])
                else:
                    self.assertFalse(session['complete'])
                    self.assertEqual(session['source'], 'transcript-store')
                    self.assertIn('raw_error', session['source_stats'])

    def test_corrupt_prompt_update_invalidates_an_earlier_snapshot(self):
        stored = Store(context_rows=[
            context(2, 'system-prompt', {'digest': 'd'}, digest='d', entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, digest='d', entry_id='prompt'),
            context(4, 'system-prompt', None, entry_id='corrupt', parent_id='early'),
            context(6, 'system-prompt-digest', [], entry_id='bad-digest', parent_id='later'),
        ], messages=[turn(3), turn(5), turn(7)])
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(), assistant('early', 'prompt'),
                                 entry('custom', 'corrupt', 'early', customType='system-prompt', data=[]),
                                 assistant('later', 'corrupt'),
                                 entry('custom', 'bad-digest', 'later',
                                       customType='system-prompt-digest', data=[]),
                                 assistant('last', 'bad-digest')])
            [store_only] = stored.sessions(target_files={KEY})
            [local] = stored.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        for session, source in ((store_only, 'transcript-store'), (local, 'local-journal')):
            self.assertEqual(session['source'], source)
            self.assertEqual([(e['kind'], e['line']) for e in session['events']],
                             [('prompt', 2), ('turn', 3), ('prompt_gap', 4), ('turn', 5),
                              ('prompt_gap', 6), ('turn', 7)])
            self.assertIn('prompt', session['source_stats']['store_gaps'])

    def test_full_rate_reads_past_aggregate_byte_and_line_limits(self):
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(),
                                 entry('message', 'user', 'prompt', message={
                                     'role': 'user', 'content': 'x' * 2048}),
                                 assistant('answer', 'user')])
            store = Store(messages=[turn(4)])
            size = (Path(root) / FILE).stat().st_size
            rate = 100_000_000
            with patch.object(ledger_inputs, '_MAX_JOURNAL_BYTES', 1024), \
                    patch.object(ledger_inputs, '_MAX_JOURNAL_LINES', 3), \
                    patch.object(ledger_inputs, '_JOURNAL_READ_BLOCK', 512), \
                    patch.object(ledger_inputs.time, 'sleep') as sleep:
                [bounded] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
                [full] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root,
                                        local_read_rate=rate)
        self.assertFalse(bounded['complete'])
        self.assertIn('raw_error', bounded['source_stats'])
        self.assertTrue(full['complete'])
        self.assertEqual([(e['kind'], e['line']) for e in full['events']],
                         [('prompt', 2), ('link', 3), ('turn', 4)])
        self.assertGreater(len(sleep.call_args_list), 1)
        self.assertEqual(round(sum(call.args[0] for call in sleep.call_args_list) * rate), size)

    def test_full_rate_recovers_later_rows_without_attesting_a_skipped_prefix(self):
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [
                header(), raw_prompt(), assistant('before', 'prompt'),
                entry('message', 'large', 'before', message={'role': 'toolResult', 'content': 'x' * 4096}),
                b'{"type":"custom","customType":"system-prompt","data":',
                raw_prompt('replacement', 'before'), assistant('after', 'replacement'),
            ])
            store = Store(messages=[turn(3), turn(7)])
            with patch.object(ledger_inputs, '_MAX_JOURNAL_LINE', 512):
                [full] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root,
                                        local_read_rate=100_000_000)
        self.assertEqual(full['source'], 'local-journal')
        self.assertFalse(full['complete'])
        self.assertEqual([(e['kind'], e['line']) for e in full['events'] if e['kind'] in
                          {'prompt', 'turn'}], [('prompt', 2), ('turn', 3), ('prompt', 6), ('turn', 7)])
        self.assertIn(('prompt_gap', 5), [(e['kind'], e['line']) for e in full['events']])
        self.assertTrue(full['source_stats'].get('raw_error'))

    def test_local_receipt_can_attest_no_reads_when_the_store_cannot(self):
        store = Store(context_rows=[
            context(2, 'system-prompt', {'digest': 'd'}, digest='d', entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, digest='d', entry_id='prompt'),
        ], messages=[turn(3)])
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(), assistant('answer', 'prompt')])
            [session] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        self.assertEqual(session['source'], 'local-journal')
        self.assertTrue(session['complete'])
        self.assertEqual([e['kind'] for e in session['events']], ['prompt', 'turn'])

    def test_full_rate_reads_inventoried_local_file_after_store_budget_refusal(self):
        store = Store(inventory=[row(1, path=FILE)], messages=[turn(3), turn(4), turn(5)])
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(), assistant('a', 'prompt'),
                                 assistant('b', 'a'), assistant('c', 'b')])
            with patch.object(ledger_inputs, '_MAX_STORE_ROWS', 1):
                [session] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root,
                                           local_read_rate=100_000_000)
        self.assertEqual(session['source'], 'local-journal')
        self.assertTrue(session['complete'])
        self.assertEqual([e['line'] for e in session['events'] if e['kind'] == 'turn'], [3, 4, 5])
        self.assertTrue(session['source_stats'].get('store_error'))

    def test_exact_retained_summary_comes_from_raw_or_protected_context(self):
        summary = '  ## Recorded instructions\r\n\r\n- Keep exact spacing. \n'
        context_rows = [context(4, 'compaction', {'firstKeptEntryId': 'prompt', 'summary': summary},
                                entry_id='compact', parent_id='before'),
                        context(2, 'system-prompt-digest', 'd', entry_id='prompt')]
        store = Store(context_rows=context_rows, messages=[turn(3), turn(5)])
        with tempfile.TemporaryDirectory() as root:
            for raw_summary in (summary, '', '[shaken tool result]'):
                local_journal(root, [header(), raw_prompt(), assistant('before', 'prompt'),
                                     entry('compaction', 'compact', 'before',
                                           firstKeptEntryId='prompt', summary=raw_summary),
                                     assistant('after', 'compact')])
                reader = Store(messages=store.messages) if raw_summary == summary else store
                [local] = reader.sessions(target_files={KEY}, local_host=HOST, local_root=root)
                [compaction] = [e for e in local['events'] if e['kind'] == 'compaction']
                if raw_summary != '[shaken tool result]':
                    self.assertEqual(compaction['retained_instruction_text'], raw_summary)
                else:
                    self.assertNotIn('retained_instruction_text', compaction)
                self.assertEqual(compaction['first_kept_line'], 2)
        [stored] = store.sessions(target_files={KEY})
        [compaction] = [e for e in stored['events'] if e['kind'] == 'compaction']
        self.assertEqual(compaction['retained_instruction_text'], summary)
        self.assertEqual(compaction['first_kept_line'], 2)

    def test_withheld_and_display_only_summaries_remain_unknown(self):
        store = Store(context_rows=[
            context(3, 'compaction', {'firstKeptEntryId': 'e2', 'summary': '[shaken tool result]'}),
            context(4, 'compaction', {'firstKeptEntryId': 'e2', 'summaryPreview': 'display only'}),
            context(5, 'compaction', {'firstKeptEntryId': 'e2', 'summary': 'x' * (1024 * 1024 + 1)}),
            context(2, 'system-prompt-digest', 'd'),
        ], messages=[row(6, kind='system', role='compaction', text='display only'), turn(7)])
        [session] = store.sessions(target_files={KEY})
        self.assertEqual([e['line'] for e in session['events'] if e['kind'] == 'compaction'], [3, 4, 5, 6])
        self.assertFalse(any('retained_instruction_text' in e for e in session['events']))

    def test_session_baseline_uses_only_available_registry_values(self):
        store = Store(inventory=[row(1, path=FILE, started_at=TS, role='fixture-role',
                                     cwd='/fixture/worktree', parent_session=None)])
        for requested in ({}, {'target_files': {KEY}}):
            [session] = store.sessions(**requested)
            self.assertEqual(session['baseline'], {
                'started_at': TS, 'role': 'fixture-role', 'cwd': '/fixture/worktree',
            })

    def test_capture_references_do_not_resolve_missing_experiment_exposure(self):
        for capture in ({'status': 'CAPTURED', 'turnId': 'answer', 'manifest': 'fixture'},
                        {'status': 'UNCAPTURED', 'reason': 'fixture'}):
            with self.subTest(status=capture['status']), tempfile.TemporaryDirectory() as root:
                local_journal(root, [header(), raw_prompt(),
                                     entry('custom', 'gate', 'prompt', customType='experiments',
                                           data={'systemPromptOverride': True}),
                                     assistant('answer', 'gate', requestCapture=capture)])
                [session] = Store(messages=[turn(4)]).sessions(
                    target_files={KEY}, local_host=HOST, local_root=root)
                self.assertEqual(session['source_stats']['raw_gaps'], ['experiment'])

    def test_reset_boundary_is_preserved_in_raw_and_store_packets(self):
        stored = Store(context_rows=[context(5, 'reset_boundary', {}, entry_id='reset')], messages=[turn(6)])
        [stored_session] = stored.sessions(target_files={KEY})
        self.assertEqual([(e['kind'], e['line']) for e in stored_session['events']], [('reset', 5), ('turn', 6)])
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                                 skill_result('skill', 'call', 'read', '[Skill file: /fixture/SKILL.md]\nStep.'),
                                 entry('reset_boundary', 'reset', 'skill'), assistant('after', 'reset')])
            [raw] = stored.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        self.assertEqual([(e['kind'], e['line']) for e in raw['events']][-2:], [('reset', 5), ('turn', 6)])

    def test_direct_delivery_uses_the_recorded_skill_path_and_body(self):
        path = '/fixture/example/SKILL.md'
        skill = '# Verify\n\nUse the receipt.'
        autoload = skill + '\n\n---\nSkill: ' + path
        invoked = '[IMPORTANT: User invoked the example skill.]\n\n' + skill + '\n\n[Skill directory: /fixture/example]\n\nUser: print this'
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(),
                                 entry('custom_message', 'auto', 'prompt', customType='skill-prompt',
                                       content=autoload, details={'path': path}),
                                 entry('custom_message', 'direct', 'auto', customType='skill-prompt',
                                       content=invoked, details={'path': path}),
                                 assistant('after', 'direct')])
            [raw] = Store(messages=[turn(5)]).sessions(target_files={KEY}, local_host=HOST, local_root=root)
        [stored] = Store(messages=[row(3, kind='system', role='custom:skill-prompt', text=autoload),
                                   row(4, kind='system', role='custom:skill-prompt', text=invoked), turn(5)]
                         ).sessions(target_files={KEY})
        self.assertEqual([(e['file'], e['text']) for e in raw['events'] if e['kind'] == 'skill'],
                         [(path, skill), (path, skill)])
        self.assertEqual([(e['kind'], e.get('file'), e.get('text')) for e in stored['events']
                          if e['kind'].startswith('skill')],
                         [('skill', path, skill), ('skill_gap', 'journal://custom/skill-prompt', None)])

    def test_importer_masks_and_excerpt_elisions_stay_unknown(self):
        preview = '[Skill file: /fixture/example/SKILL.md]\n# First\n  …\n# Last'
        masked = '[Skill file: /fixture/example/SKILL.md]\n# Secret\n[REDACTED:env_secret]'
        [session] = Store(messages=[result('excerpt', 3, preview), result('masked', 5, masked), turn(6)],
                          calls=[read_call('excerpt', 2, 3, False), read_call('masked', 4, 5, False)]
                          ).sessions(target_files={KEY})
        self.assertEqual([(e['line'], e['kind']) for e in session['events'] if e['kind'].startswith('skill')],
                         [(3, 'skill_gap'), (5, 'skill_gap')])

    def test_masked_snapshot_and_shaken_summary_do_not_borrow_store_text(self):
        stored = Store(
            context_rows=[context(2, 'system-prompt', {'digest': 'd'}, digest='d', entry_id='prompt'),
                          context(2, 'system-prompt', 'recorded prompt', index=0, digest='d', entry_id='prompt'),
                          context(4, 'compaction', {'firstKeptEntryId': 'prompt', 'summary': 'Earlier text'},
                                  entry_id='compact', parent_id='before')],
            messages=[turn(3), turn(6)])
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(), assistant('before', 'prompt'),
                                 entry('compaction', 'compact', 'before', firstKeptEntryId='prompt',
                                       summary='[shaken summary]'),
                                 entry('custom', 'masked', 'compact', customType='system-prompt',
                                       data={'digest': 'masked-original', 'blocks': ['[REDACTED:env_secret]']}),
                                 assistant('after', 'masked')])
            [raw] = stored.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        compact = next(e for e in raw['events'] if e['kind'] == 'compaction')
        self.assertNotIn('retained_instruction_text', compact)
        self.assertEqual(next(e['kind'] for e in raw['events'] if e['line'] == 5), 'prompt_gap')
