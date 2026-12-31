"""Build replay cases for an edit test from Oh My Pi journals in a session SQL store.

A case names one decisive assistant turn. Its request comes from the turn's verified capture when it
has one; otherwise the native bridge rebuilds it from the journal's recorded system prompt, tool
definitions and history with current provider settings. The case records which source it used,
and both opt-in bridge flags, so a report can separate the evidence tiers.
"""

import hashlib
import json
import os
import re
import subprocess
from pathlib import Path
from urllib.parse import parse_qsl, unquote, urlsplit

from native_replay import reconstruct_native
from rerun import Uncaptured, gcs_reader, load_capture
from sources import psql_variables


def _sql_env(dsn_file):
    url = urlsplit(Path(dsn_file).read_text().strip())
    return dict(os.environ, PGHOST=url.hostname or '', PGPORT=str(url.port or 5432),
                PGUSER=unquote(url.username or ''), PGPASSWORD=unquote(url.password or ''),
                PGDATABASE=unquote(url.path[1:]), PGCONNECT_TIMEOUT='8',
                PGSSLMODE=dict(parse_qsl(url.query)).get('sslmode', 'prefer'))


def read_journal(dsn_file, path):
    """Join a journal's parts in order; refuse a gap, since a missing span is not an empty one.

    psql writes the path as a literal itself (sources.psql_variables), so the script goes on
    standard input, where psql reads variables."""
    script = ('BEGIN READ ONLY;\nSET LOCAL statement_timeout = 120000;\n'
              "SELECT json_build_object('o',start_offset,'c',content) FROM public.omp_session_files_parts "
              "WHERE path = :'path' ORDER BY start_offset;\nCOMMIT;\n")
    out = subprocess.run(['psql', '-X', '--no-password', '-v', 'ON_ERROR_STOP=1', '-qAt',
                          *psql_variables({'path': path}), '-f', '-'],
                         input=script, env=_sql_env(dsn_file), text=True, check=True, capture_output=True).stdout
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


def _blocks_text(content):
    if isinstance(content, str):
        return content
    return '\n'.join(b['text'] for b in content or [] if isinstance(b, dict) and isinstance(b.get('text'), str))


def _tool_id(value):
    return re.sub(r'[^A-Za-z0-9_-]', '_', str(value))[:64] or 'call'


def _tool_input(arguments):
    if isinstance(arguments, dict):
        return arguments
    try:
        value = json.loads(arguments)
    except (TypeError, ValueError):
        return {'input': arguments}
    return value if isinstance(value, dict) else {'input': value}


def transplant(responses_body, settings):
    """Carry a captured OpenAI Responses request to Anthropic Messages, changing no instruction text.

    The system blocks are the request's `instructions` and its developer and system items, in order.
    Function calls become tool uses with Anthropic-safe IDs on both the call and its output; reasoning
    items are dropped, since Anthropic cannot read them. Tool schemas are carried without `strict`;
    a free-form custom tool takes one string `input`. Model and response settings come from
    `settings['body']`, a verified current Anthropic request's controls.
    """
    source = json.loads(responses_body)
    system = [source['instructions']] if isinstance(source.get('instructions'), str) else []
    messages = []

    def add(role, block):
        if messages and messages[-1]['role'] == role:
            messages[-1]['content'].append(block)
        else:
            messages.append({'role': role, 'content': [block]})

    for item in source.get('input') or []:
        kind, role = item.get('type', 'message'), item.get('role')
        if kind == 'message' and role in ('developer', 'system'):
            system.append(_blocks_text(item.get('content')))
        elif kind == 'message' and role in ('user', 'assistant'):
            if (body := _blocks_text(item.get('content'))).strip():
                add(role, {'type': 'text', 'text': body})
        elif kind in ('function_call', 'custom_tool_call'):
            add('assistant', {'type': 'tool_use', 'id': _tool_id(item.get('call_id')), 'name': item['name'],
                              'input': _tool_input(item.get('arguments', item.get('input')))})
        elif kind in ('function_call_output', 'custom_tool_call_output'):
            output = item.get('output')
            add('user', {'type': 'tool_result', 'tool_use_id': _tool_id(item.get('call_id')),
                         'content': output if isinstance(output, str) else _blocks_text(output)})
        elif kind != 'reasoning':
            raise ValueError(f'transplant_unsupported_item:{kind}')
    for message in messages:
        if message['role'] == 'user':
            results = [b for b in message['content'] if b['type'] == 'tool_result']
            message['content'] = results + [b for b in message['content'] if b['type'] != 'tool_result']
    if not messages or messages[0]['role'] != 'user' or messages[-1]['role'] != 'user':
        raise ValueError('transplant_history_unsupported')
    tools = []
    for tool in source.get('tools') or []:
        if tool.get('type') == 'function':
            schema = tool.get('parameters') or {'type': 'object', 'properties': {}}
        elif tool.get('type') == 'custom':
            schema = {'type': 'object', 'properties': {'input': {'type': 'string'}}, 'required': ['input']}
        else:
            raise ValueError(f'transplant_unsupported_tool:{tool.get("type")}')
        tools.append({'name': tool['name'], 'description': tool.get('description', ''), 'input_schema': schema})
    body = {'model': settings['model'], 'system': [{'type': 'text', 'text': s} for s in system if s.strip()],
            'messages': messages, **({'tools': tools} if tools else {}), **settings['body']}
    return json.dumps(body, ensure_ascii=False).encode()


def build_captured_case(candidate, *, workdir, read, capture_prefix, settings):
    """Write the verified captured request for one turn; a Responses capture is transplanted to Opus."""
    workdir = Path(workdir)
    capture = load_capture(read, capture_prefix, candidate['session_id'], candidate['ref'])
    if capture.api == 'anthropic-messages':
        body, source = capture.body, 'captured'
    elif capture.api == 'openai-responses':
        body, source = transplant(capture.body, settings), 'captured-transplanted'
    else:
        raise ValueError(f'capture_api_unsupported:{capture.api}')
    request_path = workdir / f'{candidate["case_id"]}.request.json'
    request_path.write_bytes(body)
    os.chmod(request_path, 0o600)
    return {'path': candidate['path'], 'session_id': candidate['session_id'], 'entry_id': candidate['id'],
            'ts': candidate.get('ts'), 'root': candidate.get('root'), 'recorded_model': capture.model,
            'capture_sha256': hashlib.sha256(capture.body).hexdigest(), 'source': source,
            'transplant': source != 'captured', 'allow_sensitive': False, 'request': str(request_path),
            'request_sha256': hashlib.sha256(body).hexdigest(), 'api': 'anthropic-messages'}


__all__ = ['Uncaptured', 'build_captured_case', 'build_case', 'locate', 'prompt_proof', 'read_journal', 'transplant']
