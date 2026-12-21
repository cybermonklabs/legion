from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict
import hashlib
import json
import math

from kinds import checked_lines, episode_state
from sources import ContextLimit, SourceError, read_rows, write_rows

NO, YES = 0.3, 0.7


def questions_for(codebook):
    return {kind.id: {'type': 'noul',
                      'instructions': f'Does the human message correct this agent failure: {kind.definition}',
                      'criteria': {'true': kind.include, 'false': kind.exclude}}
            for kind in codebook.kinds}


def jev_key(state, questions):
    return hashlib.sha256(json.dumps([state, questions], sort_keys=True).encode()).hexdigest()


def _digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(',', ':')).encode()).hexdigest()


def classify_episode(episode, codebook, classify_probabilities, reader):
    state = episode_state(episode)
    model, probabilities = classify_probabilities(state, questions_for(codebook))
    names = {kind.id for kind in codebook.kinds}
    if (not isinstance(probabilities, dict) or names != probabilities.keys()
            or any(type(p) not in (int, float) or not math.isfinite(p) or not 0 <= p <= 1
                   for p in probabilities.values())):
        raise ValueError('classifier returned incomplete or invalid probabilities')
    uncertain = sorted(name for name, p in probabilities.items() if NO < p < YES)
    yes = sorted(name for name, p in probabilities.items() if p >= YES)
    definitions = [asdict(kind) for kind in codebook.kinds if kind.id in uncertain or kind.id in yes]
    reply = reader('classify and cite',
                   'For each uncertain kind decide whether it applies. For each already_yes kind write its '
                   'one-sentence explanation with source line numbers. An already_yes judgment was made by '
                   'another model; if the text does not support it, explain that caveat rather than invent evidence. '
                   'If no kinds apply, include a one-sentence no_failure explanation citing the human message. '
                   'Return {"judgments": {kind_id: {"applies": boolean, "reason": string, '
                   '"lines": [raw line numbers]}}}. For rejected uncertain kinds no reason or lines are needed.',
                   {'episode': state, 'kinds': definitions, 'uncertain': uncertain, 'already_yes': yes})
    judgments = reply['judgments']
    if not isinstance(judgments, dict) or any(not isinstance(value, dict) for value in judgments.values()):
        raise ValueError('reader did not return judgment objects')
    if any(name not in judgments or type(judgments[name].get('applies')) is not bool for name in uncertain):
        raise ValueError('reader did not decide all ambiguous probabilities')
    accepted = yes + [name for name in uncertain if judgments[name]['applies']]
    content_hash = _digest(episode)
    labels = []
    for name in accepted or ['no_failure']:
        judgment = judgments[name]
        reason = judgment['reason']
        if not isinstance(reason, str) or not reason.strip() or '\n' in reason:
            raise ValueError('reader did not provide a one-sentence explanation')
        lines = checked_lines(episode, judgment['lines'])
        label = {'kind': name, 'probability': probabilities.get(name), 'reason': reason, 'lines': lines,
                 'judge': reply['_model'] if name in uncertain or (name == 'no_failure' and uncertain) else model,
                 'classifier_model': model, 'reader': reply['_model'], 'codebook': codebook.version}
        labels.append({**label, 'case_id': _digest([episode['id'], name]),
                       'sample_commit': _digest([content_hash, label])})
    return {'episode_id': episode['id'], 'status': 'classified', 'probabilities': probabilities,
            'labels': labels, 'classifier_model': model, 'codebook': codebook.version}


def classify_all(episodes, book, jev, reader, out_dir, workers):
    path = out_dir / 'labels.jsonl'
    previous = {r['episode_id']: r for r in read_rows(path) if r['status'] == 'classified'} if path.exists() else {}

    def classify(e):
        if e['status'] != 'linked':
            return {'episode_id': e['id'], 'status': e['status'], 'labels': []}
        if e['id'] in previous:
            result = previous[e['id']]
            if result['codebook'] != book.version:
                raise SourceError('recorded classifier rows are from another codebook')
            return result
        cached = None

        def get_jev(state, questions):
            nonlocal cached
            if cached is None:
                cached = jev(state, questions)
            return cached

        for _ in range(3):
            try:
                return classify_episode(e, book, get_jev, reader)
            except ContextLimit:
                return {'episode_id': e['id'], 'status': 'episode_model_context_limit', 'labels': []}
            except SourceError as exc:
                error = str(exc)
                break
            except (ValueError, KeyError, TypeError) as exc:
                error = type(exc).__name__
        return {'episode_id': e['id'], 'status': 'classification_unknown', 'labels': [], 'error': error}

    with ThreadPoolExecutor(max_workers=workers) as pool:
        write_rows(path, pool.map(classify, episodes), replace=path.exists())
    results = list(read_rows(path))
    return results


def solve_requests(requests, jev, workers, previous=None):
    previous = previous or {}

    def solve(r):
        if r['key'] in previous:
            return previous[r['key']]
        try:
            version, probabilities = jev(r['state'], r['questions'])
            return {'key': r['key'], 'model': version, 'probabilities': probabilities}
        except ContextLimit:
            return {'key': r['key'], 'context_limit': True}
        except (SourceError, KeyError, ValueError, TypeError) as exc:
            return {'key': r['key'], 'error': str(exc) if isinstance(exc, SourceError) else type(exc).__name__}
    with ThreadPoolExecutor(max_workers=workers) as pool:
        yield from pool.map(solve, requests)


def replay_jev(results, model):
    indexed = {}
    for result in results:
        if result['key'] in indexed or ('model' in result and result['model'] != model):
            raise SourceError('Jev results contain a duplicate request or an unexpected model version')
        indexed[result['key']] = result

    def jev(state, questions):
        key = jev_key(state, questions)
        if key not in indexed:
            raise SourceError('missing Jev result for this episode and codebook')
        result = indexed[key]
        if result.get('context_limit'):
            raise ContextLimit('Jev episode exceeds model context')
        if 'error' in result:
            raise SourceError(result['error'])
        return model, result['probabilities']
    return jev
