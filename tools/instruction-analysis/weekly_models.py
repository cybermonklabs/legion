"""Frozen questions, classification routes, and blind weekly readers."""

import json
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from math import isfinite

from kinds import Kind, _merge, _proposal, checked_lines, episode_state
from models import JEV, MODEL_SYSTEM, OPUS, _answer
from sources import SourceError, redact_credentials
from weekly_audit import OUTCOMES, provisional_kinds
from weekly_store import digest, encode

FREE_PROMPT = ('Independently name each distinct mistake the human message corrects in the agent’s preceding '
               'actions. Exclude new requests, approvals, clarifications, and guesses about instructions. '
               'Return {"failures":[{"description":"short, specific sentence","lines":[raw line numbers]}]} '
               'or an empty failures list when no mistake is established.')
CLOSED_PROMPT = ('Apply each supplied kind independently to mistakes the human message corrects. A new request, '
                 'approval, or clarification alone is not a correction. Say yes only with directly supporting '
                 'agent evidence. Use unknown when the source does not settle the label. Return '
                 '{"cells":{"kind_id":{"outcome":"yes|no|unknown","reason":"one sentence",'
                 '"lines":[raw line numbers]}}}, once per supplied kind. Cite source lines; do not invent evidence.')
ADJUDICATE_PROMPT = CLOSED_PROMPT + (' Independently resolve the listed disagreements, using the source rather '
                                    'than assuming either reader was right.')


def question(kind):
    return {'type': 'noul', 'instructions': 'Does the human message correct this agent failure: ' + kind['definition'],
            'criteria': {'true': kind['include'], 'false': kind['exclude']}}


def trusted_directions(kinds, table):
    def identity(value):
        return sha256(json.dumps(value, sort_keys=True, ensure_ascii=False).encode()).hexdigest()

    questions = {name: question(kind) for name, kind in kinds.items()}
    directions = {}
    for name, kind in kinds.items():
        row = table.get('kinds', {}).get(name, {})
        definition = {key: kind[key] for key in ('id', 'definition', 'include', 'exclude')}
        compatible = (row.get('model') == table.get('model') == JEV
                      and table.get('questions', {}).get(name) == questions[name]
                      and row.get('definition_sha256') == identity(definition)
                      and row.get('question_sha256') == identity(questions[name]))
        accepted = set(row.get('trusted_directions', ())) if compatible else set()
        directions[name] = accepted & {'yes', 'no'}
    return questions, directions


def _jev(jev, state, questions):
    try:
        model, probabilities = jev(state, questions)
        if model == JEV and isinstance(probabilities, dict):
            return probabilities, None
    except SourceError as exc:
        return {}, redact_credentials(str(exc))[:160]
    except (ValueError, TypeError, KeyError):
        return {}, 'invalid Jev response'
    return {}, 'unexpected Jev model or response'


def _probability(vector, name):
    p = vector.get(name)
    return p if type(p) in (float, int) and isfinite(p) and 0 <= p <= 1 else None


def _checked_cells(reply, names, episode):
    cells = reply.get('cells') if isinstance(reply, dict) else None
    if not isinstance(cells, dict) or cells.keys() != names.keys():
        return {}
    checked = {}
    for name, value in cells.items():
        if not isinstance(value, dict):
            continue
        status, reason = value.get('outcome'), value.get('reason')
        if not isinstance(status, str) or status not in OUTCOMES:
            continue
        if not isinstance(reason, str) or not reason.strip() or len(reason) > 1200:
            continue
        lines = value.get('lines')
        try:
            lines = list(checked_lines(episode, lines)) if lines else []
        except (KeyError, TypeError, ValueError):
            continue
        if status == 'yes' and not lines:
            continue
        checked[name] = {'outcome': status, 'reason': redact_credentials(reason), 'lines': lines}
    return checked


def classify(episodes, questions, directions, jev, opus, stage, *, checkpoint=None):
    requests, cells = {}, {}
    linked = [row for row in episodes.values() if row['status'] == 'linked']

    def score(episode):
        vector, reason = _jev(jev, episode_state(episode), questions)
        return {'values': {kind: _probability(vector, kind) for kind in questions}, 'failure': reason}

    def score_all():
        with ThreadPoolExecutor(max_workers=4) as workers:
            return dict(zip((e['id'] for e in linked), workers.map(score, linked), strict=True))

    scores = checkpoint(score_all) if checkpoint is not None else score_all()
    for ident, episode in episodes.items():
        fallback = {}
        for name in questions:
            row = {'episode_id': ident, 'kind': name, 'outcome': 'unknown', 'probability': None,
                   'route': 'evidence_unavailable', 'judge': None}
            cells[ident, name] = row
            if ident not in scores:
                continue
            p = row['probability'] = scores[ident]['values'][name]
            if p is None:
                row['jev_failure'] = scores[ident]['failure'] or 'missing probability for this kind'
            sign = ('no' if p <= .3 else 'yes' if p >= .7 else 'abstain') if p is not None else None
            if sign in directions[name]:
                row.update(outcome=sign, route='jev_firm', judge=JEV)
                continue
            row['route'] = ('claude_unread' if sign is None else 'claude_abstention' if sign == 'abstain'
                            else 'claude_untrusted_direction')
            fallback[name] = questions[name]
        if fallback:
            requests[ident] = (CLOSED_PROMPT, {'episode': episode_state(episode), 'questions': fallback})
    replies = opus('classify-' + stage, requests) if requests else {}
    for ident, (_, state) in requests.items():
        decisions = _checked_cells(replies.get(ident), state['questions'], episodes[ident])
        for name in state['questions']:
            if name in decisions:
                cells[ident, name].update(decisions[name], judge=OPUS)
            else:
                cells[ident, name]['opus_failure'] = 'unread Opus batch member or judgment'
    return list(cells.values())


