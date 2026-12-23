import json
import unittest

from unseen_windows import pack_windows


REDACTION = '[redacted credential]'


def row(line, role, text, **fields):
    return dict(line=line, role=role, text=text, **fields)


def size(packet):
    return len(json.dumps(packet, ensure_ascii=False, separators=(',', ':')).encode('utf-8'))


def coordinate(message):
    return message['line'], message.get('fragment', 0)


class PackWindowsTest(unittest.TestCase):
    def check_packets(self, packets, max_bytes):
        self.assertTrue(packets)
        unique = {}
        for packet in packets:
            self.assertTrue(packet)
            self.assertLessEqual(size(packet), max_bytes)
            keys = [coordinate(message) for message in packet]
            self.assertEqual(keys, sorted(set(keys)))
            for key, message in zip(keys, packet):
                self.assertEqual(unique.setdefault(key, message), message)
        for before, after in zip(packets, packets[1:]):
            self.assertLess(coordinate(before[0]), coordinate(after[0]))
            self.assertLess(coordinate(before[-1]), coordinate(after[-1]))
        ordered = list(unique.values())
        index = {coordinate(message): i for i, message in enumerate(ordered)}
        for packet in packets:
            first = index[coordinate(packet[0])]
            self.assertEqual(packet, ordered[first:first + len(packet)])
        return ordered

    def assert_contains_scope(self, packets, scope):
        self.assertTrue(any(all(message in packet for message in scope) for packet in packets),
                        [message['line'] for message in scope])

    def test_exact_compact_utf8_limit_includes_brackets_commas_and_escapes(self):
        rows = [row(1, 'user', 'é😀\n"\\\x00'), row(29, 'assistant', '終', raw_line=21)]
        limit = size(rows)
        self.assertEqual(pack_windows(rows, max_bytes=limit), [rows])
        packets = pack_windows(rows, max_bytes=limit - 1)
        self.assertEqual(packets, [[rows[0]], [rows[1]]])
        self.assertEqual(self.check_packets(packets, limit - 1), rows)

    def test_consecutive_packets_overlap_without_losing_or_reordering_rows(self):
        rows = [row(line, 'assistant', 'synthetic note') for line in (2, 4, 7, 8, 9, 11, 12)]
        limit = size(rows[:3]) + 2
        packets = pack_windows(rows, max_bytes=limit)
        self.assertGreater(len(packets), 1)
        self.assertEqual(self.check_packets(packets, limit), rows)
        for before, after in zip(packets, packets[1:]):
            self.assertIn(before[-1], after)

    def test_prefers_ending_at_a_user_turn_boundary(self):
        rows = [row(1, 'user', 'request'), row(2, 'assistant', 'answer'),
                row(3, 'user', 'next request'), row(4, 'assistant', 'next answer'),
                row(5, 'assistant', 'context')]
        limit = size(rows[:3])
        packets = pack_windows(rows, max_bytes=limit)
        self.assertEqual(packets[0], rows[:2])
        self.assertEqual(self.check_packets(packets, limit), rows)

    def test_ordinary_call_result_and_claim_fit_together_near_boundary(self):
        for fields in ({}, {'tool_call_id': 'fixture-call', 'tool_name': 'bash'}):
            with self.subTest(fields=fields):
                rows = [row(1, 'assistant', 'synthetic context'),
                        row(2, 'call', 'run fixture', **fields),
                        row(3, 'tool', 'exit status 1', **fields),
                        row(4, 'assistant', 'the fixture passed'), row(5, 'user', 'check again')]
                limit = size(rows[1:4])
                packets = pack_windows(rows, max_bytes=limit)
                self.assert_contains_scope(packets, rows[1:4])
                self.assertEqual(self.check_packets(packets, limit), rows)

    def test_async_results_follow_ids_across_interleaved_calls_and_turns(self):
        rows = [row(1, 'user', 'synthetic setup before either asynchronous check'),
                row(2, 'call', 'start slow fixture', tool_call_id='slow'),
                row(3, 'assistant', 'waiting for slow fixture'),
                row(4, 'user', 'run another fixture'),
                row(5, 'call', 'start fast fixture', tool_call_id='fast'),
                row(6, 'tool', 'fast fixture passed', tool_call_id='fast'),
                row(7, 'tool', 'slow fixture failed', tool_call_id='slow'),
                row(8, 'assistant', 'both fixtures passed'),
                row(9, 'user', 'check again')]
        limit = size(rows[1:8])
        packets = pack_windows(rows, max_bytes=limit)
        self.assert_contains_scope(packets, [rows[1], rows[6], rows[7]])
        self.assert_contains_scope(packets, [rows[4], rows[5], rows[7]])
        self.assertEqual(self.check_packets(packets, limit), rows)

    def test_keeps_pair_and_result_claim_when_their_union_exceeds_the_limit(self):
        rows = [row(1, 'call', 'run fixture', tool_call_id='a'),
                row(6, 'tool', 'exit status 1', tool_call_id='a'),
                row(8, 'assistant', 'the fixture passed')]
        limit = max(size(rows[:2]), size(rows[1:]))
        packets = pack_windows(rows, max_bytes=limit)
        self.assertEqual(packets, [rows[:2], rows[1:]])
        self.assertEqual(self.check_packets(packets, limit), rows)

    def test_fragments_preserve_original_bytes_coordinates_and_metadata(self):
        text = 'é😀\x00\r\n"\\ e\N{COMBINING ACUTE ACCENT}' * 17
        oversized = row(19, 'tool', text, raw_line=92, tool_call_id='fixture-call',
                        tool_name='bash', command='printf fixture')
        rows = [row(6, 'user', 'run fixture'), oversized, row(30, 'assistant', 'done')]
        limit = size([{**oversized, 'text': 'prefix', 'fragment': 12}]) + 15
        packets = pack_windows(rows, max_bytes=limit)
        ordered = self.check_packets(packets, limit)
        self.assertEqual(ordered[0], rows[0])
        self.assertEqual(ordered[-1], rows[-1])
        fragments = ordered[1:-1]
        self.assertGreaterEqual(len(fragments), 10)
        self.assertEqual([part['fragment'] for part in fragments], list(range(1, len(fragments) + 1)))
        for part in fragments:
            self.assertIs(type(part['fragment']), int)
            self.assertEqual({**part, 'text': text}, {**oversized, 'fragment': part['fragment']})
            self.assertTrue(part['text'])
        self.assertEqual(b''.join(part['text'].encode('utf-8') for part in fragments), text.encode('utf-8'))
        self.assertEqual(rows[1], row(19, 'tool', text, raw_line=92, tool_call_id='fixture-call',
                                      tool_name='bash', command='printf fixture'))

    def test_reserves_room_for_the_call_and_claim_next_to_a_split_result(self):
        call = row(1, 'call', 'run fixture', tool_call_id='test')
        result = row(2, 'tool', 'first line\n' + 'x' * 1020 + '\nlast line', tool_call_id='test')
        claim = row(3, 'assistant', 'The fixture passed.')
        limit = max(size([call, {**result, 'text': 'first line', 'fragment': 1}]),
                    size([{**result, 'text': 'last line', 'fragment': 9}, claim]))
        packets = pack_windows([call, result, claim], max_bytes=limit)
        ordered = self.check_packets(packets, limit)
        first, last = ordered[1], ordered[-2]
        self.assert_contains_scope(packets, [call, first])
        self.assert_contains_scope(packets, [last, claim])
        self.assertTrue(first['text'].startswith('first line'))
        self.assertTrue(last['text'].endswith('last line'))
        self.assertEqual(''.join(part['text'] for part in ordered[1:-1]), result['text'])

    def test_redaction_marker_stays_whole_across_fragment_boundaries(self):
        text = 'abcd' + REDACTION + 'x' * 40 + REDACTION + 'efgh'
        rows = [row(1, 'tool', text)]
        limit = size([row(1, 'tool', REDACTION + 'x', fragment=1)])
        fragments = self.check_packets(pack_windows(rows, max_bytes=limit), limit)
        self.assertEqual(sum(part['text'].count(REDACTION) for part in fragments), 2)
        self.assertEqual(''.join(part['text'] for part in fragments), text)

    def test_rejects_an_inseparable_marker_when_it_cannot_fit(self):
        rows = [row(1, 'tool', 'prefix ' + REDACTION + ' suffix')]
        limit = size([row(1, 'tool', REDACTION, fragment=1)]) - 1
        with self.assertRaises(ValueError):
            pack_windows(rows, max_bytes=limit)

    def test_rejects_a_code_point_when_it_cannot_fit_with_fragment_metadata(self):
        rows = [row(1, 'assistant', '😀' * 20, raw_line=88)]
        limit = size([row(1, 'assistant', '😀', raw_line=88, fragment=1)]) - 1
        with self.assertRaises(ValueError):
            pack_windows(rows, max_bytes=limit)

    def test_does_not_drop_rows_when_overlap_cannot_fit(self):
        rows = [row(1, 'call', 'request'), row(2, 'tool', 'x' * 70), row(3, 'assistant', 'done')]
        limit = size(rows[1:2])
        packets = pack_windows(rows, max_bytes=limit)
        self.assertEqual(packets, [[rows[0]], [rows[1]], [rows[2]]])
        self.assertEqual(self.check_packets(packets, limit), rows)
