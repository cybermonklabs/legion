from collections import Counter, defaultdict
from dataclasses import asdict, dataclass
from datetime import timedelta
import os
import re
from urllib.parse import urlencode

from sources import (SourceError, ch_string, ch_window, credential, days, instant,
                     request_json, tq_stream, utc, write_json, write_rows)

EXCLUSIONS = ('agent_writes', 'agent_written_answers', 'agent_written_comments',
              'daemon_notices', 'agent_written_prompts', 'other_people',
              'outside_window', 'no_words', 'restart_copies', 'pruned_rows', 'scheduler_prompts')
EVENT_KINDS = {'comment.created', 'ask.answered'}
SCHEDULER = re.compile(r'\A\s*(?:<file name="[^"\n]*">\s*\n)?#+ (?:Item \d+ for owner |Standing brief of owner )'
                       r'|\A\s*Your item is \S+: read it again if your context no longer holds its header\.')


@dataclass(frozen=True)
class Word:
    id: str
    ts: str
    text: str
    source: str
    host: str | None = None
    session_id: str | None = None
    raw_file: str | None = None
    raw_line: int | None = None
    event: dict | None = None


@dataclass(frozen=True)
class PullReceipt:
    sources: dict[str, str]
    exclusions: dict[str, int]
    kept: int
    scanned: dict[str, int]


def dispatch_events(get, end, *, limit=1000, after=0):
    while True:
        path = '/api/v1/events/log?' + urlencode(dict(after=after, limit=limit, as_of=utc(end)))
        page = get(path)
        if not isinstance(page, list) or len(page) > limit:
            raise SourceError('Dispatch event log: invalid page')
        for event in page:
            event_id = event['id']
            if type(event_id) is not int or event_id <= after:
                raise SourceError('Dispatch event log: event IDs did not increase')
            after = event_id
            yield event
        if len(page) < limit:
            break


def _needle(text):
    return next((line.strip() for line in text.splitlines() if line.strip()), '')[:48]


def agent_written(typed, query):
    by_day = defaultdict(lambda: defaultdict(list))
    times = [instant(row['ts']) for row in typed]
    for i, row in enumerate(typed):
        needle = _needle(row['text'])
        if len(needle) >= 16:
            day = times[i].replace(hour=0, minute=0, second=0, microsecond=0)
            by_day[day][needle].append(i)
    matched = {}
    for day, indexes in sorted(by_day.items()):
        needles = sorted(indexes)
        lo, hi = ((day + timedelta(days=delta)).isoformat() for delta in (-1, 1))
        for offset in range(0, len(needles), 64):
            batch = needles[offset:offset + 64]
            literals = '[' + ','.join(map(ch_string, batch)) + ']'
            sql = (f'WITH {literals} AS needles '
                   'SELECT arrayJoin(arrayFilter(i -> positions[i] > 0, arrayEnumerate(needles))) AS needle, '
                   'toString(started_at, \'UTC\') AS at, host, session_id, call_id '
                   'FROM (SELECT multiSearchAllPositions(command, needles) AS positions, '
                   'started_at, host, session_id, call_id FROM tool_calls '
                   f'WHERE {ch_window("started_at", lo, hi)} AND command IS NOT NULL '
                   'AND multiSearchAny(command, needles))')
            for call in query(sql):
                at = instant(call['at'])
                for i in indexes[batch[int(call['needle']) - 1]]:
                    sent = times[i]
                    if sent - timedelta(days=1) <= at < sent and (i not in matched or at < matched[i][0]):
                        matched[i] = (at, call)
    return {index: call for index, (_, call) in matched.items()}


def _owner(actor, owner):
    return actor.get('kind') == 'user' and actor.get('id') == owner


def _agent_act(actor):
    return bool((actor.get('act') or {}).get('session'))


def _event_words(event):
    payload = event['payload']
    return ((payload.get('answer') or {}).get('text') if event['type'] == 'ask.answered'
            else payload.get('body'))


