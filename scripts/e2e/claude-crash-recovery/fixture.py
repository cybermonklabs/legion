#!/usr/bin/env python3
"""The rows of scripts/e2e/claude-crash-recovery.sh: the bridge's own Run (its package's test
binary, built with crashfixture_test.go.txt's seams), the pinned native Claude Code under it, a local
Messages provider, SIGKILL of the bridge, a restore of the journal's last committed image and of the
native transcript, and a restart. The observer only records and judges what the bridge and Claude
Code did; it decides no recovery itself. scripts/e2e/docs/claude-crash-recovery.md says what each
row and control claims."""
import argparse
import base64
import ctypes
import fcntl
import hashlib
import http.server
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import traceback
import urllib.request
import uuid

LIBC = ctypes.CDLL(None, use_errno=True)
LIBC.tee.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_size_t, ctypes.c_uint]
LIBC.tee.restype = ctypes.c_ssize_t
LOCK = threading.RLock()
SECOND_BLOCK = 'CF_SECOND_BLOCK\n\u2603'
NON_TAKES = ('refused', 'undecided', 'owed')
# The bridge's records of what Claude Code did with a frame, written from its stdout. Any of them
# naming the target in the committed image means the cut did not lose the turn's rows.
EVIDENCE = ('take', 'output', 'failed_write', 'observed_row')
# A marked Send's take whose row no sync of the transcript covers yet is answered so, and its
# settled line follows once a sync covers it.
TAKE_UNRECORDED = 'take_unrecorded'


def pins():
    """The approved natives, by SHA-256, as fetch-claude.py pins them."""
    spec = importlib.util.spec_from_file_location('fetch_claude', Path(__file__).with_name('fetch-claude.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return {pin: version for version, pin in module.PINS.items()}


def require(condition, reason):
    if not condition:
        raise AssertionError(reason)


class SetupError(Exception):
    """A cut the fixture did not reach. It is no outcome of the bridge's, so a control's oracle
    never takes it for a broken claim."""


def setup(condition, reason):
    if not condition:
        raise SetupError(reason)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def dump(path, value):
    path.write_text(json.dumps(value, indent=2) + '\n')


def records(path):
    if not path.is_file():
        return []
    result = []
    for raw in path.read_bytes().splitlines(keepends=True):
        if not raw.endswith(b'\n'):
            continue
        try:
            result.append(json.loads(raw))
        except ValueError:
            pass
    return result


def lines_dropping(data, drop):
    return b''.join(line + b'\n' for line in data.splitlines() if not drop(json.loads(line)))


def lines_without(data, kind):
    return lines_dropping(data, lambda r: r['kind'] == kind)


def model_answers(rows, after):
    """The response records of model answers after seq after: what recovery reads as a model
    response that reached Claude Code. An auxiliary answer (a token count, the model list) carries
    no model output."""
    return [r for r in rows if r.get('kind') == 'response' and not r.get('auxiliary') and r['seq'] > after]


def taken(answer):
    """A take answer to a marked person's Send: taken, or take_unrecorded while no sync of the
    transcript covers its row."""
    return answer.get('ok') is True or answer.get('code') == TAKE_UNRECORDED


def manifest(root):
    return [dict(path=str(p.relative_to(root)), size=p.stat().st_size, sha256=sha(p.read_bytes()))
            for p in sorted(root.rglob('*')) if p.is_file()]


def identity(pid):
    try:
        stat = Path(f'/proc/{pid}/stat').read_text()
    except (FileNotFoundError, ProcessLookupError):
        return None
    fields = stat.rsplit(')', 1)[1].split()
    found = dict(pid=pid, start=fields[19], state=fields[0], pgrp=fields[2], boot=Path('/proc/sys/kernel/random/boot_id').read_text().strip())
    # A zombie keeps its stat but has no exe or cmdline.
    try:
        found.update(exe=os.readlink(f'/proc/{pid}/exe'),
                     argv=Path(f'/proc/{pid}/cmdline').read_bytes().decode().split('\0')[:-1])
    except OSError:
        found.update(exe=None, argv=None)
    return found


def same_process(old):
    now = identity(old['pid'])
    return now is not None and all(now[k] == old[k] for k in ('pid', 'start', 'boot'))


def peek_pipe(path):
    """The bytes waiting in the pipe at path, copied with tee(2), which leaves them there, and the
    count FIONREAD gives before and after the copy."""
    source = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
    read, write = os.pipe2(os.O_CLOEXEC | os.O_NONBLOCK)
    try:
        before = struct.unpack('I', fcntl.ioctl(source, 0x541B, struct.pack('I', 0)))[0]
        copied = LIBC.tee(source, write, before, 2) if before else 0
        if copied < 0:
            number = ctypes.get_errno()
            raise OSError(number, os.strerror(number))
        data = bytearray()
        while len(data) < copied:
            data.extend(os.read(read, copied - len(data)))
        after = struct.unpack('I', fcntl.ioctl(source, 0x541B, struct.pack('I', 0)))[0]
        return bytes(data), before, after
    finally:
        os.close(source)
        os.close(read)
        os.close(write)


def wait_for(predicate, label, seconds=45):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        result = predicate()
        if result:
            return result
        time.sleep(0.025)
    raise TimeoutError(label)


def user_texts(body):
    texts = []
    for message in body.get('messages', []):
        if message.get('role') != 'user':
            continue
        content = message.get('content')
        if isinstance(content, str):
            texts.append(content)
        else:
            texts += [b.get('text') for b in content if b.get('type') == 'text']
    return texts


class Wire:
    """One inbox connection, as the plugin opens one: a first line, then newline-delimited JSON."""

    def __init__(self, path, first):
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.settimeout(55)
        self.sock.connect(str(path))
        self.file = self.sock.makefile('rb')
        self.send(first)

    def send(self, value):
        self.sock.sendall(json.dumps(value).encode() + b'\n')

    def read(self, timeout=55):
        self.sock.settimeout(timeout)
        raw = self.file.readline()
        require(raw, 'inbox closed without an answer')
        return json.loads(raw)

    def close(self):
        self.file.close()
        self.sock.close()


class Provider(http.server.BaseHTTPRequestHandler):
    """A deterministic Messages API. Each answer is chosen by the case's switches; a gate holds
    every model answer until the case releases it."""
    protocol_version = 'HTTP/1.1'

    def log_message(self, *args):
        pass

    def do_GET(self):
        self.reply(b'{"data":[]}', 'application/json')

    def reply(self, body, content_type):
        self.send_response(200)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        self.wfile.flush()

    def do_POST(self):
        c = self.server.case
        raw = self.rfile.read(int(self.headers.get('content-length', 0)))
        body = json.loads(raw or '{}')
        if 'count_tokens' in self.path:
            self.reply(b'{"input_tokens":100}', 'application/json')
            return
        with LOCK:
            number = len(c.requests) + 1
            item = dict(number=number, generation=c.gen, path=self.path, body=body,
                        request_b64=base64.b64encode(raw).decode(), request_sha256=sha(raw))
            c.requests.append(item)
            c.event('provider_request', **item)
        messages = body.get('messages', [])
        content = messages[-1].get('content', '') if messages else ''
        last = json.dumps(content)
        tool_result = isinstance(content, list) and any(b.get('type') == 'tool_result' for b in content)
        gate = c.response_gate
        if gate is not None:
            c.event('provider_waiting', number=number)
            if not gate.wait(90):
                c.event('provider_wait_expired', number=number)
                return
        # Only the native's main loop sends its tool list; a side request (a title, a summary) gets
        # text, so it can neither run an effect nor take the fold turn's tool call.
        main = bool(body.get('tools'))
        with LOCK:
            fold = c.fold_tool and main
            if fold:
                c.fold_tool = False
            held_turn = c.bg_hold and main and not fold and not tool_result
            if held_turn:
                c.bg_hold = False
        if tool_result and c.hold_tool_result and not fold:
            c.event('tool_result_waiting', number=number)
            c.tool_gate.wait(90)
        blocks = [{'type': 'text', 'text': 'CRASH_FIXTURE_ACK'}]
        reason = 'end_turn'
        kind = 'text'
        if main and c.background and 'CF_START_BG' in last and not tool_result:
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': 'sleep 3; printf CF_BG_DONE',
                                 'description': 'Trigger a native self-started background turn',
                                 'run_in_background': True}}]
            reason, kind = 'tool_use', 'background'
        elif fold:
            # The first answer of the native's own background turn keeps that turn in a tool call,
            # so a frame written meanwhile can only be folded into it.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': 'sleep 1; printf CF_FOLD_STEP',
                                 'description': 'Keep self-started turn open for native queued_command fold'}}]
            reason, kind = 'tool_use', 'fold_tool'
        elif held_turn:
            # A long tool call keeps the native's own background turn running, so a frame it read
            # meanwhile stays queued, neither folded nor started, until the kill. Claude Code 2.1.310
            # and 2.1.311 refuse a Bash `sleep 30` followed by another command, so the wait is Python's.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': "python3 -c 'import time; time.sleep(30)'; printf CF_BG_STEP",
                                 'description': 'Keep the self-started background turn in a tool call'}}]
            reason, kind = 'tool_use', 'background_hold'
        elif main and c.tool and c.token in last and not tool_result:
            command = "printf '%s\\n' " + shlex.quote(c.token) + ' >> ' + shlex.quote(str(c.d / 'effects'))
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': command, 'description': 'Append the crash fixture effect witness'}}]
            reason, kind = 'tool_use', 'effect'
        mid = 'msg_fixture_' + str(number)
        model = body.get('model', 'claude-sonnet-4-5')
        start = dict(id=mid, type='message', role='assistant', model=model, content=[],
                     stop_reason=None, stop_sequence=None, usage=dict(input_tokens=100, output_tokens=0))
        events = [('message_start', dict(type='message_start', message=start))]
        for i, block in enumerate(blocks):
            beginning = dict(type='text', text='') if block['type'] == 'text' else dict(block, input={})
            delta = dict(type='text_delta', text=block['text']) if block['type'] == 'text' else dict(type='input_json_delta', partial_json=json.dumps(block['input']))
            events += [('content_block_start', dict(type='content_block_start', index=i, content_block=beginning)),
                       ('content_block_delta', dict(type='content_block_delta', index=i, delta=delta)),
                       ('content_block_stop', dict(type='content_block_stop', index=i))]
        events += [('message_delta', dict(type='message_delta', delta=dict(stop_reason=reason, stop_sequence=None), usage=dict(output_tokens=10))),
                   ('message_stop', dict(type='message_stop'))]
        answer = b''.join(('event: ' + event + '\ndata: ' + json.dumps(value) + '\n\n').encode() for event, value in events)
        if not body.get('stream'):
            answer = json.dumps(dict(start, content=blocks, stop_reason=reason)).encode()
        with LOCK:
            c.responses.append(dict(number=number, generation=c.gen, kind=kind, message_id=mid))
        c.event('provider_response_begin', number=number, bytes=len(answer), sha256=sha(answer),
                response_b64=base64.b64encode(answer).decode(), response_kind=kind, message_id=mid)
        try:
            self.reply(answer, 'text/event-stream' if body.get('stream') else 'application/json')
            c.event('provider_response_sent', number=number)
        except (BrokenPipeError, ConnectionResetError):
            c.event('provider_response_disconnected', number=number)


