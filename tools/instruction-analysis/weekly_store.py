"""Immutable, private weekly inputs, checkpoints and publications."""

import json
import os
import re
import subprocess
from hashlib import sha256
from pathlib import Path
from tempfile import NamedTemporaryFile

from sources import SourceError

_NAME = re.compile(r'[A-Za-z0-9_][A-Za-z0-9_.-]*(?:/[A-Za-z0-9_][A-Za-z0-9_.-]*)*\Z')


def encode(value):
    return (json.dumps(value, sort_keys=True, ensure_ascii=False, allow_nan=False) + '\n').encode()


def digest(data):
    return sha256(data).hexdigest()


class Store:
    def __init__(self, root):
        self.root = str(root).rstrip('/')
        self.cloud = self.root.startswith('gs://')
        if self.cloud and not _NAME.fullmatch(self.root[5:]):
            raise ValueError('invalid protected Cloud Storage prefix')
        if not self.root:
            raise ValueError('empty weekly store prefix')

    def location(self, name):
        if not _NAME.fullmatch(name):
            raise ValueError('invalid weekly object name')
        return self.root + '/' + name

    def read(self, name):
        uri = self.location(name)
        if not self.cloud:
            try:
                return Path(uri).read_bytes()
            except FileNotFoundError:
                return None
        proc = subprocess.run(['gcloud', 'storage', 'cat', uri], capture_output=True, timeout=120, check=False)
        if proc.returncode == 0:
            return proc.stdout
        if proc.returncode == 1 and not proc.stdout:
            error = proc.stderr.strip()
            if error == b'ERROR: (gcloud.storage.cat) One or more URLs matched no objects.':
                return None
            if error.splitlines() == [
                b'ERROR: (gcloud.storage.cat) The following URLs matched no objects or files:',
                uri.encode(),
            ]:
                return None
        raise SourceError('read of protected weekly object failed')

    def create(self, name, data):
        uri = self.location(name)
        if self.cloud:
            proc = subprocess.run(['gcloud', 'storage', 'cp', '--if-generation-match=0', '-', uri],
                                  input=data, capture_output=True, timeout=300, check=False)
            if proc.returncode == 0:
                return True
            if self.read(name) is not None:
                return False
            raise SourceError('conditional create of protected weekly object failed')
        path = Path(uri)
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        with NamedTemporaryFile(dir=path.parent) as tmp:
            tmp.write(data)
            tmp.flush()
            os.fsync(tmp.fileno())
            try:
                os.link(tmp.name, path)
            except FileExistsError:
                return False
        return True

    def seal(self, name, data):
        """Create immutable data or compare it to the exact already sealed bytes."""
        self.create(name, data)
        if self.read(name) != data:
            raise SourceError(f'weekly object changed: {name}')
        return digest(data)


def read_pinned(location, expected):
    root, _, name = str(location).rpartition('/')
    data = Store(root or '.').read(name)
    if data is None or digest(data) != expected:
        raise SourceError('weekly input did not match its pinned digest')
    return json.loads(data)