def collect_words(dispatch, typed, sent, start, end, owner, host, exclusions=None):
    lo, hi = instant(start), instant(end)
    counts = exclusions if exclusions is not None else Counter(dict.fromkeys(EXCLUSIONS, 0))
    words = []
    for e in dispatch:
        if e['type'] not in EVENT_KINDS:
            continue
        at, actor = instant(e['created_at']), e['actor']
        if not lo <= at < hi:
            counts['outside_window'] += at >= hi
        elif not _owner(actor, owner):
            counts['other_people'] += 1
        elif _agent_act(actor):
            counts['agent_writes'] += 1
            counts['agent_written_answers' if e['type'] == 'ask.answered' else 'agent_written_comments'] += 1
        else:
            text = _event_words(e)
            if not text or not text.strip():
                counts['no_words'] += 1
                continue
            words.append(Word(f'dispatch:{e["id"]}', utc(e['created_at']), text, 'dispatch', event=e))
    seen = set()
    for i, r in sorted(enumerate(typed), key=lambda item: (item[1]['session_id'], item[1]['raw_line'])):
        ts, text = utc(r['ts']), r['text']
        key = ts, text
        if not lo <= instant(ts) < hi:
            counts['outside_window'] += 1
        elif r['host'].startswith('legion-') and r['host'] != host:
            counts['daemon_notices'] += 1
        elif r['host'] != host:
            counts['other_people'] += 1
        elif key in seen:
            counts['restart_copies'] += 1
        elif not text.strip():
            counts['no_words'] += 1
        elif text.startswith('[shaken'):
            counts['pruned_rows'] += 1
        elif SCHEDULER.match(text):
            counts['scheduler_prompts'] += 1
        elif i in sent:
            counts['agent_written_prompts'] += 1
        else:
            words.append(Word(f'typed:{host}:{r["session_id"]}:{r["raw_line"]}', ts, text, 'typed',
                              host, r['session_id'], r['raw_file'], r['raw_line']))
        if r['host'] == host:
            seen.add(key)
    return sorted(words, key=lambda w: (instant(w.ts), w.id)), counts


def pull_words(start, end, out_dir, *, owner=None, host=None, get=None, query=tq_stream):
    owner = owner or os.environ['ANALYSIS_OWNER']
    host = host or os.environ['ANALYSIS_TYPED_HOST']
    if get is None:
        base = os.environ['DISPATCH_URL'].rstrip('/')
        token = credential('DISPATCH_TOKEN')
        def get(path):
            return request_json(base + path, token, 'Dispatch event log')
    counts = Counter(dict.fromkeys(EXCLUSIONS, 0))
    sources = dict.fromkeys(('dispatch', 'transcripts'), 'UNKNOWN')
    scanned = dict.fromkeys(sources, 0)
    words = []
    prior_dispatch = []
    lower = instant(start)
    try:
        def events():
            for e in dispatch_events(get, end):
                if instant(e['created_at']) >= lower:
                    scanned['dispatch'] += 1
                elif (e['type'] in EVENT_KINDS and _owner(e['actor'], owner)
                      and not _agent_act(e['actor']) and (_event_words(e) or '').strip()):
                    prior_dispatch.append(f'dispatch:{e["id"]}')
                yield e
        own_events, counts = collect_words(events(), [], {}, start, end, owner, host, counts)
        words.extend(own_events)
        if scanned['dispatch']:
            sources['dispatch'] = 'read'
    except SourceError as exc:
        sources['dispatch'] = f'UNKNOWN: {exc}'
    try:
        typed = []
        off_host = Counter()
        own_host = ch_string(host)
        for lo, hi in days(start, end):
            where = f"kind = 'user' AND role = 'user' AND {ch_window('messages.ts', lo, hi)}"
            typed.extend(query('SELECT host, session_id, raw_file, raw_line, text, '
                               f"toString(ts, 'UTC') AS ts FROM messages WHERE {where} AND host = {own_host}"))
            for r in query(f'SELECT host, count() AS n FROM messages WHERE {where} '
                           f'AND host != {own_host} GROUP BY host'):
                off_host['daemon_notices' if r['host'].startswith('legion-') else 'other_people'] += int(r['n'])
        scanned['transcripts'] = len(typed) + off_host.total()
        sent = agent_written(typed, query)
        typed_words, counts = collect_words([], typed, sent, start, end, owner, host, counts)
        if typed:
            sources['transcripts'] = 'read'
        words.extend(typed_words)
        counts.update(off_host)
        write_rows(out_dir / 'agent-written.jsonl', ({'message': typed[i], 'call': c} for i, c in sent.items()))
    except SourceError as exc:
        sources['transcripts'] = f'UNKNOWN: {exc}'
    write_rows(out_dir / 'words.jsonl', (asdict(w) for w in sorted(words, key=lambda w: (instant(w.ts), w.id))))
    write_json(out_dir / 'prior-dispatch.json', prior_dispatch)
    receipt = PullReceipt(sources, dict(counts), len(words), scanned)
    write_json(out_dir / 'pull-receipt.json', asdict(receipt))
    return receipt
