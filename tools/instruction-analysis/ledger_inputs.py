"""Read recorded instructions, not the files or settings that would be read today."""

import io
import json
import math
import os
import re
import stat
import time
from collections import Counter, defaultdict
from itertools import islice
from pathlib import Path

from episodes import TURN_START, LegionSessions
from sources import (SourceError, ch_string, incomplete_instruction_text, instant, psql_variables,
                     redact_credentials, sql_time, stream_rows, tq_stream)


_INVENTORY_PAGE = 500
_MAX_STORE_ROWS = 200_000
_MAX_STORE_BATCH_TEXT = 32 * 1024 * 1024
_MAX_STORE_FIELD = 1024 * 1024
_MAX_SKILL_RESULT = 64 * 1024
_RESULT_PAGE = 1000
# One record's memory bound. A journal of any size streams one record at a time, and an
# over-long record is a history gap, not the end of the read.
_MAX_JOURNAL_LINE = 4 * 1024 * 1024
_JOURNAL_READ_BLOCK = 64 * 1024
# Parts that psql holds at once while it reads a Legion journal through a cursor.
_LEGION_FETCH_PARTS = 16
# How much of a record the parse cannot take whole is read to tell its kind.
_RECORD_HEAD = 64 * 1024
_HEAD_TYPE = re.compile(rb'\A\{\s*"type"\s*:\s*"([^"\\]+)"')
_HEAD_ROLE = re.compile(rb'"message"\s*:\s*\{\s*"role"\s*:\s*"([^"\\]+)"')
_HEAD_TIMESTAMP = re.compile(rb'"timestamp"\s*:\s*"([^"\\]+)"')
_REGISTRY_FIELDS = ("host, session_id, path AS raw_file, toString(started_at, 'UTC') AS started_at, "
                    "role, cwd, parent_session")
_STORE_LIMITS = ' SETTINGS max_execution_time = 60'
_DIRECT_SKILL_ROLE = 'custom:skill-prompt'
_DIRECT_SKILL_FILE = 'journal://custom/skill-prompt'
_SKILL_HEADER = re.compile(r'\A\[Skill file: ([^\r\n]+)\]\r?\n')
_SKILL_SEPARATOR = r'\r?\n\r?\n---\r?\n\r?\n'
_SKILL_SUFFIX = r'(?=\r?\nUser: |\r?\n?\Z)'
_AUTOLOAD_FOOTER = re.compile(_SKILL_SEPARATOR + r'Skill: ((?:/|[A-Za-z]:[/\\]|\\\\)[^\r\n]+)' + _SKILL_SUFFIX)
_INVOCATION_HEADER = re.compile(
    r'\A\[IMPORTANT: User invoked the "[^"\r\n]+" skill; follow its instructions\. Full skill below\.\]\r?\n\r?\n')
_INVOCATION_FOOTER = re.compile(
    _SKILL_SEPARATOR + r'\[Skill directory: [^\r\n]+\]\r?\n' + re.escape(
        'Resolve relative paths in this skill (e.g. `scripts/foo.js`, `templates/config.yaml`) against '
        'this absolute directory; read referenced assets and templates; run scripts with the terminal '
        'tool when skill instructions call for it.') + _SKILL_SUFFIX)
_READ_LINE = r'(?:[Ll]?[0-9]+(?:(?:-|\.\.)(?:[Ll]?[0-9]+)?|\+[Ll]?[0-9]+)?|-[0-9]+)'
_READ_LINES = rf'{_READ_LINE}(?:,:?{_READ_LINE})*'
_SKILL_FILE_READ = (rf'(?:^|[/\\])SKILL\.md'
                    rf'(?::(?:(?i:raw)(?::{_READ_LINES})?|{_READ_LINES}(?::(?i:raw))?|(?i:conflicts|img)))?$')
_RESET = 'reset_boundary'
_PRUNED = re.compile(r'^\[(?:shaken\b|pruned\b|Showing lines \d+-\d+ of \d+\. Use |'
                     r'\d+ more lines in file\b)', re.I | re.M)


class _StoreLimit(SourceError):
    """The local evidence budget, not a failure of the query itself."""


def _chunks(values, size):
    values = iter(values)
    while batch := list(islice(values, size)):
        yield batch


def _tuple(value):
    return '(' + ', '.join(ch_string(item) if isinstance(item, str) else str(item)
                           for item in value) + ')'


def _in(columns, keys):
    return f'{columns} IN (' + ', '.join(map(_tuple, keys)) + ')'


def _keys_filter(keys, path='raw_file'):
    return _in(f'(host, session_id, {path})', keys)


def _key(row):
    return row['host'], row['session_id'], row.get('raw_file') or row['path']

def _baseline(row):
    return {field: value for field in ('started_at', 'role', 'cwd', 'parent_session')
            if isinstance(value := row.get(field), str) and value.strip() and
            '[redacted ' not in value and redact_credentials(value) == value}


def _target_inventory(keys, query, batch_size):
    for batch in _chunks(keys, batch_size):
        registry = {_key(row): _baseline(row) for row in _query(
            query, f'SELECT {_REGISTRY_FIELDS} FROM sessions_latest WHERE {_keys_filter(batch, "path")}')}
        yield from ((key, registry.get(key)) for key in batch)



def _query(query, sql):
    yield from query(sql + _STORE_LIMITS)


