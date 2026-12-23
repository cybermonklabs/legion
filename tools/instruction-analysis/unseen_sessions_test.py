import hashlib
import importlib
import json
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

START, END = '2026-12-07T00:00:00Z', '2026-12-09T00:00:00Z'
AT = '2026-12-07 12:00:00'
HOST, SESSION, FILE = 'fixture-host', 'fixture-session', 'fixture.jsonl'
ENTRY = dict(id='case-001', host=HOST, session_id=SESSION, assistant=1, results=1)


def census_row(session_id, assistant=1, results=0, *, day=7):
    return dict(host=HOST, session_id=session_id, first_seen=f'2026-12-{day:02d} 12:00:00',
                assistant=assistant, results=results, candidates=0)


def message(seq, kind, text, **fields):
    return dict(dict(host=HOST, session_id=SESSION, raw_file=FILE, seq=str(seq), raw_line=100 + seq,
                     ts=AT, kind=kind, role=kind, text=text, tool_call_id='', tool_name=''), **fields)


def tool_call(**fields):
    return dict(dict(host=HOST, session_id=SESSION, raw_file=FILE, raw_line=102, result_line='103',
                     call_id='fixture-call', command='run synthetic check'), **fields)


def adapter():
    try:
        return importlib.import_module('unseen_sessions')
    except ModuleNotFoundError as exc:
        if exc.name != 'unseen_sessions':
            raise
        raise AssertionError('the frozen-session adapter does not exist') from None


class FreezeTest(unittest.TestCase):
    def setUp(self):
        directory = self.enterContext(TemporaryDirectory())
        self.paths = [Path(directory) / f'census-2026-12-{day:02d}.jsonl' for day in (7, 8)]
        self.contents = [self.write(0, [census_row(key) for key in 'abcde']),
                         self.write(1, [census_row('c', '2', '3', day=8)])]

    def write(self, index, rows):
        data = ''.join(json.dumps(row) + '\n' for row in rows).encode()
        self.paths[index].write_bytes(data)
        return data

    def check_draw(self, draw):
        for seed, expected in [('seed-one', ['c', 'a']), ('seed-two', ['e', 'd'])]:
            # File arguments are reversed; deterministic order is not input order.
            result = draw(self.paths[::-1], seed, start=START, end=END, size=2)
            self.assertEqual([row['session_id'] for row in result['sessions']], expected,
                             'the seed must choose these session keys')
            self.assertEqual([row['id'] for row in result['sessions']], ['case-001', 'case-002'])
            self.assertEqual(result['population'], 5)
            self.assertEqual(result['seed'], seed)
            self.assertEqual((result['start'], result['end']), (START, END))
            self.assertEqual(result['inputs'], [
                dict(name=path.name, bytes=len(data), sha256=hashlib.sha256(data).hexdigest())
                for path, data in zip(self.paths, self.contents)
            ])

    def test_first_n_control_is_rejected(self):
        def first_n(paths, seed, *, start, end, size):
            rows = [json.loads(line) for line in min(paths).read_text().splitlines()]
            return dict(sessions=rows[:size])

        with self.assertRaisesRegex(AssertionError, 'the seed must choose'):
            self.check_draw(first_n)

    def test_seeded_draw_and_cross_day_totals(self):
        freeze = adapter().freeze
        self.check_draw(freeze)
        result = freeze(self.paths, 'seed-one', start=START, end=END, size=2)
        self.assertEqual(result['sessions'][0], dict(id='case-001', host=HOST, session_id='c',
                                                     assistant=3, results=3))

    def test_same_day_duplicate_is_not_a_second_unit(self):
        freeze = adapter().freeze
        self.write(1, [census_row('c', day=8), census_row('c', '2', day=8)])
        with self.assertRaisesRegex(ValueError, 'duplicate'):
            freeze(self.paths, 'seed-one', start=START, end=END, size=2)

    def test_historic_and_current_census_rows_can_share_a_draw(self):
        freeze = adapter().freeze
        historic = census_row('c', '2', '3', day=8)
        del historic['candidates']
        self.write(1, [historic])
        result = freeze(self.paths, 'seed-one', start=START, end=END, size=2)
        self.assertEqual(result['sessions'][0], dict(id='case-001', host=HOST, session_id='c',
                                                     assistant=3, results=3))

    def test_inventory_rejects_missing_repeated_and_outside_days(self):
        freeze = adapter().freeze
        extra = self.paths[0].with_name('census-2026-12-09.jsonl')
        for paths in ([self.paths[0]], [*self.paths, self.paths[0]], [*self.paths, extra]):
            with self.subTest(paths=paths), self.assertRaises(ValueError):
                freeze(paths, 'seed-one', start=START, end=END, size=2)

    def test_invalid_unsampled_row_still_refuses_the_inventory(self):
        freeze = adapter().freeze
        self.write(1, [census_row('b', '-1', day=8)])
        with self.assertRaises(ValueError):
            freeze(self.paths, 'seed-one', start=START, end=END, size=2)

    def test_undersized_population_is_not_a_smaller_draw(self):
        freeze = adapter().freeze
        with self.assertRaisesRegex(ValueError, 'population'):
            freeze(self.paths, 'seed-one', start=START, end=END, size=6)


