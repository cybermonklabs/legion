"""Draw from a frozen census and read bounded, citable session snapshots."""

from datetime import time, timedelta
import hashlib
import heapq
import json
import os
from pathlib import Path
import re
import selectors
import subprocess
from time import monotonic

from sources import WITHHELD_FIELD, SourceError, ch_string, ch_window, instant, redact_credentials


_CENSUS_NAME = re.compile(r'census-([0-9]{4}-[0-9]{2}-[0-9]{2})\.jsonl')
_DECIMAL = re.compile(r'[0-9]+')
_ROW_LIMIT = 4_000
_WIRE_LIMIT = 2_000_000
_QUERY_LIMIT = 120_000
_CLIENT_TIMEOUT = 25
_PAGE_SIZE = 128
_COMPLETE_ROW_LIMIT = 8 * _ROW_LIMIT
# The bounded review must handle sessions on the scale of 100 MB, but not
# accumulate arbitrary amounts of evidence in memory before packet construction.
_COMPLETE_BYTE_LIMIT = 128 * 1024 * 1024
_METADATA_LIMIT = 4096
_FRAGMENT_BYTES = _WIRE_LIMIT // 5  # Two rows of hex still fit the local wire cap.
_MESSAGE_METADATA = ('host', 'session_id', 'raw_file', 'kind', 'role', 'tool_call_id', 'tool_name')
_MESSAGE_COLUMNS = ('host, session_id, raw_file, raw_line, seq, toString(ts, \'UTC\') AS ts, '
                    'kind, role, tool_call_id, tool_name')
_ROLES = {'assistant': 'assistant', 'user': 'user', 'tool_call': 'call', 'tool_result': 'tool'}
_ASYNC_ROLE = 'custom:async-result'


class _SessionError(Exception):
    """A safe reason to discard an entire session read."""


def _integer(value):
    if isinstance(value, str) and _DECIMAL.fullmatch(value):
        value = int(value)
    if type(value) is not int or value < 0:
        raise ValueError('expected a nonnegative integer')
    return value


def _identity(value):
    if not isinstance(value, str) or not value.strip() or '\0' in value:
        raise ValueError('expected a nonempty identifier')
    return value


def _stamp(value):
    if not isinstance(value, str):
        raise ValueError('expected a timestamp')
    return instant(value)


def _window(start, end):
    lo, hi = _stamp(start), _stamp(end)
    if lo >= hi:
        raise ValueError('require start < end')
    return lo, hi


def _utc_text(at):
    return at.isoformat().replace('+00:00', 'Z')


def _distinct_fields(pairs):
    row = {}
    for key, value in pairs:
        if key in row:
            raise ValueError('duplicate JSON field')
        row[key] = value
    return row


def _json_row(line):
    row = json.loads(line.decode('utf-8'), object_pairs_hook=_distinct_fields)
    if not isinstance(row, dict):
        raise ValueError('expected a JSON object')
    return row


def _census_index(paths, lo, hi):
    if lo.time() != time.min or hi.time() != time.min:
        raise ValueError('daily census bounds must be UTC midnights')
    expected = {(lo.date() + timedelta(days=offset)).isoformat() for offset in range((hi - lo).days)}
    by_day = {}
    for path in map(Path, paths):
        match = _CENSUS_NAME.fullmatch(path.name)
        if match is None or match[1] not in expected:
            raise ValueError('unexpected daily census filename')
        day = match[1]
        if day in by_day:
            raise ValueError(f'duplicate daily census for {day}')
        by_day[day] = path
    missing = sorted(expected - by_day.keys())
    if missing:
        raise ValueError(f'missing daily census for {", ".join(missing)}')
    return sorted(by_day.items())


