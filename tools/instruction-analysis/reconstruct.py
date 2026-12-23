"""Reconstruct supported Oh My Pi journal turns; never verify original wire bytes."""

import json
import re
from collections import Counter
from datetime import UTC, datetime, timedelta
from hashlib import sha256
from ipaddress import ip_address
from math import isfinite
from urllib.parse import urlsplit

from sources import redact_credentials

_ROUTES = {
    ('openai', 'openai-responses'): '/v1/responses',
    ('anthropic', 'anthropic-messages'): '/v1/messages',
}
_ID = re.compile(r'[A-Za-z0-9_-]{1,128}')
_NAME = re.compile(r'[A-Za-z0-9_-]{1,64}')
_JOURNAL_DIGEST = re.compile(r'[a-f0-9]{1,16}')
_SHA256 = re.compile(r'[a-f0-9]{64}')
_EFFORTS = ('none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max')
_ANTHROPIC_EFFORTS = ('low', 'medium', 'high', 'xhigh', 'max')
_PROOF = {'session_id', 'decisive_id', 'prompt_digest', 'prompt_sha256', 'loaded_passages'}
_OPTIONS = {'session_id', 'decisive_id', 'api', 'provider', 'model', 'headers', 'body', 'prompt_format', 'tools'}
_META = {'session_init', 'model_change', 'thinking_level_change', 'service_tier_change',
         'model_usage', 'label', 'title_change', 'credential_pin', 'mode_change'}
_CUSTOM_CONTEXT = {'experiments', 'retry-replaced-turn', 'context-notes', 'system-prompt-held-settings',
                   'image-drop', 'image-drops'}
_MUTATIONS = {'entry_patch': 'patches', 'tool_result_prune': 'results'}
_TRACE = {'tool_execution_start', 'tool_execution_end'}
_MID_TURN_TOOLS_BETA = 'mid-conversation-tool-changes-2026-07-01'
_DECLARATIONS = {'system-prompt-digest', 'system-prompt', 'tool-definitions', 'tool-definitions-digest'}
_SPECIAL_MESSAGES = {'additional-tools', 'prewalk-plan', 'vibe-mode-context', 'collab-prompt',
                     'instruction-section-notice', 'user-invoked-skill'}
_REDACTED = re.compile(r'\[redacted(?::| credential\]| oversized field\])', re.IGNORECASE)


def _need(condition, reason):
    if not condition:
        raise ValueError(reason)


def _matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def _text(value):
    return isinstance(value, str) and bool(value.strip())


def _fieldmap(value, keys):
    return isinstance(value, dict) and value.keys() <= keys


def _json(value, reason):
    try:
        return json.dumps(value, ensure_ascii=False, separators=(',', ':'), allow_nan=False).encode('utf-8')
    except (TypeError, ValueError, RecursionError):
        raise ValueError(reason) from None


def _safe(value):
    if isinstance(value, str):
        return not _REDACTED.search(value) and redact_credentials(value) == value
    if isinstance(value, dict):
        return all(isinstance(key, str) and _safe(key) and _safe(item) for key, item in value.items())
    if isinstance(value, list):
        return all(_safe(item) for item in value)
    return type(value) in (type(None), bool, int, float)


def _target(origin, path):
    reason = 'origin_invalid'
    _need(isinstance(origin, str) and origin.isascii() and origin and
          not any(c.isspace() or ord(c) < 32 or c in '\\?#%' for c in origin), reason)
    try:
        parts = urlsplit(origin)
        host, port = parts.hostname, parts.port
        _need(host and parts.username is None and parts.password is None and
              parts.path in ('', '/') and not parts.netloc.endswith(':'), reason)
        try:
            ip = ip_address(host)
        except ValueError:
            ip = None
        _need(ip is not None or re.fullmatch(r'[a-z0-9.-]+', host), reason)
        _need(parts.scheme == 'https' or
              (parts.scheme == 'http' and host in ('127.0.0.1', '::1')), reason)
        _need(port != 0 and _safe(host), reason)
    except ValueError:
        raise ValueError(reason) from None
    netloc = f'[{host}]' if ':' in host else host
    if port is not None and port != (443 if parts.scheme == 'https' else 80):
        netloc += f':{port}'
    return f'{parts.scheme}://{netloc}{path}'


