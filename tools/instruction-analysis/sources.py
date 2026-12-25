from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from http.client import HTTPException
import json
import os
from pathlib import Path
import re
import subprocess
from tempfile import NamedTemporaryFile
import time
from time import sleep
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


_SECRET_TEXT = re.compile(
    r'(?i)\b(?:bearer|basic)\s+[a-z0-9_.=+/\-]{16,}|'
    r'\b(?:gh[pousr]_[a-z0-9]{25,}|github_pat_[a-z0-9_]{25,}|sk-[a-z0-9_\-]{25,}|'
    r'xox[baprs]-[a-z0-9-]{15,}|AKIA[A-Z0-9]{16})\b|'
    r'-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----')
_PG_PASSWORD = re.compile(r'(?i)\b(postgres(?:ql)?://[^/\s:@]+:)[^/\s@]+(@)')


FIELD_LIMIT = 256 * 1024
FIELD_OVERLAP = 32 * 1024
WITHHELD_FIELD = '[redacted oversized field]'
_INSTRUCTION_OMISSION = re.compile(
    r'\[redacted(?:[ :\]])|^[ \t]*(?:\d+:[ \t]*)?(?:…|\.{3})[ \t]*(?:\r?$|[0-9]+ (?:lines?|chars?)\b)',
    re.IGNORECASE | re.MULTILINE,
)


def incomplete_instruction_text(text):
    """Markers inserted by transcript redaction or by a shortened tool result."""
    return bool(_INSTRUCTION_OMISSION.search(text))


def redact_field(text, scan, *, limit=FIELD_LIMIT, overlap=FIELD_OVERLAP):
    if len(text) <= limit:
        return scan(text)
    if overlap < 1 or 4 * overlap >= limit:
        raise ValueError('field overlap must fit inside the scan limit')

    def withhold():
        return WITHHELD_FIELD + '\n' * text.count('\n')

    if '-----BEGIN ' in text:
        return withhold()
    core = limit - 4 * overlap
    owned, lo = [], 0
    while lo < len(text):
        hi = len(text)
        if hi - lo > core:
            hi = text.rfind('\n', lo, lo + core) + 1
            if hi <= lo:
                return withhold()
        left, right = 0, len(text)
        if lo > 2 * overlap:
            left = text.rfind('\n', lo - 2 * overlap, lo - overlap) + 1
            if not left:
                return withhold()
        if len(text) - hi > 2 * overlap:
            right = text.find('\n', hi + overlap, hi + 2 * overlap) + 1
            if not right:
                return withhold()
        piece = text[left:right]
        if any(len(match[0]) > overlap for match in _WHITESPACE.finditer(piece)):
            return withhold()
        safe = scan(piece)
        if safe.count('\n') != piece.count('\n'):
            return withhold()
        prefix = text.count('\n', left, lo)
        count = text.count('\n', lo, hi)
        lines = safe.split('\n')
        owned.append('\n'.join(lines[prefix:prefix + count + (hi == len(text))]))
        if hi < len(text):
            owned.append('\n')
        lo = hi
    return ''.join(owned)


_WHITESPACE = re.compile(r'\s+')


def _redact_text(text):
    text = _SECRET_TEXT.sub(lambda match: '[redacted credential]' + '\n' * match[0].count('\n'), text)
    return _PG_PASSWORD.sub(r'\1[redacted credential]\2', text)


def redact_record(record, redact_key, redact_item):
    """Keep field order and every value, even when redacted names collide."""
    result = {}
    for key, item in record.items():
        name = redact_key(key) if isinstance(key, str) else key
        if name != key and (name in record or name in result):
            stem, index = name, 1
            while name in record or name in result:
                name = f'{stem}#{index}'
                index += 1
        result[name] = redact_item(key, item)
    return result


def redact_credentials(value):
    if isinstance(value, str):
        return redact_field(value, _redact_text)
    if isinstance(value, (list, tuple)):
        return [redact_credentials(item) for item in value]
    if isinstance(value, dict):
        return redact_record(value, redact_credentials, lambda _, item: redact_credentials(item))
    return value


class SourceError(RuntimeError):
    pass


def gcloud_cat_missing(probe, uri):
    """Recognize a CLI miss for the single requested object or glob."""
    if probe.returncode != 1 or probe.stdout:
        return False
    error = probe.stderr.strip()
    if isinstance(error, str):
        error = error.encode()
    return error.splitlines() in (
        [b'ERROR: (gcloud.storage.cat) One or more URLs matched no objects.'],
        [b'ERROR: (gcloud.storage.cat) The following URLs matched no objects or files:', uri.encode()],
    )


