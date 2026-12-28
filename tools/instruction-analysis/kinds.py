from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict, dataclass
import hashlib
import json
import re

from sources import MergeIncomplete, SourceError, redact_credentials, write_json, write_rows

ROUND = 50
MIN_EPISODES = 300
MIN_ALPHA = 0.80
MERGE_WIDTH = 60
MAX_LABEL_BYTES = 1024
MAX_KIND_TEXT_BYTES = 512
MAX_KIND_ID = 80
MERGE_PURPOSE = 'merge failure kinds'
CHECKPOINT_VERSION = 1
OUTSIDE_CODEBOOK = 'outside_codebook'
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


def _served_model(reply):
    model = reply.get('_model')
    return (model.strip() or None) if isinstance(model, str) else None


def _answer_path(cache, reader, purpose, prompt, state, scope):
    identity = getattr(reader, 'cache_identity', None)
    if cache is not None and identity is not None:
        key = json.dumps([CHECKPOINT_VERSION, purpose, prompt, state, scope, identity], sort_keys=True)
        return cache / (hashlib.sha256(key.encode()).hexdigest() + '.json')
    return None


def _checked_answer(path, reader, purpose, prompt, state, check):
    if path is not None:
        try:
            with path.open(encoding='utf-8') as stream:
                answer = json.load(stream)
            if _served_model(answer) is not None:
                return check(answer)
        except (FileNotFoundError, ValueError, KeyError, TypeError, AttributeError):
            pass
    answer = reader(purpose, prompt, state)
    if path is not None:
        answer = redact_credentials(answer)
    result = check(answer)
    if path is not None and _served_model(answer) is not None:
        write_json(path, answer, replace=True)
    return result


def _read_answer(cache, reader, purpose, prompt, state, scope, check):
    path = _answer_path(cache, reader, purpose, prompt, state, scope)
    return _checked_answer(path, reader, purpose, prompt, state, check)


def _bounded_text(text, limit):
    return isinstance(text, str) and text.strip() and len(json.dumps(text, ensure_ascii=False).encode()) <= limit + 2


def _proposal(episode, answer):
    failures = answer['failures']
    if not isinstance(failures, list):
        raise ValueError('discovery proposal did not return a failures list')
    proposals, bad_citations = [], 0
    for item in failures:
        try:
            lines = checked_lines(episode, item['lines'])
        except (ValueError, TypeError, KeyError):
            bad_citations += 1
            continue
        description = item['description']
        if not _bounded_text(description, MAX_LABEL_BYTES):
            raise ValueError('discovery proposal returned an empty or overlong description')
        proposals.append((description, lines))
    return _served_model(answer), proposals, bad_citations


def _supported(answer, count):
    supported = answer['supported']
    if (not isinstance(supported, list)
            or any(type(i) is not int or not 0 <= i < count for i in supported)):
        raise ValueError('evidence check cited an unknown candidate')
    return _served_model(answer), sorted(set(supported))


def _discover_one(e, labels, adjudicate, cache=None):
    state = episode_state(e)
    prompt = ('Independently name each distinct mistake the human message corrects in the agent\'s preceding '
              'actions. Distinguish corrections from new requests, approvals or clarifications. Do not infer '
              'instruction causes. Give {"failures":[{"description": string, "lines": [raw line numbers]}]}; '
              'use a short, specific sentence for each description and an empty failures array for no failure.')
    proposals = [_read_answer(cache, reader, 'free label', prompt, state, (e['id'], index),
                              lambda answer: _proposal(e, answer))
                 for index, reader in enumerate(labels)]
    models = [model for model, _, _ in proposals]
    record = {'episode_id': e['id'], 'proposal_models': models}
    if None in models:
        return {**record, 'error': 'discovery proposal has no served model'}
    if len(set(models)) != len(models):
        return {**record, 'error': 'discovery proposals used the same served model'}
    candidates = []
    for reader_index, (_, items, _) in enumerate(proposals):
        for description, lines in items:
            candidates.append({'id': len(candidates), 'reader': reader_index,
                               'description': description, 'lines': lines})
    record.update(proposals=candidates, bad_citations=sum(bad for _, _, bad in proposals))
    if not candidates:
        return {**record, 'supported': []}
    evidence_model, supported = _read_answer(
        cache, adjudicate, 'check evidence',
        'Drop any proposed mistake not established by these episode lines and the human correction. '
        'Return {"supported": [candidate ids]}. Keep no guess about instruction causes.',
        {'episode': state, 'candidates': candidates}, e['id'], lambda answer: _supported(answer, len(candidates)))
    record['evidence_model'] = evidence_model
    if evidence_model is None:
        return {**record, 'error': 'discovery evidence check has no served model'}
    if evidence_model in models:
        return {**record, 'error': 'discovery evidence check used a proposal model'}
    return {**record, 'supported': supported}