def _inventory(start, end, hosts, query):
    names = ', '.join(map(ch_string, sorted(hosts)))
    where = (f"format = 'omp' AND host IN ({names}) AND notEmpty(path) AND "
             f"started_at < toDateTime64('{sql_time(end)}', 6, 'UTC') AND "
             f"ifNull(ended_at, started_at) >= toDateTime64('{sql_time(start)}', 6, 'UTC')")
    cursor = ''
    while True:
        page = list(_query(query, f'SELECT {_REGISTRY_FIELDS} FROM sessions_latest '
                           f'WHERE {where}{cursor} ORDER BY host, session_id, path LIMIT {_INVENTORY_PAGE}'))
        yield from ((_key(row), _baseline(row)) for row in page)
        if len(page) < _INVENTORY_PAGE:
            return
        cursor = f' AND (host, session_id, path) > {_tuple(_key(page[-1]))}'


def _field(column, limit=_MAX_STORE_FIELD):
    return f'if(length({column}) <= {limit}, {column}, NULL)'


def _before(column, end):
    return f"({column} IS NULL OR {column} < toDateTime64('{sql_time(end)}', 6, 'UTC'))"


def _store(keys, end, query, registered):
    wanted = set(keys)
    where = _keys_filter(keys)
    inventory = wanted.intersection(registered)
    contexts, messages, calls, results, system = (defaultdict(list) for _ in range(5))
    rows_left = _MAX_STORE_ROWS
    text_left = _MAX_STORE_BATCH_TEXT
    bodies = {}

    def collect(sql, entries, accept=lambda _: True):
        nonlocal rows_left, text_left
        for row in _query(query, f'{sql} LIMIT {_MAX_STORE_ROWS + 1}'):
            rows_left -= 1
            for field in ('text', 'payload'):
                if value := row.get(field):
                    if value not in bodies:
                        bodies[value] = value
                        text_left -= len(value.encode('utf-8'))
                    row[field] = bodies[value]
            if rows_left < 0 or text_left < 0:
                raise _StoreLimit
            if (key := _key(row)) in wanted and accept(row):
                inventory.add(key)
                entries[key].append(row)

    context_fields = 'host, session_id, raw_file, raw_line, ts, kind, ' \
                     'entry_id, parent_id, block_index, digest'
    collect(f'SELECT {context_fields}, {_field("payload")} AS payload '
            f'FROM system_prompts FINAL WHERE {where} AND {_before("ts", end)}', contexts)
    summary = _field("JSONExtractString(payload,'summary')")
    collect(f'''SELECT {context_fields}, multiIf(
                kind = 'compaction', toJSONString(map('firstKeptEntryId',
                                                    JSONExtractString(payload,'firstKeptEntryId'),
                                                    'summary', if(JSONType(payload,'summary') = 'String', {summary}, NULL))),
                kind = 'experiments', {_field('payload')}, NULL) AS payload
            FROM omp_context_entries FINAL WHERE {where} AND {_before('ts', end)}
            AND kind IN ('compaction', 'experiments', 'assistant-tools', '{_RESET}')''', contexts)

    collect(f"SELECT host, session_id, raw_file, raw_line, toString(min(m.ts), 'UTC') AS ts, "
            f"'assistant' AS kind FROM messages AS m WHERE {where} AND {_before('m.ts', end)} "
            "AND m.kind IN ('assistant','thinking','tool_call') GROUP BY host, session_id, raw_file, raw_line",
            messages, lambda row: row['kind'] in TURN_START)
    read_path = "JSONExtractString(ifNull(command,''),'path')"
    collect(f"SELECT host, session_id, raw_file, raw_line, toString(started_at, 'UTC') AS ts, "
            f"call_id, result_line, is_error, {read_path} AS skill_path "
            f"FROM calls WHERE {where} AND {_before('started_at', end)} AND {_before('ended_at', end)} "
            f"AND tool = 'read' AND (startsWith({read_path}, 'skill://') "
            f"OR match({read_path}, {ch_string(_SKILL_FILE_READ)})) "
            "AND raw_line > 0", calls)
    collect("SELECT host, session_id, raw_file, raw_line, ts, role, "
            f"if(role = '{_DIRECT_SKILL_ROLE}', {_field('text')}, NULL) AS text "
            f"FROM messages WHERE {where} AND kind = 'system' "
            f"AND role IN ('{_DIRECT_SKILL_ROLE}', 'compaction', '{_RESET}') AND {_before('ts', end)}",
            system, lambda row: row.get('role') in {_DIRECT_SKILL_ROLE, 'compaction', _RESET})

    positions = sorted({(*key, r['result_line']) for key, rows in calls.items() for r in rows
                        if _successful_read(r)})
    for page in _chunks(positions, _RESULT_PAGE):
        file_lines = defaultdict(list)
        for host, session_id, raw_file, line in page:
            file_lines[host, session_id, raw_file].append(str(line))
        exact = ' OR '.join(f'((host, session_id, raw_file) = {_tuple(key)} AND '
                            f'raw_line IN ({", ".join(lines)}))' for key, lines in file_lines.items())
        collect("SELECT host, session_id, raw_file, raw_line, ts, kind, "
                f'tool_call_id, {_field("text", _MAX_SKILL_RESULT)} AS text FROM messages WHERE '
                f"kind = 'tool_result' AND ({exact}) "
                f"AND {_before('ts', end)}", results, lambda row: row['kind'] == 'tool_result')
    return inventory, contexts, messages, calls, results, system


def _store_batches(batches, end, query):
    for records in batches:
        registry = {key: baseline for key, baseline in records if baseline is not None}
        pending = [[key for key, _ in records]]
        while pending:
            batch = pending.pop()
            try:
                stored = _store(batch, end, query, registry)
            except _StoreLimit:
                stored = None
            if stored is not None or len(batch) == 1:
                yield batch, registry, stored
            else:
                middle = len(batch) // 2
                pending.extend((batch[middle:], batch[:middle]))


def _event(kind, line, ts, record=None, **fields):
    event = dict(kind=kind, line=line, ts=ts, **fields)
    if record and record.get('entry_id'):
        event['entry_id'] = record['entry_id']
        if 'parent_id' in record:
            event['parent_id'] = record['parent_id']
    return event


