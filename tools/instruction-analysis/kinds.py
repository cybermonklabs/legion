from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict, dataclass
import hashlib
import json
import re

from sources import SourceError, write_json, write_rows

ROUND = 50
MIN_EPISODES = 300
MIN_ALPHA = 0.80
ID = re.compile(r'[a-z][a-z0-9_-]*\Z')


@dataclass(frozen=True)
class Kind:
    id: str
    definition: str
    include: str
    exclude: str
    examples: tuple[str, ...]
    alpha: float | None = None


@dataclass(frozen=True)
class Codebook:
    version: str
    kinds: tuple[Kind, ...]


def nominal_alpha(pairs):
    n = different = yes = 0
    for first, second in pairs:
        if first is None or second is None:
            continue
        n += 1
        different += first != second
        yes += int(first) + int(second)
    if not 0 < yes < 2 * n:
        return None
    expected = 2 * yes * (2 * n - yes) / (2 * n * (2 * n - 1))
    return 1 - different / n / expected


def discovery_done(n, totals):
    return (n >= MIN_EPISODES and len(totals) >= 3 and
            (totals[-1] - totals[-3]) <= 0.05 * totals[-3])


def checked_lines(episode, proposed):
    lines = {r['raw_line'] for side in ('before', 'after') for r in episode[side]}
    lines.add(episode['message']['raw_line'])
    if not proposed or any(type(line) is not int or line not in lines for line in proposed):
        raise ValueError('model cited a line outside the episode or cited no line')
    return tuple(sorted(set(proposed)))


def episode_state(e):
    return {'before': e['before'], 'after': e['after'],
            'human_message': {key: e['message'][key] for key in ('raw_line', 'text')}}


def _discover_one(e, labels, adjudicate):
    state = episode_state(e)
    prompt = ('Independently name each distinct mistake the human message corrects in the agent\'s preceding '
              'actions. Distinguish corrections from new requests, approvals or clarifications. Do not infer '
              'instruction causes. Give {"failures":[{"description": string, "lines": [raw line numbers]}]}; '
              'use an empty failures array for no failure.')
    proposals = [reader('free label', prompt, state)['failures'] for reader in labels]
    candidates = []
    bad_citations = 0
    for reader_index, items in enumerate(proposals):
        for item in items:
            try:
                lines = checked_lines(e, item['lines'])
            except (ValueError, TypeError, KeyError):
                bad_citations += 1
                continue
            candidates.append({'id': len(candidates), 'reader': reader_index,
                               'description': item['description'], 'lines': lines})
    if not candidates:
        return {'episode_id': e['id'], 'proposals': [], 'supported': [],
                'bad_citations': bad_citations}
    result = adjudicate('check evidence',
                        'Drop any proposed mistake not established by these episode lines and the human correction. '
                        'Return {"supported": [candidate ids]}. Keep no guess about instruction causes.',
                        {'episode': state, 'candidates': candidates})
    supported = result['supported']
    if any(type(i) is not int or not 0 <= i < len(candidates) for i in supported):
        raise ValueError('evidence check cited an unknown candidate')
    return {'episode_id': e['id'], 'proposals': candidates, 'supported': sorted(set(supported)),
            'bad_citations': bad_citations}


def _merge(kinds, records, adjudicate):
    items = []
    for record in records:
        for index in record['supported']:
            items.append({'id': len(items), 'description': record['proposals'][index]['description'],
                          'episode': record['episode_id']})
    if not items:
        return kinds, {'items': [], 'assignments': [], 'new_kinds': []}
    answer = adjudicate('merge failure kinds',
                        'Map every supported failure to exactly one kind. Merge descriptions that name the same '
                        'observable failure; keep all existing kind IDs and create new IDs only for new behavior. '
                        'Do not invent failures. Return {"assignments": [{"item": integer, "kind": id}], '
                        '"new_kinds": [{"id": lowercase slug, "definition": string, "include": string, '
                        '"exclude": string}]}. Include and exclude are concrete tests, not repeated titles.',
                        {'existing': [asdict(k) for k in kinds.values()], 'failures': items})
    merged = dict(kinds)
    for row in answer['new_kinds']:
        name = row['id']
        if not ID.fullmatch(name) or name in merged or name == 'no_failure':
            raise ValueError('kind merger returned an invalid or repeated new kind ID')
        fields = [row[key] for key in ('definition', 'include', 'exclude')]
        if not all(isinstance(value, str) and value.strip() for value in fields):
            raise ValueError('kind merger returned an empty definition or test')
        merged[name] = Kind(name, *fields, ())
    examples = defaultdict(list)
    assigned = set()
    for row in answer['assignments']:
        index, name = row['item'], row['kind']
        if type(index) is not int or not 0 <= index < len(items) or index in assigned or name not in merged:
            raise ValueError('kind merger returned a duplicate or invalid assignment')
        assigned.add(index)
        examples[name].append(items[index]['episode'])
    if len(assigned) != len(items) or any(name not in examples for name in merged.keys() - kinds.keys()):
        raise ValueError('kind merger left out a failure or added a kind without evidence')
    for name, new_examples in examples.items():
        kind = merged[name]
        merged[name] = Kind(kind.id, kind.definition, kind.include, kind.exclude,
                            tuple(dict.fromkeys((*kind.examples, *new_examples)))[:4])
    return merged, {'items': items, **answer}


