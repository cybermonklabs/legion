#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import subprocess
import sys

root = Path.cwd()
package = root / 'packages/claude-envoy'
parser = package / 'src/transcript-sources.ts'
source = parser.read_text()
fixed = '''    const starts = lines
      .filter((line) => line !== "")
      .map((line) => StartSchema.parse(JSON.parse(line)))
      .reverse()'''
old = '    const starts = lines.map((line) => StartSchema.parse(JSON.parse(line))).reverse()'
if source.count(fixed) != 1:
    raise RuntimeError('The tested reader does not contain exactly one padding rule')
out = root / 'reader-padding-evidence'
subprocess.run(['/work/bin/rt-npm-cache', 'bun', 'install', '--frozen-lockfile', '--ignore-scripts'], check=True)
out.mkdir()
command = ['bun', 'test', '--timeout=60000', '--preload', '@legion/test-fixtures/row-deadline', 'tests/transcript-sources.test.ts', '-t', 'a source list keeps its known sessions through two keeper takeovers|a kept list that is empty or cannot be read|a list that a pod.s launcher marked|a list whose last line was cut off']

def run(name):
    result = subprocess.run(command, cwd=package, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    (out / (name + '.log')).write_text(result.stdout)
    print(name, 'exit', result.returncode, flush=True)
    for line in result.stdout.splitlines():
        if re.search(r'\(pass\)|\(fail\)| pass| fail|error:|Expected:|Received:', line):
            print(line, flush=True)
    return result

try:
    parser.write_text(source.replace(fixed, old))
    red = run('without-empty-line-rule')
    red_cases = [line for line in red.stdout.splitlines() if '(fail)' in line]
    if red.returncode == 0 or len(red_cases) != 2 or not all('two keeper takeovers' in line for line in red_cases):
        raise RuntimeError('Negative control did not fail exactly both takeover source-list cases')
    parser.write_text(source)
    green = run('with-empty-line-rule')
    if green.returncode != 0 or '(fail)' in green.stdout:
        raise RuntimeError('The reader regression did not pass')
    print('Reader padding verified: both takeover variants fail without the rule; none/named/incomplete/cut-off/empty-only cases pass with it.', flush=True)
finally:
    parser.write_text(source)