def _branch(entries, decisive_id, *, current=False):
    _need(isinstance(entries, list) and entries, 'ancestry_incomplete')
    first = entries[0]
    header_pos = 1 if isinstance(first, dict) and first.get('type') == 'title' else 0
    _need(header_pos < len(entries), 'ancestry_incomplete')
    header = entries[header_pos]
    _need(isinstance(header, dict) and header.get('type') == 'session' and _matches(_ID, header.get('id')),
          'ancestry_incomplete')
    index, mutations = {}, []
    for position in range(header_pos + 1, len(entries)):
        entry = entries[position]
        _need(isinstance(entry, dict), 'ancestry_invalid')
        kind = entry.get('type')
        _need(isinstance(kind, str), 'ancestry_invalid')
        custom_type = entry.get('customType')
        if kind == 'custom' and isinstance(custom_type, str) and custom_type in _MUTATIONS:
            mutations.append((position, entry))
            if 'id' not in entry:
                continue
        if kind == 'title' and 'id' not in entry:
            continue
        if current and kind in _TRACE and 'id' not in entry:
            continue
        ident = entry.get('id')
        _need(kind != 'session' and _matches(_ID, ident) and ident not in index, 'ancestry_invalid')
        index[ident] = (position, entry)
    _need(_matches(_ID, decisive_id) and decisive_id in index, 'decisive_missing')
    path = []
    cursor, before = decisive_id, len(entries)
    while cursor is not None:
        _need(_matches(_ID, cursor) and cursor in index, 'ancestry_incomplete')
        position, entry = index[cursor]
        _need(position < before, 'ancestry_invalid')
        _need('parentId' in entry, 'ancestry_incomplete')
        path.append(entry)
        before, cursor = position, entry['parentId']
    # Stored patches can target an entry on this path from a different leaf.
    # Only mutations written before the decisive reply can have affected its request.
    branch = path[:0:-1]
    retained = _current_slice(branch) if current else branch
    path_ids = {entry['id'] for entry in retained} | {decisive_id}
    for position, entry in mutations:
        if position >= index[decisive_id][0]:
            break
        data = entry.get('data')
        updates = data.get(_MUTATIONS[entry['customType']]) if isinstance(data, dict) else None
        _need(isinstance(updates, list) and all(isinstance(update, dict) and
              _matches(_ID, update.get('entryId')) for update in updates), 'history_rewritten')
        for update in updates:
            target_id = update['entryId']
            if target_id not in path_ids:
                continue
            fields = update.get('entry')
            # The native fields on a compaction do not change its literal summary.
            metadata_only = (
                current and entry['customType'] == 'entry_patch'
                and index[target_id][1]['type'] == 'compaction'
                and update.keys() == {'entryId', 'entry'}
                and _fieldmap(fields, {'warning', 'tokensAfter', 'preserveData'})
            )
            _need(metadata_only, 'history_rewritten')
    return header['id'], retained, path[0]


def _current_slice(branch):
    cut = next((i for i in range(len(branch) - 1, -1, -1) if branch[i]['type'] == 'compaction'), None)
    if cut is None:
        return branch
    declarations = [row for row in branch[:cut] if row['type'] == 'custom' and
                    isinstance(row.get('customType'), str) and row['customType'] in _DECLARATIONS]
    return declarations + branch[cut:]


def _reply(entry, reason):
    message = entry.get('message')
    _need(entry.get('type') == 'message' and isinstance(message, dict) and message.get('role') == 'assistant' and
          message.get('stopReason') in ('stop', 'toolUse', 'length') and isinstance(message.get('content'), list) and
          any(isinstance(block, dict) and (block.get('type') != 'text' or _text(block.get('text')))
              for block in message['content']) and
          not {'retryRecovery', 'continued', 'heldByModelCallGuard', 'credentialUnavailable',
               'elidedOutputTokens', 'inputTransformations', 'disabledFeatures'} & message.keys(), reason)
    return message


def _has_action(message):
    return any(isinstance(block, dict) and
               ((block.get('type') == 'text' and _text(block.get('text'))) or
                (block.get('type') == 'toolCall' and _text(block.get('id')) and _text(block.get('name')) and
                 isinstance(block.get('arguments'), dict))) for block in message['content'])


def _headers(recorded, anthropic):
    reason = 'headers_unsupported'
    _need(isinstance(recorded, dict), 'provider_options_missing')
    allowed = {'content-type'} | ({'anthropic-version', 'anthropic-beta'} if anthropic else {'openai-beta', 'openai-version'})
    headers = {}
    for name, value in recorded.items():
        _need(isinstance(name, str) and _text(value), reason)
        name = name.lower()
        _need(name in allowed and name not in headers and all(32 <= ord(c) < 127 for c in value), reason)
        headers[name] = value
    _need(headers.setdefault('content-type', 'application/json') == 'application/json', reason)
    if anthropic:
        _need('anthropic-version' in headers, 'provider_options_missing')
        _need(re.fullmatch(r'\d{4}-\d{2}-\d{2}', headers['anthropic-version']), reason)
    return headers


def _number(value, lo, hi):
    return type(value) in (int, float) and lo <= value <= hi and isfinite(value)