def _json(payload):
    if payload is not None:
        try:
            return json.loads(payload)
        except (TypeError, ValueError, RecursionError):
            pass
    return None


def _digest(value):
    return value if isinstance(value, str) and value.strip() and not incomplete_instruction_text(value) else None


def _blocks(blocks):
    return (isinstance(blocks, list) and bool(blocks) and
            all(isinstance(block, str) and not incomplete_instruction_text(block) for block in blocks))


def _redact_blocks(blocks):
    return [redact_credentials(block) for block in blocks]


def _retained_summary(summary):
    if (not isinstance(summary, str) or len(summary) > _MAX_STORE_FIELD or
            incomplete_instruction_text(summary) or _PRUNED.search(summary)):
        return {}
    try:
        if len(summary.encode('utf-8')) <= _MAX_STORE_FIELD and redact_credentials(summary) == summary:
            return {'retained_instruction_text': summary}
    except UnicodeEncodeError:
        pass
    return {}


def _override(data):
    if not isinstance(data, dict):
        return False
    features = data.get('features')
    override = features.get('system_prompt_override') if isinstance(features, dict) else None
    return (data.get('systemPromptOverride') is True or
            isinstance(override, dict) and override.get('on') is True)


def _successful_read(row):
    line, result_line = row.get('raw_line'), row.get('result_line')
    return (row.get('is_error') is False and isinstance(result_line, int) and
            isinstance(line, int) and 0 < line < result_line)


def _skill_result(path, text, line, ts, record=None):
    match = _SKILL_HEADER.match(text) if isinstance(text, str) else None
    if not match or _PRUNED.search(text[match.end():]) or incomplete_instruction_text(text):
        return _event('skill_gap', line, ts, record,
                      file=redact_credentials(match[1] if match else path))
    return _event('skill', line, ts, record, file=redact_credentials(match[1]),
                  text=redact_credentials(text[match.end():]))


def _direct_path(details):
    path = details.get('path') if isinstance(details, dict) else None
    return path if isinstance(path, str) and path.strip() else None


def _direct_skill(text, line, ts, record=None, *, path=None):
    body = text
    if isinstance(text, str):
        header = _INVOCATION_HEADER.match(text)
        if header:
            footers = _INVOCATION_FOOTER.finditer(text, header.end())
            if (footer := next(footers, None)) and path and next(footers, None) is None:
                body = text[header.end():footer.start()]
            else:
                body = None
        else:
            footers = _AUTOLOAD_FOOTER.finditer(text)
            if footer := next(footers, None):
                if (path is None or path == footer[1]) and next(footers, None) is None:
                    path = path or footer[1]
                    body = text[:footer.start()]
                else:
                    body = None
    file = redact_credentials(path or _DIRECT_SKILL_FILE)
    if not body or _PRUNED.search(body) or incomplete_instruction_text(body):
        return _event('skill_gap', line, ts, record, file=file, provenance=_DIRECT_SKILL_ROLE)
    return _event('skill', line, ts, record, file=file, text=redact_credentials(body), provenance=_DIRECT_SKILL_ROLE)


def _store_skills(calls, results):
    replies = defaultdict(set)
    for row in results:
        replies[row.get('tool_call_id'), row['raw_line']].add((row.get('text'), row.get('ts')))
    cached, events = {}, {}
    for row in calls:
        if not _successful_read(row):
            continue
        line = row['result_line']
        key = (row['call_id'], line)
        matches = replies[key]
        text, ts = next(iter(matches)) if len(matches) == 1 else (None, None)
        path = row['skill_path']
        body_key = (path, text)
        if body_key not in cached:
            cached[body_key] = _skill_result(path, text, line, ts)
        events[key] = {**cached[body_key], 'line': line, 'ts': ts or row.get('ts'),
                       'tool_call_id': row['call_id']}
    return list(events.values())


def _store_events(context, messages, calls, results):
    groups = defaultdict(list)
    for row in context:
        if row['raw_line'] > 0:
            groups[row['raw_line'], row['entry_id'], row['kind']].append(row)
    events, kept, identities, experiments = [], {}, {}, {}
    for (line, entry_id, kind), rows in groups.items():
        indexes = {row['block_index']: row for row in rows}
        meta = indexes.get(-1)
        row = meta or rows[0]
        payload = _json(row.get('payload')) if meta else None
        ts = row.get('ts')
        if kind == 'assistant-tools':
            identities[line] = row
        elif kind == 'experiments':
            experiments[line] = _override(payload)
            if entry_id:
                events.append(_event('link', line, ts, row))
        elif kind == _RESET:
            events.append(_event('reset', line, ts, row))
        elif kind == 'compaction':
            boundary = payload.get('firstKeptEntryId') if isinstance(payload, dict) else None
            if isinstance(boundary, str) and boundary:
                kept[line] = boundary
            summary = payload.get('summary') if isinstance(payload, dict) else None
            events.append(_event('compaction', line, ts, row, first_kept_line=None,
                                 **_retained_summary(summary)))
        else:
            digest = _digest(row.get('digest'))
            if isinstance(payload, dict):
                digest = digest or _digest(payload.get('digest'))
            if kind == 'system-prompt':
                parts = sorted(index for index in indexes if index >= 0)
                blocks = [_json(indexes[index].get('payload')) for index in parts]
                if (isinstance(payload, dict) and len(indexes) == len(rows) and
                        parts == list(range(len(parts))) and _blocks(blocks)):
                    events.append(_event('prompt', line, ts, row, blocks=_redact_blocks(blocks),
                                         **({'digest': digest} if digest else {})))
                    continue
                if any(isinstance(block, str) and incomplete_instruction_text(block) for block in blocks):
                    events.append(_event('prompt_gap', line, ts, row))
                    continue
            if kind == 'system-prompt-digest':
                digest = digest or _digest(payload)
            if digest:
                events.append(_event('digest', line, ts, row, digest=digest))
            else:
                events.append(_event('prompt_gap', line, ts, row))
    lines = {}
    for row in messages:
        line = row['raw_line']
        if line > 0 and (line not in lines or not lines[line]):
            lines[line] = row.get('ts')
    active, changes = False, iter(sorted(experiments.items()))
    change = next(changes, None)
    for line, ts in sorted(lines.items()):
        while change is not None and change[0] < line:
            active = change[1]
            change = next(changes, None)
        events.append(_event('turn', line, ts, identities.get(line),
                             **({'experiment_unresolved': True} if active else {})))
    events.extend(_store_skills(calls, results))
    return events, kept


