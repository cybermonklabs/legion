"""Build a per-turn record of observed instruction passages."""

from collections import Counter
from contextlib import ExitStack, nullcontext
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
from functools import lru_cache
from itertools import chain
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
from http.client import HTTPException
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit, urlunsplit
from urllib.request import ProxyHandler, Request, build_opener

from sources import (NoRedirect, SourceError, incomplete_instruction_text, instant,
                     read_rows, redact_credentials, write_json)

LOADED = 'loaded'
ABSENT = 'not_loaded'
UNKNOWN = 'unknown'
PROMPT_DEFAULT = '@prompt'
SKILL_DEFAULT = '@skill'
# A turn number counts the provider calls of the session's journal, on every host.
# The transcript store keeps fewer assistant lines than the journal, so its count is
# not the same number; a session read only from the store gets no numbered rows.
JOURNAL_SOURCES = frozenset({'local-journal', 'legion-postgres'})
PASSAGE_WRITER_PATH = '/v2/passages-write/'
HEADING = re.compile(r'^ {0,3}(#{1,6})\s+(.+?)\s*#*\s*$')
BULLET = re.compile(r'^\s*(?:[-+*]|\d+[.)])\s+\S')
FENCE = re.compile(r'^\s*(`{3,}|~{3,})(.*)$')
SOURCE_WRAPPER = re.compile(
    r'(?ms)^[ \t]*<file[ \t]+path=(?:"([^"\n]+)"|\'([^\'\n]+)\')[ \t]*>[ \t]*\r?\n(.*?)^[ \t]*</file>[ \t]*\r?$'
    r'|^[ \t]*<(memories|skills)>[ \t]*\r?\n(.*?)^[ \t]*</\4>[ \t]*\r?$'
)


def digest(text):
    return hashlib.sha256(text.encode('utf-8')).hexdigest()


def prompt_documents(blocks):
    """Keep the journal's embedded file boundaries, not the current filesystem."""
    out = []
    for index, block in enumerate(blocks):
        generic = f'system-prompt:block-{index}'
        cursor = 0
        for match in SOURCE_WRAPPER.finditer(block):
            if fragment := block[cursor:match.start()].strip('\n'):
                out.append((generic, fragment))
            if file := match[1] or match[2]:
                out.append((file, match[3]))
            elif match[4] == 'memories':
                out.append((f'memory:block-{index}', match[5]))
            else:
                out.append((f'skill-descriptions:block-{index}', match[5]))
            cursor = match.end()
        if cursor == 0:
            if block.strip():
                out.append((generic, block))
        elif fragment := block[cursor:].strip('\n'):
            out.append((generic, fragment))
    return out


def split_passages(text):
    """Yield a heading/bullet position and its body; never split inside a fence."""
    trail = []
    previous = []
    ordinal = 0
    fence = None
    for raw_line in text.splitlines(keepends=True):
        line = raw_line.rstrip('\r\n')
        if fence is not None:
            previous.append(raw_line)
            if (mark := FENCE.match(line)) and mark[1][0] == fence[0] and len(mark[1]) >= len(fence) and not mark[2].strip():
                fence = None
            continue
        if mark := FENCE.match(line):
            fence = mark[1]
            previous.append(raw_line)
            continue
        heading = HEADING.match(line)
        if heading or BULLET.match(line):
            if body := ''.join(previous).strip('\r\n'):
                yield (tuple(head for _, head in trail), ordinal), body
                ordinal += 1
            previous = []
            if heading:
                level = len(heading[1])
                while trail and trail[-1][0] >= level:
                    trail.pop()
                trail.append((level, heading[2]))
                ordinal = 0
        previous.append(raw_line)
    if body := ''.join(previous).strip('\r\n'):
        yield (tuple(head for _, head in trail), ordinal), body