class Case:
    """One row on one native: its session, its provider, its bridge generations and its evidence
    directory."""

    def __init__(self, args, name):
        self.args = args
        self.d = args.out / name
        self.d.mkdir()
        self.sid, self.uuid, self.message = (str(uuid.uuid4()) for _ in range(3))
        self.token = 'CF_' + self.uuid.replace('-', '')
        self.frame = dict(id='delivery-' + self.uuid, uuid=self.uuid, message=self.message,
                          content=self.token, take_receipts=True)
        self.config = self.d / 'config'
        self.config.mkdir()
        for n in ('home', 'cwd'):
            (self.d / n).mkdir()
        dump(self.d / 'mcp.json', {'mcpServers': {}})
        self.tmp = Path(tempfile.mkdtemp(prefix='cf-', dir=os.environ['TMPDIR']))
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider)
        self.server.daemon_threads = True
        self.server.case = self
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.requests = []
        self.responses = []
        self.gen = -1
        self.p = None
        self.native = None
        self.response_gate = None
        self.tool_gate = threading.Event()
        self.hold_tool_result = False
        self.tool = False
        self.background = False
        self.fold_tool = False
        self.bg_hold = False
        self.last_answer = None
        self.wires = []
        self.result = dict(name=name, native=args.version, source=args.head, sid=self.sid, attempt=self.uuid,
                           delivery=self.frame['id'], generations=[], controls=[], facts={})

    def event(self, event, **fields):
        record = dict(event=event, generation=self.gen, mono_ns=time.monotonic_ns(), wall_ns=time.time_ns())
        record.update(fields)
        with LOCK:
            with (self.d / 'timeline.jsonl').open('a') as file:
                file.write(json.dumps(record) + '\n')
                file.flush()
                os.fsync(file.fileno())

    def fact(self, **fields):
        self.result['facts'].update(fields)
        self.event('fact', **fields)

    def stderr(self, generation=None):
        path = self.d / f'g{self.gen if generation is None else generation}.stderr'
        return path.read_text(errors='replace') if path.exists() else ''

    def start(self, seed=False, mutant=False):
        if self.native is not None:
            require(not same_process(self.native), 'an earlier native process still lives at the replacement start')
        self.gen += 1
        self.g = self.tmp / ('g' + str(self.gen))
        self.g.mkdir()
        self.inboxtmp = self.g / 't'
        self.inboxtmp.mkdir()
        args = [str(self.args.native), '-p', '--input-format', 'stream-json', '--output-format', 'stream-json',
                '--verbose', '--replay-user-messages', '--thinking-display', 'summarized',
                '--permission-mode', 'bypassPermissions', '--strict-mcp-config', '--mcp-config', str(self.d / 'mcp.json'),
                '--model', 'claude-sonnet-4-5', '--session-id' if seed else '--resume', self.sid]
        env = dict(PATH=os.environ['PATH'], SHELL='/bin/bash', TERM='dumb', HOME=str(self.d / 'home'),
                   TMPDIR=str(self.inboxtmp), CLAUDE_CONFIG_DIR=str(self.config), CF_ROLE='bridge', CF_DIR=str(self.g),
                   CF_ARGV=json.dumps(args), CLAUDE_CODE_DISABLE_CRON='1', CLAUDE_CODE_RESUME_INTERRUPTED_TURN='0',
                   CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1', ANTHROPIC_API_KEY='DUMMY_LOCAL_ONLY',
                   ANTHROPIC_BASE_URL=f'http://127.0.0.1:{self.server.server_address[1]}',
                   LEGION_ROLE='implementer', LEGION_ISSUE='CRASH-FIXTURE')
        binary = self.args.mutant if mutant else self.args.bridge
        self.outfile = (self.d / f'g{self.gen}.stdout').open('wb')
        self.errfile = (self.d / f'g{self.gen}.stderr').open('wb')
        self.p = subprocess.Popen([str(binary), '-test.run=^TestCrashFixtureBridge$', '-test.timeout=10m'],
                                  env=env, cwd=self.d / 'cwd', stdin=subprocess.PIPE,
                                  stdout=self.outfile, stderr=self.errfile, start_new_session=True)
        bridge = identity(self.p.pid)
        self.event('bridge_spawned', identity=bridge, argv=args, env=env, mutant=mutant,
                   binary_sha256=self.args.mutant_sha256 if mutant else self.args.bridge_sha256)
        wait_for(lambda: (self.g / 'control.sock').exists(), 'helper control socket')
        self.inbox = wait_for(lambda: next(self.inboxtmp.glob('legion-claude-*/inbox.sock'), None), 'bridge inbox socket')

        def native():
            found = re.search(r'\(pid (\d+)\) for session', self.stderr())
            return identity(int(found.group(1))) if found else None
        self.native = wait_for(native, 'direct native process identity')
        capture = re.search(r'capture ([0-9a-f]{32}) forwards', self.stderr())
        self.result['generations'].append(dict(generation=self.gen, mutant=mutant, bridge=bridge, native=self.native,
                                               capture_id=capture and capture.group(1)))
        self.event('native_identity', identity=self.native, capture_id=capture and capture.group(1))
        require(self.native['exe'] and Path(self.native['exe']).samefile(self.args.native), 'bridge child is not the pinned native ELF')
        require(capture, 'the bridge capture did not start: ' + ' | '.join(
            l for l in self.stderr().splitlines() if 'model directly' in l or 'replays a hand-over' in l))
        if seed:
            wait_for(lambda: 'seeded session' in self.stderr(), 'native seed')
        return self

    @property
    def journal(self):
        return self.config / 'legion-bridge' / (self.sid + '.jsonl')

    def control(self, op):
        wire = Wire(self.g / 'control.sock', dict(op=op))
        try:
            answer = wire.read()
        finally:
            wire.close()
        require(answer.get('ok'), 'fault control failed: ' + repr(answer))
        return answer

    def unread_stdout(self):
        """The complete lines in the native's stdout pipe while the bridge's reader is held, or
        None until the reader waits before its syscall."""
        wire = Wire(self.g / 'control.sock', dict(op='snapshot_pipe'))
        try:
            answer = wire.read()
        finally:
            wire.close()
        if not answer.get('ok'):
            return None
        data = base64.b64decode(answer.get('data', ''))
        return [json.loads(line) for line in data.splitlines(keepends=True) if line.endswith(b'}\n')]

    def send(self, frame=None):
        frame = self.frame if frame is None else frame
        self.event('inbox_delivery', frame=frame)
        wire = Wire(self.inbox, frame)
        self.wires.append(wire)
        return wire

    def answer(self, wire, timeout=55):
        answer = wire.read(timeout)
        self.event('inbox_answer', answer=answer)
        return answer

    def idle(self):
        wire = Wire(self.inbox, dict(kind='turns', id='fixture-turns'))
        try:
            return not wire.read().get('running')
        finally:
            wire.close()

    def snapshots(self, label):
        dest = self.d / label
        dest.mkdir()
        source = self.config / 'projects'
        if source.exists():
            shutil.copytree(source, dest / 'projects')
        self.event('transcript_snapshot', label=label, files=manifest(dest))
        return dest

    def restore_projects(self, snapshot):
        source = snapshot / 'projects'
        dest = self.config / 'projects'
        if dest.exists():
            shutil.rmtree(dest)
        if source.exists():
            shutil.copytree(source, dest)
        self.event('transcript_restore', source=str(snapshot), files=manifest(snapshot))

    def native_rows(self, root=None):
        root = self.config if root is None else root
        return [(p, row) for p in sorted((root / 'projects').rglob(self.sid + '.jsonl')) if p.is_file()
                for row in records(p)]

    def own_rows(self, root=None):
        return [row for _, row in self.native_rows(root) if row.get('type') == 'user' and row.get('uuid') == self.uuid]

    def own(self, root=None):
        return bool(self.own_rows(root))

    def commits(self, generation=None):
        g = self.gen if generation is None else generation
        path = (self.g / 'seams.jsonl') if (g == self.gen and self.p is not None) else (self.d / f'g{g}.seams' / 'seams.jsonl')
        return [event for event in records(path) if event.get('event') == 'sync_committed' and event.get('phase') == 'append']

    def committed(self, kind, generation=None, **fields):
        """(index of the committing sync, record) of each committed record of kind with fields."""
        return [(i, record) for i, event in enumerate(self.commits(generation)) for record in event.get('added') or []
                if record.get('kind') == kind and all(record.get(k) == v for k, v in fields.items())]

    def appended_handovers(self, generation=None):
        return [record for _, record in self.committed('handover', generation, uuid=self.uuid)]

    def restart_lines(self):
        return [l for l in self.stderr().splitlines() if 'the restart' in l and self.uuid in l and 'decides nothing yet' not in l]

    def fold_of(self, root=None):
        for path, row in self.native_rows(root):
            att = row.get('attachment') or {}
            if row.get('type') == 'attachment' and att.get('type') == 'queued_command' and att.get('source_uuid') == self.uuid:
                return dict(path=str(path), row=row)
            if row.get('type') == 'user' and self.uuid in (row.get('mergedSendUuids') or []):
                return dict(path=str(path), row=row)
        return None

    def effects(self):
        path = self.d / 'effects'
        return path.read_text().splitlines().count(self.token) if path.exists() else 0

    def crash(self, together=False):
        native = identity(self.native['pid'])
        self.event('bridge_sigkill', identity=identity(self.p.pid), native=native, together=together)
        if together:
            # The native runs in the bridge's process group (start_new_session), so one kill(2)
            # reaches both before either can act on the other's death.
            os.killpg(self.p.pid, signal.SIGKILL)
            self.event('group_sigkill', pgid=self.p.pid, native_in_group=bool(native) and native['pgrp'] == str(self.p.pid))
        else:
            self.p.kill()
        self.p.wait(timeout=10)
        self.event('bridge_reaped', returncode=self.p.returncode)
        now = identity(self.native['pid'])
        if now and now['start'] == self.native['start'] and now['state'] != 'Z':
            os.kill(self.native['pid'], signal.SIGKILL)
            self.event('native_sigkill', identity=self.native)

        def reaped():
            try:
                pid, status = os.waitpid(self.native['pid'], os.WNOHANG)
                if pid:
                    self.event('native_reaped', pid=pid, status=status)
            except ChildProcessError:
                pass
            return not same_process(self.native)
        wait_for(reaped, 'old native PID/start must be gone before replacement', 15)
        self.event('old_native_gone', old=self.native, current=identity(self.native['pid']))
        self.outfile.close()
        self.errfile.close()
        for wire in self.wires:
            wire.close()
        self.wires.clear()
        self.p = None
        generation = self.result['generations'][-1]
        generation['restart_log'] = [l for l in self.stderr().splitlines() if 'the restart' in l]
        generation['native_gone_before_next'] = identity(self.native['pid']) is None or not same_process(self.native)
        info = self.journal.stat()
        image = self.g / f'durable-{info.st_dev}-{info.st_ino}.jsonl'
        require(image.exists(), 'missing committed image for current journal inode')
        durable = image.read_bytes()
        physical = self.journal.read_bytes()
        self.event('journal_restore', image=str(image), before_sha256=sha(physical), before_bytes=len(physical),
                   after_sha256=sha(durable), bytes=len(durable))
        generation['journal_restore'] = dict(physical_sha256=sha(physical), physical_bytes=len(physical),
                                             durable_sha256=sha(durable), durable_bytes=len(durable))
        self.journal.write_bytes(durable)
        shutil.copytree(self.g, self.d / f'g{self.gen}.seams',
                        ignore=lambda _, names: [n for n in names if n.endswith('.sock')])
        return durable

    def prepare(self):
        self.start(seed=True)
        prime = dict(id='prime', uuid=str(uuid.uuid4()), content='CRASH_FIXTURE_BASELINE')
        require(self.answer(self.send(prime)).get('ok'), 'native baseline not taken')
        wait_for(self.idle, 'baseline turn end')
        self.baseline = self.snapshots('baseline')

    def assert_pending(self):
        answer = self.answer(self.send())
        self.last_answer = answer
        require(answer.get('code') == 'undecided' and not answer.get('ok'),
                'absent context must remain undecided; actual inbox answer ' + repr(answer))
        require(len(self.appended_handovers()) == 0, 'replacement handed absent-context frame over again')
        require(not self.own(), 'replacement fabricated an own native row')
        require(any(r.get('kind') == 'undecided' and r.get('uuid') == self.uuid for r in records(self.journal)),
                'no durable undecided mark')
        decided = [r for r in records(self.journal) if r.get('kind') == 'decided' and r.get('uuid') == self.uuid]
        require(not decided, 'absent native context was decided: ' + json.dumps(decided))
        return answer

    def acks(self):
        return len(self.committed('ack', uuid=self.uuid, of='settled'))

    def quiet_receipts(self, label):
        """A new receipts connection gets no line: every settled line of the attempt the journal
        owes is acknowledged."""
        other = Wire(self.inbox, dict(kind='receipts', id=label))
        try:
            wait_for(lambda: f'receipts connection {label} opened' in self.stderr(), 'receipts connection registered')
            try:
                unexpected = other.read(0.5)
            except socket.timeout:
                unexpected = None
            require(unexpected is None, 'acked ownership receipt was emitted again: ' + repr(unexpected))
        finally:
            other.close()

    def settled_line(self, label):
        """Reads the attempt's settled line on a receipts connection of its own, acknowledges it as
        the plugin does, and waits for the ack to be durable."""
        before = self.acks()
        wire = Wire(self.inbox, dict(kind='receipts', id=label))
        try:
            line = wire.read()
            self.event('receipt', line=line)
            require(line == dict(kind='settled', id=self.frame['id'], uuid=self.uuid), 'wrong exact ownership receipt: ' + repr(line))
            wire.send(dict(kind='ack', id=self.frame['id'], uuid=self.uuid, of='settled'))
            wait_for(lambda: self.acks() > before, 'durable receipt ack')
        finally:
            wire.close()
        return line

    def settle_once(self):
        """The claim of a restart that takes the attempt from a row the restored transcript holds:
        one settled line of the exact attempt, a redelivery answered taken, and once its ack is
        durable no line again, no hand-over and no turn. The take rests on the row; whether a sync
        of the transcript covered that row is the restart's later decided record, row_found, which
        the settled line waits for."""
        before = self.acks()
        wire = Wire(self.inbox, dict(kind='receipts', id='fixture-receipts'))
        try:
            line = wire.read()
            self.event('receipt', line=line)
            require(line == dict(kind='settled', id=self.frame['id'], uuid=self.uuid), 'wrong exact ownership receipt: ' + repr(line))
            answer = self.answer(self.send())
            require(taken(answer), 'authentic restored context did not settle exact attempt: ' + repr(answer))
            wire.send(dict(kind='ack', id=self.frame['id'], uuid=self.uuid, of='settled'))
            wait_for(lambda: self.acks() > before, 'durable receipt ack')
            self.quiet_receipts('after-ack')
            require(self.idle(), 'reconciliation unexpectedly started a native turn')
        finally:
            wire.close()
        require(len(self.appended_handovers()) == 0, 'reconciliation rewrote a native frame')
        takes = [r for _, r in self.committed('take', uuid=self.uuid)]
        require(takes and takes[-1].get('evidence') == 'row', 'no durable take from the row: ' + json.dumps(takes))
        synced = [r for _, r in self.committed('decided', uuid=self.uuid, outcome='taken', row_found=True)]
        require(synced, 'no durable decision that a sync covers the row the take rests on')
        return dict(receipt=line, redelivery=answer, take=takes[-1], row_synced=synced[-1])

    def close(self):
        if self.p is not None:
            try:
                self.crash()
            except Exception:
                if self.p is not None:
                    self.p.kill()
                    self.p.wait(timeout=10)
        if self.response_gate is not None:
            self.response_gate.set()
        self.tool_gate.set()
        self.server.shutdown()
        shutil.rmtree(self.tmp)