def _body_options(recorded, anthropic, names, *, current=False, headers=None):
    missing, unsupported = 'provider_options_missing', 'provider_options_unsupported'
    _need(isinstance(recorded, dict) and type(recorded.get('stream')) is bool, missing)
    common = {'stream', 'temperature', 'top_p', 'tool_choice'}
    if anthropic:
        allowed = common | {'max_tokens', 'top_k', 'stop_sequences', 'thinking', 'output_config', 'speed'}
        betas = {beta.strip() for beta in (headers or {}).get('anthropic-beta', '').split(',')}
        if current and 'context-management-2025-06-27' in betas:
            allowed.add('context_management')
        _need(recorded.keys() <= allowed, unsupported)
        if 'context_management' in recorded:
            _need(recorded['context_management'] == {'edits': [{'type': 'clear_thinking_20251015', 'keep': 'all'}]},
                  unsupported)
        _need(type(recorded.get('max_tokens')) is int and recorded['max_tokens'] > 0, missing)
        if 'thinking' in recorded:
            thinking = recorded['thinking']
            fields = {'type', 'budget_tokens', 'display'}
            if current and 'thinking-binding-controls-2026-08-01' in betas:
                fields.add('block_binding')
            _need(_fieldmap(thinking, fields), unsupported)
            if 'block_binding' in thinking:
                _need(thinking['block_binding'] == {'prefix_mismatch_behavior': 'drop_block'}, unsupported)
            kind = thinking.get('type')
            _need(kind in ('enabled', 'adaptive', 'disabled'), unsupported)
            if kind == 'enabled':
                _need(type(thinking.get('budget_tokens')) is int and
                      0 < thinking['budget_tokens'] < recorded['max_tokens'], unsupported)
            else:
                _need('budget_tokens' not in thinking, unsupported)
            _need('display' not in thinking or (kind == 'adaptive' and thinking['display'] in ('omitted', 'summarized')),
                  unsupported)
        if 'output_config' in recorded:
            output = recorded['output_config']
            _need(_fieldmap(output, {'effort'}) and output.get('effort') in _ANTHROPIC_EFFORTS, unsupported)
        if 'top_k' in recorded:
            _need(type(recorded['top_k']) is int and recorded['top_k'] > 0, unsupported)
        if 'stop_sequences' in recorded:
            stops = recorded['stop_sequences']
            _need(isinstance(stops, list) and 0 < len(stops) <= 4 and all(_text(stop) for stop in stops), unsupported)
        if 'speed' in recorded:
            _need(recorded['speed'] in ('standard', 'fast'), unsupported)
    else:
        _need(recorded.keys() <= common | {'max_output_tokens', 'reasoning', 'service_tier', 'parallel_tool_calls',
              'store', 'previous_response_id', 'text', 'stream_options', 'include', 'prompt_cache_retention'}, unsupported)
        if 'previous_response_id' in recorded:
            _need(_matches(_ID, recorded['previous_response_id']), unsupported)
        for key in ('store', 'parallel_tool_calls'):
            _need(key not in recorded or type(recorded[key]) is bool, unsupported)
        if 'max_output_tokens' in recorded:
            _need(type(recorded['max_output_tokens']) is int and recorded['max_output_tokens'] > 0, unsupported)
        if 'reasoning' in recorded:
            reasoning = recorded['reasoning']
            _need(_fieldmap(reasoning, {'effort', 'summary'}) and bool(reasoning) and
                  ('effort' not in reasoning or reasoning['effort'] in _EFFORTS) and
                  ('summary' not in reasoning or reasoning['summary'] in ('auto', 'concise', 'detailed')), unsupported)
        if 'text' in recorded:
            value = recorded['text']
            _need(_fieldmap(value, {'verbosity', 'format'}) and bool(value) and
                  ('verbosity' not in value or value['verbosity'] in ('low', 'medium', 'high')) and
                  ('format' not in value or value['format'] == {'type': 'text'}), unsupported)
        if 'stream_options' in recorded:
            value = recorded['stream_options']
            _need(recorded['stream'] and _fieldmap(value, {'include_obfuscation'}) and
                  type(value.get('include_obfuscation')) is bool, unsupported)
        if 'service_tier' in recorded:
            _need(recorded['service_tier'] in ('auto', 'default', 'flex', 'scale', 'priority', 'ultrafast'), unsupported)
        if 'prompt_cache_retention' in recorded:
            _need(recorded['prompt_cache_retention'] in ('in_memory', '24h'), unsupported)
        if 'include' in recorded:
            _need(recorded['include'] in ([], ['reasoning.encrypted_content']), unsupported)
    if 'temperature' in recorded:
        _need(_number(recorded['temperature'], 0, 1 if anthropic else 2), unsupported)
    if 'top_p' in recorded:
        _need(_number(recorded['top_p'], 0, 1), unsupported)
    if 'tool_choice' in recorded:
        choice = recorded['tool_choice']
        if _fieldmap(choice, {'type', 'name', 'disable_parallel_tool_use'} if anthropic else {'type', 'name'}):
            kind = choice.get('type')
            named_type = 'tool' if anthropic else 'function'
            _need((kind == named_type and choice.get('name') in names) or
                  (anthropic and kind in ('auto', 'none', 'any') and 'name' not in choice), unsupported)
            _need('disable_parallel_tool_use' not in choice or type(choice['disable_parallel_tool_use']) is bool,
                  unsupported)
        else:
            _need(not anthropic and choice in ('none', 'auto', 'required') and
                  (choice != 'required' or names), unsupported)
    body = {key: value for key, value in recorded.items() if key not in ('previous_response_id', 'store')}
    if not anthropic:
        body['store'] = False
    return body


def _cache_control(value):
    return (_fieldmap(value, {'type', 'ttl'}) and value.get('type') == 'ephemeral' and
            ('ttl' not in value or value['ttl'] in ('5m', '1h')))