class GitHistory:
    """Annotate exact recorded file versions; never infer exposure from a checkout."""

    def __init__(self, mappings):
        self.mappings = []
        origins = {}
        for item in mappings:
            expected = item['origin'].rstrip('/').removesuffix('.git')
            root = Path(item['checkout']).resolve()
            if any(part.lower().lstrip('.') == 'dotfiles' for part in root.parts) or (
                    expected.rsplit('/', 1)[-1].lower().lstrip('.') == 'dotfiles'):
                raise SourceError('Do not use dotfiles Git history for passage versions')
            if root not in origins:
                origins[root] = self._git(root, 'remote', 'get-url', 'origin').strip().rstrip('/').removesuffix('.git')
            if origins[root] != expected:
                raise SourceError('Git annotation checkout does not match the configured origin')
            self.mappings.append((item['source_prefix'].rstrip('/') + '/', root))
        self.mappings.sort(key=lambda m: len(m[0]), reverse=True)

    @staticmethod
    def _git(root, *args):
        process = subprocess.run(['git', '-C', root, *args], capture_output=True, check=False,
                                 env={**os.environ, 'GIT_NO_LAZY_FETCH': '1', 'GIT_TERMINAL_PROMPT': '0'})
        return process.stdout.decode('utf-8', errors='replace') if process.returncode == 0 else ''

    def versions(self, file):
        if any(part.lower().lstrip('.') == 'dotfiles' for part in file.split('/')):
            return {}
        for prefix, root in self.mappings:
            if not file.startswith(prefix):
                continue
            rel = file.removeprefix(prefix)
            if not rel or '..' in Path(rel).parts:
                return {}
            return self._versions(root, rel)
        return {}

    @lru_cache(maxsize=256)
    def _versions(self, root, rel):
        versions = {}
        history = self._git(root, '--literal-pathspecs', 'log', '--format=%H %cI', '--', rel)
        for line in reversed(history.splitlines()):
            commit, ts = line.split(maxsplit=1)
            if text := self._git(root, 'show', f'{commit}:{rel}'):
                versions.setdefault(digest(text), []).append((ts, commit))
        return versions

    def match(self, file, version, first_observed):
        candidates = self.versions(file).get(version, ())
        observed = instant(first_observed)
        eligible = [(instant(ts), commit, ts) for ts, commit in candidates if instant(ts) <= observed]
        if not eligible:
            return None, None
        _, commit, ts = max(eligible)
        return commit, ts


def entry_key(row):
    return row['host'], row['session_id'], row['raw_file']


def turn_key(row):
    return (*entry_key(row), row['raw_line'])


def usable_blocks(blocks):
    return (isinstance(blocks, (list, tuple)) and bool(blocks)
            and all(isinstance(text, str) and not incomplete_instruction_text(text)
                    and redact_credentials(text) == text for text in blocks))


class DigestIndex(dict):
    """Index observed base-prompt text; never choose between conflicting donors."""

    def add(self, value, blocks):
        if not isinstance(value, str) or not value or not usable_blocks(blocks):
            return
        actual = tuple(blocks)
        if self.setdefault(value, actual) != actual:
            self[value] = None

    def resolve(self, value, local):
        if (value in self and self[value] is None) or (value in local and local[value] is None):
            return None, None
        recorded, borrowed = local.get(value), self.get(value)
        if recorded is not None:
            return (recorded, 'recorded') if borrowed is None or recorded == borrowed else (None, None)
        return borrowed, 'digest-match'


@dataclass(frozen=True, slots=True)
class Origin:
    scope: str
    version: str
    slot: str
    observed_at: str
    evidence: str
    git_commit: str | None
    git_commit_at: str | None = None


class Catalog:
    def __init__(self, history):
        self.entries = {}
        self.history = history

    @lru_cache(maxsize=64)
    def _document(self, file, text):
        version = digest(text)
        return version, tuple((digest(file + '\0' + digest(body)), digest(body),
                               digest(file + '\0' + json.dumps(slot)), body)
                              for slot, body in split_passages(text))

    def observe(self, file, text, scope, ts, evidence='recorded'):
        if not ts:
            return ()
        safe_file, safe_text = redact_credentials(file), redact_credentials(text)
        if safe_file != file or safe_text != text or incomplete_instruction_text(text):
            return ()
        version, records = self._document(file, text)
        commit, edited_at = self.history.match(file, version, ts) if self.history else (None, None)
        observed = []
        for key, checksum, slot, body in records:
            item = self.entries.get(key)
            if item is not None and item['slot'] != slot:
                item['slot'] = None
            combined_scope = scope if item is None or item['scope'] == scope else 'both'
            if item is not None:
                item['scope'] = combined_scope
            if item is None or ts < item['first_observed']:
                self.entries[key] = dict(passage_id=key, file=file, content_hash=checksum,
                                         scope=combined_scope, slot=slot if item is None else item['slot'],
                                         text=body, version=version, first_observed=ts,
                                         git_commit=commit, git_observed_at=edited_at)
            observed.append((key, Origin(scope, version, slot, ts, evidence, commit, edited_at)))
        return observed

    def prompt(self, blocks, ts, evidence='recorded'):
        documents = prompt_documents(blocks)
        active = []
        known = bool(documents)
        for file, text in documents:
            records = self.observe(file, text, 'prompt', ts, evidence)
            if not records and text.strip():
                known = False
            active.extend(records)
        return active, known


