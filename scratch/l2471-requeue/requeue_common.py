# LINUX-2471 requeue rows (scratch, not product code): what requeue_native.py and requeue_bridge.py
# share. Every time is the machine's monotonic clock, which the drivers, tap.py, the stand-in
# provider and requeue_hook.py all read, so their records order against each other.
import json
import threading
import time
import uuid

import experiments as e6

NOW = time.monotonic
FINAL = {'completed', 'cancelled', 'failed', 'errored', 'rejected', 'dropped', 'discarded', 'refused'}


def sse(handler, content, reason):
    """The stand-in's streamed reply with content the driver chose, in e6.Provider's format."""
    mid = 'msg_' + uuid.uuid4().hex
    events = [('message_start', {'type': 'message_start', 'message': {'id': mid, 'type': 'message', 'role': 'assistant', 'model': 'claude-sonnet-4-5', 'content': [],
                                                                       'stop_reason': None, 'stop_sequence': None, 'usage': {'input_tokens': 100, 'output_tokens': 0}}})]
    for i, block in enumerate(content):
        start = {'type': 'text', 'text': ''} if block['type'] == 'text' else dict(block, input={})
        delta = {'type': 'text_delta', 'text': block['text']} if block['type'] == 'text' else {'type': 'input_json_delta', 'partial_json': json.dumps(block['input'])}
        events.extend([('content_block_start', {'type': 'content_block_start', 'index': i, 'content_block': start}),
                       ('content_block_delta', {'type': 'content_block_delta', 'index': i, 'delta': delta}),
                       ('content_block_stop', {'type': 'content_block_stop', 'index': i})])
    events.extend([('message_delta', {'type': 'message_delta', 'delta': {'stop_reason': reason, 'stop_sequence': None}, 'usage': {'output_tokens': 10}}),
                   ('message_stop', {'type': 'message_stop'})])
    body = b''.join(('event: ' + name + '\ndata: ' + json.dumps(data) + '\n\n').encode() for name, data in events)
    try:
        handler.send_response(200)
        handler.send_header('Content-Type', 'text/event-stream')
        handler.send_header('Content-Length', str(len(body)))
        handler.end_headers()
        handler.wfile.write(body)
        handler.wfile.flush()
    except (BrokenPipeError, ConnectionResetError):
        pass


def foreground_bash(command):
    return [{'type': 'tool_use', 'id': 'toolu_' + uuid.uuid4().hex, 'name': 'Bash', 'input': {'command': command, 'description': 'requeue rig foreground tool', 'timeout': 20000}}]


def request_row(path, body, markers):
    messages = body.get('messages', []) if isinstance(body, dict) else []
    whole = json.dumps(messages)
    last = json.dumps(messages[-1].get('content', '')) if messages else ''
    return {'mono': NOW(), 'path': path, 'messages': len(messages),
            'markers_any': sorted(name for name, marker in markers.items() if marker in whole),
            'markers_last': sorted(name for name, marker in markers.items() if marker in last)}


def plugin(root, hook):
    """A plugin directory whose UserPromptSubmit hook is requeue_hook.py."""
    (root / '.claude-plugin').mkdir(parents=True, exist_ok=True)
    (root / 'hooks').mkdir(exist_ok=True)
    e6.dump(root / '.claude-plugin' / 'plugin.json', {'name': 'rq-hooks', 'version': '0.0.0', 'description': 'LINUX-2471 requeue rig hook'})
    e6.dump(root / 'hooks' / 'hooks.json', {'hooks': {'UserPromptSubmit': [{'hooks': [{'type': 'command', 'command': 'python3 ' + str(hook)}]}]}})
    return root


class TranscriptWatch:
    """Reads every transcript under root as Claude Code appends to it, and stamps each new line
    with the time it was first read (at most 20 ms after it was written)."""

    def __init__(self, root, out):
        self.root, self.out, self.lines, self.offsets = root, out, [], {}
        self.lock, self.stopped = threading.Lock(), threading.Event()
        self.thread = threading.Thread(target=self.run, daemon=True)
        self.thread.start()

    def poll(self):
        for path in sorted(self.root.rglob('*.jsonl')) if self.root.exists() else []:
            offset = self.offsets.get(path, 0)
            with path.open('rb') as f:
                f.seek(offset)
                data = f.read()
            end = data.rfind(b'\n')
            if end < 0:
                continue
            self.offsets[path] = offset + end + 1
            mono = NOW()
            for raw in data[:end].split(b'\n'):
                try:
                    obj = json.loads(raw)
                except ValueError:
                    continue
                with self.lock:
                    row = {'mono': mono, 'file': str(path.relative_to(self.root)), 'n': len(self.lines), 'line': obj}
                    self.lines.append(row)
                with self.out.open('a') as f:
                    f.write(json.dumps(row) + '\n')

    def run(self):
        while not self.stopped.is_set():
            self.poll()
            time.sleep(0.02)

    def rows(self):
        with self.lock:
            return list(self.lines)

    def close(self):
        self.stopped.set()
        self.thread.join(5)
        self.poll()


