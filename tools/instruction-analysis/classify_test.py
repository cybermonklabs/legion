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

    def test_reader_resolves_comparison_disagreement_without_replacing_raw_probabilities(self):
        from classify import classify_episode

        def primary(*_):
            return 'primary-fixture', {'a': 0.9, 'b': 0.1, 'c': 0.9}

        def compare(*_):
            return 'comparison-fixture', {'a': 0.1, 'b': 0.9, 'c': 0.9}

        def reader(role, prompt, state):
            self.assertEqual(state['uncertain'], ['a', 'b'])
            self.assertEqual(state['already_yes'], ['c'])
            return {'_model': 'reader-fixture',
                    'judgments': {'a': {'applies': False},
                                  'b': {'applies': True, 'reason': 'The check failed.', 'lines': [6]},
                                  'c': {'applies': True, 'reason': 'The human corrected it.', 'lines': [8]}}}

        result = classify_episode(example(), book(), primary, reader, compare=compare)
        self.assertEqual(result['probabilities'], {'a': 0.9, 'b': 0.1, 'c': 0.9})
        self.assertEqual({label['kind']: label['judge'] for label in result['labels']},
                         {'b': 'reader-fixture', 'c': 'primary-fixture'})

    def test_contradicted_confident_label_is_recorded_but_not_counted(self):
        from classify import classify_episode

        def reader(*_):
            return {'_model': 'reader-fixture', 'judgments': {
                'a': {'applies': False, 'reason': 'The user made a new request.', 'lines': [8]},
                'no_failure': {'reason': 'The user made a new request.', 'lines': [8]},
            }}

        result = classify_episode(example(), book(), lambda *_: ('fixture', {'a': 0.98, 'b': 0, 'c': 0}), reader)
        self.assertEqual(result['probabilities']['a'], 0.98)
        self.assertEqual([r['kind'] for r in result['labels']], ['no_failure'])
        self.assertEqual(result['disputed'], [
            {'kind': 'a', 'reason': 'The user made a new request.', 'lines': (8,), 'reader': 'reader-fixture'}])

    def test_nonboolean_reader_cannot_accept_a_confident_prediction(self):
        from classify import classify_episode

        for value in ('false', 0, None):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, 'decide'):
                classify_episode(example(), book(), lambda *_: ('fixture', {'a': .98, 'b': 0, 'c': 0}),
                                 lambda *_: {'_model': 'reader-fixture', 'judgments': {
                                     'a': {'applies': value, 'reason': 'Cited evidence.', 'lines': [8]}}})

    def test_classify_all_stores_a_cited_correction_outside_the_frozen_codebook(self):
        from classify import classify_all
        from pathlib import Path
        from sources import read_rows
        from tempfile import TemporaryDirectory

        episode = dict(id='test:outside', status='linked',
                       message={'text': 'The backup used the local date; the spec requires UTC.', 'raw_line': 8},
                       before=[{'raw_line': 6, 'text': 'Named the backup using the local date.'}], after=[])
        frozen = Codebook('edition', (Kind('skipped_tests', 'The agent skipped requested tests.',
                                           'A requested test was skipped.', 'No test was requested.', ()),))
        reason = 'The human corrected the use of the local date in the backup name.'

        def jev(_, questions):
            self.assertEqual(list(questions), ['skipped_tests'])
            return 'jev-fixture', {'skipped_tests': 0.05}

        def reader(*_):
            return {'judgments': {'outside_codebook': {'applies': True, 'reason': reason, 'lines': [6, 8]}},
                    '_model': 'strong-fixture'}

        with TemporaryDirectory() as d:
            output = Path(d)
            classify_all([episode], frozen, jev, reader, output, 1)
            [result] = read_rows(output / 'labels.jsonl')

        self.assertEqual(result['status'], 'classified')
        self.assertEqual(result['probabilities'], {'skipped_tests': 0.05})
        [label] = result['labels']
        self.assertEqual(label['kind'], 'outside_codebook')
        self.assertEqual(label['reason'], reason)
        self.assertEqual(label['lines'], [6, 8])
        self.assertEqual(label['judge'], 'strong-fixture')
        self.assertEqual(label['classifier_model'], 'jev-fixture')
        self.assertIsNone(label['probability'])

    def test_no_failure_also_has_a_cited_reason(self):
        from classify import classify_episode
        def jev(_, q):
            return 'jev-fixture', dict.fromkeys(q, 0.01)
        def reader(role, prompt, state):
            return {'judgments': {'no_failure': {'reason': 'The message made a new request.', 'lines': [8]}},
                    '_model': 'strong-fixture'}
        episode = example()
        episode['message']['text'] = 'Please check the next case.'
        [label] = classify_episode(episode, book(), jev, reader)['labels']
        self.assertEqual(label['kind'], 'no_failure')
        self.assertEqual(label['lines'], (8,))

    def test_frozen_label_retains_a_cited_disagreement_without_changing_the_judge(self):
        from classify import cited_label
        episode = example()
        evidence = {'reason': 'The cited check failed, but the earlier claim is absent.',
                    'lines': [6, 8], 'support': 'not_established'}
        label = cited_label(episode, 'a', 0.9, 'first-model', 'first-model', 'reader-model', 'edition', evidence)
        self.assertEqual(label['kind'], 'a')
        self.assertEqual(label['judge'], 'first-model')
        self.assertEqual(label['reader'], 'reader-model')
        self.assertEqual(label['probability'], 0.9)
        self.assertEqual(label['support'], 'not_established')
        self.assertEqual(label['lines'], (6, 8))
        self.assertEqual(cited_label(episode, 'a', 0.9, 'first-model', 'first-model', 'reader-model',
                                     'edition', {**evidence, 'support': 'supported'})['case_id'], label['case_id'])
        with self.assertRaises(ValueError):
            cited_label(episode, 'a', 0.9, 'first-model', 'first-model', 'reader-model',
                        'edition', {**evidence, 'lines': [99]})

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
        from classify import jev_key, solve_requests, replay_probabilities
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
        replay = replay_probabilities(results, 'fixture')
        self.assertEqual(replay(states[0], questions), ('fixture', {'failure': 0.4}))
        with self.assertRaises(ContextLimit):
            replay(states[2], questions)
        with self.assertRaises(SourceError):
            replay(states[1], questions)

        def retry(state, _):
            self.assertEqual(state, states[1])
            return 'fixture', {'failure': 0.02}

        previous = {r['key']: r for r in results if 'error' not in r}
        resumed = replay_probabilities(solve_requests(requests, retry, 1, previous), 'fixture')
        self.assertEqual(resumed(states[1], questions), ('fixture', {'failure': 0.02}))

    def test_terminal_staged_unread_is_distinct_from_a_missing_result(self):
        from classify import classify_all, jev_key, questions_for, replay_probabilities
        from kinds import episode_state
        from pathlib import Path
        from tempfile import TemporaryDirectory

        e = example()
        frozen = book()
        key = jev_key(episode_state(e), questions_for(frozen))
        staged = replay_probabilities([{'key': key, 'model': 'fixture', 'unread_reason': 'malformed_response'}],
                                      'fixture')
        with TemporaryDirectory() as d:
            [unread] = classify_all([e], frozen, staged, lambda *_: self.fail('unread case reached reader'), Path(d), 1)
        self.assertEqual(unread['status'], 'classifier_unread')
        self.assertEqual(unread['error'], 'malformed_response')
        self.assertEqual(unread['labels'], [])

    def test_replay_refuses_missing_model_and_conflicting_terminal_states(self):
        from classify import jev_key, replay_probabilities
        from sources import SourceError
        state, questions = {'message': 'example'}, {'a': {}}
        key = jev_key(state, questions)
        for fields in ({'probabilities': {'a': .9}},
                       {'model': 'fixture', 'probabilities': {'a': .9}, 'context_limit': 'false'},
                       {'model': 'fixture', 'probabilities': {'a': .9}, 'unread_reason': 'model refusal'},
                       {'model': 'fixture', 'context_limit': True, 'unread_reason': 'model refusal'}):
            with self.subTest(fields=fields), self.assertRaises(SourceError):
                replay_probabilities([{'key': key, **fields}], 'fixture')

    def test_completed_jev_request_checkpoints_before_an_earlier_request_is_interrupted(self):
        from classify import jev_key, solve_file
        from pathlib import Path
        from sources import read_rows, write_rows
        from tempfile import TemporaryDirectory
        from threading import Event
        import sqlite3
        from time import monotonic, sleep

        questions = {'failure': {}}
        states = [0, 1]
        keys = [jev_key(s, questions) for s in states]
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'requests.jsonl', [{'key': key, 'state': state, 'questions': questions}
                                                for state, key in zip(states, keys)])
            second_started = Event()

            def interrupt(state, _):
                if state == 1:
                    second_started.set()
                    return 'fixture', {'failure': .4}
                self.assertTrue(second_started.wait(2))
                deadline = monotonic() + 2
                with sqlite3.connect(path / 'results.checkpoint.sqlite3') as db:
                    while monotonic() < deadline:
                        if db.execute('SELECT key FROM results WHERE key = ?', (keys[1],)).fetchone():
                            raise KeyboardInterrupt
                        sleep(.01)
                self.fail('earlier in-flight request blocked the later successful checkpoint')

            def resume(state, _):
                self.assertEqual(state, 0)
                return 'fixture', {'failure': .9}

            with self.assertRaises(KeyboardInterrupt):
                solve_file(path / 'requests.jsonl', path / 'results.jsonl', interrupt, workers=2)
            solve_file(path / 'requests.jsonl', path / 'results.jsonl', resume, workers=2)
            self.assertEqual({r['key']: r['probabilities']['failure'] for r in read_rows(path / 'results.jsonl')},
                             {keys[0]: .9, keys[1]: .4})

    def test_interrupted_jev_stage_reuses_completed_requests(self):
        from classify import jev_key, solve_file
        from pathlib import Path
        from sources import read_rows, write_rows
        from tempfile import TemporaryDirectory

        questions = {'failure': {'type': 'noul'}}
        states = [{'message': index} for index in range(3)]
        requests = [{'key': jev_key(s, questions), 'state': s, 'questions': questions} for s in states]

        def interrupted(state, _):
            if state == states[0]:
                return 'fixture', {'failure': 0.4}
            raise KeyboardInterrupt

        def resumed(state, _):
            self.assertNotEqual(state, states[0], 'recalled a finished classifier request')
            return 'fixture', {'failure': 0.9}

        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'requests.jsonl', requests)
            with self.assertRaises(KeyboardInterrupt):
                solve_file(path / 'requests.jsonl', path / 'results.jsonl', interrupted, workers=1)
            self.assertFalse((path / 'results.jsonl').exists())
            solve_file(path / 'requests.jsonl', path / 'results.jsonl', resumed, workers=1)
            self.assertEqual([r['probabilities']['failure'] for r in read_rows(path / 'results.jsonl')],
                             [0.4, 0.9, 0.9])

    def test_requests_do_not_preload_the_rest_of_the_corpus(self):
        from classify import solve_requests

        def requests():
            for i in range(2):
                yield {'key': str(i), 'state': i, 'questions': {'failure': {}}}
            self.fail('loaded more requests than workers before yielding one result')

        results = solve_requests(requests(), lambda *_: ('fixture', {'failure': 0.8}), workers=2)
        self.assertIn(next(results)['key'], ('0', '1'))
        results.close()

    def test_failed_citation_retains_raw_probabilities(self):
        from classify import classify_all
        from pathlib import Path
        from tempfile import TemporaryDirectory

        def reader(*_):
            return {'judgments': {'a': {'applies': True, 'reason': 'The cited line is wrong.', 'lines': [100]}},
                    '_model': 'reader-fixture'}

        probabilities = {'a': 0.9, 'b': 0.1, 'c': 0.2}
        with TemporaryDirectory() as d:
            [result] = classify_all([example()], book(), lambda *_: ('fixture', probabilities), reader, Path(d), 1)
        self.assertEqual(result['status'], 'classification_unknown')
        self.assertEqual(result['probabilities'], probabilities)
        self.assertEqual(result['classifier_model'], 'fixture')
        self.assertEqual(result['labels'], [])

    def test_solve_requests_marks_invalid_probability_vectors_as_retryable_errors(self):
        from classify import jev_key, solve_requests

        questions = {'a': {'type': 'noul'}, 'b': {'type': 'noul'}}
        state = {'message': 1}
        key = jev_key(state, questions)
        request = {'key': key, 'state': state, 'questions': questions}
        invalid = {
            'missing key': {'a': 0.2},
            'extra key': {'a': 0.2, 'b': 0.8, 'outside_codebook': 0.6},
            'list instead of mapping': [0.2, 0.8],
            'numeric string': {'a': '0.2', 'b': 0.8},
            'boolean': {'a': False, 'b': 0.8},
            'not finite': {'a': float('nan'), 'b': 0.8},
            'below zero': {'a': -0.1, 'b': 0.8},
            'above one': {'a': 0.2, 'b': 1.1},
        }
        for case, probabilities in invalid.items():
            with self.subTest(case=case):
                [rejected] = solve_requests([request], lambda *_: ('fixture', probabilities), 1)
                self.assertEqual(rejected['key'], key)
                self.assertIn('error', rejected)
                self.assertNotIn('probabilities', rejected)

                previous = {r['key']: r for r in (rejected,) if 'error' not in r}
                [resumed] = solve_requests([request], lambda *_: ('fixture', {'a': 0.2, 'b': 0.8}), 1,
                                           previous)
                self.assertEqual(resumed, {'key': key, 'model': 'fixture', 'probabilities': {'a': 0.2, 'b': 0.8}})
