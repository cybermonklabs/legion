from contextlib import closing
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait
from dataclasses import asdict
import hashlib
import json
from itertools import islice
import sqlite3

from kinds import OUTSIDE_CODEBOOK as OUTSIDE_CODEBOOK
from kinds import checked_lines, episode_state
from sources import ContextLimit, SourceError, read_rows, write_rows


class ClassifierUnread(SourceError):
    """A staged request ended without a readable classifier judgment."""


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


def _band(p):
    return -1 if p <= NO else 1 if p >= YES else 0


def _citation(episode, judgment):
    reason = judgment['reason']
    if not isinstance(reason, str) or not reason.strip() or '\n' in reason:
        raise ValueError('reader did not provide a one-sentence explanation')
    return {'reason': reason, 'lines': checked_lines(episode, judgment['lines'])}


def cited_label(episode, name, probability, judge, classifier_model, reader, codebook, evidence, *, content_hash=None):
    """Bind a cited explanation and a frozen decision without asking the reader to relabel it."""
    label = {'kind': name, 'probability': probability, **_citation(episode, evidence),
             'judge': judge, 'classifier_model': classifier_model, 'reader': reader, 'codebook': codebook}
    if 'support' in evidence:
        label['support'] = evidence['support']
    if 'citations' in evidence:
        label['citations'] = evidence['citations']
    return {**label, 'case_id': _digest([episode['id'], name]),
            'sample_commit': _digest([content_hash or _digest(episode), label])}


def classify_episode(episode, codebook, classify_probabilities, reader, *, compare=None):
    state, questions = episode_state(episode), questions_for(codebook)
    model, probabilities = _checked_probabilities(classify_probabilities, state, questions)
    undecided = {name for name, p in probabilities.items() if _band(p) == 0}
    if compare is not None:
        try:
            _, other = _checked_probabilities(compare, state, questions)
        except (ContextLimit, ClassifierUnread):
            # No comparison judgment is available for this episode.
            pass
        else:
            undecided.update(name for name, p in probabilities.items() if _band(p) != _band(other[name]))
    uncertain = sorted(undecided)
    yes = sorted(name for name, p in probabilities.items() if p >= YES and name not in undecided)
    definitions = [asdict(kind) for kind in codebook.kinds if kind.id in uncertain or kind.id in yes]
    reply = reader('classify and cite',
                   'Decide if each uncertain kind applies. Explain each already_yes judgment in one sentence. '
                   'If the episode contradicts an already_yes judgment, mark it applies false and cite why. '
                   'Do not invent evidence. If no considered kind applies, add one of these judgments. '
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
    if any('applies' in judgments.get(name, {}) and type(judgments[name]['applies']) is not bool for name in yes):
        raise ValueError('reader did not decide a confident judgment with a boolean')
    disputed = [{'kind': name, **_citation(episode, judgments[name]), 'reader': reply['_model']}
                for name in yes if judgments[name].get('applies') is False]
    rejected = {item['kind'] for item in disputed}
    accepted = [name for name in yes if name not in rejected]
    accepted += [name for name in uncertain if judgments[name]['applies']]
    if not accepted:
        outside = judgments.get(OUTSIDE_CODEBOOK)
        if outside is not None and type(outside.get('applies')) is not bool:
            raise ValueError('The reader did not decide if the correction is outside the codebook.')
        accepted = [OUTSIDE_CODEBOOK if outside and outside['applies'] else 'no_failure']
    content_hash = _digest(episode)
    labels = []
    for name in accepted:
        evidence = {k: judgments[name][k] for k in ('reason', 'lines')}
        reader_judged = (name in uncertain or name == OUTSIDE_CODEBOOK
                         or (name == 'no_failure' and (uncertain or disputed)))
        labels.append(cited_label(episode, name, probabilities.get(name), reply['_model'] if reader_judged else model,
                                  model, reply['_model'], codebook.version, evidence, content_hash=content_hash))
    result = {'episode_id': episode['id'], 'status': 'classified', 'probabilities': probabilities,
              'labels': labels, 'classifier_model': model, 'codebook': codebook.version}
    if disputed:
        result['disputed'] = disputed
    return result


def classify_all(episodes, book, jev, reader, out_dir, workers, *, compare=None):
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

        status = 'classification_unknown'
        for _ in range(3):
            try:
                return classify_episode(e, book, get_jev, reader, compare=compare)
            except ContextLimit as exc:
                status, error = 'episode_model_context_limit', str(exc)
                break
            except ClassifierUnread as exc:
                status, error = 'classifier_unread', str(exc)
                break
            except SourceError as exc:
                error = str(exc)
                break
            except (ValueError, KeyError, TypeError) as exc:
                error = type(exc).__name__
        result = {'episode_id': e['id'], 'status': status, 'labels': [], 'error': error}
        if cached is not None:
            result.update(classifier_model=cached[0], probabilities=cached[1], codebook=book.version)
        return result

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
    pending = iter(requests)
    with ThreadPoolExecutor(max_workers=workers) as pool:
        active = {pool.submit(solve, r) for r in islice(pending, workers)}
        while active:
            done, active = wait(active, return_when=FIRST_COMPLETED)
            failed = None
            for future in done:
                if future.exception() is None:
                    yield future.result()
                else:
                    failed = future
            if failed is not None:
                failed.result()
            active.update(pool.submit(solve, r) for r in islice(pending, len(done)))


def solve_file(request_path, result_path, jev, workers):
    prior = ({r['key']: r for r in read_rows(result_path) if 'error' not in r}
             if result_path.exists() else {})
    with closing(sqlite3.connect(result_path.with_suffix('.checkpoint.sqlite3'))) as checkpoint:
        checkpoint.execute('CREATE TABLE IF NOT EXISTS results (key TEXT PRIMARY KEY, result TEXT NOT NULL)')
        prior.update((key, json.loads(result)) for key, result in checkpoint.execute('SELECT key, result FROM results'))

        def solved():
            for result in solve_requests(read_rows(request_path), jev, workers, prior):
                key = result['key']
                if 'error' not in result and result is not prior.get(key):
                    with checkpoint:
                        checkpoint.execute('INSERT OR REPLACE INTO results VALUES (?, ?)', (key, json.dumps(result)))
                yield result

        write_rows(result_path, solved(), replace=True)


def replay_probabilities(results, model):
    indexed = {}
    for result in results:
        key = result['key']
        if key in indexed or ('model' in result and result['model'] != model):
            raise SourceError('staged results contain a duplicate request or an unexpected model version')
        context = result.get('context_limit', False)
        unread = result.get('unread_reason')
        has_scores, has_error = 'probabilities' in result, 'error' in result
        if (type(context) is not bool or ('unread_reason' in result
                                         and unread not in ('malformed_response', 'model refusal'))
                or (has_error and not isinstance(result['error'], str))
                or (has_scores and result.get('model') != model)
                or sum((has_scores, context, unread is not None, has_error and not context and unread is None)) != 1):
            raise SourceError('staged result lacks model provenance or a single valid outcome')
        indexed[result['key']] = result

    def replay(state, questions):
        key = jev_key(state, questions)
        if key not in indexed:
            raise SourceError('missing staged result for this episode and codebook')
        result = indexed[key]
        if result.get('context_limit'):
            raise ContextLimit('staged episode exceeds model context')
        if reason := result.get('unread_reason'):
            raise ClassifierUnread(reason)
        if 'error' in result:
            raise SourceError(result['error'])
        return model, result['probabilities']
    return replay
