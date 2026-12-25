"""Replay one provider action without executing tools or retrying requests."""

import json
import os
import re
from collections.abc import Callable
from http.client import HTTPException
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, Request, build_opener

from models import _counts, _usage
from sources import NoRedirect, SourceError
from unseen_gateway import (
    _BATCH_ID,
    _BEARER,
    _CONTEXT_TYPES,
    _CUSTOM_ID,
    GatewayStop,
    _checked,
    _error_code,
    _gateway_signal,
    _http_stop,
    _json_object,
    _url,
)

_ANTHROPIC = 'anthropic-messages'
_RESPONSES = 'openai-responses'
_CHAT = 'openai-completions'
_PATHS = {_ANTHROPIC: '/v1/messages', _RESPONSES: '/v1/responses', _CHAT: '/v1/chat/completions'}
_BATCHES = _PATHS[_ANTHROPIC] + '/batches'
_HEADERS = frozenset({'anthropic-beta', 'anthropic-version', 'content-encoding', 'content-type',
                      'openai-beta', 'openai-version', 'x-goog-api-version'})
_MODEL_ID = re.compile(r'[A-Za-z0-9][A-Za-z0-9._:/-]{0,191}')
_ACCOUNT = re.compile(r'[a-z0-9][a-z0-9-]{0,31}')
_MAX_REPLY = 16 * 1024 * 1024
_RESPONSE_ID = re.compile(r'(?:msg_|resp_|chatcmpl[-_])[A-Za-z0-9_-]+')
_SIGNAL_HTTP_STATUSES = (400, 403, 413, 422)
_CLIENT_TOOLS = {_ANTHROPIC: (None, 'custom'), _RESPONSES: ('function', 'custom'), _CHAT: ('function',)}


def _origin(base):
    base = _url(base)
    try:
        url = urlsplit(base)
        port = url.port
    except ValueError:
        raise GatewayStop('invalid_gateway_url') from None
    if (url.path not in ('', '/') or '\\' in url.netloc or '%' in url.netloc or port == 0
            or (url.scheme == 'http' and url.hostname not in {'127.0.0.1', '::1'})):
        raise GatewayStop('invalid_gateway_url')
    return base.rstrip('/')


def _request_headers(record, api):
    if not isinstance(record, dict):
        raise GatewayStop('invalid_headers')
    headers = {}
    for name, value in record.items():
        key = name.lower() if isinstance(name, str) else None
        if (key not in _HEADERS or key in headers or not isinstance(value, str) or not value.strip()
                or any(not 32 <= ord(char) < 127 for char in value)):
            raise GatewayStop('invalid_headers')
        headers[key] = value
    if headers.get('content-encoding', 'identity').lower() != 'identity':
        raise GatewayStop('invalid_headers')
    headers.setdefault('content-type', 'application/json')
    if api == _ANTHROPIC:
        headers.setdefault('anthropic-version', '2023-06-01')
    return {name.title(): value for name, value in headers.items()}


def _runtime_headers(account=None):
    tags = [(key, os.environ.get('LEGION_' + key.upper())) for key in ('tree', 'issue', 'role')]
    values = [f'legion-{key}:{value}' for key, value in tags] if all(value for _, value in tags) else []
    if account is not None:
        values.append('account:' + account)
    return {'X-LiteLLM-Tags': ','.join(values)} if values else {}


def _batch_model(model):
    return model.rsplit('/', 1)[-1].startswith(('claude-opus-', 'claude-fable-'))


