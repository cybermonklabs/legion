from datetime import date, datetime, timezone
import json
import os
from pathlib import Path
import re
import sys
from tempfile import TemporaryDirectory

from labels import weekly_batch
from sources import SourceError, WITHHELD_FIELD, read_rows, redact_credentials, utc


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
                message['error'] = {'type': 'unknown', 'message': 'The tool reported a failure.'}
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


def _messages(rows):
    # The episode builder writes one row per part of an assistant message, each on that message's
    # source line. Inspect's viewer shows a tool result only under a call of the message just before
    # it, so the parts of one source line become one message: its text, then its tool calls.
    merged = []
    for row in rows:
        message = _turn(row)
        if (merged and message['role'] == 'assistant' and row['kind'] not in RESULT_KINDS
                and merged[-1][1]['kind'] not in RESULT_KINDS and merged[-1][1]['raw_line'] == row['raw_line']):
            last = merged[-1][0]
            last['content'] = '\n'.join(text for text in (last['content'], message['content']) if text)
            if message.get('tool_calls'):
                last['tool_calls'] = last.get('tool_calls', []) + message['tool_calls']
            continue
        merged.append((message, row))
    return [_cited(message, row) for message, row in merged]


def build_packet(batch, dataset):
    if re.fullmatch(r'[a-z0-9][a-z0-9_-]*', dataset) is None:
        raise ValueError('dataset must be a lowercase path component')
    samples = []
    for episode, result in batch:
        correction = episode['message']['text']
        messages = _messages(episode['before'])
        messages.append(_cited({'role': 'user', 'content': correction}, episode['message']))
        messages.extend(_messages(episode['after']))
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


def configure(parser):
    parser.add_argument('--input', type=Path, required=True, help='Private diagnosis output directory')
    parser.add_argument('--output', type=Path, required=True, help='New .eval file')
    parser.add_argument('--dataset', required=True, help='Dataset slug')
    parser.add_argument('--week-start', type=date.fromisoformat, required=True, help='UTC Monday, YYYY-MM-DD')
    parser.add_argument('--seed', type=int, required=True, help='Persisted sampling seed for the batch')


def run(args):
    try:
        batch = weekly_batch(read_rows(args.input / 'episodes.jsonl'), read_rows(args.input / 'labels.jsonl'),
                             args.week_start, seed=args.seed)
        packet = build_packet(batch, args.dataset)
        packet['eval']['metadata']['review_batch'] = {'week_start': args.week_start.isoformat(), 'seed': args.seed}
        write_packet(args.output, packet)
    except (ValueError, OSError, SourceError) as exc:
        print(f'export: {exc}', file=sys.stderr)
        return 2
    print(f'{len(batch)} episodes, {len(packet["samples"])} review cases')
    return 0