def _tools(recorded, definitions, anthropic, *, current=False):
    _need(isinstance(recorded, list), 'provider_options_missing')
    tools = {}
    for options in recorded:
        allowed = {'name', 'strict'} | ({'cache_control', 'defer_loading', 'eager_input_streaming'} if anthropic else set())
        _need(_fieldmap(options, allowed), 'tools_unsupported')
        name = options.get('name')
        _need(_matches(_NAME, name) and name not in tools, 'tools_unsupported')
        definition = definitions.get(name)
        _need(isinstance(definition, dict) and isinstance(definition.get('description'), str) and
              isinstance(definition.get('parameters'), dict), 'tools_missing')
        fields = {'name', 'description', 'parameters', 'strict', 'deferLoading'}
        if current and anthropic:
            fields.add('customFormat')  # Messages takes the recorded input schema, not the Responses custom format.
        _need(definition.keys() <= fields, 'tools_unsupported')
        if current and 'strict' in definition:
            options = {'strict': definition['strict'], **options}
        _need('cache_control' not in options or _cache_control(options['cache_control']), 'tools_unsupported')
        _need(all(key not in options or type(options[key]) is bool
                  for key in ('strict', 'defer_loading', 'eager_input_streaming')), 'tools_unsupported')
        _need(not definition.get('deferLoading') or options.get('defer_loading') is True, 'tool_controls_mismatch')
        schema = definition['parameters']
        # Do not guess at a strict-mode schema rewrite in archival replay.
        # In a fresh Messages request, keep the recorded schema with its optional properties.
        if options.get('strict') and not (current and anthropic):
            _need(_strict_schema(schema), 'tools_unsupported')
        tools[name] = ({'name': name, 'description': definition['description'], 'input_schema': schema} if anthropic else
                       {'type': 'function', 'name': name, 'description': definition['description'], 'parameters': schema})
        tools[name].update({key: value for key, value in options.items() if key != 'name'})
    return tools


def _strict_schema(schema):
    if isinstance(schema, dict):
        if schema.get('type') == 'object' or 'properties' in schema:
            properties, required = schema.get('properties'), schema.get('required')
            if not (isinstance(properties, dict) and isinstance(required, list) and
                    all(isinstance(key, str) for key in required) and set(required) == properties.keys() and
                    schema.get('additionalProperties') is False):
                return False
        return all(_strict_schema(value) for value in schema.values())
    return not isinstance(schema, list) or all(_strict_schema(value) for value in schema)


def _prompt(branch, message, prompt_format, proof):
    marker, legacy, keyed = None, {}, None
    for row in branch:
        if row['type'] != 'custom':
            continue
        kind, data = row.get('customType'), row.get('data')
        if kind == 'system-prompt-digest':
            _need(_matches(_JOURNAL_DIGEST, data), 'prompt_missing')
            marker = data
        elif kind == 'system-prompt':
            _need(isinstance(data, dict) and _matches(_JOURNAL_DIGEST, data.get('digest')), 'prompt_missing')
            if 'modelKey' not in data:
                previous = legacy.setdefault(data['digest'], data)
                _need(data.get('blocks') == previous.get('blocks'), 'proof_mismatch')
            elif (prompt_format == 'developer' and _text(message.get('promptCacheModelKey')) and
                  data['modelKey'] == message['promptCacheModelKey']):
                _need(keyed is None or keyed == data, 'proof_mismatch')
                keyed = data
    record = keyed if keyed is not None else legacy.get(marker)
    if not record and marker:
        _need(marker == proof['prompt_digest'], 'proof_mismatch')
    _need(record is not None, 'prompt_missing')
    blocks = record.get('blocks')
    _need(isinstance(blocks, list) and blocks and all(_text(block) for block in blocks), 'prompt_missing')
    _need(_safe(blocks), 'content_sensitive')
    _need(record['digest'] == proof['prompt_digest'] and
          sha256(_json(blocks, 'prompt_missing')).hexdigest() == proof['prompt_sha256'], 'proof_mismatch')
    return blocks, keyed is not None


def _content(value, *, string=False):
    if string and _text(value):
        return [{'type': 'text', 'text': value}]
    _need(isinstance(value, list) and value and all(_fieldmap(block, {'type', 'text'}) and
          block.get('type') == 'text' and _text(block.get('text')) for block in value), 'content_unsupported')
    return value


def _controls(message, tools, body, anthropic):
    if 'requestControls' not in message:
        return
    control = message['requestControls']
    _need(anthropic and _fieldmap(control, {'messageIndex', 'tools', 'effort'}) and
          type(control.get('messageIndex')) is int and control['messageIndex'] >= 0, 'context_controls_unknown')
    if 'tools' in control:
        roster = control['tools']
        deferred = [name for name, tool in tools.items() if tool.get('defer_loading')]
        _need(_fieldmap(roster, {'declared', 'active', 'deferred'}) and roster.get('declared') == list(tools) and
              roster.get('deferred') == deferred and isinstance(roster.get('active'), list), 'tool_controls_mismatch')
        # A roster toggle needs positional tool_addition/tool_removal system messages.
        _need(not deferred and roster['active'] == list(tools), 'context_controls_unknown')
    if 'effort' in control:
        effort = control['effort']
        _need(_fieldmap(effort, {'topLevel', 'tail'}) and effort.keys() == {'topLevel', 'tail'} and
              effort['topLevel'] == effort['tail'], 'context_controls_unknown')
        _need(effort['topLevel'] == body.get('output_config', {}).get('effort'), 'effort_controls_mismatch')