def validate_replay_payload(payload: dict, api: str) -> None:
    """Refuse hosted tools and provider-side state, without rewriting the request."""
    if api not in _CLIENT_TOOLS:
        raise GatewayStop('unsupported_api')
    if not isinstance(payload, dict):
        raise GatewayStop('invalid_request')
    if api == _ANTHROPIC and any(payload.get(key) is not None for key in ('mcp_servers', 'container')):
        raise GatewayStop('unsupported_tool')
    if api == _CHAT and payload.get('web_search_options') is not None:
        raise GatewayStop('unsupported_tool')
    groups = [payload.get('tools', [])]
    if api == _RESPONSES:
        if (any(payload.get(key) is not None for key in ('prompt', 'conversation', 'previous_response_id'))
                or payload.get('background', False) is not False):
            raise GatewayStop('unsupported_provider_state')
        if isinstance(items := payload.get('input'), list):
            for item in items:
                if not isinstance(item, dict):
                    continue
                kind = item.get('type')
                if kind == 'item_reference':
                    raise GatewayStop('unsupported_provider_state')
                if isinstance(kind, str) and kind.startswith('mcp_'):
                    raise GatewayStop('unsupported_tool')
                if kind == 'additional_tools':
                    groups.append(item.get('tools'))
    for tools in groups:
        if not isinstance(tools, list):
            raise GatewayStop('invalid_request')
        for tool in tools:
            if not isinstance(tool, dict):
                raise GatewayStop('invalid_request')
            kind = tool.get('type')
            if (kind not in _CLIENT_TOOLS[api]
                    or (kind is None and not isinstance(tool.get('input_schema'), dict))):
                raise GatewayStop('unsupported_tool')


def _record():
    return {'status': 'ok', 'action': None, 'model': None, 'usage': {}}


def _response_id(record, payload, token):
    value = payload.get('id')
    if (isinstance(value, str) and len(value) <= 128
            and _RESPONSE_ID.fullmatch(value) and token not in value):
        record.setdefault('response_id', value)


def _coded_signal(code):
    if code in ('refusal', 'request_refused'):
        return 'gateway_refusal'
    if code in _CONTEXT_TYPES:
        return 'context_limit'
    return None


def _is_provider_error(envelope):
    return envelope.get('type') in ('error', 'refusal') or envelope.get('error') is not None


def _provider_status(envelope, default='provider_error'):
    return _gateway_signal(envelope) or _coded_signal(_error_code(envelope)) or default


def _sdk_batch_error_signal(item):
    # The SDK's JSONL decoder keeps unknown error types, but strict serialization
    # rejects them. Recover only known error categories, never a successful action.
    result = getattr(item, 'result', None)
    if getattr(result, 'type', None) != 'errored':
        return None
    error = getattr(result, 'error', None)
    if not hasattr(error, 'model_dump'):
        return None
    envelope = dict(error)
    if hasattr(inner := envelope.get('error'), 'model_dump'):
        envelope['error'] = dict(inner)
    return _provider_status(envelope, None)


def _match_model(value, expected):
    if not isinstance(value, str) or value != expected:
        raise GatewayStop('model_mismatch')


def _dicts(value):
    if not isinstance(value, list) or any(not isinstance(item, dict) for item in value):
        raise GatewayStop('invalid_response')
    return value


def _text(value):
    if not isinstance(value, str):
        raise GatewayStop('invalid_response')
    return value if value.strip() else None


def _tool(name, arguments):
    if not isinstance(name, str) or not name.strip():
        raise GatewayStop('invalid_response')
    return json.dumps({'name': name, 'arguments': arguments}, allow_nan=False, separators=(',', ':'))


def _function(tool):
    if not isinstance(tool, dict) or not isinstance(tool.get('arguments'), str):
        raise GatewayStop('invalid_response')
    return _tool(tool.get('name'), _json_object(tool['arguments']))


def _action(record, value, token):
    if value is None:
        raise GatewayStop('no_action')
    if token in value:
        raise GatewayStop('invalid_response')
    value.encode('utf-8')
    record['action'] = value


def _anthropic_stop(reason):
    if reason == 'refusal':
        raise GatewayStop('model_refusal')
    if reason == 'model_context_window_exceeded':
        raise GatewayStop('context_limit')
    if reason in ('max_tokens', 'pause_turn'):
        raise GatewayStop('incomplete_response')
    if reason not in ('end_turn', 'stop_sequence', 'tool_use'):
        raise GatewayStop('invalid_response')


