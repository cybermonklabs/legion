#!/usr/bin/env python3
# Fetches the native Claude Code builds the worker image and `.claude-code-pin` name, checks the
# registry's integrity and each binary's SHA-256, and writes <dir>/claude-<version>.
import base64, hashlib, io, json, os, pathlib, sys, tarfile, urllib.parse, urllib.request
PINS = {'2.1.310': 'b73676430af12f97316a798b8371f81d640f90a58bdcb8f3ce56a835bb47df56',
        '2.1.311': '86dc1fcc69498159eaf15f446613e847010f9036bfbbdffd4c49350be8489ada'}
out = pathlib.Path(sys.argv[1])
for version, pin in PINS.items():
    meta = json.load(urllib.request.urlopen('https://registry.npmjs.org/' + urllib.parse.quote('@anthropic-ai/claude-code-linux-x64', safe='') + '/' + version, timeout=60))
    data = urllib.request.urlopen(meta['dist']['tarball'], timeout=600).read()
    algo, integrity = meta['dist']['integrity'].split('-', 1)
    assert base64.b64encode(hashlib.new(algo, data).digest()).decode() == integrity, version
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        binary = archive.extractfile('package/claude').read()
    assert hashlib.sha256(binary).hexdigest() == pin, version
    path = out / ('claude-' + version)
    path.write_bytes(binary)
    os.chmod(path, 0o755)
    print('claude', version, pin)