def _kind_payload(kind):
    return dict(id=kind.id, definition=kind.definition, include=kind.include, exclude=kind.exclude)


def _merge_answer(answer, ids, existing, match_only):
    additions = {}
    if not isinstance(answer['new_kinds'], list) or not isinstance(answer['assignments'], list):
        raise ValueError('kind merger did not return lists of assignments and new kinds')
    if match_only and answer['new_kinds']:
        raise ValueError('kind matcher proposed a new kind')
    for row in answer['new_kinds']:
        name = row['id']
        if (not isinstance(name, str) or len(name) > MAX_KIND_ID or not ID.fullmatch(name)
                or name in existing or name in additions or name in ('no_failure', OUTSIDE_CODEBOOK)):
            raise ValueError('kind merger returned an invalid or repeated new kind ID')
        fields = [row[key] for key in ('definition', 'include', 'exclude')]
        if not all(_bounded_text(value, MAX_KIND_TEXT_BYTES) for value in fields):
            raise ValueError('kind merger returned an empty or overlong definition or test')
        additions[name] = Kind(name, *fields, ())
    allowed = existing | additions.keys()
    assigned = {}
    for row in answer['assignments']:
        index, name = row['item'], row['kind']
        if (type(index) is not int or index not in ids or index in assigned
                or not (name is None and match_only or isinstance(name, str) and name in allowed)):
            raise ValueError('kind merger returned a duplicate or invalid assignment')
        assigned[index] = name
    if len(assigned) != len(ids) or additions.keys() - set(assigned.values()):
        raise ValueError('kind merger left out a failure or added a kind without evidence')
    return assigned, additions, _served_model(answer)


def _merge_batches(items, existing, adjudicate, cache, *, match_only=False):
    catalog = [_kind_payload(kind) for kind in existing]
    names = {kind.id for kind in existing}
    if len(items) + len(catalog) > MERGE_WIDTH or any(
            len(kind['id']) > MAX_KIND_ID or not all(_bounded_text(kind[field], MAX_KIND_TEXT_BYTES)
                for field in ('definition', 'include', 'exclude')) for kind in catalog):
        raise SourceError('kind merge input exceeded the bounded catalog')
    if match_only:
        prompt = ('Each item is an observed failure description or a candidate definition. '
                  'For every item, choose an existing ID only if it describes the same observable failure, '
                  'or null if none of these existing kinds matches. Do not merge distinct failures or invent '
                  'kinds. Return {"assignments": [{"item": integer, "kind": id or null}], "new_kinds": []}.')
    else:
        prompt = ('Map every supported failure to exactly one kind. Merge descriptions that name the same '
                  'observable failure; keep all existing kind IDs and create new IDs only for new behavior. '
                  f'Kind IDs "no_failure" and "{OUTSIDE_CODEBOOK}" are reserved. '
                  'Do not invent failures. Return {"assignments": [{"item": integer, "kind": id}], '
                  '"new_kinds": [{"id": lowercase slug, "definition": string, "include": string, '
                  '"exclude": string}]}. Use a short sentence for each definition and concrete test, '
                  f'at most {MAX_KIND_TEXT_BYTES} bytes per field after JSON escaping.')

    def state(batch):
        return {'existing': catalog, 'failures': batch, 'match_only': match_only}

    def call(payload, path):
        ids = {item['id'] for item in payload['failures']}
        for attempt in range(3):
            try:
                return _checked_answer(path, adjudicate, MERGE_PURPOSE, prompt, payload,
                                       lambda answer: _merge_answer(answer, ids, names, match_only))
            except (ValueError, KeyError, TypeError):
                if attempt == 2:
                    raise

    full = state(items)
    full_path = _answer_path(cache, adjudicate, MERGE_PURPOSE, prompt, full, None)
    if len(items) == 1:
        yield call(full, full_path)
        return
    middle = len(items) // 2
    first = state(items[:middle])
    split_of = ('half of', full_path.stem) if full_path is not None else None
    first_path = _answer_path(cache, adjudicate, MERGE_PURPOSE, prompt, first, split_of)
    if first_path is None or not first_path.exists():
        try:
            result = call(full, full_path)
        except MergeIncomplete:
            pass
        else:
            yield result
            return
    yield call(first, first_path)
    second = state(items[middle:])
    yield call(second, _answer_path(cache, adjudicate, MERGE_PURPOSE, prompt, second, split_of))