def _anthropic_action(block):
    kind = block.get('type')
    if kind == 'text':
        return _text(block.get('text'))
    if kind == 'tool_use' and isinstance(block.get('input'), dict):
        return _tool(block.get('name'), block['input'])
    if kind == 'refusal':
        raise GatewayStop('model_refusal')
    if kind not in ('thinking', 'redacted_thinking'):
        raise GatewayStop('invalid_response')
    return None


def _anthropic_json(reply, model, record, token):
    if _is_provider_error(reply):
        raise GatewayStop(_provider_status(reply))
    if reply.get('type') != 'message' or reply.get('role') != 'assistant':
        raise GatewayStop('invalid_response')
    _match_model(reply.get('model'), model)
    record.update(model=model, usage=_usage(reply.get('usage')))
    _response_id(record, reply, token)
    _anthropic_stop(reply.get('stop_reason'))
    for block in _dicts(reply.get('content')):
        if (action := _anthropic_action(block)) is not None:
            return action
    return None


def _anthropic_blocks(reply, token):
    """Every visible text block and proposed tool call, in order; thinking is left out."""
    blocks = []
    for block in _dicts(reply.get('content')):
        kind = block.get('type')
        if kind == 'text' and isinstance(block.get('text'), str):
            blocks.append({'type': 'text', 'text': block['text']})
        elif kind == 'tool_use' and isinstance(block.get('input'), dict) and isinstance(block.get('name'), str):
            blocks.append({'type': 'tool_use', 'name': block['name'], 'input': block['input']})
    if token in json.dumps(blocks):
        raise GatewayStop('invalid_response')
    return blocks


def _responses_json(reply, model, record, token):
    if reply.get('object') != 'response':
        raise GatewayStop(_provider_status(reply) if _is_provider_error(reply) else 'invalid_response')
    _match_model(reply.get('model'), model)
    record.update(model=model, usage=_usage(reply.get('usage')))
    _response_id(record, reply, token)
    status = reply.get('status')
    if status == 'failed' or _is_provider_error(reply):
        raise GatewayStop(_provider_status(reply))
    if status == 'incomplete':
        details = reply.get('incomplete_details')
        reason = details.get('reason') if isinstance(details, dict) else None
        if reason == 'content_filter':
            raise GatewayStop('model_refusal')
        if isinstance(reason, str) and reason in _CONTEXT_TYPES:
            raise GatewayStop('context_limit')
        raise GatewayStop('incomplete_response')
    if status != 'completed':
        raise GatewayStop('invalid_response')
    for item in _dicts(reply.get('output')):
        kind = item.get('type')
        if kind in ('function_call', 'custom_tool_call'):
            if item.get('status') not in (None, 'completed'):
                raise GatewayStop('incomplete_response')
            if kind == 'function_call':
                return _function(item)
            if not isinstance(item.get('input'), str):
                raise GatewayStop('invalid_response')
            return _tool(item.get('name'), item['input'])
        if kind == 'message' and item.get('role') == 'assistant':
            for part in _dicts(item.get('content')):
                if part.get('type') == 'refusal':
                    raise GatewayStop('model_refusal')
                if part.get('type') != 'output_text':
                    raise GatewayStop('invalid_response')
                if (action := _text(part.get('text'))) is not None:
                    return action
        elif kind != 'reasoning':
            raise GatewayStop('invalid_response')
    return None


def _chat_usage(value):
    usage = _usage(value)
    usage.update(_counts(value, ('prompt_tokens', 'completion_tokens')))
    if isinstance(value, dict):
        for name, fields in (('prompt_tokens_details', ('cached_tokens',)),
                             ('completion_tokens_details', ('reasoning_tokens',))):
            if counts := _counts(value.get(name), fields):
                usage[name] = counts
    return usage


def _chat_stop(reason):
    if reason == 'content_filter':
        raise GatewayStop('model_refusal')
    if reason == 'length':
        raise GatewayStop('incomplete_response')
    if reason not in ('stop', 'tool_calls', 'function_call'):
        raise GatewayStop('invalid_response')


