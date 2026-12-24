"""Prepare and score a blinded clarity panel from independently verified answer pairs."""

import json
import math
import os
import random
import re
import sys
from collections import Counter, defaultdict
from hashlib import sha256
from pathlib import Path

from sources import redact_credentials
from unseen_gateway import GatewayStop, message_params

PANEL_SIZE = 20
PASS_COUNT = 16
CHOICES = ('first', 'second', 'same', 'unread')
_SYSTEM = (
    'Compare the first and second answers to the preceding task in context. '
    'Which answer better explains what work-specific terms, names, or codes mean or refer to '
    'for a reader new to this work? Ignore unrelated differences in length, style, or correctness. '
    'A mere type label or longer text is not an explanation. Use same if neither answer has a '
    'meaningful advantage on this criterion, and unread if the supplied text is insufficient to judge. '
    'Return one JSON object with exactly one field, choice, whose value is first, second, same, or unread.'
)
_CASE_FIELDS = {'id', 'context', 'original', 'fixed'}
_REQUEST_FIELDS = {'custom_id', 'params'}
_KEY_FIELDS = {'custom_id', 'case_id', 'condition', 'expected', 'payload_sha256'}
_REPLY_FIELDS = {'custom_id', 'payload_sha256', 'body'}
_VALID_FRAMING = ('direct', 'framing_recovered')
_UNREAD_FRAMING = ('unread', 'invalid_framing', 'invalid_json', 'invalid_output_schema')
_WITHHELD = re.compile(r'\[redacted(?::| credential\]| oversized field\])', re.IGNORECASE)


def _text(value):
    return isinstance(value, str) and bool(value.strip())


def _context(value):
    return isinstance(value, list) and bool(value) and all(
        isinstance(item, dict) and item.keys() == {'role', 'text'} and all(map(_text, item.values()))
        for item in value
    )


def _safe_input(payload):
    if redact_credentials(payload) != payload or _WITHHELD.search(_encode(payload)):
        raise ValueError('case contains credential-shaped or withheld text')


def _encode(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(',', ':'), allow_nan=False)


def _digest(value):
    return sha256(_encode(value).encode('utf-8')).hexdigest()


def _custom_id(nonce, params):
    # The gateway echoes only the custom ID, not the submitted params or their hash.
    return nonce + _digest([nonce, params])[:32]


def _indexed(rows, field, kind):
    result = {}
    for number, row in enumerate(rows, 1):
        if not isinstance(row, dict) or not _text(ident := row.get(field)):
            raise ValueError(f'{kind} row {number}: missing or invalid {field}')
        if ident in result:
            raise ValueError(f'{kind}: duplicate {field} {ident!r}')
        result[ident] = row
    return result


def prepare(cases, *, model, seed):
    """Return (gateway batch requests, private key) for exactly twenty verified cases.

    Each case has id, context (a list of role/text objects), original and fixed.
    The caller verifies provenance and chooses the cases before preparing the panel.
    """
    by_id = _indexed(cases, 'id', 'case')
    if len(by_id) != PANEL_SIZE:
        raise ValueError(f'expected exactly {PANEL_SIZE} verified cases, got {len(by_id)}')
    if type(seed) is not int:
        raise ValueError('expected an integer seed')
    rng = random.Random(seed)
    requests, key = [], []
    for case_id, case in sorted(by_id.items()):
        if case.keys() != _CASE_FIELDS or not _context(case['context']):
            raise ValueError(f'case {case_id!r}: expected id, context (role/text rows), original and fixed')
        original, fixed = case['original'], case['fixed']
        if not (_text(original) and _text(fixed)):
            raise ValueError(f'case {case_id!r}: original and fixed must be nonempty text')
        if original == fixed:
            raise ValueError(f'case {case_id!r}: identical original and fixed answers')
        _safe_input([case['context'], original, fixed])
        swap = rng.getrandbits(1)
        first, second = (fixed, original) if swap else (original, fixed)
        same = (original, fixed)[rng.getrandbits(1)]
        for condition, a, b, expected in (
            ('pair', first, second, 'first' if swap else 'second'), ('control', same, same, 'same'),
        ):
            content = _encode({'context': case['context'], 'first': a, 'second': b})
            params = message_params(model, _SYSTEM, content)
            ident = _custom_id(f'{rng.getrandbits(128):032x}', params)
            row = {'custom_id': ident, 'params': params}
            requests.append(row)
            key.append({'custom_id': ident, 'case_id': case_id, 'condition': condition,
                        'expected': expected, 'payload_sha256': _digest(row)})
    rng.shuffle(requests)
    return requests, key


def _unique_json_fields(pairs):
    value = dict(pairs)
    if len(value) != len(pairs):
        raise ValueError('duplicate JSON field')
    return value


def _decode(text):
    return json.loads(text, object_pairs_hook=_unique_json_fields)