def replay(session, catalog, overrides, donors, select_turn):
    """A missing source does not prove what was absent from a provider request."""
    base = None
    snapshots = DigestIndex()
    prompt_since_turn = False
    skills = ()
    gaps = ()
    branch_states = {}
    patched_skill_lines = set()
    last_entry = None
    turns = 0
    complete = session['complete']
    for event in session['events']:
        line = event['line']
        kind = event['kind']
        raw_ts = event.get('ts')
        at = instant(raw_ts) if raw_ts and kind != 'link' else None
        ts = at.isoformat().replace('+00:00', 'Z') if at is not None else None
        if eid := event.get('entry_id'):
            parent = event.get('parent_id')
            if parent != last_entry and 'parent_id' in event:
                base, prompt_since_turn, skills, gaps = branch_states.get(
                    parent, (None, False, (), (line,) if parent else ()))
            last_entry = eid
        if kind == 'prompt':
            base = catalog.prompt(event['blocks'], ts)
            snapshots.add(event.get('digest'), event['blocks'])
            prompt_since_turn = True
        elif kind == 'digest':
            blocks, evidence = donors.resolve(event['digest'], snapshots)
            base = catalog.prompt(blocks, ts, evidence) if blocks else None
            prompt_since_turn = True
        elif kind == 'prompt_gap':
            base = None
            prompt_since_turn = False
        elif kind == 'history_gap':
            branch_states.clear()
            base, prompt_since_turn, skills, gaps = None, False, (), (line,)
            last_entry = None
        elif kind == 'skill':
            records = catalog.observe(event['file'], event['text'], 'skill', ts)
            if records:
                skills = (*skills, (line, records))
            else:
                gaps = (*gaps, line)
        elif kind == 'skill_patch':
            patched_skill_lines.add(event['target_line'])
        elif kind == 'skill_gap':
            gaps = (*gaps, line)
        elif kind == 'reset':
            skills, gaps = (), ()
        elif kind == 'compaction':
            if (kept := event.get('first_kept_line')) is None:
                skills, gaps = (), (line,)
            else:
                summary = event.get('retained_instruction_text')
                dropped_skills = tuple(item for item in skills if item[0] < kept)
                dropped = tuple(record for _, records in dropped_skills for record in records)
                retained = tuple(record for record in dropped
                                 if catalog.entries[record[0]]['text'] in summary) if summary else ()
                skills = tuple((at, records) for at, records in skills if at >= kept)
                if retained:
                    skills = (*skills, (line, retained))
                gap_in_summary = summary != '' and (
                    any(at < kept for at in gaps) or any(at < kept and at in patched_skill_lines
                                                        for at, _ in dropped_skills))
                gaps = tuple(at for at in gaps if at >= kept)
                if gap_in_summary or (summary is None and dropped):
                    gaps = (*gaps, line)
        elif kind == 'turn':
            turns += 1
            if select_turn(line, at):
                if override := overrides.get((*entry_key(session), line)):
                    prompt = catalog.prompt(override['blocks'], ts)
                elif event.get('experiment_unresolved'):
                    prompt = None
                else:
                    prompt = base if complete or prompt_since_turn else None
                prompt_active, exact_prompt = prompt if prompt is not None else ((), False)
                skill_active = [(key, origin) for at, records in skills if at not in patched_skill_lines
                                for key, origin in records]
                skill_gap = gaps or any(at in patched_skill_lines for at, _ in skills)
                observed = {}
                for key, origin in chain(prompt_active, skill_active):
                    observed.setdefault(key, set()).add(origin)
                turn = dict(host=session['host'], session_id=session['session_id'],
                            raw_file=session['raw_file'], raw_line=line, turn=turns,
                            source=session['source'], ts=ts, baseline=session.get('baseline', {}),
                            prompt_text_observed=bool(prompt_active), skill_text_observed=bool(skill_active),
                            prompt_default=ABSENT if complete and exact_prompt else UNKNOWN,
                            skill_default=ABSENT if complete and exact_prompt and not skill_gap else UNKNOWN)
                yield turn, observed
            prompt_since_turn = False
            if not complete:
                skills, gaps = (), ()
        if event.get('entry_id'):
            branch_states[event['entry_id']] = (base, prompt_since_turn, skills, gaps)


def _merge_recorded_prompts(session, observations):
    if not observations:
        return session
    base_kinds = {'link', 'prompt', 'digest', 'prompt_gap'}
    events = list(session['events'])
    positions = {event['line']: index for index, event in enumerate(events)
                 if event['kind'] != 'skill_patch'}
    for row in observations:
        index = positions.get(row['line'])
        if index is None:
            positions[row['line']] = len(events)
            events.append(row)
            continue
        old = events[index]
        if (old['kind'] not in base_kinds
                or old.get('entry_id') and old['entry_id'] != row.get('entry_id')
                or old['kind'] == 'prompt' and row['kind'] != 'prompt'
                or old['kind'] == 'prompt_gap'):
            continue
        events[index] = row
    return {**session, 'events': sorted(events, key=lambda event: event['line'])}


