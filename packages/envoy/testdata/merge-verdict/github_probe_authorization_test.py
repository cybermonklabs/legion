import datetime as dt
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import github_probe_live
from github_probe_live import Live


REPO = 'example-org/disposable'
REPO_VARIABLE = 'GITHUB_PROBE_DISPOSABLE_REPO'
EXCLUSIONS_VARIABLE = 'GITHUB_PROBE_PRODUCTION_REPOS'


def need(ok, reason):
    if not ok:
        raise ValueError(reason)


class AuthorizationTest(unittest.TestCase):
    def probe(self, values, transport, repo=REPO):
        candidate = {'repository': repo, 'repository_id': 31, 'authorization': 'https://example.org/approval'}
        with patch.dict(os.environ, values, clear=True):
            return Live(repo, candidate, Path(), need, transport=transport)

    def test_refuses_absent_or_empty_runner_inputs_before_a_repository_read(self):
        for values in ({}, {REPO_VARIABLE: ''}, {REPO_VARIABLE: REPO},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: ''},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '[]'},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '{'}):
            with self.subTest(values=values):
                with self.assertRaisesRegex(ValueError, 'GITHUB_PROBE_'):
                    self.probe(values, {})

    def test_excludes_repository_case_insensitively_with_a_transport(self):
        with self.assertRaisesRegex(ValueError, EXCLUSIONS_VARIABLE):
            self.probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["Example-Org/Disposable"]'}, {})

    def test_never_accepts_legion_even_when_the_production_list_omits_it(self):
        for repo in ('cybermonklabs/legion', 'CyberMonkLabs/Legion'):
            with self.subTest(repo=repo):
                values = {REPO_VARIABLE: repo, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
                with self.assertRaisesRegex(ValueError, 'cybermonklabs/legion'):
                    self.probe(values, {}, repo)
        # Control: the same inputs naming an ordinary disposable repository are accepted.
        self.probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}, {})

    def test_reads_the_authorized_repository_identity(self):
        values = {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
        response = {'status': 200, 'request_id': 'EXAMPLE:1', 'body': {'id': 31, 'full_name': REPO, 'archived': False}}
        self.probe(values, {f'GET /repos/{REPO}': response}).repository()
        response['body']['id'] = 32
        with self.assertRaisesRegex(ValueError, 'repository ID'):
            self.probe(values, {f'GET /repos/{REPO}': response}).repository()

    def test_reads_the_queue_that_the_command_prints_for_this_repository_alone(self):
        values = {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
        probe = self.probe(values, {})
        printed = ('merge-window-tail example-org/disposable: the merge queue as read at 2026-12-31T10:00:00Z, '
                   'GitHub last read completely at 2026-12-31T10:00:02Z, this plan made at 2026-12-31T10:00:05Z\n'
                   'the queue holds 1 entry and its cap is 2\n'
                   'merge groups being built, front first: none\n')
        with tempfile.NamedTemporaryFile('w', encoding='utf-8') as file:
            read_at = int(dt.datetime(2026, 12, 31, 10, tzinfo=dt.timezone.utc).timestamp())
            with (patch.dict(os.environ, {'GITHUB_PROBE_QUEUE_TAIL_FILE': file.name}),
                  patch.object(github_probe_live, 'epoch', return_value=read_at + 15 * 60) as now):
                def read(text):
                    file.seek(0)
                    file.truncate()
                    file.write(text)
                    file.flush()
                    return probe.queue_tail()
                self.assertEqual(read(printed), {'repo': REPO, 'refused': '', 'queue_read_at': '2026-12-31T10:00:00Z',
                                                 'queue_entries': 1, 'queue_cap': 2})
                self.assertEqual(read(printed.replace('1 entry', '12 entries'))['queue_entries'], 12)
                for text in (printed.replace('disposable', 'another'), printed.replace('read at 2026', 'not read yet 2026'),
                             'merge-window-tail example-org/disposable: lists nothing: refused\n', ''):
                    with self.subTest(text=text):
                        with self.assertRaisesRegex(ValueError, 'GITHUB_PROBE_QUEUE_TAIL_FILE'):
                            read(text)
                for late in (read_at + 15 * 60 + 1, read_at - 15 * 60 - 1):
                    now.return_value = late
                    with self.subTest(late=late):
                        with self.assertRaisesRegex(ValueError, 'more than 15 minutes from this capture'):
                            read(printed)
