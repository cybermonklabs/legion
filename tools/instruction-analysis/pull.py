from collections import Counter, defaultdict
from dataclasses import asdict, dataclass, replace
from datetime import timedelta
from hashlib import sha256
from itertools import chain
import os
import re
from urllib.parse import quote, urlencode

from sources import (SourceError, ch_string, ch_window, credential, days, instant,
                     request_json, tq_stream, utc, write_json, write_rows)

EXCLUSIONS = ('agent_writes', 'agent_written_answers', 'agent_written_comments',
              'daemon_notices', 'agent_written_prompts', 'typed_authorship_unchecked', 'other_people',
              'other_actors', 'other_hosts', 'legion_host_other_typed_rows', 'dispatch_rendered_rows',
              'ambiguous_dispatch_rows', 'personal_token_authorship_unchecked', 'dispatch_body_unknown',
              'kept_single_prompt_rows',
              'outside_window', 'no_words', 'restart_copies', 'pruned_rows', 'scheduler_prompts')
EVENT_KINDS = {'comment.created', 'comment.answered', 'ask.answered', 'message.created', 'message.answered'}
DAEMON_NOTICE = r'(?m)^Continue [^\n]+\. Issue: [A-Z0-9]+-[0-9]+\. Phase: [a-z_]+\.'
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
    single_prompt: bool = False


@dataclass(frozen=True)
class PullReceipt:
    sources: dict[str, str]
    exclusions: dict[str, int]
    kept: int
    scanned: dict[str, int]
    loaded_at: dict[str, str | None]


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


def sender_needle(text):
    return next((line[:48] for line in map(str.strip, text.splitlines()) if len(line) >= 16), None)


def agent_written(typed, query):
    by_day = defaultdict(lambda: defaultdict(list))
    times = [instant(row['ts']) for row in typed]
    for i, row in enumerate(typed):
        if needle := sender_needle(row['text']):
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


def _historical_body(word, get):
    event = word.event
    identity = event['payload'].get('id')
    kind = event['type'].split('.', 1)[0]
    if not isinstance(identity, str) or not identity or kind not in {'comment', 'message'}:
        raise SourceError('no post ID for the truncated Dispatch body')
    path = f'/api/v1/{kind}s/{quote(identity, safe="")}?'
    reply = get(path + urlencode({'as_of': word.ts}))
    if isinstance(reply, dict):
        posts = chain((reply.get(kind),), reply.get('replies') or ())
        for post in posts:
            if not isinstance(post, dict) or post.get('id') != identity:
                continue
            body = post.get('body')
            if isinstance(body, str) and body.startswith(word.text) and len(body) > len(word.text):
                return body
    raise SourceError('historical Dispatch body does not match its event preview')


def direct_target(event):
    if event.get('type') not in {'message.created', 'message.answered'}:
        return None
    target = event['payload'].get('target')
    if isinstance(target, str) and target.startswith('session:'):
        return target.removeprefix('session:')
    if isinstance(target, dict) and target.get('kind') == 'session':
        return target.get('id')
    return None


def _direct_rows(events, typed):
    by_content = defaultdict(list)
    by_prefix = defaultdict(list)
    for event in events:
        target, text = direct_target(event), _event_words(event)
        if event['payload'].get('body_truncated'):
            by_prefix[target].append((text, event))
        else:
            by_content[target, text].append(event)
    linked, rendered = {}, set()
    by_event = defaultdict(list)
    for i, row in enumerate(typed):
        at = instant(row['ts'])
        text, session = row['text'], row['session_id']
        prefix_matches = (event for prefix, event in by_prefix[session] if text.startswith(prefix))
        for event in chain(by_content[session, text], prefix_matches):
            elapsed = at - instant(event['created_at'])
            if timedelta() <= elapsed < timedelta(days=1):
                by_event[event['id']].append(i)
                rendered.add(i)
    multiplicity = Counter(i for rows in by_event.values() for i in rows)
    for event, rows in by_event.items():
        if len(rows) == 1 and multiplicity[rows[0]] == 1:
            linked[f'dispatch:{event}'] = typed[rows[0]]
    return linked, rendered, len(rendered) - len(linked)


def transcript_loads(hosts, query):
    if not hosts:
        return {}
    names = ', '.join(map(ch_string, sorted(hosts)))
    result = dict.fromkeys(hosts)
    for row in query("SELECT host, toString(max(loaded_at), 'UTC') AS at FROM loads "
                     f'WHERE host IN ({names}) GROUP BY host'):
        result[row['host']] = row['at']
    return result


