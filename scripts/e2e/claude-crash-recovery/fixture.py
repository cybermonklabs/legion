#!/usr/bin/env python3
"""The rows of scripts/e2e/claude-crash-recovery.sh: the bridge's own Run (its package's test
binary, built with crashfixture_test.go.txt's seams), the pinned native Claude Code under it, a local
Messages provider, SIGKILL of the bridge, a restore of the journal's last committed image and of the
native transcript, and a restart. The observer only records and judges what the bridge and Claude
Code did; it decides no recovery itself. scripts/e2e/docs/claude-crash-recovery.md says what each
row and control claims."""
import argparse
import base64
import codecs
import ctypes
import datetime
import errno
import fcntl
import hashlib
import http.server
import importlib.util
import json
import os
from pathlib import Path
import re
import shlex
import select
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
# The syscalls a traced generation's strace records, of the paths it names alone (-P): the opens,
# writes and reads of the session's transcript and of whatever its path points at while the rig
# fails Claude Code's appends to it (lose_writes). A generation traced 'stdio' also records them on
# descriptors 0 and 1 (--trace-fds, which strace joins to -P as either-or): Claude Code's reads of
# the lines the bridge writes it and its stdout lines, with the time of each.
TRACED_CALLS = 'openat,open,creat,write,writev,pwrite64,pwritev,pwritev2,read,readv,pread64,preadv,preadv2'
WRITE_CALLS = ('write', 'writev', 'pwrite64', 'pwritev', 'pwritev2')
READ_CALLS = ('read', 'readv', 'pread64', 'preadv', 'preadv2')
SHM = Path('/dev/shm')
PAGE = 4096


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


def parent_of(pid):
    try:
        return int(Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()[1])
    except (OSError, ValueError):
        return 0


def tasks_of(pid):
    """The thread ids of process pid, as strace -f names the thread that made each call."""
    try:
        return sorted(int(t.name) for t in Path(f'/proc/{pid}/task').iterdir())
    except OSError:
        return []


def strace_calls(path):
    """Each call of an strace -f -ttt log, a call strace printed in two lines (unfinished, then
    resumed) joined into one: thread id, wall time, name, arguments and result."""
    pending, calls = {}, []
    for line in path.read_text(errors='replace').splitlines() if path.exists() else []:
        # strace -f pads the thread id to a column of its own.
        found = re.match(r'(\d+) +(\d+\.\d+) (.*)$', line)
        if not found:
            continue
        tid, at, rest = found.groups()
        if rest.endswith(' <unfinished ...>'):
            pending[tid] = (at, rest[:-len(' <unfinished ...>')])
            continue
        resumed = re.match(r'<\.\.\. \w+ resumed>(.*)$', rest)
        if resumed:
            if tid not in pending:
                continue
            at, start = pending.pop(tid)
            rest = start + resumed.group(1)
        head, sep, result = rest.rpartition(') = ')
        call = re.match(r'(\w+)\((.*)$', head, re.S)
        if sep and call:
            calls.append(dict(tid=int(tid), time=float(at), name=call.group(1), args=call.group(2), result=result))
    return calls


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
        # A thread blocked reading the file holds its lock, so closing the file first would wait
        # for that read; shutting the socket down ends the read first.
        try:
            self.sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        self.file.close()
        self.sock.close()


class Provider(http.server.BaseHTTPRequestHandler):
    """A deterministic Messages API. Each answer is chosen by the case's switches; a gate holds
    every model answer until the case releases it. Every request that is no model message (a token
    count, the model list, the account, a token exchange, any other path) is answered at once and
    logged in the case's others, since the capture forwards each of them too."""
    protocol_version = 'HTTP/1.1'

    def log_message(self, *args):
        pass

    def other(self, raw=b''):
        c = self.server.case
        with LOCK:
            item = dict(method=self.command, path=self.path, generation=c.gen, request_sha256=sha(raw))
            c.others.append(item)
        c.event('provider_other', **item)

    def do_GET(self):
        self.other()
        self.reply(b'{"id":"cf-account"}' if self.path.split('?')[0] == '/v1/me' else b'{"data":[]}', 'application/json')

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
        path = self.path.split('?')[0]
        # Vertex's paths name the model and end in :rawPredict or :streamRawPredict, and its token
        # count is a count-tokens model's.
        if 'count_tokens' in path or 'count-tokens' in path:
            self.other(raw)
            self.reply(b'{"input_tokens":100}', 'application/json')
            return
        if not (path.endswith('/v1/messages') or path.endswith(':rawPredict') or path.endswith(':streamRawPredict')):
            self.other(raw)
            self.reply(b'{}', 'application/json')
            return
        body = json.loads(raw or '{}')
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
        # Only the native's main loop sends its tool list; a side request (a title, a summary) gets
        # text, so it can neither run an effect nor take the fold turn's tool call.
        main = bool(body.get('tools'))
        own_gate = c.own_gate
        if own_gate is not None and main and 'task-notification' in last:
            c.event('provider_own_turn_waiting', number=number)
            own_gate.wait(90)
        gate = c.response_gate
        if gate is not None:
            c.event('provider_waiting', number=number)
            if not gate.wait(90):
                c.event('provider_wait_expired', number=number)
                return
        with LOCK:
            fold = c.fold_tool > 0 and main
            if fold:
                c.fold_tool -= 1
            held_turn = c.bg_hold and main and not fold and not tool_result
            if held_turn:
                c.bg_hold = False
        if tool_result and c.hold_tool_result and not fold:
            c.event('tool_result_waiting', number=number)
            c.tool_gate.wait(90)
        # A model answer takes time, as a real model's does, so steady traffic queues behind turns;
        # the turn Claude Code runs for its own finished background task takes longer.
        if main and c.answer_delay:
            time.sleep(c.own_turn_delay if 'task-notification' in last and c.own_turn_delay else c.answer_delay)
        if main and c.slow and c.slow[0] in last and not tool_result:
            c.event('provider_slow', number=number, seconds=c.slow[1])
            time.sleep(c.slow[1])
        # With answer_words each main answer's text names its request, so a later model request
        # shows which answer it carries and how often.
        blocks = [{'type': 'text', 'text': f'CF_ANSWER_{number}' if main and c.answer_words else 'CRASH_FIXTURE_ACK'}]
        reason = 'end_turn'
        kind = 'text' if main else ('title' if b'"output_config"' in raw else 'side')
        tools = [t.get('name') for t in body.get('tools') or []]
        if main and c.long_tool and c.long_tool[0] in last and not tool_result:
            # A turn that runs a tool for long: a running turn, which holds later frames back.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': f"python3 -c 'import time; time.sleep({c.long_tool[1]})'; printf CF_LONG_DONE",
                                 'description': 'Keep the turn in a long tool call'}}]
            reason, kind = 'tool_use', 'long_tool'
        elif main and 'CF_CHILD_WORK' in last and not tool_result:
            kind = 'child'
        elif main and c.spawn and c.spawn in last and not tool_result:
            # Claude Code names its subagent tool Task or Agent; the child's own request carries this
            # prompt and gets text, so the child ends after one answer.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Agent' if 'Agent' in tools else 'Task',
                       'input': {'description': 'Crash fixture child', 'prompt': 'CF_CHILD_WORK. Reply CF_CHILD_DONE.',
                                 'subagent_type': 'general-purpose'}}]
            reason, kind = 'tool_use', 'spawn'
        elif main and c.background and 'CF_START_BG' in last and not tool_result:
            # With second_bg the turn starts a second background task that ends seconds after the
            # first, while the turn Claude Code runs for the first one is in its tool call.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': 'sleep 3; printf CF_BG_DONE',
                                 'description': 'Trigger a native self-started background turn',
                                 'run_in_background': True}}]
            if c.second_bg:
                blocks.append({'type': 'tool_use', 'id': 'toolu_' + str(number) + '_second', 'name': 'Bash',
                               'input': {'command': 'sleep 8; printf CF_BG_SECOND_DONE', 'description': 'A second background task',
                                         'run_in_background': True}})
            reason, kind = 'tool_use', 'background'
        elif fold:
            # Each of the first fold_tool answers of the native's own background turn keeps that
            # turn in a tool call, so a frame written meanwhile can only be folded into it.
            blocks = [{'type': 'tool_use', 'id': 'toolu_' + str(number), 'name': 'Bash',
                       'input': {'command': f'sleep {c.fold_sleep}; printf CF_FOLD_STEP',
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
        # A main answer to a turn of the words unnamed names no message id, so Claude Code's line of
        # it names none either.
        mid = '' if main and c.unnamed and c.unnamed in last and not tool_result else 'msg_fixture_' + str(number)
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
            stalled = c.stall and main and body.get('stream') and c.stall[0] in last and not tool_result
            if stalled:
                # The answer's headers and its first events (c.stall[2], message_start alone where
                # unset) reach Claude Code, then the rest waits: the capture has recorded a model
                # answer after the hand-over.
                count = c.stall[2] if len(c.stall) > 2 else 1
                first = b''.join(chunk + b'\n\n' for chunk in answer.split(b'\n\n')[:count])
                self.send_response(200)
                self.send_header('Content-Type', 'text/event-stream')
                self.send_header('Content-Length', str(len(answer)))
                self.end_headers()
                self.wfile.write(first)
                self.wfile.flush()
                c.event('provider_stalled', number=number, events=count)
                c.stall[1].wait(120)
                self.wfile.write(answer[len(first):])
                self.wfile.flush()
            else:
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
        self.mode = 'seam' if name in SEAM_ROWS else 'release'
        # The bridge each generation runs on: the row's, or the test binary where a release row's
        # control needs a seam (CONTROLS' name@seam).
        self.gen_mode = self.mode
        self.gen_modes = {}
        self.prompt = self.d / 'prompt.txt'
        self.prompt.write_text('You are a Legion phase worker under the crash-recovery fixture.\n')
        if getattr(args, 'plugin_root', None):
            # claudelaunch.MCPConfig: the claude-envoy server, its plugin data under the configuration.
            dump(self.d / 'mcp.json', {'mcpServers': {'legion': {
                'command': str(args.bun), 'args': [str(args.plugin_root / 'dist' / 'envoy-channel.js')],
                'env': {'CLAUDE_PLUGIN_DATA': str(self.config / 'envoy-plugin-data')}}}})
        self.tmp = Path(tempfile.mkdtemp(prefix='cf-', dir=os.environ['TMPDIR']))
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider)
        self.server.daemon_threads = True
        self.server.case = self
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.requests = []
        self.responses = []
        self.others = []
        self.gen = -1
        self.p = None
        self.keeper = None
        self.native = None
        self.response_gate = None
        self.tool_gate = threading.Event()
        self.hold_tool_result = False
        self.tool = False
        self.background = False
        # How many of the native's next main-loop answers keep its turn in a short tool call.
        self.fold_tool = 0
        self.bg_hold = False
        self.spawn = None
        # Seconds the provider waits before a main-loop answer, and before one of Claude Code's own
        # background-task turn; long_tool is (words, seconds): a turn of those words runs a tool that
        # long.
        self.answer_delay = 0
        self.own_turn_delay = 0
        self.long_tool = None
        # slow is (words, seconds): the model answer of a turn of those words takes that long.
        self.slow = None
        # Holds the model request of the turn Claude Code runs for its own finished background task.
        self.own_gate = None
        self.answer_words = False
        self.unnamed = None
        # stall is (words, event): a main answer to a turn of those words sends its message_start and
        # waits for event.
        self.stall = None
        # second_bg starts a second background task beside the first; fold_sleep is how long each
        # fold_tool call runs.
        self.second_bg = False
        self.fold_sleep = 1
        # env is what each bridge of the case gets on top of the fixture's environment, a None value
        # leaving that variable out; capture is whether its capture must start.
        self.env = {}
        self.capture = True
        self.last_answer = None
        self.wires = []
        # The ids of every frame the fixture sent, so a frame the bridge hands over from elsewhere
        # shows.
        self.sent = set()
        # transcript is the transcript's path, the key of its row in the session table. The next
        # start puts journal_row and transcript_row in their rows where a row sets them, then runs
        # the launcher's restore, then each act of after_restore, then the bridge.
        self.transcript = None
        self.journal_row = None
        self.transcript_row = None
        self.after_restore = []
        # Arguments Claude Code's command line gets after claudelaunch.Argv's, for a row that sets
        # what the launch cannot set otherwise.
        self.native_args = []
        # In release mode the journal's records each generation appended, by seq, as read from its
        # file (commits), and the greatest seq the restore left in that file.
        self.appended = {}
        self.restored_seq = {}
        # A traced generation runs its bridge under strace -f, which is the group's leader, so a kill
        # of it reaches the group; trace_file is its log.
        self.traced = False
        self.trace_file = None
        self.result = dict(name=name, native=args.version, source=args.head, sid=self.sid, attempt=self.uuid,
                           delivery=self.frame['id'], mode=self.mode, generations=[], controls=[], facts={}, seams=[])
        if self.mode == 'seam':
            self.result.update(bridge='bridge.test', seam=SEAM_ROWS[name][0], why_no_release_path=SEAM_ROWS[name][1])
        else:
            self.result.update(bridge='legion claude-bridge')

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

    def seam(self, name):
        """Records a seam of the helper the row used, which the released bridge lacks."""
        setup(self.gen_mode == 'seam', f'a release generation used the helper seam {name}')
        if name not in self.result['seams']:
            self.result['seams'].append(name)

    def keeper_env(self, act, **fields):
        environ = dict(PATH=os.environ['PATH'], HOME=str(self.d / 'home'), TMPDIR=os.environ['TMPDIR'], CRASH_FIXTURE_KEEPER=act,
                       CF_KEEPER_SESSION=self.sid, CF_KEEPER_CONFIG=str(self.config), CF_KEEPER_DSN_FILE=str(self.args.session_dsn_file))
        environ.update({'CF_KEEPER_' + k.upper(): str(v) for k, v in fields.items()})
        return environ

    def row(self, path):
        """The bytes the session table holds at path, or None where it holds no row."""
        out = self.tmp / 'row-read'
        out.unlink(missing_ok=True)
        done = subprocess.run([str(self.args.keeper)], env=self.keeper_env('read', path=path, out=out),
                              capture_output=True, timeout=60)
        setup(done.returncode == 0, f'reading the row of {path} failed: ' + done.stderr.decode(errors='replace'))
        return out.read_bytes() if out.exists() else None

    def put_row(self, path, data):
        """Makes the session table's row at path hold data, as a save that held data leaves it."""
        source = self.tmp / 'row-put'
        source.write_bytes(data)
        done = subprocess.run([str(self.args.keeper)], env=self.keeper_env('put', path=path, **{'in': source}),
                              capture_output=True, timeout=60)
        setup(done.returncode == 0, f'writing the row of {path} failed: ' + done.stderr.decode(errors='replace'))
        self.event('row_put', path=str(path), bytes=len(data), sha256=sha(data))

    def fresh_workspace(self):
        """The workspace a replacement pod starts in: the old configuration directory is moved into
        the evidence, and a new one holds the launch's own files alone, so nothing of the old disk or
        its page cache reaches the restart but what the launcher restores."""
        self.config.rename(self.d / f'g{self.gen - 1}.config')
        shutil.copytree(self.d / 'launch-config', self.config)
        for path, data in ((self.journal, self.journal_row), (self.transcript, self.transcript_row)):
            if data is not None:
                self.put_row(path, data)
        self.journal_row = self.transcript_row = None

    def kept_workspace(self):
        """The workspace a relaunch into the same pod starts in: the configuration directory as the
        kill left it, which the launcher's restore never shortens. A transcript or journal the row
        names goes into its file as well as its row: a transcript as Claude Code leaves it when its
        append of a row fails, a journal as the bridge left its file."""
        for path, data in ((self.journal, self.journal_row), (self.transcript, self.transcript_row)):
            if data is not None:
                path.write_bytes(data)
                self.put_row(path, data)
        self.journal_row = self.transcript_row = None

    def start_keeper(self, seed):
        """Runs the launcher's keeper of the session (crashkeeper_test.go.txt), as a start runs it
        before its child: a resume restores the transcript, the phase-reminder record and the
        bridge's journal from their rows, and then it saves on its own clock until the kill."""
        keeper_dir = self.g / 'keeper'
        keeper_dir.mkdir()
        resume = '' if seed else str(self.transcript)
        self.keeper = subprocess.Popen([str(self.args.keeper)], env=self.keeper_env('keep', dir=keeper_dir, resume=resume),
                                       stdout=(keeper_dir / 'keeper.stdout').open('wb'), stderr=(keeper_dir / 'keeper.stderr').open('wb'),
                                       start_new_session=True)

        def ready():
            setup(self.keeper.poll() is None, 'the keeper exited before its restore was done: ' +
                  (keeper_dir / 'keeper.stderr').read_text(errors='replace'))
            return (keeper_dir / 'ready').exists()
        wait_for(ready, "the launcher's restore", 60)
        restored = manifest(self.config)
        self.event('launcher_restore', resume=resume, files=restored)
        return restored

    def transcript_path(self):
        """The session's main transcript, the key of its row in the session table."""
        if self.transcript is None:
            found = sorted((self.config / 'projects').glob(f'*/{self.sid}.jsonl'))
            setup(len(found) == 1, 'the transcript is not one file: ' + repr(found))
            self.transcript = found[0]
        return self.transcript

    def await_save(self):
        """Waits until the keeper's save holds every complete line of the transcript as it stands now,
        so the restore brings back what Claude Code wrote, unless the row puts a cut in its place."""
        data = self.transcript_path().read_bytes()
        data = data[:data.rfind(b'\n') + 1]

        def saved():
            setup(self.keeper.poll() is None, 'the keeper exited: ' + (self.g / 'keeper' / 'keeper.stderr').read_text(errors='replace'))
            row = self.row(self.transcript)
            return row is not None and row.startswith(data)
        wait_for(saved, "the keeper's save of the transcript", 30)
        self.event('transcript_saved', bytes=len(data), sha256=sha(data))

    def watch_envoy(self, generation, native):
        """Records in generation the claude-envoy server Claude Code runs (claudelaunch.MCPConfig): its
        process, a descendant of the native, and the sessions the listener holds a few seconds after it
        runs. A native stopped or killed before it starts the server leaves the reason instead."""
        script = str(self.args.plugin_root / 'dist' / 'envoy-channel.js')

        def parent(pid):
            try:
                return int(Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()[1])
            except (OSError, ValueError):
                return 0

        def server():
            for entry in Path('/proc').iterdir():
                if not entry.name.isdigit():
                    continue
                found = identity(int(entry.name))
                if not (found and found['argv'] and script in found['argv']):
                    continue
                at = int(entry.name)
                for _ in range(4):
                    at = parent(at)
                    if at == native['pid']:
                        return found
            return None
        end = time.monotonic() + 60
        while time.monotonic() < end and same_process(native):
            found = server()
            if found:
                generation['envoy'] = dict(server=found)
                # The server registers the session with the listener once it has started.
                time.sleep(3)
                try:
                    request = urllib.request.Request(self.args.envoy_url + '/v1/sessions',
                                                     headers={'Authorization': 'Bearer ' + self.args.envoy_token_file.read_text().strip()})
                    with urllib.request.urlopen(request, timeout=10) as reply:
                        sessions = reply.read().decode()
                    generation['envoy'].update(listener_lists_session=self.sid in sessions)
                except OSError as error:
                    generation['envoy'].update(listener_lists_session=None, listener_error=str(error))
                self.event('envoy_server', of_generation=generation['generation'], **generation['envoy'])
                return
            now = identity(native['pid'])
            if now and now['state'] == 'T':
                generation['envoy'] = dict(server=None, why='the native was stopped before it started the claude-envoy server')
                return
            time.sleep(0.2)
        generation['envoy'] = dict(server=None, why='the native ended before it started the claude-envoy server' if not same_process(native)
                                   else 'no claude-envoy server under the native in 60 s')

    def start(self, seed=False, control=None, env=None, relaunch=False, envoy=True, mode=None, trace=False, held=None):
        """Starts a generation: in a fresh workspace, or with relaunch in the kept one, after the
        launcher's restore. With envoy it returns once the claude-envoy server runs under Claude Code;
        a row that stops the native at once starts it without. mode names the bridge, where it is not
        the row's: seam for the test binary with the helper. With trace the bridge runs under strace -f,
        which records Claude Code's calls on the transcript's path and on what lose_writes points it at.
        held names a seam event of the helper that holds the start before Claude Code starts: the start
        returns that event once the helper logs it, and kill_held ends the generation."""
        if self.native is not None:
            require(not same_process(self.native), 'an earlier native process still lives at the replacement start')
        self.gen += 1
        self.gen_mode = mode or self.mode
        self.gen_modes[self.gen] = self.gen_mode
        self.g = self.tmp / ('g' + str(self.gen))
        self.g.mkdir()
        self.inboxtmp = self.g / 't'
        self.inboxtmp.mkdir()
        if seed:
            shutil.copytree(self.config, self.d / 'launch-config')
        elif relaunch:
            self.kept_workspace()
        else:
            self.fresh_workspace()
        restored = self.start_keeper(seed)
        acts = [act() for act in self.after_restore]
        self.after_restore = []
        self.restored_seq[self.gen] = max((r['seq'] for r in records(self.journal)), default=0)
        plugins = [self.args.plugin_root] + [self.args.plugin_root / 'legion' / 'roles' / 'implementer' / p
                                             for p in ('legion', 'superpowers', 'compound-engineering')]
        # claudelaunch.Argv, the implementer's.
        args = [str(self.args.native), '-p', '--input-format', 'stream-json', '--output-format', 'stream-json',
                '--verbose', '--replay-user-messages', '--thinking-display', 'summarized',
                '--permission-mode', 'bypassPermissions', '--strict-mcp-config', '--mcp-config', str(self.d / 'mcp.json')]
        for plugin in plugins:
            args += ['--plugin-dir', str(plugin)]
        args += ['--model', 'claude-sonnet-4-5', '--session-id' if seed else '--resume', self.sid,
                 '--append-system-prompt-file', str(self.prompt)] + self.native_args
        environ = dict(PATH=os.environ['PATH'], SHELL='/bin/bash', TERM='dumb', HOME=str(self.d / 'home'),
                       TMPDIR=str(self.inboxtmp), CLAUDE_CONFIG_DIR=str(self.config), CLAUDE_CODE_DISABLE_CRON='1',
                       CLAUDE_CODE_RESUME_INTERRUPTED_TURN='0', CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1',
                       ANTHROPIC_API_KEY='DUMMY_LOCAL_ONLY', ANTHROPIC_BASE_URL=self.provider_url,
                       LEGION_ROLE='implementer', LEGION_ISSUE='CRASH-FIXTURE', LEGION_CLAUDE_SESSION_ID=self.sid,
                       OMP_SESSION_STORAGE='sql', OMP_SESSION_SQL_DSN_FILE=str(self.args.session_dsn_file),
                       ENVOY_URL=self.args.envoy_url, ENVOY_TOKEN_FILE=str(self.args.envoy_token_file),
                       ENVOY_NATS_URL=self.args.nats_url)
        if self.gen_mode == 'seam':
            environ.update(CF_ROLE='bridge', CF_DIR=str(self.g), CF_ARGV=json.dumps(args))
        environ.update(self.env)
        environ.update(env or {})
        environ = {k: v for k, v in environ.items() if v is not None}
        if 'CF_MANAGED_DIR' in environ:
            self.seam('CF_MANAGED_DIR')
        if control:
            binary, digest = self.args.controls[(control, self.gen_mode)]
        else:
            binary, digest = (self.args.bridge, self.args.bridge_sha256) if self.gen_mode == 'seam' else (self.args.legion, self.args.legion_sha256)
        command = [str(binary), '-test.run=^TestCrashFixtureBridge$', '-test.timeout=10m'] if self.gen_mode == 'seam' else \
            [str(binary), 'claude-bridge', '--'] + args
        self.traced = trace
        if trace:
            setup(self.args.strace, 'a traced generation needs --strace')
            self.trace_file = self.d / f'g{self.gen}.strace'
            paths = [transcript_at(self), Path('/dev/full'), shm_copy(self)]
            # A batch Claude Code writes can pass 64 KiB (its api-request-shape row holds the system
            # prompt), and the rows after that row are the failed write's witness of the turn.
            command = [str(self.args.strace), '-f', '-qq', '-yy', '-ttt', '-s', '4194304', '--seccomp-bpf', '-o', str(self.trace_file),
                       '-e', 'trace=' + TRACED_CALLS, '-e', 'signal=none'] + [a for p in paths for a in ('-P', str(p))] + \
                (['--trace-fds=0,1'] if trace == 'stdio' else []) + ['--'] + command
        self.outfile = (self.d / f'g{self.gen}.stdout').open('wb')
        self.errfile = (self.d / f'g{self.gen}.stderr').open('wb')
        self.p = subprocess.Popen(command, env=environ, cwd=self.d / 'cwd', stdin=subprocess.PIPE,
                                  stdout=self.outfile, stderr=self.errfile, start_new_session=True)
        bridge = identity(self.p.pid)
        self.event('bridge_spawned', identity=bridge, argv=args, env=environ, control=control, binary_sha256=digest, traced=trace)
        if self.gen_mode == 'seam':
            wait_for(lambda: (self.g / 'control.sock').exists(), 'helper control socket')
        if held:
            event = wait_for(lambda: next((e for e in records(self.g / 'seams.jsonl') if e.get('event') == held), None),
                             f'the start held at {held}', 60)
            self.result['generations'].append(dict(generation=self.gen, mode=self.gen_mode, binary=control or 'bridge.test', binary_sha256=digest,
                                                   bridge=bridge, native=None, held=event, envoy=None,
                                                   launcher_restore=dict(resumed=not seed, workspace='kept' if relaunch else 'fresh',
                                                                         files=restored, after_restore=acts)))
            return event
        self.inbox = wait_for(lambda: next(self.inboxtmp.glob('legion-claude-*/inbox.sock'), None), 'bridge inbox socket')

        def native():
            found = re.search(r'\(pid (\d+)\) for session', self.stderr())
            return identity(int(found.group(1))) if found else None
        self.native = wait_for(native, 'direct native process identity')
        tracer = None
        if trace:
            tracer, bridge = bridge, identity(parent_of(self.native['pid']))
            setup(bridge and parent_of(bridge['pid']) == tracer['pid'], 'the bridge is no child of its strace')
        capture = re.search(r'capture ([0-9a-f]{32}) forwards', self.stderr())
        direct = [l for l in self.stderr().splitlines() if 'model directly' in l]
        name = control or ('bridge.test' if self.gen_mode == 'seam' else 'legion')
        generation = dict(generation=self.gen, mode=self.gen_mode, binary=name, binary_sha256=digest, bridge=bridge, native=self.native,
                          capture_id=capture and capture.group(1), capture_off=direct,
                          launcher_restore=dict(resumed=not seed, workspace='kept' if relaunch else 'fresh', files=restored,
                                                after_restore=acts), envoy=None, tracer=tracer)
        self.result['generations'].append(generation)
        self.watcher = threading.Thread(target=self.watch_envoy, args=(generation, self.native), daemon=True)
        self.watcher.start()
        self.event('native_identity', identity=self.native, capture_id=capture and capture.group(1))
        require(self.native['exe'] and Path(self.native['exe']).samefile(self.args.native), 'bridge child is not the pinned native ELF')
        if self.capture:
            require(capture, 'the bridge capture did not start: ' + ' | '.join(direct))
        else:
            require(not capture and direct, 'the bridge started a capture where none may start')
        if seed:
            wait_for(lambda: 'seeded session' in self.stderr(), 'native seed')
        if envoy:
            seen = wait_for(lambda: generation['envoy'], 'the claude-envoy server under Claude Code', 75)
            setup(seen.get('server'), 'no claude-envoy server under Claude Code: ' + repr(seen.get('why')))
        return self

    @property
    def provider_url(self):
        return f'http://127.0.0.1:{self.server.server_address[1]}'

    @property
    def journal(self):
        return self.config / 'legion-bridge' / (self.sid + '.jsonl')

    def control(self, op):
        self.seam(op)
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
        self.seam('snapshot_pipe')
        wire = Wire(self.g / 'control.sock', dict(op='snapshot_pipe'))
        try:
            answer = wire.read()
        finally:
            wire.close()
        if not answer.get('ok'):
            return None
        data = base64.b64decode(answer.get('data', ''))
        return [json.loads(line) for line in data.splitlines(keepends=True) if line.endswith(b'}\n')]

    def new_attempt(self, marked=True, body=None, rehand=False):
        """Makes the row's target a new attempt of a new message: a person's Send marked
        take_receipts, and rehand_uuid with rehand as the current plugin writes it, or with marked
        False a line with no mark and no message, as an agent's message is; body, where given, is its
        text around {token}."""
        self.uuid, self.message = str(uuid.uuid4()), str(uuid.uuid4())
        self.token = 'CF_' + self.uuid.replace('-', '')
        self.frame = dict(id='delivery-' + self.uuid, uuid=self.uuid, content=body.format(token=self.token) if body else self.token)
        if marked:
            self.frame.update(message=self.message, take_receipts=True)
            if rehand:
                self.frame['rehand_uuid'] = True
        self.event('attempt', frame=self.frame)
        return self.frame

    def send(self, frame=None):
        frame = self.frame if frame is None else frame
        self.sent.add(frame.get('id'))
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

    def restore_projects(self, snapshot, unkept=False):
        """Makes the snapshot's main transcript what the launcher's restore brings back at the next
        start, as a save that held it leaves the transcript's row. The launcher keeps no other file of
        the session, a subagent's file among them; with unkept, those of the snapshot are placed after
        the restore, as a relaunch into the same pod keeps its disk."""
        main = sorted((snapshot / 'projects').glob(f'*/{self.sid}.jsonl'))
        setup(len(main) == 1, f'{snapshot} holds no one main transcript: {main}')
        self.transcript_row = main[0].read_bytes()
        if unkept:
            def place():
                placed = []
                for path in sorted((snapshot / 'projects').rglob('*')):
                    if path.is_file() and path != main[0]:
                        dest = self.config / path.relative_to(snapshot)
                        dest.parent.mkdir(parents=True, exist_ok=True)
                        shutil.copy2(path, dest)
                        placed.append(str(path.relative_to(snapshot)))
                self.event('unkept_files_placed', source=str(snapshot), files=placed)
                return dict(unkept_files_from=str(snapshot), files=placed)
            self.after_restore.append(place)
        self.event('transcript_restore', source=str(snapshot), files=manifest(snapshot), unkept=unkept)

    def restore_journal(self, data):
        """Makes data the journal the launcher's restore brings back at the next start: the row the
        bridge's store holds, which the restore writes to the new file."""
        self.journal_row = data
        self.event('journal_row', bytes=len(data), sha256=sha(data))

    def native_rows(self, root=None):
        root = self.config if root is None else root
        return [(p, row) for p in sorted((root / 'projects').rglob(self.sid + '.jsonl')) if p.is_file()
                for row in records(p)]

    def own_rows(self, root=None):
        return [row for _, row in self.native_rows(root) if row.get('type') == 'user' and row.get('uuid') == self.uuid]

    def own(self, root=None):
        return bool(self.own_rows(root))

    def commits(self, generation=None):
        """The journal's appends of a generation, each with the records it added. In seam mode they
        are the helper's committed syncs. In release mode, with no seam to see a sync, they are one
        append of each record the generation's journal file held past what the restore left, read
        from that file, which the bridge syncs before its store append; every read is kept, so a
        record that the journal's own rewrite later drops is still counted."""
        g = self.gen if generation is None else generation
        if self.gen_modes.get(g, self.mode) == 'seam':
            path = (self.g / 'seams.jsonl') if (g == self.gen and self.p is not None) else (self.d / f'g{g}.seams' / 'seams.jsonl')
            return [event for event in records(path) if event.get('event') == 'sync_committed' and event.get('phase') == 'append']
        seen = self.appended.setdefault(g, {})
        if g == self.gen and self.p is not None:
            for record in records(self.journal):
                if record.get('seq', 0) > self.restored_seq[g]:
                    seen.setdefault(record['seq'], record)
        return [dict(added=[seen[seq] for seq in sorted(seen)])]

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

    def crash(self, together=False, stored=True, at_once=False):
        """Kills the generation once the keeper's save holds the transcript and, with stored, once the
        journal's row holds every record the bridge committed; answers the journal's row then. With
        at_once it kills at once, as at the moment the fixture saw what the row kills on: the restore
        then brings back what the session table held at the kill."""
        if at_once:
            self.transcript_path()
        else:
            self.await_save()
        last = max((r['seq'] for event in self.commits() for r in event.get('added') or []), default=0)

        def in_store():
            rows = [json.loads(line) for line in (self.row(self.journal) or b'').splitlines() if line.strip()]
            return max((r['seq'] for r in rows), default=0) >= last
        if stored and not at_once:
            wait_for(in_store, "the journal store's append of every committed record", 30)
        keeper = identity(self.keeper.pid)
        self.keeper.kill()
        self.keeper.wait(timeout=10)
        self.event('keeper_sigkill', identity=keeper)
        native = identity(self.native['pid'])
        self.event('bridge_sigkill', identity=identity(self.p.pid), native=native, together=together)
        if together or self.traced:
            # The native runs in the bridge's process group (start_new_session), so one kill(2)
            # reaches both before either can act on the other's death; a traced bridge's group is its
            # strace's, whose death alone would leave the bridge running.
            os.killpg(self.p.pid, signal.SIGKILL)
            self.event('group_sigkill', pgid=self.p.pid, native_in_group=bool(native) and native['pgrp'] == str(self.p.pid))
        else:
            self.p.kill()
        self.p.wait(timeout=10)
        self.event('bridge_reaped', returncode=self.p.returncode)
        if self.traced:
            # The fixture is the subreaper the orphaned bridge passes to once its strace is gone.
            bridge = self.result['generations'][-1]['bridge']

            def bridge_gone():
                try:
                    os.waitpid(bridge['pid'], os.WNOHANG)
                except ChildProcessError:
                    pass
                return not same_process(bridge)
            wait_for(bridge_gone, 'the traced bridge must be gone before replacement', 15)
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
        handovers = [r for _, r in self.committed('handover')]
        self.watcher.join(timeout=15)
        # The fixture closes each turn watch it opens; one the bridge logs as subscribed beyond those
        # is another client's, the claude-envoy server's.
        log = self.stderr()
        self.result['generations'][-1]['inbox_turn_watches'] = dict(subscribed=log.count('turn watch subscribed'),
                                                                    closed_by_fixture=log.count('turn watch fixture-turns closed'))
        self.outfile.close()
        self.errfile.close()
        for wire in self.wires:
            wire.close()
        self.wires.clear()
        self.p = None
        generation = self.result['generations'][-1]
        generation['restart_log'] = [l for l in self.stderr().splitlines() if 'the restart' in l]
        generation['native_gone_before_next'] = identity(self.native['pid']) is None or not same_process(self.native)
        # What the restore brings back is the journal's row: the bridge's store appends each batch
        # once the file's sync of it returns, so a record whose sync never ended is not in it.
        durable = self.row(self.journal) or b''
        physical = self.journal.read_bytes() if self.journal.exists() else b''
        at_kill = dict(physical_sha256=sha(physical), physical_bytes=len(physical), store_sha256=sha(durable), store_bytes=len(durable))
        if self.gen_mode == 'seam':
            info = self.journal.stat()
            image = self.g / f'durable-{info.st_dev}-{info.st_ino}.jsonl'
            at_kill['seam_image_sha256'] = sha(image.read_bytes()) if image.exists() else None
        self.event('journal_at_kill', **at_kill)
        generation['journal_restore'] = at_kill
        shutil.copytree(self.g, self.d / f'g{self.gen}.seams',
                        ignore=lambda _, names: [n for n in names if n.endswith('.sock')])
        foreign = [r for r in handovers if r.get('id') not in self.sent]
        setup(not foreign, 'the bridge handed over a frame the fixture did not send: ' + json.dumps(foreign))
        return durable

    def kill_held(self):
        """Kills a generation start(held=…) holds before Claude Code starts, the keeper with it, at
        once, as a kill during the start's repair; answers the journal's row then."""
        self.keeper.kill()
        self.keeper.wait(timeout=10)
        os.killpg(self.p.pid, signal.SIGKILL)
        self.p.wait(timeout=10)
        self.event('held_start_killed', returncode=self.p.returncode)
        self.outfile.close()
        self.errfile.close()
        self.p = None
        durable = self.row(self.journal) or b''
        physical = self.journal.read_bytes() if self.journal.exists() else b''
        self.result['generations'][-1]['journal_restore'] = dict(physical_sha256=sha(physical), physical_bytes=len(physical),
                                                                 store_sha256=sha(durable), store_bytes=len(durable))
        shutil.copytree(self.g, self.d / f'g{self.gen}.seams', ignore=lambda _, names: [n for n in names if n.endswith('.sock')])
        return durable

    def prepare(self, trace=False):
        self.start(seed=True, trace=trace)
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
                    os.killpg(self.p.pid, signal.SIGKILL)
                    self.p.wait(timeout=10)
        if self.keeper is not None and self.keeper.poll() is None:
            self.keeper.kill()
            self.keeper.wait(timeout=10)
        if self.response_gate is not None:
            self.response_gate.set()
        if self.own_gate is not None:
            self.own_gate.set()
        if self.stall is not None:
            self.stall[1].set()
        self.tool_gate.set()
        self.server.shutdown()
        shutil.rmtree(self.tmp)


def names_target(c, record):
    return record.get('uuid') == c.uuid or any(a.get('uuid') == c.uuid for a in record.get('handovers') or [])


def coverage_preconditions(c, durable, response=True, take=None):
    """Checks the committed image at a cut: the handover names the exact native, the capture's
    start comes before it (or, with the capture off, the handover names no capture), model answers
    follow it or not as the row needs, and no record of what Claude Code did with the frame
    survived; take names the evidence of the one take a row cuts after, which may survive."""
    rows = [json.loads(line) for line in durable.splitlines()]
    h = next(r for r in rows if r.get('kind') == 'handover' and r.get('uuid') == c.uuid)
    require(h.get('claude_pid') == c.native['pid'] and h.get('claude_start') == c.native['boot'] + ':' + c.native['start'],
            'handover did not name exact native PID/start')
    starts = [r for r in rows if r.get('kind') == 'capture_start' and r.get('capture_id') == h.get('capture_id') and r['seq'] < h['seq']]
    if c.capture:
        require(starts, 'handover lacks positive capture-start witness')
    else:
        require(not h.get('capture_id'), 'a handover with the capture off names capture ' + repr(h.get('capture_id')))
    responses = model_answers(rows, h['seq'])
    auxiliary = [r for r in rows if r.get('kind') == 'response' and r.get('auxiliary') and r['seq'] > h['seq']]
    require(bool(responses) == response, 'producer-response coverage precondition not met')
    evidence = [r for r in rows if r.get('kind') in EVIDENCE and names_target(c, r) and not (take and r['kind'] == 'take')]
    require(not evidence, 'durable journal already holds evidence of the target: ' + json.dumps(evidence))
    takes = [r for r in rows if r.get('kind') == 'take' and r.get('uuid') == c.uuid]
    if take:
        require(len(takes) == 1 and takes[0]['seq'] > h['seq'] and takes[0].get('evidence') == take,
                f'durable journal does not hold exactly one take of the target from its {take}: ' + json.dumps(takes))
    c.event('coverage_preconditions', handover_seq=h['seq'], capture_id=h.get('capture_id'), capture_start_seq=starts and starts[0]['seq'],
            response_seqs=[r['seq'] for r in responses], tool_use=any(r.get('tool_use') for r in responses))
    c.fact(handover=dict(seq=h['seq'], claude_pid=h['claude_pid'], claude_start=h['claude_start'], capture_id=h.get('capture_id'),
                         line_sha256=sha(base64.b64decode(h['line'])), line_bytes=len(base64.b64decode(h['line']))),
           capture_start=starts and dict(seq=starts[0]['seq'], claude_version=starts[0].get('claude_version'), reason=starts[0].get('reason')),
           responses_after_handover=len(responses), auxiliary_after_handover=len(auxiliary),
           response_tool_use_after_handover=any(r.get('tool_use') for r in responses), durable_takes=takes)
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
    after_pending = c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = taken_from_transcript(c)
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
    c.crash()

    c.restore_journal(after_pending)
    c.restore_projects(authentic)
    c.start(control='transcript-never-takes')
    refuted(c, 'transcript-never-takes', 'a restart takes no attempt from a row of the restored transcript',
            'an attempt whose own row the restored transcript holds is taken from it', lambda: taken_from_transcript(c),
            lambda: dict(restart_log=c.restart_lines(), replay_handovers=len(c.appended_handovers())))


def taken_from_transcript(c):
    """The claim of a restart that takes the attempt from what the restored transcript holds: its
    restart line says so, then settle_once."""
    restart = first_restart_line(c, 'restart decision of the attempt')
    require('takes attempt' in restart and 'the restored transcript holds it' in restart,
            'the restart did not take the attempt from the restored transcript: ' + restart)
    return c.settle_once()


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
    restored = [json.loads(line) for line in durable.splitlines()]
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

    c.restore_journal(lines_without(durable, 'response'))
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

    c.restore_journal(durable)
    c.restore_projects(c.baseline)
    c.start(control='false-take-absent-context')
    c.last_answer = None

    def decided_taken():
        return [r for _, r in c.committed('decided', uuid=c.uuid, outcome='taken')]
    refuted(c, 'false-take-absent-context', 'recovery takes an attempt whenever the transcript read succeeds',
            'absent native context leaves the attempt undecided', c.assert_pending,
            lambda: dict(answer=c.last_answer, own_row=c.own(), decided_taken=decided_taken()))
    wait_for(decided_taken, 'the false-take control records the attempt decided taken')
    require(c.last_answer is not None and not c.own(), 'the false-take control was not answered, or the transcript holds an own row')
    c.result['controls'][-1].update(decided_taken=decided_taken())
    c.crash()

    c.restore_journal(obligation)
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
    require(peek_pipe(f'/proc/{c.native["pid"]}/fd/1')[1] == 0, 'native output present before healthy handover')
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
                output_pipe=peek_pipe(f'/proc/{c.native["pid"]}/fd/1')[1])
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

    c.restore_journal(lines_without(durable, 'capture_start'))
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
    poison(c)
    c.start()

    def keeps_owed():
        first = first_restart_line(c, 'restart decision of the attempt')
        # Checked before the redelivery, which waits while a frame the restart queued cannot be
        # written for want of a native read.
        require('keeps attempt' in first and 'read of the restored transcript failed' in first,
                'the restart did not keep the attempt owed on its failed read: ' + first)
        answer = c.answer(c.send())
        c.last_answer = answer
        require(answer.get('code') == 'transcript_unread' and not answer.get('ok'),
                'failed native read did not retain obligation: ' + repr(answer))
        wait_for(lambda: any(r.get('kind') == 'owed' and r.get('uuid') == c.uuid for r in records(c.journal)), 'durable owed record')
        require(len(c.appended_handovers()) == 0, 'read failure replayed native frame')
        require(not any(r.get('kind') in ('take', 'decided') and r.get('uuid') == c.uuid for r in records(c.journal)),
                'read failure decided the attempt')
        return answer
    answer = keeps_owed()
    c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = c.settle_once()
    require(c.effects() == 0, 'read reconciliation created a tool effect')
    c.fact(read_failure_answer=answer, restart_log=c.result['generations'][-2]['restart_log'], settled=settled)
    c.crash()

    c.restore_journal(durable)
    c.restore_projects(authentic)
    poison(c)
    c.start(control='failed-read-as-empty')
    c.last_answer = None
    refuted(c, 'failed-read-as-empty', 'a restart whose read failed decides the attempt on that read as on the files it read before',
            'a restart whose read of the transcript fails keeps the attempt owed and hands nothing over', keeps_owed,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))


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
    c.fold_tool = 1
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
    after_pending = c.crash()
    c.restore_projects(authentic)
    c.start()
    settled = taken_from_transcript(c)
    c.fact(fold_row=found['row'], absent_context_answer=pending, settled=settled)
    c.crash()

    c.restore_journal(after_pending)
    c.restore_projects(authentic)
    c.start(control='fold-unread')
    refuted(c, 'fold-unread', "a restart's read of the transcript counts no queued_command attachment as a row of its source",
            'an attempt folded into another turn is taken from the attachment that names it', lambda: taken_from_transcript(c),
            lambda: dict(restart_log=c.restart_lines(), replay_handovers=len(c.appended_handovers())))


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

    c.restore_journal(lines_dropping(durable, lambda r: r['kind'] == 'response' and r['seq'] > h['seq']))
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