def _kept_lines(prepared, query):
    unresolved = set()
    for (host, _, raw_file), (events, kept) in prepared.items():
        lines = {e['entry_id']: e['line'] for e in events if e.get('entry_id')}
        for entry_id in kept.values():
            if entry_id not in lines:
                unresolved.add((host, raw_file, entry_id))
    receipts = defaultdict(set)
    for batch in _chunks(sorted(unresolved), 50):
        for row in _query(query, 'SELECT host, raw_file, source_entry_id, raw_line FROM line_receipts '
                          f'WHERE {_in("(host, raw_file, source_entry_id)", batch)} '
                          'GROUP BY host, raw_file, source_entry_id, raw_line'):
            receipts[row['host'], row['raw_file'], row['source_entry_id']].add(row['raw_line'])
    for (host, _, raw_file), (events, kept) in prepared.items():
        lines = {e['entry_id']: e['line'] for e in events if e.get('entry_id')}
        for event in events:
            entry_id = kept.get(event['line']) if event['kind'] == 'compaction' else None
            if not entry_id:
                continue
            eligible = receipts.get((host, raw_file, entry_id), set())
            line = lines.get(entry_id) or (next(iter(eligible)) if len(eligible) == 1 else None)
            if line is not None and 0 < line < event['line']:
                event['first_kept_line'] = line


def _raw_tool_text(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list) and len(content) == 1:
        block = content[0]
        if isinstance(block, dict) and block.get('type') == 'text':
            return block.get('text')
    return None


def _raw_call_paths(message):
    content = message.get('content')
    for part in content if isinstance(content, list) else ():
        if not isinstance(part, dict) or part.get('type') != 'toolCall' or part.get('name') != 'read':
            continue
        args = part.get('arguments')
        path = args.get('path') if isinstance(args, dict) else None
        if (isinstance(path, str) and (path.startswith('skill://') or re.search(_SKILL_FILE_READ, path))
                and _digest(part.get('id'))):
            yield part['id'], path


def _patch_number(value):
    try:
        return type(value) in (int, float) and math.isfinite(value)
    except OverflowError:
        return False


def _patch_content(value):
    return isinstance(value, str) or isinstance(value, list) and all(
        isinstance(block, dict) and isinstance(block.get('type'), str) and
        (block['type'] != 'text' or isinstance(block.get('text'), str)) and
        (block['type'] != 'image' or isinstance(block.get('data'), str)) for block in value)


_COMPACTION_PATCH_FIELDS = ('warning', 'tokensAfter', 'preserveData')
_ASSISTANT_PATCH_FIELDS = ('retryRecovery', 'continued', 'contextSnapshot', 'elidedOutputTokens')
_ENTRY_PATCH_CHECKS = dict(warning=lambda v: isinstance(v, str), tokensAfter=_patch_number,
                          preserveData=lambda v: isinstance(v, dict), content=_patch_content)
_MESSAGE_PATCH_CHECKS = dict(retryRecovery=lambda v: isinstance(v, dict), continued=lambda v: v is True,
                            contextSnapshot=lambda v: isinstance(v, dict), elidedOutputTokens=_patch_number,
                            prunedAt=_patch_number, content=_patch_content)


def _patch_fields(fields, checks):
    return isinstance(fields, dict) and all(key not in fields or valid(fields[key])
                                            for key, valid in checks.items())


def _skill_patch_targets(kind, data, ids, observed):
    """Find previously delivered skill text that a persisted maintenance record replaces."""
    if not isinstance(data, dict):
        return
    if kind == 'tool_result_prune':
        results = data.get('results')
        if not isinstance(results, list) or not all(
                isinstance(r, dict) and isinstance(r.get('entryId'), str) and
                isinstance(r.get('notice'), str) and type(r.get('prunedAt')) in (int, float) for r in results):
            return
        for result in results:
            entry_id = result['entryId']
            target, _ = observed.get(entry_id, (None, None))
            if target and ids[entry_id] == target['line'] and 'tool_call_id' in target:
                yield entry_id
        return
    patches = data.get('patches')
    if not isinstance(patches, list) or not all(
            isinstance(p, dict) and isinstance(p.get('entryId'), str) and
            ('entry' not in p or _patch_fields(p['entry'], _ENTRY_PATCH_CHECKS)) and
            ('message' not in p or _patch_fields(p['message'], _MESSAGE_PATCH_CHECKS)) for p in patches):
        return
    replacements = {}
    pruned = set()
    for patch in patches:
        entry_id = patch['entryId']
        target, _ = observed.get(entry_id, (None, None))
        if not target or ids[entry_id] != target['line']:
            continue
        entry_fields, message_fields = patch.get('entry', {}), patch.get('message', {})
        if 'tool_call_id' in target:
            content = message_fields.get('content')
            if ('content' in entry_fields or
                    any(key in entry_fields for key in _COMPACTION_PATCH_FIELDS) or
                    any(key in message_fields for key in _ASSISTANT_PATCH_FIELDS) or
                    ('content' in message_fields and not isinstance(content, list))):
                continue
            if 'prunedAt' in message_fields:
                pruned.add(entry_id)
                replacements.setdefault(entry_id, None)
            elif 'content' in message_fields:
                replacements[entry_id] = _raw_tool_text(content)
        elif ('content' in entry_fields and 'message' not in patch and
              not any(key in entry_fields for key in _COMPACTION_PATCH_FIELDS)):
            replacements[entry_id] = _raw_tool_text(entry_fields['content'])
    for entry_id, text in replacements.items():
        if entry_id in pruned:
            yield entry_id
            continue
        target, path = observed[entry_id]
        if 'tool_call_id' in target:
            patched = _skill_result(target['file'], text, target['line'], target['ts'])
        else:
            patched = _direct_skill(text, target['line'], target['ts'], path=path)
        if (patched.get('file'), patched.get('text')) != (target['file'], target['text']):
            yield entry_id