def artifact_digest(path):
    with path.open('rb') as stream:
        return _stream_digest(stream)


def _stream_digest(stream):
    return {'bytes': os.fstat(stream.fileno()).st_size,
            'sha256': hashlib.file_digest(stream, 'sha256').hexdigest()}


def _artifact_path(root, name, compression):
    if compression not in (None, 'gzip'):
        raise SourceError('Unsupported ledger artifact compression')
    return root / (name + '.gz' if compression == 'gzip' else name)


def _artifact_writer(root, name, compress):
    path = _artifact_path(root, name, 'gzip' if compress else None)
    return (gzip.open(path, 'xt', encoding='utf-8', compresslevel=1) if compress
            else path.open('x', encoding='utf-8'))


def _read_json_lines(path):
    if path.suffix != '.gz':
        yield from read_rows(path)
    else:
        with gzip.open(path, 'rt', encoding='utf-8') as stream:
            for line in stream:
                if line.strip():
                    yield json.loads(line)


def read_artifact_rows(root, name, receipt):
    compression = receipt['files'][name].get('compression')
    yield from _read_json_lines(_artifact_path(root, name, compression))


def _receipt_files(root):
    receipt = json.loads((root / 'receipt.json').read_text(encoding='utf-8'))
    if not isinstance(receipt.get('files'), dict):
        raise SourceError('Ledger receipt has no artifact inventory')
    return receipt


def verify_artifacts(root, names):
    receipt = _receipt_files(root)
    for name in names:
        expected = receipt['files'].get(name)
        if not isinstance(expected, dict):
            raise SourceError(f'Ledger completion receipt has no entry for {name}')
        codec = expected.get('compression')
        actual = artifact_digest(_artifact_path(root, name, codec))
        if codec:
            actual['compression'] = codec
        if expected != actual:
            raise SourceError(f'Ledger artifact does not match its completion receipt: {name}')
    return receipt


