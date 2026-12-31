import io
import json
import tempfile
import tracemalloc
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

import instruction_analysis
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


def read_call(call_id, line, result_line, is_error, path='skill://reviewing'):
    return row(line, call_id=call_id, skill_path=path, result_line=result_line,
               is_error=is_error)


def result(call_id, line, text, *, path=FILE, source='line'):
    return {**row(line, kind='tool_result', tool_call_id=call_id, text=text, text_source=source),
            'raw_file': path}


def entry(entry_type, id, parent, **fields):
    return dict(type=entry_type, id=id, parentId=parent, timestamp=TS, **fields)


def assistant(id, parent, **fields):
    return entry('message', id, parent,
                 message=dict(role='assistant', content=[dict(type='text', text='answer')], **fields))


def skill_call(id, call_id, parent, path='skill://reviewing'):
    return entry('message', id, parent, message=dict(role='assistant', content=[
        dict(type='toolCall', id=call_id, name='read', arguments={'path': path})]))


def skill_result(id, call_id, parent, content, *, is_error=False):
    return entry('message', id, parent, message=dict(role='toolResult', toolName='read',
                     toolCallId=call_id, isError=is_error, content=[dict(type='text', text=content)]))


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


def legion_rows(journal, part=1024 * 1024):
    """What the Legion reader returns: the file row with its recorded length, then its parts."""
    data = journal if isinstance(journal, bytes) else journal.encode()
    yield {'byte_len': len(data), 'start_offset': 0, 'content': ''}
    for offset in range(0, len(data), part):
        yield {'start_offset': offset, 'content': data[offset:offset + part].decode()}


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
            return (r for r in self.calls if r['skill_path'].startswith('skill://') or 'SKILL' in sql)
        raise AssertionError(f'unexpected query: {sql}')

    def sessions(self, **kwargs):
        return list(ledger_inputs.sessions(START, END, [HOST], query=self, **kwargs))