def _raw_provider_call(message):
    content = message.get('content')
    return (isinstance(content, str) and bool(content) or
            isinstance(content, list) and any(isinstance(part, dict) and
                part.get('type') in ('text', 'thinking', 'toolCall') for part in content) or
            any(message.get(field) for field in ('responseId', 'requestControls', 'requestCapture')))


def _capture(message):
    value = message.get('requestCapture')
    if not isinstance(value, dict):
        return None
    if value.get('status') == 'CAPTURED' and _digest(value.get('turnId')) and _digest(value.get('manifest')):
        return redact_credentials({key: value[key] for key in ('status', 'turnId', 'manifest')})
    if value.get('status') == 'UNCAPTURED' and isinstance(value.get('reason'), str):
        return redact_credentials({key: value[key] for key in ('status', 'reason')})
    return None


def _recover_store_text(raw_events, store_events):
    """Fill a digest-only entry, but never replace text removed from live context."""
    stored = {e['line']: e for e in store_events if e['kind'] == 'prompt'}
    for event in raw_events:
        evidence = stored.get(event['line'])
        if not evidence:
            continue
        if event['kind'] == 'digest' and evidence['kind'] == 'prompt':
            if (event.get('entry_id') == evidence.get('entry_id') and
                    event['digest'] == evidence.get('digest')):
                event.update(kind='prompt', blocks=evidence['blocks'])
    return raw_events


def _journal_lines(stream):
    """Every physical line of the journal, with no total byte or line cap.

    Memory holds one record: a record over the per-line limit is read past in blocks and
    yielded as None with its first bytes, so its line number still counts and its kind
    can still be read.
    """
    for line, data in enumerate(iter(lambda: stream.readline(_MAX_JOURNAL_LINE + 1), b''), 1):
        if len(data) <= _MAX_JOURNAL_LINE:
            yield line, data, None
        else:
            head = data[:_RECORD_HEAD]
            while data and not data.endswith(b'\n'):
                data = stream.readline(_JOURNAL_READ_BLOCK)
            yield line, None, head


def _cut_record(head):
    """Read a record the parse cannot take whole: (is a provider call, its timestamp or None).

    The journal writes each entry's type, then its timestamp, then its message's role, before
    any content. A blank line is no call. A head that shows neither gives (None, None): the
    record could be a call, so a later turn's number would be a guess.
    """
    if not head.strip():
        return False, None
    entry = _HEAD_TYPE.match(head)
    if not entry:
        return None, None
    if entry[1] != b'message':
        return False, None
    role = _HEAD_ROLE.search(head)
    if not role:
        return None, None
    if role[1] != b'assistant':
        return False, None
    stamp = _HEAD_TIMESTAMP.search(head, 0, role.start())
    try:
        ts = stamp[1].decode() if stamp else None
        instant(ts) if ts else None
    except (UnicodeDecodeError, ValueError):
        ts = None
    return True, ts


