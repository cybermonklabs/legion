from datetime import date, datetime, timezone
import json
import os
from pathlib import Path
import re
import sys
from tempfile import TemporaryDirectory

from labels import weekly_batch
from sources import SourceError, WITHHELD_FIELD, read_rows, redact_credentials, utc, write_json


RUBRIC = {
    'title': 'Review the proposed label',
    'parts': [{'title': 'Instructions', 'format': 'text',
               'text': 'Read the correction, turns, and tool results. Disagree if the proposed kind does not apply.'}],
}


def _sanitize(value):
    if isinstance(value, dict):
        keys = [_sanitize(key) for key in value]
        reserved = set(keys)
        result = {}
        for key, item in zip(keys, value.values(), strict=True):
            if key in result:
                suffix = 2
                while f'{key} ({suffix})' in reserved:
                    suffix += 1
                key = f'{key} ({suffix})'
                reserved.add(key)
            result[key] = _sanitize(item)
        return result
    if isinstance(value, (list, tuple)):
        return [_sanitize(item) for item in value]
    safe = redact_credentials(value)
    if isinstance(safe, str) and safe.startswith(WITHHELD_FIELD):
        raise SourceError('credential filter would withhold review evidence')
    return safe


def _cited(message, source):
    line = f'[Source line {int(source["raw_line"])}]'
    if message['content']:
        line += '\n' + message['content']
    return {**message, 'content': line}


def _text(value):
    if isinstance(value, str):
        return value
    if isinstance(value, list):
        return '\n'.join(_text(item) for item in value if not isinstance(item, dict) or item.get('type') != 'toolCall')
    if isinstance(value, dict):
        if value.get('type') == 'text':
            return value['text']
        if value.get('type') == 'thinking':
            return value['thinking']
    return json.dumps(value, ensure_ascii=False)


def _arguments(value):
    return value if isinstance(value, dict) else {'raw': value}


def _turn(row):
    raw = row.get('raw') or {}
    kind = row['kind']
    content = raw.get('content', row.get('text', ''))
    text = _text(content)
    if kind == 'tool_call':
        return {'role': 'assistant', 'content': '', 'tool_calls': [
            {'id': row['tool_call_id'], 'function': row['role'], 'arguments': {'raw': text}}]}
    if kind in {'tool_result', 'async_result'}:
        if call_id := raw.get('toolCallId') or row.get('tool_call_id'):
            message = {'role': 'tool', 'content': text, 'tool_call_id': call_id,
                       'function': raw.get('toolName') or row.get('role')}
            if raw.get('isError') is True:
                # Inspect's viewer shows a failed call's error message in place of its output.
                message['error'] = {'type': 'unknown', 'message': text}
            return message
        marker = 'Background tool result' if kind == 'async_result' else 'Unlinked tool result'
        return {'role': 'assistant', 'content': f'[{marker}]\n{text}'}
    message = {'role': 'assistant', 'content': text}
    if isinstance(content, list):
        calls = [{'id': part['id'], 'function': part['name'], 'arguments': _arguments(part['arguments'])}
                 for part in content if isinstance(part, dict) and part.get('type') == 'toolCall']
        if calls:
            message['tool_calls'] = calls
    return message


RESULT_KINDS = {'tool_result', 'async_result'}


def _grouped(rows):
    # The episode builder writes one row per part of an assistant message, each on that message's
    # source line, a tool call sometimes before the text after it. All calls of one source line go
    # onto that line's last part, so a result that follows the line follows its call. Texts are not
    # joined: each part stays within the credential scanner's limit as it was.
    out, group = [], []

    def flush():
        if not group:
            return
        *head, (last, row) = group
        calls = [call for message, _ in group for call in message.get('tool_calls', [])]
        for message, _ in head:
            message.pop('tool_calls', None)
        out.extend((message, part) for message, part in head if message['content'])
        if calls:
            last['tool_calls'] = calls
        out.append((last, row))
        group.clear()

    for row in rows:
        message = _turn(row)
        if row['kind'] in RESULT_KINDS or message['role'] != 'assistant':
            flush()
            out.append((message, row))
            continue
        if group and group[-1][1]['raw_line'] != row['raw_line']:
            flush()
        group.append((message, row))
    flush()
    return out


