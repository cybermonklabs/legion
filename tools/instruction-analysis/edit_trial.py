"""Test one instruction edit as a paired replay: the same requests, with the current or the revised text.

A case is one recorded model request at a moment where the edited instruction applies. The two
arms send that request with only the edited instruction text changed, N times each, through
Anthropic Message Batches on the gateway. A frozen mechanical measure (or a validated judge) scores
each proposed turn. The runner records proposed tool calls; it never executes them.
"""

import hashlib
import json
import random
import re
import statistics
from pathlib import Path

from edit_measures import measure
from rerun import _edit, _span, _wire_object
from sources import write_json
from unseen_gateway import GatewayStop


def _replace_json(path, value):
    """Write a claim in full, then rename it over the old one, so a reader never sees half a claim."""
    temporary = path.with_name(path.name + '.tmp')
    temporary.write_text(json.dumps(value, ensure_ascii=False))
    temporary.replace(path)


ARMS = ('current', 'revised')
_ANTHROPIC = 'anthropic-messages'
_RESPONSES = 'openai-responses'
_CASE_ID = re.compile(r'[A-Za-z0-9_-]{1,40}')
BATCH_BYTES = 24 * 1024 * 1024
BATCH_REQUESTS = 5000
BOOTSTRAP = 10000


class EditAnchor(ValueError):
    """An edited passage did not occur exactly once where the edit names it."""


def _text_fields(obj, api, scope):
    """JSON paths of the instruction (or user message) strings a substitution may change."""
    paths = []
    if api == _ANTHROPIC:
        if scope == 'instructions':
            system = obj.get('system')
            if isinstance(system, str):
                paths.append(['system'])
            elif isinstance(system, list):
                paths += [['system', i, 'text'] for i, b in enumerate(system)
                          if isinstance(b, dict) and b.get('type') == 'text']
        else:
            for i, message in enumerate(obj.get('messages') or []):
                if not isinstance(message, dict) or message.get('role') != 'user':
                    continue
                content = message.get('content')
                if isinstance(content, str):
                    paths.append(['messages', i, 'content'])
                elif isinstance(content, list):
                    paths += [['messages', i, 'content', j, 'text'] for j, b in enumerate(content)
                              if isinstance(b, dict) and b.get('type') == 'text']
    elif api == _RESPONSES:
        roles = ('developer', 'system') if scope == 'instructions' else ('user',)
        if scope == 'instructions' and isinstance(obj.get('instructions'), str):
            paths.append(['instructions'])
        for i, item in enumerate(obj.get('input') or []):
            if not isinstance(item, dict) or item.get('role') not in roles:
                continue
            content = item.get('content')
            if isinstance(content, str):
                paths.append(['input', i, 'content'])
            elif isinstance(content, list):
                paths += [['input', i, 'content', j, 'text'] for j, b in enumerate(content)
                          if isinstance(b, dict) and isinstance(b.get('text'), str)]
    else:
        raise ValueError(f'unsupported api {api}')
    return paths


def _get(obj, path):
    for key in path:
        obj = obj[key]
    return obj


def substitute(body, api, substitutions):
    """Apply each `{old, new, scope}` once, keeping every other byte of the request.

    `old` must occur exactly once across the scope's fields (instructions by default).
    """
    text = body.decode('utf-8') if isinstance(body, bytes) else body
    for sub in substitutions:
        old, new, scope = sub.get('old'), sub.get('new'), sub.get('scope', 'instructions')
        if not isinstance(old, str) or not old or not isinstance(new, str) or old == new:
            raise ValueError('a substitution needs distinct nonempty old text and a new text')
        if scope not in ('instructions', 'messages'):
            raise ValueError('substitution scope must be instructions or messages')
        obj = _wire_object(text)
        hits = [(path, _get(obj, path).count(old)) for path in _text_fields(obj, api, scope)]
        found = [(path, n) for path, n in hits if n]
        if sum(n for _, n in found) != 1:
            raise EditAnchor(f'{sub.get("name", "substitution")}: expected one occurrence, found '
                             f'{sum(n for _, n in found)}')
        path = found[0][0]
        start, stop, value = _span(text, path)
        lo = value.find(old)
        text = _edit(text, (start, stop, value, lo, lo + len(old)), new)
    return text.encode('utf-8')


