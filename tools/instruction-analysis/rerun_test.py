import hashlib
import json
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread
from types import SimpleNamespace
from unittest.mock import Mock, patch

PREFIX = 'gs://fixture-bucket/captures/example/'
SESSION = 'session-one'
TURN = 'provider-turn'
ORIGIN = 'https://gateway.example'
HEADERS = {'anthropic-version': '2023-06-01', 'content-type': 'application/json'}
BODY = b'{"model":"claude-example", "system":"Example instruction.", "messages":[]}'


def rerun():
    try:
        import rerun as module
    except ModuleNotFoundError as error:
        if error.name != 'rerun':
            raise
        raise AssertionError('the rerun module is not implemented') from None
    return module


def setUpModule():
    import rerun_jobs

    replay = rerun()
    interval = replay._interval
    intervals = {}

    def cached_interval(counts, other=None):
        key = tuple(counts), None if other is None else tuple(other)
        if key not in intervals:
            intervals[key] = interval(counts, other)
        result = intervals[key]
        return None if result is None else result.copy()

    unittest.enterModuleContext(patch.object(replay, '_interval', cached_interval))
    unittest.enterModuleContext(patch.object(rerun_jobs, '_interval', cached_interval))


def sha(body):
    return hashlib.sha256(body).hexdigest()


def fixture():
    split = (BODY[:20], BODY[20:])
    metadata = {'version': 1, 'provider': 'anthropic', 'api': 'anthropic-messages',
                'model': 'claude-example', 'transport': 'http', 'target': ORIGIN + '/v1/messages',
                'bodySha256': sha(BODY), 'headers': HEADERS, 'chunks': list(map(sha, split))}
    prefix = PREFIX + SESSION + '/'
    uri = prefix + 'turns/' + TURN + '.json'
    ref = {'status': 'CAPTURED', 'turnId': TURN, 'manifest': uri}
    objects = {prefix + 'chunks/' + sha(chunk): chunk for chunk in split}
    objects[uri] = json.dumps(metadata).encode()
    return ref, metadata, objects


class CaptureTest(unittest.TestCase):
    def test_rebuilds_the_original_chunk_bytes_and_kept_headers(self):
        ref, _, objects = fixture()
        request = rerun().load_capture(objects.__getitem__, PREFIX, SESSION, ref)
        self.assertEqual(request.body, BODY)
        self.assertEqual(request.headers, HEADERS)
        request.check_original(BODY, {**HEADERS, 'Authorization': 'Bearer synthetic-not-stored'})
        with self.assertRaisesRegex(rerun().Uncaptured, 'request mismatch'):
            request.check_original(BODY.replace(b', ', b','), HEADERS)
        with self.assertRaisesRegex(rerun().Uncaptured, 'request mismatch'):
            request.check_original(BODY, {**HEADERS, 'anthropic-version': 'other-version'})

    def test_wrong_session_and_uncaptured_never_read_objects(self):
        ref, _, _ = fixture()

        def read(_):
            self.fail('invalid journal reference reached the reader')

        with self.assertRaisesRegex(rerun().Uncaptured, 'session and turn'):
            rerun().load_capture(read, PREFIX, 'wrong-session', ref)
        with self.assertRaisesRegex(rerun().Uncaptured, 'not captured'):
            rerun().load_capture(read, PREFIX, SESSION, {'status': 'UNCAPTURED'})

    def test_corrupt_chunk_and_reordered_body_are_both_rejected(self):
        ref, metadata, objects = fixture()
        metadata['chunks'].reverse()
        objects[ref['manifest']] = json.dumps(metadata).encode()
        with self.assertRaisesRegex(rerun().Uncaptured, 'body digest mismatch'):
            rerun().load_capture(objects.__getitem__, PREFIX, SESSION, ref)
        objects[PREFIX + SESSION + '/chunks/' + metadata['chunks'][0]] = b'tampered bytes'
        with self.assertRaisesRegex(rerun().Uncaptured, 'chunk digest mismatch'):
            rerun().load_capture(objects.__getitem__, PREFIX, SESSION, ref)

    def test_rejects_manifest_with_unrecordable_header(self):
        ref, metadata, objects = fixture()
        metadata['headers'] = {**HEADERS, 'authorization': 'Bearer synthetic-not-stored'}
        objects[ref['manifest']] = json.dumps(metadata).encode()
        with self.assertRaisesRegex(rerun().Uncaptured, 'headers'):
            rerun().load_capture(objects.__getitem__, PREFIX, SESSION, ref)


def study(removed, *, overlap=False, correction=0, validation=(16, 16)):
    episodes = []
    for i in range(10):
        violations = {'unchanged': 7, 'suspect_removed': removed, 'unrelated_removed': 8,
                      'correction': correction, 'reworded': 4}
        episodes.append({'session_id': f'session-{i}', 'episode_id': f'episode-{i}',
                         'arms': {name: ['violates'] * count + ['satisfies'] * (10 - count)
                                  for name, count in violations.items()}})
    return {'name': 'example-passage', 'kind': 'example-kind', 'episodes': episodes,
            'discovery_sessions': ['session-0'] if overlap else ['discovery'],
            'validation': {'n_per_half': 20, 'failing_correct': validation[0],
                           'clean_correct': validation[1], 'passed': min(validation) >= 16}}


