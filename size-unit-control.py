#!/usr/bin/env python3
import importlib.util
import pathlib
import subprocess
import sys

root = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location('size_check', root / 'size-check.py')
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
errors = []
try:
    module.passage(b'example\n', 'example', mode='udpate')
except module.Unknown:
    print('PASS: unsupported selector is UNKNOWN')
else:
    errors.append('unsupported selector was accepted')
run = subprocess.run([sys.executable, str(root / 'size-check.py'), '--repo', str(root), '--base', '8d2eb3826612', '--head', '8d2eb3826612', '--passages', ''], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
if run.returncode == 2 and 'UNKNOWN' in run.stdout:
    print('PASS: no selected passages is UNKNOWN')
else:
    errors.append(f'empty selection returned {run.returncode}, not UNKNOWN')
if errors:
    print('\n'.join(errors))
    sys.exit(1)