def _masked(obj, api):
    copy = json.loads(json.dumps(obj))
    for path in _text_fields(copy, api, 'instructions'):
        parent = _get(copy, path[:-1])
        parent[path[-1]] = '<instruction>'
    return copy


def only_instructions_differ(current, revised, api):
    a, b = _wire_object(current.decode()), _wire_object(revised.decode())
    return _masked(a, api) == _masked(b, api) and a != b


def _names(keys):
    return isinstance(keys, (list, tuple)) and bool(keys) and all(isinstance(key, str) for key in keys)


def only_keys_differ(current, revised, keys):
    """Whether two requests differ, and only in the named top-level settings (a list of key names)."""
    if not _names(keys):
        raise ValueError(f'setting keys must be a nonempty list of names, not {keys!r}')
    a, b = _wire_object(current.decode()), _wire_object(revised.decode())
    rest = [{k: v for k, v in obj.items() if k not in keys} for obj in (a, b)]
    return rest[0] == rest[1] and a != b


def with_instruction(body, api, text, at='end'):
    """Add `text` as the last paragraph of the last instruction field, or the first of the first (`at='start'`)."""
    obj = _wire_object(body.decode())
    paths = _text_fields(obj, api, 'instructions')
    if not paths or not text.strip() or at not in ('start', 'end'):
        raise EditAnchor('a control needs instruction text in the request, a nonempty sentence and start or end')
    path = paths[0] if at == 'start' else paths[-1]
    parent, key = _get(obj, path[:-1]), path[-1]
    if at == 'start':
        parent[key] = text.strip() + '\n\n' + parent[key].lstrip('\n')
    else:
        parent[key] = parent[key].rstrip('\n') + '\n\n' + text.strip() + '\n'
    return json.dumps(obj, ensure_ascii=False).encode()


def with_reminder(body, text):
    """Append `text` as a system reminder to the request's last message, which must be the user's turn.

    The reminder is a text block after the message's own content (after any tool results), as Oh My Pi
    adds its own reminders. Anthropic Messages only.
    """
    obj = _wire_object(body.decode())
    messages = obj.get('messages') or []
    if not messages or messages[-1].get('role') != 'user' or not text.strip():
        raise EditAnchor('a reminder needs a last user message and a nonempty sentence')
    content = messages[-1]['content']
    blocks = [{'type': 'text', 'text': content}] if isinstance(content, str) else list(content)
    blocks.append({'type': 'text', 'text': f'<system-reminder>\n{text.strip()}\n</system-reminder>'})
    messages[-1]['content'] = blocks
    return json.dumps(obj, ensure_ascii=False).encode()


def _is_reminder(block):
    return (isinstance(block, dict) and block.get('type') == 'text' and isinstance(block.get('text'), str)
            and block['text'].startswith('<system-reminder>'))


def _last_message(obj):
    messages = obj.get('messages')
    if not isinstance(messages, list) or not messages or not isinstance(messages[-1], dict):
        return None
    return messages[-1]


def only_last_message_grew(current, revised):
    """Whether `revised` equals `current` except for system reminders appended to the last message."""
    a, b = _wire_object(current.decode()), _wire_object(revised.decode())
    last_a, last_b = _last_message(a), _last_message(b)
    if last_a is None or last_b is None:
        return False
    if {k: v for k, v in a.items() if k != 'messages'} != {k: v for k, v in b.items() if k != 'messages'}:
        return False
    if {k: v for k, v in last_a.items() if k != 'content'} != {k: v for k, v in last_b.items() if k != 'content'}:
        return False
    own = last_a.get('content')
    own = [{'type': 'text', 'text': own}] if isinstance(own, str) else own
    grown = last_b.get('content')
    if not isinstance(own, list) or not isinstance(grown, list) or grown[:len(own)] != own:
        return False
    added = grown[len(own):]
    return a['messages'][:-1] == b['messages'][:-1] and bool(added) and all(_is_reminder(x) for x in added)


