#!/usr/bin/env python3
"""Fetches the native Claude Code builds the crash-recovery rows run, from the npm registry's
@anthropic-ai/claude-code-linux-x64 package, checks each tarball against the registry's integrity
value and each binary against its pinned SHA-256, and writes <dir>/claude-<version>.

The pins are the coverage runs' releases (packages/daemon/internal/claudebridge/
coverage-versions.json), the only ones a restart replays a hand-over to."""
import base64
import hashlib
import io
import json
import os
import pathlib
import sys
import tarfile
import urllib.parse
import urllib.request

PINS = {
    '2.1.310': 'b73676430af12f97316a798b8371f81d640f90a58bdcb8f3ce56a835bb47df56',
    '2.1.311': '86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada',
}
PACKAGE = '@anthropic-ai/claude-code-linux-x64'


def fetch(out):
    for version, pin in PINS.items():
        url = 'https://registry.npmjs.org/' + urllib.parse.quote(PACKAGE, safe='') + '/' + version
        meta = json.load(urllib.request.urlopen(url, timeout=60))
        data = urllib.request.urlopen(meta['dist']['tarball'], timeout=600).read()
        algo, integrity = meta['dist']['integrity'].split('-', 1)
        if base64.b64encode(hashlib.new(algo, data).digest()).decode() != integrity:
            raise SystemExit(f'{PACKAGE}@{version}: the tarball does not match the registry integrity value')
        with tarfile.open(fileobj=io.BytesIO(data)) as archive:
            binary = archive.extractfile('package/claude').read()
        if hashlib.sha256(binary).hexdigest() != pin:
            raise SystemExit(f'{PACKAGE}@{version}: package/claude does not match its pinned SHA-256 {pin}')
        path = out / ('claude-' + version)
        path.write_bytes(binary)
        os.chmod(path, 0o755)
        print('claude', version, pin, flush=True)


if __name__ == '__main__':
    if len(sys.argv) != 2:
        raise SystemExit('usage: fetch-claude.py <dir>')
    fetch(pathlib.Path(sys.argv[1]))