def discover(episodes, frozen, free_read, merge_read, checkpoint):
    jobs = {key: (FREE_PROMPT, episode_state(episode)) for key, episode in episodes.items()}
    responses = free_read('discover-free', jobs) if jobs else {}
    records, missing = [], []
    for ident, episode in episodes.items():
        try:
            _, discovered, bad = _proposal(episode, responses[ident])
        except (KeyError, TypeError, ValueError):
            missing.append(ident)
            continue
        if bad:
            missing.append(ident)
        records.append({'episode_id': ident, 'supported': list(range(len(discovered))),
                        'proposals': [{'description': text, 'lines': lines} for text, lines in discovered]})
    kinds = {name: Kind(name, k['definition'], k['include'], k['exclude'], ()) for name, k in frozen.items()}
    _, merge = _merge(kinds, records, merge_read, checkpoint)
    membership = {item['id']: item['episode'] for item in merge['items']}
    grouped = {name: {'id': name, 'definition': kind.definition, 'include': kind.include,
                      'exclude': kind.exclude, 'members': []} for name, kind in kinds.items()}
    grouped.update((row['id'], {**row, 'members': []}) for row in merge['new_kinds'])
    for row in merge['assignments']:
        grouped[row['kind']]['members'].append(row['item'])
    return provisional_kinds([g for g in grouped.values() if g['members']], membership, frozen), {
        'free_labels': records, 'unread_free_labels': missing, 'grouping': merge,
    }


def model_audit(episodes, questions, model_a, model_b, third):
    jobs = {key: (CLOSED_PROMPT, {'episode': episode_state(e), 'questions': questions})
            for key, e in episodes.items()}
    first, second = model_a('audit-first', jobs), model_b('audit-second', jobs)
    checked, remaining = {}, {}
    coverage = {name: {'first_definite': 0, 'second_definite': 0, 'paired': 0, 'third_checked': 0}
                for name in questions}
    for ident, (_, state) in jobs.items():
        left = _checked_cells(first.get(ident), questions, episodes[ident])
        right = _checked_cells(second.get(ident), questions, episodes[ident])
        differences = {}
        for name, q in questions.items():
            a = left.get(name, {}).get('outcome', 'unknown')
            b = right.get(name, {}).get('outcome', 'unknown')
            coverage[name]['first_definite'] += a != 'unknown'
            coverage[name]['second_definite'] += b != 'unknown'
            if a == 'unknown' or b == 'unknown':
                continue
            coverage[name]['paired'] += 1
            if a == b:
                checked[ident, name] = a
            else:
                differences[name] = q
        if differences:
            remaining[ident] = (ADJUDICATE_PROMPT, {**state, 'questions': differences})
    for ident, reply in third('audit-third', remaining).items() if remaining else ():
        for kind, row in _checked_cells(reply, remaining[ident][1]['questions'], episodes[ident]).items():
            if row['outcome'] != 'unknown':
                checked[ident, kind] = row['outcome']
                coverage[kind]['third_checked'] += 1
    return checked, coverage


class BatchReader:
    def __init__(self, store, client, model):
        self.store, self.client, self.model = store, client, model

    def __call__(self, stage, jobs):
        request, keys, answers, usage = [], {}, {}, Counter()
        for key, (prompt, state) in jobs.items():
            ident = digest(key.encode())[:60]
            keys[ident] = key
            content = prompt + '\n\nCase data in JSON:\n' + json.dumps(redact_credentials(state), ensure_ascii=False)
            request.append({'custom_id': ident, 'params': {'model': self.model, 'system': MODEL_SYSTEM,
                            'messages': [{'role': 'user', 'content': content}], 'max_tokens': 8192}})
        for ident, member in self.client.run(stage, request).items():
            message = member.get('message', {})
            for field, value in message.get('usage', {}).items():
                if type(value) is int and value >= 0:
                    usage[field] += value
            if (member.get('type') == 'succeeded' and message.get('model') == self.model
                    and message.get('stop_reason') == 'end_turn'):
                try:
                    answers[keys[ident]] = _answer('anthropic', stage, message)
                except (SourceError, KeyError, TypeError, ValueError):
                    continue
        self.store.seal('usage/' + stage + '.json', encode({'model': self.model, 'tokens': dict(usage)}))
        return answers