def only_instructions_and_reminder_differ(current, revised, api):
    """Whether two requests differ, and only in instruction text and a trailing system reminder on the last message."""
    parsed = [_wire_object(body.decode()) for body in (current, revised)]
    differ = parsed[0] != parsed[1]
    for obj in parsed:
        last = _last_message(obj)
        content = last.get('content') if last else None
        if not (isinstance(content, list) and content and _is_reminder(content[-1])):
            return False
        last['content'] = content[:-1]
    return _masked(parsed[0], api) == _masked(parsed[1], api) and differ


def without_spans(body, api, pattern):
    """Remove every match of a compiled pattern from the instruction text.

    Returns the new body and the number of spans removed. Refuses a request with no match, and a removal
    that leaves an instruction field empty.
    """
    obj = _wire_object(body.decode())
    removed = 0
    for path in _text_fields(obj, api, 'instructions'):
        parent, key = _get(obj, path[:-1]), path[-1]
        parent[key], count = pattern.subn('', parent[key])
        if count and not parent[key].strip():
            raise EditAnchor('the removal leaves an instruction field empty')
        removed += count
    if not removed:
        raise EditAnchor('the layer to remove is not in this request')
    return json.dumps(obj, ensure_ascii=False).encode(), removed


def with_setting(body, path, value):
    """Set one request setting, such as `('output_config', 'effort')`, keeping every other field."""
    if not _names(path):
        raise ValueError(f'a setting path must be a nonempty list of names, not {path!r}')
    obj = _wire_object(body.decode())
    target = obj
    for key in path[:-1]:
        target = target.setdefault(key, {})
    target[path[-1]] = value
    return json.dumps(obj, ensure_ascii=False).encode()


def edit_substitutions(body, api, edit):
    """Split an edit into the case substitutions both arms get and the substitutions only `revised` gets.

    `edit` names `region` (the first and the last line's opening words of the edited passage as any
    recorded version wrote it), `current` (the live text), `revised` and optional `extra`
    substitutions. A request with an older version of the passage gets the live text in both arms,
    so the comparison is always live text against revised text.
    """
    obj = _wire_object(body.decode() if isinstance(body, bytes) else body)
    first, last = edit['region']
    found = []
    for path in _text_fields(obj, api, 'instructions'):
        value = _get(obj, path)
        start = value.find(first)
        while start != -1:
            tail = value.find(last, start)
            if tail == -1:
                raise EditAnchor(f'{edit["name"]}: region opens without its last line')
            end = value.find('\n', tail)
            found.append(value[start:len(value) if end == -1 else end])
            start = value.find(first, start + 1)
    if len(found) != 1:
        raise EditAnchor(f'{edit["name"]}: expected one region, found {len(found)}')
    case = [] if found[0] == edit['current'] else [
        {'name': 'live text', 'old': found[0], 'new': edit['current']}]
    return case, [{'name': edit['name'], 'old': edit['current'], 'new': edit['revised']}, *edit.get('extra', [])]


def build_arms(body, api, edit_substitutions, case_substitutions=()):
    """Return {'current', 'revised'} request bytes. Case substitutions (constructed cases) go in both."""
    current = substitute(body, api, case_substitutions) if case_substitutions else body
    revised = substitute(current, api, edit_substitutions)
    if not only_instructions_differ(current, revised, api):
        raise ValueError('the arms differ outside the instruction text')
    return {'current': current, 'revised': revised}


def batch_params(body):
    params = _wire_object(body.decode())
    params.pop('stream', None)
    return params