def names_target(c, record):
    return record.get('uuid') == c.uuid or any(a.get('uuid') == c.uuid for a in record.get('handovers') or [])


def coverage_preconditions(c, durable, response=True):
    """Checks the committed image at a cut: the handover names the exact native, the capture's
    start comes before it, model answers follow it or not as the row needs, and no record of what
    Claude Code did with the frame survived."""
    rows = [json.loads(line) for line in durable.splitlines()]
    h = next(r for r in rows if r.get('kind') == 'handover' and r.get('uuid') == c.uuid)
    require(h.get('claude_pid') == c.native['pid'] and h.get('claude_start') == c.native['boot'] + ':' + c.native['start'],
            'handover did not name exact native PID/start')
    starts = [r for r in rows if r.get('kind') == 'capture_start' and r.get('capture_id') == h.get('capture_id') and r['seq'] < h['seq']]
    require(starts, 'handover lacks positive capture-start witness')
    responses = model_answers(rows, h['seq'])
    auxiliary = [r for r in rows if r.get('kind') == 'response' and r.get('auxiliary') and r['seq'] > h['seq']]
    require(bool(responses) == response, 'producer-response coverage precondition not met')
    evidence = [r for r in rows if r.get('kind') in EVIDENCE and names_target(c, r)]
    require(not evidence, 'durable journal already holds evidence of the target: ' + json.dumps(evidence))
    c.event('coverage_preconditions', handover_seq=h['seq'], capture_id=h.get('capture_id'), capture_start_seq=starts[0]['seq'],
            response_seqs=[r['seq'] for r in responses], tool_use=any(r.get('tool_use') for r in responses))
    c.fact(handover=dict(seq=h['seq'], claude_pid=h['claude_pid'], claude_start=h['claude_start'], capture_id=h.get('capture_id'),
                         line_sha256=sha(base64.b64decode(h['line'])), line_bytes=len(base64.b64decode(h['line']))),
           capture_start=dict(seq=starts[0]['seq'], claude_version=starts[0].get('claude_version'), reason=starts[0].get('reason')),
           responses_after_handover=len(responses), auxiliary_after_handover=len(auxiliary),
           response_tool_use_after_handover=any(r.get('tool_use') for r in responses))
    return h