def build_ledger(sessions, out_dir, *, start, end, exposures=(), git_history=None,
                 wanted_turns=None, digest_donors=(), recorded_prompts=(), expected_hosts=(),
                 compress=False):
    start, end = instant(start), instant(end)
    if start >= end:
        raise ValueError('Ledger window must have positive duration')
    donors = DigestIndex()
    for row in digest_donors:
        if row.get('conflict') is True and isinstance(row.get('digest'), str):
            donors[row['digest']] = None
        else:
            donors.add(row.get('digest'), row.get('blocks'))
    local = {}
    for row in recorded_prompts:
        if row['kind'] not in {'prompt', 'digest'} or type(row.get('line')) is not int or row['line'] <= 0:
            raise SourceError('Recorded prompt export contains an invalid event')
        if row['kind'] == 'prompt':
            if not usable_blocks(row.get('blocks')):
                raise SourceError('Recorded prompt export has incomplete blocks')
            donors.add(row.get('digest'), row['blocks'])
        local.setdefault(entry_key(row), []).append(row)
    out_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    catalog = Catalog(git_history)
    overrides = {}
    for row in exposures:
        key = turn_key(row)
        blocks = row.get('blocks')
        if key in overrides or not isinstance(blocks, list) or not blocks or not all(isinstance(t, str) for t in blocks):
            raise SourceError('Exposure records must name one turn and supply its delivered blocks')
        overrides[key] = row
    written_at = datetime.now(timezone.utc).isoformat(sep=' ', timespec='milliseconds')[:23]
    stats = Counter()
    sources = Counter()
    hosts = Counter()
    gaps = {scope: Counter() for scope in ('store_gaps', 'raw_gaps', 'store_error', 'raw_error')}
    unread_reasons = Counter()
    keys = set()
    seen_exposures = set()
    used_passages = set()
    with (_artifact_writer(out_dir, 'turns.jsonl', compress) as turns_out,
          _artifact_writer(out_dir, 'passages.jsonl', compress) as passages_out,
          _artifact_writer(out_dir, 'observations.jsonl', compress) as observations_out):
        for session in sessions:
            identity = entry_key(session)[:2]
            if identity in keys:
                raise SourceError('Several journals claim one host and session identifier')
            keys.add(identity)
            stats['sessions'] += 1
            hosts[session['host']] += 1
            sources[session['source']] += 1
            session_key = entry_key(session)
            recovered = local.pop(session_key, ())
            stats['sessions_with_local_prompt_export'] += bool(recovered)
            session = _merge_recorded_prompts(session, recovered)
            evidence = session.get('source_stats', {})
            for scope in ('store_gaps', 'raw_gaps'):
                gaps[scope].update(evidence.get(scope, ()))
            for scope in ('store_error', 'raw_error'):
                if evidence.get(scope):
                    gaps[scope][evidence[scope]] += 1
            output_turns = 0
            numbered = session['source'] in JOURNAL_SOURCES
            stats['sessions_without_journal'] += not numbered
            if not numbered:
                unread_reasons[evidence.get('raw_error') or 'no reason recorded'] += 1

            def select_turn(line, at):
                return (at is not None and start <= at < end
                        and (wanted_turns is None or (*session_key, line) in wanted_turns))

            for turn, loaded in replay(session, catalog, overrides, donors, select_turn) if numbered else ():
                if turn_key(turn) in overrides:
                    seen_exposures.add(turn_key(turn))
                turns_out.write(json.dumps(dict(turn, written_at=written_at), ensure_ascii=False) + '\n')
                output_turns += 1
                stats['turns'] += 1
                stats['turns_with_loaded_text'] += bool(loaded)
                stats['turns_with_prompt_text'] += turn['prompt_text_observed']
                stats['turns_with_skill_text'] += turn['skill_text_observed']
                stats['turns_with_digest_match'] += any(origin.evidence == 'digest-match'
                                                       for origins in loaded.values() for origin in origins)
                stats['turns_with_unknown_prompt_absence'] += turn['prompt_default'] == UNKNOWN
                stats['turns_with_unknown_skill_absence'] += turn['skill_default'] == UNKNOWN
                row = {key: turn[key] for key in ('host', 'session_id', 'turn')}
                for key, state in ((PROMPT_DEFAULT, turn['prompt_default']), (SKILL_DEFAULT, turn['skill_default'])):
                    passages_out.write(json.dumps(dict(row, passage_id=key, file=None, git_commit=None,
                                                       content_hash=None, state=state, written_at=written_at)) + '\n')
                for key, origins in loaded.items():
                    item = catalog.entries[key]
                    used_passages.add(key)
                    commits = {origin.git_commit for origin in origins}
                    commit = next(iter(commits)) if len(commits) == 1 else None
                    data = dict(row, passage_id=key, file=item['file'], git_commit=commit,
                                content_hash=item['content_hash'], state=LOADED, written_at=written_at)
                    passages_out.write(json.dumps(data, ensure_ascii=False) + '\n')
                    by_origin = sorted(origins, key=lambda o: (o.scope, o.version, o.slot, o.observed_at,
                                                                o.evidence, o.git_commit or '', o.git_commit_at or ''))
                    observation = dict(row, passage_id=key, origins=[asdict(origin) for origin in by_origin])
                    observations_out.write(json.dumps(observation, ensure_ascii=False) + '\n')
                    stats['passage_rows_with_git_commit'] += commit is not None
                stats['passage_rows'] += 2 + len(loaded)
            stats['sessions_without_output_turns'] += not output_turns
    if not stats['sessions']:
        raise SourceError('No session inventory rows: ledger coverage is unknown')
    if not stats['turns']:
        unread = stats['sessions_without_journal']
        reasons = '; '.join(f'{reason} ({count})' for reason, count in sorted(unread_reasons.items()))
        if not unread:
            raise SourceError('No eligible assistant turns: ledger coverage is unknown')
        which = ('no session was read from its journal' if unread == stats['sessions'] else
                 f'{unread} of {stats["sessions"]} sessions were not read from their journal')
        raise SourceError(f'No eligible assistant turns: {which} ({reasons})')
    with _artifact_writer(out_dir, 'catalog.jsonl', compress) as catalog_out:
        for key, item in catalog.entries.items():
            if key in used_passages:
                catalog_out.write(json.dumps(item, ensure_ascii=False) + '\n')
    compression = 'gzip' if compress else None
    files = {}
    for name in ('turns.jsonl', 'passages.jsonl', 'catalog.jsonl', 'observations.jsonl'):
        files[name] = artifact_digest(_artifact_path(out_dir, name, compression))
        if compression:
            files[name]['compression'] = compression
    receipt = dict(stats, source_sessions=dict(sources),
                   host_sessions=dict(hosts), files=files,
                   requested_hosts=sorted(expected_hosts), hosts_without_sessions=sorted(set(expected_hosts) - hosts.keys()),
                   source_gaps={scope: dict(counts) for scope, counts in gaps.items()},
                   start=start.isoformat(), end=end.isoformat(), distinct_passages=len(used_passages),
                   turn_scope='all' if wanted_turns is None else 'episode assistant lines',
                   requested_turns=None if wanted_turns is None else len(wanted_turns),
                   digest_donors=sum(v is not None for v in donors.values()),
                   conflicting_digests=sum(v is None for v in donors.values()),
                   exposure_records=len(overrides),
                   exposure_unmatched=len(overrides.keys() - seen_exposures))
    write_json(out_dir / 'receipt.json', receipt)
    return receipt