def _apply_reminders(messages, reminders):
    if not reminders:
        return messages
    reason = 'context_controls_unknown'
    keys = {}
    counts = Counter()
    for position, message in enumerate(messages):
        role = message['role']
        stamp = message.get('timestamp')
        _need(type(stamp) is int, reason)
        base = f'{role}:{stamp}'
        if role in ('user', 'developer'):
            attribution = message.get('attribution')
            _need(attribution in (None, 'user', 'agent'), reason)
            base += ':' + (attribution or '')
        ordinal = counts[base]
        counts[base] += 1
        keys[base if not ordinal else f'{base}#{ordinal}'] = position
    root = next((key for key, i in keys.items() if messages[i]['role'] == 'user'), None)
    prefix, controls = {}, {}
    for record in reminders:
        _need(_fieldmap(record, {'conversation', 'turn', 'reminder', 'placement', 'firstTurn'}) and
              root and record.get('conversation') == root and _text(record.get('turn')) and record['turn'] in keys and
              _text(record.get('reminder')), reason)
        at, reminder = keys[record['turn']], record['reminder']
        if record.get('placement') == 'prefix':
            _need(at not in prefix and messages[at]['role'] == 'user', reason)
            prefix[at] = reminder
        else:
            _need(record.get('placement') == 'control', reason)
            controls.setdefault(at, []).append({'role': 'developer', 'content': reminder})
    result = []
    for i, message in enumerate(messages):
        if i in prefix:
            value = message.get('content')
            _content(value, string=True)
            reminder = prefix[i]
            if isinstance(value, str):
                updated = value if value.startswith(reminder) else f'{reminder}\n\n{value}'
            else:
                block = {'type': 'text', 'text': reminder}
                updated = value if value[0] == block else [block, *value]
            message = {**message, 'content': updated}
        result.append(message)
        result.extend(controls.get(i, ()))
    return result


def _read_history(branch, *, current=False):
    messages, definitions, reminders = [], {}, []
    for row in branch:
        kind = row['type']
        if current and kind == 'compaction':
            summary = row.get('summary')
            _need(_text(summary), 'summary_missing')
            messages.append({'role': 'user', 'content': summary, 'attribution': 'agent',
                             'timestamp': _timestamp(row.get('timestamp'))})
            continue
        if current and kind in _TRACE:
            continue
        if kind in ('compaction', 'branch_summary', 'reset_boundary'):
            raise ValueError('history_compacted')
        if kind == 'custom':
            custom_type, data = row.get('customType'), row.get('data')
            if current and custom_type == 'experiments':
                continue  # A journal assignment receipt is not a message; use the recorded prompt blocks.
            _need(_text(custom_type) and custom_type not in _CUSTOM_CONTEXT, 'context_controls_unknown')
            if custom_type == 'tool-definitions':
                _need(isinstance(data, list), 'tools_missing')
                names = set()
                for tool in data:
                    _need(isinstance(tool, dict) and _matches(_NAME, tool.get('name')) and
                          tool['name'] not in names, 'tools_missing')
                    definitions[tool['name']] = tool
                    names.add(tool['name'])
            elif custom_type == 'date-cwd-reminder':
                reminders.append(data)
        elif kind in _META:
            if kind == 'session_init':
                _need(not {'outputSchema', 'heldChangeBase', 'livePromptBuild'} & row.keys(), 'context_controls_unknown')
        elif kind == 'message':
            value = row.get('message')
            _need(isinstance(value, dict), 'content_unsupported')
            role = value.get('role')
            if role == 'assistant':
                _reply(row, 'history_rewritten')
            if role in ('user', 'developer') and not value.get('attribution'):
                value = {**value, 'attribution': 'user' if role == 'user' else 'agent'}
            messages.append(value)
        elif kind == 'custom_message':
            custom_type = row.get('customType')
            _need(_text(custom_type) and custom_type not in _SPECIAL_MESSAGES and
                  type(row.get('display')) is bool, 'context_controls_unknown')
            # `display` controls rendering, not whether the provider sees this entry.
            timestamp = row.get('timestamp')
            millis = _timestamp(timestamp)
            message = {'role': 'developer', 'attribution': row.get('attribution'), 'timestamp': millis,
                       'content': _content(row.get('content'), string=True)}
            if custom_type == 'skill-prompt' and message['attribution'] == 'user':
                message['role'] = 'user'
            elif custom_type == 'system-prompt-change':
                message['promptChange'] = True
            messages.append(message)
        else:
            raise ValueError('context_controls_unknown')
    return _apply_reminders(messages, reminders), definitions