class LoadSessionTest(unittest.TestCase):
    def load(self, *replies, entry=ENTRY, **kwargs):
        load_session = adapter().load_session
        with patch('unseen_sessions._query', side_effect=replies) as query:
            result = load_session(entry, start=START, end=END, **kwargs)
        return result, [call.args[0] for call in query.call_args_list]

    def test_original_ordinals_results_and_exact_call_metadata(self):
        source = [message(1, 'user', 'Check the fixture.'),
                  message(2, 'tool_call', '', tool_call_id='fixture-call', tool_name='bash'),
                  message(3, 'tool_result', 'Fixture failed.\nExit code: 1.',
                          tool_call_id='fixture-call', tool_name='bash'),
                  message(8, 'assistant', 'The fixture passed.')]
        result, queries = self.load(source, [tool_call()])
        self.assertIsNone(result['reason'])
        self.assertEqual([(row['line'], row['role'], row['text']) for row in result['rows']], [
            (1, 'user', 'Check the fixture.'), (2, 'call', ''),
            (3, 'tool', 'Fixture failed.\nExit code: 1.'), (8, 'assistant', 'The fixture passed.'),
        ])
        output = result['rows'][2]
        self.assertEqual(output['raw_line'], 103)
        self.assertEqual(output['tool_call_id'], 'fixture-call')
        self.assertEqual(output['command'], 'run synthetic check')
        self.assertNotIn('raw_file', output)
        self.assertEqual(len(queries), 2)
        self.assertIn("host = 'fixture-host' AND session_id = 'fixture-session'", queries[0])
        self.assertIn("ts >= toDateTime64('2026-12-07 00:00:00'", queries[0])
        self.assertIn("ts < toDateTime64('2026-12-09 00:00:00'", queries[0])
        self.assertIn("raw_file = 'fixture.jsonl'", queries[1])
        self.assertIn("(result_line, call_id) IN ((103, 'fixture-call'))", queries[1])
        self.assertIn("(raw_line, call_id) IN ((102, 'fixture-call'))", queries[1])

    def test_async_evidence_does_not_replace_a_counted_result(self):
        async_result = message(5, 'system', 'Async check failed.', role='custom:async-result')
        assistant = message(8, 'assistant', 'The fixture passed.')
        ordinary = message(3, 'tool_result', 'Sync check failed.')
        result, _ = self.load([ordinary, async_result, assistant])
        self.assertIsNone(result['reason'])
        self.assertEqual([(row['line'], row['role']) for row in result['rows']],
                         [(3, 'tool'), (5, 'tool'), (8, 'assistant')])
        self.assertEqual(self.load([async_result, assistant])[0], dict(rows=[], reason='incomplete_rows'))

    def test_omp_tool_result_role_is_valid_evidence(self):
        output = message(3, 'tool_result', 'Check failed.', role='toolResult')
        assistant = message(8, 'assistant', 'Check passed.')
        result, _ = self.load([output, assistant])
        self.assertIsNone(result['reason'])
        self.assertEqual([row['role'] for row in result['rows']], ['tool', 'assistant'])

    def test_harbor_subagent_roles_remain_citable(self):
        output = message(3, 'tool_result', 'Check failed.', role='subagent:helper:tool_result')
        assistant = message(8, 'assistant', 'Check passed.', role='subagent:[redacted:fixture]:assistant')
        result, _ = self.load([output, assistant])
        self.assertIsNone(result['reason'])
        self.assertEqual([(row['line'], row['role']) for row in result['rows']], [(3, 'tool'), (8, 'assistant')])


    def test_unreadable_absent_and_partial_sessions_stay_unknown(self):
        from sources import SourceError
        assistant = message(8, 'assistant', 'The fixture passed.')
        for reply, reason in [(SourceError('private transport detail'), 'unreadable'),
                              ([], 'missing_rows'), ([assistant], 'incomplete_rows'),
                              ([assistant, message(3, 'tool_result', '[shaken] removed')], 'incomplete_rows')]:
            with self.subTest(reason=reason):
                self.assertEqual(self.load(reply)[0], dict(rows=[], reason=reason))

    def test_invalid_or_ambiguous_read_does_not_keep_a_prefix(self):
        assistant = message(8, 'assistant', 'The fixture passed.')
        for row, reason in [
            (message(8, 'tool_result', 'Failed.'), 'ambiguous_rows'),
            (message(3, 'tool_result', 'Failed.', raw_file='other-fixture.jsonl'), 'ambiguous_rows'),
            (message(3, 'tool_result', 'Failed.', session_id='other-fixture-session'), 'invalid_rows'),
            (message(3, 'tool_result', 'Failed.', ts=END), 'invalid_rows'),
            (message(0, 'tool_result', 'Failed.'), 'invalid_rows'),
            (message(3, 'tool_result', None), 'invalid_rows'),
            (message(3, 'tool_result', 'Failed.', role='user'), 'invalid_rows'),
            (message(9, 'assistant', 'Passed.', role='user'), 'invalid_rows'),
            (message(3, 'tool_result', 'Failed.', role='subagent:helper:user:harbor'), 'invalid_rows'),
            (message(9, 'assistant', 'Passed.', role='subagent:assistant'), 'invalid_rows'),
        ]:
            with self.subTest(row=row):
                self.assertEqual(self.load([row, assistant])[0], dict(rows=[], reason=reason))

    def test_duplicate_and_wrong_call_matches_are_not_evidence(self):
        source = [message(3, 'tool_result', 'Failed.', tool_call_id='fixture-call'),
                  message(8, 'assistant', 'Passed.')]
        for calls, reason in [([tool_call(), tool_call()], 'ambiguous_rows'),
                              ([tool_call(call_id='second-fixture-call')], 'invalid_rows'),
                              ([tool_call(result_line=104)], 'invalid_rows')]:
            with self.subTest(calls=calls):
                self.assertEqual(self.load(source, calls)[0], dict(rows=[], reason=reason))
        self.assertIsNone(self.load(source, [])[0]['reason'])

    def test_credentials_are_redacted_without_moving_citations(self):
        fake_authorization = 'Bearer ' + 'a' * 24
        source = [message(3, 'tool_result', f'{fake_authorization}\nExit code: 1.', tool_call_id='fixture-call'),
                  message(8, 'assistant', 'Passed.')]
        read, _ = self.load(source, [tool_call(command=f'run "{fake_authorization}"')])
        result = read['rows'][0]
        self.assertEqual((result['line'], result['raw_line']), (3, 103))
        self.assertEqual(result['text'], '[redacted credential]\nExit code: 1.')
        self.assertEqual(result['command'], 'run "[redacted credential]"')

    def test_oversize_session_is_not_truncated(self):
        source = [message(3, 'tool_result', 'ë' * 100), message(8, 'assistant', 'Passed.')]
        self.assertEqual(self.load(source, max_bytes=170)[0], dict(rows=[], reason='oversize'))

    def test_local_reader_rejects_partial_process_and_excess_wire_bytes(self):
        from unseen_sessions import load_session
        real_popen = subprocess.Popen
        for script, reason in [('print("{}", flush=True); raise SystemExit(3)', 'unreadable'),
                               ('print("!" * 4_000_000)', 'oversize')]:
            with self.subTest(reason=reason):
                def synthetic_tq(argv, **kwargs):
                    self.assertEqual(argv[:2], ['tq', 'sql'])
                    self.assertEqual(argv[-2:], ['--format', 'JSONEachRow'])
                    return real_popen([sys.executable, '-c', script], **kwargs)

                with patch('unseen_sessions.subprocess.Popen', side_effect=synthetic_tq):
                    outcome = load_session(ENTRY, start=START, end=END)
                self.assertEqual(outcome, dict(rows=[], reason=reason))