def _chat_choice(reply):
    choices = [choice for choice in _dicts(reply.get('choices'))
               if type(choice.get('index')) is int and choice['index'] == 0]
    if len(choices) > 1:
        raise GatewayStop('invalid_response')
    return choices[0] if choices else None


def _chat_tools(message):
    if message.get('tool_calls') is not None:
        return _dicts(message['tool_calls'])
    if message.get('function_call') is not None:
        return [{'index': 0, 'type': 'function', 'function': message['function_call']}]
    return []


def _chat_json(reply, model, record, token):
    if _is_provider_error(reply):
        raise GatewayStop(_provider_status(reply))
    if reply.get('object') != 'chat.completion' or (choice := _chat_choice(reply)) is None:
        raise GatewayStop('invalid_response')
    _match_model(reply.get('model'), model)
    record.update(model=model, usage=_chat_usage(reply.get('usage')))
    _response_id(record, reply, token)
    _chat_stop(choice.get('finish_reason'))
    message = choice.get('message')
    if not isinstance(message, dict) or message.get('role') != 'assistant':
        raise GatewayStop('invalid_response')
    if message.get('refusal'):
        raise GatewayStop('model_refusal')
    if (content := message.get('content')) is not None and (text := _text(content)) is not None:
        return text
    if (tools := _chat_tools(message)) and tools[0].get('type') == 'function':
        return _function(tools[0].get('function'))
    return None


def _events(response):
    parts, size = [], 0
    while raw := response.readline(_MAX_REPLY + 1):
        if len(raw) > _MAX_REPLY:
            raise GatewayStop('response_too_large')
        if not raw.endswith(b'\n'):
            raise GatewayStop('incomplete_response')
        line = raw.rstrip(b'\r\n')
        if line.startswith(b'data:'):
            size += len(line)
            if size > _MAX_REPLY:
                raise GatewayStop('response_too_large')
            parts.append(line[5:].removeprefix(b' '))
        elif not line and parts:
            data = b'\n'.join(parts)
            if data == b'[DONE]':
                yield None
                return
            yield _json_object(data)
            parts, size = [], 0
    raise GatewayStop('incomplete_response')


def _responses_stream(events, model, record, token):
    for event in events:
        if event is None:
            break
        kind, reply = event.get('type'), event.get('response')
        if _is_provider_error(event):
            raise GatewayStop(_provider_status(event))
        if isinstance(reply, dict) and 'model' in reply:
            _match_model(reply['model'], model)
        if kind in ('response.completed', 'response.failed', 'response.incomplete'):
            if not isinstance(reply, dict) or reply.get('status') != kind.split('.', 1)[1]:
                raise GatewayStop('invalid_response')
            return _responses_json(reply, model, record, token)
    raise GatewayStop('incomplete_response')


