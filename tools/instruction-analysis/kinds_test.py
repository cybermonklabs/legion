from functools import partial
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest


def _episodes(count):
    return [{'id': f'example:{i}', 'before': [{'raw_line': 1}], 'after': [],
             'message': {'raw_line': 2, 'text': ('failed ' if i % 2 else 'clean ') + str(i)}}
            for i in range(count)]


def _reader(model, purpose, _, state):
    if purpose == 'free label':
        failed = state['human_message']['text'].startswith('failed')
        return {'_model': model, 'failures': [{'description': 'Failed check', 'lines': [1, 2]}] if failed else []}
    if purpose == 'freeze check':
        failed = state['episode']['human_message']['text'].startswith('failed')
        return {'_model': model, 'kinds': ['failed_check'] if failed else []}
    raise AssertionError(f'unexpected reader purpose: {purpose}')


def _validation_rows(path):
    return [json.loads(line) for line in (path / 'freeze-check.jsonl').read_text().splitlines()]


class KindsTest(unittest.TestCase):
    def test_alpha_distinguishes_agreement_disagreement_and_no_variance(self):
        from kinds import nominal_alpha
        self.assertEqual(nominal_alpha([(True, True), (False, False)]), 1.0)
        self.assertEqual(nominal_alpha([(False, False)] * 50), None)
        self.assertAlmostEqual(nominal_alpha([(True, False), (False, True)]), -0.5)
        self.assertAlmostEqual(nominal_alpha([(True, True), (False, False), (True, False)]), 4 / 9)

    def test_stop_requires_minimum_sample_and_two_quiet_rounds(self):
        from kinds import discovery_done
        self.assertFalse(discovery_done(250, [20, 20, 20]))
        self.assertFalse(discovery_done(300, [20, 21, 22]))
        self.assertTrue(discovery_done(300, [20, 21, 21]))
        self.assertTrue(discovery_done(300, [0, 0, 0]))

    def test_evidence_must_be_an_existing_line_in_the_episode(self):
        from kinds import checked_lines
        e = dict(message={'raw_line': 8}, before=[{'raw_line': 6}], after=[{'raw_line': 9}])
        self.assertEqual(checked_lines(e, [6, 8]), (6, 8))
        for lines in ([], [77], ['6'], [True]):
            with self.subTest(lines=lines), self.assertRaises(ValueError):
                checked_lines(e, lines)

    def test_freeze_checks_an_unchanged_book_on_a_fresh_round(self):
        from kinds import freeze_codebook

        def reader(model, purpose, prompt, state):
            if purpose == 'free label':
                text = state['human_message']['text']
                self.assertLess(int(text.split()[-1]), 300)
            else:
                self.assertEqual(purpose, 'freeze check')
                text = state['episode']['human_message']['text']
                self.assertGreaterEqual(int(text.split()[-1]), 300)
            return _reader(model, purpose, prompt, state)

        readers = (partial(reader, 'synthetic-claude'), partial(reader, 'synthetic-gpt'))

        with TemporaryDirectory() as directory:
            path = Path(directory)
            book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
            [kind] = book.kinds
            self.assertEqual(kind.id, 'failed_check')
            self.assertEqual(kind.alpha, 1.0)
            data = json.loads((path / 'codebook.json').read_text())
            self.assertEqual((data['discovery_count'], data['validation_count']), (300, 50))
            self.assertEqual(data['version'], book.version)

    def test_discovery_does_not_count_colliding_served_models(self):
        from kinds import freeze_codebook

        for collision in ('proposal', 'evidence check'):
            with self.subTest(collision=collision), TemporaryDirectory() as directory:
                def right(purpose, prompt, state):
                    model = 'synthetic-gpt'
                    if (collision == 'proposal' and purpose == 'free label'
                            and state['human_message']['text'] == 'failed 1'):
                        model = 'synthetic-claude'
                    return _reader(model, purpose, prompt, state)

                def third(purpose, prompt, state):
                    reply = self._adjudicate(purpose, prompt, state)
                    if (collision == 'evidence check' and purpose == 'check evidence'
                            and state['episode']['human_message']['text'] == 'failed 1'):
                        reply['_model'] = 'synthetic-claude'
                    return reply

                path = Path(directory)
                readers = (partial(_reader, 'synthetic-claude'), right)
                book = freeze_codebook(_episodes(351), readers, third, path, 2)
                data = json.loads((path / 'codebook.json').read_text())
                self.assertEqual(data['discovery_unknown'], 1)
                self.assertEqual(data['discovery_count'], 300)
                self.assertEqual([kind.id for kind in book.kinds], ['failed_check'])
                self.assertEqual([row['episode_id'] for row in _validation_rows(path)],
                                 [f'example:{i}' for i in range(301, 351)])

    def test_freeze_excludes_agreement_from_the_same_served_model(self):
        from kinds import freeze_codebook

        def right(purpose, prompt, state):
            model = 'synthetic-claude' if purpose == 'freeze check' else 'synthetic-gpt'
            return _reader(model, purpose, prompt, state)

        with TemporaryDirectory() as directory:
            path = Path(directory)
            readers = (partial(_reader, 'synthetic-claude'), right)
            book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
            self.assertEqual(book.kinds, ())
            data = json.loads((path / 'codebook.json').read_text())
            self.assertEqual(data['validation_count'], 50)
            self.assertEqual(data['freeze_read_unknown'], 50)
            [kind] = data['assessed_kinds']
            self.assertEqual(kind['compared'], 0)
            self.assertIsNone(kind['alpha'])
            self.assertEqual([row['reads'] for row in _validation_rows(path)][:2],
                             [[[], []], [['failed_check'], ['failed_check']]])

    def test_freeze_requires_the_full_fixed_round_of_readable_pairs(self):
        from kinds import freeze_codebook
        from sources import SourceError

        for compared in (2, 49):
            with self.subTest(compared=compared), TemporaryDirectory() as directory:
                def right(purpose, prompt, state):
                    if purpose == 'freeze check':
                        index = int(state['episode']['human_message']['text'].split()[-1])
                        if index >= 300 + compared:
                            raise SourceError('synthetic unread episode')
                    return _reader('synthetic-gpt', purpose, prompt, state)

                path = Path(directory)
                readers = (partial(_reader, 'synthetic-claude'), right)
                book = freeze_codebook(_episodes(350), readers, self._adjudicate, path, 2)
                self.assertEqual(book.kinds, ())
                data = json.loads((path / 'codebook.json').read_text())
                self.assertEqual(data['validation_count'], 50)
                self.assertEqual(data['freeze_read_unknown'], 50 - compared)
                [kind] = data['assessed_kinds']
                self.assertEqual(kind['compared'], compared)
                rows = _validation_rows(path)
                self.assertEqual([row['episode_id'] for row in rows], [f'example:{i}' for i in range(300, 350)])
                self.assertEqual([row['reads'] for row in rows[:2]],
                                 [[[], []], [['failed_check'], ['failed_check']]])
                self.assertEqual(rows[-1]['reads'], [['failed_check'], None])

    def test_audit_accepts_an_outside_codebook_correction(self):
        from kinds import closed_read

        def reader(*_):
            return {'_model': 'synthetic-auditor', 'kinds': ['outside_codebook']}

        episode = _episodes(1)[0]
        with self.assertRaises(ValueError):
            closed_read(reader, episode, (), 'freeze check')
        self.assertEqual(closed_read(reader, episode, (), 'independent held-out audit', allow_outside=True),
                         {'outside_codebook'})

    def test_audit_rejects_outside_codebook_mixed_with_a_named_kind(self):
        from kinds import Kind, closed_read

        def reader(*_):
            return {'_model': 'synthetic-auditor', 'kinds': ['outside_codebook', 'failed_check']}

        kind = Kind('failed_check', 'Incorrect success claim', 'Claim of success after error',
                    'Successful tool call', ())
        with self.assertRaises(ValueError):
            closed_read(reader, _episodes(1)[0], (kind,), 'independent held-out audit', allow_outside=True)

    def test_merge_rejects_outside_codebook_as_a_discovered_kind(self):
        from kinds import _merge

        def adjudicate(purpose, prompt, state):
            reply = self._adjudicate(purpose, prompt, state)
            reply['new_kinds'][0]['id'] = 'outside_codebook'
            reply['assignments'][0]['kind'] = 'outside_codebook'
            return reply

        records = [{'episode_id': 'example:1', 'proposals': [{'description': 'Failed check'}], 'supported': [0]}]
        with self.assertRaises(ValueError):
            _merge({}, records, adjudicate)

    def _adjudicate(self, purpose, _, state):
        if purpose == 'check evidence':
            return {'_model': 'synthetic-third', 'supported': [0, 1]}
        self.assertEqual(purpose, 'merge failure kinds')
        kind = {'id': 'failed_check', 'definition': 'Incorrect success claim',
                'include': 'Claim of success after error', 'exclude': 'Successful tool call'}
        return {'_model': 'synthetic-third',
                'assignments': [{'item': failure['id'], 'kind': kind['id']} for failure in state['failures']],
                'new_kinds': [] if state['existing'] else [kind]}