# Runner: a run directory holds plan.json, one params file per case and arm, batch claims and replies.

def _sha(data):
    return hashlib.sha256(data).hexdigest()


def plan_run(run_dir, cases, edit, samples):
    """Write each case's two arms and the sample schedule. Refuses an existing directory.

    The schedule alternates arms, and each current/revised pair of samples shares a batch, so provider
    drift over time affects both arms alike.
    """
    run_dir = Path(run_dir)
    run_dir.mkdir(mode=0o700)
    (run_dir / 'arms').mkdir()
    schedule, rows = [], []
    for case in cases:
        ident = case['id']
        if not _CASE_ID.fullmatch(ident):
            raise ValueError(f'invalid case id {ident!r}')
        body = Path(case['request']).read_bytes()
        if case.get('request_sha256') and _sha(body) != case['request_sha256']:
            raise ValueError(f'{ident}: request bytes differ from the frozen digest')
        api = case.get('api', _ANTHROPIC)
        normalize = []
        if 'revised_request' in case:
            # A whole-block swap (such as a different base prompt) gives its revised body directly.
            revised = Path(case['revised_request']).read_bytes()
            if case.get('revised_sha256') and _sha(revised) != case['revised_sha256']:
                raise ValueError(f'{ident}: revised bytes differ from the frozen digest')
            if case.get('case_substitutions'):
                raise ValueError(f'{ident}: a given revised body takes no case substitutions')
            arms = {'current': body, 'revised': revised}
            change, keys = case.get('change'), case.get('setting_keys')
            if change not in (None, 'last_message', 'instructions_and_reminder') or (change and keys is not None):
                raise ValueError(f'{ident}: unknown or conflicting declared change {change!r}')
            if keys is not None and not _names(keys):
                raise ValueError(f'{ident}: setting_keys must be a nonempty list of names')
            if change == 'last_message':
                same = only_last_message_grew(body, revised)
            elif change == 'instructions_and_reminder':
                same = only_instructions_and_reminder_differ(body, revised, api)
            elif keys is not None:
                same = only_keys_differ(body, revised, keys)
            else:
                same = only_instructions_differ(arms['current'], arms['revised'], api)
            if not same:
                raise ValueError(f'{ident}: the arms differ outside the declared change')
        else:
            if case.get('change') is not None or case.get('setting_keys') is not None:
                raise ValueError(f'{ident}: a declared change needs a given revised body')
            normalize, revise = edit_substitutions(body, api, edit)
            arms = build_arms(body, api, revise, [*normalize, *case.get('case_substitutions', ())])
        digests, model = {}, None
        for arm, data in arms.items():
            params = batch_params(data)
            if model not in (None, params['model']):
                raise ValueError(f'{ident}: the arms name different models')
            model = params['model']
            raw = json.dumps(params, ensure_ascii=False).encode()
            (run_dir / 'arms' / f'{ident}.{arm}.json').write_bytes(raw)
            digests[arm] = _sha(raw)
        for k in range(samples):
            for arm in ARMS:
                schedule.append({'custom_id': f'{ident}-{arm[0]}-{k}', 'case': ident, 'arm': arm, 'k': k,
                                 'model': model, 'bytes': (run_dir / 'arms' / f'{ident}.{arm}.json').stat().st_size})
        rows.append({'id': ident, 'arm_sha256': digests, 'normalized': bool(normalize)})
    write_json(run_dir / 'plan.json', {'edit': edit['name'], 'samples': samples, 'cases': rows,
                                       'schedule': schedule})
    return schedule