def record_lines(data, keep):
    """(record, its exact line) of each record of the journal image data that keep accepts."""
    return [(json.loads(line), line) for line in data.splitlines(keepends=True) if line.strip() and keep(json.loads(line))]


def instant(text):
    """Seconds since the epoch of an RFC 3339 time, as the journal and Claude Code write them."""
    found = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)', text)
    require(found, 'not an RFC 3339 time: ' + repr(text))
    zone = '+00:00' if found.group(3) == 'Z' else found.group(3)
    return datetime.datetime.fromisoformat(found.group(1) + zone).timestamp() + float('0' + (found.group(2) or '.0'))


def non_takes(c, rows, after=0):
    """The records after seq after that say Claude Code did not take the attempt: a refusal or a
    not-taken decision. An owed or undecided mark only makes a later take owe its client a line
    (Journal.Receipts) and leaves the take standing."""
    return [r for r in rows if r.get('uuid') == c.uuid and r['seq'] > after and
            (r.get('kind') == 'refused' or r.get('kind') == 'decided' and r.get('outcome') == 'not_taken')]


def first_restart_line(c, label):
    return wait_for(lambda: next(iter(c.restart_lines()), None), label)


def sidechain_rows(c, root=None):
    root = c.config if root is None else root
    return [(p, row) for p in sorted((root / 'projects').glob(f'*/{c.sid}/subagents/*.jsonl')) if p.is_file()
            for row in records(p) if row.get('uuid')]


def poison(c, subagents=False):
    """Makes the next restart's read of the transcript fail, placed after the launcher's restore and
    before the bridge starts. A directory where a transcript file would be fails every read; a file
    where a project's subagents directory would be fails only the read of the main and subagent files
    a restart makes, so the read that lets frames go on succeeds."""
    def place():
        project = c.config / 'projects' / 'unreadable'
        if subagents:
            path = project / c.sid / 'subagents'
            path.parent.mkdir(parents=True)
            path.write_text('not a directory\n')
        else:
            path = project / (c.sid + '.jsonl')
            path.mkdir(parents=True)
        c.event('native_read_poison', path=str(path), subagents=subagents)
        return dict(read_fault=str(path))
    c.after_restore.append(place)


def drop_own_rows(c, snapshot):
    """Removes the attempt's own row from each main transcript file of snapshot, keeping every row
    that descends from it."""
    for path in (snapshot / 'projects').glob(f'*/{c.sid}.jsonl'):
        kept = [line for line in path.read_bytes().splitlines(keepends=True)
                if not (line.strip() and json.loads(line).get('type') == 'user' and json.loads(line).get('uuid') == c.uuid)]
        path.write_bytes(b''.join(kept))
    c.event('own_rows_dropped', files=manifest(snapshot))


def capture_url(c):
    for item in Path(f'/proc/{c.native["pid"]}/environ').read_bytes().split(b'\0'):
        if item.startswith(b'ANTHROPIC_BASE_URL='):
            return item.split(b'=', 1)[1].decode()
    raise SetupError('the native has no ANTHROPIC_BASE_URL')


def through_capture(c, method, path, body=None):
    """Sends one request to the capture's listener, as Claude Code sends one of that kind: the
    capture records its answer by method and path alone."""
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(capture_url(c) + path, data=data, method=method,
                                     headers={'content-type': 'application/json', 'x-api-key': 'DUMMY_LOCAL_ONLY',
                                              'anthropic-version': '2023-06-01'})
    with urllib.request.urlopen(request, timeout=30) as reply:
        payload = reply.read()
        status = reply.status
    c.event('through_capture', method=method, path=path, status=status, bytes=len(payload))
    setup(status == 200, f'{method} {path} through the capture answered {status}')
    return status


def hand_over_stopped(c, frame=None):
    """Stops the native and hands the frame over: answers the delivery's connection and the exact
    handed line once that line waits unread in the stopped native's stdin."""
    os.kill(c.native['pid'], signal.SIGSTOP)
    wait_for(lambda: identity(c.native['pid'])['state'] == 'T', 'native stopped before handover')
    wire = c.send(frame)
    wait_for(lambda: len(c.appended_handovers()) == 1, 'durable handover')
    line = base64.b64decode(c.appended_handovers()[0]['line'])

    def stdin_written():
        raw, before, after = peek_pipe(f'/proc/{c.native["pid"]}/fd/0')
        if raw != line:
            return False
        setup(before == after == len(line), 'stdin peek changed exact handed frame')
        return True
    wait_for(stdin_written, 'exact recorded frame in stopped native stdin')
    (c.d / 'native-stdin-original.bin').write_bytes(line)
    c.event('original_stdin_line', sha256=sha(line), bytes=len(line))
    return wire, line


def stopped_cut(c):
    """healthy-replay's cut up to the kill: the frame, of two blocks, waits unread in the stopped
    native's stdin. Answers its exact line."""
    c.frame['blocks'] = [{'type': 'text', 'text': c.token}, {'type': 'text', 'text': SECOND_BLOCK}]
    return hand_over_stopped(c)[1]


def replay_claim(c, line):
    restart = first_restart_line(c, 'restart decision of the attempt')
    # The redelivery goes only once the restart has decided, so it cannot be queued as a new frame.
    c.last_answer = c.answer(c.send())
    try:
        wait_for(c.appended_handovers, 'replay handover', 20)
    except TimeoutError:
        raise AssertionError('the frame was not handed over again; the restart logged: ' + restart) from None
    replays = c.appended_handovers()
    require(len(replays) == 1 and base64.b64decode(replays[0]['line']) == line, 'replay changed the exact frame bytes or repeated it')
    require(taken(c.last_answer), 'redelivery of the replayed frame was not answered taken: ' + repr(c.last_answer))
    return restart, replays[0]


def names_this_generation(c, replay):
    return replay.get('claude_pid') == c.native['pid'] and replay.get('capture_id') == c.result['generations'][-1]['capture_id']


def no_replay_decision(c):
    """A replay generation writes no decided record of the attempt."""
    decided = [r for _, r in c.committed('decided', uuid=c.uuid)]
    require(not decided, 'the replay generation wrote a decided record: ' + json.dumps(decided))


def one_own_row(c, leaf=None):
    rows = c.own_rows()
    require(len(rows) == 1, f'native transcript holds {len(rows)} own rows, not 1')
    # The bridge's line carries a frame of plain content as one text block.
    want = c.frame.get('blocks') or [{'type': 'text', 'text': c.frame['content']}]
    require(rows[0].get('message', {}).get('content') == want,
            'native changed replayed blocks or order: ' + json.dumps(rows[0].get('message', {}).get('content')))
    chain = []
    if leaf:
        parents = {r['uuid']: r.get('parentUuid') for _, r in c.native_rows() if r.get('uuid')}
        at = rows[0].get('parentUuid')
        while at and at not in chain:
            chain.append(at)
            at = parents.get(at)
        require(leaf in chain, 'replay left the restored parent branch')
    return rows[0], chain


def replay_once_more(c, line, label, take_line=None):
    """The claim of failed-read-replay, failed-read-take, failed-read-subagent and replay-crash: this
    restart hands the exact frame over once and writes no decided record, its turn ends with one
    own row of the original blocks, a restart that keeps that transcript hands nothing over, and
    the original take line, where there is one, stays."""
    restart, replay = replay_claim(c, line)
    require('over once more' in restart, 'the restart did not hand the frame over once more: ' + restart)
    require(names_this_generation(c, replay), 'replay handover does not name this generation native and capture')
    if c.response_gate is not None:
        c.response_gate.set()
    wait_for(c.own_rows, 'own row of the frame handed over once more')
    wait_for(lambda: any(r['generation'] == c.gen and r['kind'] not in ('side', 'title') for r in c.responses),
             'model answer of the replayed turn')
    wait_for(c.idle, 'replayed turn ends')
    row, _ = one_own_row(c)
    no_replay_decision(c)
    c.crash(together=True)
    c.start()
    after = first_restart_line(c, 'restart after the replayed turn')
    require('over once more' not in after, 'a restart after the replayed turn handed the frame over again: ' + after)
    answer = c.answer(c.send())
    wait_for(c.idle, 'bridge idle after the restart')
    require(not c.appended_handovers(), 'a restart after the replayed turn handed the frame over again')
    one_own_row(c)
    if take_line is not None:
        require(take_line in c.journal.read_bytes().splitlines(keepends=True), 'the original take line was rewritten or dropped')
    c.fact(**{label: dict(restart_log=restart, replay_seq=replay['seq'], own_row_uuid=row['uuid'], answer=c.last_answer,
                          later_restart_log=after, later_answer=answer)})


def replay_into_stopped(c, line):
    """A restart whose Claude Code dies before any model request of the replayed frame's turn. The
    restarted native is stopped before it answers the bridge's initialize request, so the bridge
    writes the replay only at its 30 s initialize bound, into the stopped native's stdin, which
    Claude Code never reads. Answers the replay's handover, the transcript at the kill and the
    committed image."""
    c.start(envoy=False)
    os.kill(c.native['pid'], signal.SIGSTOP)
    wait_for(lambda: identity(c.native['pid'])['state'] == 'T', 'restarted native stopped')
    replays = wait_for(c.appended_handovers, 'replay handover into the stopped native', 60)
    setup(len(replays) == 1 and base64.b64decode(replays[0]['line']) == line, 'replay changed the exact frame bytes or repeated it')

    def unread():
        raw, _, _ = peek_pipe(f'/proc/{c.native["pid"]}/fd/0')
        return raw if raw.endswith(line) else None
    raw = wait_for(unread, 'replayed frame unread at the end of the stopped native stdin', 10)
    setup(raw.count(line) == 1, 'stopped native stdin holds the replayed frame more than once')
    setup(not c.own() and not any(c.token in user_texts(r['body']) for r in c.requests if r['generation'] == c.gen),
          'the restarted native took the replayed frame before it was stopped')
    setup(names_this_generation(c, replays[0]), 'replay handover does not name this generation native and capture')
    decided = [r for _, r in c.committed('decided', uuid=c.uuid)]
    restart = c.restart_lines()
    setup(restart and 'over once more' in restart[0], 'the restart did not replay: ' + repr(restart))
    durable = c.crash(together=True)
    setup(not any(r.get('kind') == 'response' and r['seq'] > replays[0]['seq'] for r in (json.loads(l) for l in durable.splitlines())),
          'a response record followed the replay handover')
    at_kill = c.snapshots(f'at-kill-g{c.gen}')
    setup(not c.own(at_kill), 'the dead native wrote an own row')
    c.restore_projects(at_kill)
    c.fact(lost_replay=dict(restart_log=restart[0], seq=replays[0]['seq'], decided=decided, stdin_bytes=len(raw),
                            initialize_bound='no response to initialize' in c.stderr(c.gen)))
    return replays[0], at_kill, durable


def lost_take(c, durable, line, released):
    """The end of a cut that kept a take from the own row: checks the committed image, then
    restores the baseline transcript, which lacks the own row."""
    h = coverage_preconditions(c, durable, response=False, take='row')
    take, take_line = record_lines(durable, lambda r: r.get('kind') == 'take' and r.get('uuid') == c.uuid)[0]
    authentic = c.snapshots('authentic-take')
    setup(c.own(authentic), 'authentic native transcript has no own row')
    c.restore_projects(c.baseline)
    setup(not c.own(c.baseline), 'the baseline transcript holds the own row')
    leaf = [r for _, r in c.native_rows(c.baseline) if r.get('uuid') and not r.get('isSidechain')][-1]['uuid']
    c.fact(original_stdin=dict(bytes=len(line), sha256=sha(line)), live_take=take, take_line_sha256=sha(take_line), cut_leaf=leaf)
    return dict(line=line, h=h, take_line=take_line, take_seq=take['seq'], leaf=leaf, released=released, durable=durable)


def durable_take_row_cut(c):
    """The cut of a durable take with whole-context loss. The held stdout reader stands for a
    hand-over record that waits for its sync (bridge.go's recording): while one waits, the loop acts
    on none of Claude Code's lines, yet frame bounds and transcript reads still run, and the records
    they queue become durable once that sync ends. A journal that cannot record cannot stand for
    it: there neither the undecided mark nor the take could become durable while the lines wait.
    With no state of the frame read, its bound marks it undecided after 30 s, and the read that
    starts then takes it from the own row Claude Code wrote before its model request; the held
    model response stands for a model that has not answered by then. Claude Code writes a frame's
    echo only after the model's response, which the capture records first, so no take from an
    echo can come before every response record."""
    c.prepare()
    c.frame['blocks'] = [{'type': 'text', 'text': c.token}, {'type': 'text', 'text': SECOND_BLOCK}]
    c.response_gate = threading.Event()
    released = len(c.responses)
    c.control('arm_pipe')
    wire, line = hand_over_stopped(c)
    os.kill(c.native['pid'], signal.SIGCONT)
    wait_for(c.own, 'native own row of the live delivery')
    wait_for(lambda: any(c.token in user_texts(r['body']) for r in c.requests if r['generation'] == c.gen),
             'native model request carrying the delivery')
    marks = wait_for(lambda: c.committed('undecided', uuid=c.uuid), 'durable undecided mark at the frame bound', 60)
    takes = wait_for(lambda: c.committed('take', uuid=c.uuid), 'durable take from the own row', 30)
    setup(len(takes) == 1 and takes[0][1].get('evidence') == 'row' and takes[0][1]['seq'] > marks[0][1]['seq'],
          'the bound did not lead to one take from the own row: ' + json.dumps([marks, takes]))
    answer = c.answer(wire)
    setup(answer.get('code') == 'undecided' or taken(answer), 'live delivery got neither an undecided nor a take answer: ' + repr(answer))
    setup(len(c.responses) == released, 'a model response was released after the handover')
    durable = c.crash(together=True)
    c.fact(live_answer=answer, undecided_mark=marks[0][1],
           bound_log=[l for l in c.stderr(c.gen).splitlines() if 'is undecided' in l or 'is taken' in l])
    return lost_take(c, durable, line, released)


def durable_take_loss(c):
    """durable-take-loss: a take, then whole-context loss before any model response; the restart
    hands the exact frame over once, keeps the take, and a second restart hands nothing over."""
    cut = durable_take_row_cut(c)
    c.start()
    restart, replay = replay_claim(c, cut['line'])
    require('over once more, though the journal holds a take of it' in restart, 'restart did not replay the take: ' + restart)
    require(names_this_generation(c, replay), 'replay handover does not name this generation native and capture')
    wait_for(c.own_rows, 'own row of the replayed frame')
    target = wait_for(lambda: [r for r in c.requests if r['generation'] == c.gen and c.token in user_texts(r['body'])],
                      'resumed model request carrying the replayed frame')
    row, chain = one_own_row(c, cut['leaf'])
    texts = user_texts(target[0]['body'])
    require(texts.count(c.token) == 1 and texts.count(SECOND_BLOCK) == 1 and texts.index(SECOND_BLOCK) == texts.index(c.token) + 1,
            'resumed model request changed content/block order or duplicated frame: ' + json.dumps(texts))
    require(len(c.responses) == cut['released'], 'a model response was released in the replay generation')
    no_replay_decision(c)
    durable = c.crash(together=True)
    kept = [json.loads(l) for l in durable.splitlines()]
    require(not any(r.get('kind') == 'decided' and r.get('uuid') == c.uuid for r in kept), 'the committed image holds a decided record of the attempt')
    require(not any(r.get('kind') == 'response' and r['seq'] > replay['seq'] for r in kept), 'a response record followed the replay handover')
    require(cut['take_line'] in durable.splitlines(keepends=True), 'old take record was rewritten or dropped in the replay generation')
    require(not non_takes(c, kept, cut['take_seq']), 'a non-take of the attempt was recorded after its take: ' + json.dumps(non_takes(c, kept, cut['take_seq'])))
    c.start()
    second = first_restart_line(c, 'second restart decision of the attempt')
    require('over once more' not in second, 'second restart handed the frame over again: ' + second)
    again = c.answer(c.send())
    require(taken(again), 'second restart did not answer the take: ' + repr(again))
    wait_for(lambda: c.committed('decided', uuid=c.uuid, outcome='taken'), 'durable decided taken of the second restart')
    wait_for(c.idle, 'bridge idle after the second restart')
    require(not c.appended_handovers(), 'second restart handed the frame over again')
    require(len(c.own_rows()) == 1, f'second restart left {len(c.own_rows())} own rows')
    require(not any(c.token in user_texts(r['body']) for r in c.requests if r['generation'] == c.gen),
            'second restart native received the frame')
    final = c.journal.read_bytes()
    final_rows = [json.loads(l) for l in final.splitlines()]
    require(cut['take_line'] in final.splitlines(keepends=True), 'old take record was rewritten or dropped after the second restart')
    require(not non_takes(c, final_rows, cut['take_seq']), 'a non-take of the attempt was recorded after the second restart')
    c.fact(replay_restart_log=restart, replay_answer=c.last_answer, replay_line_sha256=sha(base64.b64decode(replay['line'])),
           replay_handover=dict(seq=replay['seq'], claude_pid=replay['claude_pid'], capture_id=replay.get('capture_id')),
           own_row_uuid=row['uuid'], own_row_content=row['message']['content'], own_row_parent=row.get('parentUuid'), parent_chain=chain,
           replay_request=dict(number=target[0]['number'], sha256=target[0]['request_sha256'], user_texts=texts),
           second_restart_log=second, second_answer=again,
           attempt_records=[dict(seq=r['seq'], kind=r['kind'], outcome=r.get('outcome'), evidence=r.get('evidence'))
                            for r in final_rows if r.get('uuid') == c.uuid])
    c.crash(together=True)

    c.restore_journal(cut['durable'])
    c.restore_projects(c.baseline)
    c.start(control='take-bars-replay')
    c.last_answer = None
    refuted(c, 'take-bars-replay', 'a take the journal holds bars a replay on complete context loss',
            'a durable take with whole-context loss is handed over once more', lambda: replay_claim(c, cut['line']),
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), own_row=c.own(),
                         restart_log=c.restart_lines()))
    control_restart = c.restart_lines()
    require(control_restart and 'with its turn incomplete' in control_restart[0], 'the control did not take the attempt: ' + repr(control_restart))
    require(not c.appended_handovers() and not c.own(), 'the control delivered the frame')


def failed_read_replay(c):
    """failed-read-replay: a healthy cut, a first restart whose read fails, then a restart that reads
    a transcript without the Send and every descendant."""
    c.prepare()
    line = stopped_cut(c)
    durable = c.crash(together=True)
    coverage_preconditions(c, durable, response=False)
    cut = c.snapshots('healthy-cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')

    def read_fails():
        first = first_restart_line(c, 'first restart decision of the attempt')
        # Checked before the redelivery, which waits while a frame the restart queued cannot be
        # written for want of a native read.
        require('read of the restored transcript failed' in first, 'the first restart did not keep the attempt owed on its failed read: ' + first)
        c.last_answer = c.answer(c.send())
        require(c.last_answer.get('code') == 'transcript_unread', 'a restart whose read failed did not answer transcript_unread: ' + repr(c.last_answer))
        require(not c.appended_handovers() and not c.own(), 'a restart whose read failed handed the frame over')
        return first
    c.restore_projects(cut)
    poison(c)
    c.start()
    first = read_fails()
    c.fact(failed_read_restart_log=first, failed_read_answer=c.last_answer)
    c.crash(together=True)
    c.restore_projects(cut)
    c.start()
    replay_once_more(c, line, 'after_failed_read')
    c.crash(together=True)

    c.restore_journal(durable)
    c.restore_projects(cut)
    poison(c)
    c.start(control='failed-read-as-empty')
    c.last_answer = None
    refuted(c, 'failed-read-as-empty', 'a restart whose read failed decides the attempt on that read as on an empty transcript',
            'a restart whose read failed hands nothing over and keeps the attempt owed', read_fails,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    # The read keeps failing, so the frame the control queued is never written: its restart line is
    # the outcome.
    control_restart = c.restart_lines()
    require(control_restart and 'over once more' in control_restart[0], 'the control did not hand the frame over: ' + repr(control_restart))


def failed_read_take(c):
    """failed-read-take: a durable take with whole-context loss (durable_take_row_cut), a first
    restart whose read fails, then a restart that reads the transcript without the Send."""
    cut = durable_take_row_cut(c)
    poison(c)
    c.start()
    first = first_restart_line(c, 'first restart decision of the attempt')
    require('read of the restored transcript failed' in first, 'first restart did not decide on its failed read: ' + first)
    first_answer = c.answer(c.send())
    require(not c.appended_handovers() and not c.own(), 'a restart whose read failed handed the frame over')
    c.crash(together=True)
    c.restore_projects(c.baseline)
    c.start()
    c.fact(failed_read_restart_log=first, failed_read_answer=first_answer)
    replay_once_more(c, cut['line'], 'after_failed_read', cut['take_line'])
    c.crash(together=True)

    c.restore_journal(cut['durable'])
    c.restore_projects(c.baseline)
    poison(c)
    c.start(control='failed-read-decides-take')
    decided = wait_for(lambda: c.committed('decided', uuid=c.uuid, outcome='taken'), 'the control decides the take during the failed read')
    control_first = first_restart_line(c, 'the control restart decision')
    c.crash(together=True)
    c.restore_projects(c.baseline)
    c.start(control='failed-read-decides-take')
    c.last_answer = None
    refuted(c, 'failed-read-decides-take', "a restart whose read failed decides a take the journal holds, which bars every later replay",
            'after a failed read, a durable take with whole-context loss is handed over once more', lambda: replay_claim(c, cut['line']),
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines(),
                         failed_read_log=control_first, decided=decided[0][1]))
    restart = c.restart_lines()
    require(restart and 'a restart decided it taken' in restart[0], 'the control restart did not bar the replay on the decision: ' + repr(restart))