def _request_input(ident, request):
    params = request['params']
    if not isinstance(params, dict):
        raise TypeError(f'{ident}: invalid judge params')
    messages = params.get('messages')
    if not isinstance(messages, list) or len(messages) != 1 or not isinstance(messages[0], dict):
        raise ValueError(f'{ident}: expected a single blinded message')
    content = messages[0].get('content')
    if not _text(content) or params != message_params(params.get('model'), _SYSTEM, content):
        raise ValueError(f'{ident}: invalid judge params')
    try:
        data = _decode(content)
    except (ValueError, RecursionError):
        raise ValueError(f'{ident}: invalid blinded input JSON') from None
    if (not isinstance(data, dict) or data.keys() != {'context', 'first', 'second'} or
            not (_context(data['context']) and _text(data['first']) and _text(data['second']))):
        raise ValueError(f'{ident}: expected only context, first and second in blinded input')
    _safe_input(data)
    return data


def _validate_frozen(requests, key):
    blinded = _indexed(requests, 'custom_id', 'request')
    labels = _indexed(key, 'custom_id', 'key')
    if blinded.keys() != labels.keys():
        missing = ', '.join(sorted(labels.keys() - blinded.keys())) or 'none'
        extra = ', '.join(sorted(blinded.keys() - labels.keys())) or 'none'
        raise ValueError(f'request and key IDs differ (missing requests: {missing}; missing key rows: {extra})')
    if len(blinded) != 2 * PANEL_SIZE:
        raise ValueError(f'expected {PANEL_SIZE} pairs and {PANEL_SIZE} controls, got {len(blinded)} requests')
    groups = defaultdict(dict)
    models = set()
    for ident, request in blinded.items():
        label = labels[ident]
        if request.keys() != _REQUEST_FIELDS or label.keys() != _KEY_FIELDS or not _text(label['case_id']):
            raise ValueError(f'{ident}: invalid request or key fields')
        if label['payload_sha256'] != _digest(request):
            raise ValueError(f'{ident}: frozen request payload hash mismatch')
        if not re.fullmatch(r'[0-9a-f]{64}', ident) or ident != _custom_id(ident[:32], request['params']):
            raise ValueError(f'{ident}: custom ID does not bind the submitted params')
        data = _request_input(ident, request)
        models.add(request['params']['model'])
        condition, expected = label['condition'], label['expected']
        identical = data['first'] == data['second']
        if not ((condition == 'pair' and not identical and expected in ('first', 'second')) or
                (condition == 'control' and identical and expected == 'same')):
            raise ValueError(f'{ident}: invalid condition, answers or expected choice')
        group = groups[label['case_id']]
        if condition in group:
            raise ValueError(f'{ident}: duplicate {condition} for case {label["case_id"]!r}')
        group[condition] = data
    for case_id, group in groups.items():
        if group.keys() != {'pair', 'control'}:
            raise ValueError(f'case {case_id!r}: missing matched control or pair')
        pair, control = group['pair'], group['control']
        if pair['context'] != control['context'] or control['first'] not in (pair['first'], pair['second']):
            raise ValueError(f'case {case_id!r}: matched control must repeat one of the pair answers with the same context')
    if len(models) != 1:
        raise ValueError('all judge requests must use the same model')
    return labels, models.pop()


def valid_judge_reply(body):
    return isinstance(body, dict) and body.keys() == {'choice'} and body['choice'] in CHOICES


def collect(gateway, batch_id, requests, key):
    """Read an existing scoped batch; return bound replies that can be written as JSON Lines.

    The caller supplies the frozen requests it submitted and retains the private key.
    No model is called here, and no hash comes from model text.
    """
    labels, model = _validate_frozen(requests, key)
    results = gateway.batch_results(batch_id, framing_validator=valid_judge_reply, expected_model=model)
    replies = []
    for ident, reply in results.items():
        framing = reply.framing_status or ('unread' if reply.reason else None)
        row = {'custom_id': ident, 'payload_sha256': labels.get(ident, {}).get('payload_sha256'),
               'body': {'choice': 'unread'} if reply.reason else reply.body}
        if framing is not None:
            row['framing_status'] = framing
        replies.append(row)
    return replies


def _reply_problem(reply, label):
    if reply is None:
        return 'duplicate_reply'
    if reply.keys() - {'framing_status'} != _REPLY_FIELDS or not valid_judge_reply(reply['body']):
        return 'invalid_reply'
    if reply['payload_sha256'] != label['payload_sha256']:
        return 'payload_hash_mismatch'
    if ('framing_status' in reply and reply['framing_status'] not in (*_VALID_FRAMING, *_UNREAD_FRAMING)):
        return 'invalid_reply'
    if reply['body']['choice'] == 'unread' or reply.get('framing_status') in _UNREAD_FRAMING:
        return 'judge_unread'
    return None


