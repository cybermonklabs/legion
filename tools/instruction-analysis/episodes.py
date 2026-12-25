from bisect import bisect_left, bisect_right
from collections import Counter, defaultdict, deque
from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict
from datetime import timedelta
import json
from itertools import islice
import os
from pathlib import Path
import re

from before_window import before_window, evidence_chars
from pull import SCHEDULER, agent_written, direct_target, sender_needle, transcript_loads

from sources import (WITHHELD_FIELD, PgTokenLogin, SourceError, ch_string, ch_window, days, instant,
                     redact_credentials, stream_rows, tq_stream, write_json, write_rows)

ROW_FIELDS = "host, session_id, raw_file, raw_line, seq, toString(ts, 'UTC') AS ts, kind, role, text, tool_call_id"
CARD = re.compile(r'^envoy:\n(?:  [^\n]*\n)*?  id: "?dispatch-(\d+)"?(?:\n|$)')
CARD_ROLE = {'custom:envoy-message', 'user:meta'}
TRAFFIC = {'assistant', 'thinking', 'tool_call', 'tool_result', 'async_result'}
TURN_START = {'assistant', 'thinking', 'tool_call'}


def _session(row):
    return row['host'], row['session_id'], row['raw_file']


def _card_id(role, text):
    if role in CARD_ROLE and (match := CARD.match(text)):
        return f'dispatch:{match[1]}'
    return None


def _raw_text(content):
    if isinstance(content, str):
        return content
    if not isinstance(content, list):
        return None
    parts = [part['text'] for part in content if isinstance(part, dict)
             and part.get('type') == 'text' and isinstance(part.get('text'), str)]
    return '\n'.join(parts) if parts else None


def _matches_raw_anchor(entry, role, expected):
    if not isinstance(entry, dict):
        return False
    if role == 'custom:envoy-message':
        if entry.get('type') != 'custom_message' or entry.get('customType') != 'envoy-message':
            return False
        content = entry.get('content')
    else:
        if entry.get('type') != 'message':
            return False
        message = entry.get('message')
        if not isinstance(message, dict) or message.get('role') not in ('user', role):
            return False
        content = message.get('content')
    text = _raw_text(content)
    return text is not None and (text if role == 'user' else _card_id(role, text)) == expected


def transcript_deliveries(start, end, query=tq_stream):
    stop = (instant(end) + timedelta(days=1)).isoformat()
    for lo, hi in days(start, stop):
        yield from query(f'SELECT {ROW_FIELDS} FROM messages WHERE {ch_window("messages.ts", lo, hi)} '
                         "AND role IN ('custom:envoy-message', 'user:meta') AND position(text, 'dispatch-') > 0")


def _load_normalized(keys, query):
    values = ', '.join('(' + ', '.join(map(ch_string, key)) + ')' for key in keys)
    where = f'(host, session_id, raw_file) IN ({values})'
    yield from query(f'SELECT {ROW_FIELDS} FROM messages WHERE {where}')
    yield from query(
        "SELECT host, session_id, raw_file, raw_line, toString(started_at, 'UTC') AS ts, "
        "'tool_call' AS kind, tool AS role, command AS text, call_id AS tool_call_id "
        f'FROM tool_calls FINAL WHERE {where} AND raw_line IS NOT NULL')


def join_parts(rows):
    parts = []
    length = 0
    for item in rows:
        if int(item['start_offset']) != length:
            raise SourceError('Legion Postgres: session parts are not contiguous')
        part = item['content']
        length += len(part.encode())
        parts.append(part)
    return ''.join(parts)


