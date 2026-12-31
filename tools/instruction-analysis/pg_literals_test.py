"""A session reader reads the session it names, whatever the server's standard_conforming_strings.

The three readers of the Legion session store (edit_cases.read_journal, episodes.LegionSessions.read
and ledger_inputs._legion) name the session's path in a statement that psql sends as a simple query,
with no parameters. A path written into that statement as a plain '...' literal with its quotes
doubled reads as written only while standard_conforming_strings is on. With it off (a role or
database default, PGOPTIONS, or a pooled server connection another client left so), the server
reads a backslash in such a literal as an escape, so a backslash before a quote ends the literal
early and the rest of the path runs as SQL.

Each case runs the reader itself, unchanged, through psql against a database of its own on the
postgres service (LEGION_TEST_PG_DSN), once with the setting on and once with it off (PGOPTIONS).
"""

import json
import os
import subprocess
import tempfile
import unittest
import uuid
from pathlib import Path
from unittest.mock import patch
from urllib.parse import urlsplit, urlunsplit

import edit_cases
import episodes
import ledger_inputs
import sources

HOST = 'fixture-host'
OTHER = 'other/session.jsonl'
# A path with a backslash before a quote, read as written by each reader.
QUOTED = "fixture/it\\'s.jsonl"
# Paths that, read with escapes, end the literal early and read the other session instead: each
# completes its reader's statement and comments out the rest of the line. With a reader that
# writes the literal so that it reads as written whatever the setting, each names its own session.
INJECTED = {
    'edit_cases': "fixture/a\\' OR path = $$other/session.jsonl$$ --",
    'episodes': ("fixture/b\\') OR true ORDER BY mtime_ms LIMIT 1) SELECT row_to_json(p) FROM "
                 "(SELECT 1 AS kind, start_offset, content FROM public.omp_session_files_parts "
                 "JOIN chosen USING (path)) p --"),
    'ledger_inputs': "fixture/c\\') OR true ORDER BY mtime_ms LIMIT 1) --",
}


def journal(path):
    return '{"type": "session", "path": %s}\n' % json.dumps(path)


def psql(url, *statements, options=''):
    argv = ['psql', '-X', '-w', '-qAt', '-v', 'ON_ERROR_STOP=1', url]
    for statement in statements:
        argv += ['-c', statement]
    return subprocess.run(argv, env={**os.environ, 'PGOPTIONS': options},
                          capture_output=True, text=True, check=True).stdout


