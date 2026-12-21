from concurrent.futures import ThreadPoolExecutor
from dataclasses import asdict
import hashlib
import json

from kinds import OUTSIDE_CODEBOOK as OUTSIDE_CODEBOOK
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


def _valid_probabilities(probabilities, questions):
    return (isinstance(probabilities, dict) and probabilities.keys() == questions.keys()
            and all(type(p) in (int, float) and 0 <= p <= 1 for p in probabilities.values()))


def _checked_probabilities(classifier, state, questions):
    model, probabilities = classifier(state, questions)
    if not _valid_probabilities(probabilities, questions):
        raise ValueError('The classifier must return one numeric probability from 0 to 1 for each question.')
    return model, probabilities


def classify_episode(episode, codebook, classify_probabilities, reader):
    state = episode_state(episode)
    model, probabilities = _checked_probabilities(classify_probabilities, state, questions_for(codebook))
    uncertain = sorted(name for name, p in probabilities.items() if NO < p < YES)
    yes = sorted(name for name, p in probabilities.items() if p >= YES)
    definitions = [asdict(kind) for kind in codebook.kinds if kind.id in uncertain or kind.id in yes]
    reply = reader('classify and cite',
                   'Decide if each uncertain kind applies. Explain each already_yes judgment in one sentence. '
                   'If the lines do not support an already_yes judgment, explain why. Do not invent evidence. '
                   'If already_yes is empty and no uncertain kind applies, add one of these two judgments. '
                   f'Use {OUTSIDE_CODEBOOK} with applies true if the human corrects a real failure. '
                   'Use no_failure if the human does not correct a failure. '
                   'Give a one-sentence reason and raw line numbers for every judgment except a rejected uncertain kind. '
                   'Return {"judgments": {kind_id: {"applies": boolean, "reason": string, '
                   '"lines": [raw line numbers]}}}. For rejected uncertain kinds, return only applies false.',
                   {'episode': state, 'kinds': definitions, 'uncertain': uncertain, 'already_yes': yes})
    judgments = reply['judgments']
    if not isinstance(judgments, dict) or any(not isinstance(value, dict) for value in judgments.values()):
        raise ValueError('reader did not return judgment objects')
    if any(name not in judgments or type(judgments[name].get('applies')) is not bool for name in uncertain):
        raise ValueError('reader did not decide all ambiguous probabilities')
    accepted = yes + [name for name in uncertain if judgments[name]['applies']]
    if not accepted:
        outside = judgments.get(OUTSIDE_CODEBOOK)
        if outside is not None and type(outside.get('applies')) is not bool:
            raise ValueError('The reader did not decide if the correction is outside the codebook.')
        accepted = [OUTSIDE_CODEBOOK if outside and outside['applies'] else 'no_failure']
    content_hash = _digest(episode)
    labels = []
    for name in accepted:
        judgment = judgments[name]
        reason = judgment['reason']
        if not isinstance(reason, str) or not reason.strip() or '\n' in reason:
            raise ValueError('reader did not provide a one-sentence explanation')
        lines = checked_lines(episode, judgment['lines'])
        reader_judged = (name in uncertain or name == OUTSIDE_CODEBOOK
                         or (name == 'no_failure' and uncertain))
        label = {'kind': name, 'probability': probabilities.get(name), 'reason': reason, 'lines': lines,
                 'judge': reply['_model'] if reader_judged else model,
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
                cached = _checked_probabilities(jev, state, questions)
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
        saved = previous.get(r['key'])
        if saved is not None and (saved.get('context_limit')
                                  or _valid_probabilities(saved.get('probabilities'), r['questions'])):
            return saved
        try:
            version, probabilities = _checked_probabilities(jev, r['state'], r['questions'])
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
