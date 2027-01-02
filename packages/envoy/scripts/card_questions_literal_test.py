"""A value card_questions.py writes into the load plan reads back as itself, whatever the server's
standard_conforming_strings.

The plan's statements carry text read from production (titles, comment and document bodies, JSON
of authors and answers) as string literals: envoy-dispatch load-card-corpus runs each as written.
With standard_conforming_strings off (a role or database default, PGOPTIONS, or a pooled server
connection another client left so), the server reads a backslash in a plain '...' literal as an
escape. Doubling the quotes of a value then does not keep a backslash before a quote from ending
the literal early, and the rest of the value runs as SQL.

Each case reads the literal back through psql from the postgres service (LEGION_TEST_PG_DSN), once
with the setting on and once with it off (PGOPTIONS).
"""

import json
import os
import subprocess
import unittest

import card_questions

VALUES = [
    "plain",
    "it's",
    "back\\slash",
    "\\",
    "a backslash before a quote: \\'",
    # Read with escapes, this ends the literal early, runs current_user and comments out the
    # closing quote.
    "\\' || current_user --",
]
# JSON escapes its own quotes and control characters with a backslash.
DOCUMENTS = [{"body": 'a "quoted" word\nand a line'}, {"author": "it\\'s"}]


def select(url, expression, setting):
    done = subprocess.run(['psql', '-X', '-w', '-qAt', '-v', 'ON_ERROR_STOP=1', url, '-c', 'SELECT ' + expression],
                          env={**os.environ, 'PGOPTIONS': f'-c standard_conforming_strings={setting}'},
                          capture_output=True, text=True)
    if done.returncode:
        return None, done.stderr.strip()
    return done.stdout.removesuffix('\n'), ''


class APlanLiteralReadsAsWrittenWhateverTheServerReadsAsAnEscape(unittest.TestCase):
    def setUp(self):
        self.url = os.environ.get('LEGION_TEST_PG_DSN')
        if not self.url:
            self.skipTest('LEGION_TEST_PG_DSN is not set: run this through its Bazel target, '
                          'whose postgres service sets it')

    def test_text_reads_as_written(self):
        for setting in ('on', 'off'):
            for value in VALUES:
                with self.subTest(standard_conforming_strings=setting, value=value):
                    literal = card_questions.lit(value)
                    got, error = select(self.url, literal, setting)
                    self.assertEqual((got, error), (value, ''), f'SELECT {literal}')

    def test_json_reads_as_written(self):
        for setting in ('on', 'off'):
            for document in DOCUMENTS:
                with self.subTest(standard_conforming_strings=setting, document=document):
                    expression = card_questions.jsonb(document) + '::text'
                    got, error = select(self.url, expression, setting)
                    self.assertEqual(error, '', f'SELECT {expression}')
                    self.assertEqual(json.loads(got), document, f'SELECT {expression}')


if __name__ == '__main__':
    unittest.main()