def freeze(paths, seed, *, start, end, size=400):
    """Sample distinct (host, session_id) keys by SHA-256 of a compact UTF-8 JSON array.

    Input receipts identify the daily files by basename and hash their exact bytes.
    Counts come from all days for each sampled session; candidate counts are not used.
    """
    if not isinstance(seed, str) or not seed:
        raise ValueError('seed must be a nonempty string')
    if type(size) is not int or size <= 0:
        raise ValueError('size must be a positive integer')
    lo, hi = _window(start, end)
    inputs, totals = [], {}
    for day, path in _census_index(paths, lo, hi):
        digest, length, seen = hashlib.sha256(), 0, set()
        try:
            with path.open('rb') as stream:
                for number, line in enumerate(stream, 1):
                    digest.update(line)
                    length += len(line)
                    try:
                        row = _json_row(line)
                        key = _identity(row['host']), _identity(row['session_id'])
                        assistant, results = _integer(row['assistant']), _integer(row['results'])
                        _stamp(row['first_seen'])
                    except (KeyError, ValueError, RecursionError):
                        raise ValueError(f'malformed daily census for {day} at row {number}') from None
                    if key in seen:
                        raise ValueError(f'duplicate session in daily census for {day} at row {number}')
                    seen.add(key)
                    a, r = totals.get(key, (0, 0))
                    totals[key] = a + assistant, r + results
        except OSError:
            raise ValueError(f'cannot read daily census for {day}') from None
        inputs.append(dict(name=path.name, bytes=length, sha256=digest.hexdigest()))

    if len(totals) < size:
        raise ValueError(f'census population {len(totals)} is below sample size {size}')

    def priority(key):
        canonical = json.dumps([seed, *key], separators=(',', ':'), ensure_ascii=False).encode('utf-8')
        return hashlib.sha256(canonical).digest(), key

    chosen = heapq.nsmallest(size, totals, key=priority)
    return dict(seed=seed, start=_utc_text(lo), end=_utc_text(hi), population=len(totals), inputs=inputs,
                sessions=[dict(id=f'case-{number:03d}', host=host, session_id=session,
                               assistant=totals[host, session][0], results=totals[host, session][1])
                          for number, (host, session) in enumerate(chosen, 1)])


def _query(sql):
    if len(sql.encode('utf-8')) > _QUERY_LIMIT:
        raise _SessionError('oversize')
    # This is deliberately not tq_stream: the session reader needs both a local
    # read deadline and a wire-byte cap, even if tq or the server misbehaves.
    deadline = monotonic() + _CLIENT_TIMEOUT
    argv = ['tq', 'sql', sql, '--format', 'JSONEachRow']
    data = bytearray()
    with (selectors.DefaultSelector() as ready,
          subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                           stderr=subprocess.DEVNULL) as child):
        try:
            ready.register(child.stdout, selectors.EVENT_READ)
            while True:
                remaining = deadline - monotonic()
                if remaining <= 0 or not ready.select(remaining):
                    raise _SessionError('unreadable')
                block = os.read(child.stdout.fileno(), min(65_536, _WIRE_LIMIT + 1 - len(data)))
                if not block:
                    break
                data.extend(block)
                if len(data) > _WIRE_LIMIT:
                    raise _SessionError('oversize')
            if child.wait(timeout=max(0, deadline - monotonic())):
                raise _SessionError('unreadable')
        finally:
            if child.poll() is None:
                child.kill()
    if data and not data.endswith(b'\n'):
        raise _SessionError('incomplete_rows')
    if data.count(b'\n') > _ROW_LIMIT:
        raise _SessionError('oversize')
    return [_json_row(row) for row in data.split(b'\n')[:-1]]


def _limited(sql, limit=None):
    # A caller either checks an extra row or provides its own checked limit.
    # The production readonly profile permits these read limits, but not max_threads.
    if limit is None:
        limit = _ROW_LIMIT + 1
    return (f'{sql} LIMIT {limit} SETTINGS max_execution_time = 12, '
            "max_rows_to_read = 2000000, read_overflow_mode = 'throw'")


def _scope(key):
    return f'host = {ch_string(key[0])} AND session_id = {ch_string(key[1])}'


def _message_scope(key, start, end):
    return (f'{_scope(key)} AND {ch_window("messages.ts", start, end)} AND '
            "(kind IN ('assistant', 'user', 'tool_call', 'tool_result') OR "
            f"(kind = 'system' AND role = '{_ASYNC_ROLE}'))")


def _messages(key, start, end):
    return _query(_limited(
        f'SELECT {_MESSAGE_COLUMNS}, text FROM messages WHERE {_message_scope(key, start, end)}'))


def _coordinate(value):
    return (_integer(value) or None) if value is not None else None


def _tool_text(value):
    if value is not None and not isinstance(value, str):
        raise ValueError('expected string tool metadata')
    return value