def failed_read_subagent(c, agent=False):
    """failed-read-subagent: a healthy cut, a first restart whose read of the main and subagent files
    fails, a later frame that restart hands over whose turn starts a subagent, then a restart that
    reads a transcript without the Send. Only subagent rows written before the first capture start
    after the Send's handover may be of a turn it began, so the Send is handed over once more. With
    agent, the frame is an agent's message, which names no Dispatch message."""
    if agent:
        del c.frame['message']
    c.prepare()
    line = stopped_cut(c)
    durable = c.crash(together=True)
    h = coverage_preconditions(c, durable, response=False)
    cut = c.snapshots('healthy-cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')
    c.restore_projects(cut)
    poison(c, subagents=True)
    c.spawn = 'CF_SPAWN'
    c.start()
    first = first_restart_line(c, 'first restart decision of the attempt')
    setup('read of the restored transcript failed' in first, 'the first restart did not keep the attempt owed on its failed read: ' + first)
    unread_answer = c.answer(c.send())
    later = dict(id='later-' + str(uuid.uuid4()), uuid=str(uuid.uuid4()), message=str(uuid.uuid4()),
                 content='CF_SPAWN a later frame', take_receipts=True)
    later_answer = c.answer(c.send(later))
    setup(taken(later_answer), 'the later frame was not taken: ' + repr(later_answer))
    rows = wait_for(lambda: (lambda found: found if len(found) >= 2 else None)(sidechain_rows(c)), 'the later turn subagent rows', 60)
    wait_for(c.idle, 'the later turn ends')
    starts = [r for _, r in c.committed('capture_start')]
    setup(starts, 'the restart committed no capture start')
    bound = instant(starts[0]['at'])
    times = [instant(r['timestamp']) for _, r in sidechain_rows(c) if r.get('timestamp')]
    setup(times and min(times) >= bound, 'a subagent row precedes the restart capture start')
    setup(min(times) >= instant(h['at']), 'a subagent row precedes the handover')
    setup(not c.appended_handovers() and not c.committed('take', uuid=c.uuid) and not c.committed('decided', uuid=c.uuid),
          'the restart whose read failed decided or handed over the Send')
    owed_at_kill = c.crash(together=True)
    shutil.rmtree(c.config / 'projects' / 'unreadable')
    at_kill = c.snapshots('after-later-turn')
    c.fact(failed_read_restart_log=first, unread_answer=unread_answer, later_frame=later, later_answer=later_answer,
           subagent_rows=len(rows), subagent_first_row=min(times), capture_start_after_handover=bound,
           handover_at=instant(h['at']), subagent_files=sorted({str(p) for p, _ in sidechain_rows(c)}))
    c.restore_projects(at_kill, unkept=True)
    c.start()
    replay_once_more(c, line, 'after_subagent_turn')
    c.crash(together=True)

    c.restore_journal(owed_at_kill)
    c.restore_projects(at_kill, unkept=True)
    c.start(control='every-subagent-row')
    c.last_answer = None
    refuted(c, 'every-subagent-row', 'every subagent row written at or after the handover counts as possible descent',
            'the Send a failed read left owed is handed over once more after a later turn started a subagent', lambda: replay_claim(c, line),
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    restart = c.restart_lines()
    require(restart and 'a sidechain file of the session holds a row' in restart[0], 'the control left the Send for another reason: ' + repr(restart))


def replay_crash(c):
    """replay-crash: a healthy cut, a replay whose Claude Code dies before any model request, then a
    restart."""
    c.prepare()
    line = stopped_cut(c)
    durable = c.crash(together=True)
    coverage_preconditions(c, durable, response=False)
    cut = c.snapshots('healthy-cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')
    c.restore_projects(cut)
    _, at_kill, lost = replay_into_stopped(c, line)
    c.start()
    replay_once_more(c, line, 'after_lost_replay')
    c.crash(together=True)

    c.restore_journal(lost)
    c.restore_projects(at_kill)
    c.start(control='lost-replay-bars')
    c.last_answer = None
    refuted(c, 'lost-replay-bars', 'an earlier replay bars every later one',
            'a replay lost before any model request is handed over once more', lambda: replay_claim(c, line),
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    restart = c.restart_lines()
    require(restart and 'a restart handed it over once more already' in restart[0], 'the control left the frame for another reason: ' + repr(restart))


def unread_turn(c):
    """Hands the frame over with the bridge's reader held and lets its turn end, so none of its
    lines is read and the journal holds no take or output of it; answers the committed image and
    its handover."""
    c.prepare()
    c.response_gate = threading.Event()
    c.control('arm_pipe')
    c.send()
    wait_for(lambda: any(c.token in json.dumps(r['body']) for r in c.requests), 'native target model request')
    c.response_gate.set()
    return wait_for(lambda: next((r for r in c.unread_stdout() or [] if r.get('type') == 'result'), None),
                    'the turn result unread in the stdout pipe', 60)


def without_answers(durable, h):
    """The committed image less every response record after the handover: the capture's witness
    then says no model answer reached Claude Code, so only what the transcript holds can bar."""
    return lines_dropping(durable, lambda r: r['kind'] == 'response' and r['seq'] > h['seq'])


def surviving_descendant(c):
    """surviving-descendant: the restored main transcript holds a row that descends from the Send
    and no row of it; the restart takes it from that descendant and hands nothing over."""
    unread_turn(c)
    durable = c.crash()
    h = coverage_preconditions(c, durable)
    authentic = c.snapshots('authentic-own')
    descendants = [r for _, r in c.native_rows(authentic) if r.get('parentUuid') == c.uuid]
    setup(c.own(authentic) and descendants, 'the transcript at the kill holds no own row or no row descending from it')
    cut = c.snapshots('descendant-only')
    drop_own_rows(c, cut)
    setup(not c.own(cut) and any(r.get('parentUuid') == c.uuid for _, r in c.native_rows(cut)), 'the cut lost the descendant or kept the own row')
    kept = without_answers(durable, h)

    def taken_from_descendant():
        restart = first_restart_line(c, 'restart decision of the attempt')
        c.last_answer = c.answer(c.send())
        require('takes attempt' in restart and 'the restored transcript holds it or a turn it began' in restart,
                'the restart did not take the attempt from its descendant: ' + restart)
        # A take that rests on a descendant has no row a sync could cover, so its line is answered
        # transcript_unread, naming the take, rather than taken.
        require(taken(c.last_answer) or c.last_answer.get('code') == 'transcript_unread' and 'took this Send' in c.last_answer.get('error', ''),
                'the redelivery was not answered as taken: ' + repr(c.last_answer))
        require(not c.appended_handovers() and not c.own(), 'the restart handed the frame over again')
        return restart
    c.restore_journal(kept)
    c.restore_projects(cut)
    c.start()
    restart = taken_from_descendant()
    decided = wait_for(lambda: c.committed('decided', uuid=c.uuid, outcome='taken'), 'durable decided taken')
    c.fact(descendant_rows=[dict(uuid=r.get('uuid'), type=r.get('type')) for r in descendants], restart_log=restart,
           answer=c.last_answer, decided=decided[0][1], takes=[r for _, r in c.committed('take', uuid=c.uuid)])
    c.crash()

    c.restore_journal(kept)
    c.restore_projects(cut)
    c.start(control='own-row-only')
    c.last_answer = None
    refuted(c, 'own-row-only', "a restart reads only the Send's own row and fold, not a row descending from it",
            'a surviving descendant decides the Send taken, with no replay', taken_from_descendant,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    wait_for(c.appended_handovers, 'the control hands the frame over', 20)


def surviving_subagent(c):
    """surviving-subagent: the Send's turn starts a subagent; the restored main transcript lacks the
    Send and its turn, while the subagent file it began survives; the restart leaves it undecided."""
    c.spawn = 'CF_SPAWN'
    c.frame['content'] = 'CF_SPAWN ' + c.token
    c.prepare()
    c.control('arm_pipe')
    c.send()
    wait_for(lambda: len(sidechain_rows(c)) >= 2, 'the subagent rows', 60)
    durable = c.crash()
    h = coverage_preconditions(c, durable)
    at_kill = c.snapshots('at-kill')
    times = [instant(r['timestamp']) for _, r in sidechain_rows(c, at_kill) if r.get('timestamp')]
    setup(times and min(times) >= instant(h['at']), 'no subagent row written after the handover survived')
    cut = c.snapshots('subagent-only')
    shutil.rmtree(cut / 'projects')
    shutil.copytree(c.baseline / 'projects', cut / 'projects')
    for sessions in (at_kill / 'projects').glob(f'*/{c.sid}'):
        shutil.copytree(sessions, cut / 'projects' / sessions.parent.name / c.sid, dirs_exist_ok=True)
    setup(not c.own(cut) and not c.fold_of(cut) and sidechain_rows(c, cut), 'the cut holds the Send or lost the subagent file')
    kept = without_answers(durable, h)

    def subagent_bars():
        c.assert_pending()
        restart = c.restart_lines()
        require(restart and 'a sidechain file of the session holds a row' in restart[0], 'undecided for another reason: ' + repr(restart))
        return restart
    c.restore_journal(kept)
    c.restore_projects(cut, unkept=True)
    c.start()
    restart = subagent_bars()
    c.fact(subagent_rows=len(times), subagent_first_row=min(times), handover_at=instant(h['at']), restart_log=restart[0],
           absent_context_answer=c.last_answer)
    c.crash()

    c.restore_journal(kept)
    c.restore_projects(cut, unkept=True)
    c.start(control='main-file-only')
    c.last_answer = None
    refuted(c, 'main-file-only', 'a restart reads only the main transcript file',
            'a surviving subagent row of the Send keeps it undecided, with no replay', subagent_bars,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    wait_for(c.appended_handovers, 'the control hands the frame over', 20)


def failed_read_pending(c):
    """failed-read-pending: a healthy cut whose restored transcript cannot be read; the Send stays
    owed, answered transcript_unread each time, across later reads and another restart."""
    c.prepare()
    stopped_cut(c)
    durable = c.crash(together=True)
    coverage_preconditions(c, durable, response=False)
    cut = c.snapshots('healthy-cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')

    def stays_pending():
        first = first_restart_line(c, 'restart decision of the attempt')
        require('keeps attempt' in first and 'read of the restored transcript failed' in first,
                'the restart did not keep the attempt owed on its failed read: ' + first)
        answers = [c.answer(c.send())]
        c.last_answer = answers[0]
        require(answers[0].get('code') == 'transcript_unread', 'the redelivery was not answered transcript_unread: ' + repr(answers[0]))
        require(not c.appended_handovers() and not c.own(), 'a restart whose read failed handed the frame over')
        wait_for(lambda: 'the read of the restored transcript failed again' in c.stderr(), 'a later read of the restored transcript', 20)
        answers.append(c.answer(c.send()))
        require(answers[1].get('code') == 'transcript_unread', 'a later redelivery was not answered transcript_unread: ' + repr(answers[1]))
        require(not c.appended_handovers() and not c.own(), 'the restart handed the frame over after a later failed read')
        require(c.committed('owed', uuid=c.uuid), 'no durable owed mark')
        require(not any(r.get('kind') in ('take', 'decided') and r.get('uuid') == c.uuid for r in records(c.journal)),
                'a failed read decided the attempt')
        return dict(restart_log=first, answers=answers)
    c.restore_projects(cut)
    poison(c)
    c.start()
    first = stays_pending()
    c.crash(together=True)
    c.restore_projects(cut)
    poison(c)
    c.start()
    second = stays_pending()
    c.fact(first_restart=first, second_restart=second)
    c.crash(together=True)

    c.restore_journal(durable)
    c.restore_projects(cut)
    poison(c)
    c.start(control='failed-read-as-empty')
    c.last_answer = None
    refuted(c, 'failed-read-as-empty', 'a restart whose read failed decides the attempt on that read as on an empty transcript',
            'a Send whose restored transcript cannot be read stays owed, answered transcript_unread', stays_pending,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    control_restart = c.restart_lines()
    require(control_restart and 'over once more' in control_restart[0], 'the control did not hand the frame over: ' + repr(control_restart))


def capture_off(c, how):
    """capture-off-managed and capture-off-provider: a launch where no capture starts, managed
    settings that set ANTHROPIC_BASE_URL or a provider switch; a healthy cut stays undecided with
    no replay."""
    c.capture = False
    if how == 'managed':
        # The account that runs the fixture cannot write /etc/claude-code, where Claude Code reads
        # managed settings, so the helper points the bridge at the case's own; Claude Code calls the
        # provider that its environment names, as it would the one managed settings name.
        managed = c.d / 'managed'
        managed.mkdir()
        dump(managed / 'managed-settings.json', {'env': {'ANTHROPIC_BASE_URL': c.provider_url}})
        c.env = dict(CF_MANAGED_DIR=str(managed))
        why = str(managed / 'managed-settings.json') + ' sets ANTHROPIC_BASE_URL'
    else:
        # Vertex's endpoint is the provider's, and Claude Code skips Google's sign-in for it.
        c.env = dict(CLAUDE_CODE_USE_VERTEX='1', CLAUDE_CODE_SKIP_VERTEX_AUTH='1', ANTHROPIC_VERTEX_BASE_URL=c.provider_url + '/v1',
                     ANTHROPIC_VERTEX_PROJECT_ID='cf-project', CLOUD_ML_REGION='us-east5')
        why = "CLAUDE_CODE_USE_VERTEX in the bridge's environment"
    c.prepare()
    direct = c.result['generations'][0]['capture_off']
    setup(any(why in l for l in direct), 'the bridge gave another reason for the capture off: ' + repr(direct))
    line = stopped_cut(c)
    durable = c.crash(together=True)
    coverage_preconditions(c, durable, response=False)
    cut = c.snapshots('healthy-cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')

    def stays_closed():
        c.assert_pending()
        restart = c.restart_lines()
        require(restart and 'its handover names no capture' in restart[0], 'undecided for another reason: ' + repr(restart))
        return restart
    c.restore_projects(cut)
    c.start()
    restart = stays_closed()
    c.fact(capture_off=direct, restart_log=restart[0], absent_context_answer=c.last_answer,
           provider_paths=sorted({r['path'] for r in c.requests}))
    c.crash(together=True)

    c.restore_journal(durable)
    c.restore_projects(cut)
    c.start(control='replay-without-capture')
    c.last_answer = None
    refuted(c, 'replay-without-capture', 'a handover that names no capture bars nothing',
            'a healthy cut with the capture off stays undecided, with no replay', stays_closed,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    replays = wait_for(c.appended_handovers, 'the control hands the frame over', 20)
    require(base64.b64decode(replays[0]['line']) == line, 'the control replayed another line')


def abandoned_cut(c):
    """The cut of both abandoned-response rows: the model's answer to the Send's request is recorded
    in the journal's file after Claude Code died. The helper holds the sync of that answer's record
    until the native is gone, the window in which a slow sync meets Claude Code's exit; once the sync
    commits, the bridge, stopping after that exit, cancels the batch's store append, and the capture
    holds the answer. So the record is in the file alone, and the session table's row lacks it."""
    c.prepare()
    c.response_gate = threading.Event()
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, 'durable handover')
    h = c.appended_handovers()[0]
    wait_for(c.own, 'native own row of the live delivery')
    request = wait_for(lambda: next((r for r in c.requests if r['generation'] == c.gen and c.token in user_texts(r['body'])), None),
                       'native model request carrying the delivery')
    c.control('hold_response')
    c.response_gate.set()
    held = wait_for(lambda: next((e for e in records(c.g / 'seams.jsonl') if e.get('event') == 'sync_held'
                                  and any(r.get('kind') == 'response' and not r.get('auxiliary') for r in e.get('added') or [])), None),
                    "the sync of the model answer's record held")
    native = dict(c.native)
    os.kill(native['pid'], signal.SIGKILL)
    c.event('native_sigkill', identity=native)
    wait_for(lambda: not same_process(native), 'the native reaped while its answer record waits for its sync', 15)
    c.event('native_gone_before_record', identity=native)
    c.control('release_response')
    recorded = wait_for(lambda: [r for _, r in c.committed('response') if r['seq'] > h['seq'] and not r.get('auxiliary')
                                 and r.get('capture_id') == h.get('capture_id')], "durable record of the abandoned model answer")
    holding = wait_for(lambda: next((l for l in c.stderr().splitlines() if 'holding the answer, since the journal did not record its batch' in l), None),
                       'the capture holding the abandoned answer')
    durable = c.crash(stored=False)
    physical = c.journal.read_bytes()
    coverage_preconditions(c, physical)
    setup(not model_answers([json.loads(l) for l in durable.splitlines()], h['seq']), "the session table's row holds the abandoned answer's record")
    setup(c.own(), 'the transcript at the kill holds no own row')
    answer = next(e['message_id'] for e in c.responses if e['number'] == request['number'])
    c.fact(held_records=[dict(seq=r.get('seq'), request=r.get('request'), bytes=r.get('bytes')) for r in held['added'] if r.get('kind') == 'response'],
           abandoned_records=[dict(seq=r['seq'], request=r['request'], final=r.get('final'), bytes=r.get('bytes')) for r in recorded],
           capture_log=holding, abandoned_message_id=answer)
    return dict(h=h, durable=durable, physical=physical, answer=answer)


def abandoned_response_relaunch(c):
    """abandoned-response-relaunch: abandoned_cut, then a relaunch into the same pod, whose disk keeps
    the journal's file with the abandoned answer's record, which the bridge's open sends the session
    table, and a transcript without the Send, as Claude Code's dropped append of its row leaves it;
    the restart leaves the Send undecided and logs the model response of its capture after the
    handover as why."""
    cut = abandoned_cut(c)
    h = cut['h']
    c.restore_projects(c.baseline)

    def stays_undecided():
        c.assert_pending()
        restart = c.restart_lines()
        require(restart and 'a model response of its capture after its handover' in restart[0], 'undecided for another reason: ' + repr(restart))
        return restart
    c.start(relaunch=True)
    restart = stays_undecided()
    c.fact(restart_log=restart[0], absent_context_answer=c.last_answer)
    c.crash()

    c.restore_journal(without_answers(cut['physical'], h))
    c.restore_projects(c.baseline)
    c.start(relaunch=True)
    c.last_answer = None
    refuted(c, 'remove-abandoned-response', "the abandoned answer's records removed from the journal's file and row",
            'a Send whose answer was recorded and never reached Claude Code stays undecided, with no replay', stays_undecided,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    replays = wait_for(c.appended_handovers, 'the control hands the frame over', 20)
    require(replays[0]['line'] == h['line'], 'the control replayed another line')


def abandoned_response_fresh(c):
    """abandoned-response-fresh: abandoned_cut, then the fresh workspace a replacement pod starts in,
    whose restore of the journal from the session table lacks the abandoned answer's record, with a
    transcript without the Send; the restart hands the Send over once more, its turn writes one row
    of it, and the abandoned answer reaches no Claude Code."""
    cut = abandoned_cut(c)
    h = cut['h']
    line = base64.b64decode(h['line'])
    c.restore_projects(c.baseline)

    def one_safe_handover():
        restart, replay = replay_claim(c, line)
        require('over once more' in restart, 'the restart did not hand the frame over once more: ' + restart)
        require(names_this_generation(c, replay), 'replay handover does not name this generation native and capture')
        wait_for(c.own_rows, 'own row of the frame handed over once more')
        wait_for(c.idle, 'the replayed turn ends')
        one_own_row(c)
        forwarded = [r for _, r in c.native_rows() if r.get('type') == 'assistant' and (r.get('message') or {}).get('id') == cut['answer']]
        require(not forwarded, 'the abandoned answer reached Claude Code: ' + json.dumps(forwarded)[:1000])
        return restart, replay
    restored = sha(next((c.baseline / 'projects').glob(f'*/{c.sid}.jsonl')).read_bytes())
    c.start()
    files = {f['path']: f['sha256'] for f in c.result['generations'][-1]['launcher_restore']['files']}
    require(restored in files.values() and not c.own(c.baseline), "the launcher's restore did not bring back a transcript that lacks the Send")
    restart, replay = one_safe_handover()
    c.fact(restart_log=restart, replay_seq=replay['seq'], replay_answer=c.last_answer, own_rows=len(c.own_rows()))
    c.crash()

    c.restore_journal(cut['durable'])
    c.restore_projects(c.baseline)
    c.start(control='false-take-absent-context')
    c.last_answer = None
    refuted(c, 'false-take-absent-context', "a restart reads the held answer's absence as a take",
            "a Send whose answer's record never reached the session table is handed over once more", one_safe_handover,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    control_restart = c.restart_lines()
    require(control_restart and 'takes attempt' in control_restart[0], 'the control did not take the Send: ' + repr(control_restart))


HOOK = '''import json, os, sys, time
event = json.load(sys.stdin)
with open({runs!r}, 'a') as runs:
    runs.write(json.dumps(dict(prompt=event.get('prompt'), session=event.get('session_id'), pid=os.getpid(), at=time.time())) + '\\n')
deadline = time.monotonic() + 90
while os.path.exists({hold!r}) and time.monotonic() < deadline:
    time.sleep(0.05)
'''


def foreign_hook(c):
    """foreign-hook: the person's own settings install a UserPromptSubmit hook; it runs on the Send,
    and the kill comes while it runs, before any model request; the restart hands the frame over
    once, its handover record states the hook's second run, and the hook runs again."""
    runs, hold = c.d / 'hook-runs.jsonl', c.d / 'hook-hold'
    (c.d / 'hook.py').write_text(HOOK.format(runs=str(runs), hold=str(hold)))
    settings = c.config / 'settings.json'
    dump(settings, {'hooks': {'UserPromptSubmit': [{'hooks': [{'type': 'command', 'command': 'python3 ' + shlex.quote(str(c.d / 'hook.py')),
                                                               'timeout': 120}]}]}})
    rerun = str(settings) + ' names a UserPromptSubmit hook'

    def hook_runs():
        return [r for r in records(runs) if c.token in (r.get('prompt') or '')]
    c.prepare()
    c.tool = True
    c.frame['blocks'] = [{'type': 'text', 'text': c.token}, {'type': 'text', 'text': SECOND_BLOCK}]
    hold.touch()
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, 'durable handover')
    line = base64.b64decode(c.appended_handovers()[0]['line'])
    wait_for(hook_runs, 'the hook runs on the Send')
    setup(not any(c.token in user_texts(r['body']) for r in c.requests), 'the Send reached the model before the kill')
    durable = c.crash(together=True)
    hold.unlink()
    coverage_preconditions(c, durable, response=False)
    at_kill = c.snapshots('at-kill')
    cut = at_kill if not c.own(at_kill) else c.baseline
    first_runs = hook_runs()
    setup(len(first_runs) == 1, f'the hook ran {len(first_runs)} times on the Send before the kill')

    def replays_with_rerun():
        restart, replay = replay_claim(c, line)
        require(replay.get('reason') == rerun, "the replay's handover record does not state the hook's second run: " + repr(replay.get('reason')))
        return restart, replay
    c.restore_projects(cut)
    c.start()
    restart, replay = replays_with_rerun()
    wait_for(lambda: c.effects() == 1, 'the replayed turn runs its tool once')
    wait_for(c.idle, 'the replayed turn ends')
    row, _ = one_own_row(c)
    second_runs = hook_runs()
    require(len(second_runs) == 2, f'the hook ran {len(second_runs)} times on the Send, not twice')
    logged = [l for l in c.stderr().splitlines() if 'runs a UserPromptSubmit hook Legion does not own a second time' in l and c.uuid in l]
    require(logged, "the bridge did not log the hook's second run")
    c.fact(hook_runs=second_runs, own_row_at_kill=c.own(at_kill), restart_log=restart, replay_reason=replay.get('reason'),
           rerun_log=logged[0], replay_answer=c.last_answer, own_row_uuid=row['uuid'], effects=c.effects())
    c.crash(together=True)

    c.restore_journal(durable)
    c.restore_projects(cut)
    c.start(control='hook-rerun-unrecorded')
    c.last_answer = None
    refuted(c, 'hook-rerun-unrecorded', "a replay's handover record leaves out the hook Legion does not own",
            "the replay of a Send under another's UserPromptSubmit hook states the hook's second run", replays_with_rerun,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))


# The requests Claude Code sends through the capture whose answers carry no model output, which
# the capture tells apart by method and path, and a model call for comparison.
AUXILIARY = {
    'count-tokens': ('POST', '/v1/messages/count_tokens', {'model': 'claude-sonnet-4-5', 'messages': [{'role': 'user', 'content': 'CF_COUNT'}]}),
    'models': ('GET', '/v1/models', None),
    'me': ('GET', '/v1/me', None),
    'oauth': ('POST', '/v1/oauth/token', {}),
}
MODEL_CALL = ('POST', '/v1/messages', {'model': 'claude-sonnet-4-5', 'max_tokens': 16, 'messages': [{'role': 'user', 'content': 'CF_SIDE_CALL'}]})


def answered_through_capture(c, call, after, auxiliary):
    """Sends call through the capture and waits for its answer's records after seq after."""
    seen = {r['seq'] for _, r in c.committed('response')}
    through_capture(c, *call)
    return wait_for(lambda: [r for _, r in c.committed('response') if r['seq'] > after and r['seq'] not in seen
                             and bool(r.get('auxiliary')) == auxiliary], 'durable record of the answer through the capture')


def auxiliary(c, kind):
    """auxiliary-<kind>: a healthy cut after which one answer goes through the capture before the
    kill: an auxiliary one is replayed once, a model answer bars the replay."""
    model = kind == 'model-answer'
    c.prepare()
    c.tool = True
    line = stopped_cut(c)
    h_seq = c.appended_handovers()[0]['seq']
    recorded = answered_through_capture(c, MODEL_CALL if model else AUXILIARY[kind], h_seq, not model)
    durable = c.crash(together=True)
    h = coverage_preconditions(c, durable, response=model)
    cut = c.snapshots('cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')
    c.restore_projects(cut)
    c.start()
    if model:
        def bars():
            c.assert_pending()
            restart = c.restart_lines()
            require(restart and 'a model response of its capture after its handover' in restart[0], 'undecided for another reason: ' + repr(restart))
            return restart
        restart = bars()
        c.fact(recorded=[dict(seq=r['seq'], request=r['request'], auxiliary=r.get('auxiliary')) for r in recorded],
               restart_log=restart[0], absent_context_answer=c.last_answer)
        c.crash(together=True)
        c.restore_journal(without_answers(durable, h))
        c.restore_projects(cut)
        c.start()
        c.last_answer = None
        refuted(c, 'remove-model-answer', "the model answer's records removed from the restored journal",
                'a model answer after the handover bars the replay', bars,
                lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
        wait_for(c.appended_handovers, 'the control hands the frame over', 20)
        return
    restart, replay = replay_claim(c, line)
    require('over once more' in restart, 'the restart did not hand the frame over once more: ' + restart)
    wait_for(lambda: c.effects() == 1, 'the replayed turn runs its tool once')
    wait_for(c.idle, 'the replayed turn ends')
    row, _ = one_own_row(c)
    c.fact(recorded=[dict(seq=r['seq'], request=r['request'], auxiliary=r.get('auxiliary')) for r in recorded],
           restart_log=restart, replay_answer=c.last_answer, own_row_uuid=row['uuid'], effects=c.effects())
    c.crash(together=True)
    c.restore_journal(durable)
    c.restore_projects(cut)
    c.start(control='auxiliary-counted')
    c.last_answer = None
    refuted(c, 'auxiliary-counted', "recovery's witness counts an auxiliary answer's record as a model answer's",
            f'a healthy cut after a {kind} answer is handed over once', lambda: replay_claim(c, line),
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    control_restart = c.restart_lines()
    require(control_restart and 'a model response of its capture after its handover' in control_restart[0],
            'the control left the frame for another reason: ' + repr(control_restart))


def rewritten(c, inode):
    """Sends filler frames until the journal's own rewrite, after every 256 appends, replaces its file
    of inode, and answers the records of the file it renamed in place, which hold what it kept. Each
    start replaces the file too, keeping every record, so only a rewrite of a later file counts."""
    for n in range(120):
        if c.journal.stat().st_ino != inode:
            break
        filler = dict(id=f'filler-{n}', uuid=str(uuid.uuid4()), message=str(uuid.uuid4()), content=f'CF_FILLER_{n}', take_receipts=True)
        setup(taken(c.answer(c.send(filler))), f'filler {n} not taken')
        wait_for(c.idle, f'filler {n} turn end')
    setup(c.journal.stat().st_ino != inode, 'no journal rewrite after 120 filler frames')
    return records(c.journal)


def auxiliary_rewrite(c):
    """auxiliary-rewrite: a healthy cut after which an auxiliary answer and then a model answer go
    through the capture; the restart leaves the Send undecided, the journal's own rewrite keeps the
    model answer's record, and a restart after it still hands nothing over."""
    c.prepare()
    stopped_cut(c)
    h_seq = c.appended_handovers()[0]['seq']
    aux = answered_through_capture(c, AUXILIARY['count-tokens'], h_seq, True)
    model = answered_through_capture(c, MODEL_CALL, h_seq, False)
    durable = c.crash(together=True)
    h = coverage_preconditions(c, durable)
    first_model = min(r['seq'] for r in model)
    setup(max(r['seq'] for r in aux) < first_model, 'the auxiliary record does not come before the model answer')
    cut = c.snapshots('cut')
    setup(not c.own(cut), 'cut transcript already holds the frame')

    def bars():
        c.assert_pending()
        restart = c.restart_lines()
        require(restart and 'a model response of its capture after its handover' in restart[0], 'undecided for another reason: ' + repr(restart))
        return restart

    def across_rewrite(control=None):
        c.restore_journal(durable)
        c.restore_projects(cut)
        c.start(control=control)
        first = bars()
        kept = rewritten(c, c.journal.stat().st_ino)
        c.crash(together=True)
        c.start(control=control)
        return first, kept
    first, kept = across_rewrite()
    responses = [r for r in kept if r.get('kind') == 'response' and r.get('capture_id') == h.get('capture_id') and r['seq'] > h['seq']]
    require([r['seq'] for r in responses] == [first_model],
            "the rewrite did not keep exactly the model answer's first record: " + json.dumps([dict(seq=r['seq'], auxiliary=r.get('auxiliary')) for r in responses]))
    second = bars()
    c.fact(auxiliary_seqs=[r['seq'] for r in aux], model_seqs=[r['seq'] for r in model], first_restart_log=first[0],
           kept_after_rewrite=[r['seq'] for r in responses], second_restart_log=second[0])
    c.crash(together=True)

    c.last_answer = None

    def under_control():
        across_rewrite('first-response-kept')
        bars()
    refuted(c, 'first-response-kept', "the journal's rewrite keeps the first response record after a handover, whatever its kind",
            'an auxiliary record first and a model answer after keep the Send closed across a rewrite and a restart', under_control,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines()))
    wait_for(c.appended_handovers, 'the control hands the frame over after the rewrite', 20)


AUX_FIRST_HANDOFFS = 20


def aux_first(c):
    """aux-first: many handoffs in one session under a launch's own environment, each classified
    by the response records that follow it before its turn's first model answer: what a healthy
    cut in that window finds. A model answer there (a title call, any path the capture does not
    know) bars the replay; an auxiliary one does not."""
    # A Legion launch leaves Claude Code's nonessential traffic on, which is what the row counts.
    c.env = dict(CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=None)
    c.prepare()
    frames = []
    for n in range(AUX_FIRST_HANDOFFS):
        frame = dict(id=f'aux-first-{n}', uuid=str(uuid.uuid4()), message=str(uuid.uuid4()), content=f'CF_AUX_FIRST_{n}', take_receipts=True)
        setup(taken(c.answer(c.send(frame))), f'handoff {n} not taken')

        def ended():
            # The journal rewrites itself after 256 appends, dropping a settled handoff's records;
            # reading its file while the turn runs keeps each of them.
            c.commits()
            return c.idle()
        wait_for(ended, f'handoff {n} turn end')
        frames.append(frame)
    appended = [r for e in c.commits() for r in e.get('added') or []]
    by_number = {r['number']: r for r in c.requests}
    kinds = {e['message_id']: e['kind'] for e in c.responses}
    requests = {}
    for r in appended:
        if r.get('kind') == 'response':
            item = requests.setdefault(r['request'], dict(first=r['seq'], auxiliary=bool(r.get('auxiliary')), messages=set()))
            if r.get('message_id'):
                item['messages'].add(r['message_id'])

    def kind_of(item):
        if item['auxiliary']:
            return 'auxiliary'
        found = [kinds[m] for m in item['messages'] if m in kinds]
        return found[0] if found else 'model-unknown-path'
    handoffs = []
    for frame in frames:
        h = next(r for r in appended if r.get('kind') == 'handover' and r.get('uuid') == frame['uuid'])
        mains = [n for n, item in requests.items() if any(m.startswith('msg_fixture_') and frame['content'] in user_texts(
            by_number[int(m.rsplit('_', 1)[1])]['body']) and by_number[int(m.rsplit('_', 1)[1])]['body'].get('tools') for m in item['messages'])]
        setup(mains, f"no model answer of handoff {frame['id']}'s turn was recorded")
        turn_first = min(requests[n]['first'] for n in mains)
        window = sorted((item['first'], kind_of(item)) for n, item in requests.items() if h['seq'] < item['first'] < turn_first)
        handoffs.append(dict(id=frame['id'], handover_seq=h['seq'], turn_first_answer_seq=turn_first, before_turn=[k for _, k in window]))
    barred = [x for x in handoffs if any(k != 'auxiliary' for k in x['before_turn'])]
    auxiliary_only = [x for x in handoffs if x['before_turn'] and all(k == 'auxiliary' for k in x['before_turn'])]
    c.fact(handoffs=handoffs, count=len(handoffs), barred_by_a_model_answer=len(barred),
           auxiliary_only=len(auxiliary_only), clear=len(handoffs) - len(barred) - len(auxiliary_only),
           title_calls=sum(k == 'title' for x in handoffs for k in x['before_turn']),
           other_requests=sorted({(o['method'], o['path']) for o in c.others}))


REFUSE = '''import json, os, sys, time
event = json.load(sys.stdin)
prompt = event.get('prompt') or ''
with open({runs!r}, 'a') as runs:
    runs.write(json.dumps(dict(prompt=prompt, pid=os.getpid(), at=time.time())) + '\\n')
if {token!r} in prompt and os.path.exists({once!r}):
    os.unlink({once!r})
    sys.stderr.write('CF_REFUSED_BY_HOOK\\n')
    sys.exit(2)
deadline = time.monotonic() + 90
while {token!r} in prompt and os.path.exists({hold!r}) and time.monotonic() < deadline:
    time.sleep(0.05)
'''


def own_turn_with_hook(c, folds, timeout=None):
    """Installs REFUSE as a UserPromptSubmit hook of the person's own settings: while hook-refuse-once
    exists, it refuses the first input of the target's words, and while hook-hold exists, it holds
    every later one. Then starts Claude Code's own turn P1, the turn after a background task, whose
    first folds answers keep it in a tool call, with the bridge's reader held. Answers the hook's
    files and P1's first model request, which waits at the provider's gate."""
    runs, once, hold = c.d / 'hook-runs.jsonl', c.d / 'hook-refuse-once', c.d / 'hook-hold'
    (c.d / 'refuse.py').write_text(REFUSE.format(runs=str(runs), token=c.token, once=str(once), hold=str(hold)))
    hook = {'type': 'command', 'command': 'python3 ' + shlex.quote(str(c.d / 'refuse.py'))}
    if timeout:
        hook['timeout'] = timeout
    dump(c.config / 'settings.json', {'hooks': {'UserPromptSubmit': [{'hooks': [hook]}]}})
    c.prepare()
    c.background = True
    bg = dict(id='bg-start', uuid=str(uuid.uuid4()), content='CF_START_BG')
    setup(taken(c.answer(c.send(bg))), 'background starter not taken')
    wait_for(c.idle, 'background starter turn end')
    c.background = False
    before = len(c.requests)
    c.response_gate = threading.Event()
    c.fold_tool = folds
    c.control('arm_pipe')
    own = wait_for(lambda: next((r for r in c.requests[before:] if r['body'].get('tools')), None), "Claude Code's own turn P1 asks its model")
    return runs, once, hold, before, own


def descent(rows):
    """The chain of ancestors of a transcript row, by parentUuid, from the row itself up."""
    parents = {r['uuid']: r.get('parentUuid') for r in rows if r.get('uuid')}

    def chain(at):
        seen = []
        while at and at not in seen:
            seen.append(at)
            at = parents.get(at)
        return seen
    return chain


def refused_fold(c):
    """refused-fold: the Send D2 is handed over into Claude Code's own running turn P1, the turn
    after a background task, with the bridge's reader held as in fold-attachment; a UserPromptSubmit
    hook of the person's own settings refuses D2 once, P1's output follows D2's handover, and
    nothing descends from D2. With the transcript as Claude Code left it, which holds the hook's
    drop of D2, the restart does not take D2 from P1's output, and D2 gets one safe handoff: it is
    handed over once and its turn writes one row of it."""
    runs, once, _, _, own = own_turn_with_hook(c, folds=1)
    once.touch()
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, "D2's durable handover during P1")
    h = c.appended_handovers()[0]
    c.response_gate.set()
    wait_for(lambda: not once.exists(), 'the hook refuses D2', 30)
    result = wait_for(lambda: next((r for r in c.unread_stdout() or [] if r.get('type') == 'result'), None), "P1's result unread in the stdout pipe", 60)
    durable = c.crash()
    coverage_preconditions(c, durable)
    authentic = c.snapshots('authentic-at-kill')
    rows = [row for _, row in c.native_rows(authentic)]
    chain = descent(rows)
    drops = [r for r in rows if r.get('type') == 'queue-operation' and r.get('commandUuid') == c.uuid]
    after = [r for r in rows if r.get('type') == 'assistant' and r.get('timestamp') and instant(r['timestamp']) > instant(h['at'])]
    setup(after, "no output of P1 follows D2's handover")
    setup(not c.own(authentic) and not c.fold_of(authentic) and not any(r.get('parentUuid') == c.uuid for r in rows),
          'a row of D2 or descending from it survived')
    setup(all(c.uuid not in chain(r['uuid']) for r in after), "P1's output descends from D2")
    setup(drops, 'the transcript holds no drop of D2, so no positive non-take evidence')
    c.restore_projects(authentic)

    def safe_handoff():
        restart = first_restart_line(c, 'restart decision of D2')
        require('takes attempt' not in restart, "the restart took D2 from P1's output: " + restart)
        c.last_answer = c.answer(c.send())
        require(not c.committed('decided', uuid=c.uuid, outcome='taken'), 'the restart recorded D2 taken')
        try:
            wait_for(c.appended_handovers, "D2's handoff after the restart", 20)
        except TimeoutError:
            raise AssertionError("D2 was not handed over after the restart, though the transcript holds the hook's drop of it and "
                                 'nothing descending from it; the restart logged: ' + restart) from None
        wait_for(c.own, "D2's own row")
        wait_for(c.idle, "D2's turn ends")
        require(len(c.appended_handovers()) == 1, f'D2 was handed over {len(c.appended_handovers())} times after the restart')
        require(len(c.own_rows()) == 1, f'the transcript holds {len(c.own_rows())} rows of D2')
        return restart
    c.fact(p1_request=own['number'], p1_result=dict(subtype=result.get('subtype'), uuids=result.get('user_message_uuids')),
           drop_rows=drops, p1_rows_after_handover=[dict(uuid=r['uuid'], chain=chain(r['uuid'])) for r in after],
           hook_runs=records(runs))
    c.start()
    restart = safe_handoff()
    c.fact(restart_log=restart, handoff_answer=c.last_answer)
    c.crash()

    c.restore_journal(durable)
    c.restore_projects(authentic)
    c.start(control='output-takes')
    c.last_answer = None
    refuted(c, 'output-takes', "a restart takes an attempt the journal holds output or a model response after",
            "a frame another turn's output follows, refused by a hook, is not taken from that output", safe_handoff,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines(),
                         decided_taken=[r for _, r in c.committed('decided', uuid=c.uuid, outcome='taken')]))
    require(any('takes attempt' in l for l in c.restart_lines()), 'the control did not take D2: ' + repr(c.restart_lines()))
    c.crash()

    c.restore_journal(durable)
    c.restore_projects(authentic)
    c.start(control='hook-removal-decides-nothing')
    c.last_answer = None
    refuted(c, 'hook-removal-decides-nothing', "a restart decides nothing on a hook's removal of a Send from Claude Code's queue",
            "a frame a hook removed, which nothing descends from, gets one safe handoff after the restart", safe_handoff,
            lambda: dict(answer=c.last_answer, replay_handovers=len(c.appended_handovers()), restart_log=c.restart_lines(),
                         decided=[r for _, r in c.committed('decided', uuid=c.uuid)]))
    restart = c.restart_lines()
    require(restart and 'leaves attempt' in restart[0] and 'undecided' in restart[0] and (c.last_answer or {}).get('code') == 'undecided'
            and not c.committed('decided', uuid=c.uuid), 'the control did not leave D2 undecided: ' + repr(restart) + ' ' + repr(c.last_answer))


def refused_fold_identical(c):
    """refused-fold-identical: Claude Code's own turn P1 runs after a background task, with the
    bridge's reader held. Another input X, with D2's exact words and a uuid of its own, as a
    plugin's prompt or a person's typed input would carry, goes into Claude Code's stdin first, and
    the hook drops it at P1's first fold point: the transcript then holds a dropped_by_hook removal
    naming X's uuid and a block notice that quotes D2's words. D2 is handed over after that, P1's
    output follows its handover, and the hook holds D2 at P1's next fold point until the kill, so no
    row names D2. With the transcript as Claude Code left it, the restart leaves D2 undecided: no
    handoff and no decision of it, since no drop names D2."""
    runs, once, hold, before, own = own_turn_with_hook(c, folds=2, timeout=120)
    once.touch()
    hold.touch()

    def enqueued():
        return sum(r.get('type') == 'queue-operation' and r.get('operation') == 'enqueue' for _, r in c.native_rows())

    def runs_on_words():
        return [r for r in records(runs) if c.token in (r.get('prompt') or '')]
    x_uuid = str(uuid.uuid4())
    # The bridge's own line shape, with X's uuid in place of D2's.
    x_line = json.dumps(dict(message=dict(content=[dict(text=c.token, type='text')], role='user'), type='user', uuid=x_uuid),
                        sort_keys=True, separators=(',', ':')).encode() + b'\n'
    queued = enqueued()
    stdin = os.open(f'/proc/{c.native["pid"]}/fd/0', os.O_WRONLY)
    try:
        setup(os.write(stdin, x_line) == len(x_line), "X was not written whole to Claude Code's stdin")
    finally:
        os.close(stdin)
    c.event('other_input_written', uuid=x_uuid, sha256=sha(x_line), bytes=len(x_line))
    wait_for(lambda: enqueued() > queued, "Claude Code queues X during P1's model call")
    first, c.response_gate = c.response_gate, threading.Event()
    first.set()

    def x_dropped():
        rows = [r for _, r in c.native_rows()]
        removal = [r for r in rows if r.get('type') == 'queue-operation' and r.get('operation') == 'remove' and r.get('commandUuid') == x_uuid]
        notice = [r for r in rows if r.get('type') == 'system' and c.token in json.dumps(r.get('content'))]
        return removal and notice
    wait_for(x_dropped, "the hook's drop of X at P1's first fold point", 30)
    wait_for(lambda: sum(bool(r['body'].get('tools')) for r in c.requests[before:]) >= 2, "P1's next model request waits")
    queued = enqueued()
    c.send()
    wait_for(lambda: len(c.appended_handovers()) == 1, "D2's durable handover during P1")
    h = c.appended_handovers()[0]
    wait_for(lambda: enqueued() > queued, 'Claude Code queues D2')
    c.response_gate.set()
    wait_for(lambda: len(runs_on_words()) == 2, "the hook holds D2 at P1's next fold point", 30)

    def after_handover(rows):
        return [r for r in rows if r.get('type') == 'assistant' and r.get('timestamp') and instant(r['timestamp']) > instant(h['at'])]
    wait_for(lambda: after_handover([r for _, r in c.native_rows()]), "P1's output after D2's handover")
    durable = c.crash(together=True)
    hold.unlink()
    coverage_preconditions(c, durable)
    authentic = c.snapshots('authentic-at-kill')
    rows = [row for _, row in c.native_rows(authentic)]
    chain = descent(rows)
    naming = [r for r in rows if c.uuid in json.dumps(r)]
    setup(not naming, 'a transcript row names D2: ' + json.dumps(naming)[:2000])
    removal = [r for r in rows if r.get('type') == 'queue-operation' and r.get('commandUuid') == x_uuid]
    setup(len(removal) == 1 and removal[0].get('operation') == 'remove' and removal[0].get('reason') == 'dropped_by_hook',
          "the transcript holds no hook's drop of X: " + json.dumps(removal))
    notice = [r for r in rows if r.get('type') == 'system' and c.token in json.dumps(r.get('content'))]
    setup(len(notice) == 1, f"the transcript holds {len(notice)} block notices that quote D2's words, not 1")
    after = after_handover(rows)
    setup(after, "no output of P1 follows D2's handover")
    words = runs_on_words()
    setup(len(words) == 2 and not once.exists(), f"the hook ran {len(words)} times on D2's words before the kill, not twice")
    c.restore_projects(authentic)

    def stays_unknown():
        restart = first_restart_line(c, 'restart decision of D2')
        require('takes attempt' not in restart, "the restart took D2 from P1's output: " + restart)
        c.assert_pending()
        return restart
    c.fact(p1_request=own['number'], other_input=dict(uuid=x_uuid, line_sha256=sha(x_line)), other_input_removal=removal[0],
           block_notice=notice[0], p1_rows_after_handover=[dict(uuid=r['uuid'], chain=chain(r['uuid'])) for r in after],
           hook_runs=records(runs))
    c.start()
    restart = stays_unknown()
    c.fact(restart_log=restart, absent_context_answer=c.last_answer)


# Bodies Claude Code 2.1.310 and 2.1.311 write no echo of: such a delivery is taken on its own row or
# on a result that names it alone.
TAG_BODIES = {
    'local-command-stdout': '<local-command-stdout>{token}: the person pasted this block. Reply OK only and call no tools.</local-command-stdout>',
    'bash-stdout': '<bash-stdout>{token}: the person pasted this output. Reply OK only and call no tools.</bash-stdout>',
}


def seam_events(c, kind):
    return [e for e in records(c.g / 'seams.jsonl') if e.get('event') == kind]


def take_cut(c, at_answer, hold, label):
    """The cut of both taken-* rows: an agent's message whose body Claude Code writes no echo of is
    taken on a result that names it alone, after its turn reached the model. hold is the helper's
    fault: hold_after_take holds the bridge once the store holds the take, before its answer, and the
    kill comes there; hold_take holds the take's sync, and with at_answer the kill comes at once when
    the answer reaches the fixture. Answers the journal's row at the kill, the handover and the
    takes it holds; label names the cut's facts."""
    c.new_attempt(marked=False, body=TAG_BODIES['local-command-stdout'])
    if hold:
        c.control(hold)
    wire = c.send()
    if at_answer:
        answer = c.answer(wire, 90)
        setup(answer.get('ok') is True, 'the message was not answered taken: ' + repr(answer))
        durable = c.crash(at_once=True)
    else:
        def held():
            return next((e for e in seam_events(c, 'append_held')
                         if any(r.get('kind') == 'take' and r.get('uuid') == c.uuid for r in e.get('added') or [])), None)
        event = wait_for(held, "the store's append of the take, the bridge held before its answer", 90)
        wire.sock.settimeout(0.5)
        try:
            early = wire.file.readline()
        except socket.timeout:
            early = b''
        setup(not early, 'the bridge answered before the hold: ' + repr(early))
        c.event('take_append_held', added=event.get('added'))
        durable = c.crash(at_once=True)
    rows = [json.loads(line) for line in durable.splitlines() if line.strip()]
    handover = next((r for r in rows if r.get('kind') == 'handover' and r.get('uuid') == c.uuid), None)
    setup(handover, "the journal's row holds no handover of the message")
    setup(model_answers(rows, handover['seq']), 'no model answer reached Claude Code after the handover')
    setup(not c.own(c.baseline), 'the baseline transcript holds the message')
    takes = [r for r in rows if r.get('kind') == 'take' and r.get('uuid') == c.uuid]
    c.fact(**{label: dict(attempt=c.uuid, hold=hold, at_answer=at_answer, handover_seq=handover['seq'],
                          line_sha256=sha(base64.b64decode(handover['line'])), takes=takes)})
    c.restore_projects(c.baseline)
    return durable, handover, takes


def listed_taken(c, handover):
    """The claim of both taken-* rows: before any replay or repair, the restart lists the message
    taken with its row missing, answers its redelivery taken, hands nothing over and starts no turn,
    and keeps its exact frame and a decision that its row is missing."""
    restart = first_restart_line(c, 'restart decision of the message')
    require('takes attempt' in restart and 'with its turn incomplete' in restart and 'the journal holds a take of it' in restart,
            'the restart did not list the message taken with its row missing: ' + restart)
    log = c.stderr().splitlines()
    first = next(i for i, l in enumerate(log) if restart in l)
    earlier = [l for l in log[:first] if c.uuid in l and ('over once' in l or 'repair' in l)]
    require(not earlier, 'the restart replayed or repaired the message before it listed it: ' + json.dumps(earlier))
    answer = c.answer(c.send())
    c.last_answer = answer
    require(answer.get('ok') is True, 'the redelivery was not answered taken: ' + repr(answer))
    require(not c.appended_handovers(), 'the restart handed the message over again')
    require(c.idle(), 'the restart started a turn')
    decided = [r for _, r in c.committed('decided', uuid=c.uuid, outcome='taken')]
    require(decided and not any(r.get('row_found') for r in decided), 'no decision that the taken row is missing: ' + json.dumps(decided))
    kept = [r for r in records(c.journal) if r.get('kind') == 'handover' and r.get('uuid') == c.uuid]
    require(kept and base64.b64decode(kept[-1]['line']) == base64.b64decode(handover['line']), "the journal lost the message's exact frame")
    return dict(restart=restart, redelivery=answer, decided=decided[-1], own_rows_after=len(c.own_rows()))


def taken_rows(c, at_answer):
    """taken-before-answer and taken-at-answer: a take on a result alone, a kill between the take's
    record and its answer or as the answer arrives, a restart from the journal the store kept with the
    message's row absent; then the same under answer-before-take, whose take is answered before its
    record and whose late record the helper holds, killed at the answer."""
    c.prepare()
    durable, handover, takes = take_cut(c, at_answer, None if at_answer else 'hold_after_take', 'cut')
    setup(len(takes) == 1 and takes[0].get('evidence') == 'result', 'the store does not hold one take from the result: ' + json.dumps(takes))
    c.start()
    c.fact(listed=listed_taken(c, handover))
    c.crash()
    c.result.update(control_seam='hold_take', control_why_no_release_path=(
        "the control's take record, which it writes after its answer, must stay unwritten until the kill at that answer, and a "
        "release bridge's sync of it ends long before any outside kill can be placed in it"))
    c.start(control='answer-before-take', mode='seam')
    _, handover, takes = take_cut(c, True, 'hold_take', 'control_cut')
    c.start()
    c.last_answer = None
    refuted(c, 'answer-before-take', 'the bridge answers a take before its record is durable',
            'the restart lists the message taken with its row missing', lambda: listed_taken(c, handover),
            lambda: dict(restart_log=c.restart_lines(), replay_handovers=len(c.appended_handovers()), answer=c.last_answer))


class Receipts:
    """A receipts connection as claude-envoy opens one, reading transcript_unread and rehand lines.
    It acknowledges each line as the plugin does: a rehand line at once, as the plugin does once it
    has saved the row, and every other line once read. lines keeps them all."""

    def __init__(self, c, label):
        self.c, self.lines = c, []
        self.wire = Wire(c.inbox, dict(kind='receipts', id=label, reads=['transcript_unread', 'rehand']))
        wait_for(lambda: f'receipts connection {label} opened' in c.stderr(), 'receipts connection registered')
        threading.Thread(target=self.run, daemon=True).start()

    def run(self):
        while True:
            try:
                line = self.wire.read(3600)
            except Exception:
                return
            self.c.event('receipt', line=line)
            with LOCK:
                self.lines.append(line)
            ack = dict(kind='ack', id=line.get('id'), uuid=line.get('uuid'), of=line.get('kind'))
            if line.get('kind') == 'refused':
                ack['count'] = line.get('count')
            try:
                self.wire.send(ack)
            except OSError:
                return

    def of(self, kind, attempt):
        with LOCK:
            return [line for line in self.lines if line.get('kind') == kind and line.get('uuid') == attempt]


class Turns:
    """The bridge's turns watch: the turn the bridge runs, as its inbox reports it."""

    def __init__(self, c):
        self.turn = None
        self.wire = Wire(c.inbox, dict(kind='turns', id='fixture-turns'))
        threading.Thread(target=self.run, daemon=True).start()

    def run(self):
        while True:
            try:
                state = self.wire.read(3600)
            except Exception:
                return
            self.turn = state.get('turn') if state.get('running') else None


def stop(c, turn, wait_ms):
    """Sends a person's Stop of turn, as the plugin writes it, and answers the bridge's answer."""
    line = dict(kind='stop', id='fixture-stop-' + uuid.uuid4().hex[:8], turn=turn, wait_ms=wait_ms)
    c.event('stop_request', line=line)
    wire = Wire(c.inbox, line)
    try:
        answer = wire.read(wait_ms / 1000 + 30)
    finally:
        wire.close()
    c.event('stop_answer', answer=answer)
    return answer


def enqueued(c):
    """How many inputs wait in Claude Code's queue, by its transcript's queue-operation rows: the
    enqueues less the dequeues and removals. An enqueue row of a frame carries no content."""
    ops = [r.get('operation') for _, r in c.native_rows() if r.get('type') == 'queue-operation']
    return ops.count('enqueue') - ops.count('dequeue') - ops.count('remove')


def stop_native(c):
    os.kill(c.native['pid'], signal.SIGSTOP)
    wait_for(lambda: identity(c.native['pid'])['state'] == 'T', 'Claude Code stopped')
    c.event('native_sigstop', identity=identity(c.native['pid']))


def continue_native(c):
    os.kill(c.native['pid'], signal.SIGCONT)
    c.event('native_sigcont', identity=identity(c.native['pid']))


def behind_own_turn(c):
    """Hands the target over as the next step of a Send A whose model answer takes 2.5 s while a 3 s
    background task ends: the task's notice waits for A's turn, which has no tool call to fold it
    into, so Claude Code starts the turn of its own for it as A's turn ends; the bridge hands the
    target over at A's result, and the target waits in Claude Code's queue behind that turn, whose
    model request the provider holds until release_provider. A release bridge sees Claude Code's
    own turn begin and hands nothing over while it runs, so only a step's end reaches that window.
    Answers the target's open line."""
    c.background = True
    bg = dict(id='bg-' + uuid.uuid4().hex[:8], uuid=str(uuid.uuid4()), content='CF_START_BG')
    setup(taken(c.answer(c.send(bg))), 'background starter not taken')
    wait_for(c.idle, 'background starter turn end')
    c.background = False
    time.sleep(1)
    a = later_frame()
    c.slow, c.own_gate = (a['content'], 2.5), threading.Event()
    a_wire = c.send(a)
    wait_for(lambda: any(e.get('event') == 'provider_slow' for e in records(c.d / 'timeline.jsonl')[-50:]), "A's model request", 30)
    wire = c.send()
    setup(taken(c.answer(a_wire, 60)), 'A was not taken')
    wait_for(c.appended_handovers, "the target's handover at A's end", 30)
    c.slow = None
    wait_for(lambda: any(e.get('event') == 'provider_own_turn_waiting' for e in records(c.d / 'timeline.jsonl')[-400:]),
             "Claude Code's own turn for its task asks its model", 30)
    wait_for(lambda: enqueued(c) > 0, 'Claude Code queues the target behind its own turn', 30)
    return wire


def release_provider(c):
    for name in ('response_gate', 'own_gate'):
        gate = getattr(c, name)
        setattr(c, name, None)
        if gate is not None:
            gate.set()


REOFFER_HOOK = '''import json, os, sys, time
event = json.load(sys.stdin)
prompt = event.get('prompt') or ''
with open({runs!r}, 'a') as runs:
    runs.write(json.dumps(dict(prompt=prompt[:300], pid=os.getpid(), at=time.time())) + '\\n')
for name in os.listdir({dir!r}):
    if name.startswith('refuse-') and name[len('refuse-'):] in prompt:
        os.unlink(os.path.join({dir!r}, name))
        sys.stderr.write('CF_REFUSED_BY_HOOK\\n')
        sys.exit(2)
deadline = time.monotonic() + 60
while any(n.startswith('hold-') and n[len('hold-'):] in prompt for n in os.listdir({dir!r})) and time.monotonic() < deadline:
    time.sleep(0.05)
'''


def install_refusing_hook(c):
    """A UserPromptSubmit hook of the person's own settings that refuses, once, a prompt holding the
    words of a file refuse-<words> in its directory, and removes that file; and holds a prompt holding
    the words of a file hold-<words> while that file exists."""
    hooks = c.d / 'hooks'
    hooks.mkdir()
    (c.d / 'reoffer-hook.py').write_text(REOFFER_HOOK.format(runs=str(c.d / 'hook-runs.jsonl'), dir=str(hooks)))
    dump(c.config / 'settings.json', {'hooks': {'UserPromptSubmit': [{'hooks': [
        {'type': 'command', 'command': 'python3 ' + shlex.quote(str(c.d / 'reoffer-hook.py'))}]}]}})
    return hooks


def not_taken_first(c, wire, receipts):
    """The first line's answer where Claude Code showed it left its queue unrun: not taken, or, for a
    marked line answered undecided first, its refused receipt line. Answers the drop it names."""
    first = c.answer(wire, 90)
    if first.get('code') == 'undecided':
        refused = wait_for(lambda: receipts.of('refused', c.uuid), 'the refused line of the undecided Send', 90)[0]
        return dict(answer=first, refused=refused, drop=refused.get('drop'))
    setup(not first.get('ok') and not first.get('code'), 'the first line was not answered not taken: ' + repr(first))
    return dict(answer=first, drop=first.get('drop'))


def sign_hook_block(c, receipts, hooks):
    """A UserPromptSubmit hook blocks the frame at its own turn's start."""
    refuse = hooks / ('refuse-' + c.token)
    refuse.touch()
    sign = not_taken_first(c, c.send(), receipts)
    setup(not refuse.exists(), 'the hook did not refuse the frame')
    return sign


def sign_hook_drop(c, receipts, hooks):
    """The frame waits in Claude Code's queue behind its own turn (behind_own_turn), and a
    UserPromptSubmit hook drops it at that turn's fold point: a queue-operation removal,
    dropped_by_hook, names it."""
    refuse = hooks / ('refuse-' + c.token)
    refuse.touch()
    wire = behind_own_turn(c)
    c.fold_tool = 1
    release_provider(c)
    sign = not_taken_first(c, wire, receipts)
    removal = [r for _, r in c.native_rows() if r.get('type') == 'queue-operation' and r.get('operation') == 'remove'
               and r.get('commandUuid') == c.uuid]
    setup(removal and removal[0].get('reason') == 'dropped_by_hook', "the transcript holds no hook's removal of the frame: " + json.dumps(removal))
    wait_for(c.idle, "Claude Code's own turn ends", 60)
    return dict(sign, removal=removal[0])


def sign_stop_cancel(c, receipts, hooks):
    """The frame waits in Claude Code's queue behind its own turn (behind_own_turn); a Stop's cancel
    and interrupt reach a Claude Code stopped with SIGSTOP, so the Stop answers not_taken at its bound
    and gives back what it took; then Claude Code reads the cancel and drops the frame unrun,
    cancelled true."""
    turns = Turns(c)
    wire = behind_own_turn(c)
    turn = wait_for(lambda: turns.turn, "the bridge's turn of the frame")
    stop_native(c)
    answer = stop(c, turn, 1500)
    continue_native(c)
    release_provider(c)
    setup(answer.get('outcome') == 'not_taken', 'the Stop did not answer not_taken at its bound: ' + repr(answer))
    cancelled = wait_for(lambda: [l for l in c.stderr().splitlines() if c.uuid in l and 'cancelled true' in l], 'Claude Code drops the frame at the cancel')
    turns.wire.close()
    return dict(stop=answer, cancel=cancelled[0], wire=wire)


def sign_stop_prompt_check(c, receipts, hooks):
    """An agent's message whose UserPromptSubmit hook the person's settings hold; a Stop during that
    hook ends the message's turn before its prompt is checked, which Claude Code reports with a
    result that names it with no turn and a prompt_check error."""
    turns = Turns(c)
    hold = hooks / ('hold-' + c.token)
    hold.touch()
    wire = c.send()
    wait_for(c.appended_handovers, "the message's handover")
    wait_for(lambda: any(c.token in (r.get('prompt') or '') for r in records(c.d / 'hook-runs.jsonl')), 'the hook holds the message', 30)
    turn = wait_for(lambda: turns.turn, "the bridge's turn of the message")
    answers = []
    threading.Thread(target=lambda: answers.append(stop(c, turn, 4000)), daemon=True).start()
    try:
        sign = not_taken_first(c, wire, receipts)
    finally:
        hold.unlink(missing_ok=True)
    wait_for(lambda: answers, 'the Stop answer', 30)
    wait_for(c.idle, "the stopped turn ends", 60)
    turns.wire.close()
    return dict(sign, stop=answers[0])


def reoffered_once(c, receipts, sign, redeliver):
    """The claim of every reoffer- row: after Claude Code's sign that the frame left its queue unrun,
    the frame goes to it once more under a row id of the bridge's own, after its client acknowledged
    that row where the line is marked, and runs once, under that row; its take keeps the attempt's own
    id and uuid, and the frame's own uuid is never written to that Claude Code again. redeliver is
    whether Envoy delivers the line again, as after a not-taken answer, or the bridge gives it back."""
    wire = c.send() if redeliver else sign.pop('wire')
    try:
        wait_for(lambda: len(c.appended_handovers()) >= 2, 'the frame handed over once more', 60)
    except TimeoutError:
        raise AssertionError('the frame was not handed over once more after the sign: ' + json.dumps(sign, default=str)) from None
    first, again = c.appended_handovers()[:2]
    first_uuid = json.loads(base64.b64decode(first['line']))['uuid']
    again_uuid = json.loads(base64.b64decode(again['line']))['uuid']
    require(first_uuid == c.uuid and not first.get('row_uuid'), 'the first handover was not under the attempt uuid: ' + first_uuid)
    row = again.get('row_uuid')
    require(row and row != c.uuid and again_uuid == row, f'the frame went again under {again_uuid}, not under a row id of the bridge own')
    try:
        answer = c.answer(wire, 90)
    except (socket.timeout, TimeoutError):
        raise AssertionError('the frame handed over again was never answered') from None
    c.last_answer = answer
    require(taken(answer) and answer.get('id') == c.frame['id'], 'the frame handed over again was not answered taken: ' + repr(answer))
    if c.frame.get('take_receipts'):
        rehand = receipts.of('rehand', c.uuid)
        require(rehand and rehand[0].get('row_uuid') == row, 'no rehand line announced the row: ' + json.dumps(rehand))
        if not answer.get('ok'):
            wait_for(lambda: receipts.of('settled', c.uuid), 'the settled line of the take', 60)
    else:
        # An agent's message names no Dispatch message, and its row id is told to no client, so its
        # answer names its own uuid alone (namedRow).
        require(not answer.get('row_uuid'), "the agent's message's take names a row no client was told of: " + repr(answer))
    wait_for(c.idle, "the frame's turn ends", 90)
    rows = [r for _, r in c.native_rows() if r.get('type') == 'user' and r.get('uuid') in (c.uuid, row)]
    require([r['uuid'] for r in rows] == [row] and c.token in json.dumps(rows[0].get('message')),
            'the transcript does not hold one row of the frame under the row id alone: ' + json.dumps([r.get('uuid') for r in rows]))
    # A hook's block notice may quote the words in another block; the frame's message is its own text block.
    counts = [user_texts(r['body']).count(c.frame['content']) for r in c.requests if r['generation'] == c.gen]
    require(counts and max(counts) == 1, f'a model request holds the frame {max(counts or [0])} times, not once')
    require(len(c.appended_handovers()) == 2, f'the frame was handed over {len(c.appended_handovers())} times, not twice')
    return dict(sign={k: v for k, v in sign.items() if k != 'wire'}, row=row, answer=answer, settled=receipts.of('settled', c.uuid),
                handover_seqs=[first['seq'], again['seq']])


REOFFER_SIGNS = {
    'hook-block': (sign_hook_block, True, True),
    'hook-drop': (sign_hook_drop, True, True),
    'stop-cancel': (sign_stop_cancel, True, False),
    'stop-prompt-check': (sign_stop_prompt_check, False, True),
}
REOFFER_REPEATS = 3
# The longest a row runs: steady-traffic's 60 s of Sends, its drain and its control's are the
# longest, about 15 minutes.
ROW_SECONDS = 1800


def reoffer(c, kind):
    """reoffer-<kind>: on real Claude Code, a sign that the frame left Claude Code's queue unrun, three
    times in one session; each time the frame runs once more under a row id of the bridge's own and
    never again under its own uuid. Then the same under rehand-same-uuid, which writes the frame again
    under the uuid Claude Code read."""
    make_sign, marked, redeliver = REOFFER_SIGNS[kind]
    hooks = install_refusing_hook(c)
    c.prepare()
    receipts = Receipts(c, 'fixture-reoffer')
    repeats = []
    for _ in range(REOFFER_REPEATS):
        c.new_attempt(marked=marked, rehand=marked)
        sign = make_sign(c, receipts, hooks)
        repeats.append(dict(attempt=c.uuid, **reoffered_once(c, receipts, sign, redeliver)))
    c.fact(repeats=repeats)
    c.crash()
    c.start(control='rehand-same-uuid')
    receipts = Receipts(c, 'fixture-reoffer-control')
    c.new_attempt(marked=marked, rehand=marked)
    sign = make_sign(c, receipts, hooks)
    c.last_answer = None
    refuted(c, 'rehand-same-uuid', 'the bridge writes a frame Claude Code dropped again under the uuid it read',
            'the frame runs once more under a row id of its own', lambda: reoffered_once(c, receipts, sign, redeliver),
            lambda: dict(sign={k: v for k, v in sign.items() if k != 'wire'}, answer=c.last_answer, handovers=len(c.appended_handovers()),
                         own_rows=len(c.own_rows())))


def journal_handover(c, attempt=None):
    """The newest handover of the attempt in the generation's journal file."""
    found = [r for r in records(c.journal) if r.get('kind') == 'handover' and r.get('uuid') == (attempt or c.uuid)]
    return found[-1] if found else None


def place_read_fault(c):
    """Makes every later read of the transcript fail in the live session, after its first read
    succeeded: a directory where a transcript file of the session would be."""
    c.transcript_path()
    path = c.config / 'projects' / 'unreadable' / (c.sid + '.jsonl')
    path.mkdir(parents=True)
    c.event('native_read_poison', path=str(path), live=True)


def decision_of(answer):
    """What a line's answer says the bridge decided: taken (a take answer, or transcript_unread on a
    take that stands), withdrawn, not_taken, or undecided (undecided, or transcript_unread that claims
    no take)."""
    code = answer.get('code')
    if taken(answer) or code == 'transcript_unread' and 'Claude Code took this' in (answer.get('error') or ''):
        return 'taken'
    if code == 'withdrawn':
        return 'withdrawn'
    if code in ('undecided', 'transcript_unread'):
        return 'undecided'
    if not answer.get('ok') and not code:
        return 'not_taken'
    return 'other ' + str(code)


def next_request(c, before, words):
    """The first model request after the before-th that holds words as a user text block."""
    return wait_for(lambda: next((r for r in c.requests[before:] if words in user_texts(r['body'])), None), 'the next model request', 60)


def later_frame():
    tag = uuid.uuid4().hex
    return dict(id='later-' + tag[:12], uuid=str(uuid.uuid4()), message=str(uuid.uuid4()), content='CF_LATER_' + tag,
                take_receipts=True, rehand_uuid=True)


def probe(c, label, seconds=90):
    """A later person's Send, answered taken and run within seconds; answers its model request,
    the next one."""
    frame = later_frame()
    before = len(c.requests)
    answer = c.answer(c.send(frame), seconds)
    require(taken(answer), f'the later Send after {label} was not answered taken: ' + repr(answer))
    request = next_request(c, before, frame['content'])
    wait_for(c.idle, "the later Send's turn ends", 60)
    return request


def stop_case(c, turns, kind, ms):
    """One case of stop-window: a person's Send of kind, stopped ms after its handover, or not
    stopped where ms is None, its decision compared with the next model request, a later Send's. A
    Send answered taken is in that request once, with a take record of positive evidence, one
    transcript row of its uuid and one handover; one withdrawn, not taken or undecided is not in it;
    one not taken goes to Claude Code once more when Envoy delivers it again, and the next request
    after that holds it once. Answers the case's facts and what of them breaks those rules."""
    c.new_attempt(marked=True, rehand=True, body=None if kind == 'plain' else TAG_BODIES[kind])
    content = c.frame['content']
    wire = c.send()
    handover = wait_for(lambda: journal_handover(c), "the Send's handover", 30)
    stop_answer = stop_after = None
    answers = []
    if ms is not None:
        turn = wait_for(lambda: turns.turn, "the bridge's turn of the Send", 10)
        delay = instant(handover['at']) + ms / 1000 - time.time()
        if delay > 0:
            time.sleep(delay)
        stop_after = round(time.time() - instant(handover['at']), 4)
        threading.Thread(target=lambda: answers.append(stop(c, turn, 4000)), daemon=True).start()
    answer = c.answer(wire, 90)
    if ms is not None:
        stop_answer = wait_for(lambda: answers and answers[0], 'the Stop answer', 30)
    wait_for(c.idle, "the Send's turn ends", 60)
    decision = decision_of(answer)
    request = probe(c, f'{kind} stopped at {ms} ms')
    # A stopped Send's block reaches the next request merged into the next user message, with a
    # newline added (held_blocks).
    held = held_blocks(request['body'], content)
    rows = [r for _, r in c.native_rows() if r.get('type') == 'user' and r.get('uuid') == c.uuid]
    queue = [dict(operation=r.get('operation'), reason=r.get('reason')) for _, r in c.native_rows()
             if r.get('type') == 'queue-operation' and (r.get('commandUuid') == c.uuid or c.token in json.dumps(r))]
    takes = [r for r in records(c.journal) if r.get('kind') == 'take' and r.get('uuid') == c.uuid]
    handovers = [r for r in records(c.journal) if r.get('kind') == 'handover' and r.get('uuid') == c.uuid]
    case = dict(kind=kind, stop_ms=ms, stop_after_s=stop_after, attempt=c.uuid, answer=answer, decision=decision, stop=stop_answer,
                next_request=request['number'], held_in_next_request=held, own_rows=len(rows), queue_rows=queue,
                takes=[dict(seq=r['seq'], evidence=r.get('evidence')) for r in takes], handovers=len(handovers),
                log=[l[-240:] for l in c.stderr().splitlines() if c.uuid in l or c.frame['id'] in l][-12:])
    problems = []
    if decision == 'taken':
        if held != 1:
            problems.append(f'answered taken, and the next model request holds it {held} times')
        if not takes or takes[-1].get('evidence') not in ('echo', 'row', 'result', 'fold'):
            problems.append('answered taken with no take record of positive evidence')
        if len(rows) != 1 or len(handovers) != 1:
            problems.append(f'answered taken with {len(rows)} transcript rows and {len(handovers)} handovers')
    elif decision == 'not_taken':
        if held:
            problems.append(f'answered not taken, and the next model request holds it {held} times')
        again = c.answer(c.send(), 90)
        wait_for(c.idle, "the Send's turn ends", 60)
        after = held_blocks(probe(c, f'{kind} delivered again')['body'], content)
        case.update(redelivery=again, held_after_redelivery=after)
        if not taken(again) or after != 1:
            problems.append(f'delivered again, it was answered {again} and the next request holds it {after} times')
    elif held:
        problems.append(f'answered {decision}, and the next model request holds it {held} times')
    c.event('stop_case', problems=problems, **case)
    return dict(case, problems=problems)


STOP_KINDS = ('plain', 'local-command-stdout', 'bash-stdout')
STOP_OFFSETS_MS = (0, 50, 200)


def stop_cases_hold(cases):
    broken = [f"{x['kind']} at {x['stop_ms']} ms: " + '; '.join(x['problems']) for x in cases if x['problems']]
    require(not broken, 'decisions the next model request contradicts: ' + ' | '.join(broken))


def stop_window(c):
    """stop-window: person's Sends of plain text and of each tag-shaped body, stopped 0, 50 and 200 ms
    after their handover, each decision compared with the next model request (stop_case). One case
    runs with the transcript's reads working; for the rest every read fails, so only Claude Code's
    stdout decides, and a Send of each kind that is not stopped shows its positive evidence first.
    Then the same comparison under result-never-takes, where a result that names the Send alone
    takes nothing."""
    c.prepare()
    receipts = Receipts(c, 'fixture-stop-window')
    turns = Turns(c)
    cases = [dict(stop_case(c, turns, 'plain', 50), reads='working')]
    place_read_fault(c)
    for kind in STOP_KINDS:
        cases.append(dict(stop_case(c, turns, kind, None), reads='failing'))
    for kind in STOP_KINDS:
        for ms in STOP_OFFSETS_MS:
            cases.append(dict(stop_case(c, turns, kind, ms), reads='failing'))
    decisions = sorted({x['decision'] for x in cases if x['stop_ms'] is not None})
    c.fact(stop_cases=cases, stopped_decisions=decisions,
           unrun=[d for d in ('taken', 'withdrawn', 'not_taken', 'undecided') if d not in decisions], receipts=len(receipts.lines))
    stop_cases_hold(cases)
    c.crash()
    c.start(control='result-never-takes')
    receipts = Receipts(c, 'fixture-stop-window-control')
    turns = Turns(c)
    probe(c, 'the restart')
    place_read_fault(c)
    control_cases = []

    def compared():
        control_cases.append(stop_case(c, turns, 'local-command-stdout', None))
        stop_cases_hold(control_cases)
    refuted(c, 'result-never-takes', 'a result that names a Send alone with a turn takes nothing',
            'each decision agrees with the next model request', compared, lambda: dict(cases=control_cases))


# The bridge's own slack between the end of the earlier Send's 30 s evidence bound and the handover
# record of the later Send: the loop's turn on that bound's end, then the later frame's write and
# its record's append, both timed by the bridge's clock as the records' at fields are. It was 6 ms
# in the 60.006 s gap of the head that adds a second 30 s; 1 s keeps the window clear of the
# control's 3 s gap and of that head's 60 s.
PASS_SLACK = 1.0
# The measurement error of a gap between two handovers: both times are the at fields of the
# bridge's own handover records, nanosecond RFC 3339 times of one clock, each taken as the bridge
# writes its frame, so the gap can read short of the bound by a few milliseconds of that write.
PASS_EPSILON = 0.010

def undecided_pass(c):
    """undecided-pass: the earlier Send goes into the stdin of a Claude Code stopped with SIGSTOP, so it
    reports no state of it; a later Send 3 s after is answered undecided and saved, unwritten, until
    the earlier one's 30 s evidence bound, counted from its handover, ends; then it goes past it,
    behind it in the stdin, no earlier than that bound (less PASS_EPSILON, the measurement error)
    and within PASS_SLACK after it, and the earlier one is never handed over
    again. Once Claude Code continues, the request that carries the later Send holds it once. Then
    the same under frame-bounds-one-second, whose 1 s bounds hand the later Send over below that
    window."""
    c.prepare()
    receipts = Receipts(c, 'fixture-undecided-pass')

    def claim():
        stop_native(c)
        c.new_attempt(marked=True, rehand=True)
        earlier = dict(c.frame)
        wire = c.send()
        first = wait_for(lambda: journal_handover(c), "the earlier Send's handover", 30)
        line = base64.b64decode(first['line'])
        # A Claude Code stopped soon after its start may hold the bridge's opening lines unread too.
        wait_for(lambda: peek_pipe(f'/proc/{c.native["pid"]}/fd/0')[0].endswith(line), "the earlier Send waits in the stopped Claude Code's stdin")
        time.sleep(3)
        later = later_frame()
        later_wire = c.send(later)
        answer = c.answer(wire, 45)
        require(answer.get('code') == 'undecided', 'the earlier Send was not answered undecided at its bound: ' + repr(answer))
        # The later Send waits for the next step until the earlier one is undecided; it is then saved
        # behind it and answered undecided.
        later_first = c.answer(later_wire, 30)
        require(later_first.get('code') == 'undecided', 'the later Send was not answered undecided while it waited: ' + repr(later_first))
        second = wait_for(lambda: journal_handover(c, later['uuid']), "the later Send's handover", 80)
        gap = instant(second['at']) - instant(first['at'])
        require(gap >= 30 - PASS_EPSILON, f'the later Send was handed over {gap:.3f} s after the earlier one, before its 30 s bound')
        require(gap <= 30 + PASS_SLACK, f'the later Send was handed over {gap:.3f} s after the earlier one, not within {PASS_SLACK} s of its 30 s bound')
        both = line + base64.b64decode(second['line'])
        stdin = wait_for(lambda: (lambda raw: raw if raw.endswith(both) else None)(peek_pipe(f'/proc/{c.native["pid"]}/fd/0')[0]),
                         "both Sends in order in the stopped Claude Code's stdin", 10)
        before = len(c.requests)
        continue_native(c)
        request = next_request(c, before, later['content'])
        wait_for(c.idle, 'the turns end', 90)
        settled = wait_for(lambda: receipts.of('settled', later['uuid']), "the later Send's settled line", 60)
        texts = user_texts(request['body'])
        require(texts.count(later['content']) == 1 and texts.count(earlier['content']) <= 1,
                'the request that carries the later Send holds it or the earlier one twice: ' + json.dumps(texts))
        earlier_handovers = [r for r in records(c.journal) if r.get('kind') == 'handover' and r.get('uuid') == earlier['uuid']]
        require(len(earlier_handovers) == 1, f'the earlier Send was handed over {len(earlier_handovers)} times')
        return dict(earlier=earlier['uuid'], later=later['uuid'], later_first=later_first, earlier_answer=answer, gap_s=round(gap, 3),
                    stdin_sha256=sha(stdin), request=request['number'], earlier_in_request=texts.count(earlier['content']),
                    later_settled=settled, earlier_receipts=[l for l in receipts.lines if l.get('uuid') == earlier['uuid']])
    c.fact(passed=claim())
    c.crash()
    # Under 1 s bounds a frame of a Claude Code still starting may be undecided before it reports a
    # state, so the control's generation starts with the claim's own Send.
    c.start(control='frame-bounds-one-second')
    receipts = Receipts(c, 'fixture-undecided-pass-control')
    c.last_answer = None
    refuted(c, 'frame-bounds-one-second', "a frame's evidence and pass bounds are 1 s, so later frames go past it before its 30 s bound",
            'the later Send waits for the earlier one 30 s at least', claim, lambda: dict(handovers=len(c.appended_handovers())))
    continue_native(c)


def running_turn(c):
    """running-turn: the earlier Send's turn runs a 100 s tool, a running turn: a later Send 3 s after
    waits, unrefused and unwritten, for 70 s, past the 30 s bound and its pass; a Stop then stops the
    turn, the earlier Send is taken, and the later one, unless the Stop withdrew it, goes after the
    turn's end, the next request holding the earlier one once. Then the same under
    release-during-turn, which hands queued frames over while a turn runs."""
    c.prepare()
    receipts = Receipts(c, 'fixture-running-turn')
    turns = Turns(c)

    def claim():
        c.new_attempt(marked=True, rehand=True)
        earlier = dict(c.frame)
        c.long_tool = (c.token, 100)
        wire = c.send()
        first = wait_for(lambda: journal_handover(c), "the earlier Send's handover", 30)
        wait_for(lambda: any(r.get('kind') == 'long_tool' for r in c.responses), "the earlier Send's turn runs its long tool", 60)
        time.sleep(3)
        later = later_frame()
        later_wire = c.send(later)
        time.sleep(max(0, instant(first['at']) + 70 - time.time()))
        written = journal_handover(c, later['uuid'])
        require(not written, 'the later Send was handed over during the running turn, %.1f s after the earlier one'
                % (instant(written['at']) - instant(first['at'])) if written else '')
        # A socket file that timed out cannot be read again, so readiness is asked of the socket.
        early = json.loads(later_wire.file.readline() or b'null') if select.select([later_wire.sock], [], [], 0.2)[0] else None
        require(early is None or early.get('code') == 'undecided', 'the later Send was refused while it waited: ' + repr(early))
        turn = wait_for(lambda: turns.turn, "the bridge's turn", 10)
        stopped = stop(c, turn, 4000)
        require(stopped.get('outcome') == 'stopped', 'the Stop of the running turn did not stop it: ' + repr(stopped))
        stopped_at = time.time()
        answer = c.answer(wire, 30)
        require(decision_of(answer) == 'taken', 'the earlier Send, whose turn ran, was not answered taken: ' + repr(answer))
        # The Stop withdraws a person's Send queued behind the turn it stops; one it did not withdraw
        # goes once that turn has ended. A Send answered undecided while it waited hears of either on
        # its receipts line.
        if early:
            line = wait_for(lambda: (receipts.of('refused', later['uuid']) + receipts.of('settled', later['uuid']))[:1],
                            "the later Send's receipt line", 60)[0]
            later_answer, withdrawn = dict(early=early, receipt=line), line.get('kind') == 'refused' and bool(line.get('withdrawn'))
        else:
            later_answer = c.answer(later_wire, 60)
            withdrawn = decision_of(later_answer) == 'withdrawn'
        before = len(c.requests)
        if withdrawn:
            require(not journal_handover(c, later['uuid']), 'the Stop withdrew the later Send, which was handed over')
            request = probe(c, 'the stopped turn')
            texts = user_texts(request['body'])
            require(texts.count(earlier['content']) == 1 and texts.count(later['content']) == 0,
                    'the next request after the stopped turn does not hold the earlier Send once and the withdrawn one not: ' + json.dumps(texts))
            gap = None
        else:
            second = wait_for(lambda: journal_handover(c, later['uuid']), "the later Send's handover", 30)
            require(instant(second['at']) >= stopped_at - 1, 'the later Send was handed over before the stopped turn ended')
            request = next_request(c, before, later['content'])
            wait_for(c.idle, "the later Send's turn ends", 60)
            texts = user_texts(request['body'])
            require(texts.count(earlier['content']) == 1 and texts.count(later['content']) == 1,
                    'the request that carries the later Send does not hold each Send once: ' + json.dumps(texts))
            gap = round(instant(second['at']) - instant(first['at']), 3)
        c.long_tool = None
        return dict(earlier=earlier['uuid'], later=later['uuid'], stop=stopped, earlier_answer=answer, later_answer=later_answer,
                    later_withdrawn=withdrawn, later_gap_s=gap, request=request['number'])
    c.fact(waited=claim())
    c.crash()
    c.start(control='release-during-turn')
    receipts = Receipts(c, 'fixture-running-turn-control')
    turns = Turns(c)
    probe(c, 'the restart')
    refuted(c, 'release-during-turn', 'the bridge hands a queued frame over while a turn runs',
            'the later Send waits for the running turn', claim, lambda: dict(handovers=len(c.appended_handovers())))


TRAFFIC_SECONDS = 60


def traffic(c):
    """steady-traffic: a person's Send every 1.5 s for 60 s, every fourth starting a background task,
    so Claude Code runs turns of its own for the finished tasks while Sends wait in its queue, and
    their results, which name no Send, come before those Sends' takes. No Send Claude Code takes is
    answered not taken, or refused on a receipts line; each is answered taken, at once or on its
    settled line; and none has two rows. Then the same under foreign-result-ends-step."""
    c.prepare()

    def claim():
        receipts = Receipts(c, 'fixture-traffic-' + uuid.uuid4().hex[:6])
        c.background, c.answer_delay, c.own_turn_delay = True, 1.0, 4.0
        sends, answers = [], {}

        def deliver(frame):
            wire = c.send(frame)

            def read():
                try:
                    answers[frame['id']] = c.answer(wire, 240)
                except (OSError, AssertionError) as error:
                    answers[frame['id']] = dict(fixture_wait=repr(error))
            threading.Thread(target=read, daemon=True).start()
        start = time.monotonic()
        while time.monotonic() - start < TRAFFIC_SECONDS:
            frame = later_frame()
            if len(sends) % 4 == 0:
                frame['content'] = 'CF_START_BG ' + frame['content']
            sends.append(frame)
            deliver(frame)
            time.sleep(1.5)
        wait_for(lambda: len(answers) == len(sends), 'an answer to every Send', 240)
        # Each Send's turn starts after the role plugins' hooks, about 5 s, so the queue drains well
        # after the last Send; a bridge whose turn never ends is judged on what Claude Code did by then.
        try:
            wait_for(c.idle, 'the last turn ends', 240)
            idle = True
        except TimeoutError:
            idle = False
        c.event('traffic_drained', idle=idle)
        time.sleep(10)
        rows = [r for _, r in c.native_rows()]
        log = c.stderr().splitlines()
        broken, facts = [], []
        for frame in sends:
            handed = [r for r in records(c.journal) if r.get('kind') == 'handover' and r.get('uuid') == frame['uuid']]
            ids = {frame['uuid']} | {r.get('row_uuid') for r in handed if r.get('row_uuid')}
            own = [r for r in rows if r.get('type') == 'user' and r.get('uuid') in ids]
            folded = [r for r in rows if (r.get('attachment') or {}).get('source_uuid') in ids or ids & set(r.get('mergedSendUuids') or [])]
            took = bool(own or folded)
            answer = answers[frame['id']]
            refused = receipts.of('refused', frame['uuid'])
            settled = receipts.of('settled', frame['uuid'])
            not_taken = 'fixture_wait' not in answer and decision_of(answer) == 'not_taken' or bool(refused)
            foreign = any("another turn's result" in l and frame['uuid'] in l for l in log)
            facts.append(dict(uuid=frame['uuid'], background=frame['content'].startswith('CF_START_BG'), took=took, rows=len(own),
                              folds=len(folded), answer=answer, settled=bool(settled), refused=refused, handovers=len(handed),
                              another_turns_result_first=foreign))
            if took and not_taken:
                broken.append(f"{frame['uuid']} was taken by Claude Code and answered not taken: {answer} {refused}")
            elif took and not (taken(answer) or settled):
                broken.append(f"{frame['uuid']} was taken by Claude Code and never answered taken: {answer}")
            if len(own) > 1:
                broken.append(f"{frame['uuid']} has {len(own)} rows")
        c.background, c.answer_delay, c.own_turn_delay = False, 0, 0
        return facts, broken
    facts, broken = claim()
    c.fact(traffic=facts, sends=len(facts), taken_by_claude=sum(f['took'] for f in facts),
           another_turns_result_first=sum(f['another_turns_result_first'] for f in facts))
    setup(any(f['another_turns_result_first'] for f in facts), "no Send waited while another turn's result came")
    require(not broken, 'Sends answered against what Claude Code did: ' + ' | '.join(broken))
    c.crash()
    c.start(control='foreign-result-ends-step')

    def under_control():
        control_facts, control_broken = claim()
        c.result.setdefault('control_traffic', control_facts)
        require(not control_broken, 'Sends answered against what Claude Code did: ' + ' | '.join(control_broken))
    refuted(c, 'foreign-result-ends-step', "another turn's result ends a queued Send's step, and a read that finds no row of it answers it not taken",
            'no Send that Claude Code takes is answered not taken', under_control)

def transcript_at(c):
    """The session's main transcript's path before Claude Code writes it: Claude Code names the
    project directory after its working directory, each character that is no ASCII letter or digit
    made '-'."""
    return c.config / 'projects' / re.sub(r'[^A-Za-z0-9]', '-', os.path.realpath(c.d / 'cwd')) / (c.sid + '.jsonl')


def shm_copy(c):
    return SHM / f'cf-{c.sid}.jsonl'


def fill(path):
    """Writes zeros to a new file at path until its filesystem has no page left; the bytes written."""
    written = 0
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    try:
        for size in (1 << 20, PAGE, 1):
            block = bytes(size)
            while True:
                try:
                    written += os.write(fd, block)
                except OSError as error:
                    if error.errno != errno.ENOSPC:
                        raise
                    break
    finally:
        os.close(fd)
    return written


def lose_writes(c, method):
    """Fails every append Claude Code makes to the session's transcript, while it runs, until
    kept_writes. Claude Code 2.1.310 and 2.1.311 open the transcript's path with O_APPEND for each
    batch of rows they write, so the path is made a symlink, atomically, with the file kept under a
    second name, and put back the same way: each batch between fails, and the next one appends to
    the file, which then lacks the lost batches as a file whose writes failed lacks them.

    devfull points the path at /dev/full, whose every write fails with ENOSPC. shm points it at a copy
    of the transcript on /dev/shm, a tmpfs of a bounded size, padded to a whole page and the tmpfs
    then filled, so a write fails with ENOSPC as on a full disk while a reader of the path reads the
    copy. The launcher's keeper saves no symlink (rolefile.OpenRegular), so it saves nothing of the
    transcript until the file is back."""
    path = c.transcript_path()
    aside, link = path.with_name(path.name + '.cf-aside'), path.with_name(path.name + '.cf-link')
    data = path.read_bytes()
    lost = dict(method=method, path=str(path), aside=str(aside), before_bytes=len(data), before_sha256=sha(data))
    if method == 'devfull':
        target = Path('/dev/full')
    else:
        stat = os.statvfs(SHM)
        total = stat.f_blocks * stat.f_frsize
        setup(0 < total <= 1 << 30, f'{SHM} is no tmpfs of a bounded size: {total} bytes')
        target, filler = shm_copy(c), SHM / f'cf-{c.sid}.fill'
        try:
            target.write_bytes(data + b'\n' * (-len(data) % PAGE))
            lost.update(shm_bytes=total, filler=str(filler), filler_bytes=fill(filler))
            fd = os.open(target, os.O_WRONLY | os.O_APPEND)
            try:
                os.write(fd, b'\n')
                refused = None
            except OSError as error:
                refused = error.errno
            finally:
                os.close(fd)
            setup(refused == errno.ENOSPC, f'the copy on the filled {SHM} answered a write with {refused}, not ENOSPC')
        except BaseException:
            filler.unlink(missing_ok=True)
            target.unlink(missing_ok=True)
            raise
    os.link(path, aside)
    os.symlink(target, link)
    os.replace(link, path)
    lost.update(target=str(target), began=time.time(), tasks=tasks_of(c.native['pid']))
    c.event('lost_write_begun', **lost)
    return lost


def kept_writes(c, lost):
    """Puts the transcript's file back at its path, atomically, so Claude Code's next append reaches
    it, and frees what lose_writes filled."""
    os.replace(lost['aside'], lost['path'])
    if lost['method'] == 'shm':
        Path(lost['filler']).unlink(missing_ok=True)
        shm_copy(c).unlink(missing_ok=True)
    lost.update(ended=time.time(), tasks=sorted(set(lost['tasks']) | set(tasks_of(c.native['pid']))))
    c.event('lost_write_ended', **lost)


def witnessed(c, lost, words):
    """What the generation's strace saw while lose_writes held the transcript's path: each open of
    the path that reached the target, each write and read of the target, and the failed writes that
    are Claude Code's own: made by one of its threads, on a descriptor naming the target, answered
    with an error, and holding words."""
    target = re.escape(lost['target'])
    window = [x for x in strace_calls(c.trace_file) if lost['began'] <= x['time'] <= lost['ended']]

    def on_target(call):
        return re.match(r'\d+<' + target + r'[<>]', call['args']) is not None

    def brief(call):
        return dict(tid=call['tid'], time=call['time'], call=call['name'], fd=call['args'].split(',', 1)[0], result=call['result'],
                    holds_words=words in call['args'], args_head=call['args'][:400])
    opens = [x for x in window if x['name'] in ('openat', 'open', 'creat') and json.dumps(lost['path']) in x['args']]
    writes = [x for x in window if x['name'] in WRITE_CALLS and on_target(x)]
    failed = [x for x in writes if x['result'].startswith('-1 ')]
    tasks = set(lost['tasks'])
    return dict(opens_reaching_target=[brief(x) for x in opens if re.search(r'<' + target + r'[<>]', x['result'])],
                writes=len(writes), failed=[brief(x) for x in failed],
                reads_of_target=[brief(x) for x in window if x['name'] in READ_CALLS and on_target(x)],
                native_failed=[brief(x) for x in failed if x['tid'] in tasks and words in x['args']])


def lost_write_probe(c):
    """lost-write-probe: whether each method of lose_writes fails Claude Code's own transcript write
    while it lives, on the released bridge with strace as the witness: a Send whose whole turn runs
    while the method holds the path, then a later Send once it is back, which Claude Code takes and
    whose row reaches the transcript."""
    c.prepare(trace=True)
    setup(c.transcript_path() == transcript_at(c), f'the transcript is at {c.transcript_path()}, not at {transcript_at(c)}')
    methods = {}
    # shm first: a reader of the path meanwhile reads a regular file, where /dev/full reads as zeros
    # without end.
    for method in ('shm', 'devfull'):
        c.new_attempt()
        try:
            lost = lose_writes(c, method)
        except SetupError as error:
            methods[method] = dict(refused=str(error))
            continue
        answer = error = None
        try:
            answer = c.answer(c.send())
            wait_for(lambda: any(c.token in json.dumps(r['body']) for r in c.requests), "the lost turn's model request", 60)
            wait_for(c.idle, 'the end of the turn whose rows are lost', 90)
            # Claude Code writes a turn's last rows on its own flush clock, after the turn's result.
            time.sleep(3)
        except Exception:
            error = traceback.format_exc()
        finally:
            kept_writes(c, lost)
        methods[method] = dict(answer=answer, error=error, lost=lost, witness=witnessed(c, lost, c.token), native_lives=same_process(c.native),
                               own_row=c.own(), rows_naming_words=sum(c.token in json.dumps(row) for _, row in c.native_rows()))
    c.new_attempt()
    later = c.answer(c.send())
    wait_for(c.own, "the later Send's row in the transcript", 60)
    wait_for(c.idle, 'the end of the later turn', 90)
    works = sorted(m for m, v in methods.items() if v.get('witness', {}).get('native_failed') and v['native_lives'] and not v['own_row'])
    c.fact(methods=methods, later=dict(answer=later, own_row=c.own(), native_lives=same_process(c.native)), methods_that_work=works)
    require(works, "no method failed Claude Code's own transcript write while it lived: " +
            json.dumps({m: v.get('refused') or dict(failed=len(v['witness']['failed']), native_failed=len(v['witness']['native_failed']),
                                                   lives=v['native_lives'], own_row=v['own_row']) for m, v in methods.items()}))
    require(taken(later) and same_process(c.native), "Claude Code did not go on after the lost write: " + repr(later))


# The rows of a Legion-owned recovery record: each loses a write of Claude Code's while it lives
# (lose_writes, in a traced generation of the released bridge), lets the session go on, restarts it
# as a new pod would (a kill, then the launcher's restore from the session table), and judges the
# repair that start makes through each consumer the rig reaches. A variant repeats the recovery
# after a kill during the repair (interrupted) or after the session table kept the repair's record
# and answered it with an error (unanswered); each runs that start on the helper with the seam
# OWNED_SEAMS names.
OWNED_SEAMS = {
    'interrupted': ('hold_repair', "a start writes the repair's record within microseconds of its rows, before Claude Code starts, so "
                    'no outside kill lands between the rows and the record'),
    'unanswered': ('fail_repair_store', "no outside act makes the session table keep the repair's record and answer it with an error"),
}
# The consumers the rig cannot reach, and what each needs.
OWNED_UNREACHED = {
    'live view and its reload': "Dispatch's served live view and a browser; the rig runs no Dispatch. The view reads the agent stream the "
                                "claude-envoy server publishes from the transcript (claude-transcript.ts, which reads legion.repair and "
                                'legion.display_id); its unit carrier there is no real consumer',
    'earlier history': "the same served view's history read, from the same reader",
    "Dispatch's transcript read": "a served Dispatch that asks the session's claude-envoy server for its transcript",
}


def strace_buffer(args):
    """The bytes of the buffer an strace write call shows (-s bounds them), and whether strace cut
    it short."""
    found = re.match(r'\d+<(?:[^<>]|<[^<>]*>)*>, "(.*)"(\.\.\.)?, \d+$', args, re.S)
    if not found:
        return b'', True
    return codecs.escape_decode(found.group(1).encode())[0], bool(found.group(2))


def failed_rows(c, lost):
    """The rows of each failed write Claude Code's own threads made while lose_writes held the
    path, once each, in order: its own record of each row, with the parent and branch it gave it,
    an independent source of what the repair writes back."""
    tasks, target = set(lost['tasks']), re.escape(lost['target'])
    rows, seen = [], set()
    for call in strace_calls(c.trace_file):
        if not (lost['began'] <= call['time'] <= lost['ended'] and call['tid'] in tasks and call['name'] in WRITE_CALLS
                and re.match(r'\d+<' + target + r'[<>]', call['args']) and call['result'].startswith('-1 ')):
            continue
        data, cut = strace_buffer(call['args'])
        lines = data.split(b'\n')
        for i, line in enumerate(lines):
            if cut and i == len(lines) - 1:
                break
            try:
                row = json.loads(line)
            except ValueError:
                continue
            key = row.get('uuid') or json.dumps(row, sort_keys=True)
            if key not in seen:
                seen.add(key)
                rows.append(row)
    return rows


def turn_ends(c, words, seconds=90):
    """Waits for the turn of a frame of words: its model request, a closing text answer after it,
    the bridge's word that no turn runs, and Claude Code's flush of the turn's last rows; answers
    the turn's first model request's number."""
    first = wait_for(lambda: next((r['number'] for r in c.requests if words in json.dumps(r['body'])), None),
                     "the turn's model request", 60)
    wait_for(lambda: any(x['number'] >= first and x['kind'] == 'text' for x in c.responses), "the turn's closing answer", seconds)
    wait_for(c.idle, 'the end of the turn', seconds)
    time.sleep(3)
    return first


def frame_of(words):
    """A person's Send of words, marked for receipts."""
    attempt = str(uuid.uuid4())
    return dict(id='delivery-' + attempt, uuid=attempt, message=str(uuid.uuid4()), content=words, take_receipts=True)


def lost_turn_start(c):
    """A person's Send that starts a turn whose answer calls a tool: the Send's row, the call, the
    tool's result and the closing answer, which names a message id, go in the lost write."""
    c.tool = True
    c.new_attempt()
    lost = lose_writes(c, 'shm')
    try:
        answer = c.answer(c.send())
        turn_ends(c, c.token)
    finally:
        kept_writes(c, lost)
        c.tool = False
    return dict(frames=[c.frame], lost=lost, answers=[answer])


def lost_unnamed(c):
    """A person's Send whose closing answer names no message id, as Claude Code shows an answer the
    provider gave none: the Send's row and that answer go in the lost write."""
    c.new_attempt()
    c.unnamed = c.token
    lost = lose_writes(c, 'shm')
    try:
        answer = c.answer(c.send())
        turn_ends(c, c.token)
    finally:
        kept_writes(c, lost)
        c.unnamed = None
    return dict(frames=[c.frame], lost=lost, answers=[answer])


def lost_fold(c, count=1, mixed=False):
    """Person's Sends folded into the turn Claude Code runs for its own finished background task: a
    Send A with a slow answer lets the task end during A's turn, the targets go to the bridge
    during A, and the bridge hands them over at A's result, where they wait in Claude Code's queue
    behind its own turn; that turn answers first with a tool call, so at the tool's result Claude
    Code folds each queued target in as a queued_command attachment. Claude Code's notice of the
    task, the call, the tool's result, each fold and the closing answer go in the lost write."""
    c.new_attempt()
    frames = [c.frame] + [frame_of('CF_FOLD_' + uuid.uuid4().hex) for _ in range(count - 1)]
    wire = behind_own_turn(c)
    wires = [wire] + [c.send(f) for f in frames[1:]]
    time.sleep(1)
    handed = [f['uuid'] for f in frames if any(r.get('kind') == 'handover' and r.get('uuid') == f['uuid'] for r in records(c.journal))]
    c.fact(fold_setup=dict(queued=enqueued(c), handed=handed))
    setup(len(handed) == count, f'{len(handed)} of {count} Sends were handed over before the turn they could fold into began: the released '
          'bridge hands one queued frame at a turn\'s end and none while a turn runs (bridge.go startQueued, b.turn == "")')
    c.fold_tool = 1
    lost = lose_writes(c, 'shm')
    try:
        release_provider(c)
        answers = [c.answer(w, 60) for w in wires]
        turn_ends(c, frames[0]['content'])
    finally:
        kept_writes(c, lost)
        c.fold_tool = 0
    if mixed:
        folds = [r for r in failed_rows(c, lost) if (r.get('attachment') or {}).get('type') == 'queued_command']
        c.fact(mixed_folds=[dict(uuid=r.get('uuid'), source=r['attachment'].get('source_uuid'), mode=r['attachment'].get('commandMode'))
                            for r in folds])
        setup(len(folds) >= 2, f'{len(folds)} queued_command folds reached the lost write: the second task\'s notice did not fold beside the Send')
    return dict(frames=frames, lost=lost, answers=answers)


def lost_mixed_folds(c):
    """Several folds lost in one write: the Send folded at the tool's result of Claude Code's own
    turn, and, at that same result, the notice of a second background task that ended while the tool
    ran, Claude Code's own input, folded beside it (the released bridge hands one Send per turn end,
    so two Sends cannot both wait in Claude Code's queue for one turn)."""
    c.second_bg, c.fold_sleep = True, 8
    try:
        return lost_fold(c, 1, mixed=True)
    finally:
        c.second_bg, c.fold_sleep = False, 1


def lost_killed_turn(c):
    """A turn a kill cut during its tool call, then, after the restart, the next Send: the rows
    Claude Code writes as it resumes, which close the cut call, and the next Send's rows go in one
    lost write."""
    killed = frame_of('CF_KILLED_' + uuid.uuid4().hex)
    c.long_tool = (killed['content'], 100)
    c.answer(c.send(killed))
    wait_for(lambda: any(x['kind'] == 'long_tool' for x in c.responses), "the killed turn's tool call", 60)
    time.sleep(3)
    c.crash()
    c.long_tool = None
    c.start(trace=True)
    c.fact(killed=killed)
    c.new_attempt()
    lost = lose_writes(c, 'shm')
    try:
        answer = c.answer(c.send())
        turn_ends(c, c.token)
    finally:
        kept_writes(c, lost)
    return dict(frames=[c.frame], lost=lost, answers=[answer])


def lost_task_notice(c):
    """Claude Code's own turn for a background task that ended, a turn with no hand-over: its notice
    and its answer go in the lost write."""
    c.background = True
    starter = frame_of('CF_START_BG ' + uuid.uuid4().hex)
    setup(taken(c.answer(c.send(starter))), 'background starter not taken')
    c.own_gate = threading.Event()
    wait_for(c.idle, 'background starter turn end')
    c.background = False
    wait_for(lambda: any(e.get('event') == 'provider_own_turn_waiting' for e in records(c.d / 'timeline.jsonl')[-400:]),
             "Claude Code's own turn for its task asks its model", 60)
    lost = lose_writes(c, 'shm')
    try:
        release_provider(c)
        turn_ends(c, 'task-notification')
    finally:
        kept_writes(c, lost)
    return dict(frames=[], lost=lost, answers=[], words='task-notification')


def lost_plugin_prompt(c):
    """An agent's message sent to the session through the Envoy listener, which the claude-envoy
    server writes into the session: in a terminal session the plugin's mod submits it as a prompt
    without asUser, a turn with no hand-over. Its rows go in the lost write."""
    words = 'CF_CARD_' + uuid.uuid4().hex
    lost = lose_writes(c, 'shm')
    try:
        body = json.dumps(dict(target_session=c.sid, message=words, source='agent', idempotency_key=words)).encode()
        request = urllib.request.Request(c.args.envoy_url + '/v1/messages/send', data=body, method='POST', headers={
            'Authorization': 'Bearer ' + c.args.envoy_token_file.read_text().strip(), 'Content-Type': 'application/json'})
        try:
            with urllib.request.urlopen(request, timeout=30) as reply:
                sent = dict(status=reply.status, body=reply.read().decode()[:500])
        except urllib.error.HTTPError as error:
            raise SetupError(f'the listener refused the send: {error.code} {error.read().decode(errors="replace")[:500]}')
        c.fact(card=dict(words=words, sent=sent))
        turn_ends(c, words)
    finally:
        kept_writes(c, lost)
    handed = [r for r in records(c.journal) if r.get('kind') == 'handover' and words in (r.get('line') or '')]
    setup(not handed, "in a Legion launch the claude-envoy server writes an agent's message into the bridge's inbox "
          '(envoy-channel-server.ts, notifier = inbox ?? claude.show), so the bridge hands it over and records it, and no plugin '
          f'prompt without asUser runs: handover {handed[0].get("uuid") if handed else None}')
    return dict(frames=[], lost=lost, answers=[], words=words)


OWNED_FIXTURES = {
    'turn-start': lost_turn_start,
    'unnamed-answer': lost_unnamed,
    'fold': lost_fold,
    'folds': lost_mixed_folds,
    'killed-turn': lost_killed_turn,
}
# The fixtures of a turn with no hand-over, which the head does not record (decision 12(a)).
UNRECORDED_FIXTURES = {
    'task-notice': lost_task_notice,
    'plugin-prompt': lost_plugin_prompt,
}


def conversation(body):
    """The model request's conversation as (role, block type, words) per block: a text block's
    text, a tool call's id, a tool result's call id."""
    out = []
    for message in body.get('messages', []):
        content = message.get('content')
        for block in [dict(type='text', text=content)] if isinstance(content, str) else content or []:
            kind = block.get('type')
            words = block.get('text') if kind == 'text' else block.get('id') if kind == 'tool_use' else block.get('tool_use_id')
            out.append((message.get('role'), kind, words or ''))
    return out


def results_of(row):
    content = (row.get('message') or {}).get('content')
    return [b for b in content if isinstance(b, dict) and b.get('type') == 'tool_result'] if isinstance(content, list) else []


def row_kind(row, targets):
    """How a row of the lost write comes back, if the repair brings it: 'fold', a queued_command
    attachment of a target, under a uuid of Legion's own; 'cut', the result Claude Code writes for a
    call a kill cut, under a uuid of Legion's own; 'row', a conversation row under its own uuid; or
    None, a row Claude Code never shows on its stdout."""
    attachment = row.get('attachment') or {}
    if row.get('type') == 'attachment' and attachment.get('type') == 'queued_command' and attachment.get('source_uuid') in targets:
        return 'fold'
    if row.get('isSidechain') or row.get('isMeta') or row.get('type') not in ('user', 'assistant'):
        return None
    # An answer Claude Code makes up itself as it resumes a cut turn, which it never shows.
    if row.get('type') == 'assistant' and (row.get('message') or {}).get('model') == '<synthetic>':
        return None
    results = results_of(row)
    if results and all('[Tool call interrupted' in json.dumps(b.get('content')) for b in results):
        return 'cut'
    return 'row'


def found_rows(rows, want, targets):
    """The rows of the transcript that bring want back."""
    kind = row_kind(want, targets)
    if kind == 'fold':
        source = want['attachment']['source_uuid']
        return [r for r in rows if r.get('type') == 'attachment' and (r.get('attachment') or {}).get('type') == 'queued_command'
                and (r.get('attachment') or {}).get('source_uuid') == source]
    if kind == 'cut':
        calls = {b.get('tool_use_id') for b in results_of(want)}
        return [r for r in rows if r.get('uuid') and r.get('type') == 'user' and
                (r['uuid'] == want['uuid'] or any(b.get('tool_use_id') in calls for b in results_of(r)))]
    return [r for r in rows if r.get('uuid') == want['uuid']]


def store_records(c):
    return [json.loads(line) for line in (c.row(c.journal) or b'').splitlines() if line.strip()]


def owned_live(c, frames, answers):
    """The live session after the lost write: a later Send goes on, its row reaches the transcript
    on a parent the transcript lacks, its model request carries the lost turn from Claude Code's
    memory, and the lost Send gets no settled line, its row in no synced transcript. Answers the
    later Send and its model request's conversation, Claude Code's own rendering of the lost turn."""
    later = frame_of('CF_LATER_' + uuid.uuid4().hex)
    receipts = Wire(c.inbox, dict(kind='receipts', id='fixture-live'))
    c.wires.append(receipts)
    answer = c.answer(c.send(later))
    number = turn_ends(c, later['content'])
    blocks = conversation(next(r for r in c.requests if r['number'] == number)['body'])
    lines = []
    while True:
        try:
            lines.append(receipts.read(3))
        except (socket.timeout, OSError, AssertionError):
            break
    rows = [row for _, row in c.native_rows()]
    later_row = next((r for r in rows if r.get('uuid') == later['uuid']), None)
    c.fact(live_session=dict(
        later=later, later_answer=answer, lost_sends_in_later_request={f['uuid']: sum(f['content'] in b[2] for b in blocks) for f in frames},
        lost_send_answers=answers, receipt_lines=lines, later_row_parent=later_row and later_row.get('parentUuid'),
        later_row_parent_in_transcript=bool(later_row) and any(r.get('uuid') == later_row.get('parentUuid') for r in rows),
        gated='live-session part: no repair while Claude Code lives (decision 10(a)); fails until the root accepts the R2 reduction'))
    setup(later_row, "the later Send's row did not reach the transcript")
    return later, blocks


def never_printed(row):
    """The kind of a row Claude Code writes and never prints on its stdout, as its own failed write
    gave it: a hook's non-blocking error or the token reminder (attachments), a turn's closing
    stop_hook_summary, or the answer Claude Code makes up as it resumes a cut turn. None for any
    other row."""
    attachment = (row.get('attachment') or {}).get('type')
    if row.get('type') == 'attachment' and attachment in ('hook_non_blocking_error', 'total_tokens_reminder'):
        return attachment
    if row.get('type') == 'system' and row.get('subtype') == 'stop_hook_summary':
        return 'stop_hook_summary'
    if row.get('type') == 'assistant' and (row.get('message') or {}).get('model') == '<synthetic>':
        return '<synthetic>'
    return None


def parent_walk(rows, failed, start):
    """The walk back by parent from row start of the transcript rows. A parent the transcript lacks
    is stepped past only where failed, Claude Code's own rows of its failed writes, shows it of a
    never-printed kind, by the parent that row names; any other missing parent ends the walk.
    Answers the chain, oldest first, the rows stepped past, the missing row the walk ended at, and
    the row it came round to again where the parents make a cycle."""
    by_uuid = {r['uuid']: r for r in rows if r.get('uuid')}
    gone = {r['uuid']: r for r in failed if r.get('uuid')}
    chain, stepped, at = [], [], by_uuid.get(start)
    while at is not None:
        if at['uuid'] in chain:
            return chain[::-1], stepped, None, at['uuid']
        chain.append(at['uuid'])
        parent = at.get('parentUuid')
        while parent and parent not in by_uuid:
            kind = parent in gone and never_printed(gone[parent])
            if not kind or any(s['uuid'] == parent for s in stepped):
                return chain[::-1], stepped, parent, None
            stepped.append(dict(uuid=parent, kind=kind))
            parent = gone[parent].get('parentUuid')
        at = by_uuid.get(parent) if parent else None
    return chain[::-1], stepped, None, None


def owned_repaired(c, frames, wanted, later, failed):
    """The claim of the transcript once a start repaired the lost write: each lost row back once,
    labelled as Legion's, a conversation row under the uuid and with the content Claude Code's own
    failed write gave it, an answer with Claude Code's message id where its line named one and a
    display identity and no made-up id where it named none, a fold with its prompt and source;
    every lost conversation row on the walk back by parent from the later Send's row, in order."""
    targets = {f['uuid'] for f in frames}
    rows = [row for _, row in c.native_rows()]
    problems, written = [], {}
    for want in wanted:
        got = found_rows(rows, want, targets)
        key = want.get('uuid')
        written[key] = got
        if len(got) != 1:
            problems.append(f"lost {row_kind(want, targets)} row {key} ({want['type']}) is in the transcript {len(got)} times")
            continue
        row, label = got[0], got[0].get('legion') or {}
        if label.get('repair') != 'lost_row':
            problems.append(f"row {key} is not labelled as Legion's lost row: {label}")
        if row_kind(want, targets) == 'fold':
            if (row.get('attachment') or {}).get('prompt') != want['attachment'].get('prompt'):
                problems.append(f"fold {key} holds {json.dumps((row.get('attachment') or {}).get('prompt'))[:200]}, Claude Code wrote "
                                f"{json.dumps(want['attachment'].get('prompt'))[:200]}")
            continue
        message, native = row.get('message') or {}, want.get('message') or {}
        if row_kind(want, targets) == 'row' and message.get('content') != native.get('content'):
            problems.append(f"row {key} holds {json.dumps(message.get('content'))[:300]}, Claude Code wrote {json.dumps(native.get('content'))[:300]}")
        if want['type'] == 'assistant' and native.get('id') and message.get('id') != native.get('id'):
            problems.append(f"answer {key} names message id {message.get('id')!r}, Claude Code's line named {native.get('id')!r}")
        if want['type'] == 'assistant' and not native.get('id') and (message.get('id') or not label.get('display_id')):
            problems.append(f"answer {key} with no message id has id {message.get('id')!r} and display identity {label.get('display_id')!r}")
    # Branch: a repaired conversation row whose own parent, as Claude Code's failed write gave it, is
    # a row of the transcript rests on that row, the actual parent, not on one taken from the order
    # Claude Code showed rows in.
    present = {r.get('uuid') for r in rows}
    branch = []
    for want in wanted:
        got = written.get(want.get('uuid')) or []
        if row_kind(want, targets) == 'row' and len(got) == 1 and want.get('parentUuid') in present and got[0].get('parentUuid') != want['parentUuid']:
            branch.append(f"row {want['uuid']} ({want['type']}) rests on {got[0].get('parentUuid')}, Claude Code gave it parent {want['parentUuid']}, "
                          'which the transcript holds')
    # Continuity: from the later Send's row back by parent, as Claude Code links the conversation,
    # every lost conversation row comes, in order. The walk steps past a missing row only of a kind
    # Claude Code never prints, as its own failed write shows it; any other missing row ends the
    # chain there, and a loader that carries on past it by file order or time is no proof. Native
    # resume and its next model request judge the same continuity (owned_resume).
    chain, stepped, stop, cycle = parent_walk(rows, failed, later['uuid'])
    order, continuity = [], []
    if cycle:
        continuity.append(f"the chain back from the later Send's row comes round to row {cycle} again")
    missing = next((r for r in failed if r.get('uuid') == stop), None)
    for want in wanted:
        got = written.get(want.get('uuid')) or []
        if row_kind(want, targets) == 'fold' or len(got) != 1:
            continue
        if got[0]['uuid'] in chain:
            order.append(chain.index(got[0]['uuid']))
        elif stop:
            continuity.append(f"lost row {got[0]['uuid']} ({want['type']}) is not on the chain back from the later Send's row, which ends at "
                              f"{chain[0] if chain else None} resting on {stop}, a missing row the walk may not step past: "
                              + ('no failed write holds it' if missing is None else f"Claude Code's {missing.get('type')} row"
                                 + (f" ({missing.get('subtype')})" if missing.get('subtype') else '')
                                 + (f" ({(missing.get('attachment') or {}).get('type')})" if missing.get('attachment') else '')))
        else:
            continuity.append(f"lost row {got[0]['uuid']} ({want['type']}) is not on the chain back from the later Send's row, which ends at "
                              f"{chain[0] if chain else None}" + (f", where it comes round to row {cycle}" if cycle else ', resting on no row'))
    if order != sorted(order):
        continuity.append("the lost rows are out of their order on the chain back from the later Send's row")
    return dict(repair_log=[l for l in c.stderr().splitlines() if 'lost row' in l or 'repair' in l or 'no source keeps' in l],
                rows=[dict(uuid=w.get('uuid'), type=w['type'], kind=row_kind(w, targets), native_parent=w.get('parentUuid'),
                           written=[dict(uuid=r.get('uuid'), parent=r.get('parentUuid'), label=r.get('legion')) for r in written.get(w.get('uuid')) or []])
                      for w in wanted],
                chain_head=chain[:3], chain_rests_on=stop, stepped_past=stepped, cycle=cycle, problems=problems, continuity=continuity,
                branch=branch)


def owned_resume(c, frames, wanted, later, live, label):
    """Native resume and its next model request: a probe Send's request carries the lost turn as
    Claude Code carried it in its own memory before the restart (live, the later Send's request):
    each block that names a lost Send, each lost answer's text, call and result, once each, in that
    order, the later Send after them, and nothing more: no words around a lost Send, no interrupt or
    task-stopped notice the live session did not carry, and no tool call twice."""
    probe = frame_of('CF_PROBE_' + uuid.uuid4().hex)
    answer = c.answer(c.send(probe))
    number = turn_ends(c, probe['content'])
    blocks = conversation(next(r for r in c.requests if r['number'] == number)['body'])
    if ('user', 'text', probe['content']) in blocks:
        blocks = blocks[:blocks.index(('user', 'text', probe['content']))]
    live_cut = live.index(('user', 'text', later['content'])) if ('user', 'text', later['content']) in live else len(live)
    targets = {f['uuid'] for f in frames}
    expected = []
    for want in wanted:
        if want['type'] == 'assistant':
            expected += [b for b in conversation(dict(messages=[want['message']])) if b[1] in ('text', 'tool_use')]
        elif row_kind(want, targets) in ('row', 'cut'):
            expected += [b for b in conversation(dict(messages=[want['message']])) if b[1] == 'tool_result']
    for frame in frames:
        expected += [b for b in live[:live_cut] if b[0] == 'user' and frame['content'] in b[2]]
    problems, order = [], []
    for block in expected:
        at = [i for i, b in enumerate(blocks) if b == block]
        if len(at) != 1:
            problems.append(f'{block[0]} {block[1]} {block[2][:80]!r} is in the next model request {len(at)} times')
        else:
            order.append(at[0])
    for frame in frames:
        extra = [b for b in blocks if frame['content'] in b[2] and b not in expected]
        if extra:
            problems.append(f"the lost Send {frame['uuid']} reaches the model in a block the live session did not carry: {extra[0][2][:200]!r}")
    later_at = [i for i, b in enumerate(blocks) if b == ('user', 'text', later['content'])]
    if len(later_at) != 1 or (order and later_at[0] < max(order)):
        problems.append(f"the later Send is in the next model request at {later_at}, the lost turn's blocks at {order}")
    live_words = {b[2] for b in live}
    for _, kind, words in blocks:
        if kind == 'text' and ('interrupted' in words.lower() or 'task stopped' in words.lower()) and words not in live_words:
            problems.append(f'the next model request holds a notice the live session did not: {words[:200]!r}')
    calls = [b[2] for b in blocks if b[1] == 'tool_use']
    if len(calls) != len(set(calls)):
        problems.append(f'a tool call reaches the model twice: {calls}')
    c.fact(**{label: dict(probe=probe, answer=answer, request=number, expected=len(expected), problems=problems)})
    return problems


def unshown_lost(c, failed, frames, label):
    """The rows of the failed write that Claude Code never shows on its stdout and that no source
    the repair reads keeps, each as the person meets its loss: recorded for parent review, never as
    an accepted loss."""
    targets = {f['uuid'] for f in frames}
    present = {r.get('uuid') for _, r in c.native_rows()}
    lost = []
    for row in failed:
        if row_kind(row, targets) is not None or not row.get('uuid') or row['uuid'] in present:
            continue
        attachment = row.get('attachment') or {}
        lost.append(dict(uuid=row['uuid'], type=row.get('type'), subtype=row.get('subtype'), attachment=attachment.get('type'),
                         hook=attachment.get('hookName') or attachment.get('hookEvent'), meta=row.get('isMeta'),
                         producer=f"Claude Code's {row.get('type')} row" + (f" ({attachment.get('type')})" if attachment else '') +
                         (f" ({row.get('subtype')})" if row.get('subtype') else ''),
                         text=json.dumps(attachment or row.get('content') or row.get('message'))[:300]))
    c.fact(**{label: dict(rows=lost, sources_inspected=["Claude Code's failed writes (strace)", "Claude Code's stdout as the journal's "
                                                         'observed rows keep it', 'the restored and repaired transcript', "the provider's requests"],
                          person_sees="the resumed session lacks each row: a hook's added context, a reminder or a system line the live "
                                      'session had', review='unresolved for parent review')})
    if lost:
        c.result['unresolved_for_parent_review'] = lost
    return lost


def settled_once(c, frames, label):
    """Each lost Send gets one settled line and, once acknowledged, none again."""
    wanted = {f['uuid'] for f in frames}
    got, problems = {}, []
    wire = Wire(c.inbox, dict(kind='receipts', id=label))
    try:
        end = time.monotonic() + 60
        while time.monotonic() < end and len(got) < len(wanted):
            try:
                line = wire.read(max(1, end - time.monotonic()))
            except (socket.timeout, OSError):
                break
            c.event('receipt', line=line)
            if line.get('kind') == 'settled' and line.get('uuid') in wanted:
                got[line['uuid']] = got.get(line['uuid'], 0) + 1
                wire.send(dict(kind='ack', id=line['id'], uuid=line['uuid'], of='settled'))
        time.sleep(1)
    finally:
        wire.close()
    for attempt in sorted(wanted):
        if got.get(attempt) != 1:
            problems.append(f'the lost Send {attempt} got {got.get(attempt, 0)} settled lines')
    again = Wire(c.inbox, dict(kind='receipts', id=label + '-again'))
    try:
        try:
            extra = again.read(2)
        except (socket.timeout, OSError):
            extra = None
        if extra and extra.get('uuid') in wanted:
            problems.append('a settled line came again after its ack: ' + repr(extra))
    finally:
        again.close()
    c.fact(**{label: dict(settled=got, problems=problems)})
    return problems


def owned_restart(c, variant, control=None):
    """The restart that repairs: a fresh workspace from the session table; for a variant, first the
    start its seam cuts, then a start on the released bridge that finishes the repair. control, where
    set, is the bridge of the start that finishes it."""
    if variant is not None:
        seam, why = OWNED_SEAMS[variant]
        held = 'sync_held' if variant == 'interrupted' else None
        # Once the session table keeps the repair's record unanswered it refuses every append, the
        # capture's start among them, so that start's Claude Code calls its model directly.
        c.capture = variant != 'unanswered'
        c.start(mode='seam', env={'CF_FAULT': seam}, held=held)
        c.capture = True
        c.seam(seam)
        c.result.setdefault('seam_generations', []).append(dict(generation=c.gen, seam=seam, why_no_release_path=why))
        if held:
            events = [e for e in records(c.g / 'seams.jsonl') if e.get('event') == held]
            setup(any(r.get('kind') == 'repair_done' for r in events[-1].get('added') or []), "the start was not held at its repair's record")
            c.fact(interrupted_start=dict(held=events[-1], log=[l for l in c.stderr().splitlines() if 'lost row' in l or 'repair' in l]))
            c.kill_held()
        else:
            wait_for(lambda: 'is not durable, so the next start records it' in c.stderr(), "the start's word that its repair's record is not durable", 60)
            unanswered = [e for e in records(c.g / 'seams.jsonl') if e.get('event') == 'append_unanswered']
            setup(unanswered, "the session table did not keep the repair's record unanswered")
            c.fact(unanswered_start=dict(appended=unanswered[-1], store_holds_repair_done=any(r.get('kind') == 'repair_done' for r in store_records(c)),
                                         log=[l for l in c.stderr().splitlines() if 'lost row' in l or 'repair' in l]))
            c.crash(stored=False)
    c.start(control=control)


def owned_lost_write(c, turn):
    """The lost write's record: Claude Code's own failed rows, the rows the repair must bring back,
    and what the session table holds of the turn."""
    frames, lost = turn['frames'], turn['lost']
    seen = witnessed(c, lost, turn.get('words') or frames[0]['content'])
    setup(seen['native_failed'], "Claude Code's own write of the turn did not fail: " +
          json.dumps(dict(failed=len(seen['failed']), opens=len(seen['opens_reaching_target']))))
    failed = failed_rows(c, lost)
    targets = {f['uuid'] for f in frames}
    wanted = [r for r in failed if row_kind(r, targets) is not None]
    durable = store_records(c)
    c.fact(lost_write=dict(method=lost['method'], target=lost['target'], native_failed=seen['native_failed'],
                           failed_rows=[dict(uuid=r.get('uuid'), type=r.get('type'), kind=row_kind(r, targets), parent=r.get('parentUuid'),
                                             branch=r.get('gitBranch'), message_id=(r.get('message') or {}).get('id'), origin=r.get('origin'),
                                             attachment=(r.get('attachment') or {}).get('type')) for r in failed]),
           delivered=[dict(frame=f, handover=[r for r in durable if r.get('kind') == 'handover' and r.get('uuid') == f['uuid']],
                           take=[r for r in durable if r.get('kind') == 'take' and r.get('uuid') == f['uuid']]) for f in frames],
           recovery_record=[dict(seq=r.get('seq'), row_uuid=r.get('row_uuid'), row=r.get('row'), shown=r.get('shown'))
                            for r in durable if r.get('kind') == 'observed_row'],
           sources=["the failed writes strace saw: Claude Code's own rows, their parents and branch", "the provider's answers and message ids",
                    'the frames the fixture sent', "the journal's observed rows in the session table: the Legion-owned record"])
    setup(wanted, 'no conversation row of the turn is in a failed write')
    return failed, wanted, durable


def owned(c, fixture, variant=None, control=None, claims_broken=(), act=None):
    """R, the named test `a Legion-owned recovery record preserves a lost write through every
    consumer`, for one fixture: the lost write while Claude Code lives, the session going on, a
    restart, the repair at that start, then each consumer: native resume and its next model request,
    the launcher's save and restore, and another recovery after a later restart. With control, the
    start that repairs runs that control's bridge, and claims_broken names the claims it must each
    break. act, where set, is a keeper the later restart's restore stands for: 'old-transcript', one
    that restores the transcript from before the repair and drops the journal's row;
    'no-tool-result', one whose transcript lacks the repaired tool result."""
    c.answer_words = True
    c.result['unreached_consumers'] = OWNED_UNREACHED
    c.prepare(trace=True)
    turn = OWNED_FIXTURES[fixture](c)
    frames = turn['frames']
    targets = {f['uuid'] for f in frames}
    failed, wanted, durable = owned_lost_write(c, turn)
    setup(not any(r.get('uuid') in targets and r.get('type') == 'user' for _, r in c.native_rows()), 'a row of a lost Send reached the transcript')
    setup(any(r.get('kind') == 'observed_row' for r in durable), 'the session table holds no observed row of the lost turn')
    later, live = owned_live(c, frames, turn['answers'])
    c.crash()
    before_repair = c.row(c.transcript) or b''
    owned_restart(c, variant, control)
    claims = {}
    repair = owned_repaired(c, frames, wanted, later, failed)
    c.fact(repair=repair)
    claims['repair'] = repair['problems']
    claims['continuity'] = repair['continuity']
    claims['branch'] = repair['branch']
    unshown_lost(c, failed, frames, 'unshown_rows')
    claims['settled'] = settled_once(c, frames, 'repaired_settled')
    claims['resume'] = owned_resume(c, frames, wanted, later, live, 'resume')
    c.crash()
    saved = [json.loads(line) for line in (c.row(c.transcript) or b'').splitlines() if line.strip()]
    held = all(len(found_rows(saved, w, targets)) == 1 for w in wanted)
    c.fact(launcher_save=dict(rows=len(saved), holds_each_lost_row_once=held))
    claims['save'] = [] if held else ["the launcher's save of the transcript does not hold each repaired row once"]
    if act == 'old-transcript':
        c.transcript_row, c.journal_row = before_repair, b''
    elif act == 'no-tool-result':
        c.transcript_row = b''.join(line for line in (c.row(c.transcript) or b'').splitlines(keepends=True)
                                    if not (line.strip() and results_of(json.loads(line)) and json.loads(line).get('legion')))
    c.start()
    log = c.stderr()
    later_problems = []
    if 'lost rows into' in log:
        later_problems.append('a later start wrote lost rows again: ' + next(l for l in log.splitlines() if 'lost rows into' in l))
    if any(r.get('uuid') in targets for _, r in c.committed('handover')):
        later_problems.append('a later start handed a lost Send over again')
    later_repair = owned_repaired(c, frames, wanted, later, failed)
    c.fact(later_recovery=later_repair)
    claims['later'] = later_problems + later_repair['problems'] + owned_resume(c, frames, wanted, later, live, 'later_resume')
    claims['later_continuity'] = later_repair['continuity']
    c.fact(claims=claims)
    if claims_broken:
        problems = [p for k in claims_broken for p in claims[k]] if all(claims[k] for k in claims_broken) else []
    else:
        problems = [p for ps in claims.values() for p in ps]
    require(not problems, 'the repaired lost write fails its consumers: ' + ' | '.join(problems))


GAP_NAMESPACE = uuid.UUID('ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981')
MESSAGE_TYPES = ('user', 'assistant', 'attachment', 'system')


def loader_walk(rows, start):
    by_id = {r['uuid']: r for r in rows if r.get('uuid') and r.get('type') in MESSAGE_TYPES}
    chain, seen, at = [], set(), by_id.get(start)
    while at and at['uuid'] not in seen:
        seen.add(at['uuid'])
        chain.append(at)
        parent = by_id.get(at.get('parentUuid'))
        if parent is None or parent['uuid'] in seen:
            candidates = [r for r in by_id.values() if r['uuid'] not in seen and r.get('isSidechain', False) == at.get('isSidechain', False)
                          and r.get('timestamp') and at.get('timestamp') and 0 <= instant(at['timestamp']) - instant(r['timestamp']) <= 5]
            parent = min(candidates, key=lambda r: instant(at['timestamp']) - instant(r['timestamp']), default=None)
        at = parent
    return chain[::-1]


def loader_leaf(rows):
    main = [r for r in rows if r.get('uuid') and r.get('type') in MESSAGE_TYPES and not r.get('isSidechain')]
    by_id = {r['uuid']: r for r in main}

    def descends(row, ancestor):
        seen = set()
        while row and row['uuid'] not in seen:
            if row['uuid'] == ancestor:
                return True
            seen.add(row['uuid'])
            row = by_id.get(row.get('parentUuid'))
        return False

    if not main:
        return None
    last = main[-1]
    checkpoints = [r for r in rows if r.get('type') == 'last-prompt' and 'leafUuid' in r]
    leaf = last
    if checkpoints:
        checkpoint = checkpoints[-1]
        named = by_id.get(checkpoint.get('leafUuid'))
        explicit = bool(checkpoint.get('explicit')) and rows.index(checkpoint) > rows.index(last)
        if named:
            leaf = last if not explicit and descends(last, named['uuid']) else named
    elif max(main, key=lambda r: r.get('timestamp', '')) != last:
        descendants = [r for r in main if r != last and descends(r, last['uuid'])]
        if descendants:
            leaf = max(enumerate(descendants), key=lambda item: (item[1].get('timestamp', ''), item[0]))[1]
    seen = set()
    while leaf and leaf['uuid'] not in seen:
        if leaf['type'] in ('user', 'assistant'):
            return leaf['uuid']
        seen.add(leaf['uuid'])
        leaf = by_id.get(leaf.get('parentUuid'))
    return None


def owned_gap_rows(c, rows, wanted, later, durable):
    observed = {r.get('row_uuid') for r in durable if r.get('kind') == 'observed_row'}
    present = {r.get('uuid') for r in rows if r.get('uuid')}
    native = [r for r in rows if r.get('uuid') and r.get('type') in MESSAGE_TYPES and not r.get('isSidechain') and not r.get('legion')]
    expected, problems = [], []
    for child in native:
        missing = child.get('parentUuid')
        if not missing or missing in present or missing in observed:
            continue
        descendants = {child['uuid']}
        for _ in rows:
            expanded = descendants | {r.get('uuid') for r in rows if r.get('parentUuid') in descendants}
            if expanded == descendants:
                break
            descendants = expanded
        candidates = [r for r in rows if r.get('uuid') and r.get('type') in MESSAGE_TYPES and not r.get('isSidechain')
                      and r['uuid'] not in descendants and r.get('timestamp') and
                      instant(r['timestamp']) <= instant(child['timestamp']) and (r.get('legion') or {}).get('repair') != 'gap_row']
        parent = max(candidates, key=lambda r: instant(r['timestamp']), default=None)
        if parent and instant(child['timestamp']) - instant(parent['timestamp']) > 5:
            expected.append((child, parent))
    gaps = [r for r in rows if (r.get('legion') or {}).get('repair') == 'gap_row']
    if len(gaps) != len(expected):
        problems.append(f'the transcript holds {len(gaps)} gap rows, expected {len(expected)}')
    log = c.stderr()
    done = [r for r in records(c.journal) if r.get('kind') == 'repair_done']
    for child, parent in expected:
        key = str(uuid.uuid5(GAP_NAMESPACE, child['uuid']))
        matches = [r for r in gaps if r.get('uuid') == key]
        if len(matches) != 1:
            problems.append(f'gap {key} before {child["uuid"]} is in the transcript {len(matches)} times')
            continue
        gap = matches[0]
        fields = dict(type='system', subtype='informational', level='info', isMeta=False,
                      isSidechain=False, parentUuid=parent['uuid'], legion=dict(repair='gap_row', missing=child['parentUuid']))
        for field, value in fields.items():
            if gap.get(field) != value:
                problems.append(f'gap {key} {field} = {gap.get(field)!r}, expected {value!r}')
        if not isinstance(gap.get('content'), str) or not gap['content'].strip():
            problems.append(f'gap {key} content is not a nonempty string')
        if round(instant(gap['timestamp']) * 1000) != round(instant(child['timestamp']) * 1000) - 1:
            problems.append(f'gap {key} is not timed 1 ms before its child')
        if log.count("writes Legion's gap row " + key) != 1:
            problems.append(f'the start did not log gap {key} once')
        if not any(key in (r.get('rows') or []) for r in done):
            problems.append(f'no repair_done record names gap {key}')
        walked = loader_walk(rows, child['uuid'])
        at = next((i for i, r in enumerate(walked) if r['uuid'] == key), None)
        # Claude Code writes a prompt's attachments in the prompt's own millisecond, so its step past
        # the missing parent passes through them before it reaches the gap row timed 1 ms earlier.
        if at is None or any(r['uuid'] not in descendants for r in walked[at + 1:]):
            problems.append(f'the loader does not step from {child["uuid"]} to its gap row {key}')
        if later and child['uuid'] == later['uuid']:
            if parent['uuid'] != wanted[-1]['uuid']:
                problems.append(f'the later Send gap rests on {parent["uuid"]}, not the last repaired row {wanted[-1]["uuid"]}')
            if child['parentUuid'] in present:
                problems.append('the later Send no longer names its absent native parent')
            repaired_order = [r['uuid'] for r in walked if (r.get('legion') or {}).get('repair') == 'lost_row']
            expected_order = [r['uuid'] for r in wanted if r.get('type') in ('user', 'assistant')]
            if repaired_order != expected_order:
                problems.append(f'the gap walk holds repaired rows {repaired_order}, expected {expected_order}')
    if later and len(expected) != 1:
        problems.append(f'the 30 s fixture needs one gap, not {len(expected)}')
    c.fact(gap_rows=dict(expected=[dict(child=r['uuid'], parent=p['uuid']) for r, p in expected], rows=gaps, problems=problems))
    return problems


def owned_gap_leaf(c, rows, wanted):
    leaves = [r for r in rows if (r.get('legion') or {}).get('repair') == 'leaf']
    bare = [r for r in rows if r not in leaves]
    conversation_rows = [r for r in bare if r.get('type') in ('user', 'assistant') and not r.get('isSidechain') and r.get('timestamp')]
    newest = max(enumerate(conversation_rows), key=lambda item: (instant(item[1]['timestamp']), item[0]))[1]
    reached = {r['uuid'] for r in loader_walk(rows, newest['uuid'])}
    required = {r['uuid'] for r in wanted if r.get('type') in ('user', 'assistant')}
    natural = loader_leaf(bare)
    need = natural != newest['uuid'] and required <= reached
    problems = []
    if len(leaves) != int(need):
        problems.append(f'the transcript holds {len(leaves)} Legion leaf rows; expected {int(need)} (native leaf {natural}, newest {newest["uuid"]})')
    if leaves:
        if leaves != [rows[-1]] or leaves[0].get('leafUuid') != newest['uuid']:
            problems.append(f'the Legion last-prompt is not the last line naming newest row {newest["uuid"]}')
        if c.stderr().count("writes Legion's last-prompt row naming row " + newest['uuid']) != 1:
            problems.append('the leaf row has no matching single bridge log line')
    c.fact(leaf_rows=dict(native_leaf=natural, newest=newest['uuid'], needed=need, rows=leaves, problems=problems))
    return problems


def owned_gap_resume(c, wanted, later, label, latest=None):
    gap_texts = [row['content'] for _, row in c.native_rows() if (row.get('legion') or {}).get('repair') == 'gap_row'
                 and isinstance(row.get('content'), str) and row['content'].strip()]
    probe = frame_of('CF_PROBE_' + uuid.uuid4().hex)
    answer = c.answer(c.send(probe))
    number = turn_ends(c, probe['content'])
    body = next(r['body'] for r in c.requests if r['number'] == number)
    blocks = conversation(body)
    expected = [b for row in wanted for b in conversation(dict(messages=[row['message']])) if b[1] in ('text', 'tool_use', 'tool_result')]
    if later:
        expected.append(('user', 'text', later['content']))
    tail = conversation(dict(messages=[latest['message']])) if latest else []
    expected += [b for b in tail if b not in expected]
    problems, order = [], []
    for block in expected:
        at = [i for i, b in enumerate(blocks) if b == block]
        if len(at) != 1:
            problems.append(f'{block[0]} {block[1]} {block[2][:80]!r} is in the next model request {len(at)} times')
        else:
            order.append(at[0])
    if order != sorted(order):
        problems.append(f'the lost blocks are out of order in the resumed request: {order}')
    request_json = json.dumps(body)
    hidden_texts = [json.dumps(text)[1:-1] for text in gap_texts] + ['gap_row', '"legion"']
    for hidden in hidden_texts:
        if hidden in request_json:
            problems.append(f'the resumed request exposes gap-row text {hidden!r}')
    last_lost = max(order, default=-1)
    probe_at = [i for i, b in enumerate(blocks) if b == ('user', 'text', probe['content'])]
    if len(probe_at) != 1 or probe_at[0] <= last_lost:
        problems.append(f'the probe is at {probe_at}, not after the restored turn at {order}')
    if latest and len(probe_at) == 1:
        # The probe's own message opens with the reminders Claude Code adds to a prompt, so the turn
        # before the probe is the messages before the probe's.
        messages = body.get('messages', [])
        own = next(i for i, m in enumerate(messages) if ('user', 'text', probe['content']) in conversation(dict(messages=[m])))
        before_probe = [b for b in conversation(dict(messages=messages[:own])) if b[2]]
        if not tail or not before_probe or before_probe[-1] != tail[-1]:
            problems.append(f'the resumed request does not end before the probe with newest row {latest["uuid"]}')
    c.fact(**{label: dict(probe=probe, answer=answer, request=number, expected=expected, blocks=blocks, problems=problems)})
    return problems


def owned_gap(c, persistent=False):
    c.answer_words = True
    c.result['unreached_consumers'] = OWNED_UNREACHED
    c.prepare(trace=True)
    later = None
    if persistent:
        c.tool = True
        c.new_attempt()
        # The restore needs the session's row: the keeper's save of the transcript before the fault.
        c.await_save()
        lost = lose_writes(c, 'shm')
        try:
            answer = c.answer(c.send())
            turn_ends(c, c.token)
            last = max((r.get('seq', 0) for r in records(c.journal)), default=0)
            wait_for(lambda: max((r.get('seq', 0) for r in store_records(c)), default=0) >= last,
                     'the persistent lost turn in the journal store', 30)
            c.crash(at_once=True)
        finally:
            kept_writes(c, lost)
            c.tool = False
        turn = dict(frames=[c.frame], lost=lost, answers=[answer])
        seen = witnessed(c, lost, c.token)
        setup(seen['writes'] == len(seen['failed']), 'a transcript write succeeded while the persistent fault held the path')
        c.fact(persistent_failure=dict(began=lost['began'], ended_after_kill=lost['ended'], writes=seen['writes'],
                                       failed=len(seen['failed']), restored_path_only_after_kill=True))
    else:
        turn = lost_turn_start(c)
        time.sleep(30)
        later, _ = owned_live(c, turn['frames'], turn['answers'])
        c.crash()
    failed, wanted, durable = owned_lost_write(c, turn)
    restored = [json.loads(line) for line in (c.row(c.transcript) or b'').splitlines() if line.strip()]
    observed = {r.get('row_uuid') for r in durable if r.get('kind') == 'observed_row'}
    checkpoints = [r for r in restored if r.get('type') == 'last-prompt' and r.get('leafUuid')]
    restored_ids = {r.get('uuid') for r in restored}
    checkpoint = checkpoints[-1] if checkpoints else None
    checkpoint_row = next((r for r in restored if checkpoint and r.get('uuid') == checkpoint['leafUuid']), None)
    older_leaf = bool(checkpoint_row and checkpoint_row.get('timestamp') and
                      instant(checkpoint_row['timestamp']) < min(instant(r['timestamp']) for r in wanted if r.get('timestamp')))
    after = restored[restored.index(checkpoint) + 1:] if checkpoint else []
    missing_after = [r for r in after if r.get('uuid') and r.get('type') in MESSAGE_TYPES and not r.get('isSidechain')
                     and r.get('parentUuid') and r['parentUuid'] not in restored_ids and r['parentUuid'] not in observed]
    case2 = older_leaf and bool(missing_after)
    c.fact(restored_shape=dict(persistent=persistent, checkpoint=checkpoint, older_leaf=older_leaf, case2=case2,
                               missing_after=[r['uuid'] for r in missing_after], rows=restored))

    def restored_snapshot():
        raw = c.transcript_path().read_bytes()
        actual = [json.loads(line) for line in raw.splitlines() if line.strip()]
        setup(actual == restored, "the launcher's restore differs from the recorded pre-repair shape")
        c.fact(restored_before_repair=dict(sha256=sha(raw), rows=actual))
        return dict(restored_before_repair_sha256=sha(raw))

    c.after_restore.append(restored_snapshot)
    if later:
        later_row = next(r for r in restored if r.get('uuid') == later['uuid'])
        delay = instant(later_row['timestamp']) - max(instant(r['timestamp']) for r in wanted if r.get('timestamp'))
        setup(delay >= 30, f'the later Send was only {delay:.3f} s after the lost turn')
        missing = next((r for r in failed if r.get('uuid') == later_row.get('parentUuid')), None)
        setup(missing and never_printed(missing) == 'stop_hook_summary', 'the later Send does not rest on the failed stop_hook_summary')
        c.fact(later_after_lost_s=delay)
    c.start()
    rows = [r for _, r in c.native_rows()]
    claims = dict(gap=owned_gap_rows(c, rows, wanted, later, durable), leaf=owned_gap_leaf(c, rows, wanted))
    newest_id = c.result['facts']['leaf_rows']['newest']
    newest = next(r for r in rows if r.get('uuid') == newest_id)
    claims['settled'] = settled_once(c, turn['frames'], 'repaired_settled')
    claims['resume'] = owned_gap_resume(c, wanted, later, 'resume', latest=newest)
    c.crash()
    saved = [json.loads(line) for line in (c.row(c.transcript) or b'').splitlines() if line.strip()]
    targets = {f['uuid'] for f in turn['frames']}
    claims['save'] = [] if all(len(found_rows(saved, w, targets)) == 1 for w in wanted) else ['the launcher save lost or duplicated a repaired row']
    c.start()
    claims['repeat'] = [] if "writes Legion's" not in c.stderr() else ['a later start wrote a repair again']
    claims['later_resume'] = owned_gap_resume(c, wanted, later, 'later_resume')
    c.fact(claims=claims)
    require(not [p for ps in claims.values() for p in ps], 'the repaired gap fails its consumers: ' + repr(claims))


def gap_head_results(root, head):
    require(head and (root / 'head.txt').read_text().strip() == head, 'the head control evidence does not name the requested pre-gap product head')
    for version in sorted(pins().values()):
        base = root / ('native-' + version)
        inputs = json.loads((base / 'inputs.json').read_text())
        require(inputs['head'] == head, f'{version}: the recorded binary head differs from the pre-gap head')
        late = json.loads((base / 'owned-late30' / 'result.json').read_text())
        claims, facts = late['facts']['claims'], late['facts']
        require(late['outcome'] == 'fail' and 'AssertionError: the repaired gap fails its consumers:' in late.get('error', ''),
                f'{version}: late30 did not fail its behavioral assertion')
        require(not late.get('cleanup_error'), f'{version}: late30 also failed cleanup')
        require(claims['gap'] and claims['resume'] and not facts['gap_rows']['rows'],
                f'{version}: late30 did not fail both the missing-gap and resumed-request comparisons')
        require(not [p for k, ps in claims.items() if k not in ('gap', 'leaf', 'resume', 'later_resume') for p in ps],
                f'{version}: late30 failed outside its pre-gap comparisons')
        resumed = facts['resume']
        expected, blocks = resumed['expected'], resumed['blocks']
        later_at = next((i for i, b in enumerate(expected) if b[0:2] == ['user', 'text'] and b[2].startswith('CF_LATER_')), None)
        require(later_at is not None and blocks.count(expected[later_at]) == 1 and all(b not in blocks for b in expected[:later_at])
                and not any('CRASH_FIXTURE_BASELINE' in b[2] for b in blocks),
                f'{version}: the pre-gap request is not LATER alone with its answer')
        print(json.dumps(dict(pin=version, control='late30/pre-gap-head', failing_comparisons=dict(gap=claims['gap'], resume=claims['resume']))))
        persistent = json.loads((base / 'owned-persistent' / 'result.json').read_text())
        require(not persistent.get('cleanup_error'), f'{version}: persistent also failed cleanup')
        facts = persistent['facts']
        claims = facts['claims']
        case2 = facts['restored_shape']['case2']
        if case2:
            require(persistent['outcome'] == 'fail' and 'AssertionError: the repaired gap fails its consumers:' in persistent.get('error', '')
                    and claims['resume'], f'{version}: persistent case 2 did not fail the resumed-request comparison')
        else:
            require(persistent['outcome'] == 'pass' and not [p for ps in claims.values() for p in ps],
                    f'{version}: persistent without case 2 must pass, not count as a killed control')
        print(json.dumps(dict(pin=version, control='persistent/pre-gap-head', case2=case2,
                              failing_comparisons=claims['resume'] if case2 else [], killed=case2)))


def owned_unrecorded(c, fixture):
    """A turn with no hand-over whose write Claude Code lost: the head records none of its rows, so
    the restart brings none back. Decision 12(a) leaves such a turn outside the merge set; the row
    fails, naming what the session lost."""
    c.answer_words = True
    c.prepare(trace=True)
    turn = UNRECORDED_FIXTURES[fixture](c)
    failed, wanted, durable = owned_lost_write(c, turn)
    recorded = [r for r in durable if r.get('kind') == 'observed_row' and any(r.get('row_uuid') == w.get('uuid') for w in wanted)]
    c.crash()
    c.start()
    rows = [r for _, r in c.native_rows()]
    missing = [w for w in wanted if len(found_rows(rows, w, set())) != 1]
    probe = frame_of('CF_PROBE_' + uuid.uuid4().hex)
    c.answer(c.send(probe))
    number = turn_ends(c, probe['content'])
    blocks = conversation(next(r for r in c.requests if r['number'] == number)['body'])
    lost_words = [b[2] for w in missing for b in conversation(dict(messages=[w['message']])) if b[1] == 'text']
    unshown_lost(c, failed, [], 'unshown_rows')
    c.fact(unrecorded=dict(observed_rows_recorded=len(recorded), restart_log=[l for l in c.stderr().splitlines() if 'lost row' in l],
                           missing=[dict(uuid=w.get('uuid'), type=w['type'], origin=w.get('origin'),
                                         words=[b[2][:200] for b in conversation(dict(messages=[w['message']])) if b[1] == 'text'])
                                    for w in missing],
                           missing_from_next_request=[x[:200] for x in lost_words if not any(x == b[2] for b in blocks)],
                           gated='outside the merge set under decision 12(a)'))
    require(not missing, 'outside the merge set under decision 12(a): the restart brought back none of the lost turn with no hand-over; '
            'the session lost ' + '; '.join(f"{w['type']} {w.get('uuid')}" for w in missing))


# The words of decision 1(a)'s report of a take a restart found with its turn incomplete, as
# Dispatch shows them on a Send's card, its live row and its inbox thread.
STOPPED_TURN_TEXT = ("Taken by the session; the session stopped before this turn finished. The session may have started tools that "
                     "Legion could not record. The restarted session's history does not hold this message.")
UNSAVED_TURN_TEXT = ("Taken by the session; its transcript record was not saved. It may have started these tools: Bash. The restarted "
                     "session's history does not hold this message.")


def taken_text(c, report):
    """The words Dispatch shows of a take's report: takenText of packages/dispatch/web, run under
    bun on the report the bridge gave. Dispatch's card, row and thread are not served here."""
    root = Path(__file__).resolve().parents[3]
    script = ('import {takenText} from ' + json.dumps(str(root / 'packages/dispatch/web/src/features/conversation/delivery.ts')) +
              '; console.log(takenText(JSON.parse(process.env.CF_REPORT)))')
    done = subprocess.run([str(c.args.bun), '-e', script], env=dict(os.environ, CF_REPORT=json.dumps(report)), cwd=root,
                          capture_output=True, text=True, timeout=60)
    setup(done.returncode == 0, 'takenText did not run: ' + done.stderr[-500:])
    return done.stdout.strip()


def taken_claim(c, expected, tools):
    """The claim of a restart that takes the Send with its turn incomplete: the restart says so, no
    hand-over, an offer of the Send again answered with the report of that take, whose words are
    expected, never that it recorded no tool use, and the tool requests it recorded are tools."""
    line = first_restart_line(c, 'the restart decision')
    offer = c.answer(c.send())
    report = offer.get('taken') or {}
    text = taken_text(c, report) if report else None
    c.fact(taken_claim=dict(restart=line, offer=offer, report=report, text=text, handovers=len(c.appended_handovers())))
    require('with its turn incomplete' in line, 'the restart did not take the Send with its turn incomplete: ' + line)
    require(not c.appended_handovers(), 'the restart handed the Send over again')
    require(report.get('reason') == 'turn_incomplete' and (report.get('tools') or []) == tools,
            f'the offer again carried no report of a take with its turn incomplete naming {tools}: {offer}')
    require(text == expected and 'It recorded no tool use.' not in text, f'the report reads {text!r}, want {expected!r}')


def send_timing(c, input_uuid, words):
    """When, by wall time, Claude Code read the line of input input_uuid from stdin, showed each
    stdout line naming it (its echo, a command_lifecycle state, another) and wrote each transcript
    row naming it, as a generation traced 'stdio' records them; beside them the first model request
    whose user texts hold words, the provider's events of that answer, and the journal's hand-over
    and take of the input and the capture's response and output records after that hand-over."""
    marks = []
    for call in strace_calls(c.trace_file):
        args = call['args']
        if input_uuid not in args:
            continue
        # Beside descriptors 0 and 1, strace records only the paths start names with -P: the
        # transcript and what lose_writes points it at.
        fd = args.split('<', 1)[0]
        mark = dict(time=call['time'], tid=call['tid'], call=call['name'], result=call['result'][:60])
        if call['name'] in READ_CALLS and fd == '0':
            marks.append(dict(mark, what='stdin read'))
        elif call['name'] in WRITE_CALLS and fd != '0':
            for line in args.replace('\\"', '"').split('\\n'):
                if input_uuid not in line:
                    continue
                kind = 'transcript write' if fd != '1' else 'stdout echo' if '"isReplay":true' in line else \
                    'stdout lifecycle' if 'command_lifecycle' in line else 'stdout other'
                state = re.search(r'"state":"(\w+)"', line)
                marks.append(dict(mark, what=kind + (' ' + state.group(1) if state and fd == '1' else ''), line=line[:200]))
    numbers = sorted(r['number'] for r in c.requests if r['generation'] == c.gen and any(words in t for t in user_texts(r['body'])))
    request = None
    for event in records(c.d / 'timeline.jsonl'):
        if numbers and event.get('number') == numbers[0] and event.get('generation') == c.gen and event.get('event', '').startswith('provider_'):
            marks.append(dict(time=event['wall_ns'] / 1e9, what=event['event'] + f" {numbers[0]}"))
            if event['event'] == 'provider_request':
                request = event['wall_ns'] / 1e9
    rows = records(c.journal)
    handover = next((r for r in rows if r.get('kind') == 'handover' and r.get('uuid') == input_uuid), None)
    for r in rows:
        if handover and (r.get('uuid') == input_uuid or r['seq'] > handover['seq'] and r.get('kind') in ('response', 'output')):
            marks.append(dict(time=instant(r['at']), what=f"journal {r['kind']} seq {r['seq']}", request=r.get('request'),
                              evidence=r.get('evidence'), final=r.get('final'), auxiliary=r.get('auxiliary')))
    marks.sort(key=lambda m: m['time'])
    for mark in marks:
        mark['from_request'] = round(mark['time'] - request, 6) if request else None
    return dict(input=input_uuid, request=request, marks=marks)


# How soon after a stalled Send's model request its take may come from its row: Claude Code writes
# the row up to 64 ms after that request, so the read the request starts can miss it, and the next
# read comes one 1 s read gap later, before the take's record is synced.
TAKE_FROM_ROW_BOUND = 1.5


def stalled_take(c, events):
    """stalled-take-start and stalled-take-delta: a person's Send whose model answer reaches Claude
    Code as far as its first events (message_start alone, or through the first block's delta) and
    then stalls for good. Claude Code has written the Send's row by then and shows no line of it on
    stdout until the first block ends. The journal takes the Send within TAKE_FROM_ROW_BOUND of the
    model request, while the answer still stalls, and the Send is answered taken; once the answer
    goes on, the transcript holds one row of it. A bridge that takes a started Send only at its echo
    fails the claim: its take comes once the answer goes on."""
    c.prepare(trace='stdio')
    c.new_attempt()
    c.stall = (c.token, threading.Event(), events)
    wire = c.send()
    take_of = lambda: next((r for r in records(c.journal) if r.get('kind') == 'take' and r.get('uuid') == c.uuid), None)
    try:
        wait_for(lambda: any(e.get('event') == 'provider_stalled' for e in records(c.d / 'timeline.jsonl')[-80:]), "the answer's stall", 60)
        wait_for(c.own, "the Send's row in the transcript while its answer stalls", 10)
        try:
            take = wait_for(take_of, "the Send's take while its answer stalls", 10)
            stalled = True
        except TimeoutError:
            stalled = False
            c.stall[1].set()
            take = wait_for(take_of, "the Send's take once its answer went on", 30)
    finally:
        c.stall[1].set()
        c.stall = None
    timing = send_timing(c, c.uuid, c.token)
    after = round(instant(take['at']) - timing['request'], 3)
    answer = c.answer(wire, 30)
    turn_ends(c, c.token)
    rows = [r for _, r in c.native_rows() if r.get('type') == 'user' and r.get('uuid') == c.uuid]
    c.fact(send_timing=timing, stalled_take=dict(events=events, take=take, seconds_after_request=after, while_stalled=stalled,
                                                 answer=answer, rows=len(rows)))
    require(stalled and after <= TAKE_FROM_ROW_BOUND,
            f"the journal took the Send {after} s after its model request, from its {take.get('evidence')}"
            f"{'' if stalled else ', once its answer went on'}; want within {TAKE_FROM_ROW_BOUND} s, while the answer stalls")
    require(taken(answer), 'the Send was not answered taken: ' + repr(answer))
    require(len(rows) == 1, f"the transcript holds {len(rows)} rows of the Send")


def taken_incomplete_cut(c, window, control=None):
    """A person's Send whose turn calls Bash, the tool's result held so the turn never ends, and whose
    take's sync commits before the journal fault: window 'failed' fails every later sync that carries
    a record of what Claude Code did with it (fail_evidence_after_take), 'held' holds the first of
    them in flight (hold_evidence_after_take), while the capture's records of the model's answers are
    synced. The kill follows the tool effect and that sync's fault; the restart gets the journal the
    store held and the transcript from before the Send."""
    c.new_attempt()
    c.tool = True
    c.hold_tool_result = True
    try:
        c.control(('fail' if window == 'failed' else 'hold') + '_evidence_after_take')
        wire = c.send()
        seams = lambda: records(c.g / 'seams.jsonl')
        took = wait_for(lambda: next((e for e in seams() if e.get('event') == 'sync_committed' and
                                      any(x.get('kind') == 'take' and x.get('uuid') == c.uuid for x in e.get('added') or [])), None),
                        "the take's committed sync", 60)
        shared = [x for x in took['added'] if x.get('kind') in EVIDENCE and x.get('kind') != 'take' and names_target(c, x)]
        setup(not shared, "the take's sync also committed the turn's later records: " + json.dumps(shared))
        wait_for(lambda: c.effects() == 1, 'the Bash effect outside the transcript', 60)
        fault = 'sync_failed' if window == 'failed' else 'sync_held'
        hit = wait_for(lambda: next((e for e in seams() if e.get('event') == fault and
                                     any(x.get('kind') == 'output' and names_target(c, x) for x in e.get('added') or [])), None),
                       f"the output record's {fault}", 60)
        try:
            live = c.answer(wire, 5)
        except (socket.timeout, OSError):
            live = None
        take = next(x for x in took['added'] if x.get('kind') == 'take' and x.get('uuid') == c.uuid)
        durable = c.crash()
        coverage_preconditions(c, durable, take=take.get('evidence'))
        c.fact(**{f'cut_{window}' + ('_control' if control else ''): dict(
            take=take, fault=dict(event=fault, kinds=[x.get('kind') for x in hit['added']]), live_answer=live, effects=c.effects())})
    finally:
        c.tool = c.hold_tool_result = False
    c.restore_projects(c.baseline)
    c.start(control=control)
    taken_claim(c, STOPPED_TURN_TEXT, [])
    require(c.effects() == 1, f'the Bash effect ran {c.effects()} times')


def taken_incomplete(c, window):
    """taken-incomplete-failed and taken-incomplete-held: a take the journal holds, a model answer
    the capture forwarded after the hand-over, and no output, observed row or row of the turn: the
    restart replays nothing, runs no tool again, and takes the Send with its turn incomplete, and
    Dispatch reads that the session stopped before the turn finished, that it may have started tools
    Legion could not record, and that the restarted history lacks the Send. Control
    turn-ended-always: a report that says the turn reached its own result."""
    c.prepare()
    taken_incomplete_cut(c, window)
    refuted(c, 'turn-ended-always', 'a report of a take with its turn incomplete says the turn ended only where the journal holds '
            "the turn's own result", 'Taken by the session; the session stopped before this turn finished',
            lambda: taken_incomplete_cut(c, window, 'turn-ended-always'))


def taken_unsaved_cut(c, control=None):
    """A person's Send whose turn calls Bash and reaches its own result while every write of the turn
    to the transcript fails (lose_writes), then a kill and a restart."""
    c.new_attempt()
    c.tool = True
    lost = lose_writes(c, 'shm')
    try:
        answer = c.answer(c.send())
        turn_ends(c, c.token)
    finally:
        kept_writes(c, lost)
        c.tool = False
    c.fact(unsaved_cut=dict(answer=answer, own_row=c.own(), takes=[r for r in records(c.journal) if r.get('kind') == 'take' and r.get('uuid') == c.uuid],
                            sealed=[r for r in records(c.journal) if r.get('kind') == 'sealed' and any(a.get('uuid') == c.uuid for a in r.get('handovers') or [])]))
    setup(not c.own(), "the Send's row reached the transcript")
    c.crash()
    c.start(control=control)
    line = first_restart_line(c, 'the restart decision')
    rows = [r for _, r in c.native_rows() if r.get('uuid') == c.uuid]
    c.fact(unsaved_claim=dict(restart=line, rows=[dict(parent=r.get('parentUuid'), label=r.get('legion')) for r in rows],
                              handovers=len(c.appended_handovers()), repair=[l for l in c.stderr().splitlines() if 'lost row' in l]))
    require(len(rows) == 1 and (rows[0].get('legion') or {}).get('repair') == 'lost_row', f"the Send's row is not written back once: {rows}")
    require('the restored transcript holds it' in line and 'with its turn incomplete' not in line,
            'the restart did not take the Send from the row the start wrote back: ' + line)
    require(not c.appended_handovers(), 'the restart handed the Send over again')


def taken_unsaved(c):
    """taken-unsaved: the Send's turn shows a tool call and reaches its own result, which proves the
    take, and every transcript write of the turn fails. The start that follows the kill writes the
    turn back from the journal's observed rows (lostrows.go), so the restart takes the Send from
    that row, once, and hands nothing over. Control held-take-incomplete: a restart that takes a
    taken Send with its turn incomplete even where the restored transcript holds its row."""
    c.prepare(trace=True)
    taken_unsaved_cut(c)
    refuted(c, 'held-take-incomplete', 'a restart takes a taken attempt whole where the restored transcript holds its row',
            'the restart takes the Send from the row the start wrote back', lambda: taken_unsaved_cut(c, 'held-take-incomplete'))


def lose_repair_write(c):
    """Fails the next start's own append of the lost rows: after the launcher's restore and before the
    bridge starts, the restored transcript's path points at its copy on the filled /dev/shm
    (lose_writes), so the repair's write fails with ENOSPC, as on a full disk, while a read of the
    path reads the restored rows. Answers lose_writes' record once the start placed it."""
    lost = {}

    def place():
        lost.update(lose_writes(c, 'shm'))
        return dict(repair_write_fault=lost['target'])
    c.after_restore.append(place)
    return lost


def taken_unsaved_owed_cut(c, control=None):
    """taken-unsaved's cut, then a restart whose own repair of the turn's lost rows fails to write, so
    the repair stays owed and recovery meets the turn's output record, which names Bash, durable
    with no row of the turn in the transcript."""
    c.new_attempt()
    c.tool = True
    lost = lose_writes(c, 'shm')
    try:
        answer = c.answer(c.send())
        turn_ends(c, c.token)
    finally:
        kept_writes(c, lost)
        c.tool = False
    outputs = [r for r in records(c.journal) if r.get('kind') == 'output' and names_target(c, r)]
    setup(not c.own(), "the Send's row reached the transcript")
    setup(any('Bash' in (r.get('tool_names') or []) for r in outputs), 'no output record of the turn names Bash: ' + json.dumps(outputs))
    c.crash()
    fault = lose_repair_write(c)
    try:
        c.start(control=control)
        repair = [l for l in c.stderr().splitlines() if 'lost row' in l]
        c.fact(**{'owed_cut' + ('_control' if control else ''): dict(answer=answer, outputs=outputs, repair=repair, fault=dict(fault))})
        require(any('the repair stays owed' in l and 'no space left on device' in l for l in repair),
                "the start's repair of the lost rows did not fail its write and stay owed: " + json.dumps(repair))
        taken_claim(c, UNSAVED_TURN_TEXT, ['Bash'])
        require(not c.own(), "the Send's row is in the transcript")
        require(c.effects() == 1, f'the Bash effect ran {c.effects()} times')
    finally:
        if fault:
            kept_writes(c, fault)


def taken_unsaved_owed(c):
    """taken-unsaved-owed: the turn shows a Bash call and reaches its own result, every transcript
    write of the turn fails, and at the restart the repair's own write of the lost rows fails too,
    so the repair stays owed. The restart replays nothing and takes the Send with its turn
    incomplete, and Dispatch reads that its transcript record was not saved, that it may have
    started Bash, and that the restarted history lacks the Send. A journal sync fault cannot build
    this cut: the turn's observed rows ride in the batch of its output record (outputwire.go), so a
    fault that loses the rows loses the record that names Bash. Control turn-ended-never: a report
    that says the session stopped before the turn finished though the journal holds its own
    result."""
    c.prepare()
    taken_unsaved_owed_cut(c)
    refuted(c, 'turn-ended-never', "a report of a take with its turn incomplete says the turn ended where the journal holds the turn's "
            'own result', 'Taken by the session; its transcript record was not saved. It may have started these tools: Bash.',
            lambda: taken_unsaved_owed_cut(c, 'turn-ended-never'))



# Claude Code 2.1.310 and 2.1.311 put the text of a frame they fold into a running turn after these
# words, in a tool result or a text block of that turn.
FOLD_LEAD = 'The user sent a new message while you were working:\n'


def held_blocks(body, words):
    """How many user text blocks of a model request are words: an input Claude Code ran as a prompt
    of its own."""
    return sum(1 for text in user_texts(body) if text.strip() == words.strip())


def user_strings(body):
    """Every text of the user turns of a model request: text blocks and tool results."""
    found = []
    for message in body.get('messages', []):
        content = message.get('content')
        if message.get('role') != 'user':
            continue
        for block in [dict(type='text', text=content)] if isinstance(content, str) else content:
            if block.get('type') == 'text':
                found.append(block.get('text') or '')
            elif block.get('type') == 'tool_result':
                inner = block.get('content')
                found += [inner] if isinstance(inner, str) else [p.get('text') or '' for p in inner or [] if isinstance(p, dict)]
    return found


def held_folds(body, words):
    """How many times a model request carries words as a frame Claude Code folded into a running
    turn (FOLD_LEAD)."""
    return sum(text.count(FOLD_LEAD + words) for text in user_strings(body))


def held_anywhere(body, words):
    """How many times words appear in the user turns of a model request, in any text."""
    return sum(text.count(words) for text in user_strings(body))


def literal(text):
    """text as a body of new_attempt, which fills {token} in a body: the same words, braces kept."""
    return text.replace('{', '{{').replace('}', '}}')


def answer_or_pending(c, wire, seconds):
    """The line's answer, or None where none comes within seconds: an unmarked line Claude Code
    neither took nor refused stays pending, owed the answer later evidence gives."""
    if not select.select([wire.sock], [], [], seconds)[0]:
        return None
    raw = wire.file.readline()
    require(raw, 'inbox closed without an answer')
    answer = json.loads(raw)
    c.event('inbox_answer', answer=answer)
    return answer


def attempt_records(c, attempt=None):
    """What the journal's file holds of the attempt: each record's kind and what it decided."""
    return [{k: r[k] for k in ('seq', 'kind', 'evidence', 'outcome', 'drop', 'row_uuid', 'at') if k in r}
            for r in records(c.journal) if r.get('uuid') == (attempt or c.uuid)]


def model_timing(c, words, since):
    """When the first model request after wall time since whose last message holds words reached
    the provider, and when the provider began its answer, by the case's timeline."""
    timeline = records(c.d / 'timeline.jsonl')
    request = next((e for e in timeline if e.get('event') == 'provider_request' and e['wall_ns'] / 1e9 >= since
                    and words in json.dumps(e['body'].get('messages', [])[-1:])), None)
    if request is None:
        return dict(request=None)
    begin = next((e for e in timeline if e.get('event') == 'provider_response_begin' and e.get('number') == request['number']), None)
    return dict(request=request['number'], request_at=request['wall_ns'] / 1e9, response_at=begin and begin['wall_ns'] / 1e9)


def judged(c, label, answer, content, held_of=None, redeliver=True, probe_seconds=90, later=None):
    """Compares the decision answer gives of the current attempt with the next model request, a
    later Send's (probe), as stop_case does: an input answered taken is in it once (held_of counts
    it: its own text block or its fold, by default), with a take record of positive evidence, one
    row or fold of it and one handover; one withdrawn, not taken or undecided, or an unmarked line
    left pending, is not in it; one not taken goes to Claude Code once more when Envoy delivers it
    again, and the request after that holds it once. Answers the case's facts and what of them
    breaks those rules."""
    if held_of is None:
        def held_of(body):
            return held_blocks(body, content) + held_folds(body, content)
    decision = decision_of(answer) if answer else 'undecided'
    try:
        request = later() if later else probe(c, label, probe_seconds)
    except (socket.timeout, TimeoutError, AssertionError) as error:
        problems = [f'{error or "the later Send was not answered"}; no next model request was compared']
        case = dict(label=label, attempt=c.uuid, marked=bool(c.frame.get('take_receipts')), answer=answer, decision=decision,
                    decided_at=time.time(), next_request=None, held_in_next_request=None, rows=None, folds=None, takes=[],
                    handovers=None, journal=attempt_records(c), problems=problems,
                    log=[l[-260:] for l in c.stderr().splitlines() if c.uuid in l or c.frame['id'] in l or 'later-' in l][-24:])
        c.event('d_case', **case)
        return case
    held = held_of(request['body'])
    # The journal's own rewrite drops a decided attempt's handover from its file; the commits read
    # now keep it for delivered_once.
    handovers = [r for _, r in c.committed('handover', uuid=c.uuid)]
    ids = {c.uuid} | {r.get('row_uuid') for r in handovers if r.get('row_uuid')}
    rows = [r for _, r in c.native_rows() if r.get('type') == 'user' and r.get('uuid') in ids]
    folds = [r for _, r in c.native_rows() if (r.get('attachment') or {}).get('source_uuid') in ids
             or ids & set(r.get('mergedSendUuids') or [])]
    takes = [r for r in records(c.journal) if r.get('kind') == 'take' and r.get('uuid') == c.uuid]
    case = dict(label=label, attempt=c.uuid, marked=bool(c.frame.get('take_receipts')), answer=answer, decision=decision,
                decided_at=time.time(), next_request=request['number'], held_in_next_request=held, rows=len(rows), folds=len(folds),
                fold_sources=[(r.get('attachment') or {}).get('source_uuid') for r in folds],
                queue_rows=[dict(operation=r.get('operation'), reason=r.get('reason')) for _, r in c.native_rows()
                            if r.get('type') == 'queue-operation' and r.get('commandUuid') in ids],
                takes=[dict(seq=r['seq'], evidence=r.get('evidence')) for r in takes], handovers=len(handovers),
                journal=attempt_records(c),
                log=[l[-260:] for l in c.stderr().splitlines() if any(i in l for i in ids | {c.frame['id']})][-16:])
    problems = []
    if answer is None and case['marked']:
        problems.append('the marked line got no answer')
    if decision == 'taken':
        if held != 1:
            problems.append(f'answered taken, and the next model request holds it {held} times')
        if not takes or takes[-1].get('evidence') not in ('echo', 'row', 'result'):
            problems.append('answered taken with no take record of positive evidence')
        if len(rows) + len(folds) != 1 or len(handovers) != 1:
            problems.append(f'answered taken with {len(rows)} transcript rows, {len(folds)} folds and {len(handovers)} handovers')
    elif decision == 'not_taken':
        if held:
            problems.append(f'answered not taken, and the next model request holds it {held} times')
        if redeliver:
            again = c.answer(c.send(), 90)
            wait_for(c.idle, "the input's turn ends", 60)
            after = held_of(probe(c, label + ', delivered again')['body'])
            case.update(redelivery=again, held_after_redelivery=after)
            if not taken(again) or after != 1:
                problems.append(f'delivered again, it was answered {again} and the next request holds it {after} times')
    elif held:
        problems.append(f'answered {decision}, and the next model request holds it {held} times')
    c.event('d_case', problems=problems, **case)
    return dict(case, problems=problems)


def cases_hold(cases):
    broken = [x['label'] + ': ' + '; '.join(x['problems']) for x in cases if x['problems']]
    require(not broken, 'decisions the next model request contradicts: ' + ' | '.join(broken))


def delivered_once(c, cases):
    """Waits until 30 s have passed since the last of cases answered taken, then answers each of
    them handed over again since its decision."""
    took = [x for x in cases if x['decision'] == 'taken' and x['handovers'] is not None]
    if took:
        time.sleep(max(0, took[-1]['decided_at'] + 30 - time.time()))
    counts = {x['attempt']: len(c.committed('handover', uuid=x['attempt'])) for x in took}
    return [f"{x['label']}: handed over {counts[x['attempt']]} times by 30 s after its take" for x in took
            if counts[x['attempt']] != x['handovers']]


CHECK_HOOK = '''import json, os, sys, time
at = time.time()
event = json.load(sys.stdin)
prompt = event.get('prompt') or ''
with open({runs!r}, 'a') as runs:
    runs.write(json.dumps(dict(prompt=prompt[:300], pid=os.getpid(), at=at)) + '\\n')
for name in os.listdir({dir!r}):
    if name.startswith('slow-') and name[len('slow-'):] in prompt:
        with open(os.path.join({dir!r}, name)) as seconds:
            time.sleep(float(seconds.read()))
'''


def install_check_hook(c):
    """Puts CHECK_HOOK, a UserPromptSubmit hook of the person's own settings, into the launch's files,
    so the next start runs it beside Legion's own hooks: it records the moment Claude Code runs it on
    a prompt, the start of that prompt's check, and runs for the seconds a file slow-<words> of its
    directory gives on a prompt holding those words."""
    hooks = c.d / 'check-hooks'
    hooks.mkdir()
    (c.d / 'check-hook.py').write_text(CHECK_HOOK.format(runs=str(c.d / 'check-hook-runs.jsonl'), dir=str(hooks)))
    path = c.d / 'launch-config' / 'settings.json'
    settings = json.loads(path.read_text()) if path.exists() else {}
    settings['hooks'] = {'UserPromptSubmit': [{'hooks': [{'type': 'command', 'command': 'python3 ' + shlex.quote(str(c.d / 'check-hook.py'))}]}]}
    dump(path, settings)
    return hooks


def first_seen(look, label, seconds=30):
    """Asks look every 2 ms; answers its first true value and the wall time it was seen."""
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        found = look()
        if found:
            return found, time.time()
        time.sleep(0.002)
    raise SetupError('not seen in time: ' + label)


def dequeue_seen(c, offset):
    """Claude Code taking the input from its queue to check its prompt, as its transcript shows it:
    the first dequeue row past offset after an enqueue row there, or else the attempt's own row.
    Answers when that row was seen and the time Claude Code wrote in it."""
    path, state = c.transcript_path(), dict(offset=offset, rest=b'', enqueued=False)

    def look():
        with path.open('rb') as file:
            file.seek(state['offset'])
            data = file.read()
        state['offset'] += len(data)
        *lines, state['rest'] = (state['rest'] + data).split(b'\n')
        for line in lines:
            try:
                row = json.loads(line)
            except ValueError:
                continue
            operation = row.get('operation') if row.get('type') == 'queue-operation' else None
            state['enqueued'] = state['enqueued'] or operation == 'enqueue'
            if operation == 'dequeue' and state['enqueued'] or row.get('type') == 'user' and row.get('uuid') == c.uuid:
                return row
        return None
    row, seen = first_seen(look, 'Claude Code takes the input from its queue')
    return dict(at=seen, seen=seen, row=row.get('operation') or row.get('type'), written=row.get('timestamp') and instant(row['timestamp']))


def hook_seen(c, words):
    """The start of the prompt check: CHECK_HOOK's run on the prompt holding words, by its own record."""
    runs = c.d / 'check-hook-runs.jsonl'
    run, seen = first_seen(lambda: next((r for r in records(runs) if words in (r.get('prompt') or '')), None),
                           "the person's hook runs on the input")
    return dict(at=run['at'], seen=seen)


def response_seen(c, before, words):
    """The moment the provider began the model answer to the input's request."""
    def look():
        with LOCK:
            request = next((r for r in c.requests[before:] if words in json.dumps(r['body'].get('messages', [])[-1:])), None)
            return request and next((r for r in c.responses if r['number'] == request['number']), None)
    response, seen = first_seen(look, "the input's model answer begins")
    return dict(at=seen, seen=seen, request=response['number'])


# How long CHECK_HOOK runs on the input of a case timed from it.
CHECK_HOOK_SECONDS = 1.5
CHECK_ANCHORS = {'dequeue': 'Claude Code took it from its queue', 'hook': "the person's hook began on it",
                 'hook-end': "the person's hook ended on it", 'response': 'its model answer began'}


def passes_bound(c, earlier_at):
    """A later person's Send sent once the earlier input was answered at earlier_at, its bound: it
    is handed over within 30 s of that bound, while reads still fail, and answered taken; answers its
    model request, the next one."""
    frame = later_frame()
    before = len(c.requests)
    wire = c.send(frame)
    try:
        handover = wait_for(lambda: journal_handover(c, frame['uuid']), "the later Send's handover", 45)
    except TimeoutError:
        raise AssertionError('the later Send was not handed over within 45 s of the earlier input bound, reads failing') from None
    gap = instant(handover['at']) - earlier_at
    c.fact(later_handover_after_bound_s=round(gap, 3))
    require(gap <= 30.5, f'the later Send was handed over {gap:.1f} s after the earlier input bound, not within 30 s')
    answer = c.answer(wire, 60)
    require(taken(answer), 'the later Send was not answered taken: ' + repr(answer))
    request = next_request(c, before, frame['content'])
    wait_for(c.idle, "the later Send's turn ends", 60)
    return request


def check_case(c, turns, hooks, kind, at, ms, marked=True, probe_seconds=90, pass_bound=False):
    """One case of stop-check-window: an input of kind, a person's Send or, unmarked, an agent's
    message, stopped ms after the moment at names (CHECK_ANCHORS), its decision compared with the
    next model request (judged). Its model answer takes 1 s, as a model's does, so a Stop after the
    prompt check lands while Claude Code waits for it; where at is response, the answer is a 3 s
    tool call, so the turn still runs after the answer began; where at is hook or hook-end, the
    person's hook runs CHECK_HOOK_SECONDS on it, so a Stop timed from its start lands in the check,
    and one at its end where the check ends."""
    c.new_attempt(marked=marked, rehand=marked, body=None if kind == 'plain' else TAG_BODIES[kind])
    token = c.token
    if at == 'response':
        c.long_tool = (token, 3)
    else:
        c.slow = (token, 1.0)
    slow = hooks / ('slow-' + token) if hooks else None
    if at in ('hook', 'hook-end'):
        slow.write_text(str(CHECK_HOOK_SECONDS))
    offset = c.transcript_path().stat().st_size
    before = len(c.requests)
    sent = time.time()
    wire = c.send()
    handover = wait_for(lambda: journal_handover(c), "the input's handover", 30)
    turn = wait_for(lambda: turns.turn, "the bridge's turn of the input", 10)
    if at == 'dequeue':
        anchor = dequeue_seen(c, offset)
    elif at == 'response':
        anchor = response_seen(c, before, token)
    else:
        anchor = hook_seen(c, token)
        if at == 'hook-end':
            anchor['at'] += CHECK_HOOK_SECONDS
    delay = anchor['at'] + ms / 1000 - time.time()
    if delay > 0:
        time.sleep(delay)
    stop_after = round(time.time() - anchor['at'], 4)
    answers = []
    threading.Thread(target=lambda: answers.append(stop(c, turn, 4000)), daemon=True).start()
    answer = answer_or_pending(c, wire, 60)
    answered_at = time.time()
    stop_answer = wait_for(lambda: answers and answers[0], 'the Stop answer', 30)
    wait_for(c.idle, "the input's turn ends", 60)
    c.slow = c.long_tool = None
    if slow:
        slow.unlink(missing_ok=True)
    timing = model_timing(c, token, sent)
    label = f"{kind} {'Send' if marked else 'agent message'} stopped {ms} ms after {CHECK_ANCHORS[at]}"
    case = judged(c, label, answer, c.frame['content'], probe_seconds=probe_seconds,
                  later=(lambda: passes_bound(c, answered_at)) if pass_bound else None)
    case.update(kind=kind, at=at, stop_ms=ms, stop_after_s=stop_after, stop=stop_answer,
                anchor_after_handover_s=round(anchor['at'] - instant(handover['at']), 4), anchor=anchor,
                request_after_anchor_s=timing.get('request_at') and round(timing['request_at'] - anchor['at'], 4),
                response_after_anchor_s=timing.get('response_at') and round(timing['response_at'] - anchor['at'], 4))
    c.event('check_case', **{k: case[k] for k in ('label', 'attempt', 'decision', 'stop_after_s', 'stop', 'anchor', 'anchor_after_handover_s',
                                                  'request_after_anchor_s', 'response_after_anchor_s')})
    return case


def stop_check_window(c):
    """stop-check-window: Stops timed from the observed prompt check, each decision compared with
    the next model request (check_case). First with Legion's hooks alone: a person's Send of plain
    text and of each tag-shaped body, stopped 0, 50 and 200 ms after the fixture sees the
    transcript's row of Claude Code taking it from its queue to check its prompt, a row Claude Code
    writes some 100 ms after the time it names, and 300 ms after its model answer began; one case
    with the transcript's reads working, the rest with every read failing, so only Claude Code's
    stdout decides. Then, after a restart with a UserPromptSubmit hook of the person's own that
    records its run and lasts CHECK_HOOK_SECONDS on the case's input, with the transcript's reads
    working, agent's messages stopped 0, 50 and 200 ms after that hook began, inside the check, and
    as it ends, and 300 ms after their answer began. Then the comparison under
    prompt-check-takes, where a prompt_check result takes the input it names. A person's Send
    stopped in that hook is stop-check-send's."""
    c.prepare()
    receipts, turns = Receipts(c, 'fixture-check-window'), Turns(c)
    cases = [dict(check_case(c, turns, None, 'plain', 'dequeue', 0), reads='working')]
    place_read_fault(c)
    for kind in STOP_KINDS:
        for at, ms in (('dequeue', 0), ('dequeue', 50), ('dequeue', 200), ('response', 300)):
            cases.append(dict(check_case(c, turns, None, kind, at, ms), reads='failing'))
    again = delivered_once(c, cases)
    c.crash()
    hooks = install_check_hook(c)
    c.start()
    receipts, turns = Receipts(c, 'fixture-check-window-hook'), Turns(c)
    # The transcript's reads work here: a Stop settles what its step ended unechoed only on a read
    # that succeeds, and with every read failing it refuses an agent's message unwritten, a refusal
    # that claims no decision, so a non-take on the prompt_check result is reachable only so.
    hooked = []
    for kind in STOP_KINDS:
        for at, ms in (('hook', 0), ('hook', 50), ('hook', 200), ('hook-end', 0), ('response', 300)):
            hooked.append(dict(check_case(c, turns, hooks, kind, at, ms, marked=False), reads='working'))
    again += delivered_once(c, hooked)
    cases += hooked
    reached = {who: sorted({x['decision'] for x in cases if x['marked'] == (who == 'send')}) for who in ('send', 'agent message')}
    c.fact(check_cases=cases, stopped_decisions=reached,
           unrun={who: [d for d in ('taken', 'withdrawn', 'not_taken', 'undecided') if d not in got and not (who != 'send' and d == 'withdrawn')]
                  for who, got in reached.items()},
           receipts=len(receipts.lines))
    c.crash()
    c.start(control='prompt-check-takes')
    receipts, turns = Receipts(c, 'fixture-check-window-control'), Turns(c)
    probe(c, 'the restart')
    place_read_fault(c)
    control_cases = []

    def compared():
        control_cases.append(check_case(c, turns, hooks, 'plain', 'hook', 50, marked=False))
        cases_hold(control_cases)
    refuted(c, 'prompt-check-takes', 'a prompt_check result that names an input takes it',
            'each decision agrees with the next model request', compared, lambda: dict(cases=control_cases))
    cases_hold(cases)
    require(not again, 'taken inputs delivered again: ' + ' | '.join(again))


def stop_check_send(c):
    """stop-check-send: a person's Send stopped as the person's hook (install_check_hook) begins on
    it, inside the prompt check, with every read of the transcript failing: it is answered at its
    bound while its stop waits for a read that succeeds, and a later Send goes by the ordinary rules,
    handed over within 30 s of that bound while reads still fail, and answered taken; the next model
    request is compared with the first Send's decision (check_case)."""
    c.prepare()
    hooks = install_check_hook(c)
    c.crash()
    c.start()
    receipts, turns = Receipts(c, 'fixture-check-send'), Turns(c)
    # A read fault placed before the restart's first read succeeds holds every Send unwritten.
    probe(c, 'the restart')
    place_read_fault(c)
    case = dict(check_case(c, turns, hooks, 'plain', 'hook', 0, marked=True, pass_bound=True), reads='failing')
    c.fact(check_case=case, receipts=len(receipts.lines))
    cases_hold([case])

def hooks_disabled(c):
    """hooks-disabled-input: managed settings set disableAllHooks, so no hook runs, Legion's
    included; a person's Send of plain text and of each tag-shaped body, not stopped and stopped 0,
    50 and 200 ms after its hand-over record, with every read of the transcript failing, each
    decision compared with the next model request (stop_case). The build Job's account cannot write
    /etc/claude-code, so the setting reaches Claude Code through its own policy-tier flag,
    --managed-settings; the bridge reads managed settings only for the capture's bypass, which
    disableAllHooks does not touch. Then the comparison under result-never-takes."""
    c.native_args = ['--managed-settings', json.dumps({'disableAllHooks': True})]
    c.prepare()
    receipts, turns = Receipts(c, 'fixture-hooks-disabled'), Turns(c)
    place_read_fault(c)
    cases = []
    for kind in STOP_KINDS:
        for ms in (None,) + STOP_OFFSETS_MS:
            sent = time.time()
            case = stop_case(c, turns, kind, ms)
            timing = model_timing(c, c.token, sent)
            handover = journal_handover(c, case['attempt'])
            cases.append(dict(case, reads='failing', request_after_handover_s=timing.get('request_at') and handover
                              and round(timing['request_at'] - instant(handover['at']), 4)))
    ran = [dict(type=r.get('type'), subtype=r.get('subtype'), hook=(r.get('attachment') or {}).get('hookEvent'))
           for _, r in c.native_rows() if (r.get('attachment') or {}).get('hookEvent') or r.get('subtype') == 'stop_hook_summary']
    setup(not ran, 'a hook ran though managed settings disable every hook: ' + json.dumps(ran[:5]))
    c.fact(stop_cases=cases, hook_rows=ran, native_args=c.native_args,
           stopped_decisions=sorted({x['decision'] for x in cases if x['stop_ms'] is not None}), receipts=len(receipts.lines))
    stop_cases_hold(cases)
    c.crash()
    c.start(control='result-never-takes')
    receipts, turns = Receipts(c, 'fixture-hooks-disabled-control'), Turns(c)
    probe(c, 'the restart')
    place_read_fault(c)
    control_cases = []

    def compared():
        control_cases.append(stop_case(c, turns, 'local-command-stdout', None))
        stop_cases_hold(control_cases)
    refuted(c, 'result-never-takes', 'a result that names a Send alone with a turn takes nothing',
            'each decision agrees with the next model request', compared, lambda: dict(cases=control_cases))


def fold_case(c, label, body=None, hooks=None, held_of=None):
    """A person's Send, body its text around {token}, folded into a running tool call of Claude
    Code's own turn: it waits in Claude Code's queue behind that turn (behind_own_turn), whose first
    model answer is a 1 s tool call, at whose end Claude Code folds it. With hooks, the person's hook
    (install_refusing_hook) drops it at that fold. Its decision is compared with the next model
    request (judged)."""
    c.new_attempt(marked=True, rehand=True, body=body)
    if hooks is not None:
        (hooks / ('refuse-' + c.token)).touch()
    wire = behind_own_turn(c)
    c.fold_tool = 1
    release_provider(c)
    answer = answer_or_pending(c, wire, 100)
    wait_for(c.idle, "Claude Code's own turn ends", 90)
    rows = [r for _, r in c.native_rows()]
    kept = [r for r in rows if (r.get('attachment') or {}).get('type') == 'queued_command' and (r.get('attachment') or {}).get('source_uuid') == c.uuid]
    removal = [dict(reason=r.get('reason')) for r in rows if r.get('type') == 'queue-operation' and r.get('operation') == 'remove'
               and r.get('commandUuid') == c.uuid]
    setup(kept or removal, "Claude Code neither folded the Send into its own turn nor dropped it from its queue")
    case = judged(c, label, answer, c.frame['content'], held_of)
    case.update(folded=bool(kept), removal=removal)
    return case


def fold_running_tool(c):
    """fold-running-tool: a person's Send of plain text and of each tag-shaped body, each folded into
    a running tool call of Claude Code's own turn, with every read of the transcript failing, each
    decision compared with the next model request. Then the same under result-never-takes."""
    c.prepare()
    receipts = Receipts(c, 'fixture-fold-running-tool')
    place_read_fault(c)
    cases = [fold_case(c, f'{kind} folded during a running tool', TAG_BODIES.get(kind)) for kind in STOP_KINDS]
    again = delivered_once(c, cases)
    c.fact(fold_cases=cases, receipts=len(receipts.lines))
    cases_hold(cases)
    require(not again, 'taken folds delivered again: ' + ' | '.join(again))
    fold_control(c, lambda: fold_case(c, 'plain folded under the control'))


def fold_control(c, case):
    """The claim of a fold row under result-never-takes. Claude Code echoes a fold with no started
    state, which takes nothing, and the result of the turn it was folded into names it alone with a
    turn, which takes it."""
    c.crash()
    c.start(control='result-never-takes')
    Receipts(c, 'fixture-fold-control')
    probe(c, 'the restart')
    place_read_fault(c)
    control_cases = []

    def compared():
        control_cases.append(case())
        cases_hold(control_cases)
    refuted(c, 'result-never-takes', 'a result that names an input alone with a turn takes nothing', "each fold's decision agrees with the next model request",
            compared, lambda: dict(cases=control_cases))


def fold_identical(c):
    """fold-identical: two person's Sends of the same words, each folded into a running tool call of
    one of Claude Code's own turns in turn, with every read of the transcript failing: each is decided
    on its own evidence, and the request after both holds the words twice, one fold of each. Then
    the same under result-never-takes."""
    c.prepare()
    receipts = Receipts(c, 'fixture-fold-identical')
    place_read_fault(c)
    words = 'CF_SAME_' + uuid.uuid4().hex + ': the person sent these words twice. Reply OK only and call no tools.'
    first = fold_case(c, 'the first of two identical folds', literal(words), held_of=lambda body: held_folds(body, words))
    second = fold_case(c, 'the second of two identical folds', literal(words), held_of=lambda body: held_folds(body, words) - 1)
    cases = [first, second]
    again = delivered_once(c, cases)
    c.fact(fold_cases=cases, words=words, receipts=len(receipts.lines))
    cases_hold(cases)
    require(first['attempt'] != second['attempt'] and first['fold_sources'] != second['fold_sources'],
            'the two identical folds share an attempt or a fold row: ' + json.dumps([first['fold_sources'], second['fold_sources']]))
    require(not again, 'taken folds delivered again: ' + ' | '.join(again))
    fold_control(c, lambda: fold_case(c, 'a fold of the same words under the control', literal(words),
                                      held_of=lambda body: held_folds(body, words) - 2))


def fold_plugin_prompt(c):
    """fold-plugin-prompt: an agent's message, a line with no mark as the plugin writes a card, runs
    as a prompt of its own; then a person's Send of the same words is folded into a running tool
    call of Claude Code's own turn, with every read of the transcript failing: the Send is decided
    on its own evidence, and the request after it holds the words once as that prompt and once as
    the fold. Then the same under result-never-takes."""
    c.prepare()
    receipts = Receipts(c, 'fixture-fold-plugin-prompt')
    place_read_fault(c)
    words = 'CF_CARD_' + uuid.uuid4().hex + ': a card the plugin wrote. Reply OK only and call no tools.'
    card = dict(id='card-' + uuid.uuid4().hex[:12], uuid=str(uuid.uuid4()), content=words)
    setup(taken(c.answer(c.send(card), 90)), "the plugin's prompt was not taken")
    wait_for(c.idle, "the plugin's prompt's turn ends", 60)
    case = fold_case(c, 'a fold of the plugin prompt words', literal(words), held_of=lambda body: held_folds(body, words))
    prompts = held_blocks(probe(c, 'the fold')['body'], words)
    if prompts != 1:
        case['problems'].append(f"the next request holds the plugin's prompt {prompts} times")
    again = delivered_once(c, [case])
    c.fact(fold_cases=[case], words=words, plugin_prompt=card['uuid'], plugin_prompt_blocks=prompts, receipts=len(receipts.lines))
    cases_hold([case])
    require(not again, 'the taken fold was delivered again: ' + ' | '.join(again))
    fold_control(c, lambda: fold_case(c, 'a fold of the plugin prompt words under the control', literal(words),
                                      held_of=lambda body: held_folds(body, words) - 1))


def task_notice(c):
    """The text of the notice Claude Code gives its model of a background task that finished: the
    user text block of the request of its own turn for that task."""
    c.background = True
    before = len(c.requests)
    setup(taken(c.answer(c.send(dict(id='bg-' + uuid.uuid4().hex[:8], uuid=str(uuid.uuid4()), content='CF_START_BG')))),
          'background starter not taken')
    c.background = False
    request = wait_for(lambda: next((r for r in c.requests[before:] if r['body'].get('tools')
                                     and any('<task-notification>' in t for t in user_texts(dict(messages=r['body']['messages'][-1:])))), None),
                       "Claude Code's own turn for its finished task", 60)
    wait_for(c.idle, "Claude Code's own turn ends", 60)
    return next(t for t in user_texts(dict(messages=request['body']['messages'][-1:])) if '<task-notification>' in t)


def fold_task_notice(c):
    """fold-task-notice: a person's Send whose words are those of Claude Code's own notice of a
    background task that finished earlier, folded into a running tool call of Claude Code's own turn
    for another finished task, with every read of the transcript failing: the Send is decided on its
    own evidence, and the request after it holds those words once as the native notice and once as
    the fold. Then the same under result-never-takes."""
    c.prepare()
    receipts = Receipts(c, 'fixture-fold-task-notice')
    place_read_fault(c)
    notice = task_notice(c)
    case = fold_case(c, 'a fold of a native task notice', literal(notice), held_of=lambda body: held_folds(body, notice))
    natives = held_blocks(probe(c, 'the fold')['body'], notice)
    if natives != 1:
        case['problems'].append(f'the next request holds the native notice {natives} times')
    again = delivered_once(c, [case])
    c.fact(fold_cases=[case], notice=notice, native_notice_blocks=natives, receipts=len(receipts.lines))
    cases_hold([case])
    require(not again, 'the taken fold was delivered again: ' + ' | '.join(again))
    fold_control(c, lambda: fold_case(c, 'a fold of a native task notice under the control', literal(notice),
                                      held_of=lambda body: held_folds(body, notice) - 1))


def fold_refused_undecided(c):
    """fold-refused-undecided: a UserPromptSubmit hook of the person's own settings, not Legion's, drops
    a person's Send at the fold point of Claude Code's own turn, with every read of the transcript
    failing, so only Claude Code's stdout tells, and it shows no evidence of the Send: the Send is
    answered undecided, a later Send is answered taken, and its model request lacks the undecided
    one. Then the same under absence-not-taken, where no evidence at the bound answers not taken."""
    hooks = install_refusing_hook(c)
    c.prepare()
    receipts = Receipts(c, 'fixture-fold-refused')

    def claim():
        place_read_fault(c)
        case = fold_case(c, 'a fold the hook drops', hooks=hooks)
        setup(case['removal'] and case['removal'][0]['reason'] == 'dropped_by_hook', "the transcript holds no hook's removal of the Send")
        if case['decision'] != 'undecided':
            case['problems'].append(f"answered {case['decision']}, not undecided: {case['answer']}")
        cases_hold([case])
        return case
    c.fact(fold_case=claim(), receipts=len(receipts.lines))
    c.crash()
    c.start(control='absence-not-taken')
    Receipts(c, 'fixture-fold-refused-control')
    probe(c, 'the restart')
    refuted(c, 'absence-not-taken', 'a frame no evidence decides by its bound is answered not taken',
            'the dropped fold is answered undecided, and the next request lacks it', claim)


def settle_result_before_final(c):
    """settle-result-before-final: a person's Send of each tag-shaped body, which Claude Code echoes
    not, with every read of the transcript failing: its turn's result names it alone with one turn,
    and Claude Code writes its completed state after that result (testdata/e6-soak-310.jsonl, rows 8
    and 9, recorded from 2.1.310). The result takes it at once, its answer follows the take's record,
    and nothing later, its completed state or 35 s with nothing more, changes it. Then the same
    under result-never-takes."""
    c.prepare()
    receipts = Receipts(c, 'fixture-settle-result')
    place_read_fault(c)

    def case(kind):
        c.new_attempt(marked=True, rehand=True, body=TAG_BODIES[kind])
        sent = time.time()
        answer = answer_or_pending(c, c.send(), 60)
        answered = time.time()
        wait_for(c.idle, "the Send's turn ends", 60)
        timing = model_timing(c, c.token, sent)
        took = [r for r in records(c.journal) if r.get('kind') == 'take' and r.get('uuid') == c.uuid]
        x = judged(c, kind + ' taken on its result', answer, c.frame['content'])
        x.update(answered_at=answered, **timing)
        if not took or took[0].get('evidence') != 'result':
            x['problems'].append('no take record from its result: ' + json.dumps(took))
        elif instant(took[0]['at']) > answered:
            x['problems'].append('answered before its take record')
        if timing.get('response_at') and answered - timing['response_at'] > 10:
            x['problems'].append(f"answered {answered - timing['response_at']:.1f} s after its model answer began, not on its result")
        return x
    cases = [case(kind) for kind in ('local-command-stdout', 'bash-stdout')]
    time.sleep(max(0, cases[-1]['answered_at'] + 35 - time.time()))
    for x in cases:
        after = x['takes'][0]['seq'] if x['takes'] else 0
        later = [r for r in attempt_records(c, x['attempt']) if r['seq'] > after and (r['kind'] in ('undecided', 'refused') or r.get('outcome') == 'not_taken')]
        if later:
            x['problems'].append('a later record changed the take: ' + json.dumps(later))
    c.fact(settle_cases=cases, receipts=len(receipts.lines))
    cases_hold(cases)
    c.crash()
    c.start(control='result-never-takes')
    Receipts(c, 'fixture-settle-result-control')
    probe(c, 'the restart')
    place_read_fault(c)
    refuted(c, 'result-never-takes', 'a result that names a Send alone with a turn takes nothing',
            'the Send is taken on its result at once, and the next request holds it once', lambda: cases_hold([case('local-command-stdout')]))


def settle_final_no_result(c):
    """settle-final-no-result: a person's Send folded into Claude Code's own turn, which a
    UserPromptSubmit hook of the person's own settings drops at the fold (fold_case), with every
    read of the transcript failing: the Send gets a final state, and no result names it, since its
    turn never ran and nothing more is sent. 30 s after that final state the bridge answers it
    undecided, with that reason, keeps it owned, and the next model request lacks it. Then the same
    under final-waits-for-result. A hook that answers continue:false is no such producer: Claude
    Code echoes that Send with its started state, which takes it."""
    hooks = install_refusing_hook(c)
    c.prepare()
    receipts = Receipts(c, 'fixture-settle-final')

    def claim():
        place_read_fault(c)
        x = fold_case(c, 'a dropped fold with no result after its final state', hooks=hooks)
        setup(x['removal'] and x['removal'][0]['reason'] == 'dropped_by_hook', "the transcript holds no hook's removal of the Send")
        why = [l for l in x['log'] if 'is undecided' in l]
        x['undecided_log'] = why
        if x['decision'] != 'undecided' or x['answer'] is None:
            x['problems'].append(f"answered {x['answer']}, not undecided")
        elif not any('no result named it within 30s of its final state' in l for l in why):
            x['problems'].append('undecided for another reason: ' + json.dumps(why))
        cases_hold([x])
        return x
    c.fact(settle_case=claim(), receipts=len(receipts.lines))
    c.crash()
    c.start(control='final-waits-for-result')
    Receipts(c, 'fixture-settle-final-control')
    probe(c, 'the restart')
    refuted(c, 'final-waits-for-result', 'a frame with a final state waits for a result with no bound',
            'the dropped fold is answered undecided 30 s after its final state', claim)


ROWS = {
    'healthy-replay': healthy,
    'unread-own': unread,
    'unsynced-effect': unsynced,
    'native-read-failure': failed_read,
    'fold-attachment': fold,
    'background-response': background_response,
    'capture-off-managed': lambda c: capture_off(c, 'managed'),
    'capture-off-provider': lambda c: capture_off(c, 'provider'),
    'abandoned-response-relaunch': abandoned_response_relaunch,
    'abandoned-response-fresh': abandoned_response_fresh,
    'foreign-hook': foreign_hook,
    'durable-take-loss': durable_take_loss,
    'failed-read-replay': failed_read_replay,
    'failed-read-take': failed_read_take,
    'failed-read-subagent': failed_read_subagent,
    'failed-read-subagent-agent': lambda c: failed_read_subagent(c, agent=True),
    'replay-crash': replay_crash,
    'surviving-descendant': surviving_descendant,
    'surviving-subagent': surviving_subagent,
    'failed-read-pending': failed_read_pending,
    'refused-fold': refused_fold,
    'refused-fold-identical': refused_fold_identical,
    'auxiliary-count-tokens': lambda c: auxiliary(c, 'count-tokens'),
    'auxiliary-models': lambda c: auxiliary(c, 'models'),
    'auxiliary-me': lambda c: auxiliary(c, 'me'),
    'auxiliary-oauth': lambda c: auxiliary(c, 'oauth'),
    'auxiliary-model-answer': lambda c: auxiliary(c, 'model-answer'),
    'auxiliary-rewrite': auxiliary_rewrite,
    'aux-first': aux_first,
    'taken-before-answer': lambda c: taken_rows(c, at_answer=False),
    'taken-at-answer': lambda c: taken_rows(c, at_answer=True),
    'reoffer-hook-block': lambda c: reoffer(c, 'hook-block'),
    'reoffer-hook-drop': lambda c: reoffer(c, 'hook-drop'),
    'reoffer-stop-cancel': lambda c: reoffer(c, 'stop-cancel'),
    'reoffer-stop-prompt-check': lambda c: reoffer(c, 'stop-prompt-check'),
    'stop-window': stop_window,
    'undecided-pass': undecided_pass,
    'running-turn': running_turn,
    'steady-traffic': traffic,
    'stop-check-window': stop_check_window,
    'stop-check-send': stop_check_send,
    'hooks-disabled-input': hooks_disabled,
    'fold-running-tool': fold_running_tool,
    'fold-identical': fold_identical,
    'fold-plugin-prompt': fold_plugin_prompt,
    'fold-task-notice': fold_task_notice,
    'fold-refused-undecided': fold_refused_undecided,
    'settle-result-before-final': settle_result_before_final,
    'settle-final-no-result': settle_final_no_result,
    'lost-write-probe': lost_write_probe,
    'stalled-take-start': lambda c: stalled_take(c, 1),
    'stalled-take-delta': lambda c: stalled_take(c, 3),
    'taken-incomplete-failed': lambda c: taken_incomplete(c, 'failed'),
    'taken-incomplete-held': lambda c: taken_incomplete(c, 'held'),
    'taken-unsaved': taken_unsaved,
    'taken-unsaved-owed': taken_unsaved_owed,
    'owned-late30': owned_gap,
    'owned-persistent': lambda c: owned_gap(c, persistent=True),
}
for _fixture in OWNED_FIXTURES:
    for _variant in (None, 'interrupted', 'unanswered'):
        ROWS['owned-' + _fixture + ('-' + _variant if _variant else '')] = lambda c, f=_fixture, v=_variant: owned(c, f, v)
for _fixture in UNRECORDED_FIXTURES:
    ROWS['owned-' + _fixture] = lambda c, f=_fixture: owned_unrecorded(c, f)
# R's controls: (fixture, variant, control bridge, keeper act, the claims the control must each break,
# the rule it removes). A control's row passes once its control breaks every one of those claims.
OWNED_CONTROLS = {
    'owned-turn-start-ctl-parents-from-order': ('turn-start', None, 'parents-from-order', None, ('branch',),
                                                "a record that takes a lost row's parent from the row Claude Code showed before it"),
    'owned-turn-start-ctl-new-active-leaf': ('turn-start', None, 'repair-as-new-leaf', None, ('continuity', 'resume'),
                                             "a repair appended as a new active leaf, after the transcript's last row"),
    'owned-unnamed-answer-ctl-false-native-id': ('unnamed-answer', None, 'false-native-id', None, ('repair',),
                                                 'a repair that gives an answer with no message id a made-up one'),
    'owned-turn-start-interrupted-ctl-duplicate-retry': ('turn-start', 'interrupted', 'duplicate-on-retry', None, ('repair',),
                                                         'a repair that writes every recorded row again without reading the transcript for it'),
    'owned-turn-start-ctl-keeper-old-transcript': ('turn-start', None, None, 'old-transcript', ('later',),
                                                   'a keeper that restores the transcript from before the repair and drops the Legion record'),
    'owned-turn-start-ctl-no-tool-result': ('turn-start', None, None, 'no-tool-result', ('later',),
                                            'a transcript that lacks the repaired tool result while the Send keeps its row'),
}
for _name, (_fixture, _variant, _control, _act, _claims, _rule) in OWNED_CONTROLS.items():
    ROWS[_name] = lambda c, f=_fixture, v=_variant, b=_control, a=_act, k=_claims, r=_rule: refuted(
        c, b or a, r, 'the R claims ' + ' and '.join(k), lambda: owned(c, f, v, control=b, claims_broken=k, act=a))
# The rows that run a generation under strace, the witness of each write of Claude Code's that
# lose_writes fails, or of when Claude Code read and wrote a Send (send_timing).
TRACED_ROWS = {'lost-write-probe', 'taken-unsaved', 'stalled-take-start', 'stalled-take-delta'} | {name for name in ROWS if name.startswith('owned-')}
# The control binaries a row starts, each built from controls/<name>.patch, on the row's bridge or,
# as <name>@seam, on the test binary where the control needs a seam of the helper.
CONTROLS = {
    'unread-own': ('transcript-never-takes',),
    'native-read-failure': ('failed-read-as-empty',),
    'fold-attachment': ('fold-unread',),
    'unsynced-effect': ('false-take-absent-context',),
    'capture-off-managed': ('replay-without-capture',),
    'capture-off-provider': ('replay-without-capture',),
    'foreign-hook': ('hook-rerun-unrecorded',),
    'durable-take-loss': ('take-bars-replay',),
    'failed-read-replay': ('failed-read-as-empty',),
    'failed-read-take': ('failed-read-decides-take',),
    'failed-read-subagent': ('every-subagent-row',),
    'failed-read-subagent-agent': ('every-subagent-row',),
    'replay-crash': ('lost-replay-bars',),
    'surviving-descendant': ('own-row-only',),
    'surviving-subagent': ('main-file-only',),
    'failed-read-pending': ('failed-read-as-empty',),
    'auxiliary-count-tokens': ('auxiliary-counted',),
    'auxiliary-models': ('auxiliary-counted',),
    'auxiliary-me': ('auxiliary-counted',),
    'auxiliary-oauth': ('auxiliary-counted',),
    'auxiliary-rewrite': ('first-response-kept',),
    'refused-fold': ('output-takes', 'hook-removal-decides-nothing'),
    'abandoned-response-fresh': ('false-take-absent-context',),
    'taken-before-answer': ('answer-before-take',),
    'taken-at-answer': ('answer-before-take@seam',),
    'reoffer-hook-block': ('rehand-same-uuid',),
    'reoffer-hook-drop': ('rehand-same-uuid',),
    'reoffer-stop-cancel': ('rehand-same-uuid',),
    'reoffer-stop-prompt-check': ('rehand-same-uuid',),
    'stop-window': ('result-never-takes',),
    'undecided-pass': ('frame-bounds-one-second',),
    'running-turn': ('release-during-turn',),
    'steady-traffic': ('foreign-result-ends-step',),
    'stop-check-window': ('prompt-check-takes',),
    'hooks-disabled-input': ('result-never-takes',),
    'fold-running-tool': ('result-never-takes',),
    'fold-identical': ('result-never-takes',),
    'fold-plugin-prompt': ('result-never-takes',),
    'fold-task-notice': ('result-never-takes',),
    'fold-refused-undecided': ('absence-not-taken',),
    'settle-result-before-final': ('result-never-takes',),
    'settle-final-no-result': ('final-waits-for-result',),
}
CONTROLS.update({name: (spec[2],) for name, spec in OWNED_CONTROLS.items() if spec[2]})
CONTROLS.update({name: ('turn-ended-always',) for name in ROWS if name.startswith('taken-incomplete')})
CONTROLS.update({'taken-unsaved': ('held-take-incomplete',), 'taken-unsaved-owed': ('turn-ended-never',)})

# The rows that need a fault no release path reaches run on the bridge's test binary with
# crashfixture_test.go.txt's seams; each names its seams and why no release path reaches the fault.
# Every other row runs on `legion claude-bridge` built from the checkout, its controls on `legion`
# built with their patch.
HELD_READER = ("a release bridge reads Claude Code's stdout at once and its journal's syncs end at once, so no outside act "
               "keeps the bridge from acting on Claude Code's lines while they are written")
SEAM_ROWS = {
    'unread-own': ('arm_pipe, snapshot_pipe', "the held reader keeps Claude Code's whole turn unread in the stdout pipe at the "
                   'kill, as a hand-over record waiting for its sync holds the bridge\'s loop; ' + HELD_READER),
    'unsynced-effect': ('fail_evidence, hold_evidence', "the journal's syncs fail, then hang, for the records of the turn's rows "
                        "alone while the capture's records are synced: no outside act fails one sync of the journal's file and not another"),
    'native-read-failure': ('arm_pipe', 'the held reader keeps the bridge from recording a take of the echo before the kill, while '
                            "Claude Code's row of the Send exists; " + HELD_READER),
    'fold-attachment': ('arm_pipe', "the held reader keeps the fold's lines unread, so the journal holds no take or output of it "
                        'at the kill; ' + HELD_READER),
    'background-response': ('arm_pipe, snapshot_pipe', "the held reader keeps the bridge from seeing Claude Code's own turn begin, "
                            'so it hands the Send over while that turn waits for its model; ' + HELD_READER),
    'capture-off-managed': ('CF_MANAGED_DIR', 'Claude Code reads managed settings from /etc/claude-code, which the build Job '
                            'runs as uid 1000 and cannot write; a guest with root reaches the fault on the released bridge'),
    'abandoned-response-relaunch': ('hold_response, release_response', "the sync of the answer's record must still be in flight "
                                    "when Claude Code exits, and a release bridge's sync ends long before any outside kill can be placed in it"),
    'abandoned-response-fresh': ('hold_response, release_response', "the sync of the answer's record must still be in flight when "
                                 "Claude Code exits, and a release bridge's sync ends long before any outside kill can be placed in it"),
    'durable-take-loss': ('arm_pipe', "the held reader stands for a hand-over record waiting for its sync, while the frame's bound "
                          'and the read that takes it run; ' + HELD_READER),
    'failed-read-take': ('arm_pipe', "durable-take-loss's cut; " + HELD_READER),
    'surviving-descendant': ('arm_pipe, snapshot_pipe', "the held reader keeps the turn's take and output records from being "
                             'written while the turn runs; ' + HELD_READER),
    'surviving-subagent': ('arm_pipe', "the held reader keeps the turn's take and output records from being written while the "
                           'turn runs; ' + HELD_READER),
    'refused-fold': ('arm_pipe, snapshot_pipe', "the held reader keeps P1's lines and the drop unread, so the journal holds no "
                     'record of them at the kill; ' + HELD_READER),
    'refused-fold-identical': ('arm_pipe', "the held reader keeps P1's lines and the drop unread, so the journal holds no record "
                               'of them at the kill; ' + HELD_READER),
    'taken-before-answer': ('hold_after_take', "the bridge answers a take in the journal writer's pass that appended its record, "
                            'so no outside act places a kill after the store holds the take and before the answer'),
    'taken-incomplete-failed': ('fail_evidence_after_take', "the take's sync commits and every later sync of the turn's records "
                                "fails while the capture's records are synced: Claude Code shows its echo and its first answer line back "
                                'to back, so no outside kill falls between the take and the output record, and no outside act fails one '
                                "sync of the journal's file and not another"),
    'taken-incomplete-held': ('hold_evidence_after_take', "the take's sync commits and the next sync of the turn's records is in "
                              'flight at the kill: Claude Code shows its echo and its first answer line back to back, so no outside kill '
                              "falls between the take and the output record, and a release bridge's sync ends long before any outside "
                              'kill can be placed in it'),
}


def controls_for(names):
    """(control, mode) of each control the rows start, mode the bridge it is a change of."""
    found = set()
    for name in names:
        for control in CONTROLS.get(name, ()):
            base, _, forced = control.partition('@')
            found.add((base, forced or ('seam' if name in SEAM_ROWS else 'release')))
    return sorted(found)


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
    require(instant('2026-12-16T23:34:35.123456789Z') - instant('2026-12-16T23:34:35Z') > 0.1234
            and instant('2026-12-16T23:34:35.000+01:00') == instant('2026-12-16T22:34:35Z'), 'RFC 3339 times misread')
    require(record_lines(durable, lambda r: r['seq'] == 2) == [({'seq': 2, 'kind': 'response', 'request': 1},
                                                               b'{"seq":2,"kind":"response","request":1}\n')], 'record lines misread')
    first, answer = dict(type='user', uuid='q'), dict(type='assistant', uuid='a', parentUuid='q')
    later = dict(type='user', uuid='later', parentUuid='s')
    hook = dict(type='attachment', uuid='h', parentUuid='a', attachment=dict(type='hook_non_blocking_error'))
    summary = dict(type='system', subtype='stop_hook_summary', uuid='s', parentUuid='h')
    require(parent_walk([first, answer, later], [hook, summary], 'later') ==
            (['q', 'a', 'later'], [dict(uuid='s', kind='stop_hook_summary'), dict(uuid='h', kind='hook_non_blocking_error')], None, None),
            'the parent walk did not step past the never-printed rows of a failed write')
    require(parent_walk([first, answer, later], [hook, dict(summary, type='user')], 'later') == (['later'], [], 's', None),
            'the parent walk stepped past a missing row of a printed kind')
    require(parent_walk([first, answer, later], [hook], 'later') == (['later'], [], 's', None),
            'the parent walk stepped past a missing row no failed write holds')
    require(parent_walk([dict(first, parentUuid='later'), answer, dict(later, parentUuid='a')], [], 'later') == (['q', 'a', 'later'], [], None, 'later'),
            'the parent walk missed a cycle')
    q = dict(type='user', uuid='q', timestamp='2026-12-01T00:00:00.000Z')
    a = dict(type='assistant', uuid='a', parentUuid='q', timestamp='2026-12-01T00:00:00.100Z')
    lost = dict(type='user', uuid='lost', parentUuid='a', timestamp='2026-12-01T00:00:05.000Z')
    repaired = dict(type='assistant', uuid='repaired', parentUuid='lost', timestamp='2026-12-01T00:00:05.100Z')
    later = dict(type='user', uuid='later', parentUuid='missing', timestamp='2026-12-01T00:00:35.100Z')
    gap = dict(type='system', uuid='gap', parentUuid='repaired', timestamp='2026-12-01T00:00:35.099Z', legion=dict(repair='gap_row'))
    rows = [q, a, dict(type='last-prompt', leafUuid='a'), later, lost, repaired]
    require([r['uuid'] for r in loader_walk(rows, 'later')] == ['later'], 'the observer stepped beyond the 5 s window')
    require([r['uuid'] for r in loader_walk(rows + [gap], 'later')] == ['q', 'a', 'lost', 'repaired', 'gap', 'later'],
            'the observer did not walk through the gap row')
    edge = [q, a, lost, repaired, dict(later, timestamp='2026-12-01T00:00:10.100Z')]
    require([r['uuid'] for r in loader_walk(edge, 'later')] == ['q', 'a', 'lost', 'repaired', 'later'],
            'the observer excluded the inclusive 5 s edge')
    require(loader_leaf(rows) == 'repaired', 'the observer did not descend from the stale checkpoint')
    require(loader_leaf(rows + [gap, dict(type='last-prompt', leafUuid='later', legion=dict(repair='leaf'))]) == 'later',
            "the observer did not follow Legion's leaf row")
    require(set(CONTROLS) <= set(ROWS) and set(SEAM_ROWS) <= set(ROWS), 'a control or a seam row names no row')
    require(all((Path(__file__).parent / 'controls' / (name + '.patch')).is_file() for name, _ in controls_for(ROWS)),
            'a control has no patch')
    require(controls_for(['healthy-replay', 'capture-off-managed', 'capture-off-provider']) ==
            [('replay-without-capture', 'release'), ('replay-without-capture', 'seam')], 'controls of rows misread')
    require(controls_for(['taken-at-answer']) == [('answer-before-take', 'seam')], 'a control a row names on the test binary misread')
    try:
        refuted(type('C', (), dict(result=dict(controls=[]), event=lambda *a, **k: None))(), 'x', 'r', 'c', lambda: None)
    except AssertionError as error:
        require('left the claimed outcome standing' in str(error), 'control oracle lost its reason')
    else:
        raise AssertionError('a control whose oracle passed was accepted')
    with tempfile.NamedTemporaryFile('w', dir=os.environ['TMPDIR'], suffix='.strace', delete=False) as log:
        log.write('7 1.500000 openat(AT_FDCWD</d>, "/d/t.jsonl", O_WRONLY|O_APPEND <unfinished ...>\n'
                  '8  1.600000 write(4</dev/full<char 1:7>>, "a) = b", 6) = -1 ENOSPC (No space left on device)\n'
                  '7 1.700000 <... openat resumed>) = 3</dev/full<char 1:7>>\n')
    try:
        calls = strace_calls(Path(log.name))
    finally:
        os.unlink(log.name)
    require([(x['tid'], x['time'], x['name'], x['result']) for x in calls] ==
            [(8, 1.6, 'write', '-1 ENOSPC (No space left on device)'), (7, 1.5, 'openat', '3</dev/full<char 1:7>>')],
            'strace log misread')
    scratch = Path(tempfile.mkdtemp(prefix='cf-check-', dir=os.environ['TMPDIR']))
    try:
        c = Case(argparse.Namespace(out=scratch, version='check', head='check'), 'provider')
        try:
            c.tool = True
            c.spawn = 'CF_SPAWN'
            url = f'http://127.0.0.1:{c.server.server_address[1]}'

            def post(body, path='/v1/messages'):
                request = urllib.request.Request(url + path, data=json.dumps(body).encode(), headers={'content-type': 'application/json'})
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
            spawned = json.loads(post({'tools': [{'name': 'Bash'}, {'name': 'Agent'}], 'messages': [{'role': 'user', 'content': 'CF_SPAWN go'}]},
                                      '/v1/projects/p/locations/r/publishers/anthropic/models/m:rawPredict'))
            require(spawned['content'][0].get('name') == 'Agent', 'the spawn answer did not name the Agent tool')
            child = json.loads(post({'tools': [{'name': 'Agent'}], 'messages': [{'role': 'user', 'content': 'CF_CHILD_WORK. Reply CF_CHILD_DONE.'}]}))
            require(child['content'][0].get('type') == 'text', 'the child request did not get text')
            require(json.loads(post({}, '/v1/oauth/token')) == {} and json.loads(post({}, '/api/other')) == {}
                    and json.loads(post({}, '/v1/projects/p/locations/r/publishers/anthropic/models/count-tokens:rawPredict'))['input_tokens'],
                    'a request that is no model message got a model answer')
            events = [e['event'] for e in records(c.d / 'timeline.jsonl')]
            require(events.count('provider_request') == 5 and events.count('provider_response_sent') == 5 and events.count('provider_other') == 3,
                    'provider timeline lost a request or response: ' + repr(events))
            require([e['kind'] for e in c.responses] == ['effect', 'side', 'background_hold', 'spawn', 'child'],
                    'provider answered the wrong kinds')
        finally:
            c.close()
    finally:
        shutil.rmtree(scratch)
    print('PASS observer self-check: non-consuming Linux tee, journal edits, model answers, take answers, pins, '
          'user-text extraction, times, parent walk, control refusal, controls of rows, strace log, provider timeline and answers, '
          'process group')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--self-check', action='store_true')
    parser.add_argument('--head')
    parser.add_argument('--native', type=Path)
    parser.add_argument('--bridge', type=Path, help="the claudebridge test binary with the helper, a seam row's bridge")
    parser.add_argument('--legion', type=Path, help="`legion`, whose claude-bridge is a release row's bridge")
    parser.add_argument('--keeper', type=Path, help="the launcher test binary with its keeper helper")
    parser.add_argument('--control', action='append', default=[], help='NAME@MODE=PATH of a control binary')
    parser.add_argument('--controls-for', help='prints "<control> <mode>" for each control the comma-separated rows start, one per line')
    parser.add_argument('--list-rows', action='store_true', help='prints every row, comma-separated')
    parser.add_argument('--traced', help='prints "yes" where one of the comma-separated rows runs a generation under strace, else "no"')
    parser.add_argument('--gap-head-results', type=Path, help='checks both-pin late30/persistent artifacts against --head, the product before the gap writer')
    parser.add_argument('--strace', type=Path, help='the strace a traced generation runs its bridge under (fetch-strace.sh)')
    parser.add_argument('--plugin-root', type=Path, help="the claude-envoy build, claudelaunch's plugin root")
    parser.add_argument('--bun', type=Path, help='the bun that runs the claude-envoy server')
    parser.add_argument('--session-dsn-file', type=Path, help="the file naming the session table's database")
    parser.add_argument('--envoy-url')
    parser.add_argument('--envoy-token-file', type=Path)
    parser.add_argument('--nats-url')
    parser.add_argument('--out', type=Path)
    parser.add_argument('--rows', default=','.join(ROWS))
    args = parser.parse_args()
    if args.gap_head_results is not None:
        gap_head_results(args.gap_head_results, args.head)
        return 0
    if args.self_check:
        self_check()
        return 0
    if args.list_rows:
        print(','.join(ROWS))
        return 0
    if args.controls_for is not None:
        names = args.controls_for.split(',')
        require(all(name in ROWS for name in names), f'unknown row in {args.controls_for}; the rows are {",".join(ROWS)}')
        print('\n'.join(f'{name} {mode}' for name, mode in controls_for(names)))
        return 0
    if args.traced is not None:
        print('yes' if set(args.traced.split(',')) & TRACED_ROWS else 'no')
        return 0
    require(all((args.head, args.native, args.bridge, args.legion, args.keeper, args.plugin_root, args.bun, args.session_dsn_file,
                 args.envoy_url, args.envoy_token_file, args.nats_url, args.out)),
            'head, native, bridge, legion, keeper, plugin-root, bun, session-dsn-file, envoy-url, envoy-token-file, nats-url and out are required')
    names = args.rows.split(',')
    require(all(name in ROWS for name in names), f'unknown row in {args.rows}; the rows are {",".join(ROWS)}')
    given = {tuple(item.split('=', 1)[0].split('@', 1)): item.split('=', 1)[1] for item in args.control}
    missing = [f'{name}@{mode}' for name, mode in controls_for(names) if (name, mode) not in given]
    require(not missing, 'the rows need the control binaries ' + ', '.join(missing))
    require(args.strace or not set(names) & TRACED_ROWS, 'the rows ' + ','.join(sorted(set(names) & TRACED_ROWS)) + ' need --strace')
    args.version = pins().get(sha(args.native.read_bytes()))
    require(args.version is not None, 'native binary does not match either approved full SHA-256 pin')
    require(LIBC.prctl(36, 1, 0, 0, 0) == 0, 'cannot become native orphan subreaper')
    args.bridge_sha256 = sha(args.bridge.read_bytes())
    args.legion_sha256 = sha(args.legion.read_bytes())
    args.controls = {key: (Path(path), sha(Path(path).read_bytes())) for key, path in given.items()}
    require(all(digest not in (args.bridge_sha256, args.legion_sha256) for _, digest in args.controls.values()),
            'a control binary equals a product binary')
    args.out.mkdir(parents=True)
    dump(args.out / 'inputs.json', dict(head=args.head, version=args.version, native=str(args.native), native_sha256=sha(args.native.read_bytes()),
                                       bridge_sha256=args.bridge_sha256, legion_sha256=args.legion_sha256,
                                       keeper_sha256=sha(args.keeper.read_bytes()),
                                       controls={f'{name}@{mode}': digest for (name, mode), (_, digest) in args.controls.items()},
                                       envoy_channel_sha256=sha((args.plugin_root / 'dist' / 'envoy-channel.js').read_bytes()),
                                       envoy_url=args.envoy_url, nats_url=args.nats_url,
                                       modes={name: 'seam' if name in SEAM_ROWS else 'release' for name in names},
                                       fixture=manifest(Path(__file__).parent)))
    results = []

    # A row that waits past its bound fails with the place it waited at, and the next row runs.
    def overran(signum, frame):
        raise TimeoutError(f'the row ran past {ROW_SECONDS} s')
    signal.signal(signal.SIGALRM, overran)
    for name in names:
        c = Case(args, name)
        try:
            signal.alarm(ROW_SECONDS)
            ROWS[name](c)
            c.result['outcome'] = 'pass'
        except Exception:
            c.result.update(outcome='fail', error=traceback.format_exc())
        finally:
            signal.alarm(0)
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