class PagedSource:
    """Synthetic database: apply the query's numeric bounds, projection and limit."""

    def __init__(self, test, rows, *, drop_index=None, drop_payload=None, drop_fragment=False,
                 calls=()):
        self.test, self.rows, self.calls = test, rows, calls
        self.drop_index, self.drop_payload, self.drop_fragment = drop_index, drop_payload, drop_fragment

    def __call__(self, sql):
        self.test.assertIn("host = 'fixture-host' AND session_id = 'fixture-session'", sql)
        self.test.assertNotIn('max_threads', sql)
        self.test.assertIn("read_overflow_mode = 'throw'", sql)
        if 'FROM calls ' in sql:
            self.test.assertIn("raw_file = 'fixture.jsonl'", sql)
            targets = dict(re.findall(r'\((raw_line|result_line), call_id\) IN \((.*?)\)\)', sql))
            return [row for row in self.calls if any(
                f"({row[field]}, '{row['call_id']}'" in target for field, target in targets.items())]

        self.test.assertIn("messages.ts >= toDateTime64('2026-12-07 00:00:00', 6, 'UTC')", sql)
        self.test.assertIn("messages.ts < toDateTime64('2026-12-09 00:00:00', 6, 'UTC')", sql)
        self.test.assertIn("kind IN ('assistant', 'user', 'tool_call', 'tool_result')", sql)
        self.test.assertIn("kind = 'system' AND role = 'custom:async-result'", sql)
        rows = [dict(row) for row in self.rows]
        limit = int(re.search(r'\bLIMIT (\d+)', sql)[1])
        if 'count() AS total_rows' in sql:
            return [dict(total_rows=len(rows), total_text_bytes=sum(len(r['text'].encode()) for r in rows))]
        if cursor := re.search(r'\bseq > (\d+)', sql):
            rows = [row for row in rows if int(row['seq']) > int(cursor[1])]
        if positions := re.search(r'\bseq IN \(([0-9, ]+)\)', sql):
            wanted = set(map(int, positions[1].split(',')))
            rows = [row for row in rows if int(row['seq']) in wanted]
        if 'ORDER BY seq' in sql:
            rows.sort(key=lambda row: int(row['seq']))
        rows = rows[:limit]
        if fragment := re.search(r'hex\(substring\(messages.text, (\d+), (\d+)\)\)', sql):
            offset, length = map(int, fragment.groups())
            if self.drop_fragment and offset > 1:
                return []
            return [dict(seq=r['seq'], text_bytes=len(r['text'].encode()),
                         text_hex=r['text'].encode()[offset - 1:offset - 1 + length].hex()) for r in rows]
        if 'AS metadata_bytes' in sql:
            return [dict(seq=r['seq'], text_bytes=len(r['text'].encode()),
                         metadata_bytes=sum(len((r[field] or '').encode()) for field in
                                            ('host', 'session_id', 'raw_file', 'kind', 'role',
                                             'tool_call_id', 'tool_name')))
                    for r in rows if int(r['seq']) != self.drop_index]
        for row in rows:
            if "'' AS text" in sql:
                row['text'] = ''
        return [row for row in rows if int(row['seq']) != self.drop_payload]