def _normalize(rows, key, lo, hi, expected):
    if not rows:
        raise _SessionError('missing_rows')
    file = None
    messages, counts, seen = [], [0, 0], set()
    for source in rows:
        at = _stamp(source['ts'])
        if (source['host'], source['session_id']) != key or not lo <= at < hi:
            raise _SessionError('invalid_rows')
        raw_file = _identity(source['raw_file'])
        if file is not None and raw_file != file:
            raise _SessionError('ambiguous_rows')
        file = raw_file
        line = _integer(source['seq'])
        if not line:
            raise _SessionError('invalid_rows')
        if line in seen:
            raise _SessionError('ambiguous_rows')
        seen.add(line)
        source_role = source['role']
        if not isinstance(source_role, str):
            raise _SessionError('invalid_rows')
        kind = source['kind']
        # Harbor prefixes embedded roles with subagent names, which may contain colons.
        if source_role.startswith('subagent:'):
            scope, _, nested_role = source_role.rpartition(':')
            if scope != 'subagent':
                source_role = nested_role
        # Omp writes toolResult; other journal parsers write tool_result.
        if ((kind == 'assistant' and source_role != 'assistant')
                or (kind == 'tool_result' and source_role not in ('toolResult', 'tool_result'))):
            raise _SessionError('invalid_rows')
        role = ('tool' if kind == 'system' and source_role == _ASYNC_ROLE else _ROLES.get(kind))
        text = source['text']
        if role is None or not isinstance(text, str):
            raise _SessionError('invalid_rows')
        if text.startswith('[shaken'):
            raise _SessionError('incomplete_rows')
        row = dict(line=line, role=role, text=text)
        if raw_line := _coordinate(source.get('raw_line')):
            row['raw_line'] = raw_line
        for field in ('tool_call_id', 'tool_name'):
            if value := _tool_text(source.get(field)):
                row[field] = value
        messages.append(row)
        # Match the census kind predicates, not the review's broader tool role.
        counts[0] += kind == 'assistant'
        counts[1] += kind == 'tool_result'
    if expected is not None and tuple(counts) != expected:
        raise _SessionError('incomplete_rows')
    messages.sort(key=lambda row: row['line'])
    return messages, file


def _attach_commands(rows, key, file):
    targets = {'raw_line': {}, 'result_line': {}}
    for row in rows:
        if row['role'] not in ('call', 'tool') or 'raw_line' not in row or 'tool_call_id' not in row:
            continue
        position = row['raw_line'], row['tool_call_id']
        target = targets['raw_line' if row['role'] == 'call' else 'result_line']
        if position in target:
            raise _SessionError('ambiguous_rows')
        target[position] = row
    conditions = []
    for column, positions in targets.items():
        if positions:
            pairs = ', '.join(f'({line}, {ch_string(call_id)})' for line, call_id in positions)
            conditions.append(f'({column}, call_id) IN ({pairs})')
    if not conditions:
        return
    matches = _query(_limited(
        'SELECT host, session_id, raw_file, raw_line, result_line, call_id, command FROM calls '
        f'WHERE {_scope(key)} AND raw_file = {ch_string(file)} AND ({" OR ".join(conditions)})'))
    attached = set()
    for call in matches:
        if (call['host'], call['session_id'], call['raw_file']) != (*key, file):
            raise _SessionError('invalid_rows')
        call_id = _identity(call['call_id'])
        command = _tool_text(call['command'])
        matched = False
        for column, positions in targets.items():
            row = positions.get((_coordinate(call[column]), call_id))
            if row is None:
                continue
            matched = True
            if row['line'] in attached:
                raise _SessionError('ambiguous_rows')
            attached.add(row['line'])
            if command:
                row['command'] = command
        if not matched:
            raise _SessionError('invalid_rows')


def has_withheld_fields(rows):
    return any(WITHHELD_FIELD in row['text'] or WITHHELD_FIELD in row.get('command', '') for row in rows)


def _redacted_rows(rows):
    result = redact_credentials(rows)
    if has_withheld_fields(result):
        raise _SessionError('withheld_field')
    return result