class ContextLimit(SourceError):
    pass


class MergeIncomplete(SourceError):
    """A started model merge did not produce a complete response."""


def instant(value):
    parsed = datetime.fromisoformat(value.removesuffix('Z') + ('+00:00' if value.endswith('Z') else ''))
    return parsed.replace(tzinfo=timezone.utc) if parsed.tzinfo is None else parsed.astimezone(timezone.utc)


def utc(value):
    return instant(value).isoformat().replace('+00:00', 'Z')


def sql_time(value):
    return instant(value).replace(tzinfo=None).isoformat(sep=' ')


def days(start, end):
    lo, end = instant(start), instant(end)
    while lo < end:
        hi = min(lo.replace(hour=0, minute=0, second=0, microsecond=0) + timedelta(days=1), end)
        yield lo.isoformat(), hi.isoformat()
        lo = hi


def ch_string(value):
    return "'" + value.replace('\\', '\\\\').replace("'", "\\'") + "'"


def ch_window(column, start, end):
    return (f"{column} >= toDateTime64('{sql_time(start)}', 6, 'UTC') AND "
            f"{column} < toDateTime64('{sql_time(end)}', 6, 'UTC')")


def stream_rows(argv, name, *, env=None):
    try:
        process = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                   text=True, env=env)
    except OSError as exc:
        raise SourceError(f'{name}: cannot start {argv[0]}') from exc
    with process:
        try:
            for line in process.stdout:
                yield json.loads(line)
        except (ValueError, UnicodeError) as exc:
            raise SourceError(f'{name}: invalid JSON Lines') from exc
        finally:
            if process.poll() is None and not process.stdout.closed:
                process.stdout.close()
        if status := process.wait():
            raise SourceError(f'{name}: {argv[0]} exited {status}')


def tq_stream(sql):
    return stream_rows(['tq', 'sql', sql, '--format', 'JSONEachRow'], 'transcript store')


@contextmanager
def artifact_writer(path, *, replace=False):
    if not replace:
        with path.open('x', encoding='utf-8') as stream:
            yield stream
        return
    with NamedTemporaryFile(mode='w', encoding='utf-8', dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            yield stream
            stream.close()
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)


def write_rows(path, rows, *, replace=False):
    with artifact_writer(path, replace=replace) as stream:
        for row in rows:
            stream.write(json.dumps(redact_credentials(row), ensure_ascii=False) + '\n')


def write_json(path, data, *, replace=False):
    with artifact_writer(path, replace=replace) as stream:
        json.dump(redact_credentials(data), stream, indent=2, ensure_ascii=False)
        stream.write('\n')


def read_rows(path):
    with Path(path).open(encoding='utf-8') as stream:
        for line in stream:
            if line.strip():
                yield json.loads(line)


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def request_json(url, token, name, data=None, headers=None):
    request = Request(url, data=None if data is None else json.dumps(data).encode(),
                      headers={'Accept': 'application/json', 'Content-Type': 'application/json',
                               **(headers or {})})
    request.add_unredirected_header('Authorization', 'Bearer ' + token)
    opener = build_opener(NoRedirect())
    for attempt in range(3):
        delay = 2 ** attempt
        try:
            with opener.open(request, timeout=180) as response:
                return json.load(response)
        except HTTPError as exc:
            with exc:
                if exc.code in {400, 413, 422}:
                    body = exc.read(4096).lower()
                    if (exc.code == 413 or b'context_length_exceeded' in body
                            or b'max_tokens_exceeded' in body or b'prompt is too long' in body
                            or b'maximum context length' in body):
                        raise ContextLimit(f'{name}: episode exceeds model context') from None
                problem = f'HTTP {exc.code}'
                if exc.code not in {429, 500, 502, 503, 504, 529}:
                    raise SourceError(f'{name}: {problem}') from None
                try:
                    delay = max(delay, min(60, float(exc.headers.get('Retry-After', 0))))
                except ValueError:
                    pass
        except (URLError, TimeoutError) as exc:
            problem = type(exc).__name__
        except ValueError:
            raise SourceError(f'{name}: invalid JSON response') from None
        if attempt < 2:
            sleep(delay)
    raise SourceError(f'{name}: {problem} after three attempts')