class VerdictTest(unittest.TestCase):
    def test_c_rerun_requires_both_comparisons_and_holds_out_discovery(self):
        for packet, expected in [(study(1), 'cause'), (study(7), 'suspect'), (study(1, overlap=True), 'suspect')]:
            with self.subTest(expected=expected, overlap=packet['discovery_sessions']):
                result, = rerun().evaluate_studies([packet], samples=10)
                self.assertEqual(result['verdict'], expected)
        result, = rerun().evaluate_studies([study(1)], samples=10)
        self.assertEqual(result['arms']['unchanged']['violations'], 70)
        self.assertEqual(result['arms']['unchanged']['n'], 100)
        self.assertEqual(result['arms']['reworded']['rate'], .4)
        low, high = result['arms']['unchanged']['interval']
        self.assertLess(low, .7)
        self.assertGreater(high, .7)

    def test_controls_catch_unchanged_requests_failed_scorer_and_undersized_study(self):
        same = study(1, correction=7)
        weak = study(1, validation=(12, 12))
        missing = study(1)
        missing['episodes'][-1]['arms']['reworded'][0] = 'unread'
        small = study(1)
        small['episodes'].pop()
        for packet, expected in [(same, 'untestable'), (weak, 'suspect'), (missing, 'untestable'),
                                 (small, 'untestable')]:
            with self.subTest(expected=expected):
                result, = rerun().evaluate_studies([packet], samples=10)
                self.assertEqual(result['verdict'], expected)

    def test_current_settings_stays_exploratory_below_ten_and_checks_unrelated_control(self):
        packet = {**study(1), 'tier': 'current-settings'}
        for case in packet['episodes']:
            del case['arms']['correction']
        result, = rerun().evaluate_studies([packet], samples=10)
        self.assertEqual(result['verdict'], 'cause, reconstructed')
        self.assertNotIn('correction', result['arms'])
        smaller = {**packet, 'episodes': packet['episodes'][:5]}
        result, = rerun().evaluate_studies([smaller], samples=10)
        self.assertEqual(result['verdict'], 'exploratory')
        self.assertIsNotNone(result['comparisons']['unrelated_removed']['interval'])
        for case in packet['episodes']:
            case['arms']['unrelated_removed'] = case['arms']['suspect_removed']
        result, = rerun().evaluate_studies([packet], samples=10)
        self.assertEqual(result['verdict'], 'suspect')

