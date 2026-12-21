from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
import json
import os
from pathlib import Path
import re
import subprocess
from tempfile import NamedTemporaryFile
from time import sleep
from urllib.error import HTTPError, URLError
from urllib.request import HTTPRedirectHandler, Request, build_opener


_SECRET_TEXT = re.compile(
    r'(?i)\b(?:bearer|basic)[ \t]+[a-z0-9_.=+/\-]{16,}|'
    r'\b(?:gh[pousr]_[a-z0-9]{25,}|github_pat_[a-z0-9_]{25,}|sk-[a-z0-9_\-]{25,}|'
    r'xox[baprs]-[a-z0-9-]{15,}|AKIA[A-Z0-9]{16})\b|'
    r'-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----')
_PG_PASSWORD = re.compile(r'(?i)\b(postgres(?:ql)?://[^/\s:@]+:)[^/\s@]+(@)')


def redact_credentials(value):
    if isinstance(value, str):
        value = _SECRET_TEXT.sub(lambda match: '[redacted credential]' + '\n' * match[0].count('\n'), value)
        return _PG_PASSWORD.sub(r'\1[redacted credential]\2', value)
    if isinstance(value, (list, tuple)):
        return [redact_credentials(item) for item in value]
    if isinstance(value, dict):
        return {key: redact_credentials(item) for key, item in value.items()}
    return value


class SourceError(RuntimeError):
    pass


class ContextLimit(SourceError):
    pass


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


def credential(name):
    location = os.environ.get(name + '_FILE')
    value = Path(location).read_text().strip() if location else os.environ.get(name, '').strip()
    if not value:
        raise SourceError(f'{name} or {name}_FILE is required')
    return value