IAM_CREDENTIALS = 'https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/'
SQL_LOGIN_SCOPE = 'https://www.googleapis.com/auth/sqlservice.login'


class PgTokenLogin:
    """The libpq password file of a Google service account's Cloud SQL IAM database login.

    `refresh` writes an access token of `account` there, bought with this pod's own token from its
    metadata server, and writes a new one only once less than five minutes of the last are left,
    so each psql started after it signs in with an unexpired token.
    """

    def __init__(self, account, passfile, *, clock=time.time):
        self.account, self.passfile, self.clock = account, Path(passfile), clock
        self.expires = None

    def refresh(self):
        if self.expires is not None and self.clock() < self.expires - 300:
            return
        host = os.environ.get('GCE_METADATA_HOST') or 'metadata.google.internal'
        request = Request(f'http://{host}/computeMetadata/v1/instance/service-accounts/default/token',
                          headers={'Metadata-Flavor': 'Google'})
        try:
            with build_opener(ProxyHandler({}), NoRedirect()).open(request, timeout=30) as reply:
                pod = json.load(reply)['access_token']
        except (HTTPError, URLError, HTTPException, OSError, ValueError, KeyError, TypeError):
            raise SourceError('Legion Postgres: the metadata server gave this pod no token') from None
        answer = request_json(IAM_CREDENTIALS + quote(self.account, safe='@') + ':generateAccessToken', pod,
                              f'Legion Postgres token of {self.account}', data={'scope': [SQL_LOGIN_SCOPE]})
        try:
            token, expires = answer['accessToken'], instant(answer['expireTime']).timestamp()
        except (KeyError, TypeError, ValueError):
            raise SourceError(f'Legion Postgres token of {self.account}: no accessToken and expireTime') from None
        if not isinstance(token, str) or not token or any(c in token for c in '\r\n\0'):
            raise SourceError(f'Legion Postgres token of {self.account}: no usable accessToken')
        line = '*:*:*:*:' + token.replace('\\', '\\\\').replace(':', '\\:') + '\n'
        with NamedTemporaryFile('w', dir=self.passfile.parent, delete=False, encoding='utf-8') as staged:
            os.chmod(staged.name, 0o600)
            staged.write(line)
        os.replace(staged.name, self.passfile)
        self.expires = expires


def request_sse(url, token, body, *, headers=None):
    """Yield complete provider events, without retrying ambiguous partial responses."""
    request = Request(url, data=json.dumps(body).encode(), headers={
        'Accept': 'text/event-stream', 'Content-Type': 'application/json', **(headers or {}),
    })
    request.add_unredirected_header('Authorization', 'Bearer ' + token)
    opener = build_opener(NoRedirect())
    limit = 1024 * 1024
    try:
        with opener.open(request, timeout=180) as response:
            if response.headers.get_content_type() != 'text/event-stream':
                raise SourceError('model stream: expected text/event-stream')
            parts, size = [], 0
            while raw := response.readline(limit + 1):
                if len(raw) > limit:
                    raise SourceError('model stream: event line exceeds the size limit')
                if not raw.endswith(b'\n'):
                    raise MergeIncomplete('model stream ended in a partial event')
                line = raw.rstrip(b'\r\n')
                if line.startswith(b'data:'):
                    part = line[5:].removeprefix(b' ')
                    size += len(part) + 1
                    if size > limit:
                        raise SourceError('model stream: event exceeds the size limit')
                    parts.append(part)
                elif not line and parts:
                    value = b'\n'.join(parts)
                    parts, size = [], 0
                    if value == b'[DONE]':
                        return
                    event = json.loads(value)
                    if not isinstance(event, dict):
                        raise SourceError('model stream: event is not a JSON object')
                    yield event
            if parts:
                raise MergeIncomplete('model stream ended in a partial event')
    except HTTPError as exc:
        with exc:
            raise SourceError(f'model stream: HTTP {exc.code}') from None
    except (HTTPException, URLError, TimeoutError, ConnectionError) as exc:
        raise MergeIncomplete(f'model stream stopped before completion: {type(exc).__name__}') from None
    except ValueError:
        raise SourceError('model stream: invalid JSON event') from None


def credential(name):
    location = os.environ.get(name + '_FILE')
    value = Path(location).read_text().strip() if location else os.environ.get(name, '').strip()
    if not value:
        raise SourceError(f'{name} or {name}_FILE is required')
    return value