def closed_read(reader, episode, kinds, purpose):
    answer = reader(purpose,
                    'Apply only these definitions to mistakes this human message corrects. A new request, '
                    'clarification, or unrelated mistake is not a correction. Return {"kinds": [matching kind IDs]}; '
                    'return an empty array for no matching mistake.',
                    {'episode': episode_state(episode), 'kinds': [asdict(kind) for kind in kinds]})
    found = answer['kinds']
    allowed = {kind.id for kind in kinds}
    if (not isinstance(found, list) or any(not isinstance(name, str) or name not in allowed for name in found)
            or len(set(found)) != len(found)):
        raise ValueError('closed reader returned unknown or repeated kind IDs')
    return set(found)


def freeze_codebook(episodes, readers, adjudicate, out_dir, workers):
    kinds, totals, probes, merge_rounds = {}, [0], [], []
    if len(episodes) < MIN_EPISODES + ROUND:
        raise SourceError(f'kind discovery needs at least {MIN_EPISODES + ROUND} linked messages outside the audit')

    def probe(episode):
        for _ in range(3):
            try:
                return _discover_one(episode, readers, adjudicate)
            except SourceError as exc:
                problem = str(exc)
                break
            except (ValueError, KeyError, TypeError) as exc:
                problem = type(exc).__name__
        return {'episode_id': episode['id'], 'error': problem}

    def check(episode):
        reads = []
        for reader in readers:
            try:
                reads.append(sorted(closed_read(reader, episode, definitions, 'freeze check')))
            except (SourceError, ValueError, KeyError, TypeError):
                reads.append(None)
        return dict(episode_id=episode['id'], reads=reads)

    n = offset = 0
    with ThreadPoolExecutor(max_workers=workers) as pool:
        while offset < len(episodes) - ROUND:
            batch = []
            while len(batch) < ROUND and offset < len(episodes) - ROUND:
                stop = min(offset + ROUND - len(batch), len(episodes) - ROUND)
                rows = list(pool.map(probe, episodes[offset:stop]))
                probes.extend(rows)
                batch.extend(row for row in rows if 'error' not in row)
                offset = stop
            if len(batch) != ROUND:
                break
            for attempt in range(3):
                try:
                    kinds, receipt = _merge(kinds, batch, adjudicate)
                except (ValueError, KeyError, TypeError):
                    if attempt == 2:
                        raise
                else:
                    merge_rounds.append(receipt)
                    break
            totals.append(len(kinds))
            n += ROUND
            if discovery_done(n, totals):
                break
        write_rows(out_dir / 'discovery.jsonl', probes)
        write_rows(out_dir / 'merge-rounds.jsonl', merge_rounds)
        if not discovery_done(n, totals):
            raise SourceError('kind discovery did not reach two quiet rounds before the validation reserve')
        definitions = tuple(kinds.values())
        validation_results = list(pool.map(check, episodes[offset:offset + ROUND])) if kinds else []
    write_rows(out_dir / 'freeze-check.jsonl', validation_results)
    observed = defaultdict(set)
    for receipt in merge_rounds:
        for assignment in receipt['assignments']:
            observed[assignment['kind']].add(receipt['items'][assignment['item']]['episode'])
    sessions = {e['id']: e.get('session_id', e['id']) for e in episodes}
    frozen, assessed = [], []
    for kind in definitions:
        scores = [(kind.id in first, kind.id in second) for row in validation_results
                  for first, second in [row['reads']] if first is not None and second is not None]
        alpha = nominal_alpha(scores)
        measured = Kind(kind.id, kind.definition, kind.include, kind.exclude, kind.examples, alpha)
        support = observed[kind.id]
        assessed.append({**asdict(measured), 'observed_messages': len(support),
                         'observed_sessions': len({sessions[eid] for eid in support}), 'compared': len(scores)})
        if alpha is not None and alpha >= MIN_ALPHA:
            frozen.append(measured)
    version = hashlib.sha256(json.dumps([asdict(k) for k in frozen], sort_keys=True).encode()).hexdigest()
    book = Codebook(version, tuple(frozen))
    write_json(out_dir / 'codebook.json', {**asdict(book), 'round_counts': totals,
        'discovery_count': n, 'validation_count': len(validation_results),
        'discovery_unknown': sum('error' in row for row in probes),
        'discovery_bad_citations': sum(row.get('bad_citations', 0) for row in probes),
        'freeze_read_unknown': sum(None in row['reads'] for row in validation_results),
        'assessed_kinds': assessed})
    return book