class LedgerInputsTest(unittest.TestCase):
    def build(self, root, store, *options, status=0):
        with patch('sources.stream_rows', side_effect=lambda argv, _: store(argv[2])), \
                redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()) as err:
            code = instruction_analysis.main([
                'ledger', 'build', '--start', START, '--end', END, '--host', HOST,
                '--out-dir', str(root), *options,
            ])
        self.assertEqual(code, status)
        if status:
            return err.getvalue()
        receipt = json.loads((root / 'receipt.json').read_text())
        turns = [json.loads(line) for line in (root / 'turns.jsonl').read_text().splitlines()]
        return receipt, turns

    def test_build_numbers_turns_only_from_an_opted_in_journal_route(self):
        path = '/fixture/example/SKILL.md'
        text = f'[Skill file: {path}]\nUse the receipt.'
        store = Store(inventory=[row(1, path=FILE)], context_rows=[
            context(2, 'system-prompt', {'digest': 'd'}, entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, entry_id='prompt'),
            context(3, 'assistant-tools', {}, entry_id='read', parent_id='prompt'),
            context(5, 'assistant-tools', {}, entry_id='answer', parent_id='result'),
        ], messages=[turn(3), result('call', 4, text), turn(5)],
            calls=[read_call('call', 3, 4, False)])
        entries = [header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                   skill_result('result', 'call', 'read', text),
                   assistant('answer', 'result')]
        journal = ''.join(json.dumps(item) + '\n' for item in entries)
        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(ledger_inputs, 'stream_rows', return_value=legion_rows(journal)) as postgres:
            root = Path(tmp)
            services = root / 'services.json'
            services.write_text(json.dumps({HOST: 'fixture-reader'}))
            error = self.build(root / 'without-route', store, status=1)
            postgres.assert_not_called()
            self.assertEqual(error, f'ledger: No journal route for {HOST}: turns are numbered by the journal, '
                                    'so give --local-host and --local-root, or --legion-services\n')
            self.assertFalse((root / 'without-route' / 'receipt.json').exists())
            receipt, remote_turns = self.build(root / 'with-route', store, '--legion-services', str(services))
        self.assertEqual([(t['raw_line'], t['turn'], t['source'], t['skill_text_observed'])
                          for t in remote_turns],
                         [(3, 1, 'legion-postgres', False), (5, 2, 'legion-postgres', True)])
        self.assertEqual(receipt['source_gaps']['store_gaps'], {'ancestry': 1})
        postgres.assert_called_once()
        argv, name = postgres.call_args.args
        self.assertEqual((argv[:7], name, postgres.call_args.kwargs['env']['PGSERVICE']),
                         (['psql', '-w', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-v', 'FETCH_COUNT=16'],
                          'Legion Postgres', 'fixture-reader'))
        # psql writes the path itself, from a variable, so the statements are a script it reads.
        self.assertEqual(argv[7:], ['-v', f'path0={FILE}', '-v', f'raw_file={FILE}', '-f', '-'])
        statements = postgres.call_args.kwargs['script'].removesuffix(';\n').split(';\n')
        self.assertEqual((len(statements), statements[0], statements[-1]),
                         (4, 'BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY', 'COMMIT'))
        self.assertTrue(all("WHERE path IN (:'path0') ORDER BY (path = :'raw_file')" in sql
                            for sql in statements[1:3]))
        self.assertIn('ORDER BY start_offset', statements[2])
        self.assertFalse(any('octet_length' in sql or 'LIMIT 1)' not in sql for sql in statements[1:3]))

    def test_legion_journal_must_be_contiguous_and_as_long_as_recorded(self):
        journal = ''.join(json.dumps(item) + '\n' for item in [header(), raw_prompt(), assistant('a', 'prompt')])
        whole = list(legion_rows(journal, part=64))
        cases = {
            'missing': ([], 'inventoried Legion journal is missing'),
            'gap': ([*whole[:2], *whole[3:]], 'session parts are not contiguous'),
            'short': (whole[:-1], 'do not add up to its recorded length'),
            'long': ([{**whole[0], 'byte_len': whole[0]['byte_len'] - 1}, *whole[1:]],
                     'do not add up to its recorded length'),
            'no length': ([{**whole[0], 'byte_len': None}, *whole[1:]], 'no recorded length'),
        }
        route = ledger_inputs.LegionSessions({HOST: 'fixture-reader'})
        store = Store(inventory=[row(1, path=FILE)], messages=[turn(3)])
        for case, (rows, error) in cases.items():
            with self.subTest(case=case), patch.object(ledger_inputs, 'stream_rows', return_value=(r for r in rows)):
                [session] = store.sessions(legion_sessions=route)
                self.assertEqual(session['source'], 'transcript-store')
                self.assertIn(error, session['source_stats']['raw_error'])
        with patch.object(ledger_inputs, 'stream_rows', return_value=(r for r in whole)):
            [session] = store.sessions(legion_sessions=route)
        self.assertEqual((session['source'], [e['line'] for e in session['events'] if e['kind'] == 'turn']),
                         ('legion-postgres', [3]))

    def test_remote_skill_without_entry_id_cannot_load_on_its_sibling(self):
        text = '[Skill file: /fixture/example/SKILL.md]\nUse the receipt.'
        store = Store(inventory=[row(1, path=FILE)], context_rows=[
            context(2, 'system-prompt', {'digest': 'd'}, entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, entry_id='prompt'),
            context(3, 'assistant-tools', {}, entry_id='read', parent_id='prompt'),
            context(5, 'assistant-tools', {}, entry_id='answer', parent_id='read'),
        ], messages=[turn(3), result('call', 4, text), turn(5)], calls=[read_call('call', 3, 4, False)])
        detached = skill_result('result', 'call', 'read', text)
        del detached['id']
        entries = [header(), raw_prompt(), skill_call('read', 'call', 'prompt'), detached, assistant('answer', 'read')]
        journal = ''.join(json.dumps(item) + '\n' for item in entries)
        with tempfile.TemporaryDirectory() as tmp, \
                patch.object(ledger_inputs, 'stream_rows', return_value=legion_rows(journal)) as postgres:
            root = Path(tmp)
            services = root / 'services.json'
            services.write_text(json.dumps({HOST: 'fixture-reader'}))
            _, turns = self.build(root / 'with-route', store, '--legion-services', str(services))
        postgres.assert_called_once()
        self.assertEqual([(t['raw_line'], t['source'], t['skill_text_observed'], t['skill_default']) for t in turns],
                         [(3, 'legion-postgres', False, 'unknown'), (5, 'legion-postgres', False, 'unknown')])

    def test_every_legion_session_is_read_from_its_journal_whatever_the_store_ancestry(self):
        prompt = [
            context(2, 'system-prompt', {'digest': 'd'}, entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, entry_id='prompt'),
        ]
        answer = context(6, 'assistant-tools', {}, entry_id='answer', parent_id='prompt')
        detached_prompt = [{**item, 'raw_line': 3, 'entry_id': ''} for item in prompt]
        digest = context(4, 'system-prompt-digest', 'd', parent_id='omitted')
        cases = [
            ('linked', [*prompt, answer], [], False),
            ('prompt without identity', [*prompt, *detached_prompt, answer], [], True),
            ('digest without parent', [*prompt, digest, answer], [], True),
            ('digest with later parent', [*prompt, {**digest, 'parent_id': 'answer'}, answer], [], True),
            ('digest with same-line parent', [*prompt,
                context(4, 'experiments', {}, entry_id='same-line', parent_id='prompt'),
                {**digest, 'parent_id': 'same-line'}, answer], [], True),
            ('assistant without identity', prompt, [], True),
            ('assistant without parent metadata', [*prompt, {
                key: value for key, value in answer.items() if key != 'parent_id'
            }], [], True),
            ('assistant without an earlier parent', [*prompt, {**answer, 'parent_id': 'omitted'}], [], True),
            ('assistant with an incomplete parent chain', [*prompt,
                context(4, 'experiments', {}, parent_id='omitted'), {**answer, 'parent_id': 'e4'}
            ], [], True),
            ('skill without identity', [*prompt, answer], [
                row(3, kind='system', role='custom:skill-prompt', text='Use the receipt.'),
            ], True),
        ]
        route = ledger_inputs.LegionSessions({HOST: 'fixture-reader'})
        for case, events, deliveries, ancestry_gap in cases:
            with self.subTest(case=case), \
                    patch.object(ledger_inputs, 'stream_rows', return_value=(r for r in ())) as postgres:
                store = Store(inventory=[row(1, path=FILE)], context_rows=events,
                              messages=[turn(6), *deliveries])
                [session] = store.sessions(legion_sessions=route)
                postgres.assert_called_once()
                self.assertEqual(session['source'], 'transcript-store')
                self.assertEqual(session['source_stats'], {
                    'store_gaps': ['ancestry'] if ancestry_gap else [],
                    'raw_error': 'inventoried Legion journal is missing'})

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

    def test_rate_limit_throttles_but_does_not_change_the_read(self):
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [header(), raw_prompt(),
                                 entry('message', 'user', 'prompt', message={
                                     'role': 'user', 'content': 'x' * 2048}),
                                 assistant('answer', 'user')])
            store = Store(messages=[turn(4)])
            size = (Path(root) / FILE).stat().st_size
            rate = 100_000_000
            with patch.object(ledger_inputs, '_JOURNAL_READ_BLOCK', 512), \
                    patch.object(ledger_inputs.time, 'sleep') as sleep:
                [plain] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
                self.assertEqual(sleep.call_count, 0)
                [full] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root,
                                        local_read_rate=rate)
        self.assertTrue(full['complete'])
        self.assertEqual(plain, full)
        self.assertEqual([(e['kind'], e['line']) for e in full['events']],
                         [('prompt', 2), ('link', 3), ('turn', 4)])
        self.assertGreater(len(sleep.call_args_list), 1)
        self.assertEqual(round(sum(call.args[0] for call in sleep.call_args_list) * rate), size)

    def test_journal_over_both_old_caps_reads_one_part_at_a_time(self):
        # The old ledger refused a journal over 32 MiB or 100,000 lines (_MAX_JOURNAL_BYTES and
        # _MAX_JOURNAL_LINES at legion 41a0f2bd). This one is over both.
        old_bytes, old_lines = 32 * 1024 * 1024, 100_000
        middle, last = 50_000, old_lines + 10
        items, parent = [header(), raw_prompt(), assistant('first', 'prompt')], 'first'
        for number in range(4, last):
            item = (assistant('middle', parent) if number == middle else
                    entry('custom', f'n{number}', parent, customType='fixture-noise', data='x' * 300))
            items.append(item)
            parent = item['id']
        items.append(assistant('last', parent))
        journal = b''.join(json.dumps(item).encode() + b'\n' for item in items)
        del items
        self.assertGreater(len(journal), old_bytes)
        self.assertEqual(journal.count(b'\n'), last)
        store = Store(inventory=[row(1, path=FILE)], messages=[turn(3), turn(middle), turn(last)])
        expected = [(3, 1), (middle, 2), (last, 3)]
        route = ledger_inputs.LegionSessions({HOST: 'fixture-reader'})
        tracemalloc.start()
        try:
            with io.BufferedReader(ledger_inputs._LegionJournal(legion_rows(journal)), 64 * 1024) as stream:
                read = sum(1 for _ in ledger_inputs._journal_lines(stream))
            _, peak = tracemalloc.get_traced_memory()
        finally:
            tracemalloc.stop()
        self.assertEqual(read, last)
        # Parts are 1 MiB: the read holds a few of them, never the journal.
        self.assertLess(peak, 8 * 1024 * 1024)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with patch.object(ledger_inputs, 'stream_rows', return_value=legion_rows(journal)):
                [session] = store.sessions(legion_sessions=route)
            self.assertEqual((session['source'], session['complete'], session['source_stats'].get('raw_error')),
                             ('legion-postgres', True, None))
            self.assertEqual([e['line'] for e in session['events'] if e['kind'] == 'turn'], [3, middle, last])
            # The parse keeps one small event for each identified entry: it grows with the line count.
            self.assertEqual(sum(e['kind'] == 'link' for e in session['events']), last - 5)
            services = root / 'services.json'
            services.write_text(json.dumps({HOST: 'fixture-reader'}))
            with patch.object(ledger_inputs, 'stream_rows', return_value=legion_rows(journal)):
                _, remote = self.build(root / 'legion', store, '--legion-services', str(services))
            (root / FILE).parent.mkdir()
            (root / FILE).write_bytes(journal)
            _, local = self.build(root / 'local', store, '--local-host', HOST, '--local-root', str(root))
        self.assertEqual([(t['raw_line'], t['turn'], t['source']) for t in remote],
                         [(*pair, 'legion-postgres') for pair in expected])
        self.assertEqual([(t['raw_line'], t['turn'], t['source']) for t in local],
                         [(*pair, 'local-journal') for pair in expected])

    def test_planted_store_turn_shift_does_not_reach_the_turn_numbers(self):
        bash_call = [{'type': 'toolCall', 'id': 'call', 'name': 'bash', 'arguments': {'command': 'true'}}]
        entries = [header(), raw_prompt(), assistant('a', 'prompt'),
                   entry('message', 'b', 'a', message={'role': 'assistant', 'content': bash_call}),
                   entry('message', 'r', 'b', message={'role': 'toolResult', 'toolCallId': 'call',
                                                        'toolName': 'bash', 'isError': False,
                                                        'content': [{'type': 'text', 'text': 'ok'}]}),
                   assistant('c', 'r')]
        journal = ''.join(json.dumps(item) + '\n' for item in entries)
        # Planted shift: the store copy has no row for the tool-call-only reply on line 4, as the
        # real store has none for most of them, and its ancestry is complete, so it looks whole.
        store = Store(inventory=[row(1, path=FILE)], context_rows=[
            context(2, 'system-prompt', {'digest': 'd'}, digest='d', entry_id='prompt'),
            context(2, 'system-prompt', 'recorded prompt', index=0, digest='d', entry_id='prompt'),
            context(3, 'assistant-tools', {}, entry_id='a', parent_id='prompt'),
            context(6, 'assistant-tools', {}, entry_id='c', parent_id='a'),
        ], messages=[turn(3), turn(6)])
        store_count = {3: 1, 6: 2}
        journal_count = {}
        for line, item in enumerate(entries, 1):
            if item.get('message', {}).get('role') == 'assistant':
                journal_count[line] = len(journal_count) + 1
        self.assertEqual(journal_count, {3: 1, 4: 2, 6: 3})
        self.assertNotEqual(store_count[6], journal_count[6])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            services = root / 'services.json'
            services.write_text(json.dumps({HOST: 'fixture-reader'}))
            [stored] = store.sessions()
            self.assertEqual(stored['source_stats']['store_gaps'], [])
            with patch.object(ledger_inputs, 'stream_rows', return_value=legion_rows(journal)):
                receipt, turns = self.build(root / 'read', store, '--legion-services', str(services))
            self.assertEqual({t['raw_line']: t['turn'] for t in turns}, journal_count)
            self.assertEqual({t['source'] for t in turns}, {'legion-postgres'})
            self.assertEqual(receipt['sessions_without_journal'], 0)
            # Without its journal the session has no numbered rows, rather than the store's count.
            with patch.object(ledger_inputs, 'stream_rows', return_value=(r for r in ())):
                error = self.build(root / 'unread', store, '--legion-services', str(services), status=1)
            self.assertEqual(error, 'ledger: No eligible assistant turns: no session was read from its journal '
                                    '(inventoried Legion journal is missing (1))\n')

    def test_unreadable_provider_call_still_counts_as_a_journal_turn(self):
        long_call = entry('message', 'b', 'a', message={'role': 'assistant', 'content': [
            {'type': 'toolCall', 'id': 'call', 'name': 'write', 'arguments': {'content': 'x' * 2048}}]})
        short_call = entry('message', 'b', 'a', message={'role': 'assistant', 'content': [
            {'type': 'toolCall', 'id': 'call', 'name': 'write', 'arguments': {'content': 'x'}}]})
        long_result = entry('message', 'b', 'a', message={'role': 'toolResult', 'toolCallId': 'call', 'toolName': 'write',
                                                           'isError': False, 'content': [{'type': 'text', 'text': 'x' * 2048}]})
        reply = entry('message', 'r', 'b', message={'role': 'toolResult', 'toolCallId': 'call', 'toolName': 'write',
                                                     'isError': False, 'content': [{'type': 'text', 'text': 'ok'}]})
        # The store, as it does for most replies that only call a tool, has no row for line 4.
        store = Store(inventory=[row(1, path=FILE)], messages=[turn(3), turn(6)])
        cases = [
            ('over-long call', long_call, {3: 1, 4: 2, 6: 3}),
            ('cut call', json.dumps(long_call)[:300].encode(), {3: 1, 4: 2, 6: 3}),
            ('call with an invalid timestamp', {**short_call, 'timestamp': 'not a time'}, {3: 1, 6: 3}),
            ('over-long tool result', long_result, {3: 1, 6: 2}),
            ('record of unknown kind', b'{"id": "b", "type": "message"', None),
        ]
        for case, middle, numbers in cases:
            with self.subTest(case=case), tempfile.TemporaryDirectory() as tmp, \
                    patch.object(ledger_inputs, '_MAX_JOURNAL_LINE', 512):
                root = Path(tmp)
                local_journal(root, [header(), raw_prompt(), assistant('a', 'prompt'), middle, reply, assistant('c', 'r')])
                if numbers is None:
                    error = self.build(root / 'out', store, '--local-host', HOST, '--local-root', str(root), status=1)
                    self.assertEqual(error, 'ledger: No eligible assistant turns: no session was read from its journal '
                                            '(raw journal has a record of unknown kind before a turn, so the turn '
                                            'numbers are unknown (1))\n')
                    continue
                _, turns = self.build(root / 'out', store, '--local-host', HOST, '--local-root', str(root))
                self.assertEqual({t['raw_line']: t['turn'] for t in turns}, numbers)
                self.assertEqual({t['source'] for t in turns}, {'local-journal'})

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
        self.assertEqual([e['line'] for e in full['events'] if e['kind'] == 'history_gap'], [4, 5])
        self.assertTrue(full['source_stats'].get('raw_error'))

    def test_build_skipped_oversized_patch_cannot_load_old_skill_on_restored_branch(self):
        old_path, new_path = '/fixture/old/SKILL.md', '/fixture/new/SKILL.md'
        old = f'[Skill file: {old_path}]\nUse the old receipt.'
        new = f'[Skill file: {new_path}]\nUse the new receipt.'
        entries = [header(), raw_prompt(), skill_call('old-read', 'old-call', 'prompt'),
                   skill_result('old-result', 'old-call', 'old-read', old),
                   assistant('before', 'old-result'),
                   entry('custom', 'rewrite', 'before', customType='entry_patch', data={'patches': [
                       {'entryId': 'old-result', 'message': {
                           'content': [{'type': 'text', 'text': '[shaken]' + 'x' * 1024}]}},
                   ]}),
                   assistant('restore-old', 'old-result'),
                   skill_call('new-read', 'new-call', 'restore-old'),
                   skill_result('new-result', 'new-call', 'new-read', new),
                   assistant('after', 'new-result')]
        store = Store(inventory=[row(1, path=FILE)], messages=[turn(n) for n in (3, 5, 7, 8, 10)])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            local_journal(root, entries)
            for limit in (2048, 512):
                with self.subTest(limit=limit), patch.object(ledger_inputs, '_MAX_JOURNAL_LINE', limit):
                    out = root / f'out-{limit}'
                    receipt, turns = self.build(out, store, '--local-host', HOST, '--local-root', str(root),
                                                '--local-read-rate', '100000000')
                    self.assertEqual([(t['raw_line'], t['source'], t['skill_text_observed']) for t in turns],
                                     [(3, 'local-journal', False), (5, 'local-journal', True),
                                      (7, 'local-journal', False), (8, 'local-journal', False),
                                      (10, 'local-journal', True)])
                    self.assertEqual(turns[2]['skill_default'], 'unknown')
                    passages = [json.loads(line) for line in (out / 'passages.jsonl').read_text().splitlines()]
                    self.assertEqual({(p['turn'], p['file']) for p in passages
                                      if p['file'] in {old_path, new_path} and p['state'] == 'loaded'},
                                     {(2, old_path), (5, new_path)})
                    self.assertEqual(bool(receipt['source_gaps']['raw_error']), limit == 512)
                    self.assertEqual(receipt['source_gaps']['raw_gaps'].get('history', 0), int(limit == 512))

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

    def test_direct_delivery_uses_the_pinned_skill_templates(self):
        path = '/fixture/example/SKILL.md'
        skill = '# Verify\n\nUse the receipt.'
        autoload = '# Verify\n\nUse the receipt.\n\n---\n\nSkill: /fixture/example/SKILL.md'
        invoked = (
            '[IMPORTANT: User invoked the "example" skill; follow its instructions. Full skill below.]\n\n'
            '# Verify\n\nUse the receipt.\n\n---\n\n[Skill directory: /fixture/example]\n'
            'Resolve relative paths in this skill (e.g. `scripts/foo.js`, `templates/config.yaml`) against '
            'this absolute directory; read referenced assets and templates; run scripts with the terminal '
            'tool when skill instructions call for it.'
        )
        for template, normalized_kind, normalized_text in (
                (autoload, 'skill', skill), (invoked, 'skill_gap', None)):
            for args in ('', '\nUser: print this\nand that'):
                with self.subTest(template=normalized_kind, args=args), tempfile.TemporaryDirectory() as root:
                    content = template + args
                    details = {'name': 'example', 'path': path}
                    if args:
                        details['args'] = 'print this\nand that'
                    local_journal(root, [header(), raw_prompt(),
                                         entry('custom_message', 'skill', 'prompt', customType='skill-prompt',
                                               content=content, display=False, details=details),
                                         assistant('after', 'skill')])
                    store = Store(messages=[row(3, kind='system', role='custom:skill-prompt', text=content),
                                            turn(4)])
                    [raw] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
                    [stored] = store.sessions(target_files={KEY})
                    self.assertEqual([(e['kind'], e['file'], e.get('text')) for e in raw['events']
                                      if e['kind'].startswith('skill')], [('skill', path, skill)])
                    normalized_file = path if normalized_kind == 'skill' else 'journal://custom/skill-prompt'
                    self.assertEqual([(e['kind'], e['file'], e.get('text')) for e in stored['events']
                                      if e['kind'].startswith('skill')],
                                     [(normalized_kind, normalized_file, normalized_text)])

    def test_autoload_footer_needs_the_pinned_separator_and_an_absolute_path(self):
        for text in ('Role instructions.\n\n---\nSkill: /fixture/example/SKILL.md',
                     'Role instructions.\n\n---\n\nSkill: a topic, not a file'):
            with self.subTest(text=text):
                [session] = Store(messages=[row(3, kind='system', role='custom:skill-prompt', text=text),
                                            turn(4)]).sessions(target_files={KEY})
                self.assertEqual([(e['file'], e['text']) for e in session['events'] if e['kind'] == 'skill'],
                                 [('journal://custom/skill-prompt', text)])

    def test_successful_explicit_skill_file_reads_use_the_banner_or_leave_a_gap(self):
        path = '/fixture/example/SKILL.md'
        relative, selected = 'example/SKILL.md', '~/fixture/SKILL.md:raw:1-3'
        plain = '1: # Verify\n2: Use the receipt.'
        exact = f'[Skill file: {path}]\n# Verify\n\nUse the receipt.'
        cases = [
            ('plain', path, plain, False),
            ('exact', relative, exact, False),
            ('selected', selected, plain, False),
            ('failed', path, 'File not found', True),
        ]
        entries = [header(), raw_prompt()]
        messages, calls = [], []
        parent = 'prompt'
        for name, argument, text, failed in cases:
            line = len(entries) + 1
            entries += [skill_call('call-' + name, name, parent, argument),
                        skill_result('result-' + name, name, 'call-' + name, text, is_error=failed)]
            parent = 'result-' + name
            calls.append(read_call(name, line, line + 1, failed, argument))
            messages += [turn(line), result(name, line + 1, text)]
        store = Store(messages=messages, calls=calls)
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, entries)
            [raw] = store.sessions(target_files={KEY}, local_host=HOST, local_root=root)
        [stored] = store.sessions(target_files={KEY})
        for session, source in ((raw, 'local-journal'), (stored, 'transcript-store')):
            with self.subTest(source=source):
                self.assertEqual(session['source'], source)
                self.assertEqual([(e['kind'], e['line'], e['file'], e.get('text')) for e in session['events']
                                  if e['kind'].startswith('skill')],
                                 [('skill_gap', 4, path, None),
                                  ('skill', 6, path, '# Verify\n\nUse the receipt.'),
                                  ('skill_gap', 8, selected, None)])

    def test_entry_patch_invalidates_only_the_rewritten_skill_lines(self):
        path = '/fixture/example/SKILL.md'
        block = '```text\n' + 'recorded block text\n' * 420 + '```'
        direct = '# Verify\n\n' + block + f'\n\n---\n\nSkill: {path}'
        read = f'[Skill file: {path}]\nUse the receipt.'
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [
                header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                skill_result('result', 'call', 'read', read),
                entry('custom_message', 'direct', 'result', customType='skill-prompt', content=direct,
                      display=False, details={'name': 'example', 'path': path}),
                assistant('before', 'direct'),
                entry('custom', 'shake', 'before', customType='entry_patch', data={'patches': [
                    {'entryId': 'direct', 'entry': {'content': direct.replace(block, '[shaken ~420 tokens]')}},
                    {'entryId': 'result', 'message': {'content': [{'type': 'text', 'text': '[shaken ~420 tokens]'}],
                                                     'prunedAt': 1}},
                    {'entryId': 'before', 'message': {'contextSnapshot': {}}},
                ]}),
                assistant('after', 'shake'),
                entry('custom', 'later-patch', 'after', customType='entry_patch', data={'patches': [
                    {'entryId': 'direct', 'entry': {'content': direct}},
                    {'entryId': 'result', 'message': {'content': [{'type': 'text', 'text': read}]}},
                ]}),
                assistant('after-later-patch', 'later-patch'),
            ])
            [raw] = Store(messages=[turn(6), turn(8), turn(10)]).sessions(
                target_files={KEY}, local_host=HOST, local_root=root)
        self.assertTrue(raw['complete'])
        self.assertEqual([(e['kind'], e['line'], e.get('target_line')) for e in raw['events']
                          if e['kind'].startswith('skill')],
                         [('skill', 4, None), ('skill', 5, None),
                          ('skill_patch', 7, 5), ('skill_patch', 7, 4)])
        self.assertEqual([(e['entry_id'], e['parent_id']) for e in raw['events']
                          if e['line'] == 7 and e.get('entry_id')], [('shake', 'before')])

    def test_metadata_and_unchanged_instruction_text_in_entry_patch_do_not_invalidate(self):
        path = '/fixture/example/SKILL.md'
        direct = f'Use the receipt.\n\n---\n\nSkill: {path}'
        read = f'[Skill file: {path}]\nUse the receipt.'
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [
                header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                skill_result('result', 'call', 'read', read),
                entry('custom_message', 'direct', 'result', customType='skill-prompt', content=direct,
                      display=False, details={'name': 'example', 'path': path}),
                entry('custom', 'other', 'direct', customType='entry_patch', data={'patches': [
                    {'entryId': 'direct', 'entry': {'content': direct + '\nUser: new argument'}},
                    {'entryId': 'result', 'message': {'content': [{'type': 'text', 'text': read}]}},
                    {'entryId': 'result', 'entry': {'content': '[shaken ~420 tokens]'}},
                    {'entryId': 'not-in-this-journal', 'entry': {'content': '[shaken ~420 tokens]'}},
                ]}),
                entry('custom', 'malformed', 'other', customType='entry_patch', data={'patches': [
                    {'entryId': 'direct', 'entry': {'content': '[shaken ~420 tokens]'}},
                    {'entryId': 'result', 'message': {'prunedAt': 'not a number'}},
                ]}),
                assistant('after', 'malformed'),
            ])
            [raw] = Store(messages=[turn(8)]).sessions(target_files={KEY}, local_host=HOST, local_root=root)
        self.assertEqual([(e['kind'], e['line']) for e in raw['events'] if e['kind'].startswith('skill')],
                         [('skill', 4), ('skill', 5)])

    def test_build_pruned_at_only_patch_stops_counting_unchanged_skill_text(self):
        path = '/fixture/example/SKILL.md'
        text = f'[Skill file: {path}]\nUse the receipt.'
        prune = {'entryId': 'result', 'message': {'prunedAt': 0}}
        rewrite = {'entryId': 'result', 'message': {'content': [{'type': 'text', 'text': text}]}}
        for patches in ([prune], [prune, rewrite]):
            with self.subTest(patches=patches), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                local_journal(root, [
                    header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                    skill_result('result', 'call', 'read', text), assistant('before', 'result'),
                    entry('custom', 'prune', 'before', customType='entry_patch', data={'patches': patches}),
                    assistant('after', 'result'),
                ])
                store = Store(inventory=[row(1, path=FILE)], messages=[turn(3), turn(5), turn(7)])
                _, turns = self.build(root / 'out', store, '--local-host', HOST, '--local-root', str(root))
                self.assertEqual([(t['raw_line'], t['skill_text_observed'], t['skill_default']) for t in turns],
                                 [(3, False, 'not_loaded'), (5, True, 'not_loaded'), (7, False, 'unknown')])

    def test_tool_result_prune_requires_the_named_observed_read_entry(self):
        notice = '[Superseded by a newer read of this file]'
        with tempfile.TemporaryDirectory() as root:
            local_journal(root, [
                header(), raw_prompt(), skill_call('read', 'call', 'prompt'),
                skill_result('result', 'call', 'read', '[Skill file: /fixture/review/SKILL.md]\nRead this.'),
                entry('custom_message', 'direct', 'result', customType='skill-prompt',
                      content='Role instructions.', display=False),
                assistant('before', 'direct'),
                entry('custom', 'malformed', 'before', customType='tool_result_prune', data={'results': [
                    {'entryId': 'result', 'notice': notice, 'prunedAt': 1},
                    {'entryId': 'direct', 'prunedAt': 1},
                ]}),
                entry('custom', 'prune', 'malformed', customType='tool_result_prune', data={'results': [
                    {'entryId': 'call', 'notice': notice, 'prunedAt': 1},
                    {'entryId': 'direct', 'notice': notice, 'prunedAt': 1},
                    {'entryId': 'result', 'notice': notice, 'prunedAt': 1},
                ]}),
                assistant('after', 'prune'),
            ])
            [raw] = Store(messages=[turn(6), turn(9)]).sessions(
                target_files={KEY}, local_host=HOST, local_root=root)
        self.assertTrue(raw['complete'])
        self.assertEqual([(e['kind'], e['line'], e.get('target_line')) for e in raw['events']
                          if e['kind'].startswith('skill')],
                         [('skill', 4, None), ('skill', 5, None), ('skill_patch', 8, 4)])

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