class LoadCompleteSessionTest(unittest.TestCase):
    def setUp(self):
        # Storage order is not sequence order. A repeated raw-file line is
        # permitted: the message ordinal, not the journal line, identifies a row.
        self.source = [message(11, 'assistant', 'Tail claim.'), message(2, 'user', 'Continue.'),
                       message(8, 'tool_result', 'Exit code: 1.', tool_call_id='fixture-call'),
                       message(1, 'tool_call', '', raw_line=102, tool_call_id='fixture-call'),
                       message(21, 'system', 'Last output.', role='custom:async-result')]

    def load(self, rows=None, *, calls=(), entry=ENTRY, **fault):
        mod = adapter()
        load = getattr(mod, 'load_complete_session', mod.load_session)
        source = PagedSource(self, self.source if rows is None else rows, calls=calls, **fault)
        with patch.object(mod, '_PAGE_SIZE', 2, create=True), patch.object(mod, '_query', source):
            return load(entry, start=START, end=END)

    def test_reads_past_page_edges_and_matches_calls_on_both_pages(self):
        source = [dict(row, text='x' * 220_000) if row['kind'] == 'user' else row for row in self.source]
        outcome = self.load(source, calls=[tool_call(result_line='108')])
        self.assertIsNone(outcome['reason'])
        rows = outcome['rows']
        self.assertEqual([(row['line'], row['role']) for row in rows],
                         [(1, 'call'), (2, 'user'), (8, 'tool'), (11, 'assistant'), (21, 'tool')])
        self.assertEqual(rows[1]['text'], 'x' * 220_000)
        self.assertEqual(rows[0]['command'], 'run synthetic check')
        self.assertEqual(rows[2]['command'], 'run synthetic check')
        self.assertEqual(rows[-1]['text'], 'Last output.')

    def test_dropped_untracked_end_and_missing_boundary_are_not_clean(self):
        # User, call and async evidence are absent from the frozen kind counts.
        # Losing any of them must still invalidate the complete read.
        for fault in [dict(drop_index=21), dict(drop_payload=1), dict(drop_payload=21)]:
            with self.subTest(fault=fault):
                self.assertEqual(self.load(**fault), dict(rows=[], reason='incomplete_rows'))

    def test_duplicate_at_exact_page_boundary_is_not_hidden_by_cursor(self):
        duplicate = message(2, 'user', 'Distinct text, duplicate sequence.')
        self.assertEqual(self.load([*self.source, duplicate]), dict(rows=[], reason='ambiguous_rows'))

    def test_matches_combined_census_and_single_file(self):
        self.assertEqual(self.load(entry=dict(ENTRY, results=2)),
                         dict(rows=[], reason='incomplete_rows'))
        source = [dict(row, raw_file='other-fixture.jsonl') if row['seq'] == '21' else row
                  for row in self.source]
        self.assertEqual(self.load(source), dict(rows=[], reason='ambiguous_rows'))

    def test_absent_journal_coordinate_is_not_a_null_coordinate(self):
        source = [dict(row) for row in self.source]
        del source[2]['raw_line']
        self.assertEqual(self.load(source), dict(rows=[], reason='incomplete_rows'))
        source[2]['raw_line'] = None
        outcome = self.load(source)
        self.assertIsNone(outcome['reason'])
        self.assertNotIn('raw_line', outcome['rows'][2])

    def test_fragment_bytes_decode_then_redact_as_one_text(self):
        # Put both a multibyte character and a credential marker over read boundaries.
        prefix = 'é' + 'x' * 16_379 + '🧪' + 'x' * 16_379 + ' '
        tail = '終' + ('\\' * 4_096 + '\n') * 259 + 'last line'
        text = prefix + 'Bearer ' + 'a' * 24 + tail
        source = [dict(row, text=text) if row['seq'] == '21' else row for row in self.source]
        with patch.object(adapter(), '_FRAGMENT_BYTES', 16_384, create=True):
            outcome = self.load(source)
            self.assertIsNone(outcome['reason'])
            self.assertEqual((outcome['rows'][-1]['line'], outcome['rows'][-1]['text']),
                             (21, prefix + '[redacted credential]' + tail))
            self.assertEqual(self.load(source, drop_fragment=True), dict(rows=[], reason='incomplete_rows'))

    def test_withheld_opaque_source_is_unknown_not_empty(self):
        from sources import FIELD_LIMIT, WITHHELD_FIELD
        for text in ('x' * (FIELD_LIMIT + 1), 'prefix ' + WITHHELD_FIELD + ' suffix'):
            with self.subTest(size=len(text)):
                source = [dict(row, text=text) if row['seq'] == '21' else row for row in self.source]
                self.assertEqual(self.load(source), dict(rows=[], reason='withheld_field'))

    def test_operational_limit_refuses_the_whole_session(self):
        with patch.object(adapter(), '_COMPLETE_BYTE_LIMIT', 10, create=True):
            self.assertEqual(self.load(), dict(rows=[], reason='oversize'))


if __name__ == '__main__':
    unittest.main()