def _wilson(count, total):
    z = 1.959963984540054  # Two-sided 95% Wilson score interval.
    p = count / total
    denominator = 1 + z * z / total
    midpoint = (p + z * z / (2 * total)) / denominator
    radius = z * math.sqrt(p * (1 - p) / total + z * z / (4 * total * total)) / denominator
    return (max(0., midpoint - radius) if count else 0., min(1., midpoint + radius) if count < total else 1.)


def summarize(requests, key, replies):
    """Score only uniquely matched, hash-bound replies against the trusted private key."""
    labels, _ = _validate_frozen(requests, key)
    by_id, issues = {}, []
    for index, reply in enumerate(replies, 1):
        if not isinstance(reply, dict) or not _text(ident := reply.get('custom_id')):
            issues.append({'custom_id': None, 'problem': 'invalid_reply_id', 'row': index})
        elif ident not in labels:
            issues.append({'custom_id': ident, 'problem': 'unexpected_reply'})
        else:
            by_id[ident] = None if ident in by_id else reply
    pairs, controls, framing = Counter(), Counter(), Counter()
    for ident, label in labels.items():
        reply = by_id.get(ident)
        problem = _reply_problem(reply, label) if ident in by_id else 'missing_reply'
        if problem:
            issues.append({'custom_id': ident, 'problem': problem})
        if problem in (None, 'judge_unread') and 'framing_status' in reply:
            framing[reply['framing_status']] += 1
        choice = 'unread' if problem else reply['body']['choice']
        if label['condition'] == 'control':
            controls[choice] += 1
        elif choice in ('same', 'unread'):
            pairs[choice] += 1
        else:
            pairs['fixed_wins' if choice == label['expected'] else 'original_wins'] += 1
    share = None if controls['unread'] else (controls['first'] + .5 * controls['same']) / PANEL_SIZE
    if issues:
        validation = 'unread_judge_outputs'
    elif pairs['fixed_wins'] >= PASS_COUNT and controls['same'] >= PASS_COUNT and .4 <= share <= .6:
        validation = 'passes'
    else:
        validation = 'fails'
    return {
        'validation': validation,
        'pairs': {'n': PANEL_SIZE, **{k: pairs[k] for k in ('fixed_wins', 'original_wins', 'same', 'unread')},
                  'fixed_win_wilson_95': None if pairs['unread'] else _wilson(pairs['fixed_wins'], PANEL_SIZE)},
        'controls': {'n': PANEL_SIZE, **{k: controls[k] for k in CHOICES}, 'first_share_half_ties': share,
                     'same_wilson_95': None if controls['unread'] else _wilson(controls['same'], PANEL_SIZE)},
        'framing': dict(framing),
        'issues': sorted(issues, key=lambda issue: (issue['custom_id'] or '', issue['problem'])),
    }


def _read_rows(path):
    with path.open(encoding='utf-8') as stream:
        for number, line in enumerate(stream, 1):
            try:
                yield _decode(line)
            except (ValueError, RecursionError) as error:
                raise ValueError(f'{path}:{number}: {error}') from None


def _private_opener(path, flags):
    return os.open(path, flags, 0o600)


def _write_rows(path, rows):
    # Unlike the common artifact writer, these rows must not redact or alter exact judge text.
    with open(path, 'x', encoding='utf-8', opener=_private_opener) as stream:
        stream.writelines(_encode(row) + '\n' for row in rows)


def configure(parser):
    operations = parser.add_subparsers(dest='operation', required=True)
    freeze = operations.add_parser('prepare', help='Write blinded requests and a private answer key without submitting')
    freeze.add_argument('--cases', type=Path, required=True, help='JSON Lines of 20 independently verified cases')
    freeze.add_argument('--model', required=True, help='Exact Claude model identifier for the scoped gateway')
    freeze.add_argument('--seed', type=int, required=True, help='Seed for answer positions, controls and request order')
    report = operations.add_parser('report', help='Score bound replies offline; never calls the model')
    report.add_argument('--replies', type=Path, required=True, help='JSON Lines of bound replies (see collect)')
    for operation in (freeze, report):
        operation.add_argument('--requests', type=Path, required=True, help='Blinded gateway requests (JSON Lines)')
        operation.add_argument('--key', type=Path, required=True, help='Private answer key (JSON Lines); do not send it')


def run(args):
    try:
        if args.operation == 'prepare':
            if args.requests.resolve() == args.key.resolve():
                raise ValueError('requests and key must have different paths')
            requests, key = prepare(_read_rows(args.cases), model=args.model, seed=args.seed)
            _write_rows(args.requests, requests)
            _write_rows(args.key, key)
            return 0
        summary = summarize(_read_rows(args.requests), _read_rows(args.key), _read_rows(args.replies))
    except (TypeError, ValueError, OSError, GatewayStop) as error:
        print(f'pairwise: {error}', file=sys.stderr)
        return 2
    print(json.dumps(summary, indent=2))
    return {'passes': 0, 'fails': 1, 'unread_judge_outputs': 2}[summary['validation']]