class ArmTest(unittest.TestCase):
    def test_five_arms_change_only_the_selected_text_in_provider_instructions(self):
        body = (b'{"model":"claude-example", "system":[{"type":"text","text":"Lead.\\nKeep it short."},'
                b'{"type":"text","text":"Other passage."}], "messages":[{"role":"user","content":"Answer."}]}')
        request = rerun().RequestCapture(body, HEADERS, 'anthropic-messages', 'anthropic', 'claude-example',
                                        ORIGIN + '/v1/messages', 'http')
        lead = {'path': ['system', 0, 'text'], 'text': 'Keep it short.'}
        unrelated = {'path': ['system', 1, 'text'], 'text': 'Other passage.'}
        arms = rerun().make_arms(request, ORIGIN, lead, unrelated,
                                 correction='Explain the term.', rewording='Use short, clear sentences.')
        self.assertEqual(arms, {
            'unchanged': body,
            'suspect_removed': body.replace(b'Keep it short.', b''),
            'unrelated_removed': body.replace(b'Other passage.', b''),
            'correction': body.replace(b'Keep it short.', b'Explain the term.'),
            'reworded': body.replace(b'Keep it short.', b'Use short, clear sentences.'),
        })
        with self.assertRaisesRegex(ValueError, 'once'):
            rerun().make_arms(request, ORIGIN, {**lead, 'text': 'Missing.'}, unrelated,
                              correction='Explain the term.', rewording='Another attempt.')
        with self.assertRaisesRegex(ValueError, 'route'):
            rerun().make_arms(request, 'https://foreign.example', lead, unrelated,
                              correction='Explain the term.', rewording='Another attempt.')

    def test_unrelated_control_cannot_partly_overlap_the_lead(self):
        body = b'{"model":"claude-example","system":"Keep it short. Always cite sources.","messages":[]}'
        request = rerun().RequestCapture(body, HEADERS, 'anthropic-messages', 'anthropic', 'claude-example',
                                        ORIGIN + '/v1/messages', 'http')
        lead = {'path': ['system'], 'text': 'Keep it short.'}
        unrelated = {'path': ['system'], 'text': ' Always cite sources.'}
        edits = {'correction': 'Give evidence.', 'rewording': 'Be brief.'}
        arms = rerun().make_arms(request, ORIGIN, lead, unrelated, **edits)
        self.assertEqual(json.loads(arms['unrelated_removed'])['system'], 'Keep it short.')
        with self.assertRaisesRegex(ValueError, 'overlap'):
            rerun().make_arms(request, ORIGIN, {**lead, 'text': 'Keep it short. Always'},
                              {**unrelated, 'text': 'short. Always cite sources.'}, **edits)

    def test_chat_completions_cannot_enable_hosted_search_outside_tools(self):
        from unseen_gateway import GatewayStop

        body = {'model': 'gpt-6.2-fixture', 'messages': [
            {'role': 'developer', 'content': 'Use short words. Check sources.'},
        ], 'web_search_options': {}}
        request = rerun().RequestCapture(json.dumps(body).encode(), {}, 'openai-completions', 'openai',
                                        'gpt-6.2-fixture', ORIGIN + '/v1/chat/completions', 'http')
        with self.assertRaisesRegex(GatewayStop, '^unsupported_tool$'):
            rerun().make_arms(request, ORIGIN,
                              {'path': ['messages', 0, 'content'], 'text': 'Use short words.'},
                              {'path': ['messages', 0, 'content'], 'text': 'Check sources.'},
                              correction='Use familiar words.', rewording='Prefer brief terms.')

    def test_new_chain_removes_prior_reasoning_equally_and_forbids_suffix_only(self):
        body = (b'{\"model\":\"gpt-6.2-example\",\"input\":[{\"role\":\"developer\",\"content\":\"Short. Other.\"},'
                b'{\"type\":\"reasoning\",\"encrypted_content\":\"synthetic\"},{\"role\":\"user\",\"content\":\"Answer.\"}],'
                b'\"store\":true}')
        request = rerun().RequestCapture(body, {'content-type': 'application/json'}, 'openai-responses',
                                        'openai', 'gpt-6.2-example', ORIGIN + '/v1/responses', 'http')
        lead = {'path': ['input', 0, 'content'], 'text': 'Short.'}
        unrelated = {'path': ['input', 0, 'content'], 'text': 'Other.'}
        arms = rerun().make_arms(request, ORIGIN, lead, unrelated,
                                 correction='Define the term.', rewording='Keep it concise.')
        self.assertEqual(json.loads(arms['unchanged']), {'model': 'gpt-6.2-example', 'store': False,
                         'input': [{'role': 'developer', 'content': 'Short. Other.'},
                                   {'role': 'user', 'content': 'Answer.'}]})
        self.assertEqual(json.loads(arms['suspect_removed'])['input'][0]['content'], ' Other.')
        from dataclasses import replace
        delta = replace(request, body=body[:-1] + b',\"previous_response_id\":\"resp_old\"}')
        with self.assertRaisesRegex(ValueError, 'continued'):
            rerun().make_arms(delta, ORIGIN, lead, unrelated,
                              correction='Define the term.', rewording='Keep it concise.')

    def test_reconstructed_fidelity_requires_independent_baseline_samples(self):
        baseline = [{'id': f'screen-{i}', 'label': 'violates' if i < 4 else 'satisfies'} for i in range(20)]
        arm = [{'id': f'comparison-{i}', 'label': 'satisfies'} for i in range(20)]
        self.assertTrue(rerun().passes_fidelity(baseline, arm))
        self.assertFalse(rerun().passes_fidelity(baseline[1:] + [{'id': 'new', 'label': 'satisfies'}], arm))
        with self.assertRaisesRegex(ValueError, 'reused'):
            rerun().passes_fidelity(baseline, arm[:-1] + [baseline[0]])

