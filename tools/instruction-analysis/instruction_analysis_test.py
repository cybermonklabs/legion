import json
from pathlib import Path
import subprocess
import sys
import unittest

ROOT = Path(__file__).parent


class CommandTest(unittest.TestCase):
    def test_each_command_has_its_own_help(self):
        commands = json.loads((ROOT / 'testdata' / 'commands.json').read_text())
        for command in commands:
            with self.subTest(command=command):
                result = subprocess.run(
                    [sys.executable, str(ROOT / 'instruction_analysis.py'), command, '--help'],
                    capture_output=True, text=True,
                )
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f'instruction_analysis.py {command}', result.stdout)