def refuted(c, control, rule, claim, oracle, observe=dict):
    """Runs a row's claim under a control and requires it to fail with an AssertionError: the
    bridge's outcome, never a cut the fixture did not reach."""
    try:
        oracle()
    except AssertionError as error:
        row = dict(control=control, broken_rule=rule, claimed_outcome=claim, oracle_failure=str(error), **observe())
        c.result['controls'].append(row)
        c.event('negative_control_killed', **row)
        return row
    raise AssertionError(f'control {control} left the claimed outcome standing')


def unread(c):
    """unread-own: Claude Code's whole turn waits unread in the bridge's stdout pipe at SIGKILL."""
    c.prepare()
    c.response_gate = threading.Event()
    # The reader is held before the frame is handed over, so the bridge consumes neither the
    # echo nor the assistant/result lines before SIGKILL.
    c.control('arm_pipe')
    c.send()
    wait_for(lambda: any(c.token in json.dumps(r['body']) for r in c.requests), 'native target model request')
    c.response_gate.set()
    wait_for(lambda: any(r.get('event') == 'pipe_before_syscall' for r in records(c.g / 'seams.jsonl')), 'reader held before syscall')
    seen = {}

    def complete():
        result = c.control('snapshot_pipe')
        data = base64.b64decode(result.get('data', ''))
        rows = [json.loads(line) for line in data.splitlines(keepends=True) if line.endswith(b'}\n')]
        if any(r.get('type') == 'assistant' for r in rows) and any(r.get('type') == 'result' for r in rows):
            require(result['queued'] == result['queued_after'] == len(data), 'peek consumed native pipe bytes')
            seen.update(data=data, rows=rows, pipe=result)
            return True
        return False
    wait_for(complete, 'complete native assistant/result lines in unread kernel pipe')
    data = seen['data']
    (c.d / 'unread-native-pipe.bin').write_bytes(data)
    types = [r.get('type') for r in seen['rows']]
    message_ids = sorted({r['message']['id'] for r in seen['rows'] if r.get('type') == 'assistant'})
    echoes = [r for r in seen['rows'] if r.get('type') == 'user' and r.get('uuid') == c.uuid]
    results = [r for r in seen['rows'] if r.get('type') == 'result' and c.uuid in (r.get('user_message_uuids') or [])]
    require(echoes and results, 'the unread pipe lacks the echo or the result of the attempt')
    c.event('complete_native_lines_unread', sha256=sha(data), bytes=len(data), types=types, message_ids=message_ids)
    durable = c.crash()
    coverage_preconditions(c, durable)
    shim = (c.d / 'g0.stdout').read_bytes()
    require(not any(m.encode() in shim for m in message_ids), 'the bridge forwarded the unread assistant line to the shim')
    c.fact(unread_pipe=dict(bytes=len(data), sha256=sha(data), types=types, message_ids=message_ids,
                            queued_before=seen['pipe']['queued'], queued_after=seen['pipe']['queued_after'],
                            echo_of_attempt=len(echoes), result_naming_attempt=len(results)),
           unread_message_ids_absent_from_shim=True)
    authentic = c.snapshots('authentic-own')
    require(c.own(authentic), 'authentic native transcript has no own row')
    c.restore_projects(c.baseline)
    c.start()
    pending = c.assert_pending()
    c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = c.settle_once()
    c.crash()
    c.start()
    # The acknowledged settled line is not owed again; a redelivery is answered from the journal's
    # take, and its own settled line follows, since the client that sends it again may not be the
    # one that acknowledged the first.
    c.quiet_receipts('after-restart')
    again = c.answer(c.send())
    require(taken(again), 'acked exact ownership did not survive restart: ' + repr(again))
    resettled = c.settled_line('after-restart-receipts')
    require(len(c.appended_handovers()) == 0, 'acked ownership replayed after another restart')
    require(c.idle(), 'the restart after the take started a native turn')
    c.quiet_receipts('after-restart-ack')
    c.fact(absent_context_answer=pending, settled=settled, after_restart_answer=again, after_restart_receipt=resettled)


