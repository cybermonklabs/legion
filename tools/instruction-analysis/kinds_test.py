import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest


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
        episodes = [{'id': f'example:{i}', 'before': [{'raw_line': 1}], 'after': [],
                     'message': {'raw_line': 2, 'text': ('failed ' if i % 2 else 'clean ') + str(i)}}
                    for i in range(350)]

        def reader(purpose, _, state):
            if purpose == 'free label':
                text = state['human_message']['text']
                self.assertLess(int(text.split()[-1]), 300)
                return {'failures': [{'description': 'Failed check', 'lines': [1, 2]}]
                        if text.startswith('failed') else []}
            self.assertEqual(purpose, 'freeze check')
            text = state['episode']['human_message']['text']
            self.assertGreaterEqual(int(text.split()[-1]), 300)
            return {'kinds': ['failed_check'] if text.startswith('failed') else []}

        def adjudicate(purpose, _, state):
            if purpose == 'check evidence':
                return {'supported': [0, 1]}
            self.assertEqual(purpose, 'merge failure kinds')
            kind = {'id': 'failed_check', 'definition': 'Incorrect success claim',
                    'include': 'Claim of success after error', 'exclude': 'Successful tool call'}
            return {'assignments': [{'item': failure['id'], 'kind': kind['id']} for failure in state['failures']],
                    'new_kinds': [] if state['existing'] else [kind]}

        with TemporaryDirectory() as directory:
            path = Path(directory)
            book = freeze_codebook(episodes, (reader, reader), adjudicate, path, 2)
            [kind] = book.kinds
            self.assertEqual(kind.id, 'failed_check')
            self.assertEqual(kind.alpha, 1.0)
            data = json.loads((path / 'codebook.json').read_text())
            self.assertEqual((data['discovery_count'], data['validation_count']), (300, 50))
            self.assertEqual(data['version'], book.version)