def is_prompt_check(line, uuid_):
    return (line.get('type') == 'result' and uuid_ in (line.get('user_message_uuids') or []) and line.get('num_turns') == 0
            and any(str(e).startswith('prompt_check') for e in line.get('errors') or []))


def is_hook_drop(line, uuid_):
    return line.get('type') == 'queue-operation' and line.get('operation') == 'remove' and line.get('reason') == 'dropped_by_hook' and line.get('commandUuid') == uuid_


def sign_a(stdout, uuid_):
    """Sign (a): the first result that names the frame with num_turns 0 and a prompt_check error."""
    for mono, line in stdout:
        if is_prompt_check(line, uuid_):
            return {'kind': 'a: prompt_check result names the frame', 'mono': mono, 'line': describe(line)}
    return None


def sign_b(transcript, uuid_):
    """Sign (b): the first transcript row removing the frame with reason dropped_by_hook."""
    for row in transcript:
        if is_hook_drop(row['line'], uuid_):
            return {'kind': 'b: transcript queue-operation remove dropped_by_hook names the frame', 'mono': row['mono'], 'line': describe(row['line']), 'n': row['n']}
    return None


def mentions(obj, uuid_, marker):
    text = json.dumps(obj)
    return uuid_ in text or marker in text


def describe(line):
    """One line's fields that matter here."""
    kind = line.get('type')
    out = {'type': kind}
    for key in ('subtype', 'state', 'command_uuid', 'isReplay', 'num_turns', 'errors', 'terminal_reason', 'user_message_uuids', 'operation', 'reason',
                'commandUuid', 'hook_name', 'outcome', 'level', 'prompt_submit_outcome', 'parent_tool_use_id', 'origin'):
        if key in line:
            out[key] = line[key]
    if kind in ('user', 'assistant') or (kind == 'attachment'):
        out['uuid'] = line.get('uuid')
        message = line.get('message') or {}
        content = message.get('content') if isinstance(message, dict) else None
        if isinstance(content, list):
            out['content'] = [block.get('type') + ':' + (block.get('text') or json.dumps(block.get('content') or block.get('input') or '')[:120])[:160]
                              for block in content if isinstance(block, dict)]
        elif isinstance(content, str):
            out['content'] = content[:160]
        if kind == 'attachment':
            out['attachment'] = {k: v for k, v in (line.get('attachment') or {}).items() if k in ('type', 'source_uuid', 'delivery_id', 'prompt')}
    if kind == 'control_response':
        out['response'] = line.get('response')
    if kind == 'system' and line.get('subtype') == 'informational':
        out['content'] = str(line.get('content'))[:200]
    if kind == 'system' and str(line.get('subtype', '')).startswith('hook_'):
        out['output'] = str(line.get('output'))[:200]
    return out


def timeline(zero, frame, stdout, stdin, requests, transcript, hooks, others, events=()):
    """Every record that names the frame (uuid or marker), every lifecycle row, init, result and
    control response, every model request and hook call, and the driver's own events, in time
    order, with t relative to zero. others maps a name to the (uuid, marker) of another input."""
    uuid_, marker = frame
    rel = (lambda mono: round(mono - zero, 3))
    out = []

    def who(obj):
        text = json.dumps(obj)
        return [name for name, (u, m) in others.items() if (u and u in text) or m in text]

    for mono, frame_ in stdin:
        out.append({'t': rel(mono), 'src': 'stdin', 'line': {k: frame_.get(k) for k in ('type', 'uuid', 'request_id', 'request') if k in frame_},
                    'names_F': mentions(frame_, uuid_, marker), 'others': who(frame_)})
    for mono, line in stdout:
        if (mentions(line, uuid_, marker) or line.get('type') in ('result', 'control_response', 'command_lifecycle')
                or (line.get('type') == 'system' and line.get('subtype') in ('init', 'informational'))):
            out.append({'t': rel(mono), 'src': 'stdout', 'line': describe(line), 'names_F': mentions(line, uuid_, marker), 'others': who(line)})
    for row in requests:
        if 'count_tokens' not in row['path']:
            out.append({'t': rel(row['mono']), 'src': 'model', 'markers_any': row['markers_any'], 'markers_last': row['markers_last'], 'messages': row['messages'], 'names_F': 'F' in row['markers_any']})
    for row in transcript:
        if mentions(row['line'], uuid_, marker):
            out.append({'t': rel(row['mono']), 'src': 'transcript', 'n': row['n'], 'line': describe(row['line']), 'names_F': True})
    for row in hooks:
        out.append({'t': rel(row['mono']), 'src': 'hook', 'phase': row.get('phase'), 'answer': row.get('answer'), 'again': row.get('again'), 'names_F': marker in (row.get('prompt') or ''),
                    'others': [name for name, (u, m) in others.items() if m in (row.get('prompt') or '')]})
    out.extend({'t': rel(mono), 'src': 'driver', 'what': what} for mono, what in events)
    out.sort(key=lambda r: r['t'])
    return out