def _single_prompt_sessions(host, words, query):
    sessions = sorted({w.session_id for w in words})
    singles = set()
    for offset in range(0, len(sessions), 100):
        names = ', '.join(map(ch_string, sessions[offset:offset + 100]))
        for row in query('SELECT session_id, uniqExact(tuple(raw_file, raw_line)) AS n FROM messages '
                         f"WHERE kind = 'user' AND role = 'user' AND host = {ch_string(host)} "
                         f'AND session_id IN ({names}) GROUP BY session_id'):
            if int(row['n']) == 1:
                singles.add(row['session_id'])
    return singles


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
            counts['other_people' if actor.get('kind') == 'user' else 'other_actors'] += 1
        elif _agent_act(actor):
            counts['agent_writes'] += 1
            if e['type'] == 'ask.answered':
                counts['agent_written_answers'] += 1
            elif e['type'].startswith('comment.'):
                counts['agent_written_comments'] += 1
        elif actor.get('act') is not None:
            counts['personal_token_authorship_unchecked'] += 1
        else:
            text = _event_words(e)
            if not text or not text.strip():
                counts['no_words'] += 1
                continue
            words.append(Word(f'dispatch:{e["id"]}', utc(e['created_at']), text, 'dispatch', event=e))
    seen = set()
    for i, r in sorted(enumerate(typed), key=lambda item: (item[1]['session_id'], item[1]['raw_line'])):
        ts, text = utc(r['ts']), r['text']
        key = r['session_id'], ts, text
        if not lo <= instant(ts) < hi:
            counts['outside_window'] += 1
        elif r['host'].startswith('legion-') and r['host'] != host:
            counts['daemon_notices' if re.search(DAEMON_NOTICE, text) else 'legion_host_other_typed_rows'] += 1
        elif r['host'] != host:
            counts['other_hosts'] += 1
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
        elif sender_needle(text) is None:
            counts['typed_authorship_unchecked'] += 1
        else:
            file_id = sha256(r['raw_file'].encode()).hexdigest()
            word_id = f'typed:{host}:{r["session_id"]}:{file_id}:{r["raw_line"]}'
            words.append(Word(word_id, ts, text, 'typed', host, r['session_id'], r['raw_file'], r['raw_line']))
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
    direct = []
    linked = {}
    loaded_at = {}
    prior_dispatch = []
    lower = instant(start)
    cutoff = lower - timedelta(days=1)
    try:
        def events():
            for e in dispatch_events(get, end):
                if direct_target(e) and instant(e['created_at']) >= cutoff and _event_words(e):
                    direct.append(e)
                if instant(e['created_at']) >= lower:
                    scanned['dispatch'] += 1
                elif (e['type'] in EVENT_KINDS and _owner(e['actor'], owner)
                      and e['actor'].get('act') is None and (_event_words(e) or '').strip()):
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
            for r in query(f'SELECT host, count() AS n, countIf(match(text, {ch_string(DAEMON_NOTICE)})) AS daemon '
                           f'FROM messages WHERE {where} AND host != {own_host} GROUP BY host'):
                if r['host'].startswith('legion-'):
                    off_host['daemon_notices'] += int(r['daemon'])
                    off_host['legion_host_other_typed_rows'] += int(r['n']) - int(r['daemon'])
                else:
                    off_host['other_hosts'] += int(r['n'])
        scanned['transcripts'] = len(typed) + off_host.total()
        target_ids = sorted({direct_target(e) for e in direct
                             if _owner(e['actor'], owner) and e['actor'].get('act') is None})
        candidates = list(typed)
        for offset in range(0, len(target_ids), 64):
            ids = ', '.join(map(ch_string, target_ids[offset:offset + 64]))
            delivery_end = (instant(end) + timedelta(days=1)).isoformat()
            for lo, hi in days(cutoff.isoformat(), delivery_end):
                candidates.extend(query(
                    "SELECT host, session_id, raw_file, raw_line, text, toString(ts, 'UTC') AS ts "
                    "FROM messages WHERE kind = 'user' AND role = 'user' "
                    f'AND session_id IN ({ids}) AND {ch_window("messages.ts", lo, hi)}'))
        candidates = list({(r['host'], r['session_id'], r['raw_file'], r['raw_line']): r
                           for r in candidates}.values())
        linked, rendered, ambiguous = _direct_rows(direct, candidates)
        counts['dispatch_rendered_rows'] += sum(
            candidates[i]['host'] == host and lower <= instant(candidates[i]['ts']) < instant(end)
            for i in rendered)
        counts['ambiguous_dispatch_rows'] += ambiguous
        typed = [row for i, row in enumerate(candidates) if row['host'] == host and i not in rendered
                 and lower <= instant(row['ts']) < instant(end)]
        sent = agent_written(typed, query)
        typed_words, counts = collect_words([], typed, sent, start, end, owner, host, counts)
        singles = _single_prompt_sessions(host, typed_words, query)
        for word in typed_words:
            is_single = word.session_id in singles
            counts['kept_single_prompt_rows'] += is_single
            words.append(replace(word, single_prompt=is_single))
        write_json(out_dir / 'direct-deliveries.json',
                   {'linked': linked, 'rendered': [candidates[i] for i in sorted(rendered)]})
        loaded_at = transcript_loads({host}, query)
        stamp = loaded_at[host]
        if scanned['transcripts'] and stamp and instant(stamp) >= instant(end):
            sources['transcripts'] = 'read'
        elif scanned['transcripts']:
            sources['transcripts'] = f'UNKNOWN: {host} last loaded at {stamp}, before {utc(end)}'
        counts.update(off_host)
        write_rows(out_dir / 'agent-written.jsonl', ({'message': typed[i], 'call': c} for i, c in sent.items()))
    except SourceError as exc:
        sources['transcripts'] = f'UNKNOWN: {exc}'
    complete, body_errors = [], []
    for word in words:
        row = linked.get(word.id)
        if row is not None:
            word = replace(word, **{key: row[key] for key in ('host', 'session_id', 'raw_file', 'raw_line')})
        if word.event and word.event['payload'].get('body_truncated'):
            try:
                body = (row['text'] if row is not None and len(row['text']) > len(word.text)
                        else _historical_body(word, get))
            except SourceError as exc:
                counts['dispatch_body_unknown'] += 1
                body_errors.append({'event_id': word.id, 'error': str(exc)})
                continue
            word = replace(word, text=body)
        complete.append(word)
    words = complete
    write_rows(out_dir / 'dispatch-body-errors.jsonl', body_errors)
    write_rows(out_dir / 'words.jsonl', (asdict(w) for w in sorted(words, key=lambda w: (instant(w.ts), w.id))))
    write_json(out_dir / 'prior-dispatch.json', prior_dispatch)
    receipt = PullReceipt(sources, dict(counts), len(words), scanned, loaded_at)
    write_json(out_dir / 'pull-receipt.json', asdict(receipt))
    return receipt