def load_session(entry, *, start, end, max_bytes=200_000):
    """Return original message ordinals and redacted text, or no rows and a safe reason.

    An exact call match can add command metadata, but cannot supply missing text.
    Host and file identifiers used to scope the read are not returned.
    """
    try:
        lo, hi = _window(start, end)
        key = _identity(entry['host']), _identity(entry['session_id'])
        expected = _integer(entry['assistant']), _integer(entry['results'])
        if type(max_bytes) is not int or max_bytes <= 0:
            raise ValueError('expected a positive byte limit')
    except (KeyError, TypeError, ValueError):
        return dict(rows=[], reason='invalid_input')

    try:
        if sum(expected) > _ROW_LIMIT:
            raise _SessionError('oversize')
        rows, file = _normalize(_messages(key, start, end), key, lo, hi, expected)
        _attach_commands(rows, key, file)
        # Bound both the original contents and the returned JSON, including any
        # expansion due to credential redaction or escaping.
        if sum(len(row['text'].encode('utf-8')) + len(row.get('command', '').encode('utf-8'))
               for row in rows) > max_bytes:
            raise _SessionError('oversize')
        rows = _redacted_rows(rows)
        size = len(json.dumps(rows, ensure_ascii=False, separators=(',', ':')).encode('utf-8'))
        if size > max_bytes:
            raise _SessionError('oversize')
    except _SessionError as exc:
        return dict(rows=[], reason=exc.args[0])
    except (SourceError, OSError, subprocess.SubprocessError):
        return dict(rows=[], reason='unreadable')
    except (KeyError, TypeError, ValueError, RecursionError):
        return dict(rows=[], reason='invalid_rows')
    return dict(rows=rows, reason=None)


def _message_index(where, after):
    cursor = '' if after is None else f' AND seq > {after}'
    metadata_size = ' + '.join(f"length(ifNull(messages.{name}, ''))" for name in _MESSAGE_METADATA)
    rows = _query(_limited(
        f'SELECT seq, length(messages.text) AS text_bytes, {metadata_size} AS metadata_bytes '
        f'FROM messages WHERE {where}{cursor} ORDER BY seq', _PAGE_SIZE + 1))
    return [tuple(_integer(row[field]) for field in ('seq', 'text_bytes', 'metadata_bytes')) for row in rows]


def _fragmented_text(where, line, size):
    data = bytearray()
    for offset in range(0, size, _FRAGMENT_BYTES):
        length = min(_FRAGMENT_BYTES, size - offset)
        fragment = _query(_limited(
            f'SELECT seq, length(messages.text) AS text_bytes, '
            f'hex(substring(messages.text, {offset + 1}, {length})) AS text_hex '
            f'FROM messages WHERE {where} AND seq IN ({line})', 2))
        if len(fragment) != 1:
            raise _SessionError('ambiguous_rows' if fragment else 'incomplete_rows')
        row = fragment[0]
        if _integer(row['seq']) != line or _integer(row['text_bytes']) != size:
            raise _SessionError('incomplete_rows')
        if not isinstance(row['text_hex'], str) or len(row['text_hex']) != 2 * length:
            raise _SessionError('incomplete_rows')
        chunk = bytes.fromhex(row['text_hex'])
        if len(chunk) != length:
            raise _SessionError('incomplete_rows')
        data.extend(chunk)
    return data.decode('utf-8')


def _message_payload(where, index, *, fragmented=False):
    positions = ', '.join(str(row[0]) for row in index)
    text = "'' AS text" if fragmented else 'text'
    rows = _query(_limited(
        f'SELECT {_MESSAGE_COLUMNS}, {text} FROM messages '
        f'WHERE {where} AND seq IN ({positions}) ORDER BY seq', len(index) + 1))
    if len(rows) != len(index):
        raise _SessionError('ambiguous_rows' if len(rows) > len(index) else 'incomplete_rows')
    for (line, size, metadata_size), row in zip(index, rows):
        if _integer(row['seq']) != line or 'raw_line' not in row:
            raise _SessionError('incomplete_rows')
        actual_metadata_size = sum(len((_tool_text(row[field]) or '').encode('utf-8'))
                                   for field in _MESSAGE_METADATA)
        if actual_metadata_size != metadata_size:
            raise _SessionError('incomplete_rows')
        text = _tool_text(row['text'])
        if text is None or len(text.encode('utf-8')) != (0 if fragmented else size):
            raise _SessionError('incomplete_rows')
        if fragmented:
            row['text'] = _fragmented_text(where, line, size)
    return rows


def _read_message_page(where, index):
    page, batch, cost = [], [], 0
    for item in index:
        _, text_size, metadata_size = item
        if metadata_size > _METADATA_LIMIT:
            raise _SessionError('incomplete_rows')
        # A JSON escape can use six bytes per input byte; reserve room for
        # column names, timestamps and coordinates separately.
        row_cost = 6 * (text_size + metadata_size) + 512
        if batch and cost + row_cost > _WIRE_LIMIT:
            page.extend(_message_payload(where, batch))
            batch, cost = [], 0
        if row_cost > _WIRE_LIMIT:
            page.extend(_message_payload(where, [item], fragmented=True))
        else:
            batch.append(item)
            cost += row_cost
    if batch:
        page.extend(_message_payload(where, batch))
    return page