def unsynced(c):
    """unsynced-effect: a tool effect runs once, the journal cannot write the take, output and
    failed-write records, and the kill comes while their sync is in flight; the restore keeps the
    capture's response records and loses the rest."""
    c.prepare()
    c.tool = True
    c.hold_tool_result = True
    c.control('fail_evidence')
    first = c.send()
    wait_for(lambda: c.effects() == 1, 'native Bash effect survives outside transcript')
    wait_for(lambda: any(r.get('event') == 'sync_failed' and any(x.get('kind') == 'output' for x in r.get('added') or [])
                         for r in records(c.g / 'seams.jsonl')), 'output record read and failed its Sync')
    try:
        live_answer = c.answer(first, timeout=5)
    except socket.timeout:
        live_answer = None
    setup(live_answer and live_answer.get('code') == TAKE_UNRECORDED,
          'the live delivery was not answered take_unrecorded while its take could not be written: ' + repr(live_answer))
    c.control('hold_evidence')
    held = wait_for(lambda: next((r for r in records(c.g / 'seams.jsonl') if r.get('event') == 'sync_held'
                                  and any(x.get('kind') == 'output' for x in r.get('added') or [])
                                  and any(x.get('kind') == 'failed_write' for x in r.get('added') or [])), None),
                    'unsynced output and failed_write physically written while Sync held')
    physical = c.journal.read_bytes()
    (c.d / 'uncommitted-at-kill.jsonl').write_bytes(physical)
    durable = c.crash()
    h = coverage_preconditions(c, durable)
    require(any(r.get('kind') == 'output' for r in records(c.d / 'uncommitted-at-kill.jsonl')), 'output record was not in the file at SIGKILL')
    restored = records(c.journal)
    require(not any(r['kind'] in EVIDENCE for r in restored if r['seq'] > h['seq']),
            'restore retained an unsynced take, output, failure marker or observed row')
    c.fact(live_answer_before_kill=live_answer, held_kinds=[x.get('kind') for x in held['added']],
           physical_at_kill=dict(bytes=len(physical), sha256=sha(physical)),
           effects_before_restart=c.effects())
    authentic = c.snapshots('authentic-effect-context')
    descendants = [dict(path=str(p), row=row) for p, row in c.native_rows(authentic) if row.get('parentUuid') == c.uuid]
    require(c.own(authentic), 'authentic native transcript has no own row')
    c.event('authentic_descendants_observed', count=len(descendants), rows=descendants)
    c.restore_projects(c.baseline)
    c.start()
    pending = c.assert_pending()
    require(c.effects() == 1, 'producer-covered lost output duplicated the native tool effect')
    obligation = c.crash()

    c.journal.write_bytes(lines_without(durable, 'response'))
    c.restore_projects(c.baseline)
    c.hold_tool_result = False
    c.start()
    wait_for(lambda: c.effects() == 2, 'coverage-removal control must actually duplicate native Bash effect')
    replays = c.appended_handovers()

    def lost_output_safe():
        require(c.effects() == 1, f'native tool effect count is {c.effects()}, not 1')
        c.assert_pending()
    refuted(c, 'remove-producer-responses', "the capture's response records removed from the restored journal",
            'lost-output attempt stays undecided and its native effect runs once', lost_output_safe,
            lambda: dict(effects=c.effects(), replay_handovers=len(replays),
                         replay_line_equal=bool(replays) and replays[0]['line'] == h['line']))
    c.crash()

    c.journal.write_bytes(durable)
    c.restore_projects(c.baseline)
    c.start(mutant=True)
    c.last_answer = None

    def decided_taken():
        return [r for _, r in c.committed('decided', uuid=c.uuid, outcome='taken')]
    refuted(c, 'false-take-absent-context', 'recovery takes an attempt whenever the transcript read succeeds',
            'absent native context leaves the attempt undecided', c.assert_pending,
            lambda: dict(answer=c.last_answer, own_row=c.own(), decided_taken=decided_taken()))
    wait_for(decided_taken, 'the false-take mutant records the attempt decided taken')
    require(c.last_answer is not None and not c.own(), 'the false-take mutant was not answered, or the transcript holds an own row')
    c.result['controls'][-1].update(decided_taken=decided_taken())
    c.crash()

    c.journal.write_bytes(obligation)
    c.restore_projects(authentic)
    before_settle = c.effects()
    c.start()
    settled = c.settle_once()
    require(c.effects() == before_settle, 'authentic reconciliation reran tool effect')
    c.fact(absent_context_answer=pending, effects_after_absent_context=1, settled=settled,
           effects_at_settle=before_settle, authentic_descendant_rows=len(descendants))


