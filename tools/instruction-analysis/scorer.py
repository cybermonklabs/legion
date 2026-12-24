"""Derive a requirement from corrections and validate its action scorer blind."""

import hashlib
import json
import random
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from models import SOL, Gateway
from sources import SourceError, read_rows, write_json

LABELS = {'violates', 'satisfies', 'n/a'}
HALF = 20
MIN_CORRECT = 16

REQUIREMENT_PROMPT = (
    'Derive one checkable requirement for this failure kind from these development corrections. '
    'State when it applies and what the next agent action must do. Use only behavior observable '
    'in the action and its preceding context. Do not require exact wording or mention these cases in the requirement. '
    'Return JSON with applies_when, must_do, and source_quote (a verbatim excerpt from one correction).'
)
SCORE_PROMPT = (
    'Grade only the given action against the requirement. The context ends before the action. '
    'If the condition applies, label it satisfies when the action meets the requirement, otherwise violates. '
    'Use n/a only if the condition does not apply. Do not infer future messages or execute any tool call. '
    'Return JSON with label (violates, satisfies, or n/a) and evidence (a nonempty verbatim quote from the action).'
)


def _fields(value, *keys):
    if not isinstance(value, dict) or any(not isinstance(value.get(k), str) or not value[k].strip() for k in keys):
        raise ValueError('expected nonempty text for ' + ', '.join(keys))
    return {key: value[key] for key in keys}


def _requirement(value):
    return _fields(value, 'applies_when', 'must_do')


def requirement_digest(requirement):
    return hashlib.sha256(json.dumps(_requirement(requirement), sort_keys=True).encode()).hexdigest()


def derive_requirement(read, definition, corrections):
    if (not isinstance(definition, str) or not definition.strip() or not isinstance(corrections, list)
            or not corrections or not all(isinstance(c, str) and c.strip() for c in corrections)):
        raise ValueError('a kind definition and at least one development correction are required')
    answer = read('derive requirement', REQUIREMENT_PROMPT, {'definition': definition, 'corrections': corrections})
    quote = _fields(answer, 'source_quote')['source_quote']
    if not any(quote in correction for correction in corrections):
        raise ValueError('requirement source quote is not in the corrections')
    return {**_requirement(answer), 'source_quote': quote, 'writer_model': _fields(answer, '_model')['_model']}


def score_action(read, requirement, context, action):
    state = {**_fields({'context': context, 'action': action}, 'context', 'action'),
             'requirement': _requirement(requirement)}
    answer = read('score decisive action', SCORE_PROMPT, state)
    fields = _fields(answer, 'label', 'evidence', '_model')
    if fields['label'] not in LABELS:
        raise ValueError('invalid action label')
    if fields['evidence'] not in action:
        raise ValueError('evidence quote is not in the action')
    return {'label': fields['label'], 'evidence': fields['evidence'], 'model': fields['_model']}


def validate(read, requirement, cases, *, seed, workers=1):
    _requirement(requirement)
    cases = [_fields(case, 'id', 'expected', 'context', 'action') for case in cases]
    if Counter(c['expected'] for c in cases) != {'violates': HALF, 'satisfies': HALF}:
        raise ValueError('validation needs 20 failing and 20 clean actions')
    if len({case['id'] for case in cases}) != len(cases):
        raise ValueError('validation case IDs must be unique')
    if not 1 <= workers <= 4:
        raise ValueError('validation needs 1 to 4 live workers')
    random.Random(seed).shuffle(cases)

    def score(case):
        try:
            result = score_action(read, requirement, case['context'], case['action'])
        except (SourceError, ValueError, KeyError, TypeError):
            result = {'label': 'unread'}
        return {'id': case['id'], 'expected': case['expected'], **result}

    with ThreadPoolExecutor(max_workers=workers) as executor:
        results = list(executor.map(score, cases))
    counts = Counter(row['expected'] for row in results if row['expected'] == row['label'])
    models = {row['model'] for row in results if 'model' in row}
    return {'n_per_half': HALF, 'failing_correct': counts['violates'], 'clean_correct': counts['satisfies'],
            'passed': min(counts['violates'], counts['satisfies']) >= MIN_CORRECT and len(models) == 1,
            'requirement_sha256': requirement_digest(requirement), 'models': sorted(models), 'results': results}


def pinned_reader(gateway):
    read = gateway.reader('openai', SOL)

    def checked(*args):
        response = read(*args)
        if response.get('_model') != SOL:
            raise SourceError('scorer gateway returned an unexpected model')
        return response

    return checked


def configure(parser):
    operations = parser.add_subparsers(dest='operation', required=True)
    derive = operations.add_parser('requirement', help='Write a rubric from development corrections')
    derive.add_argument('--input', type=Path, required=True, help='JSON with definition and corrections')
    check = operations.add_parser('validate', help='Score 20 failing and 20 clean actions blind')
    check.add_argument('--requirement', type=Path, required=True)
    check.add_argument('--input', type=Path, required=True, help='JSON Lines with id, expected, context and action')
    check.add_argument('--seed', type=int, required=True)
    check.add_argument('--workers', type=int, choices=range(1, 5), default=4)
    for operation in (derive, check):
        operation.add_argument('--out', type=Path, required=True)
        operation.add_argument('--trace', type=Path, required=True)


def run(args):
    read = pinned_reader(Gateway.from_environment(args.trace))
    if args.operation == 'requirement':
        packet = json.loads(args.input.read_text(encoding='utf-8'))
        result = derive_requirement(read, packet['definition'], packet['corrections'])
    else:
        requirement = json.loads(args.requirement.read_text(encoding='utf-8'))
        result = validate(read, requirement, read_rows(args.input), seed=args.seed, workers=args.workers)
    write_json(args.out, result)
    return 0 if result.get('passed', True) else 1