class LegionSessions:
    def __init__(self, services, login=None):
        self.services = services
        self.login = login

    @classmethod
    def from_environment(cls):
        file = os.environ.get('ANALYSIS_LEGION_PG_SERVICES_FILE')
        if not file:
            raise SourceError('ANALYSIS_LEGION_PG_SERVICES_FILE is required for Legion session reads')
        account = os.environ.get('ANALYSIS_LEGION_PG_IAM_ACCOUNT')
        login = PgTokenLogin(account, os.environ['ANALYSIS_LEGION_PG_PASSFILE']) if account else None
        return cls(json.loads(Path(file).read_text(encoding='utf-8')), login)

    def env(self, host):
        """The environment of a psql that reads `host`'s sessions, its login's token refreshed first."""
        if self.login is not None:
            self.login.refresh()
        return {**os.environ, 'PGSERVICE': self.services[host]}

    def read(self, host, session_id, raw_file):
        if host not in self.services:
            return None
        env = self.env(host)
        relative = '/sessions/'
        paths = {raw_file}
        if relative in raw_file:
            paths.add('sessions/' + raw_file.split(relative, 1)[1])
        if raw_file.startswith('/'):
            paths.add('abs:' + raw_file)
        values = ', '.join("'" + path.replace("'", "''") + "'" for path in sorted(paths))
        select = (f'SELECT path FROM public.omp_session_files WHERE path IN ({values}) '
                  f'ORDER BY (path = \'{raw_file.replace(chr(39), chr(39) * 2)}\') DESC, mtime_ms DESC LIMIT 1')
        sql = (f'WITH chosen AS ({select}) '
               'SELECT row_to_json(p) FROM (SELECT 0 AS kind, 0 AS start_offset, content '
               'FROM public.omp_session_files JOIN chosen USING (path) UNION ALL '
               'SELECT 1, start_offset, content FROM public.omp_session_files_parts JOIN chosen USING (path) '
               'ORDER BY kind, start_offset) p')
        command = ['psql', '-w', '-XAt', '-v', 'ON_ERROR_STOP=1', '-c', sql]
        data = join_parts(stream_rows(command, 'Legion Postgres', env=env))
        if not data:
            return None
        try:
            return [json.loads(line) for line in data.rstrip('\n').split('\n')]
        except ValueError as exc:
            raise SourceError('Legion Postgres: invalid session JSON Lines') from exc


def _raw_rows(entries, key):
    host, session, path = key
    for line, entry in enumerate(entries, 1):
        if entry.get('type') == 'message':
            message = entry['message']
            role = message['role']
            kind = {'toolResult': 'tool_result'}.get(role, role)
        elif entry.get('type') == 'async-result' or (
                entry.get('type') == 'custom_message' and entry.get('customType') == 'async-result'):
            message, role, kind = entry, 'async-result', 'async_result'
        else:
            continue
        yield dict(host=host, session_id=session, raw_file=path, raw_line=line, seq=line,
                   ts=entry.get('timestamp'), role=role, kind=kind, raw=message)


def _turns(rows):
    turn = 0
    last = None
    for row in rows:
        if row['kind'] in TURN_START and row['raw_line'] != last:
            turn += 1
            last = row['raw_line']
        yield {**row, 'turn': turn}


def _episode(word, key, rows, lines, previous, current, following, recipients, source):
    before = rows[bisect_right(lines, previous):bisect_left(lines, current)]
    after, next_at = [], None
    for index in range(bisect_right(lines, current), bisect_left(lines, following)):
        row = rows[index]
        line = row['raw_line']
        if row['kind'] in TURN_START:
            if next_at is not None and line != next_at:
                break
            next_at = line
        if next_at is not None:
            after.append(row)
    host, session, file = key
    return dict(id=word.id, message={**asdict(word), 'raw_line': current, 'raw_file': file,
                                   'session_id': session, 'host': host},
                session_id=session, host=host, raw_file=file, source=source, status='linked',
                before=before, after=after, other_deliveries=recipients,
                next_turn_missing=next_at is None)


def _traffic(rows):
    rows.sort(key=lambda r: (r['raw_line'], r.get('seq', 0)))
    traffic = list(_turns(r for r in rows if r['kind'] in TRAFFIC))
    return traffic, [r['raw_line'] for r in traffic]


def _normalized_anchors(rows, expected):
    found = set()
    for row in rows:
        if (line := row['raw_line']) not in expected:
            continue
        role, value = expected[line]
        if row['role'] == role and (row['text'] if role == 'user' else _card_id(role, row['text'])) == value:
            found.add(line)
    return found


def _normalized_has_tool_evidence(case):
    calls, results = set(), set()
    for segment in (case['before'], case['after']):
        for row in segment:
            if row['text'].startswith('[shaken'):
                return False
            if row['kind'] == 'tool_call':
                if not (identity := row.get('tool_call_id')):
                    return False
                calls.add(identity)
            elif row['kind'] in {'tool_result', 'async_result'} and (identity := row.get('tool_call_id')):
                results.add(identity)
    return calls <= results



def _withheld_evidence(value):
    if isinstance(value, str):
        return value.startswith(WITHHELD_FIELD)
    if isinstance(value, dict):
        return any(_withheld_evidence(item) for item in value.values())
    if isinstance(value, (list, tuple)):
        return any(_withheld_evidence(item) for item in value)
    return False


