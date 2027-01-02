import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest


CAPTURE = Path(__file__).resolve().with_name('capture.py')
PACKAGE = 'internal/dispatch/api/tests'

LOCAL_LAUNCH = '''
from pathlib import Path
import runpy
import sys

output, *args = sys.argv[1:]
archive = Path('/work/out/receipts.tar.gz')
original_open = Path.open

def open_archive(path, *args, **kwargs):
    return original_open(Path(output) if path == archive else path, *args, **kwargs)

Path.open = open_archive
sys.argv = args
runpy.run_path(args[0], run_name='__main__')
'''

FIXTURE = r'''package tests

import (
    "os"
    "testing"
)

func TestPinned(t *testing.T) {}

func TestWriteOverrides(t *testing.T) {
    if err := os.WriteFile("receipt_override_test.go", []byte("package tests\nimport \"testing\"\nfunc TestIgnoredOverride(t *testing.T) {}\n"), 0600); err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile("receipt_untracked_test.go", []byte("package tests\nimport \"testing\"\nfunc TestUntrackedOverride(t *testing.T) {}\n"), 0600); err != nil {
        t.Fatal(err)
    }
}
'''


class CaptureTests(unittest.TestCase):
    def test_each_invocation_uses_pinned_sources(self):
        self.capture('go.mod', 'github.com/cybermonklabs/legion', 'github.com/cybermonklabs/legion/packages/envoy/' + PACKAGE)

    def test_a_source_with_envoys_own_module_is_captured_too(self):
        self.capture('packages/envoy/go.mod', 'github.com/sjawhar/envoy', 'github.com/sjawhar/envoy/' + PACKAGE)

    def capture(self, go_mod, module_path, import_path):
        with tempfile.TemporaryDirectory(prefix='receipt-fixture-') as tmp:
            scratch = Path(tmp)
            root = scratch / 'source'
            package = root / 'packages/envoy' / PACKAGE
            package.mkdir(parents=True)
            ignored = package / 'receipt_override_test.go'
            (root / '.gitignore').write_text('/' + ignored.relative_to(root).as_posix() + '\n')
            (root / go_mod).write_text(f'module {module_path}\n\ngo 1.25.0\n')
            (package / 'pinned_test.go').write_text(FIXTURE)

            def git(*args):
                return subprocess.check_output(['git', *args], cwd=root, text=True).strip()

            git('init', '--quiet')
            git('add', '.')
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.org',
                '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null',
                'commit', '--quiet', '-m', 'Pinned source')
            source, tree = git('rev-parse', 'HEAD', 'HEAD^{tree}').splitlines()
            git('check-ignore', '--quiet', str(ignored))
            self.assertEqual(git('status', '--porcelain', '--ignored'), '')

            selected = '^(TestPinned|TestIgnoredOverride|TestUntrackedOverride)$'
            requests = [dict(name=name, package='./' + PACKAGE, run=selector) for name, selector in (
                ('clean', selected), ('write-overrides', '^TestWriteOverrides$'), ('after-write', selected),
            )]
            encoded = base64.b64encode(json.dumps(requests).encode()).decode()
            archive_path = scratch / 'receipts.tar.gz'
            env = {**os.environ, 'TMPDIR': tmp, 'RUNNER_TEMP': tmp, 'GOWORK': 'off', 'CGO_ENABLED': '0'}
            capture = subprocess.run([sys.executable, '-I', '-c', LOCAL_LAUNCH, str(archive_path),
                                      str(CAPTURE), source, tree, encoded], cwd=root, env=env,
                                     capture_output=True, text=True)
            self.assertEqual(capture.returncode, 0, capture.stdout + capture.stderr)
            manifest = scratch / 'legion-remote-test-manifest.sha256'
            self.assertEqual(manifest.read_text().strip(), hashlib.sha256(archive_path.read_bytes()).hexdigest())
            self.assertEqual(git('rev-parse', 'HEAD', 'HEAD^{tree}').splitlines(), [source, tree])
            self.assertEqual(git('status', '--porcelain', '--untracked-files=no'), '')
            with tarfile.open(archive_path) as archive:
                for name, test in [('clean', 'TestPinned'), ('write-overrides', 'TestWriteOverrides'),
                                   ('after-write', 'TestPinned')]:
                    with self.subTest(invocation=name):
                        with archive.extractfile(f'out/{name}.runner.json') as stream:
                            receipt = json.load(stream)
                        self.assertEqual((receipt['source'], receipt['tree'], receipt['exit']), (source, tree, 0))
                        self.assertEqual(receipt['stdout_member'], f'out/{name}.jsonl')
                        with archive.extractfile(receipt['stdout_member']) as stream:
                            stdout = stream.read()
                        self.assertEqual(receipt['stdout_sha256'], hashlib.sha256(stdout).hexdigest())
                        events = [json.loads(line) for line in stdout.splitlines()]
                        terminals = [event['Test'] for event in events if event['Action'] == 'pass' and 'Test' in event]
                        self.assertEqual(terminals, [test])
                        self.assertEqual(receipt['selected_tests'], [{'package': import_path, 'test': test}])
