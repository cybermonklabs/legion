"""Rebuild an Anthropic request locally with a trusted Oh My Pi release checkout."""

import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import urlsplit

from rerun import MAX_BODY, RequestCapture, Uncaptured, _wire_object
from sources import redact_credentials

_API = 'anthropic-messages'
_PROVIDER = 'anthropic'
_HEADERS = {'anthropic-version', 'anthropic-beta', 'content-type'}
_OPTIONS = {'api', 'provider', 'model', 'headers', 'body', 'prompt_format', 'developer_messages'}
_PROOF = {'prompt_sha256', 'loaded_passages'}
_ANCHORS = {'session_id', 'decisive_id'}
_MAX_SAFE_INTEGER = 2**53 - 1
_ID = re.compile(r'[A-Za-z0-9_-]{1,128}')
_MASKED = re.compile(r'\[redacted(?::| credential\]| oversized field\])', re.IGNORECASE)
_NATIVE_REFUSALS = frozenset({
    'ancestry_incomplete', 'ancestry_invalid', 'content_sensitive', 'content_unsupported',
    'decisive_not_completed', 'history_context_unknown', 'journal_patch_unsupported',
    'journal_prefix_oversize', 'journal_prune_unsupported', 'journal_unavailable',
    'native_bridge_error', 'native_dependencies_unavailable', 'native_model_missing',
    'passage_missing', 'prompt_digest_unverified', 'prompt_missing', 'proof_mismatch',
    'provider_history_unsupported', 'route_unsupported', 'summary_missing', 'summary_not_retained',
    'tool_history_invalid', 'tool_roster_invalid', 'tool_roster_missing', 'tools_missing',
    'tools_unsupported', 'unsupported_tool_roster',
})


def _need(condition, code):
    if not condition:
        raise Uncaptured(code)


def _origin(origin):
    _need(isinstance(origin, str) and not re.search(r'[^!-~]|[?#]', origin), 'origin_invalid')
    try:
        split = urlsplit(origin)
        port = split.port
    except ValueError:
        raise Uncaptured('origin_invalid') from None
    _need(split.scheme in ('http', 'https') and split.path in ('', '/') and split.hostname
          and re.fullmatch(r'[A-Za-z0-9.\-\[\]:]+', split.netloc) and port != 0, 'origin_invalid')
    return origin.rstrip('/')


def _body(body):
    _need(isinstance(body, dict) and body.keys() <= {
        'stream', 'max_tokens', 'thinking', 'context_management', 'output_config',
    } and type(body.get('stream')) is bool and type(body.get('max_tokens')) is int
          and 0 < body['max_tokens'] <= _MAX_SAFE_INTEGER, 'settings_unsupported')
    if 'thinking' in body:
        thinking = body['thinking']
        _need(isinstance(thinking, dict) and thinking.keys() <= {'type', 'display', 'block_binding'}
              and thinking.get('type') == 'adaptive'
              and thinking.get('display', 'omitted') in ('omitted', 'summarized')
              and thinking.get('block_binding', {'prefix_mismatch_behavior': 'drop_block'})
              == {'prefix_mismatch_behavior': 'drop_block'}, 'settings_unsupported')
    if 'context_management' in body:
        _need(body['context_management'] == {'edits': [{'type': 'clear_thinking_20251015', 'keep': 'all'}]},
              'settings_unsupported')
    if 'output_config' in body:
        output = body['output_config']
        _need(isinstance(output, dict) and output.keys() == {'effort'}
              and output['effort'] in ('low', 'medium', 'high', 'xhigh', 'max'), 'settings_unsupported')


def _headers(headers):
    _need(isinstance(headers, dict), 'headers_unsupported')
    kept = {}
    for name, value in headers.items():
        key = name.lower() if isinstance(name, str) else None
        _need(key in _HEADERS and key not in kept and isinstance(value, str) and re.fullmatch(r'[ -~]+', value),
              'headers_unsupported')
        kept[key] = value
    _need(re.fullmatch(r'[0-9]{4}-[0-9]{2}-[0-9]{2}', kept.get('anthropic-version', '')), 'headers_unsupported')
    return kept


def _anchors(fields, session_id, entry_id):
    _need(fields.get('session_id', session_id) == session_id and fields.get('decisive_id', entry_id) == entry_id,
          'binding_mismatch')