def _anthropic_stream(events, model, record, token):
    started, reason, index = False, None, 0
    current, parts, action = None, [], None
    usage = {}
    for event in events:
        if event is None:
            break
        kind = event.get('type')
        if _is_provider_error(event):
            raise GatewayStop(_provider_status(event))
        if kind == 'ping':
            continue
        if kind == 'message_start':
            msg = event.get('message')
            if (started or not isinstance(msg, dict) or msg.get('type') != 'message'
                    or msg.get('role') != 'assistant' or msg.get('content') != []):
                raise GatewayStop('invalid_response')
            _match_model(msg.get('model'), model)
            _response_id(record, msg, token)
            started = True
            usage = _usage(msg.get('usage'))
            usage.pop('output_tokens', None)
        elif not started:
            raise GatewayStop('invalid_response')
        elif kind == 'content_block_start':
            current_block = event.get('content_block')
            if (current is not None or reason is not None or type(event.get('index')) is not int
                    or event['index'] != index or not isinstance(current_block, dict)):
                raise GatewayStop('invalid_response')
            current = current_block
            parts = []
        elif kind in ('content_block_delta', 'content_block_stop'):
            if current is None or type(event.get('index')) is not int or event['index'] != index:
                raise GatewayStop('invalid_response')
            if kind == 'content_block_delta' and action is None:
                delta = event.get('delta')
                if not isinstance(delta, dict):
                    raise GatewayStop('invalid_response')
                block_type = current.get('type')
                if block_type in ('text', 'tool_use'):
                    expected, field = ('text_delta', 'text') if block_type == 'text' else ('input_json_delta', 'partial_json')
                    if delta.get('type') == expected and isinstance(delta.get(field), str):
                        parts.append(delta[field])
                    elif not (block_type == 'text' and delta.get('type') == 'citations_delta'):
                        raise GatewayStop('invalid_response')
            elif kind == 'content_block_stop':
                if action is None:
                    if current.get('type') == 'text' and parts:
                        text = current.get('text')
                        if not isinstance(text, str):
                            raise GatewayStop('invalid_response')
                        current['text'] = text + ''.join(parts)
                    elif current.get('type') == 'tool_use' and parts:
                        if current.get('input') != {}:
                            raise GatewayStop('invalid_response')
                        current['input'] = _json_object(''.join(parts))
                    action = _anthropic_action(current)
                current = None
                index += 1
        elif kind == 'message_delta':
            delta = event.get('delta')
            if current is not None or not isinstance(delta, dict):
                raise GatewayStop('invalid_response')
            if (new_reason := delta.get('stop_reason')) is not None:
                if reason is not None and reason != new_reason:
                    raise GatewayStop('invalid_response')
                reason = new_reason
            usage.update(_usage(event.get('usage')))
        elif kind == 'message_stop':
            if current is not None or reason is None:
                raise GatewayStop('invalid_response')
            record.update(model=model, usage=usage)
            _anthropic_stop(reason)
            return action
    raise GatewayStop('incomplete_response')


def _chat_stream(events, model, record, token):
    reason, first, tool_index = None, None, None
    text, names, arguments = [], [], []
    usage = {}
    for event in events:
        if event is None:
            if reason is None:
                break
            record.update(model=model, usage=usage)
            _chat_stop(reason)
            if first == 'tool':
                return _function({'name': ''.join(names), 'arguments': ''.join(arguments)})
            return _text(''.join(text))
        if _is_provider_error(event):
            raise GatewayStop(_provider_status(event))
        if event.get('object') != 'chat.completion.chunk':
            raise GatewayStop('invalid_response')
        _match_model(event.get('model'), model)
        _response_id(record, event, token)
        usage.update(_chat_usage(event.get('usage')))
        choice = _chat_choice(event)
        if choice is None:
            continue
        delta = choice.get('delta')
        if not isinstance(delta, dict) or reason is not None:
            raise GatewayStop('invalid_response')
        if delta.get('refusal'):
            raise GatewayStop('model_refusal')
        content = delta.get('content')
        if first in (None, 'text') and content is not None:
            if not isinstance(content, str):
                raise GatewayStop('invalid_response')
            text.append(content)
            if content.strip():
                first = 'text'
        if tools := _chat_tools(delta):
            if first is None:
                first, tool_index = 'tool', tools[0].get('index')
                if type(tool_index) is not int or tool_index < 0 or tools[0].get('type') != 'function':
                    raise GatewayStop('invalid_response')
            elif first == 'text':
                first = 'text_done'
            if first == 'tool':
                for tool in tools:
                    if tool.get('index') == tool_index:
                        function = tool.get('function')
                        if not isinstance(function, dict):
                            raise GatewayStop('invalid_response')
                        for key, parts in (('name', names), ('arguments', arguments)):
                            if (part := function.get(key)) is not None:
                                if not isinstance(part, str):
                                    raise GatewayStop('invalid_response')
                                parts.append(part)
        reason = choice.get('finish_reason')
    raise GatewayStop('incomplete_response')


