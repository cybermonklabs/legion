import unittest

from bisect_proof import find_transition


class BisectProofTest(unittest.TestCase):
    def test_only_claims_the_adjacent_observed_transition(self):
        revisions = ['first', 'other', 'last-pass', 'first-red', 'unseen', 'latest']
        verdicts = {'first': 'pass', 'last-pass': 'pass', 'first-red': 'fail', 'unseen': 'fail', 'latest': 'fail'}
        result = find_transition(revisions, verdicts.__getitem__)
        self.assertEqual(result['outcome'], 'found')
        self.assertEqual((result['passing_head'], result['failing_head']), ('last-pass', 'first-red'))
        self.assertEqual(result['untested'], ['other', 'unseen'])
        self.assertEqual(result['observed'], {'first': 'pass', 'latest': 'fail', 'last-pass': 'pass', 'first-red': 'fail'})

    def test_an_unrunnable_middle_cannot_be_treated_as_red(self):
        result = find_transition(['a', 'b', 'c'], {'a': 'pass', 'b': None, 'c': 'fail'}.__getitem__)
        self.assertEqual(result['outcome'], 'inconclusive')
        self.assertEqual(result['indeterminate_head'], 'b')
        self.assertNotIn('failing_head', result)

    def test_packed_failure_must_reproduce_as_the_isolated_proof(self):
        result = find_transition(['a', 'b', 'c'], {'a': 'pass', 'c': 'pass'}.__getitem__)
        self.assertEqual(result['outcome'], 'inconclusive')
        self.assertEqual(result['indeterminate_head'], 'c')
        self.assertEqual(result['untested'], ['b'])


if __name__ == '__main__':
    unittest.main()