def _catalog_matches(candidates, prior, adjudicate, cache, models):
    matches = {}
    width = MERGE_WIDTH // 2
    for start in range(0, len(candidates), width):
        pending = candidates[start:start + width]
        for page in range(0, len(prior), width):
            if not pending:
                break
            for assigned, _, model in _merge_batches(pending, prior[page:page + width], adjudicate, cache,
                                                     match_only=True):
                models.add(model)
                matches.update((index, name) for index, name in assigned.items() if name is not None)
            pending = [candidate for candidate in pending if candidate['id'] not in matches]
    return matches


def _reconcile(proposals, prior, merged, adjudicate, cache, models):
    candidates = [
        {'id': index, 'description': kind.definition, 'include': kind.include, 'exclude': kind.exclude}
        for index, kind in enumerate(proposals.values())]
    matches = _catalog_matches(candidates, prior, adjudicate, cache, models)
    canonical = {}
    for index, proposed in enumerate(proposals.values()):
        name = matches.get(index)
        if name is None:
            name = proposed.id
            suffix = 2
            while name in merged:
                ending = f'_{suffix}'
                name = proposed.id[:MAX_KIND_ID - len(ending)] + ending
                suffix += 1
            merged[name] = Kind(name, proposed.definition, proposed.include, proposed.exclude, ())
        canonical[proposed.id] = name
    return canonical


def _merge(kinds, records, adjudicate, cache=None):
    items = []
    for record in records:
        for index in record['supported']:
            items.append({'id': len(items), 'description': record['proposals'][index]['description'],
                          'episode': record['episode_id']})
    if not items:
        return kinds, {'items': [], 'assignments': [], 'new_kinds': []}
    if any(not _bounded_text(item['description'], MAX_LABEL_BYTES) for item in items):
        raise SourceError('supported failure description exceeded the bounded merge input')
    existing = tuple(kinds.values()) if len(items) + len(kinds) <= MERGE_WIDTH else ()
    merged = dict(kinds)
    models, assigned = set(), {}
    if kinds and not existing:
        # Compare the evidence descriptions before a grouping step replaces
        # them with broader wording that may no longer match a frozen kind.
        assigned = _catalog_matches(items, tuple(kinds.values()), adjudicate, cache, models)
    unassigned = [item for item in items if item['id'] not in assigned]
    for start in range(0, len(unassigned), MERGE_WIDTH):
        batch = unassigned[start:start + MERGE_WIDTH]
        for local, additions, model in _merge_batches(batch, existing, adjudicate, cache):
            models.add(model)
            if additions:
                prior = [kind for name, kind in merged.items() if name not in kinds]
                canonical = _reconcile(additions, prior, merged, adjudicate, cache, models)
            else:
                canonical = {}
            assigned.update((item, canonical.get(kind, kind)) for item, kind in local.items())
    if len(assigned) != len(items):
        raise ValueError('kind merger left out a failure')
    examples = defaultdict(list)
    assignments = []
    for index, item in enumerate(items):
        name = assigned[index]
        assignments.append({'item': index, 'kind': name})
        examples[name].append(item['episode'])
    for name, new_examples in examples.items():
        kind = merged[name]
        merged[name] = Kind(kind.id, kind.definition, kind.include, kind.exclude,
                            tuple(dict.fromkeys((*kind.examples, *new_examples)))[:4])
    receipt = {'items': items, 'assignments': assignments,
               'new_kinds': [_kind_payload(kind) for name, kind in merged.items() if name not in kinds]}
    models.discard(None)
    if len(models) == 1:
        receipt['_model'] = next(iter(models))
    elif models:
        receipt['served_models'] = sorted(models)
    return merged, receipt


def closed_read(reader, episode, kinds, purpose, *, allow_outside=False):
    found, _ = _closed_read(reader, episode, kinds, purpose, allow_outside=allow_outside)
    return found


def _closed_read(reader, episode, kinds, purpose, *, allow_outside=False, cache=None, slot=None):
    prompt = ('Apply only these definitions to mistakes this human message corrects. A new request, '
              'clarification, or unrelated mistake is not a correction. Return {"kinds": [matching kind IDs]}; ')
    if allow_outside:
        prompt += (f'return {{"kinds": ["{OUTSIDE_CODEBOOK}"]}} for a correction that matches none of these '
                   'definitions. Do not combine it with named kinds, and return an empty array for no correction.')
    else:
        prompt += 'return an empty array for no matching mistake.'
    state = {'episode': episode_state(episode), 'kinds': [asdict(kind) for kind in kinds]}
    return _read_answer(cache, reader, purpose, prompt, state, (episode['id'], slot),
                        lambda answer: _closed_answer(answer, kinds, allow_outside))