def _raw_events(stream, session_id, end, anchors, turn_times, skill_attempts):
    events, ids, parents, overrides = [], {}, {}, {}
    calls = defaultdict(list)
    observed_skills = {}
    errors, skipped, unknown = Counter(), set(), set()
    last_line, header_line, header_seen = 0, 1, False

    def skip(line, reason, call=False, ts=None):
        """Make the line a history gap. A provider call still counts as a turn, store row or not.

        A call of None is a record that might be a provider call: no later turn can be numbered.
        """
        if not header_seen:
            raise SourceError(f'raw journal {reason}')
        errors[reason] += 1
        skipped.add(line)
        events.append(_event('history_gap', line, None))
        if line in turn_times or call:
            events.append(_event('turn', line, turn_times.get(line, ts), experiment_unresolved=True))
        elif call is None:
            unknown.add(line)

    def assistant_call(entry):
        message = entry.get('message') if entry.get('type') == 'message' else None
        return isinstance(message, dict) and message.get('role') == 'assistant' and _raw_provider_call(message)

    for line, data, head in _journal_lines(stream):
        last_line = line
        if data is None:
            skip(line, 'contains a record over the per-line safety limit', *_cut_record(head))
            continue
        try:
            entry = json.loads(data)
        except (ValueError, RecursionError):
            skip(line, 'contains invalid JSON Lines', *_cut_record(data[:_RECORD_HEAD]))
            continue
        if not isinstance(entry, dict) or not _digest(entry.get('type')):
            skip(line, 'contains an invalid entry')
            continue
        typ = entry['type']
        if line == 1 and typ == 'title':
            header_line = 2
            continue
        if line == header_line:
            if typ != 'session' or entry.get('id') != session_id:
                raise SourceError('raw journal header does not match the inventoried session')
            header_seen = True
        elif typ == 'session':
            skip(line, 'contains an unexpected session header')
            continue
        ts = entry.get('timestamp')
        if ts is not None and not isinstance(ts, str):
            skip(line, 'contains an invalid timestamp', assistant_call(entry))
            continue
        try:
            in_history = ts is None or instant(ts) < end
        except ValueError:
            skip(line, 'contains an invalid timestamp', assistant_call(entry))
            continue
        if typ == 'session':
            continue
        entry_id = _digest(entry.get('id'))
        parent_id = _digest(entry.get('parentId'))
        identity = dict(entry_id=entry_id, parent_id=parent_id)
        if line in anchors and anchors[line] != entry_id:
            raise SourceError('raw journal entry does not match the store at the inventoried line')
        if entry_id:
            if entry_id in ids or parent_id is not None and parent_id not in ids:
                errors['contains a duplicate entry or unresolved parent'] += 1
            ids[entry_id] = line
            parents[entry_id] = parent_id
        active = overrides.get(parent_id, parent_id is not None and bool(skipped))
        event = None
        skill_path = None
        if typ == 'custom':
            kind, data = entry.get('customType'), entry.get('data')
            if kind in ('system-prompt', 'system-prompt-digest'):
                digest = _digest(data.get('digest') if isinstance(data, dict) else
                                 data if kind == 'system-prompt-digest' else None)
                blocks = data.get('blocks') if isinstance(data, dict) else None
                if kind == 'system-prompt' and _blocks(blocks):
                    event = _event('prompt', line, ts, identity, blocks=_redact_blocks(blocks),
                                   **({'digest': digest} if digest else {}))
                elif isinstance(blocks, list) and any(isinstance(block, str) and incomplete_instruction_text(block)
                                                      for block in blocks):
                    event = _event('prompt_gap', line, ts, identity)
                elif digest:
                    event = _event('digest', line, ts, identity, digest=digest)
                else:
                    event = _event('prompt_gap', line, ts, identity)
            elif kind == 'experiments':
                active = _override(data)
            elif kind in ('entry_patch', 'tool_result_prune') and in_history:
                for target_id in _skill_patch_targets(kind, data, ids, observed_skills):
                    target, _ = observed_skills.pop(target_id)
                    events.append(_event('skill_patch', line, ts, target_line=target['line']))
        elif typ == 'custom_message' and entry.get('customType') == 'skill-prompt':
            skill_path = _direct_path(entry.get('details'))
            event = _direct_skill(_raw_tool_text(entry.get('content')), line, ts, identity, path=skill_path)
        elif typ == _RESET:
            event = _event('reset', line, ts, identity)
        elif typ == 'compaction':
            kept = _digest(entry.get('firstKeptEntryId'))
            kept_line = ids.get(kept)
            walker = parent_id
            while walker is not None and ids.get(walker, 0) > (kept_line or 0):
                ancestor = parents.get(walker)
                if ids.get(ancestor, 0) >= ids[walker]:
                    break
                walker = ancestor
            boundary = kept_line if kept_line and walker == kept and kept_line < line else None
            event = _event('compaction', line, ts, identity,
                           first_kept_line=boundary, **_retained_summary(entry.get('summary')))
        elif typ == 'message':
            message = entry.get('message')
            if not isinstance(message, dict) or not _digest(message.get('role')):
                skip(line, 'contains an invalid message')
                continue
            role = message['role']
            if line in turn_times and role != 'assistant':
                raise SourceError('raw journal does not match the store turn at the inventoried line')
            if role == 'assistant':
                for call_id, path in _raw_call_paths(message):
                    calls[call_id].append((line, entry_id, path))
                    skill_attempts.discard((line, call_id, path))
                if line in turn_times or _raw_provider_call(message):
                    event = _event('turn', line, ts, identity)
                    if active or message.get('systemPromptOverride') is True:
                        event['experiment_unresolved'] = True
                    if capture := _capture(message):
                        event['request_capture'] = capture
            elif role == 'toolResult' and message.get('isError') is False and message.get('toolName') == 'read':
                call_id = _digest(message.get('toolCallId'))
                previous = calls.get(call_id, ())
                if previous:
                    walker = parent_id
                    choices = {eid: path for _, eid, path in previous if eid}
                    while walker and walker not in choices:
                        ancestor = parents.get(walker)
                        if ids.get(ancestor, 0) >= ids.get(walker, 0):
                            break
                        walker = ancestor
                    path = choices.get(walker)
                    if path:
                        content = _raw_tool_text(message.get('content')) if message.get('prunedAt') is None else None
                        event = _skill_result(path, content, line, ts, identity)
                        event['tool_call_id'] = call_id
                    elif not entry_id or not parent_id:
                        errors['contains a skill result with an unresolved caller'] += 1
                        event = _event('skill_gap', line, ts, identity, file=previous[-1][2])
        if entry_id:
            overrides[entry_id] = active
        if not in_history:
            event = None
        if event is not None:
            if not entry_id:
                skip(line, 'contains an exposure or turn without entry identity')
                if event['kind'] == 'turn' and line not in turn_times:
                    events.append({**event, 'experiment_unresolved': True})
                continue
            events.append(event)
            if event['kind'] == 'skill':
                observed_skills[entry_id] = event, skill_path
        elif entry_id:
            events.append(_event('link', line, ts, identity))
    if not header_seen:
        raise SourceError('raw journal is missing the inventoried session header')
    if (max(max(anchors, default=0), max(turn_times, default=0)) > last_line or
            any(line not in skipped for line, _, _ in skill_attempts)):
        raise SourceError('raw journal is shorter than, or does not match, stored evidence')
    raw_turns = {e['line'] for e in events if e['kind'] == 'turn'}
    if not turn_times.keys() <= raw_turns:
        raise SourceError('raw journal does not preserve the stored turn positions')
    if unknown and max(raw_turns, default=0) > min(unknown):
        raise SourceError('raw journal has a record of unknown kind before a turn, so the turn numbers are unknown')
    reason = '; '.join(f'{message} ({count})' for message, count in sorted(errors.items()))
    return events, not errors, reason