def _timestamp(value):
    # Custom messages store time on the entry; ordinary messages store milliseconds.
    if isinstance(value, str):
        try:
            dt = datetime.fromisoformat(value)
            if dt.tzinfo is not None:
                epoch = datetime(1970, 1, 1, tzinfo=UTC)
                return (dt - epoch) // timedelta(milliseconds=1)
        except (ValueError, OverflowError):
            pass
    return None


def _phase(block, anthropic):
    if 'textSignature' not in block:
        return {}
    reason = 'provider_history_unsupported'
    sig = block['textSignature']
    _need(not anthropic and _text(sig), reason)
    if not sig.startswith('{'):
        _need(_matches(_ID, sig), reason)
        return {}
    try:
        decoded = json.loads(sig)
    except (ValueError, RecursionError):
        raise ValueError(reason) from None
    _need(_fieldmap(decoded, {'v', 'id', 'phase'}) and type(decoded.get('v')) is int and decoded['v'] == 1 and
          _matches(_ID, decoded.get('id')), reason)
    if 'phase' in decoded:
        _need(decoded['phase'] in ('commentary', 'final_answer'), reason)
        return {'phase': decoded['phase']}
    return {}


def _call_id(value, anthropic):
    reason = 'tool_history_invalid'
    _need(_text(value), reason)
    if not anthropic and '|' in value:
        ident, item = value.split('|', 1)
        _need(_matches(_NAME, item) and item.startswith('fc_'), reason)
    else:
        ident = value
    _need(_matches(_NAME, ident), reason)
    return ident


def _history(messages, route, body, tools, developer_mode, append_only, *, current=False):
    anthropic = route[1] == 'anthropic-messages'
    wire, visible, pending, used, developer = [], [], {}, set(), []
    for message in messages:
        role, data = message.get('role'), message.get('content')
        _need('providerPayload' not in message and 'providerMetadata' not in message, 'provider_history_unsupported')
        _need(not {'prunedAt', 'historyRewriteAt'} & message.keys(), 'history_rewritten')
        _need(not {'steering', 'additionalTools'} & message.keys(), 'context_controls_unknown')
        _need(not pending or role == 'toolResult', 'tool_history_invalid')
        if role in ('user', 'developer'):
            _need(message.get('attribution') in (None, 'user', 'agent'), 'context_controls_unknown')
            _need('promptChange' not in message or
                  (role == 'developer' and append_only and message['promptChange'] is True),
                  'context_controls_unknown')
            blocks = _content(data, string=True)
            visible.extend(block['text'] for block in blocks)
            if anthropic:
                _need(role != 'developer' or developer_mode in ('user', 'system'), 'context_controls_unknown')
                if role == 'developer' and developer_mode == 'system' and message.get('attribution') != 'user':
                    developer.append(len(wire))
                wire.append({'role': 'user', 'content': data if isinstance(data, str) else blocks})
            else:
                wire.append({'role': 'developer' if append_only and message.get('promptChange') else 'user',
                             'content': [{'type': 'input_text', 'text': block['text']} for block in blocks]})
        elif role == 'assistant':
            _need(tuple(message.get(key) for key in ('provider', 'api', 'model')) == route, 'provider_history_unsupported')
            if not current:
                _controls(message, tools, body, anthropic)
            parts = []
            content = _portable_blocks(data, anthropic) if current else data
            for block in content:
                _need(isinstance(block, dict), 'content_unsupported')
                if block.get('type') == 'text':
                    _need(_fieldmap(block, {'type', 'text', 'textSignature'}) and _text(block.get('text')),
                          'content_unsupported')
                    phase = _phase(block, anthropic)
                    _need(not anthropic or not pending, 'provider_history_unsupported')
                    visible.append(block['text'])
                    if anthropic:
                        parts.append(block)
                    else:
                        wire.append({'type': 'message', 'role': 'assistant', 'status': 'completed', **phase,
                                     'content': [{'type': 'output_text', 'text': block['text'], 'annotations': []}]})
                elif block.get('type') == 'toolCall':
                    _need(_fieldmap(block, {'type', 'id', 'name', 'arguments', 'intent'}), 'provider_history_unsupported')
                    raw_id, name = block.get('id'), block.get('name')
                    ident = _call_id(raw_id, anthropic)
                    args = block.get('arguments')
                    _need(_matches(_NAME, name) and ident not in used and isinstance(args, dict), 'tool_history_invalid')
                    used.add(ident)
                    pending[raw_id] = name
                    if anthropic:
                        parts.append({'type': 'tool_use', 'id': ident, 'name': name, 'input': args})
                    else:
                        _need(_safe(args), 'content_sensitive')
                        wire.append({'type': 'function_call', 'call_id': ident, 'name': name,
                                     'arguments': _json(args, 'tool_history_invalid').decode('utf-8')})
                else:
                    raise ValueError('provider_history_unsupported')
            _need(bool(pending) == (message['stopReason'] == 'toolUse'), 'tool_history_invalid')
            if anthropic:
                wire.append({'role': 'assistant', 'content': parts})
        elif role == 'toolResult':
            raw_id = message.get('toolCallId')
            ident = _call_id(raw_id, anthropic)
            _need(raw_id in pending and pending.pop(raw_id) == message.get('toolName') and
                  type(message.get('isError')) is bool, 'tool_history_invalid')
            blocks = _content(data)
            lines = [block['text'] for block in blocks]
            visible.extend(lines)
            if anthropic:
                result = {'type': 'tool_result', 'tool_use_id': ident, 'content': blocks, 'is_error': message['isError']}
                previous = wire[-1]
                if (previous['role'] == 'user' and isinstance(previous['content'], list) and
                        previous['content'][0]['type'] == 'tool_result'):
                    wire[-1]['content'].append(result)
                else:
                    wire.append({'role': 'user', 'content': [result]})
            else:
                wire.append({'type': 'function_call_output', 'call_id': ident, 'output': '\n'.join(lines)})
        else:
            raise ValueError('content_unsupported')
    _need(not pending, 'tool_history_invalid')
    _need(messages and messages[-1]['role'] != 'assistant' and
          any(message['role'] == 'user' for message in messages), 'history_incomplete')
    for i in reversed(developer):
        if i > 0 and wire[i - 1]['role'] == 'user' and (i == len(wire) - 1 or wire[i + 1]['role'] == 'assistant'):
            wire[i]['role'] = 'system'
    return wire, visible