# The columns of transcripts.passage_turns: where each numbered turn of a ledger is in its
# journal, so a passage row joins to the raw lines that episodes and screens use.
TURN_COLUMNS = ('host', 'session_id', 'turn', 'raw_file', 'raw_line', 'source', 'written_at')
# Builds made before the journal rule numbered some sessions by the store; their turn rows,
# which carry no write time, load with that build's passages' write time.
TURN_SOURCES = JOURNAL_SOURCES | {'transcript-store'}
WRITTEN_AT = re.compile(r'[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}\Z')


def _passage_writer(endpoint, token_file):
    url = urlsplit(endpoint)
    if (url.scheme != 'https' and not (url.scheme == 'http' and url.hostname in {'127.0.0.1', '::1', 'localhost'})) or (
            not url.hostname or url.username or url.password or url.query or url.fragment):
        raise SourceError('Passage writer URL must be HTTPS without credentials or query parameters')
    if url.path != PASSAGE_WRITER_PATH:
        raise SourceError(f'Passage writer URL must use {PASSAGE_WRITER_PATH}')
    token = Path(token_file).read_text(encoding='utf-8').strip()
    if not token or not token.isascii() or any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in token):
        raise SourceError('A projected transcript-store token is required')
    return url, token


def _check_artifact(path, logical_name, data):
    """Check that the open file is the artifact its completion receipt names, byte for byte."""
    if path.name.removesuffix('.gz') != logical_name:
        raise SourceError(f'Only {logical_name} or {logical_name}.gz can be sent to the passage writer')
    expected = _receipt_files(path.parent)['files'].get(logical_name)
    if not isinstance(expected, dict):
        raise SourceError(f'Ledger completion receipt has no entry for {logical_name}')
    compression = expected.get('compression')
    if _artifact_path(path.parent, logical_name, compression) != path:
        raise SourceError('Passage writer path is not the file named by the completion receipt')
    actual = _stream_digest(data)
    if compression:
        actual['compression'] = compression
    if expected != actual:
        raise SourceError(f'Ledger artifact does not match its completion receipt: {logical_name}')
    data.seek(0)
    return actual


# A ClickHouse exception in a response body, where no header carried its code. The code comes
# from the exception line alone, whichever class raised it (DB::Exception, DB::NetException,
# Coordination::Exception): a gateway's own prose can also hold a number after "Code:".
BODY_CODE = re.compile(rb'(?:\A|[^0-9A-Za-z])Code:\s*([0-9]+)\.\s*'
                       rb'[A-Za-z_][A-Za-z0-9_]*::[A-Za-z0-9_]*Exception')


def _raised(response_headers, body):
    """Whether the server raised an exception, and the ClickHouse code to name if it is readable.

    Any value in the exception header means the server raised; so does a body, which ClickHouse
    sends only for an error. A code reaches the message when the header gives one as a number,
    or the body carries a ClickHouse exception line, so a caller does not retry an error the
    server will raise again. A header that is not a number still refuses, with no code named.
    """
    header = response_headers.get('X-ClickHouse-Exception-Code') if response_headers else None
    header = header.strip() if isinstance(header, str) else None
    found = BODY_CODE.search(body or b'')
    code = header if header and header.isdigit() else found[1].decode() if found else None
    return bool(header) or bool(body), code


def _insert(url, token, table, data, size, compression):
    """Send one insert, and refuse any answer that is not a bare confirmation."""
    query = urlencode({'query': f'INSERT INTO transcripts.{table} FORMAT JSONEachRow',
                       'wait_end_of_query': '1', 'async_insert': '0'})
    headers = {'Content-Type': 'application/x-ndjson', 'Content-Length': str(size)}
    if compression:
        headers['Content-Encoding'] = compression
    request = Request(urlunsplit(url._replace(query=query)), data=data, method='POST', headers=headers)
    request.add_unredirected_header('Authorization', 'Bearer ' + token)
    try:
        handlers = (ProxyHandler({}), NoRedirect) if url.scheme == 'http' else (NoRedirect,)
        with build_opener(*handlers).open(request, timeout=120) as response:
            raised, code = _raised(response.headers, response.read(4096))
            if raised:
                raise SourceError('Passage writer did not confirm the insert'
                                  + (f' (ClickHouse error {code})' if code else ''))
    except HTTPError as exc:
        with exc:
            try:
                body = exc.read(4096)
            except (HTTPException, OSError):
                body = b''
            _, code = _raised(exc.headers, body)
        raise SourceError(f'Passage writer refused the insert (HTTP {exc.code}'
                          + (f', ClickHouse error {code})' if code else ')')) from None
    except (HTTPException, ConnectionError, URLError, TimeoutError, ValueError):
        raise SourceError('Passage writer did not confirm the insert') from None