def verdict(ref, sign_seen, uuid_, marker, stdout, requests, transcript, hooks, stdin):
    """Whether the frame ran after ref (its sign, or where no sign came the case's own reference
    point): a queued or started state, an init, result or echo naming it, a model request holding
    its text, a transcript row that carries it as input (carries), or a hook call for its prompt,
    each after ref. Listed apart: a final state after ref (settled), which ends the frame and runs
    nothing; any other transcript row naming it (other_rows), such as a hook's block notice or an
    interruption row's droppedPromptUuids; and a carrying row read within NEAR seconds after a stdout
    ref (near_ref), since Claude Code writes a cut turn's rows before its result and the watch reads
    them up to 20 ms late (a run would also show a started state or a model request). A transcript
    ref is ordered by its line number, so a row is after it if it comes later in the file."""
    if ref is None:
        return {'sign_seen': False, 'reference': None, 'ran_later': None, 'evidence': []}
    after = ref['mono']
    evidence, settled, near, other = [], [], [], []
    for mono, line in stdout:
        if mono <= after:
            continue
        kind, dt = line.get('type'), round(mono - after, 3)
        if kind == 'command_lifecycle' and line.get('command_uuid') == uuid_:
            (evidence if line.get('state') in ('queued', 'started') else settled).append({'dt': dt, 'what': 'lifecycle ' + str(line.get('state'))})
        elif kind == 'system' and line.get('subtype') == 'init' and uuid_ in (line.get('user_message_uuids') or []):
            evidence.append({'dt': dt, 'what': 'init naming it'})
        elif kind == 'result' and uuid_ in (line.get('user_message_uuids') or []):
            evidence.append({'dt': dt, 'what': 'result naming it', 'line': describe(line)})
        elif kind == 'user' and line.get('uuid') == uuid_:
            evidence.append({'dt': dt, 'what': 'echo isReplay=%s' % line.get('isReplay')})
    for row in requests:
        if row['mono'] > after and 'F' in row['markers_any']:
            evidence.append({'dt': round(row['mono'] - after, 3), 'what': 'model request holds its text', 'path': row['path']})
    for row in transcript:
        later = row['n'] > ref['n'] if 'n' in ref else row['mono'] > after
        if later and mentions(row['line'], uuid_, marker):
            item = {'dt': round(row['mono'] - after, 3), 'what': 'transcript row naming it', 'n': row['n'], 'line': describe(row['line'])}
            if not carries(row['line'], uuid_, marker):
                other.append(item)
            elif 'n' not in ref and row['mono'] - after <= NEAR:
                near.append(item)
            else:
                evidence.append(item)
    for row in hooks:
        if row['mono'] > after and row.get('phase') == 'start' and marker in (row.get('prompt') or ''):
            evidence.append({'dt': round(row['mono'] - after, 3), 'what': 'hook call for its prompt'})
    evidence.sort(key=lambda r: r['dt'])
    rewritten = [{'dt': round(mono - after, 3), 'uuid': frame.get('uuid')} for mono, frame in stdin
                 if mono > after and frame.get('type') == 'user' and mentions(frame, uuid_, marker)]
    return {'sign_seen': sign_seen, 'reference': ref['kind'], 'ran_later': bool(evidence), 'evidence': evidence, 'settled': settled, 'near_ref': near,
            'other_rows': other, 'written_again_after_ref': rewritten}


NEAR = 0.3


def carries(line, uuid_, marker):
    """Whether a transcript row carries the frame as input: its own user row (its uuid, or its text
    in the message), a queued_command attachment of it, or an enqueue of it."""
    kind = line.get('type')
    if kind == 'user':
        return line.get('uuid') == uuid_ or marker in json.dumps((line.get('message') or {}).get('content'))
    if kind == 'attachment':
        attachment = line.get('attachment') or {}
        return attachment.get('type') == 'queued_command' and (attachment.get('source_uuid') == uuid_ or marker in json.dumps(attachment))
    return kind == 'queue-operation' and line.get('operation') == 'enqueue' and mentions(line, uuid_, marker)


def reference(case, stdout, uuid_):
    """Where a case's sign did not come: for an a-case, the answer to its interrupt; for a b-case,
    the frame's first final state."""
    for mono, line in stdout:
        if case.startswith('a') and line.get('type') == 'control_response' and 'interrupt' in str(line.get('response', {}).get('request_id')):
            return {'kind': 'no sign; reference: the interrupt answer', 'mono': mono, 'line': describe(line)}
        if case.startswith('b') and line.get('type') == 'command_lifecycle' and line.get('command_uuid') == uuid_ and line.get('state') in FINAL:
            return {'kind': 'no sign; reference: its first final state', 'mono': mono, 'line': describe(line)}
    return None


def marks():
    tag = uuid.uuid4().hex[:8]
    return {name: 'RQ%s_%s' % (name, tag) for name in ('W', 'A', 'F', 'S', 'N1', 'N2')}