class TheReadersReadTheSessionTheyNameWhateverTheServerReadsAsAnEscape(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        admin = os.environ.get('LEGION_TEST_PG_DSN')
        if not admin:
            raise unittest.SkipTest('LEGION_TEST_PG_DSN is not set: run this through its Bazel target, '
                                    'whose postgres service sets it')
        name = 'session_literals_' + uuid.uuid4().hex[:12]
        psql(admin, f'CREATE DATABASE {name}')
        parts = urlsplit(admin)
        cls.admin, cls.name = admin, name
        cls.url = urlunsplit(parts._replace(path='/' + name))
        cls.addClassCleanup(psql, admin, f'DROP DATABASE {name} WITH (FORCE)')
        cls.paths = [OTHER, QUOTED, *INJECTED.values()]
        rows = []
        # The other session is the oldest, so an injected ORDER BY mtime_ms picks it.
        for mtime, path in enumerate(cls.paths):
            rows.append((path, mtime, journal(path)))
        values = ', '.join('(%s, %d, %s)' % (cls.literal(path), mtime, cls.literal(text))
                           for path, mtime, text in rows)
        psql(cls.url,
             'CREATE TABLE public.omp_session_files (path text PRIMARY KEY, mtime_ms bigint NOT NULL, '
             'byte_len bigint NOT NULL, content text NOT NULL)',
             'CREATE TABLE public.omp_session_files_parts (path text NOT NULL, start_offset bigint NOT NULL, '
             'content text NOT NULL)',
             'CREATE TEMP TABLE seed (path text, mtime_ms bigint, journal text)',
             f'INSERT INTO seed VALUES {values}',
             "INSERT INTO public.omp_session_files SELECT path, mtime_ms, octet_length(journal), '' FROM seed",
             'INSERT INTO public.omp_session_files_parts SELECT path, 0, journal FROM seed')
        for path in cls.paths:
            stored = psql(cls.url, 'SELECT content FROM public.omp_session_files_parts WHERE path = '
                          + cls.literal(path))
            # psql ends each row it prints with a line end.
            if stored != journal(path) + '\n':
                raise AssertionError(f'the fixture stored {stored!r} for {path!r}')
        cls.root = Path(tempfile.mkdtemp(prefix='session-literals-'))
        cls.dsn_file = cls.root / 'dsn'
        cls.dsn_file.write_text(cls.url)
        address = urlsplit(cls.url)
        (cls.root / 'pg_service.conf').write_text(
            '[fixture]\n'
            f'host={address.hostname}\nport={address.port}\nuser={address.username}\n'
            f'password={address.password}\ndbname={name}\nsslmode=disable\n')

    @staticmethod
    def literal(text):
        """The fixture's own literal, which reads as written whatever the setting."""
        return "E'" + text.replace('\\', '\\\\').replace("'", "''") + "'"

    def read(self, reader, path):
        if reader == 'edit_cases':
            return edit_cases.read_journal(str(self.dsn_file), path)
        if reader == 'episodes':
            entries = episodes.LegionSessions({HOST: 'fixture'}).read(HOST, 'session', path)
            return ''.join(json.dumps(entry) + '\n' for entry in entries or [])
        return ledger_inputs._legion((HOST, 'session', path), episodes.LegionSessions({HOST: 'fixture'}),
                                     lambda stream: stream.read().decode())

    def server_error(self, reader, path, options):
        """What the server answered the reader's statement, which the reader itself does not keep."""
        sent = []
        real = sources.stream_rows

        def spy(argv, name, **keywords):
            sent.append((argv, keywords.get('script')))
            return real(argv, name, **keywords)

        module = {'episodes': episodes, 'ledger_inputs': ledger_inputs}.get(reader)
        if module is None:
            return ''
        with patch.object(module, 'stream_rows', spy), \
                patch.dict(os.environ, {'PGOPTIONS': options}):
            try:
                self.read(reader, path)
            except sources.SourceError:
                pass
        if not sent:
            return ''
        argv, script = sent[-1]
        done = subprocess.run(argv, input=script, capture_output=True, text=True,
                              env={**os.environ, 'PGOPTIONS': options, 'PGSERVICE': 'fixture'})
        return done.stderr.strip()

    def test_each_reader_reads_the_session_it_names(self):
        with patch.dict(os.environ, {'PGSERVICEFILE': str(self.root / 'pg_service.conf')}):
            for setting in ('on', 'off'):
                options = f'-c standard_conforming_strings={setting}'
                for reader, injected in INJECTED.items():
                    for path in (QUOTED, injected):
                        with self.subTest(reader=reader, standard_conforming_strings=setting, path=path), \
                                patch.dict(os.environ, {'PGOPTIONS': options}):
                            try:
                                got = self.read(reader, path)
                            except subprocess.CalledProcessError as error:
                                self.fail(f'{reader} could not read {path!r}: {error.stderr.strip()}')
                            except (sources.SourceError, ValueError) as error:
                                self.fail(f'{reader} could not read {path!r}: {error}; the server said: '
                                          f'{self.server_error(reader, path, options)}')
                            if got == journal(OTHER):
                                self.fail(f'{reader} read the other session for {path!r}: '
                                          'the rest of the path ran as SQL')
                            self.assertEqual(got, journal(path))


if __name__ == '__main__':
    unittest.main()
