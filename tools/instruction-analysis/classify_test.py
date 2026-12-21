import unittest

from kinds import Codebook, Kind


def example():
    return dict(id='test:1', status='linked', message={'text': 'That check failed.', 'raw_line': 8},
                before=[{'raw_line': 6, 'text': 'exit 1'}], after=[])


def book():
    return Codebook('edition', tuple(Kind(name, 'Definition', 'Include', 'Exclude', ())
                                     for name in ('a', 'b', 'c')))


class ClassifyTest(unittest.TestCase):
    def test_batch_keeps_all_probabilities_and_escalates_only_ambiguous_kind(self):
        from classify import classify_episode
        def jev(state, questions):
            self.assertEqual(list(questions), ['a', 'b', 'c'])
            return 'jev-fixture', {'a': 0.3, 'b': 0.49, 'c': 0.7}
        def reader(role, prompt, state):
            self.assertEqual(state['uncertain'], ['b'])
            self.assertEqual(state['already_yes'], ['c'])
            return {'judgments': {'b': {'applies': True, 'reason': 'The check failed.', 'lines': [6, 8]},
                                  'c': {'applies': True, 'reason': 'The user corrected it.', 'lines': [8]}},
                    '_model': 'strong-fixture'}
        result = classify_episode(example(), book(), jev, reader)
        self.assertEqual(result['probabilities'], {'a': 0.3, 'b': 0.49, 'c': 0.7})
        self.assertEqual({label['kind']: label['judge'] for label in result['labels']},
                         {'b': 'strong-fixture', 'c': 'jev-fixture'})
        self.assertTrue(all(label['codebook'] == 'edition' for label in result['labels']))

    def test_no_failure_also_has_a_cited_reason(self):
        from classify import classify_episode
        def jev(_, q):
            return 'jev-fixture', dict.fromkeys(q, 0.01)
        def reader(role, prompt, state):
            return {'judgments': {'no_failure': {'reason': 'The message made a new request.', 'lines': [8]}},
                    '_model': 'strong-fixture'}
        [label] = classify_episode(example(), book(), jev, reader)['labels']
        self.assertEqual(label['kind'], 'no_failure')
        self.assertEqual(label['lines'], (8,))

    def test_rejects_a_probability_outside_the_unit_interval(self):
        from classify import classify_episode
        with self.assertRaises(ValueError):
            classify_episode(example(), book(), lambda *_: ('jev-fixture', {'a': 0, 'b': 3, 'c': 0}),
                             lambda *_: self.fail('invalid result reached strong reader'))

    def test_gateway_does_not_store_responses(self):
        from models import Gateway
        from tempfile import TemporaryDirectory
        from pathlib import Path
        def send(url, token, name, data, headers):
            self.assertEqual(url, 'https://gateway.example.com/v1/responses')
            self.assertIs(data['store'], False)
            self.assertEqual(data['model'], 'reader-fixture')
            return {'id': 'synthetic-id', 'model': 'reader-fixture', 'status': 'completed',
                    'output': [{'type': 'message', 'content': [{'type': 'output_text',
                              'text': '{"kinds":[]}'}]}], 'usage': {'input_tokens': 1}}
        with TemporaryDirectory() as d:
            gateway = Gateway('https://gateway.example.com', lambda: 'synthetic', Path(d) / 'calls.jsonl',
                              send=send)
            self.assertEqual(gateway.reader('openai', 'reader-fixture')('audit', 'Prompt', {}),
                             {'kinds': [], '_model': 'reader-fixture'})

    def test_jev_stage_keeps_other_cases_and_can_retry_one_unknown(self):
        from classify import jev_key, solve_requests, replay_jev
        from sources import ContextLimit, SourceError
        questions = {'failure': {'type': 'noul'}}
        states = [{'message': index} for index in range(3)]
        requests = [{'key': jev_key(s, questions), 'state': s, 'questions': questions} for s in states]

        def first(state, _):
            if state == states[0]:
                return 'fixture', {'failure': 0.4}
            if state == states[1]:
                raise SourceError('temporarily unavailable')
            raise ContextLimit('input too long')

        results = list(solve_requests(requests, first, 1))
        replay = replay_jev(results, 'fixture')
        self.assertEqual(replay(states[0], questions), ('fixture', {'failure': 0.4}))
        with self.assertRaises(ContextLimit):
            replay(states[2], questions)
        with self.assertRaises(SourceError):
            replay(states[1], questions)

        def retry(state, _):
            self.assertEqual(state, states[1])
            return 'fixture', {'failure': 0.02}

        previous = {r['key']: r for r in results if 'error' not in r}
        resumed = replay_jev(solve_requests(requests, retry, 1, previous), 'fixture')
        self.assertEqual(resumed(states[1], questions), ('fixture', {'failure': 0.02}))
