"""Build replay cases for an edit test from Oh My Pi journals in a session SQL store.

A case names one decisive assistant turn. Its request comes from the turn's verified capture when it
has one; otherwise the native bridge rebuilds it from the journal's recorded system prompt, tool
definitions and history with current provider settings. The case records which source it used,
and both opt-in bridge flags, so a report can separate the evidence tiers.
"""

import hashlib
import json
import os
import subprocess
from pathlib import Path
from urllib.parse import parse_qsl, unquote, urlsplit

from native_replay import reconstruct_native
from rerun import Uncaptured, gcs_reader, load_capture


def _sql_env(dsn_file):
    url = urlsplit(Path(dsn_file).read_text().strip())
    return dict(os.environ, PGHOST=url.hostname or '', PGPORT=str(url.port or 5432),
                PGUSER=unquote(url.username or ''), PGPASSWORD=unquote(url.password or ''),
                PGDATABASE=unquote(url.path[1:]), PGCONNECT_TIMEOUT='8',
                PGSSLMODE=dict(parse_qsl(url.query)).get('sslmode', 'prefer'))


def _literal(text):
    return "'" + text.replace("'", "''") + "'"


def read_journal(dsn_file, path):
    """Join a journal's parts in order; refuse a gap, since a missing span is not an empty one."""
    sql = (f"SELECT json_build_object('o',start_offset,'c',content) FROM public.omp_session_files_parts "
           f"WHERE path={_literal(path)} ORDER BY start_offset")
    out = subprocess.run(['psql', '-X', '--no-password', '-v', 'ON_ERROR_STOP=1', '-qAtc',
                          f'BEGIN READ ONLY; SET LOCAL statement_timeout = 120000; {sql}; COMMIT'],
                         env=_sql_env(dsn_file), text=True, check=True, capture_output=True).stdout
    parts, size = [], 0
    for line in out.splitlines():
        row = json.loads(line)
        if row['o'] != size:
            raise ValueError(f'{path}: journal parts are not contiguous at {size}')
        parts.append(row['c'])
        size += len(row['c'].encode())
    if not parts:
        raise ValueError(f'{path}: journal has no parts')
    return ''.join(parts)


def locate(journal_text, entry_id):
    """Return (one-based last physical line of the entry, parsed entry, parsed records before it)."""
    records, line = [], 0
    for raw in journal_text.split('\n'):
        line += 1
        if not raw.strip():
            continue
        try:
            item = json.loads(raw)
        except ValueError:
            continue
        if item.get('id') == entry_id and item.get('type') == 'message':
            return line, item, records
        records.append(item)
    raise ValueError(f'entry {entry_id} not found')


def prompt_proof(records):
    """SHA-256 of the latest recorded system prompt blocks, as JSON.stringify writes the array."""
    digest, prompts = None, {}
    for item in records:
        if item.get('type') != 'custom':
            continue
        if item.get('customType') == 'system-prompt-digest':
            digest = item.get('data')
        elif item.get('customType') == 'system-prompt':
            data = item.get('data') or {}
            if data.get('modelKey') is None and isinstance(data.get('blocks'), list):
                prompts[data.get('digest')] = data['blocks']
    blocks = prompts.get(digest)
    if not blocks:
        raise ValueError('prompt_missing')
    encoded = json.dumps(blocks, ensure_ascii=False, separators=(',', ':')).encode()
    return {'prompt_sha256': hashlib.sha256(encoded).hexdigest(), 'prompt_digest': digest}, blocks


def build_case(candidate, *, dsn_file, workdir, settings, omp_root, bun, origin, passages,
               allow_sensitive=False, transplant=False, storage_token=None, capture_prefix=None):
    """Write the decisive request for one candidate and return its case record.

    `candidate` names `path`, `session_id`, `id` (the decisive assistant entry) and the screen's
    fields. `passages` are instruction strings the request must contain (the edit anchors).
    """
    workdir = Path(workdir)
    text = read_journal(dsn_file, candidate['path'])
    line, entry, records = locate(text, candidate['id'])
    message = entry.get('message') or {}
    ref = message.get('requestCapture') or {}
    case = {key: candidate[key] for key in candidate if key in ('id', 'path', 'session_id', 'ts', 'root')}
    case.update(entry_id=candidate['id'], decisive_raw_line=line, recorded_model=message.get('model'))
    request_path = workdir / f'{candidate["case_id"]}.request.json'
    if (ref.get('status') == 'CAPTURED' and storage_token is not None and capture_prefix is not None
            and message.get('api') == 'anthropic-messages'):
        capture = load_capture(gcs_reader(storage_token), capture_prefix, case['session_id'], ref)
        body, source = capture.body, 'captured'
    else:
        journal = workdir / f'{candidate["case_id"]}.journal.jsonl'
        journal.write_text(text)
        try:
            proof, _ = prompt_proof(records)
            job = {'journal': str(journal), 'decisive_raw_line': line, 'session_id': case['session_id'],
                   'entry_id': candidate['id'], 'proof': {**proof, 'loaded_passages': passages},
                   'provider_options': settings, 'allow_sensitive': allow_sensitive, 'transplant': transplant}
            capture = reconstruct_native(job, origin, omp_root=Path(omp_root), bun=bun)
        finally:
            journal.unlink()
        body = capture.body
        source = 'transplanted' if transplant else 'rebuilt'
    request_path.write_bytes(body)
    os.chmod(request_path, 0o600)
    return {**case, 'source': source, 'allow_sensitive': allow_sensitive, 'transplant': transplant,
            'request': str(request_path), 'request_sha256': hashlib.sha256(body).hexdigest(),
            'api': 'anthropic-messages'}


__all__ = ['Uncaptured', 'build_case', 'locate', 'prompt_proof', 'read_journal']