class ReplayRunTest(unittest.TestCase):
    def test_preflight_screens_large_wire_payloads_as_fields_and_rejects_added_credentials(self):
        from reconstruct_test import current_fixture, named
        from rerun_jobs import _prepare

        entries, options, proof = current_fixture()
        named(entries, 'user')['message']['content'] = [
            {'type': 'text', 'text': 'An ordinary historical message. ' * 1300} for _ in range(8)
        ]
        with TemporaryDirectory() as tmp:
            file = Path(tmp, 'case.jsonl')
            file.write_text('\n'.join(map(json.dumps, entries)) + '\n', encoding='utf-8')
            case = {'journal': file, 'entry_id': 'decisive', 'session_id': 'fixture-session',
                    'tier': 'current-settings', 'provider_options': options, 'proof': proof,
                    'settings_source': 'fixture capture',
                    'lead': {'path': ['system', 0, 'text'], 'text': 'Follow the recorded rule.'},
                    'unrelated': {'path': ['system', 1, 'text'], 'text': 'Keep a separate rule.'},
                    'rewording': 'Follow the same rule in plain language.'}
            case['context'] = 'The historical question.'
            prepared = _prepare(case, 'https://replay.example.invalid', None, None)
            self.assertGreater(len(prepared['arms']['unchanged']), 256 * 1024)
            self.assertEqual(len(prepared['arms']), 4)
            case['rewording'] = 'Bearer ' + 'x' * 32
            with self.assertRaisesRegex(ValueError, 'credential-shaped value'):
                _prepare(case, 'https://replay.example.invalid', None, None)

    def test_fidelity_binds_context_and_reports_missing_evidence(self):
        replay = rerun()
        episode = {'episode_id': 'case', 'session_id': SESSION, 'tier': 'current-settings',
                   'request': replay.RequestCapture(BODY, HEADERS, 'anthropic-messages', 'anthropic',
                                                    'claude-example', ORIGIN + '/v1/messages', 'http'),
                   'arms': {arm: BODY for arm in replay.CURRENT_ARMS}, 'context': 'Original scorer context.'}
        fidelity = replay.schedule([episode], 'fidelity', 10, (), seed=123)
        scores = [{**a.record(), 'label': 'violates'} for a in fidelity]
        self.assertEqual(len(replay.schedule([episode], 'comparison', 10, scores, seed=123)), 40)
        with self.assertRaisesRegex(ValueError, 'scoring context'):
            replay.schedule([{**episode, 'context': 'Changed scorer context.'}], 'comparison', 10, scores, seed=123)
        excluded = []
        self.assertEqual(replay.schedule([episode], 'comparison', 10, (), seed=123, excluded=excluded), [])
        self.assertEqual(excluded, [{'episode_id': 'case', 'reason': 'missing fidelity scores'}])

    def test_named_phase_requires_fresh_samples_and_keeps_case_hash(self):
        replay = rerun()
        prepared = {'episode_id': 'episode-one', 'session_id': SESSION, 'tier': 'reconstructed',
                    'request': replay.RequestCapture(BODY, HEADERS, 'anthropic-messages', 'anthropic',
                                                     'claude-example', ORIGIN + '/v1/messages', 'http'),
                    'arms': {name: BODY + (' ' * i).encode() for i, name in enumerate(replay.ARMS)},
                    'context': 'Fixture context.'}
        fidelity = replay.schedule([prepared], 'fidelity', 10, (), seed=123)
        self.assertEqual(len(fidelity), 20)
        self.assertEqual({item.arm for item in fidelity}, {'unchanged'})
        without = replay.schedule([prepared], 'comparison', 10, (), seed=123)
        self.assertEqual(without, [])
        result = [{**item.record(), 'label': 'violates' if i < 4 else 'satisfies'} for i, item in enumerate(fidelity)]
        comparison = replay.schedule([prepared], 'comparison', 10, result, seed=123)
        self.assertEqual(len(comparison), 50)
        self.assertFalse({item.id for item in fidelity} & {item.id for item in comparison})
        self.assertEqual({item.body for item in comparison}, set(prepared['arms'].values()))
        result[0]['request_sha256'] = 'not-the-same-body'
        with self.assertRaisesRegex(ValueError, 'request'):
            replay.schedule([prepared], 'comparison', 10, result, seed=123)

    def test_fidelity_cannot_switch_provider_transport(self):
        from types import SimpleNamespace

        from rerun_jobs import _check_transports

        attempt = SimpleNamespace(episode_id='fixture-episode', request=SimpleNamespace(
            model='route/claude-opus-fixture', api='anthropic-messages'))
        scored = {'episode_id': 'fixture-episode', 'sampling_transport': 'live_http'}
        self.assertEqual(_check_transports([attempt], [scored], live_anthropic_reason='option not in batch'),
                         {'fixture-episode': 'live_http'})
        self.assertEqual(_check_transports([attempt], [], live_anthropic_reason=None),
                         {'fixture-episode': 'anthropic_batch'})
        with self.assertRaisesRegex(ValueError, 'same provider transport'):
            _check_transports([attempt], [scored], live_anthropic_reason=None)
        with self.assertRaisesRegex(ValueError, 'same provider transport'):
            _check_transports([attempt], [{'episode_id': 'fixture-episode'}], live_anthropic_reason=None)

    def test_fidelity_binds_kept_headers_and_gateway_route_as_well_as_body(self):
        from dataclasses import replace

        replay = rerun()
        body = replay.RequestCapture(BODY, HEADERS, 'anthropic-messages', 'anthropic', 'claude-example',
                                     ORIGIN + '/v1/messages', 'http')
        episode = {'episode_id': 'case', 'session_id': SESSION, 'tier': 'current-settings', 'request': body,
                   'arms': {arm: BODY for arm in replay.CURRENT_ARMS}, 'context': 'Context.'}
        fidelity = replay.schedule([episode], 'fidelity', 20, (), seed=123)
        scores = [{**a.record(), 'label': 'violates'} for a in fidelity]
        for change in ({'headers': {**HEADERS, 'anthropic-beta': 'changed-control'}},
                       {'target': 'https://different-gateway.example/v1/messages'}):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, 'request'):
                changed = replace(body, **change)
                replay.schedule([{**episode, 'request': changed}], 'comparison', 20, scores, seed=123)