def _closed_answer(answer, kinds, allow_outside):
    found = answer['kinds']
    if allow_outside and found == [OUTSIDE_CODEBOOK]:
        return {OUTSIDE_CODEBOOK}, _served_model(answer)
    allowed = {kind.id for kind in kinds}
    if (not isinstance(found, list)
            or any(not isinstance(name, str) or name == OUTSIDE_CODEBOOK or name not in allowed for name in found)
            or len(set(found)) != len(found)):
        raise ValueError('closed reader returned unknown or repeated kind IDs')
    return set(found), _served_model(answer)


def freeze_codebook(episodes, readers, adjudicate, out_dir, workers):
    kinds, totals, probes, merge_rounds = {}, [0], [], []
    if len(episodes) < MIN_EPISODES + ROUND:
        raise SourceError(f'kind discovery needs at least {MIN_EPISODES + ROUND} linked messages outside the audit')
    cache = out_dir / '.kind-checkpoints'
    cache.mkdir(mode=0o700, exist_ok=True)
    if cache.is_symlink() or cache.stat().st_mode & 0o077:
        raise SourceError('kind checkpoint directory is not private')

    def probe(episode):
        for _ in range(3):
            try:
                return _discover_one(episode, readers, adjudicate, cache)
            except SourceError as exc:
                problem = str(exc)
                break
            except (ValueError, KeyError, TypeError) as exc:
                problem = type(exc).__name__
        return {'episode_id': episode['id'], 'error': problem}

    def check(episode):
        reads, models, errors = [], [], []
        for slot, reader in enumerate(readers):
            try:
                found, model = _closed_read(reader, episode, definitions, 'freeze check', cache=cache, slot=slot)
            except (SourceError, ValueError, KeyError, TypeError) as exc:
                reads.append(None)
                models.append(None)
                errors.append(str(exc) if isinstance(exc, SourceError) else type(exc).__name__)
            else:
                reads.append(sorted(found))
                models.append(model)
                errors.append('missing served model' if model is None else None)
        row = dict(episode_id=episode['id'], reads=reads, served_models=models)
        if any(error is not None for error in errors):
            row['read_errors'] = errors
        elif len(set(models)) != len(models):
            row['read_errors'] = ['same served model for both validation reads'] * len(models)
        return row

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
            kinds, receipt = _merge(kinds, batch, adjudicate, cache)
            merge_rounds.append(receipt)
            totals.append(len(kinds))
            n += ROUND
            if discovery_done(n, totals):
                break
        write_rows(out_dir / 'discovery.jsonl', probes, replace=True)
        write_rows(out_dir / 'merge-rounds.jsonl', merge_rounds, replace=True)
        if not discovery_done(n, totals):
            raise SourceError('kind discovery did not reach two quiet rounds before the validation reserve')
        definitions = tuple(kinds.values())
        validation_results = list(pool.map(check, episodes[offset:offset + ROUND])) if kinds else []
    write_rows(out_dir / 'freeze-check.jsonl', validation_results, replace=True)
    observed = defaultdict(set)
    for receipt in merge_rounds:
        for assignment in receipt['assignments']:
            observed[assignment['kind']].add(receipt['items'][assignment['item']]['episode'])
    sessions = {e['id']: e.get('session_id', e['id']) for e in episodes}
    compared = [row['reads'] for row in validation_results if 'read_errors' not in row]
    frozen, assessed = [], []
    for kind in definitions:
        alpha = (nominal_alpha((kind.id in first, kind.id in second) for first, second in compared)
                 if len(compared) == ROUND else None)
        measured = Kind(kind.id, kind.definition, kind.include, kind.exclude, kind.examples, alpha)
        support = observed[kind.id]
        assessed.append({**asdict(measured), 'observed_messages': len(support),
                         'observed_sessions': len({sessions[eid] for eid in support}), 'compared': len(compared)})
        if alpha is not None and alpha >= MIN_ALPHA:
            frozen.append(measured)
    version = hashlib.sha256(json.dumps([asdict(k) for k in frozen], sort_keys=True).encode()).hexdigest()
    book = Codebook(version, tuple(frozen))
    write_json(out_dir / 'codebook.json', {**asdict(book), 'round_counts': totals,
        'discovery_count': n, 'validation_count': len(validation_results),
        'discovery_unknown': sum('error' in row for row in probes),
        'discovery_bad_citations': sum(row.get('bad_citations', 0) for row in probes),
        'freeze_read_unknown': len(validation_results) - len(compared),
        'assessed_kinds': assessed}, replace=True)
    return book