def _build_written_at(directory):
    """An older build's write time, which its turn rows lack: the one value its passages carry."""
    expected = _receipt_files(directory)['files'].get('passages.jsonl')
    if not isinstance(expected, dict):
        raise SourceError("Turn rows without a write time need their build's passages.jsonl")
    path = _artifact_path(directory, 'passages.jsonl', expected.get('compression'))
    try:
        data = path.open('rb')
    except FileNotFoundError:
        raise SourceError("Turn rows without a write time need their build's passages.jsonl") from None
    with data:
        actual = _check_artifact(path, 'passages.jsonl', data)
        with gzip.GzipFile(fileobj=data, mode='rb') if actual.get('compression') else nullcontext(data) as source:
            first = source.readline()
    value = json.loads(first).get('written_at') if first.strip() else None
    if not isinstance(value, str) or not WRITTEN_AT.match(value):
        raise SourceError("The build's passages carry no valid write time")
    return value


def turn_rows(rows):
    """Project ledger turns onto passage_turns, refusing any row that cannot join one raw line.

    A session's rows must come from one journal, in the build's order: turn numbers and
    raw lines both rise, so no turn number is repeated or names two lines.
    """
    last = {}
    for row in rows:
        out = {column: row.get(column) for column in TURN_COLUMNS}
        if (not all(isinstance(out[key], str) and out[key] for key in ('host', 'session_id', 'raw_file'))
                or not all(type(out[key]) is int and out[key] > 0 for key in ('turn', 'raw_line'))
                or out['source'] not in TURN_SOURCES
                or not isinstance(out['written_at'], str) or not WRITTEN_AT.match(out['written_at'])):
            raise SourceError('Ledger turn row lacks a valid passage_turns column')
        session = out['host'], out['session_id']
        if (prior := last.get(session)) and (
                prior[0] != (out['raw_file'], out['source']) or out['turn'] <= prior[1] or out['raw_line'] <= prior[2]):
            raise SourceError("A session's ledger turns must come from one journal, rising in turn and raw line")
        last[session] = (out['raw_file'], out['source']), out['turn'], out['raw_line']
        yield out


def _stage_turns(path, body):
    """Check a turns file against its receipt and write its passage_turns rows, gzipped, to body."""
    build_written_at = None

    def rows(source):
        nonlocal build_written_at
        for line in source:
            if line.strip():
                row = json.loads(line)
                if 'written_at' not in row:
                    build_written_at = build_written_at or _build_written_at(path.parent)
                    row = dict(row, written_at=build_written_at)
                yield row

    count = 0
    with path.open('rb') as data:
        actual = _check_artifact(path, 'turns.jsonl', data)
        with (gzip.GzipFile(fileobj=data, mode='rb') if actual.get('compression') else nullcontext(data)) as source, \
                gzip.GzipFile(fileobj=body, mode='wb', compresslevel=1, mtime=0) as out:
            for row in turn_rows(rows(source)):
                out.write((json.dumps(row, ensure_ascii=False) + '\n').encode('utf-8'))
                count += 1
    if not count:
        raise SourceError('Empty ledger turns cannot be inserted')
    return count


def load_ledger(passages, turns, endpoint, token_file):
    """Write a verified build through the workload-identity route.

    Every file is checked, and the turn rows staged, before the first insert. Turns go first,
    so no refusal can leave passage rows without the turn rows that join them to raw lines.
    """
    if not (passages or turns):
        raise SourceError('ledger load needs --passages, --turns or both')
    url, token = _passage_writer(endpoint, token_file)
    result = {}
    with ExitStack() as files:
        if passages:
            passages = Path(passages)
            data = files.enter_context(passages.open('rb'))
            actual = _check_artifact(passages, 'passages.jsonl', data)
            if not actual['bytes']:
                raise SourceError('Empty passage ledger cannot be inserted')
        if turns:
            body = files.enter_context(tempfile.TemporaryFile())
            count = _stage_turns(Path(turns), body)
            size = body.tell()
            body.seek(0)
            _insert(url, token, 'passage_turns', body, size, 'gzip')
            result.update(inserted_turn_rows=count, inserted_turn_bytes=size)
        if passages:
            _insert(url, token, 'passages', data, actual['bytes'], actual.get('compression'))
            result['inserted_bytes'] = actual['bytes']
    return result


def load_passages(path, endpoint, token_file):
    return load_ledger(path, None, endpoint, token_file)