def _viewable(pairs):
    # Inspect's viewer groups the tool results that follow a message under that message, finds each
    # call's result by ID among them, and takes the first call of an ID and the first result of a
    # call. A repeated call ID gets a numbered copy, unused by any call of the sample, for each later
    # call. A result goes under a call only when the transcript leaves one call that can have given
    # it: among all calls of its ID so far, those that ran the tool the result's own record names
    # (`toolName`), or all of them when the record names no tool. That one call must be in the
    # group's message and have no result there yet. Any other result is shown after its group as
    # text that names its call ID and any tool it names, so no result is placed under a call the
    # transcript does not tie it to, and the group's other results keep their calls.
    used = {call['id'] for message, _ in pairs for call in message.get('tool_calls', [])}
    copies, tool, open_calls, answered, out, late = {}, {}, set(), set(), [], []
    for message, row in pairs:
        if message['role'] == 'tool':
            original = message['tool_call_id']
            calls = copies.get(original, [])
            named = (row.get('raw') or {}).get('toolName')
            possible = [i for i in calls if tool[i] == named] if named else calls
            if len(possible) == 1 and possible[0] in open_calls and possible[0] not in answered:
                answered.add(possible[0])
                out.append(({**message, 'tool_call_id': possible[0]}, row))
                continue
            marker = 'Failed result' if 'error' in message else 'Result'
            if named and not possible:
                where = f'a {named} call with ID {original}; no {named} call above has that ID'
            elif len(possible) > 1:
                where = f'one of the tool calls {original}; the transcript gives several calls that ID'
            else:
                where = f'the earlier tool call {original}'
            late.append(({'role': 'assistant', 'content': f'[{marker} of {where}]\n' + message['content']}, row))
            continue
        out.extend(late)
        late.clear()
        if message.get('tool_calls'):
            calls = []
            for call in message['tool_calls']:
                unique, n = call['id'], 1
                while copies.get(call['id']) and unique in used:
                    n += 1
                    unique = f'{call["id"]} ({n})'
                used.add(unique)
                copies.setdefault(call['id'], []).append(unique)
                tool[unique] = call['function']
                calls.append({**call, 'id': unique})
            message = {**message, 'tool_calls': calls}
        open_calls, answered = {call['id'] for call in message.get('tool_calls', [])}, set()
        out.append((message, row))
    out.extend(late)
    return [_cited(message, row) for message, row in out]


def build_packet(batch, dataset):
    if re.fullmatch(r'[a-z0-9][a-z0-9_-]*', dataset) is None:
        raise ValueError('dataset must be a lowercase path component')
    samples = []
    for episode, result in batch:
        correction = episode['message']['text']
        messages = _viewable([*_grouped(episode['before']), ({'role': 'user', 'content': correction}, episode['message']),
                              *_grouped(episode['after'])])
        for proposal in result['labels']:
            samples.append({'id': proposal['case_id'], 'epoch': 1, 'input': correction, 'target': '',
                            'messages': messages,
                            'metadata': {'episode_id': episode['id'], 'sample_commit': proposal['sample_commit'],
                                         'kind': proposal['kind'], 'rubric': 'default',
                                         'session_id': episode['session_id'], 'raw_file': episode.get('raw_file'),
                                         'raw_line': episode['message']['raw_line']},
                            'scores': {'label': {'value': proposal['kind'], 'explanation': proposal['reason'],
                                                 'answer': 'Evidence lines: ' + ', '.join(map(str, proposal['lines'])),
                                                 'metadata': {'lines': proposal['lines']}}}})
    if not samples:
        raise SourceError('no classified cases in the review batch')
    ids = [sample['id'] for sample in samples]
    if len(set(ids)) != len(ids):
        raise ValueError('duplicate case ID in review batch')
    now = utc(datetime.now(timezone.utc).isoformat())
    return _sanitize({'status': 'success', 'eval': {
        'eval_id': dataset, 'run_id': dataset, 'task_id': dataset, 'created': now,
        'task': 'instruction-review', 'model': 'none/none', 'config': {'epochs': 1},
        'dataset': {'name': dataset, 'samples': len(ids), 'sample_ids': ids, 'shuffled': False},
        'metadata': {'labeler': {'dataset': dataset, 'title': dataset, 'item_name': 'kind',
                                 'rubrics': {'default': RUBRIC}}}},
        'samples': samples, 'results': {'total_samples': len(ids), 'completed_samples': len(ids)},
        'stats': {'started_at': now, 'completed_at': now}})