def _portable_blocks(blocks, anthropic):
    """Drop only recognized reasoning state, retaining user-visible narration."""
    result = []
    reason = 'provider_history_unsupported'
    for block in blocks:
        _need(isinstance(block, dict), reason)
        kind = block.get('type')
        if kind == 'thinking':
            _need(_fieldmap(block, {'type', 'thinking', 'thinkingSignature', 'itemId', 'summary', 'narration'}) and
                  isinstance(block.get('thinking'), str) and
                  ('narration' not in block or type(block['narration']) is bool), reason)
            if block.get('narration'):
                result.append({'type': 'text', 'text': block['thinking']})
        elif kind == 'redactedThinking':
            _need(_fieldmap(block, {'type', 'data'}) and _text(block.get('data')), reason)
        elif anthropic and kind == 'text' and 'textSignature' in block:
            _need(_fieldmap(block, {'type', 'text', 'textSignature'}) and _text(block['textSignature']), reason)
            result.append({'type': 'text', 'text': block.get('text')})
        else:
            result.append(block)
    _need(result, reason)
    # Messages accepts tool-use blocks at the end of the assistant turn.
    if anthropic:
        return ([block for block in result if block.get('type') != 'toolCall'] +
                [block for block in result if block.get('type') == 'toolCall'])
    return result


def _current_tools(message, recorded, anthropic, headers):
    """Recover the old declaration order without substituting today's tools."""
    controls = message.get('requestControls')
    if controls is not None:
        _need(anthropic and _fieldmap(controls, {'messageIndex', 'tools', 'effort'}), 'context_controls_unknown')
    if controls is None or 'tools' not in controls:
        if isinstance(recorded, list):
            _need(not any(isinstance(tool, dict) and tool.get('defer_loading') for tool in recorded),
                  'context_controls_unknown')
        return recorded  # An independently recorded roster is required without journal controls.
    roster = controls['tools']
    reason = 'tool_controls_mismatch'
    _need(_fieldmap(roster, {'declared', 'active', 'deferred'}), reason)
    names, active, deferred = (roster.get(key) for key in ('declared', 'active', 'deferred'))
    _need(all(isinstance(group, list) and all(_matches(_NAME, name) for name in group) and
              len(set(group)) == len(group) for group in (names, active, deferred)), reason)
    # The declaration alone must expose exactly the recorded active tools:
    # the fresh request does not replay position-dependent roster changes.
    deferred_names = set(deferred)
    betas = {beta.strip() for beta in headers.get('anthropic-beta', '').split(',')}
    _need(deferred_names <= set(names) and set(active) == set(names) - deferred_names and
          (not deferred or _MID_TURN_TOOLS_BETA in betas), 'context_controls_unknown')
    if recorded is not None:
        _need(isinstance(recorded, list) and all(isinstance(tool, dict) for tool in recorded) and
              [tool.get('name') for tool in recorded] == names, reason)
    else:
        recorded = [{'name': name} for name in names]
    result = []
    for tool in recorded:
        deferred_now = tool['name'] in deferred_names
        _need('defer_loading' not in tool or tool['defer_loading'] is deferred_now, reason)
        result.append({**tool, 'defer_loading': True} if deferred_now else tool)
    return result


def reconstruct_current(
    entries: list[dict], decisive_id: str, origin: str, *, provider_options: dict, proof: dict,
) -> dict:
    """Send no requests; build an opt-in replay request under current model settings.

    Use the same proof and route as ``reconstruct``. Provider options describe the
    current request controls except ``tools``: those are historical, and may be
    omitted when the journal records the decisive turn's declaration roster.
    The retained history starts at the literal summary of the newest on-branch
    compaction, if any. Signed reasoning is not resumed.
    """
    try:
        return _reconstruct(entries, decisive_id, origin, provider_options, proof, current=True)
    except RecursionError:
        raise ValueError('content_unsupported') from None


