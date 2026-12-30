import os
from pathlib import Path
import unittest
from unittest.mock import patch

from github_probe_live import Live, unix


REPO = 'example-org/disposable'
REPO_VARIABLE = 'GITHUB_PROBE_DISPOSABLE_REPO'
EXCLUSIONS_VARIABLE = 'GITHUB_PROBE_PRODUCTION_REPOS'


def need(ok, reason):
    if not ok:
        raise ValueError(reason)


def probe(values, transport, repo=REPO):
    candidate = {'repository': repo, 'repository_id': 31, 'authorization': 'https://example.org/approval'}
    with patch.dict(os.environ, values, clear=True):
        return Live(repo, candidate, Path(), need, transport=transport)


class AuthorizationTest(unittest.TestCase):
    def test_refuses_absent_or_empty_runner_inputs_before_a_repository_read(self):
        for values in ({}, {REPO_VARIABLE: ''}, {REPO_VARIABLE: REPO},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: ''},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '[]'},
                       {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '{'}):
            with self.subTest(values=values):
                with self.assertRaisesRegex(ValueError, 'GITHUB_PROBE_'):
                    probe(values, {})

    def test_excludes_repository_case_insensitively_with_a_transport(self):
        with self.assertRaisesRegex(ValueError, EXCLUSIONS_VARIABLE):
            probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["Example-Org/Disposable"]'}, {})

    def test_never_accepts_legion_even_when_the_production_list_omits_it(self):
        for repo in ('cybermonklabs/legion', 'CyberMonkLabs/Legion'):
            with self.subTest(repo=repo):
                values = {REPO_VARIABLE: repo, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
                with self.assertRaisesRegex(ValueError, 'cybermonklabs/legion'):
                    probe(values, {}, repo)
        # Control: the same inputs naming an ordinary disposable repository are accepted.
        probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}, {})

    def test_reads_the_authorized_repository_identity(self):
        values = {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
        response = {'status': 200, 'request_id': 'EXAMPLE:1', 'body': {'id': 31, 'full_name': REPO, 'archived': False}}
        probe(values, {f'GET /repos/{REPO}': response}).repository()
        response['body']['id'] = 32
        with self.assertRaisesRegex(ValueError, 'repository ID'):
            probe(values, {f'GET /repos/{REPO}': response}).repository()


class RereadTest(unittest.TestCase):
    head, older, squash, forced = ('a' * 40, 'b' * 40, 'c' * 40, 'd' * 40)

    def reread(self, **changes):
        compared = {f'GET /repos/{REPO}/compare/{base}...{self.squash}':
                    {'status': 200, 'request_id': 'EXAMPLE:1', 'body': {'status': status}}
                    for base, status in ((self.older, 'ahead'), (self.forced, 'diverged'))}
        live = probe({REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}, compared)
        observation = {'repo': REPO, 'number': 7, 'head': self.head, 'base_ref': 'main', 'base': self.squash,
                       'read_at': '2026-01-01T00:01:00Z', **changes}
        merged_at = unix('2026-01-01T00:00:00Z')
        live.reread(observation, {'number': 7, 'head': self.head, 'target': 'main', 'commit': {'merged_at': merged_at + 120}},
                    {'sha': self.squash, 'merged_at': merged_at})

    def test_takes_the_answer_for_the_previous_squash_or_an_earlier_commit_of_the_branch(self):
        self.reread()
        self.reread(base=self.older)

    def test_refuses_another_subject_time_or_history(self):
        for changes in ({'base': self.forced}, {'base': ''}, {'head': self.older}, {'base_ref': 'release'}, {'number': 8},
                        {'read_at': '2025-12-31T23:59:59Z'}, {'read_at': '2026-01-01T00:02:01Z'}):
            with self.subTest(changes=changes):
                with self.assertRaisesRegex(ValueError, 'reread'):
                    self.reread(**changes)