def healthy(c):
    """healthy-replay: Claude Code is stopped after the handover, before any model request; the
    restart replays the exact line once, into a transcript that lacks it."""
    c.prepare()
    c.tool = True
    c.frame['blocks'] = [{'type': 'text', 'text': c.token}, {'type': 'text', 'text': SECOND_BLOCK}]
    os.kill(c.native['pid'], signal.SIGSTOP)
    wait_for(lambda: identity(c.native['pid'])['state'] == 'T', 'native stopped before handover')
    require(c.control('probe_pipe')['queued'] == 0, 'native output present before healthy handover')
    requests_before = len(c.requests)
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, 'healthy durable handover')
    line = base64.b64decode(c.appended_handovers()[0]['line'])

    def stdin_written():
        raw, before, after = peek_pipe(f'/proc/{c.native["pid"]}/fd/0')
        if raw != line:
            return False
        require(before == after == len(line), 'stdin peek changed exact handed frame')
        (c.d / 'native-stdin-unread.bin').write_bytes(raw)
        c.event('healthy_stopped_native_stdin', sha256=sha(raw), bytes=len(raw), identity=identity(c.native['pid']),
                output_pipe=c.control('probe_pipe'))
        return True
    wait_for(stdin_written, 'exact recorded frame in stopped actual native stdin')
    require(len(c.requests) == requests_before and not c.own(), 'native processed healthy frame before kill')
    durable = c.crash()
    coverage_preconditions(c, durable, response=False)
    clean = c.snapshots('healthy-cut')
    require(not c.own(clean), 'cut transcript already holds the frame')
    leaf = [r for _, r in c.native_rows(clean) if r.get('uuid') and not r.get('isSidechain')][-1]['uuid']
    c.start()
    answer = c.answer(c.send())
    require(taken(answer), 'capture-covered healthy frame not replayed and taken: ' + repr(answer))
    wait_for(lambda: c.effects() == 1, 'healthy replay executes native tool once')
    wait_for(c.idle, 'healthy replay native turn ends')
    replays = c.appended_handovers()
    require(len(replays) == 1 and base64.b64decode(replays[0]['line']) == line, 'replay changed exact frame bytes or repeated it')
    rows = c.own_rows()
    require(len(rows) == 1, f'resumed actual native transcript holds {len(rows)} own rows, not 1')
    require(rows[0].get('message', {}).get('content') == c.frame['blocks'],
            'native changed replayed blocks or order: ' + json.dumps(rows[0].get('message', {}).get('content')))
    parents = {r['uuid']: r.get('parentUuid') for _, r in c.native_rows() if r.get('uuid')}
    chain, at = [], rows[0].get('parentUuid')
    while at and at not in chain:
        chain.append(at)
        at = parents.get(at)
    require(leaf in chain, 'replay left the authentic resumed parent branch')
    target = [r for r in c.requests if r['generation'] == c.gen and c.token in user_texts(r['body'])]
    require(target, 'actual resumed model request omitted replayed content')
    texts = user_texts(target[0]['body'])
    require(texts.count(c.token) == 1 and texts.count(SECOND_BLOCK) == 1 and texts.index(SECOND_BLOCK) == texts.index(c.token) + 1,
            'first resumed model request changed content/block order or duplicated frame: ' + json.dumps(texts))
    next_frame = dict(id='next', uuid=str(uuid.uuid4()), content='CF_NEXT_REQUEST')
    require(c.answer(c.send(next_frame)).get('ok'), 'next native frame not taken')
    wait_for(c.idle, 'next native model request ends')
    following = [r for r in c.requests if r['generation'] == c.gen and 'CF_NEXT_REQUEST' in user_texts(r['body'])]
    require(following, 'NEXT model request omitted follow-up delivery')
    later = user_texts(following[0]['body'])
    require(later.count(c.token) == 1 and later.count(SECOND_BLOCK) == 1
            and later.index(c.token) < later.index(SECOND_BLOCK) < later.index('CF_NEXT_REQUEST'),
            'NEXT model request did not preserve replayed frame once and in order: ' + json.dumps(later))
    require(c.effects() == 1, 'NEXT model request reran recovered effect')
    c.fact(stopped_stdin=dict(bytes=len(line), sha256=sha(line)), replay_answer=answer,
           replay_line_sha256=sha(base64.b64decode(replays[0]['line'])), own_row_uuid=rows[0]['uuid'],
           own_row_content=rows[0]['message']['content'], own_row_parent=rows[0].get('parentUuid'), cut_leaf=leaf,
           parent_chain=chain,
           first_request=dict(number=target[0]['number'], sha256=target[0]['request_sha256'], user_texts=texts),
           next_request=dict(number=following[0]['number'], sha256=following[0]['request_sha256'], user_texts=later),
           effects_after_replay=c.effects())
    c.snapshots('after-replay')
    c.crash()

    c.journal.write_bytes(lines_without(durable, 'capture_start'))
    c.restore_projects(clean)
    c.start()

    def replay_claim():
        got = c.answer(c.send())
        c.last_answer = got
        require(taken(got), 'healthy frame was not replayed and taken; actual inbox answer ' + repr(got))
        require(len(c.appended_handovers()) == 1, 'no replay handover')
    refuted(c, 'remove-capture-start', "the capture's start record removed from the restored journal",
            'healthy cut is replayed once and taken', replay_claim)
    require(c.last_answer.get('code') == 'undecided', 'witness-less cut was not left undecided: ' + repr(c.last_answer))
    require(len(c.appended_handovers()) == 0 and not c.own() and c.effects() == 1,
            'witness-less cut delivered the frame or reran the effect')
    c.result['controls'][-1].update(answer=c.last_answer, replay_handovers=0, effects=c.effects(), own_row=False,
                                    restart_log=c.restart_lines())


def failed_read(c):
    """native-read-failure: the restored transcript cannot be read; the restart keeps the attempt
    owed and hands nothing over until a read succeeds."""
    c.prepare()
    c.response_gate = threading.Event()
    c.control('arm_pipe')
    c.send()
    wait_for(lambda: any(c.token in json.dumps(r['body']) for r in c.requests), 'native request before response')
    wait_for(c.own, 'authentic native own row before model response')
    durable = c.crash()
    coverage_preconditions(c, durable, response=False)
    authentic = c.snapshots('authentic-before-response')
    poison = c.config / 'projects' / 'unreadable' / (c.sid + '.jsonl')
    poison.mkdir(parents=True)
    c.event('native_read_poison', path=str(poison))
    c.start()
    answer = c.answer(c.send())
    require(answer.get('code') == 'transcript_unread' and not answer.get('ok'),
            'failed native read did not retain obligation: ' + repr(answer))
    wait_for(lambda: any(r.get('kind') == 'owed' and r.get('uuid') == c.uuid for r in records(c.journal)), 'durable owed record')
    require(len(c.appended_handovers()) == 0, 'read failure replayed native frame')
    require(not any(r.get('kind') in ('take', 'decided') and r.get('uuid') == c.uuid for r in records(c.journal)),
            'read failure decided the attempt')
    c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = c.settle_once()
    require(c.effects() == 0, 'read reconciliation created a tool effect')
    c.fact(read_failure_answer=answer, restart_log=c.result['generations'][-2]['restart_log'], settled=settled)


