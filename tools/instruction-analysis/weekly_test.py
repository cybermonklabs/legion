import subprocess
import sys
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch
from urllib.error import HTTPError


class WeeklyCommandTest(unittest.TestCase):
    def test_subcommand_exposes_week_and_audit_identity(self):
        run = subprocess.run(
            [sys.executable, str(Path(__file__).with_name('instruction_analysis.py')), 'weekly', '--help'],
            capture_output=True, text=True, check=True,
        )
        self.assertIn('--week-start', run.stdout)
        self.assertIn('--audit-reviewer', run.stdout)

    def test_failed_jev_call_is_unread_and_routes_every_kind_to_opus(self):
        from sources import SourceError
        from weekly import classify

        def jev(state, questions):
            raise SourceError('test provider unavailable')

        def opus(stage, jobs):
            if stage != 'classify-frozen':
                raise AssertionError(stage)
            return {key: {'cells': {'known_issue': {'outcome': 'yes', 'reason': 'The receipt was skipped.', 'lines': [1]},
                                     'new_issue': {'outcome': 'unknown', 'reason': 'No result appears.', 'lines': []}}}
                    for key in jobs}

        episodes = {'one': {'id': 'one', 'status': 'linked', 'before': [{'raw_line': 1}], 'after': [],
                            'message': {'raw_line': 2, 'text': 'Check the receipt.'}}}
        outcomes = classify(episodes, {'known_issue': {}, 'new_issue': {}},
                            {'known_issue': {'no'}, 'new_issue': set()}, jev, opus, 'frozen')
        self.assertEqual([(row['kind'], row['outcome'], row['route'], row['probability']) for row in outcomes],
                         [('known_issue', 'yes', 'claude_unread', None),
                          ('new_issue', 'unknown', 'claude_unread', None)])

    def test_partial_review_uses_actual_stratum_sizes_and_keeps_missing_uncertain(self):
        from weekly_audit import estimate

        strata = {'predicted yes': (80, ['yes', 'no', 'no', None]),
                  'predicted no': (20, ['no', 'no', None, None])}
        rate = estimate(strata)
        self.assertAlmostEqual(rate['rate'], 0.8 / 3)
        self.assertLessEqual(rate['interval95'][0], 0.2)
        self.assertGreaterEqual(rate['interval95'][1], 0.45)
        self.assertEqual(rate['checked'], 5)

    def test_novel_group_counts_distinct_episodes_not_repeated_proposals(self):
        from weekly_audit import provisional_kinds

        old = {'known': {'id': 'known', 'definition': 'Known'} }
        proposals = {'one:0': 'one', 'one:1': 'one', 'two:0': 'two', 'three:0': 'three'}
        def group(members):
            return {'id': 'omitted_receipt', 'definition': 'Omitted receipt', 'include': 'receipt required',
                    'exclude': 'no receipt requested', 'members': members}
        self.assertEqual(provisional_kinds([group(['one:0', 'one:1', 'two:0']),
                                             {**group(['three:0']), 'id': 'other'}], proposals, old), {})
        found = provisional_kinds([group(list(proposals))], proposals, old)
        self.assertEqual(found['omitted_receipt']['discovery_episodes'], ['one', 'three', 'two'])


    def test_weekly_page_disagree_means_the_failure_did_not_happen(self):
        from labels import Label
        from weekly import _page_review

        label = Label('case', 'reviewer@example.invalid', 'tailscale', 'disagree', '2026-01-06T00:00:00Z',
                      sample_commit='rev', dataset='weekly-test')
        members = {'case': {'episode_id': 'episode', 'kind': 'bad_count', 'expected': 'no', 'sample_commit': 'rev'}}
        result, accepted = _page_review([label], 'weekly-test', members, 'reviewer@example.invalid')
        self.assertEqual(result, {('episode', 'bad_count'): 'no'})
        self.assertEqual(len(accepted), 1)

    def test_malformed_review_timestamp_cannot_select_human_audit(self):
        from labels import Label
        from weekly import _page_review

        record = Label('case', 'reviewer@example.invalid', 'tailscale', 'agree', 'not-a-date',
                       sample_commit='rev', dataset='weekly-test')
        members = {'case': {'episode_id': 'episode', 'kind': 'bad_count', 'expected': 'yes', 'sample_commit': 'rev'}}
        self.assertEqual(_page_review([record], 'weekly-test', members, 'reviewer@example.invalid'), ({}, []))

    def test_sparse_population_interval_covers_one_positive_when_it_is_drawn(self):
        from weekly_audit import estimate

        result = estimate({'yes': (113, ['yes'] + ['no'] * 19)})
        self.assertLessEqual(result['interval95'][0], 1 / 113)
        self.assertGreaterEqual(result['interval95'][1], 1 / 113)
        self.assertLess(result['interval95'][1], .4)

    def test_wide_group_does_not_promote_an_exact_frozen_match(self):
        from weekly_models import discover

        definition = {'id': 'receipt', 'definition': 'Skipped a required release receipt.',
                      'include': 'A release receipt was required and skipped.', 'exclude': 'No receipt was required.'}
        frozen = {f'other_{i}': {**definition, 'id': f'other_{i}', 'definition': f'Other failure {i}.'}
                  for i in range(57)}
        frozen[definition['id']] = definition
        episodes = {str(i): {'id': str(i), 'before': [{'raw_line': 1}], 'after': [],
                             'message': {'raw_line': 2, 'text': 'The required receipt was skipped.'}} for i in range(3)}

        def free(stage, jobs):
            return {key: {'failures': [{'description': definition['definition'], 'lines': [1]}]} for key in jobs}

        def merge(purpose, prompt, state):
            available = {item['id'] for item in state['existing']}
            if state['match_only']:
                match = 'receipt' if 'receipt' in available else None
                return {'new_kinds': [], 'assignments': [
                    {'item': failure['id'], 'kind': match if failure['description'] == definition['definition'] else None}
                    for failure in state['failures']]}
            return {'new_kinds': [{**definition, 'id': 'any_check', 'definition': 'Skipped a required check.'}],
                    'assignments': [{'item': failure['id'], 'kind': 'any_check'} for failure in state['failures']]}

        provisional, evidence = discover(episodes, frozen, free, merge, None)
        self.assertEqual(provisional, {})
        self.assertEqual([row['kind'] for row in evidence['grouping']['assignments']], ['receipt'] * 3)

    def test_wide_groups_do_not_rematch_novel_descriptions_to_frozen_kinds(self):
        from kinds import Kind, _merge

        frozen = {'check': Kind('check', 'Skipped a required check.', 'A required check was skipped.',
                                 'Release receipts are not checks.', ())}
        frozen.update((f'old_{i}', Kind(f'old_{i}', f'Old failure {i}.', 'Matches the description.', 'Other failures.', ()))
                      for i in range(57))
        raw = 'Skipped a required release receipt.'
        records = [{'episode_id': f'e{i}', 'supported': [0], 'proposals': [{'description': raw}]}
                   for i in range(3)]

        def read(purpose, prompt, state):
            if state['match_only']:
                catalog = {k['id'] for k in state['existing']}
                def match(item):
                    return 'check' if item['description'] == 'Skipped a required check.' and 'check' in catalog else None
                return {'new_kinds': [], 'assignments': [{'item': item['id'], 'kind': match(item)}
                                                         for item in state['failures']]}
            return {'new_kinds': [{'id': 'release_receipt', 'definition': 'Skipped a required check.',
                                   'include': 'A required release receipt was skipped.',
                                   'exclude': 'The release needed no receipt.'}],
                    'assignments': [{'item': item['id'], 'kind': 'release_receipt'} for item in state['failures']]}

        merged, receipt = _merge(frozen, records, read)
        self.assertIn('release_receipt', merged)
        self.assertEqual([row['kind'] for row in receipt['assignments']], ['release_receipt'] * 3)

    def test_invalid_adjudicator_setting_returns_a_config_error(self):
        from argparse import Namespace
        from datetime import date
        from tempfile import TemporaryDirectory

        from weekly import run

        env = {'ANALYSIS_ADJUDICATOR_MODEL': 'missing-provider',
               'ANALYSIS_WEEKLY_ANTHROPIC_AUDIT_MODEL': 'claude-sonnet-5-5'}
        with TemporaryDirectory() as temp, patch.dict('weekly.os.environ', env), \
                patch('weekly.Gateway.from_environment'), patch('weekly_dispatch.Dispatch'), \
                patch('weekly.read_pinned', side_effect=[{'kinds': [{'id': 'check', 'tier': 'A',
                      'definition': 'Skipped a check.', 'include': 'Check required.', 'exclude': 'Optional check.'}]}, {}]):
            self.assertEqual(run(Namespace(week_start=date(2026, 1, 5), dataset='fixture-week',
                                           audit_reviewer='fixture@example.invalid', page_logs=None,
                                           review_batches=None, fixture=None, dispatch_issue=None, output=temp,
                                           codebook='book', codebook_sha256='x', trust='trust', trust_sha256='y', seed=4)), 2)

    def test_a_missing_reader_cannot_be_replaced_by_adjudication(self):
        from weekly_models import model_audit

        episodes = {'e': {'before': [], 'after': [], 'message': {'raw_line': 1, 'text': 'Correction'}}}
        questions = {'k': {}}

        def second(stage, jobs):
            return {'e': {'cells': {'k': {'outcome': 'no', 'reason': 'No failure.', 'lines': []}}}}

        def forbid_third(stage, jobs):
            self.fail('a missing answer is not a disagreement')

        result, coverage = model_audit(episodes, questions, lambda stage, jobs: {}, second, forbid_third)
        self.assertEqual(result, {})
        self.assertEqual(coverage['k']['second_definite'], 1)

    def test_uncreated_cloud_object_is_missing_but_access_error_is_not(self):
        from sources import SourceError
        from weekly_store import Store

        root = 'gs://weekly-fixture/results'
        uri = root + '/inputs.json'
        command = ['gcloud', 'storage', 'cat', uri]
        missing_header = b'ERROR: (gcloud.storage.cat) The following URLs matched no objects or files:\n'
        with patch('weekly_store.subprocess.run') as run:
            run.return_value = subprocess.CompletedProcess(command, 1, b'', missing_header + uri.encode() + b'\n')
            self.assertIsNone(Store(root).read('inputs.json'))
            run.assert_called_once_with(command, capture_output=True, timeout=120, check=False)
            for stderr in (
                missing_header + b'gs://another-bucket/other.json\n',
                b'ERROR: (gcloud.storage.cat) HTTPError 403: Access denied.\n',
            ):
                with self.subTest(stderr=stderr):
                    run.return_value = subprocess.CompletedProcess(command, 1, b'', stderr)
                    with self.assertRaisesRegex(SourceError, 'read of protected weekly object failed'):
                        Store(root).read('inputs.json')

    def test_weekly_passage_probe_uses_the_fenced_gateway_and_never_inserts(self):
        from weekly_job import _transcript_status

        class Service:
            def open(self, request, timeout):
                if request.full_url != 'https://transcripts.example.invalid/v2/passages-write/':
                    raise AssertionError('probe did not contact the deployed write path')
                if request.get_method() != 'POST' or request.data != b'SELECT 1':
                    raise AssertionError('write probe must send only the fixed SELECT')
                if request.get_header('Authorization') != 'Bearer projected-fixture':
                    raise AssertionError('probe did not send the projected workload token')
                raise HTTPError(request.full_url, 403, 'denied', {}, None)

        env = {'ANALYSIS_WEEKLY_PASSAGE_GATEWAY': 'https://transcripts.example.invalid',
               'TRANSCRIPT_STORE_TOKEN_FILE': '/synthetic/projected'}
        with patch.dict('weekly_job.os.environ', env), \
             patch('weekly_job.Path.read_text', return_value='projected-fixture\n'), \
             patch('weekly_job.build_opener', return_value=Service()):
            self.assertEqual(_transcript_status('/v2/passages-write/'), (403, b''))

    def test_the_legion_database_service_signs_in_as_its_account_with_no_stored_password(self):
        from episodes import LegionSessions
        from weekly_job import _pg_service

        env = {'ANALYSIS_WEEKLY_PG_DSN': 'postgresql://reader%40example.iam@10.0.0.9:5432/example_sessions'
                                         '?sslmode=require&application_name=instruction-analysis-weekly',
               'ANALYSIS_WEEKLY_PG_ACCOUNT': 'reader@example.iam.gserviceaccount.com',
               'ANALYSIS_WEEKLY_PG_HOST': 'example-host'}
        with TemporaryDirectory() as tmp, patch.dict('weekly_job.os.environ', env), \
             patch('weekly_job.subprocess.run', side_effect=AssertionError('the job read a stored secret')):
            root = Path(tmp)
            _pg_service(root)
            service = (root / 'pg_service.conf').read_text()
            self.assertEqual(service.splitlines(), [
                '[infra]', 'host=10.0.0.9', 'port=5432', 'user=reader@example.iam', 'dbname=example_sessions',
                'sslmode=require', 'application_name=instruction-analysis-weekly', 'connect_timeout=10',
                f'passfile={root / "pgpass"}'])
            sessions = LegionSessions.from_environment()
            self.assertEqual(sessions.services, {'example-host': 'infra'})
            self.assertEqual((sessions.login.account, sessions.login.passfile),
                             ('reader@example.iam.gserviceaccount.com', root / 'pgpass'))


if __name__ == '__main__':
    unittest.main()