def _batches(schedule, max_bytes):
    """Groups under `max_bytes`, split only between sample pairs, so each pair shares a batch."""
    pairs, groups, current, size = [], [], [], 0
    for item in schedule:
        if pairs and pairs[-1][0]['case'] == item['case'] and pairs[-1][0]['k'] == item['k']:
            pairs[-1].append(item)
        else:
            pairs.append([item])
    for pair in pairs:
        weight = sum(item['bytes'] for item in pair)
        if current and (size + weight > max_bytes or len(current) + len(pair) > BATCH_REQUESTS
                        or pair[0]['model'] != current[0]['model']):
            groups.append(current)
            current, size = [], 0
        current.extend(pair)
        size += weight
    if current:
        groups.append(current)
    return groups


def submit_run(run_dir, gateway, headers, *, max_bytes=BATCH_BYTES):
    """Submit every sample no claim covers yet, in groups of at most `max_bytes`.

    A claim is written before its submission. A definite rejection (HTTP 400, 413 or 422) removes
    the claim, since nothing was accepted. Any other failure leaves a claim without a batch ID,
    which is ambiguous: the run never resubmits those samples, and collect refuses to go on.
    """
    run_dir = Path(run_dir)
    plan = json.loads((run_dir / 'plan.json').read_text())
    claims = run_dir / 'batches'
    claims.mkdir(exist_ok=True)
    claimed = set()
    for path in claims.glob('*.json'):
        claimed.update(json.loads(path.read_text())['custom_ids'])
    submitted = []
    for group in _batches([item for item in plan['schedule'] if item['custom_id'] not in claimed], max_bytes):
        ids = [item['custom_id'] for item in group]
        claim = claims / f'{ids[0]}.json'
        if claim.exists():
            raise ValueError(f'{claim.name}: a claim already names this group')
        _replace_json(claim, {'custom_ids': ids, 'batch_id': None, 'model': group[0]['model']})
        requests = [{'custom_id': item['custom_id'],
                     'params': json.loads((run_dir / 'arms' / f'{item["case"]}.{item["arm"]}.json').read_text())}
                    for item in group]
        try:
            batch_id = gateway.submit_batch(requests, headers)
        except GatewayStop as stop:
            if stop.http_status in (400, 413, 422):
                claim.unlink()
            raise
        _replace_json(claim, {'custom_ids': ids, 'batch_id': batch_id, 'model': group[0]['model']})
        submitted.append(batch_id)
    return submitted


def collect_run(run_dir, gateway):
    """Read each ended batch once into replies.jsonl. Returns the count of batches still running."""
    run_dir = Path(run_dir)
    replies = run_dir / 'replies.jsonl'
    done = set()
    if replies.exists():
        done = {json.loads(line)['batch_id'] for line in replies.read_text().splitlines() if line.strip()}
    pending = 0
    for claim in sorted((run_dir / 'batches').glob('*.json')):
        record = json.loads(claim.read_text())
        if record['batch_id'] is None:
            raise ValueError(f'{claim.name}: submission outcome unknown; recover the batch before collecting')
        if record['batch_id'] in done:
            continue
        if gateway.batch_status(record['batch_id']) != 'ended':
            pending += 1
            continue
        outputs = gateway.batch_results(record['batch_id'], record['model'], keep_blocks=True)
        lines = ''.join(json.dumps({'batch_id': record['batch_id'], 'custom_id': custom_id,
                                    **outputs.get(custom_id, {'status': 'missing'})}, ensure_ascii=False) + '\n'
                        for custom_id in record['custom_ids'])
        with replies.open('a', encoding='utf-8') as stream:
            stream.write(lines)
    return pending


# Scoring and the paired report.

def score_rows(plan, replies, cases, verdicts=None):
    """One row per scheduled sample: its case, arm and measured value (None when unmeasured).

    A case whose measure is `outcome_first` reads the judge's verdict for that sample from `verdicts`
    ({custom_id: True, False or None}); every other measure is mechanical.
    """
    by_case = {case['id']: case for case in cases}
    seen = {row['custom_id']: row for row in replies}
    scored = []
    for item in plan['schedule']:
        case = by_case[item['case']]
        reply = seen.get(item['custom_id'])
        value = None
        status = 'missing' if reply is None else reply.get('status')
        if status == 'ok':
            blocks = reply.get('blocks')
            if case.get('condition') is not None and not measure(case['condition'], blocks, case):
                status = 'condition_unmet'
            elif case['measure'] == 'outcome_first':
                value = (verdicts or {}).get(item['custom_id'])
            else:
                value = measure(case['measure'], blocks, case)
        scored.append({'case': item['case'], 'arm': item['arm'], 'k': item['k'], 'group': case['group'],
                       'status': status, 'value': value})
    return scored