class _RateLimitedReader(io.RawIOBase):
    def __init__(self, stream, rate, remaining):
        self.stream = stream
        self.rate = rate
        self.remaining = remaining

    def readable(self):
        return True

    def readinto(self, buffer):
        size = min(len(buffer), self.remaining, self.rate, _JOURNAL_READ_BLOCK)
        if not size:
            return 0
        time.sleep(size / self.rate)
        count = self.stream.readinto(memoryview(buffer)[:size])
        self.remaining -= count
        return count


def _local(key, root, parse, rate):
    try:
        path = (root / key[2]).resolve(strict=True)
        if not path.is_relative_to(root):
            raise SourceError('inventoried path is outside the configured journal root')
        fd = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb', buffering=0 if rate is not None else -1) as stream:
            info = os.fstat(stream.fileno())
            if not stat.S_ISREG(info.st_mode):
                raise SourceError('inventoried journal is not a regular file')
            if rate is None:
                result = parse(stream)
            else:
                with io.BufferedReader(_RateLimitedReader(stream, rate, info.st_size)) as bounded:
                    result = parse(bounded)
            if os.fstat(stream.fileno()).st_size != info.st_size:
                raise SourceError('raw journal changed size during the read')
            return result
    except FileNotFoundError:
        raise SourceError('inventoried local journal is missing') from None
    except (OSError, RuntimeError) as exc:
        if isinstance(exc, SourceError):
            raise
        raise SourceError('inventoried local journal cannot be read') from None


class _LegionJournal(io.RawIOBase):
    """A Legion journal's bytes, from a header row and its ordered parts, one part in memory.

    The header row is the file row: the byte length its writer recorded with the last part,
    and its own content at offset 0. Each part must start where the bytes so far end, and
    the total must equal that recorded length.
    """

    def __init__(self, rows):
        self.rows = rows
        self.pending = memoryview(b'')
        self.length = 0
        self.expected = None

    def readable(self):
        return True

    def _next_part(self):
        row = next(self.rows, None)
        if row is None:
            if self.expected is None:
                raise SourceError('inventoried Legion journal is missing')
            if self.length != self.expected:
                raise SourceError('Legion journal parts do not add up to its recorded length')
            return False
        if self.expected is None:
            if not isinstance(row.get('byte_len'), int):
                raise SourceError('Legion journal has no recorded length')
            self.expected = row['byte_len']
        if row.get('start_offset') != self.length or not isinstance(row.get('content'), str):
            raise SourceError('Legion Postgres: session parts are not contiguous')
        data = row['content'].encode()
        self.length += len(data)
        self.pending = memoryview(data)
        return True

    def readinto(self, buffer):
        while not self.pending:
            if not self._next_part():
                return 0
        count = min(len(buffer), len(self.pending))
        buffer[:count] = self.pending[:count]
        self.pending = self.pending[count:]
        return count


def _legion(key, source, parse):
    """Stream one Legion journal of any size from a read-only snapshot.

    psql reads the parts through a cursor (FETCH_COUNT), so neither it nor this process
    holds more than a few parts. Both statements run in one repeatable-read transaction,
    so the recorded length and the parts come from the same snapshot.
    """
    host, _, raw_file = key
    paths = {raw_file}
    if '/sessions/' in raw_file:
        paths.add('sessions/' + raw_file.split('/sessions/', 1)[1])
    if raw_file.startswith('/'):
        paths.add('abs:' + raw_file)

    # psql writes each path as a literal itself (sources.psql_variables), so the statements go
    # on standard input, where it reads variables, rather than in -c.
    names = {f'path{index}': path for index, path in enumerate(sorted(paths))}
    listed = ', '.join(f":'{name}'" for name in names)
    chosen = (f'SELECT path FROM public.omp_session_files WHERE path IN ({listed}) '
              "ORDER BY (path = :'raw_file') DESC, mtime_ms DESC LIMIT 1")
    script = ''.join(statement + ';\n' for statement in (
        'BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY',
        ("SELECT json_build_object('byte_len', byte_len, 'start_offset', 0, 'content', content) "
         f'FROM public.omp_session_files WHERE path = ({chosen})'),
        ("SELECT json_build_object('start_offset', start_offset, 'content', content) "
         f'FROM public.omp_session_files_parts WHERE path = ({chosen}) ORDER BY start_offset'),
        'COMMIT'))
    command = ['psql', '-w', '-XqAt', '-v', 'ON_ERROR_STOP=1', '-v', f'FETCH_COUNT={_LEGION_FETCH_PARTS}',
               *psql_variables({**names, 'raw_file': raw_file}), '-f', '-']
    env = {**os.environ, 'PGSERVICE': source.services[host]}
    rows = stream_rows(command, 'Legion Postgres', env=env, script=script)
    try:
        with io.BufferedReader(_LegionJournal(rows), _JOURNAL_READ_BLOCK) as stream:
            return parse(stream)
    finally:
        # A parse that stops early must not leave psql running.
        rows.close()


def _missing_store_ancestry(events):
    linked = {}
    for event in events:
        line = event['line']
        entry_id, parent = event.get('entry_id'), event.get('parent_id')
        if entry_id and 'parent_id' in event and (not parent or linked.get(parent, line) < line):
            linked.setdefault(entry_id, line)
        elif event['kind'] in ('prompt', 'digest', 'skill', 'turn'):
            return True
    return False