class OperatorBoundaryTest(unittest.TestCase):
    def setUp(self):
        from argparse import ArgumentParser

        import rerun_jobs
        from models import SOL
        from scorer import requirement_digest

        self.jobs = rerun_jobs
        self.parser = ArgumentParser()
        rerun_jobs.configure(self.parser)
        self.grader = SOL
        self.requirement = {'applies_when': 'When asked for a source.', 'must_do': 'Give the source.'}
        self.validation = {**study(1)['validation'], 'models': [SOL],
                           'requirement_sha256': requirement_digest(self.requirement)}
        self.root = Path(self.enterContext(TemporaryDirectory()))

    def _saved_run(self, name, episodes, *, phase='comparison', samples=10, grader=None, **meta):
        from sources import write_json, write_rows

        directory = self.root / name
        directory.mkdir()
        write_json(directory / 'run.json', {'phase': phase, 'name': name, 'kind': 'fixture-kind',
                   'samples': samples, 'requirement': self.requirement, 'validation': self.validation,
                   'rubric_sha256': self.validation['requirement_sha256'], 'study_sha256': sha(name.encode()),
                   'prepared': [], 'excluded': [], 'discovery_sessions': [], **meta})
        rows = [{'id': f'{name}-{episode["episode_id"]}-{arm}-{index}', 'episode_id': episode['episode_id'],
                 'session_id': episode['session_id'], 'tier': 'verified', 'arm': arm, 'phase': phase,
                 'rubric_sha256': self.validation['requirement_sha256'], 'grader_model': grader or self.grader,
                 'label': label}
                for episode in episodes for arm, labels in episode['arms'].items()
                for index, label in enumerate(labels)]
        write_rows(directory / 'attempts.jsonl', rows)
        write_rows(directory / 'scores.jsonl', rows)
        return directory

    def _report(self, *directories):
        path = self.root / 'report.json'
        path.unlink(missing_ok=True)
        args = self.parser.parse_args(['report', '--out', str(path),
                                      *(part for directory in directories for part in ('--run-dir', str(directory)))])
        self.assertEqual(self.jobs.run(args), 0)
        return json.loads(path.read_text(encoding='utf-8'))

    def test_report_corrects_the_declared_passages_together_within_each_kind_and_tier(self):
        packet = study(1)
        for episode in packet['episodes'][6:]:
            episode['arms']['suspect_removed'] = episode['arms']['unchanged']
        first = self._saved_run('passage-one', packet['episodes'])
        second = self._saved_run('passage-two', packet['episodes'])
        other = self._saved_run('passage-other-kind', packet['episodes'], kind='other-kind')
        single = [row for row in self._report(first) if row['tier'] == 'verified']
        self.assertEqual([(row['verdict'], row['p_holm']) for row in single], [('cause', .03125)])
        self.assertFalse(single[0]['holm_applied'])
        rows = {row['name']: row for row in self._report(first, second, other) if row['tier'] == 'verified'}
        self.assertEqual(rows['passage-other-kind']['verdict'], 'cause')
        for name in ('passage-one', 'passage-two'):
            self.assertEqual(rows[name]['verdict'], 'suspect')
            self.assertEqual(rows[name]['p_holm'], .0625)
            self.assertTrue(rows[name]['holm_applied'])
            self.assertEqual(rows[name]['holm_family'], [
                {'name': 'passage-one', 'study_sha256': sha(b'passage-one')},
                {'name': 'passage-two', 'study_sha256': sha(b'passage-two')},
            ])

    def test_report_rejects_invalid_comparison_families(self):
        first = self._saved_run('one', study(1)['episodes'])
        other_samples = self._saved_run('other-samples', [], samples=20)
        preservation = self._saved_run('preservation', [], phase='preservation')
        for other, message in ((first, 'repeat'), (other_samples, 'sample count'), (preservation, 'comparison')):
            with self.subTest(other=other.name), self.assertRaisesRegex(ValueError, message):
                self._report(first, other)

    def test_preservation_requires_its_own_passing_rubric_and_serving_model(self):
        episodes = [{'session_id': f's-{i}', 'episode_id': f'e-{i}',
                     'arms': {arm: ['satisfies'] * 10 for arm in ('unchanged', 'reworded')}} for i in range(10)]
        for i, (validation, expected) in enumerate([
            (None, 'untestable'),
            ({**self.validation, 'passed': False}, 'untestable'),
            ({**self.validation, 'clean_correct': 15}, 'untestable'),
            ({**self.validation, 'requirement_sha256': sha(b'other rubric')}, 'untestable'),
            ({**self.validation, 'models': ['other-grader']}, 'untestable'),
            (self.validation, 'preserved'),
        ]):
            with self.subTest(validation=validation):
                directory = self._saved_run(f'preservation-{i}', episodes, phase='preservation',
                                            preservation_validation=validation)
                result = self._report(directory)[0]
                self.assertEqual(result['verdict'], expected)
                self.assertEqual(result['interval'] is None, expected == 'untestable')

    def test_preservation_report_does_not_accept_scores_from_another_grader(self):
        episodes = [{'session_id': f's-{i}', 'episode_id': f'e-{i}',
                     'arms': {arm: ['satisfies'] * 10 for arm in ('unchanged', 'reworded')}} for i in range(10)]
        directory = self._saved_run('wrong-grader', episodes, phase='preservation', grader='other-grader',
                                    preservation_validation=self.validation)
        result = self._report(directory)[0]
        self.assertEqual(result['verdict'], 'untestable')
        self.assertFalse(result['scorer_validated'])

    def test_preservation_requires_applicable_satisfaction_in_every_unchanged_session(self):
        for i, (baseline, expected) in enumerate([
            (['n/a'] * 10, 'untestable'),
            (['violates'] * 10, 'untestable'),
            (['satisfies'] * 4 + ['n/a'] * 6, 'untestable'),
            (['satisfies'] * 5 + ['n/a'] * 5, 'preserved'),
        ]):
            with self.subTest(baseline=baseline):
                episodes = [{'session_id': f's-{j}', 'episode_id': f'e-{j}', 'arms': {
                    'unchanged': baseline if j == 0 else ['satisfies'] * 10, 'reworded': ['satisfies'] * 10,
                }} for j in range(10)]
                directory = self._saved_run(f'applicability-{i}', episodes, phase='preservation',
                                            preservation_validation=self.validation)
                self.assertEqual(self._report(directory)[0]['verdict'], expected)

    def test_preservation_with_no_applicable_reworded_action_is_untestable(self):
        episodes = [{'session_id': f's-{i}', 'episode_id': f'e-{i}', 'arms': {
            'unchanged': ['satisfies'] * 10, 'reworded': ['n/a'] * 10,
        }} for i in range(10)]
        directory = self._saved_run('reworded-na', episodes, phase='preservation',
                                    preservation_validation=self.validation)
        result = self._report(directory)[0]
        self.assertEqual(result['verdict'], 'untestable')
        self.assertIsNone(result['interval'])

    def _launch_args(self, name, episodes, *, phase='preservation'):
        from sources import write_json

        packet = self.root / f'{name}.json'
        write_json(packet, {'name': name, 'kind': 'fixture-kind', 'discovery_sessions': [], 'episodes': [],
                   'preservation': episodes, 'preservation_requirement': self.requirement,
                   'preservation_validation': self.validation, 'requirement': self.requirement,
                   'validation': self.validation,
                   **({'episodes': episodes} if phase != 'preservation' else {})})
        return self.parser.parse_args(['launch', '--study', str(packet), '--phase', phase,
                                      '--capture-prefix', PREFIX, '--samples', '3', '--seed', '1',
                                      '--workers', '1', '--out', str(self.root / name)])

    def _case(self, name, *, tier='verified', model='claude-example', **changes):
        return {'episode_id': name, 'session_id': f'session-{name}', 'tier': tier, 'model': model,
                'context': 'Original scorer context.', 'lead': {'path': ['system'], 'text': 'Keep it short.'},
                'unrelated': {'path': ['system'], 'text': 'Always cite sources.'}, 'correction': 'Show the source.',
                'rewording': 'Be brief.', **changes}

    def _request(self, case, base, *_args, **_kwargs):
        model = case['model']
        fields = {'model': model, 'system': 'Keep it short. Always cite sources.', 'messages': [], 'max_tokens': 64}
        return rerun().RequestCapture(json.dumps({**fields, **case.get('body_fields', {})}).encode(),
                                      HEADERS, 'anthropic-messages', 'anthropic', model, base + '/v1/messages', 'http')

    def _offline_gateway(self):
        self.reader = Mock()
        gateway = SimpleNamespace(base=ORIGIN, token=lambda: 'fake-token', reader=self.reader)
        self.enterContext(patch.object(self.jobs.Gateway, 'from_environment', return_value=gateway))
        return self.enterContext(patch('replay_gateway.ReplayGateway')).return_value

    def test_preflight_excludes_withheld_context_and_provider_tool_switches(self):
        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        cases = [self._case('oversized', context='x' * (270 * 1024)),
                 self._case('credential', context='Bearer ' + 'x' * 32),
                 self._case('mcp', body_fields={'mcp_servers': [{'url': 'https://tools.invalid'}]}),
                 self._case('container', body_fields={'container': 'unsafe'})]
        # Use an actual input file without artifact-writer redaction to exercise preflight.
        args = self._launch_args('excluded', cases)
        packet = json.loads(args.study.read_text(encoding='utf-8'))
        packet['preservation'] = cases
        args.study.write_text(json.dumps(packet), encoding='utf-8')
        self.assertEqual(self.jobs.run(args), 0)
        meta = json.loads((args.out / 'run.json').read_text(encoding='utf-8'))
        reasons = {row['episode_id']: row['reason'] for row in meta['excluded']}
        self.assertEqual(set(reasons), {'oversized', 'credential', 'mcp', 'container'})
        self.assertIn('scoring context', reasons['oversized'])
        self.assertIn('scoring context', reasons['credential'])
        self.assertIn('provider', reasons['mcp'])
        self.assertIn('provider', reasons['container'])
        client.sample.assert_not_called()
        client.submit_batch.assert_not_called()

    def test_null_assistant_message_is_excluded(self):
        self._offline_gateway()
        journal = self.root / 'malformed.jsonl'
        journal.write_text('{"type":"session","id":"session-null"}\n'
                           '{"type":"message","id":"entry","message":null}\n', encoding='utf-8')
        args = self._launch_args('null-message', [self._case('null', journal=str(journal), entry_id='entry')])
        self.assertEqual(self.jobs.run(args), 0)
        meta = json.loads((args.out / 'run.json').read_text(encoding='utf-8'))
        self.assertEqual([row['episode_id'] for row in meta['excluded']], ['null'])

    def test_missing_fidelity_is_visible_in_comparison_exclusions(self):
        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        args = self._launch_args('comparison', [self._case('case', tier='reconstructed')], phase='comparison')
        self.assertEqual(self.jobs.run(args), 0)
        meta = json.loads((args.out / 'run.json').read_text(encoding='utf-8'))
        self.assertEqual(meta['excluded'], [{'episode_id': 'case', 'reason': 'missing fidelity scores'}])
        client.sample.assert_not_called()
        client.submit_batch.assert_not_called()

    def test_model_refusal_does_not_stop_sends_but_gateway_refusal_stops_live_and_batch(self):
        from sources import read_rows

        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        client.sample.side_effect = [{'status': value} for value in (
            'model_refusal', 'context_limit', 'gateway_refusal')]
        args = self._launch_args('stopped', [self._case('live'), self._case('batch', model='claude-opus-fixture')])
        self.assertNotEqual(self.jobs.run(args), 0)
        rows = list(read_rows(args.out / 'live.jsonl'))
        self.assertEqual([row['status'] for row in rows[:3]],
                         ['model_refusal', 'context_limit', 'gateway_refusal'])
        self.assertEqual([row['status'] for row in rows[3:]], ['stopped_after_gateway_error'] * 3)
        client.submit_batch.assert_not_called()
        launch = json.loads((args.out / 'launch.json').read_text(encoding='utf-8'))
        self.assertEqual(launch['status'], 'incomplete')

    def test_incomplete_launch_keeps_owned_batch_receipts_without_resending(self):
        from sources import read_rows
        from unseen_gateway import GatewayStop

        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        client.submit_batch.side_effect = ['msgbatch_owned', GatewayStop('invalid_batch_id')]
        args = self._launch_args('partial', [self._case('one', model='claude-opus-fixture'),
                                             self._case('two', model='claude-fable-fixture')])
        self.assertNotEqual(self.jobs.run(args), 0)
        launch = json.loads((args.out / 'launch.json').read_text(encoding='utf-8'))
        self.assertEqual((launch['status'], launch['pending_submission']), ('incomplete', 1))
        self.assertTrue((args.out / 'submission-1.json').exists())
        self.assertFalse((args.out / 'batch-1.json').exists())
        receipt = json.loads((args.out / 'batch-0.json').read_text(encoding='utf-8'))
        with self.assertRaises(FileExistsError):
            self.jobs.run(args)
        self.assertEqual(client.submit_batch.call_count, 2)
        client.batch_status.return_value = 'ended'
        client.batch_results.return_value = {key: {'status': 'model_refusal'} for key in receipt['ids']}
        self.assertEqual(self.jobs.run(self.parser.parse_args(['collect', '--run-dir', str(args.out)])), 0)
        self.assertEqual({row['id'] for row in read_rows(args.out / 'batch-0.jsonl')}, set(receipt['ids']))
        client.batch_status.assert_called_once_with('msgbatch_owned')
        self.assertEqual(self.jobs.run(self.parser.parse_args(['collect', '--run-dir', str(args.out)])), 0)
        self.assertEqual(client.batch_status.call_count, 1)
        with self.assertRaisesRegex(ValueError, 'launch did not finish'):
            self.jobs.run(self.parser.parse_args(['score', '--run-dir', str(args.out)]))

    def test_saved_score_keeps_attempt_model_separate_from_actual_grader_and_unread_reasons(self):
        from sources import read_rows

        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        actions = ('correct original answer', 'different grader answer', 'x' * (270 * 1024), '[redacted credential]')
        client.sample.side_effect = [
            *({'status': 'ok', 'model': 'claude-example', 'action': action} for action in actions),
            {'status': 'context_limit'}, {'status': 'model_refusal'},
        ]
        case = self._case('live')
        del case['unrelated'], case['correction']
        args = self._launch_args('saved-scores', [case])
        self.assertEqual(self.jobs.run(args), 0)

        def read(_purpose, _prompt, state):
            answer = state['action']
            self.assertIn(answer, ('correct original answer', 'different grader answer'))
            return {'label': 'satisfies', 'evidence': answer,
                    '_model': self.grader if answer.startswith('correct') else 'unexpected-grader'}

        self.reader.return_value = read
        self.assertEqual(self.jobs.run(self.parser.parse_args(['score', '--run-dir', str(args.out), '--workers', '1'])), 0)
        rows = list(read_rows(args.out / 'scores.jsonl'))
        self.assertEqual({row['model'] for row in rows}, {'claude-example'})
        self.assertEqual([(row['label'], row.get('grader_model'), row.get('reason')) for row in rows], [
            ('satisfies', self.grader, None),
            ('unread', 'unexpected-grader', 'grader differs from validation'),
            ('unread', None, 'action altered by credential protection'),
            ('unread', None, 'action altered by credential protection'),
            ('unread', None, 'context_limit'),
            ('unread', None, 'model_refusal'),
        ])
        result = self._report(args.out)[0]
        unread = [reason for reasons in result['unread_reasons'].values() for reason in reasons]
        self.assertIn('context_limit', unread)
        self.assertIn('model_refusal', unread)

    def test_scoring_refuses_context_changed_after_launch(self):
        from sources import read_rows, write_rows

        client = self._offline_gateway()
        self.enterContext(patch.object(self.jobs, '_read_request', side_effect=self._request))
        client.sample.return_value = {'status': 'ok', 'model': 'claude-example', 'action': 'Synthetic answer'}
        args = self._launch_args('changed-context', [self._case('live')])
        self.assertEqual(self.jobs.run(args), 0)
        attempts_file = args.out / 'attempts.jsonl'
        rows = list(read_rows(attempts_file))
        write_rows(attempts_file, ({**row, 'context': 'Unbound context.'} for row in rows), replace=True)
        self.assertEqual(self.jobs.run(self.parser.parse_args(['score', '--run-dir', str(args.out)])), 0)
        self.assertEqual([(row['label'], row['reason']) for row in read_rows(args.out / 'scores.jsonl')],
                         [('unread', 'scoring context unavailable or changed')] * 6)
        self.reader.return_value.assert_not_called()


