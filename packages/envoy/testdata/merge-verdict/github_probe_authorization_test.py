import os
from pathlib import Path
import unittest
from unittest.mock import patch

from github_probe_live import Live


REPO = 'example-org/disposable'
REPO_VARIABLE = 'GITHUB_PROBE_DISPOSABLE_REPO'
EXCLUSIONS_VARIABLE = 'GITHUB_PROBE_PRODUCTION_REPOS'


def need(ok, reason):
    if not ok:
        raise ValueError(reason)


class AuthorizationTest(unittest.TestCase):
    def probe(self, values, transport):
        candidate = {'repository': REPO, 'repository_id': 31, 'authorization': 'https://example.org/approval'}
        with patch.dict(os.environ, values, clear=True):
            return Live(REPO, candidate, Path(), need, transport=transport)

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

    def test_reads_the_authorized_repository_identity(self):
        values = {REPO_VARIABLE: REPO, EXCLUSIONS_VARIABLE: '["example-org/production"]'}
        response = {'status': 200, 'request_id': 'EXAMPLE:1', 'body': {'id': 31, 'full_name': REPO, 'archived': False}}
        self.probe(values, {f'GET /repos/{REPO}': response}).repository()
        response['body']['id'] = 32
        with self.assertRaisesRegex(ValueError, 'repository ID'):
            self.probe(values, {f'GET /repos/{REPO}': response}).repository()