class ReplayGateway:
    """Send validated replay inputs to a trusted gateway origin using a runtime bearer.

    Live samples and batch items return status, action, model and usage, and a
    checked response ID when available. Only `ok` supplies an action. Batch
    operations raise GatewayStop if they cannot return a job ID, processing
    status or complete set of item records.
    """

    def __init__(self, base: str, token: Callable[[], str], *, account: str | None = None):
        self._base = _origin(base)
        self._credential = token
        self._account = None if account is None else _checked(account, _ACCOUNT, 'invalid_account')
        self._opener = build_opener(ProxyHandler({}), NoRedirect())

    def _token(self):
        try:
            value = self._credential()
        except (OSError, SourceError, ValueError):
            raise GatewayStop('invalid_credential') from None
        return _checked(value, _BEARER, 'invalid_credential')

    def sample(self, body: bytes, headers: dict, api: str, model: str, *, allow_live_anthropic: bool = False) -> dict:
        row = _record()
        try:
            if api not in _PATHS:
                raise GatewayStop('unsupported_api')
            _checked(model, _MODEL_ID, 'invalid_model')
            claude = model.rsplit('/', 1)[-1].startswith('claude-')
            if claude != (api == _ANTHROPIC):
                raise GatewayStop('model_api_mismatch')
            if _batch_model(model) and not allow_live_anthropic:
                raise GatewayStop('batch_required')
            if not isinstance(body, bytes):
                raise GatewayStop('invalid_request')
            payload = _json_object(body, wrong_type='invalid_request')
            if payload.get('model') != model:
                raise GatewayStop('request_model_mismatch')
            if type(stream := payload.get('stream', False)) is not bool:
                raise GatewayStop('invalid_request')
            validate_replay_payload(payload, api)
            del payload
            wire_headers = {**_request_headers(headers, api), **_runtime_headers(self._account)}
            wire_headers['Accept'] = 'text/event-stream' if stream else 'application/json'
            token = self._token()
            request = Request(self._base + _PATHS[api], data=body, headers=wire_headers, method='POST')
            request.add_unredirected_header('Authorization', 'Bearer ' + token)
            with self._opener.open(request, timeout=180) as response:
                if response.status != 200:
                    raise GatewayStop(f'http_{response.status}', http_status=response.status)
                content_type = response.headers.get_content_type()
                if stream and content_type == 'text/event-stream':
                    read = {_ANTHROPIC: _anthropic_stream, _RESPONSES: _responses_stream, _CHAT: _chat_stream}[api]
                    value = read(_events(response), model, row, token)
                elif not stream and content_type == 'application/json':
                    raw = response.read(_MAX_REPLY + 1)
                    if len(raw) > _MAX_REPLY:
                        raise GatewayStop('response_too_large')
                    if response.length:
                        raise GatewayStop('incomplete_response')
                    parsed = _json_object(raw)
                    read = {_ANTHROPIC: _anthropic_json, _RESPONSES: _responses_json, _CHAT: _chat_json}[api]
                    value = read(parsed, model, row, token)
                else:
                    raise GatewayStop('invalid_content_type')
            _action(row, value, token)
        except HTTPError as error:
            with error:
                stop = _http_stop(error)
            reason = stop.reason
            if stop.http_status in _SIGNAL_HTTP_STATUSES and reason == f'http_{stop.http_status}':
                reason = _coded_signal(stop.error_code) or reason
            row.update(status=reason, http_status=stop.http_status)
        except (OSError, HTTPException):
            row['status'] = 'transport_error'
        except (ValueError, RecursionError):
            row['status'] = 'invalid_response'
        except GatewayStop as error:
            row['status'] = error.reason
            if error.http_status is not None:
                row['http_status'] = error.http_status
        return row

    def submit_batch(self, requests: list[dict], headers: dict) -> str:
        from unseen_batch_sdk import dump_batch_payload, open_batches

        if not isinstance(requests, list) or not requests:
            raise GatewayStop('invalid_request')
        ids, models = set(), set()
        for request in requests:
            if not isinstance(request, dict) or request.keys() != {'custom_id', 'params'}:
                raise GatewayStop('invalid_request')
            ident = _checked(request['custom_id'], _CUSTOM_ID, 'invalid_custom_id')
            if ident in ids:
                raise GatewayStop('duplicate_custom_id')
            ids.add(ident)
            params = request['params']
            if not isinstance(params, dict) or 'stream' in params:
                raise GatewayStop('invalid_request')
            model = _checked(params.get('model'), _MODEL_ID, 'invalid_model')
            if not _batch_model(model):
                raise GatewayStop('invalid_batch_model')
            models.add(model)
            validate_replay_payload(params, _ANTHROPIC)
        if len(models) != 1:
            raise GatewayStop('mixed_batch_models')
        wire_headers = {**_request_headers(headers, _ANTHROPIC), **_runtime_headers(self._account)}
        token = self._token()
        with open_batches(self._base, token, [('POST', _BATCHES)], {}) as batches:
            reply = dump_batch_payload(batches.create(requests=requests, extra_headers=wire_headers))
        ident = _checked(reply.get('id'), _BATCH_ID, 'invalid_batch_id')
        if token in ident:
            raise GatewayStop('invalid_batch_id')
        return ident

    def batch_status(self, id: str) -> str:
        from unseen_batch_sdk import dump_batch_payload, open_batches

        ident = _checked(id, _BATCH_ID, 'invalid_batch_id')
        with open_batches(self._base, self._token(), [('GET', f'{_BATCHES}/{ident}')], {}) as batches:
            reply = dump_batch_payload(batches.retrieve(ident, extra_headers=_runtime_headers(self._account)))
        if reply.get('id') != ident:
            raise GatewayStop('invalid_batch_id')
        status = reply.get('processing_status')
        if status not in ('in_progress', 'canceling', 'ended'):
            raise GatewayStop('invalid_response')
        return status

    def batch_results(self, id: str, expected_model: str, *, keep_blocks: bool = False) -> dict[str, dict]:
        from unseen_batch_sdk import dump_batch_payload, open_batches

        ident = _checked(id, _BATCH_ID, 'invalid_batch_id')
        _checked(expected_model, _MODEL_ID, 'invalid_model')
        if not _batch_model(expected_model):
            raise GatewayStop('invalid_batch_model')
        token = self._token()
        path = f'{_BATCHES}/{ident}'
        outputs = {}
        with open_batches(self._base, token, [('GET', path), ('GET', path + '/results')], {}) as batches:
            for item in batches.results(ident, extra_headers=_runtime_headers(self._account)):
                signal = _sdk_batch_error_signal(item)
                if signal is None:
                    envelope = dump_batch_payload(item)
                    custom_id = envelope.get('custom_id')
                else:
                    custom_id = getattr(item, 'custom_id', None)
                custom_id = _checked(custom_id, _CUSTOM_ID, 'invalid_custom_id')
                if token in custom_id:
                    raise GatewayStop('invalid_custom_id')
                if custom_id in outputs:
                    raise GatewayStop('duplicate_custom_id')
                row = _record()
                if signal is not None:
                    row['status'] = signal
                    outputs[custom_id] = row
                    continue
                result = envelope.get('result')
                if not isinstance(result, dict):
                    raise GatewayStop('invalid_response')
                kind = result.get('type')
                if kind == 'succeeded':
                    try:
                        message = result.get('message')
                        if not isinstance(message, dict):
                            raise GatewayStop('invalid_response')
                        _action(row, _anthropic_json(message, expected_model, row, token), token)
                        if keep_blocks:
                            row['blocks'] = _anthropic_blocks(message, token)
                    except GatewayStop as error:
                        row['status'] = error.reason
                    except (ValueError, RecursionError):
                        row['status'] = 'invalid_response'
                elif kind == 'errored':
                    row['status'] = _provider_status(result, 'batch_request_failed')
                elif kind in ('canceled', 'expired'):
                    row['status'] = kind
                else:
                    raise GatewayStop('invalid_response')
                outputs[custom_id] = row
        if not outputs:
            raise GatewayStop('invalid_response')
        return outputs