def _job(case, origin):
    _need(isinstance(case, dict), 'ancestry_incomplete')
    journal, line = case.get('journal'), case.get('decisive_raw_line')
    session_id, entry_id = case.get('session_id'), case.get('entry_id')
    _need(isinstance(journal, (str, Path)) and bool(str(journal)) and type(line) is int
          and 1 < line <= _MAX_SAFE_INTEGER and all(
              isinstance(value, str) and _ID.fullmatch(value) for value in (session_id, entry_id)),
          'ancestry_incomplete')
    proof = case.get('proof')
    sha = proof.get('prompt_sha256') if isinstance(proof, dict) else None
    passages = proof.get('loaded_passages') if isinstance(proof, dict) else None
    _need(isinstance(sha, str) and re.fullmatch(r'[a-f0-9]{64}', sha) and isinstance(passages, list)
          and passages and all(isinstance(passage, str) and passage.strip() for passage in passages)
          and proof.keys() <= _PROOF | _ANCHORS | {'prompt_digest'}, 'proof_missing')
    _anchors(proof, session_id, entry_id)
    if 'prompt_digest' in proof:
        digest = proof['prompt_digest']
        _need(isinstance(digest, str) and re.fullmatch(r'[a-f0-9]{1,16}', digest), 'proof_missing')
    options = case.get('provider_options')
    _need(isinstance(options, dict) and _OPTIONS <= options.keys() <= _OPTIONS | _ANCHORS,
          'settings_unsupported')
    _anchors(options, session_id, entry_id)
    _need(options['api'] == _API and options['provider'] == _PROVIDER
          and isinstance(options['model'], str) and options['model'].strip() and options['prompt_format'] == 'system'
          and options['developer_messages'] in ('system', 'user'), 'route_unsupported')
    try:
        checked = [proof, options]
        _need(redact_credentials(checked) == checked, 'content_sensitive')
        _need(not _MASKED.search(json.dumps(checked, ensure_ascii=False, allow_nan=False)), 'content_sensitive')
    except (RecursionError, TypeError, ValueError) as exc:
        if isinstance(exc, Uncaptured):
            raise
        raise Uncaptured('settings_unsupported') from None
    headers = _headers(options['headers'])
    _body(options['body'])
    try:
        path = Path(journal).resolve(strict=True)
        _need(path.is_file(), 'journal_unavailable')
    except (OSError, RuntimeError, ValueError):
        raise Uncaptured('journal_unavailable') from None
    flags = {key: case.get(key, False) for key in ('allow_sensitive', 'transplant')}
    _need(all(type(value) is bool for value in flags.values()), 'settings_unsupported')
    return {
        'journal': str(path), 'through_line': line, 'session_id': session_id, 'entry_id': entry_id, 'origin': origin,
        'proof': {key: proof[key] for key in proof if key not in _ANCHORS}, 'model': options['model'],
        'headers': headers, 'body': options['body'], 'developer_messages': options['developer_messages'], **flags,
    }


def reconstruct_native(case: dict, origin: str, *, omp_root: Path, bun: str) -> RequestCapture:
    """Use only the named journal prefix and the caller's response controls; send nothing.

    The line is one-based and must end the decisive assistant record, including
    the title slot and all physical lines in earlier records. The prompt SHA-256
    is over the UTF-8 bytes of the JSON array of exact prompt blocks, serialized
    by JSON.stringify. Pass only a trusted release checkout with dependencies
    already installed and a trusted Bun executable. This is network isolation,
    not a file-system sandbox for untrusted executables or checkouts.
    """
    origin = _origin(origin)
    job = _job(case, origin)
    unshare = shutil.which('unshare', path=os.defpath) if sys.platform == 'linux' else None
    _need(unshare, 'native_isolation_unavailable')
    try:
        root = Path(omp_root).resolve(strict=True)
        executable = bun if Path(bun).is_absolute() else shutil.which(bun)
        _need(root.is_dir() and executable and Path(executable).is_file() and os.access(executable, os.X_OK),
              'native_dependency_invalid')
        bridge = Path(__file__).resolve().with_suffix('.ts')
        command = [unshare, '--user', '--map-root-user', '--net', '--', str(Path(executable).resolve()),
                   '--no-install', '--no-env-file', str(bridge), str(root)]
        # Bun resolves imports from the imported files, not from this empty cwd.
        with TemporaryDirectory() as work:
            result = subprocess.run(command, cwd=work, env={}, input=json.dumps(job, allow_nan=False).encode(),
                                    stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, close_fds=True, timeout=30,
                                    check=False)
    except (OSError, RuntimeError, TypeError, ValueError, subprocess.TimeoutExpired) as exc:
        if isinstance(exc, Uncaptured):
            raise
        raise Uncaptured('native_launch_failed') from None
    _need(result.returncode == 0, 'native_launch_failed')
    status, _, payload = result.stdout.partition(b'\n')
    if status == b'excluded':
        code = payload.decode('ascii', errors='replace')
        raise Uncaptured(code if code in _NATIVE_REFUSALS else 'native_bridge_error')
    _need(status == b'ok' and 0 < len(payload) <= MAX_BODY, 'native_bridge_error')
    try:
        body = _wire_object(payload.decode())
        _need(body.get('model') == job['model'], 'native_bridge_error')
        redacted = redact_credentials(body)
        if redacted != body:
            _need(job['allow_sensitive'], 'content_sensitive')
            payload = json.dumps(redacted, ensure_ascii=False, separators=(',', ':')).encode()
    except Uncaptured:
        raise
    except (ValueError, TypeError, RecursionError):
        raise Uncaptured('native_bridge_error') from None
    return RequestCapture(payload, job['headers'], _API, _PROVIDER, job['model'], origin + '/v1/messages', 'http')