def configure(parser):
    commands = parser.add_subparsers(dest='action', required=True)
    build = commands.add_parser('build', help='Read session evidence and write the ledger')
    build.add_argument('--start', required=True)
    build.add_argument('--end', required=True)
    build.add_argument('--out-dir', type=Path, required=True)
    build.add_argument('--host', dest='hosts', action='append', required=True)
    build.add_argument('--gzip', action='store_true', help='Write compressed JSON Lines and verify their exact bytes')
    build.add_argument('--local-host')
    build.add_argument('--local-root', type=Path)
    build.add_argument('--local-read-rate', type=int, help='Throttle local journal reads to this many bytes per second')
    build.add_argument('--legion-services', type=Path,
                       help="Read each Legion session's journal through a verified, read-only host to PostgreSQL service map")
    build.add_argument('--batch-size', type=int, default=10,
                       help='Maximum number of session files in one transcript-store batch (1–50)')
    build.add_argument('--episodes', type=Path, help='Limit source files to linked diagnosis episodes')
    build.add_argument('--episode-turns-only', action='store_true',
                       help='Emit only assistant lines in the supplied episodes')
    build.add_argument('--exposures', type=Path, help='Verified delivered prompt blocks, keyed by raw line')
    build.add_argument('--recorded-prompts', type=Path, help='Exact prompt and digest rows from a completed local journal read')
    build.add_argument('--digest-donors', type=Path, help='Complete recorded base-prompt blocks keyed by their journal digest')
    build.add_argument('--git-mappings', type=Path, help='Explicit source prefix, origin and checkout mappings for Git annotation')
    load = commands.add_parser('load', help='Insert a completed ledger with the scoped writer')
    load.add_argument('--passages', type=Path, help="A build's passages.jsonl(.gz), named by its receipt")
    load.add_argument('--turns', type=Path,
                      help="A build's turns.jsonl(.gz), named by its receipt, for transcripts.passage_turns")
    load.add_argument('--endpoint', required=True)
    load.add_argument('--token-file', type=Path, required=True,
                      help='File holding the projected transcript-store token for the analysis job')
    reconstruction = commands.add_parser('reconstruct', help='Write Git candidates without asserting loaded context')
    reconstruction.add_argument('--session-baselines', type=Path, required=True)
    reconstruction.add_argument('--git-mappings', type=Path, required=True)
    reconstruction.add_argument('--role-pins', type=Path)
    reconstruction.add_argument('--out-dir', type=Path, required=True)


def run(args):
    try:
        if args.action == 'load':
            result = load_ledger(args.passages, args.turns, args.endpoint, args.token_file)
        elif args.action == 'reconstruct':
            import ledger_reconstruct

            result = ledger_reconstruct.run(args)
        else:
            from ledger_inputs import sessions

            targets = None
            wanted = None
            if args.local_host and not args.local_root or args.local_root and not args.local_host:
                raise SourceError('Local fallback needs both --local-host and --local-root')
            if args.episode_turns_only and not args.episodes:
                raise SourceError('--episode-turns-only requires --episodes')
            if args.episodes:
                hosts = set(args.hosts)
                targets = set()
                wanted = set() if args.episode_turns_only else None
                for row in read_rows(args.episodes):
                    if row.get('host') not in hosts or not row.get('session_id') or not row.get('raw_file'):
                        continue
                    targets.add(entry_key(row))
                    if wanted is not None:
                        for item in (*row.get('before', ()), *row.get('after', ())):
                            if item['kind'] in {'assistant', 'thinking', 'tool_call'}:
                                wanted.add(turn_key(item))
                if not targets:
                    raise SourceError('No session files from the selected hosts in the episode input')
            legion = None
            if args.legion_services:
                from episodes import LegionSessions

                legion = LegionSessions(json.loads(args.legion_services.read_text(encoding='utf-8')))
            routed = set(legion.services if legion else ()) | ({args.local_host} if args.local_root else set())
            if unrouted := sorted(set(args.hosts) - routed):
                raise SourceError(f'No journal route for {", ".join(unrouted)}: turns are numbered by the journal, '
                                  'so give --local-host and --local-root, or --legion-services')
            feed = sessions(args.start, args.end, args.hosts, local_host=args.local_host,
                            local_root=args.local_root, target_files=targets,
                            batch_size=args.batch_size, legion_sessions=legion,
                            local_read_rate=args.local_read_rate)
            history = GitHistory(read_rows(args.git_mappings)) if args.git_mappings else None
            result = build_ledger(feed, args.out_dir, start=args.start, end=args.end,
                                  exposures=read_rows(args.exposures) if args.exposures else (),
                                  git_history=history, wanted_turns=wanted, expected_hosts=args.hosts,
                                  recorded_prompts=_read_json_lines(args.recorded_prompts) if args.recorded_prompts else (),
                                  digest_donors=_read_json_lines(args.digest_donors) if args.digest_donors else (),
                                  compress=args.gzip)
    except (OSError, ValueError, SourceError) as exc:
        print(f'ledger: {exc}', file=sys.stderr)
        return 1
    print(json.dumps(result, sort_keys=True))
    return 0