def reconstruct(entries: list[dict], decisive_id: str, origin: str, *, provider_options: dict, proof: dict) -> dict:
    """Return a fresh HTTP request, or raise ValueError with a reason safe to report.

    The caller supplies independently recorded evidence for the named session/turn.
    Proof fixes the active OMP prompt digest, SHA-256 of compact UTF-8 JSON of the
    ordered prompt blocks (ensure_ascii=False), and nonempty literal loaded passages.
    It is not a proof that request-time hooks left the provider payload unchanged.

    Options fix the requested provider/API/model, response-shaping headers, native
    body controls (including exact presence/absence), prompt format, and an ordered
    tools list of names plus native flags. Tool descriptions and schemas come only
    from the branch. Anthropic developer_messages records support for system turns
    ('system') or fallback to user turns ('user'); optional system_cache records
    cache_control per system block (null for no breakpoint). No credentials, network
    access, filesystem writes, continuation ID, or wire verification are implied.
    """
    try:
        return _reconstruct(entries, decisive_id, origin, provider_options, proof)
    except RecursionError:
        raise ValueError('content_unsupported') from None


def _reconstruct(entries, decisive_id, origin, options, proof, *, current=False):
    session_id, branch, decisive = _branch(entries, decisive_id, current=current)
    message = _reply(decisive, 'decisive_not_completed')
    _need(_has_action(message), 'decisive_not_completed')
    route = tuple(message.get(key) for key in ('provider', 'api', 'model'))
    provider, api, model = route
    _need(all(isinstance(field, str) for field in route) and route[:2] in _ROUTES and
          _matches(_ID, model), 'route_unsupported')
    _need(current or not any(row['type'] == 'credential_pin' and row.get('provider') == provider for row in branch),
          'route_unsupported')
    target = _target(origin, _ROUTES[route[:2]])
    _need(_fieldmap(proof, _PROOF) and proof.keys() == _PROOF and _matches(_SHA256, proof['prompt_sha256']) and
          _matches(_JOURNAL_DIGEST, proof['prompt_digest']) and isinstance(proof['loaded_passages'], list) and
          proof['loaded_passages'] and all(_text(passage) for passage in proof['loaded_passages']), 'proof_missing')
    _need((proof['session_id'], proof['decisive_id']) == (session_id, decisive_id), 'proof_mismatch')
    anthropic = api == 'anthropic-messages'
    required = _OPTIONS - {'tools'} if current else _OPTIONS
    _need(isinstance(options, dict) and required <= options.keys(), 'provider_options_missing')
    optional = {'developer_messages', 'system_cache'} if anthropic else set()
    _need(options.keys() <= _OPTIONS | optional, 'provider_options_unsupported')
    _need(tuple(options[key] for key in ('session_id', 'decisive_id', 'provider', 'api', 'model')) ==
          (session_id, decisive_id, *route), 'provider_options_mismatch')
    fmt = options['prompt_format']
    _need(fmt in (('system',) if anthropic else ('instructions', 'developer')), 'provider_options_unsupported')
    headers = _headers(options['headers'], anthropic)
    messages, definitions = _read_history(branch, current=current)
    blocks, append_only = _prompt(branch, message, fmt, proof)
    if current:
        recorded_tools = _current_tools(message, options.get('tools'), anthropic, headers)
    else:
        recorded_tools = options['tools']
    tools = _tools(recorded_tools, definitions, anthropic, current=current)
    body = _body_options(options['body'], anthropic, list(tools), current=current, headers=headers)
    if not current:
        _controls(message, tools, body, anthropic)
    if anthropic and not current:
        _need(not any(tool.get('defer_loading') for tool in tools.values()), 'context_controls_unknown')
    wire, visible = _history(messages, route, body, tools, options.get('developer_messages'), append_only,
                             current=current)
    passages = proof['loaded_passages']
    _need(_safe(passages), 'content_sensitive')
    _need(all(any(passage in value for value in blocks) or any(passage in value for value in visible)
              for passage in passages), 'passage_missing')
    body['model'] = model
    if anthropic:
        system = [{'type': 'text', 'text': text} for text in blocks]
        if 'system_cache' in options:
            cache = options['system_cache']
            _need(isinstance(cache, list) and len(cache) == len(system) and
                  all(value is None or _cache_control(value) for value in cache), 'provider_options_unsupported')
            for block, value in zip(system, cache):
                if value is not None:
                    block['cache_control'] = value
        body.update(system=system, messages=wire)
    else:
        if fmt == 'developer':
            wire = [{'role': 'developer', 'content': text} for text in blocks] + wire
        else:
            body['instructions'] = '\n\n'.join(blocks)
        body['input'] = wire
    if tools:
        body['tools'] = list(tools.values())
    _need(_safe(body) and _safe(headers), 'content_sensitive')
    return {'body': _json(body, 'content_unsupported'), 'headers': headers, 'api': api, 'provider': provider,
            'model': model, 'target': target, 'transport': 'http'}