def fold(c):
    """fold-attachment: the frame is folded into Claude Code's own running turn while the bridge's
    reader is held; the restart takes it from the queued_command attachment that names it."""
    c.prepare()
    c.background = True
    bg = dict(id='bg-start', uuid=str(uuid.uuid4()), content='CF_START_BG')
    require(c.answer(c.send(bg)).get('ok'), 'background starter not taken')
    wait_for(c.idle, 'background starter turn end')
    c.background = False
    before_target = c.snapshots('before-target')
    before = len(c.requests)
    c.response_gate = threading.Event()
    c.fold_tool = True
    c.hold_tool_result = True
    c.control('arm_pipe')
    wait_for(lambda: len(c.requests) > before, 'native self-started background completion request')
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, 'target durable handover during self-started native turn')
    c.response_gate.set()
    found = wait_for(c.fold_of, 'authentic native fold attachment or mergedSendUuids row', 30)
    require(not c.own(), 'native wrote an own row instead of folding target into running turn')
    c.event('authentic_native_fold', fold=found)
    durable = c.crash()
    coverage_preconditions(c, durable)
    authentic = c.snapshots('authentic-fold')
    require(c.fold_of(authentic) and not c.own(authentic), 'fold snapshot lost the fold or holds an own row')
    c.restore_projects(before_target)
    c.start()
    pending = c.assert_pending()
    c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = c.settle_once()
    c.fact(fold_row=found['row'], absent_context_answer=pending, settled=settled)


