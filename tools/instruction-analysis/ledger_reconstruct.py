"""Recover candidate file text without asserting that it reached a model."""

from collections import Counter
from functools import lru_cache
from pathlib import PurePosixPath
import re

from ledger import GitHistory, artifact_digest, digest, entry_key, split_passages
from sources import SourceError, utc, read_rows, redact_credentials, write_json, write_rows

COMMIT = re.compile(r'(?:[0-9a-f]{40}|[0-9a-f]{64})\Z')
ROLE_ROOT = PurePosixPath('packages/daemon/internal/prompts/roles')
REPO_DOCS = ('AGENTS.md', 'ARCHITECTURE.md')


def _origin(mapping):
    return mapping['origin'].rstrip('/').removesuffix('.git')


def _safe_relative(path):
    return not path.is_absolute() and '..' not in path.parts and not any(
        part.lower().lstrip('.') == 'dotfiles' for part in path.parts)


class Repositories:
    def __init__(self, mappings):
        # Check each configured origin against the actual Git checkout and deny
        # dotfiles before any history read. No Git is consulted for an unmapped cwd.
        self.history = GitHistory(mappings)
        by_prefix = {mapping['source_prefix'].rstrip('/') + '/': mapping for mapping in mappings}
        self.mappings = [(prefix, root, _origin(by_prefix[prefix]),
                          by_prefix[prefix].get('ref', 'refs/remotes/origin/main'))
                         for prefix, root in self.history.mappings]
        self.by_origin = {origin: root for _, root, origin, _ in self.mappings}

    @lru_cache(maxsize=2048)
    def as_of(self, root, ref, timestamp):
        if not isinstance(ref, str) or not ref.startswith('refs/'):
            return None
        result = self.history._git(root, 'rev-list', '--first-parent', '-1',
                                   f'--before={timestamp}', ref, '--').strip()
        return result if COMMIT.fullmatch(result) else None

    @lru_cache(maxsize=256)
    def blob(self, root, commit, rel):
        listing = self.history._git(root, '--literal-pathspecs', 'ls-tree', commit, '--', rel)
        if not listing.startswith(('100644 blob ', '100755 blob ')):
            return None
        text = self.history._git(root, 'show', f'{commit}:{rel}')
        if not text or '[redacted ' in text or redact_credentials(text) != text:
            return None
        return text

    def repository_docs(self, cwd, ts):
        if not isinstance(cwd, str) or not cwd.startswith('/') or any(
                part.lower().lstrip('.') == 'dotfiles' for part in PurePosixPath(cwd).parts):
            return
        for prefix, root, origin, ref in self.mappings:
            directory = cwd.rstrip('/') + '/'
            if not directory.startswith(prefix):
                continue
            relative = PurePosixPath(directory.removeprefix(prefix))
            if not _safe_relative(relative):
                return
            if not (commit := self.as_of(root, ref, utc(ts))):
                return
            for part in (*reversed(relative.parents), relative):
                for name in REPO_DOCS:
                    path = (part / name).as_posix()
                    if text := self.blob(root, commit, path):
                        yield origin, commit, path, text, 'repository-as-of-session-start'
            return

    def role_docs(self, pin):
        origin = _origin(pin)
        commit = pin['git_commit']
        if origin not in self.by_origin or not isinstance(commit, str) or not COMMIT.fullmatch(commit):
            return
        root = self.by_origin[origin]
        paths = pin.get('files')
        if paths is None and isinstance(pin.get('role'), str) and re.fullmatch(r'[a-z][a-z0-9-]*', pin['role']):
            paths = [(ROLE_ROOT / (pin['role'] + '.md')).as_posix()]
        if not isinstance(paths, list):
            return
        for item in sorted(set(paths)):
            path = PurePosixPath(item)
            if not _safe_relative(path) or not path.is_relative_to(ROLE_ROOT) or path.suffix != '.md':
                raise SourceError('Role pin names a file outside the recorded daemon role tree')
            if text := self.blob(root, commit, path.as_posix()):
                yield origin, commit, path.as_posix(), text, pin['source']


def reconstruct(baselines, mappings, pins=(), *, counts=None):
    if counts is None:
        counts = Counter()
    repositories = Repositories(list(mappings))
    pin_index = {}
    for pin in pins:
        key = entry_key(pin)
        if key in pin_index and pin != pin_index[key]:
            raise SourceError('Conflicting role pins for one session file')
        pin_index[key] = pin
    seen_sessions = set()
    for session in baselines:
        key = entry_key(session)
        if key in seen_sessions:
            raise SourceError('Duplicate reconstruction session file')
        seen_sessions.add(key)
        counts['sessions'] += 1
        docs = list(repositories.repository_docs(session.get('cwd'), session['started_at'])) if session.get('started_at') else []
        roles = list(repositories.role_docs(pin_index[key])) if key in pin_index else []
        counts['repository_sessions'] += bool(docs)
        counts['pinned_role_sessions'] += bool(roles)
        counts['unmatched_sessions'] += not (docs or roles)
        seen_passages = set()
        for origin, commit, rel, text, source in (*docs, *roles):
            file = origin + '/' + rel
            version = digest(text)
            for _, body in split_passages(text):
                content_hash = digest(body)
                passage_id = digest(file + '\0' + content_hash)
                if passage_id in seen_passages:
                    continue
                seen_passages.add(passage_id)
                counts['candidates'] += 1
                yield dict(host=key[0], session_id=key[1], raw_file=key[2], passage_id=passage_id,
                           file=file, version=version, content_hash=content_hash, text=body,
                           git_commit=commit, source=source, evidence='reconstructed')


def run(args):
    counts = Counter()
    args.out_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    artifact = args.out_dir / 'reconstruction.jsonl'
    rows = reconstruct(read_rows(args.session_baselines), read_rows(args.git_mappings),
                       read_rows(args.role_pins) if args.role_pins else (), counts=counts)
    write_rows(artifact, rows)
    if not counts['sessions']:
        raise SourceError('No baseline session files were available to reconstruct')
    receipt = dict(counts, evidence='reconstructed, never confirmed loaded', artifact=artifact_digest(artifact))
    write_json(args.out_dir / 'reconstruction-receipt.json', receipt)
    return receipt