def _quantile(values, q):
    values = sorted(values)
    position = (len(values) - 1) * q
    lo = int(position)
    hi = min(lo + 1, len(values) - 1)
    return values[lo] + (values[hi] - values[lo]) * (position - lo)


def paired_summary(scored, group, seed, level=0.95):
    """Per-arm rates and the mean per-case difference (revised minus current) with an interval at `level`.

    The interval resamples cases, then samples within each chosen case (two-stage bootstrap).
    A case needs at least one measured sample in each arm to count.
    """
    if not 0 < level < 1:
        raise ValueError(f'interval level must be between 0 and 1, not {level!r}')
    cells = {}
    for row in scored:
        if row['group'] != group or row['value'] is None:
            continue
        cells.setdefault(row['case'], {arm: [] for arm in ARMS})[row['arm']].append(1 if row['value'] else 0)
    cases = sorted(c for c, arms in cells.items() if all(arms[arm] for arm in ARMS))
    if not cases:
        return {'group': group, 'cases': 0, 'status': 'unmeasured'}
    rng = random.Random(seed)
    rate = {arm: statistics.fmean(statistics.fmean(cells[c][arm]) for c in cases) for arm in ARMS}
    pooled = {arm: [sum(sum(cells[c][arm]) for c in cases), sum(len(cells[c][arm]) for c in cases)] for arm in ARMS}
    per_case = {c: {arm: statistics.fmean(cells[c][arm]) for arm in ARMS} for c in cases}
    draws = []
    for _ in range(BOOTSTRAP):
        chosen = [rng.choice(cases) for _ in cases]
        total = 0.0
        for c in chosen:
            a, b = cells[c]['current'], cells[c]['revised']
            total += (sum(rng.choice(b) for _ in b) / len(b)) - (sum(rng.choice(a) for _ in a) / len(a))
        draws.append(total / len(chosen))
    unmeasured = sum(1 for row in scored if row['group'] == group and row['value'] is None)
    return {'group': group, 'cases': len(cases), 'rate': rate, 'pooled': pooled,
            'difference': rate['revised'] - rate['current'],
            'interval': [_quantile(draws, (1 - level) / 2), _quantile(draws, (1 + level) / 2)], 'level': level,
            'per_case': per_case, 'unmeasured_samples': unmeasured, 'status': 'measured'}


def preserved(summary, harm_direction, margin):
    """True when the preserved behaviour stays inside the margin, False when it crosses it, None if unmeasured.

    `harm_direction` is +1 when a rise in the measure is harm and -1 when a fall is.
    """
    if summary is None or summary.get('status') != 'measured':
        return None
    lo, hi = summary['interval']
    return hi < margin if harm_direction > 0 else lo > -margin


def decide(target, direction, preservations, margin):
    """Apply the preregistered rule to the target summary and a list of (summary, harm_direction) pairs."""
    if target.get('status') != 'measured':
        return 'unmeasured'
    lo, hi = target['interval']
    benefit = lo > 0 if direction > 0 else hi < 0
    harm = hi < 0 if direction > 0 else lo > 0
    kept = [preserved(summary, harm_direction, margin) for summary, harm_direction in preservations]
    if harm or False in kept:
        return 'reject'
    if benefit and kept and all(kept):
        return 'adopt'
    if benefit:
        return 'benefit, preservation unmeasured'
    return 'inconclusive'