def background_response(c):
    """background-response: a model response of Claude Code's own background turn is released after
    the handover, and the kill comes before Claude Code took the Send; the restart leaves it
    undecided."""
    c.prepare()
    c.background = True
    bg = dict(id='bg-start', uuid=str(uuid.uuid4()), content='CF_START_BG')
    require(c.answer(c.send(bg)).get('ok'), 'background starter not taken')
    wait_for(c.idle, 'background starter turn end')
    c.background = False
    before = len(c.requests)
    c.response_gate = threading.Event()
    c.bg_hold = True
    # As in the fold row, the held reader keeps the bridge from seeing the native's own turn
    # begin, so it hands the Send over while that turn waits for its model.
    c.control('arm_pipe')
    own = wait_for(lambda: next((r for r in c.requests[before:] if r['body'].get('tools')), None),
                   'native self-started background turn request')
    require(c.token not in json.dumps(own['body']), 'background turn request carries the Send')
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, 'durable handover during the background turn')
    handover = c.appended_handovers()[0]
    line = base64.b64decode(handover['line'])
    require(not c.own() and not any(c.token in json.dumps(r['body']) for r in c.requests),
            'native took the Send before the background response')
    c.response_gate.set()
    begin = wait_for(lambda: next((e for e in c.responses if e['number'] == own['number']), None),
                     'provider released the background turn response')
    require(begin['kind'] == 'background_hold', 'background turn got ' + begin['kind'])
    mid = begin['message_id']
    recorded = wait_for(lambda: c.committed('response', message_id=mid), 'durable capture record of the background response')
    require(all(r['seq'] > handover['seq'] and r.get('capture_id') == handover.get('capture_id') for _, r in recorded),
            'background response record precedes the handover or names another capture')

    def forwarded():
        after = model_answers([r for _, r in c.committed('response')], handover['seq'])
        return bool(after) and all(any(x.get('final') for x in after if x['request'] == r['request']) for r in after)
    wait_for(forwarded, 'capture forwarded every model answer it recorded after the handover to its end')

    def read_by_native():
        rows = c.unread_stdout()
        return rows if rows and any(r.get('type') == 'assistant' and r.get('message', {}).get('id') == mid for r in rows) else None
    unread_rows = wait_for(read_by_native, 'native wrote the background response on its stdout')
    (c.d / 'unread-native-stdout.jsonl').write_text(''.join(json.dumps(r) + '\n' for r in unread_rows))
    tool_id = 'toolu_' + str(own['number'])
    require(not any(r.get('type') == 'user' and isinstance(r.get('message', {}).get('content'), list) and
                    any(b.get('tool_use_id') == tool_id for b in r['message']['content']) for r in unread_rows),
            'the background turn left its tool call before the kill')
    require(not any(r.get('type') == 'user' and r.get('uuid') == c.uuid for r in unread_rows), 'native echoed the Send before the kill')
    require(not c.own() and not c.fold_of(), 'native wrote the Send or a fold of it before the kill')
    require(not any(c.token in json.dumps(r['body']) for r in c.requests), 'native sent the Send to its model before the kill')
    stdin, _, _ = peek_pipe(f'/proc/{c.native["pid"]}/fd/0')
    durable = c.crash(together=True)
    h = coverage_preconditions(c, durable)
    kept = [json.loads(l) for l in durable.splitlines()]
    after = model_answers(kept, h['seq'])
    require(all(r.get('capture_id') == h.get('capture_id') for r in after), 'a response after the handover names another capture')
    ids = {}
    for r in after:
        if r.get('message_id'):
            ids.setdefault(r['request'], set()).add(r['message_id'])
    origins = {e['message_id']: e['number'] for e in c.responses}
    bodies = {r['number']: r['body'] for r in c.requests}
    require(all(r['request'] in ids for r in after) and mid in set().union(*ids.values()),
            'a response record after the handover is not tied to its model message')
    require(all(m in origins and c.token not in json.dumps(bodies[origins[m]]) for m in set().union(*ids.values())),
            'a response after the handover answers a request carrying the Send')
    require(not any(r.get('uuid') == c.uuid and r.get('kind') in ('take', 'decided') + NON_TAKES for r in kept),
            'the bridge decided or marked the Send before the kill')
    authentic = c.snapshots('authentic-at-kill')
    require(not c.own(authentic) and not c.fold_of(authentic), 'transcript at the kill holds the Send')
    c.restore_projects(authentic)
    c.start()
    pending = c.assert_pending()
    restart = c.restart_lines()
    require(restart and 'a model response of its capture after its handover' in restart[0],
            'undecided for another reason than the released response: ' + repr(restart))
    c.crash()

    c.journal.write_bytes(lines_dropping(durable, lambda r: r['kind'] == 'response' and r['seq'] > h['seq']))
    c.restore_projects(authentic)
    c.start()
    c.last_answer = None
    refuted(c, 'remove-background-response', "the background turn's released response records removed from the restored journal",
            'a Send killed before its take, after another turn released a response, stays undecided with no replay', c.assert_pending,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    replays = c.appended_handovers()
    require(len(replays) == 1 and replays[0]['line'] == h['line'], 'control did not replay the exact frame once')
    control_restart = c.restart_lines()
    require(control_restart and 'over once more' in control_restart[0], 'control restart did not replay: ' + repr(control_restart))
    wait_for(c.own, 'own row of the frame the control replayed')
    c.result['controls'][-1].update(replay_line_equal=True, own_rows=len(c.own_rows()))
    c.fact(background_request=dict(number=own['number'], user_texts=user_texts(own['body'])[-1:]),
           background_response=dict(number=own['number'], message_id=mid, kind=begin['kind']),
           response_records_after_handover=[dict(seq=r['seq'], request=r['request'], message_id=r.get('message_id'),
                                                 final=r.get('final'), tool_use=r.get('tool_use')) for r in after],
           unread_stdout_types=[r.get('type') for r in unread_rows], send_unread_in_stdin_at_kill=stdin == line,
           restart_log=restart[0], absent_context_answer=pending)


ROWS = {
    'healthy-replay': healthy,
    'unread-own': unread,
    'unsynced-effect': unsynced,
    'native-read-failure': failed_read,
    'fold-attachment': fold,
    'background-response': background_response,
}


def self_check():
    """Checks the observer's own parts without a bridge or Claude Code."""
    read, write = os.pipe()
    try:
        os.write(write, b'complete-native-line\n')
        data, before, after = peek_pipe(f'/proc/self/fd/{read}')
        require(data == b'complete-native-line\n' and before == after == len(data), 'tee consumed or changed pipe bytes')
        require(os.read(read, len(data)) == data, 'original pipe bytes lost')
    finally:
        os.close(read)
        os.close(write)
    durable = (b'{"seq":1,"kind":"capture_start","capture_id":"x"}\n{"seq":2,"kind":"response","request":1}\n'
               b'{"seq":3,"kind":"response","request":2,"auxiliary":true}\n')
    require(lines_without(durable, 'response') == b'{"seq":1,"kind":"capture_start","capture_id":"x"}\n', 'journal edit kept a response')
    require(lines_dropping(durable, lambda r: r['seq'] > 1) == lines_without(durable, 'response'), 'journal edit by predicate differs')
    rows = [json.loads(line) for line in durable.splitlines()]
    require([r['seq'] for r in model_answers(rows, 1)] == [2], 'an auxiliary answer counted as a model answer')
    require(taken({'ok': True}) and taken({'ok': False, 'code': TAKE_UNRECORDED}) and not taken({'ok': False, 'code': 'undecided'}),
            'take answers misread')
    require(identity(os.getpid())['pgrp'] == str(os.getpgrp()), 'process identity misread the process group')
    require(set(pins().values()) == {'2.1.310', '2.1.311'}, 'fetch-claude.py pins other releases')
    body = {'messages': [{'role': 'user', 'content': [{'type': 'text', 'text': 'a'}, {'type': 'tool_result', 'content': 'a'}]},
                         {'role': 'assistant', 'content': [{'type': 'tool_use', 'input': {'command': 'a'}}]},
                         {'role': 'user', 'content': 'b'}]}
    require(user_texts(body) == ['a', 'b'], 'user text extraction counted a non-text block')
    try:
        refuted(type('C', (), dict(result=dict(controls=[]), event=lambda *a, **k: None))(), 'x', 'r', 'c', lambda: None)
    except AssertionError as error:
        require('left the claimed outcome standing' in str(error), 'control oracle lost its reason')
    else:
        raise AssertionError('a control whose oracle passed was accepted')
    scratch = Path(tempfile.mkdtemp(prefix='cf-check-', dir=os.environ['TMPDIR']))
    try:
        c = Case(argparse.Namespace(out=scratch, version='check', head='check'), 'provider')
        try:
            c.tool = True
            url = f'http://127.0.0.1:{c.server.server_address[1]}/v1/messages'

            def post(body):
                request = urllib.request.Request(url, data=json.dumps(body).encode(), headers={'content-type': 'application/json'})
                with urllib.request.urlopen(request, timeout=10) as reply:
                    return reply.read()
            streamed = post({'stream': True, 'tools': [{'name': 'Bash'}],
                             'messages': [{'role': 'user', 'content': [{'type': 'text', 'text': c.token}]}]})
            require(b'event: message_stop' in streamed and b'"name": "Bash"' in streamed, 'effect turn did not stream a Bash tool_use')
            side = json.loads(post({'messages': [{'role': 'user', 'content': c.token}]}))
            require(side['content'] == [{'type': 'text', 'text': 'CRASH_FIXTURE_ACK'}], 'side request received a tool_use')
            c.bg_hold = True
            held = post({'stream': True, 'tools': [{'name': 'Bash'}],
                         'messages': [{'role': 'user', 'content': [{'type': 'text', 'text': 'background notice'}]}]})
            require(b'CF_BG_STEP' in held and not c.bg_hold, 'background turn did not get the one long tool call')
            events = [e['event'] for e in records(c.d / 'timeline.jsonl')]
            require(events.count('provider_request') == 3 and events.count('provider_response_sent') == 3,
                    'provider timeline lost a request or response: ' + repr(events))
            require([e['kind'] for e in c.responses] == ['effect', 'text', 'background_hold'],
                    'provider answered the wrong kinds')
        finally:
            c.close()
    finally:
        shutil.rmtree(scratch)
    print('PASS observer self-check: non-consuming Linux tee, journal edits, model answers, take answers, '
          'pins, user-text extraction, control refusal, provider timeline, process group')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--self-check', action='store_true')
    parser.add_argument('--head')
    parser.add_argument('--native', type=Path)
    parser.add_argument('--bridge', type=Path)
    parser.add_argument('--mutant', type=Path)
    parser.add_argument('--out', type=Path)
    parser.add_argument('--rows', default=','.join(ROWS))
    args = parser.parse_args()
    if args.self_check:
        self_check()
        return 0
    require(all((args.head, args.native, args.bridge, args.out)), 'head, native, bridge and out are required')
    names = args.rows.split(',')
    require(all(name in ROWS for name in names), f'unknown row in {args.rows}; the rows are {",".join(ROWS)}')
    require(args.mutant or 'unsynced-effect' not in names, 'unsynced-effect needs the mutant binary')
    args.version = pins().get(sha(args.native.read_bytes()))
    require(args.version is not None, 'native binary does not match either approved full SHA-256 pin')
    require(LIBC.prctl(36, 1, 0, 0, 0) == 0, 'cannot become native orphan subreaper')
    args.bridge_sha256 = sha(args.bridge.read_bytes())
    args.mutant_sha256 = args.mutant and sha(args.mutant.read_bytes())
    require(args.bridge_sha256 != args.mutant_sha256, 'mutant binary equals the product binary')
    args.out.mkdir(parents=True)
    dump(args.out / 'inputs.json', dict(head=args.head, version=args.version, native=str(args.native), native_sha256=sha(args.native.read_bytes()),
                                       bridge_sha256=args.bridge_sha256, mutant_sha256=args.mutant_sha256,
                                       fixture=manifest(Path(__file__).parent)))
    results = []
    for name in names:
        c = Case(args, name)
        try:
            ROWS[name](c)
            c.result['outcome'] = 'pass'
        except Exception:
            c.result.update(outcome='fail', error=traceback.format_exc())
        finally:
            try:
                c.close()
            except Exception:
                c.result.update(outcome='fail', cleanup_error=traceback.format_exc())
            dump(c.d / 'result.json', c.result)
            print(json.dumps(dict(name=name, native=args.version, outcome=c.result['outcome'],
                                  error=c.result.get('error', '').strip().splitlines()[-1:])), flush=True)
            results.append(c.result)
    dump(args.out / 'summary.json', results)
    return 0 if all(r['outcome'] == 'pass' for r in results) else 1


if __name__ == '__main__':
    sys.exit(main())