def _source_gaps(events):
    gaps, known, active = set(), set(), False
    for event in events:
        kind = event['kind']
        if kind == 'prompt':
            if event.get('digest'):
                known.add(event['digest'])
            active = True
        elif kind == 'digest':
            active = event['digest'] in known
        elif kind == 'prompt_gap':
            active = False
            gaps.add('prompt')
        elif kind == 'history_gap':
            active = False
            gaps.add('history')
        elif kind == 'turn' and not active:
            gaps.add('prompt')
        elif kind == 'compaction' and event.get('first_kept_line') is None:
            gaps.add('compaction')
        elif kind in ('skill_gap', 'skill_patch'):
            gaps.add('skill')
        if kind == 'turn' and event.get('experiment_unresolved'):
            gaps.add('experiment')
    return gaps


def sessions(start, end, hosts, *, local_host=None, local_root=None, local_read_rate=None,
             target_files=None, query=tq_stream, batch_size=10, legion_sessions: LegionSessions | None = None):
    """Yield one bounded evidence packet per inventoried or requested journal.

    Turns before start preserve lifetime numbering; no turns at or after end are
    projected. Store evidence alone never proves completeness, and its count of
    turns is not the journal's. So every inventoried session whose host has a
    route is read from its journal, whatever the store holds: a local journal
    needs an explicit host and root, and a Legion journal a LegionSessions route
    authorized by its owner. A rate in bytes per second throttles local reads.
    No journal read has a byte or line cap. A session whose journal cannot be
    read stays a store packet, and says why in its raw_error.
    Only a local evidence limit splits a batch; other source errors propagate.
    """
    start, end = instant(start), instant(end)
    if start >= end or not 1 <= batch_size <= 50:
        raise ValueError('expected a nonempty time window and a batch size from 1 to 50')
    if local_read_rate is not None and (
            type(local_read_rate) is not int or local_read_rate <= 0 or local_host is None or local_root is None):
        raise ValueError('a local read rate must be a positive byte rate, with a configured local host and root')
    hosts = set(hosts)
    if not hosts:
        return
    root = Path(local_root).resolve() if local_root is not None else None
    if target_files is not None:
        keys = sorted({key for key in target_files if key[0] in hosts})
        records = _target_inventory(keys, query, batch_size)
    else:
        records = _inventory(start.isoformat(), end.isoformat(), hosts, query)
    for batch, registry, stored in _store_batches(_chunks(records, batch_size), end.isoformat(), query):
        if stored is None:
            inventory = registry.keys()
            contexts, messages, calls, results, system = ({}, {}, {}, {}, {})
        else:
            inventory, contexts, messages, calls, results, system = stored
        prepared = {}
        for key in batch:
            events, kept = _store_events(contexts.pop(key, ()), messages.pop(key, ()),
                                         calls.get(key, ()), results.pop(key, ()))
            deliveries = defaultdict(set)
            compactions = {event['line'] for event in events if event['kind'] == 'compaction'}
            for row in system.pop(key, ()):
                line = row['raw_line']
                if line <= 0:
                    continue
                if row['role'] == _DIRECT_SKILL_ROLE:
                    deliveries[line].add((row.get('text'), row.get('ts')))
                elif row['role'] == _RESET:
                    if not any(e['line'] == line and e['kind'] == 'reset' for e in events):
                        events.append(_event('reset', line, row.get('ts')))
                elif line not in compactions:
                    compactions.add(line)
                    events.append(_event('compaction', line, row.get('ts'), first_kept_line=None))
            for line, matches in deliveries.items():
                text, ts = next(iter(matches)) if len(matches) == 1 else (None, None)
                events.append(_direct_skill(text, line, ts))
            prepared[key] = events, kept
        _kept_lines(prepared, query)
        for key in batch:
            host, session_id, raw_file = key
            events, _ = prepared.pop(key)
            events.sort(key=lambda event: event['line'])
            source, complete = 'transcript-store', False
            gaps = _source_gaps(events)
            if _missing_store_ancestry(events):
                gaps.add('ancestry')
            local = host == local_host and root is not None
            if key not in inventory:
                gaps.add('inventory')
            elif local:
                gaps.add('completeness')
            source_stats = dict(store_gaps=sorted(gaps))
            if stored is None:
                source_stats['store_error'] = 'journal exceeds store evidence limit'
            remote = legion_sessions is not None and host in legion_sessions.services
            if key not in inventory:
                source_stats['raw_error'] = 'session is not in the store inventory'
            elif not (local or remote):
                source_stats['raw_error'] = 'no journal route for this host'
            else:
                anchors = {e['line']: e['entry_id'] for e in events if e.get('entry_id')}
                turns = {e['line']: e['ts'] for e in events if e['kind'] == 'turn'}
                attempts = {(r['raw_line'], r['call_id'], r['skill_path']) for r in calls.get(key, ())}

                def parse(stream):
                    raw_events, complete, reason = _raw_events(stream, session_id, end, anchors, turns, attempts)
                    return _recover_store_text(raw_events, events), complete, reason

                try:
                    if local:
                        events, complete, reason = _local(key, root, parse, local_read_rate)
                        source = 'local-journal'
                    else:
                        events, complete, reason = _legion(key, legion_sessions, parse)
                        source = 'legion-postgres'
                    source_stats['raw_gaps'] = sorted(_source_gaps(events))
                    if reason:
                        source_stats['raw_error'] = f'raw journal {reason}'
                except SourceError as exc:
                    source_stats['raw_error'] = str(exc)
            yield dict(host=host, session_id=session_id, raw_file=raw_file,
                       source=source, complete=complete, events=events, source_stats=source_stats,
                       baseline=registry.get(key, {}))