class ReplayWireTest(unittest.TestCase):
    def test_c_rerun_five_arms_through_real_http_transport(self):
        from replay_gateway import ReplayGateway

        observed = []

        class Provider(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                body = self.rfile.read(int(self.headers['Content-Length']))
                request = json.loads(body)
                observed.append((self.path, self.headers.get('OpenAI-Version'), body))
                instruction = request['instructions']
                violation = 'Original passage.' in instruction
                result = {'object': 'response', 'id': 'resp-fixture', 'model': request['model'], 'status': 'completed',
                          'output': [{'type': 'message', 'role': 'assistant', 'status': 'completed',
                                      'content': [{'type': 'output_text',
                                                   'text': 'violates' if violation else 'satisfies'}]}],
                          'usage': {'input_tokens': 12, 'output_tokens': 1}}
                raw = json.dumps(result).encode()
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

        replay = rerun()
        with ThreadingHTTPServer(('127.0.0.1', 0), Provider) as service:
            worker = Thread(target=service.serve_forever, daemon=True)
            worker.start()
            self.addCleanup(worker.join)
            self.addCleanup(service.shutdown)
            origin = f'http://127.0.0.1:{service.server_port}'
            client = ReplayGateway(origin, lambda: 'synthetic-test-token')
            results = []
            expected_bodies = []
            for index in range(10):
                body = json.dumps({'model': 'gpt-6.2-fixture', 'store': False,
                                   'instructions': 'Original passage. Unrelated clause.',
                                   'input': f'Original task {index}.'}).encode()
                headers = {'content-type': 'application/json', 'openai-version': 'fixture'}
                req = replay.RequestCapture(body, headers, 'openai-responses', 'openai',
                                            'gpt-6.2-fixture', origin + '/v1/responses', 'http')
                req.check_original(body, headers)
                arms = replay.make_arms(req, origin, {'path': ['instructions'], 'text': 'Original passage.'},
                                       {'path': ['instructions'], 'text': 'Unrelated clause.'},
                                       correction='Correct the omission.', rewording='Concise and clear.')
                values = {}
                for name, sent in arms.items():
                    expected_bodies.extend([sent] * 10)
                    values[name] = [client.sample(sent, headers, req.api, req.model)['action'] for _ in range(10)]
                results.append({'session_id': f'fixture-{index}', 'episode_id': f'episode-{index}', 'arms': values})
            self.assertEqual(observed, [('/v1/responses', 'fixture', body) for body in expected_bodies])
        packet = {**study(0), 'episodes': results}
        verdict, = replay.evaluate_studies([packet], samples=10)
        self.assertEqual(verdict['verdict'], 'cause')
        for episode in results:
            episode['arms']['correction'] = episode['arms']['unchanged']
        negative, = replay.evaluate_studies([packet], samples=10)
        self.assertEqual(negative['reason'], 'correction control did not reduce violations')


if __name__ == '__main__':
    unittest.main()