def build_episodes(words, out_dir, *, start=None, end=None, deliveries=None, session_rows=None,
                   raw_session=None, query=tq_stream, prior_dispatch=(), typed_host=None,
                   direct_deliveries=None, redact=redact_credentials):
    if deliveries is None:
        deliveries = transcript_deliveries(start, end, query)
    if raw_session is None:
        raw_session = LegionSessions.from_environment().read
    past = set(prior_dispatch)
    delivery_records = direct_deliveries or {}
    prior_direct = defaultdict(list)
    for identity, position in delivery_records.get('linked', {}).items():
        if identity in past:
            prior_direct[_session(position)].append((position['raw_line'], ('user', position['text'])))
    delivered_positions = {(_session(row), row['raw_line']) for row in delivery_records.get('rendered', [])}
    if typed_host is None:
        typed_host = os.environ.get('ANALYSIS_TYPED_HOST')
    dispatch = {w.id for w in words if w.source == 'dispatch'}
    seen = defaultdict(dict)
    for row in deliveries:
        if (identity := _card_id(row['role'], row['text'])) in dispatch:
            key = _session(row)
            if key not in seen[identity] or row['raw_line'] < seen[identity][key]['raw_line']:
                seen[identity][key] = row
    boundaries = defaultdict(dict)
    groups = defaultdict(list)
    unlinked = []
    counts = dict(unlinked_messages=0, multiple_delivery_messages=0, postgres_sessions_missing=0,
                  postgres_sessions_read=0, raw_journal_unread_episodes=0, missing_transcripts=0,
                  incomplete_transcripts=0, redaction_context_unavailable=0, before_context_cut=0,
                  no_next_turn=0, no_agent_turn=0)
    for word in words:
        if word.raw_line is not None:
            key = word.host, word.session_id, word.raw_file
            boundaries[key][word.raw_line] = ('user', word.text)
            groups[key].append((word, word.raw_line, []))
            continue
        matches = seen[word.id]
        if not matches:
            counts['unlinked_messages'] += 1
            unlinked.append(dict(id=word.id, message=asdict(word), status='unlinked',
                                 original_evidence_chars=len(word.text)))
            continue
        event = word.event or {}
        payload = event.get('payload') or {}
        preferred = set(payload.get('ask_sessions') or ())
        preferred.add(direct_target(event) if event else None)
        author = payload.get('author') or {}
        if isinstance(author, dict) and author.get('kind') == 'session':
            preferred.add(author.get('id'))
        keys = sorted(matches, key=lambda key: (key[1] not in preferred, instant(matches[key]['ts']), key))
        for key in keys:
            delivery = matches[key]
            boundaries[key][delivery['raw_line']] = (delivery['role'], word.id)
        key = keys[0]
        others = [dict(host=other[0], session_id=other[1], raw_file=other[2],
                       raw_line=matches[other]['raw_line']) for other in keys[1:]]
        counts['multiple_delivery_messages'] += bool(others)
        groups[key].append((word, matches[key]['raw_line'], others))
    if session_rows is None:
        hosts = {host for host, _, _ in boundaries}
        loaded = transcript_loads(hosts, query)
        write_json(out_dir / 'episode-loads.json', loaded)
        counts['stale_transcript_hosts'] = sum(not stamp or instant(stamp) < instant(end)
                                               for stamp in loaded.values())


    def raw_traffic(key, anchors):
        raw = raw_session(*key)
        if raw is None:
            return None
        for index, (role, expected) in anchors.items():
            if not 0 < index <= len(raw):
                raise SourceError('Legion Postgres: source is shorter than the imported message position')
            entry = raw[index - 1]
            if not (_matches_raw_anchor(entry, role, expected)
                    or _matches_raw_anchor(redact(entry), role, expected)):
                raise SourceError(f'Legion Postgres: source does not match the imported message at line {index}')
        return _traffic(list(_raw_rows(raw, key)))

    def prepare_batch(batch, raw_readers):
        stats, results = Counter(), []
        anchors = {key: dict(boundaries[key]) for key in batch}
        normalized = defaultdict(list)
        for row in (session_rows(batch) if session_rows is not None else _load_normalized(batch, query)):
            if (key := _session(row)) in anchors:
                normalized[key].append(row)
        earlier_typed = []
        for key, rows in normalized.items():
            first = min(anchors[key])
            prior = [(r['raw_line'], (r['role'], identity)) for r in rows
                     if r['raw_line'] < first and (identity := _card_id(r['role'], r['text'])) in past]
            prior.extend((line, anchor) for line, anchor in prior_direct.get(key, ()) if line < first)
            last, anchor = max(prior, key=lambda item: item[0], default=(0, None))
            if last:
                anchors[key][last] = anchor
            if key[0] == typed_host:
                earlier_typed.extend(r for r in rows if last < r['raw_line'] < first
                                     and r['kind'] == r['role'] == 'user' and r['ts']
                                     and sender_needle(r['text']) is not None
                                     and not r['text'].startswith('[shaken')
                                     and (key, r['raw_line']) not in delivered_positions
                                     and not SCHEDULER.match(r['text']))
        automated = agent_written(earlier_typed, query)
        for i, earlier in enumerate(earlier_typed):
            if i not in automated:
                anchors[_session(earlier)][earlier['raw_line']] = ('user', earlier['text'])
        pending, session_cases = {}, {}
        for key in batch:
            rows = normalized[key]
            legion = key[0].startswith('legion-')
            positions = [0] + sorted(anchors[key]) + [float('inf')]
            neighbors = dict(zip(positions[1:-1], zip(positions, positions[2:])))
            available = (_normalized_anchors(rows, anchors[key]) if legion else {r['raw_line'] for r in rows})
            traffic, lines = _traffic(rows)
            cases = []
            for word, line, recipients in groups[key]:
                previous, following = neighbors[line]
                case = _episode(word, key, traffic, lines, previous, line, following, recipients,
                                'transcript-store')
                covered = line in available and (not legion or _normalized_has_tool_evidence(case))
                cases.append((word, line, recipients, previous, following, case, covered))
            if legion and any(not covered for *_, covered in cases):
                pending[key] = raw_readers.submit(raw_traffic, key, anchors[key])
            session_cases[key] = (legion, available, cases)
        for key, (legion, available, cases) in session_cases.items():
            safe_rows = {}
            withheld = False

            def read_evidence(row):
                nonlocal withheld
                identity = id(row)
                if identity not in safe_rows:
                    safe = redact(row)
                    safe_rows[identity] = safe, _withheld_evidence(safe)
                evidence, was_withheld = safe_rows[identity]
                withheld |= was_withheld
                return evidence

            raw = pending.pop(key).result() if key in pending else None
            if raw is not None:
                stats['postgres_sessions_read'] += 1
            elif legion and any(not covered for *_, covered in cases):
                stats['postgres_sessions_missing'] += 1
            for word, line, recipients, previous, following, case, covered in cases:
                if not covered and raw is not None:
                    case = _episode(word, key, *raw, previous, line, following, recipients, 'legion-postgres')
                elif legion:
                    case['raw_journal'] = 'UNKNOWN'
                    stats['raw_journal_unread_episodes'] += 1
                if not covered and raw is None:
                    if line not in available:
                        stats['missing_transcripts'] += 1
                        case['status'] = 'missing_transcript'
                    else:
                        stats['incomplete_transcripts'] += 1
                        case['status'] = 'incomplete_transcript'
                else:
                    stats['no_next_turn'] += case['next_turn_missing']
                    if not any(r['kind'] in TURN_START for r in case['before']):
                        stats['no_agent_turn'] += 1
                withheld = False
                message_chars = len(case['message']['text'])
                case['message'] = redact(case['message'])
                case['before'], case['before_window'] = before_window(case['before'], read_evidence)
                stats['before_context_cut'] += case['before_window']['cut'] is not None
                case['original_evidence_chars'] = (message_chars + case['before_window']['original_chars']
                                                   + sum(map(evidence_chars, case['after'])))
                case['after'] = [read_evidence(row) for row in case['after']]
                if case['status'] == 'linked' and (withheld or _withheld_evidence(case['message'])):
                    stats['redaction_context_unavailable'] += 1
                    case['status'] = 'redaction_context_unavailable'
                results.append(case)
        return stats, results

    def episodes():
        yield from (redact(case) for case in unlinked)
        keys = sorted(groups)
        width = 8
        batches = iter(keys[i:i + 32] for i in range(0, len(keys), 32))
        with ThreadPoolExecutor(max_workers=4) as raw_readers, ThreadPoolExecutor(max_workers=width) as workers:
            pending = deque(workers.submit(prepare_batch, batch, raw_readers)
                            for batch in islice(batches, width))
            while pending:
                stats, results = pending.popleft().result()
                if batch := next(batches, None):
                    pending.append(workers.submit(prepare_batch, batch, raw_readers))
                for key, value in stats.items():
                    counts[key] += value
                yield from results

    write_rows(out_dir / 'episodes.jsonl', episodes())
    return counts