def _attach_page_commands(rows, key, file):
    try:
        _attach_commands(rows, key, file)
    except _SessionError as exc:
        if exc.args != ('oversize',):
            raise
        # A dense page can hit the wire or SQL cap even though every exact
        # lookup fits on its own. A command that cannot fit is not optional.
        if len(rows) == 1:
            raise _SessionError('incomplete_rows') from None
        middle = len(rows) // 2
        _attach_page_commands(rows[:middle], key, file)
        _attach_page_commands(rows[middle:], key, file)


def _complete_rows(key, start, end, lo, hi, expected):
    where = _message_scope(key, start, end)
    summary = _query(_limited(
        'SELECT count() AS total_rows, sum(length(messages.text)) AS total_text_bytes '
        f'FROM messages WHERE {where}', 1))
    if len(summary) != 1:
        raise _SessionError('incomplete_rows')
    total = _integer(summary[0]['total_rows'])
    text_bytes = _integer(summary[0]['total_text_bytes'])
    if not total:
        raise _SessionError('missing_rows')
    if total > _COMPLETE_ROW_LIMIT or text_bytes > _COMPLETE_BYTE_LIMIT:
        raise _SessionError('oversize')

    rows, targets, counts = [], set(), [0, 0]
    after = lookahead = file = None
    seen_bytes = stored_bytes = 0
    while len(rows) < total:
        index = _message_index(where, after)
        if len(index) != min(total - len(rows), _PAGE_SIZE + 1):
            raise _SessionError('incomplete_rows')
        previous = after or 0
        for line, _, _ in index:
            if line <= previous:
                raise _SessionError('ambiguous_rows' if line == previous and line else 'invalid_rows')
            previous = line
        # The row beyond the page must be the first row of the next page.
        # Checking it before advancing also exposes a repeated boundary sequence.
        if lookahead is not None and index[0] != lookahead:
            raise _SessionError('incomplete_rows')
        lookahead = index[_PAGE_SIZE] if len(index) > _PAGE_SIZE else None
        index = index[:_PAGE_SIZE]
        seen_bytes += sum(row[1] for row in index)
        if seen_bytes > text_bytes:
            raise _SessionError('incomplete_rows')
        source = _read_message_page(where, index)
        page, page_file = _normalize(source, key, lo, hi, None)
        if file is not None and page_file != file:
            raise _SessionError('ambiguous_rows')
        file = page_file
        for row in source:
            counts[0] += row['kind'] == 'assistant'
            counts[1] += row['kind'] == 'tool_result'
        for row in page:
            if row['role'] in ('call', 'tool') and 'raw_line' in row and 'tool_call_id' in row:
                position = row['role'], row['raw_line'], row['tool_call_id']
                if position in targets:
                    raise _SessionError('ambiguous_rows')
                targets.add(position)
        _attach_page_commands(page, key, file)
        redacted = _redacted_rows(page)
        for original, safe in zip(page, redacted):
            stored_bytes += max(
                sum(len(value.encode('utf-8')) for value in row.values() if isinstance(value, str))
                for row in (original, safe))
        if stored_bytes > _COMPLETE_BYTE_LIMIT:
            raise _SessionError('oversize')
        rows.extend(redacted)
        after = index[-1][0]
    if tuple(counts) != expected or seen_bytes != text_bytes:
        raise _SessionError('incomplete_rows')
    return rows


def load_complete_session(entry, *, start, end):
    """Return every citable row in the window, or no rows and a safe UNKNOWN reason."""
    try:
        lo, hi = _window(start, end)
        key = _identity(entry['host']), _identity(entry['session_id'])
        expected = _integer(entry['assistant']), _integer(entry['results'])
    except (KeyError, TypeError, ValueError):
        return dict(rows=[], reason='invalid_input')
    try:
        if sum(expected) > _COMPLETE_ROW_LIMIT:
            raise _SessionError('oversize')
        rows = _complete_rows(key, start, end, lo, hi, expected)
    except _SessionError as exc:
        return dict(rows=[], reason=exc.args[0])
    except (SourceError, OSError, subprocess.SubprocessError):
        return dict(rows=[], reason='unreadable')
    except (KeyError, TypeError, ValueError, RecursionError):
        return dict(rows=[], reason='invalid_rows')
    return dict(rows=rows, reason=None)