def write_packet(output, packet):
    if output.suffix != '.eval':
        raise ValueError('review log must end in .eval')
    try:
        from inspect_ai.log import EvalLog, write_eval_log
        from pydantic import ValidationError
    except ImportError as exc:
        raise SourceError('install Inspect AI in the export environment') from exc
    try:
        log = EvalLog.model_validate(packet)
    except ValidationError as exc:
        raise SourceError('Inspect AI refused the review log schema') from exc
    with TemporaryDirectory(dir=output.parent) as temp:
        path = Path(temp) / output.name
        write_eval_log(log, str(path), format='eval')
        path.chmod(0o600)
        os.link(path, output)


def review_receipt(packet, week_start, seed):
    # What the report reads to know which page dataset is a review batch and which cases it holds
    # (labels.read_review_cases): a label counts only on a case exported into its own dataset.
    return {'dataset': packet['eval']['dataset']['name'], 'week_start': week_start.isoformat(), 'seed': seed,
            'cases': [{'case_id': sample['id'], 'sample_commit': sample['metadata']['sample_commit']}
                      for sample in packet['samples']]}


def configure(parser):
    parser.add_argument('--input', type=Path, required=True, help='Private diagnosis output directory')
    parser.add_argument('--output', type=Path, required=True, help='New .eval file')
    parser.add_argument('--receipt', type=Path, required=True,
                        help='New review-batch receipt (.json); publish it where --review-batches reads receipts')
    parser.add_argument('--dataset', required=True, help='Dataset slug')
    parser.add_argument('--week-start', type=date.fromisoformat, required=True, help='UTC Monday, YYYY-MM-DD')
    parser.add_argument('--seed', type=int, required=True, help='Persisted sampling seed for the batch')


def run(args):
    # The receipt carries the private packet's case IDs and revisions.
    os.umask(0o077)
    try:
        # Check the receipt path before the packet exists: it must end in .json, the only receipts
        # the report reads, and must not exist yet, not even as a dangling link.
        if args.receipt.suffix != '.json':
            raise ValueError('--receipt must end in .json')
        if os.path.lexists(args.receipt):
            raise ValueError(f'{args.receipt} exists')
        batch = weekly_batch(read_rows(args.input / 'episodes.jsonl'), read_rows(args.input / 'labels.jsonl'),
                             args.week_start, seed=args.seed)
        packet = build_packet(batch, args.dataset)
        packet['eval']['metadata']['review_batch'] = {'week_start': args.week_start.isoformat(), 'seed': args.seed}
        receipt = review_receipt(packet, args.week_start, args.seed)
        write_packet(args.output, packet)
        write_json(args.receipt, receipt)
    except (ValueError, OSError, SourceError) as exc:
        print(f'export: {exc}', file=sys.stderr)
        return 2
    print(f'{len(batch)} episodes, {len(packet["samples"])} review cases')
    return 0
