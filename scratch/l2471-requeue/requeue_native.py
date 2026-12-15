#!/usr/bin/env python3
# LINUX-2471 requeue rows (scratch, not product code), without the bridge: whether real Claude Code
# runs, later in the same process, a frame F that it named in a result with num_turns 0 and a
# prompt_check error (sign a), or that its transcript removed with reason dropped_by_hook (sign b).
# Drives `claude -p --input-format stream-json --output-format stream-json --verbose
# --replay-user-messages` as rehand_native.py does, against a stand-in provider on 127.0.0.1 that
# logs every request, with requeue_hook.py as the UserPromptSubmit hook. Each repeat is a fresh
# process: a warm-up turn, the case, a wait for the running turn's end, an idle watch, then two
# later Sends N1 and N2, each run to its result.
#
#   a-idle      F (slow hook) to an idle process; the bridge's plain interrupt during F's hook.
#   a-queued    F (slow hook) queued behind A, whose model call the stand-in holds; the plain
#               interrupt once A has ended and F's hook runs.
#   a-sendnow   control: F (slow hook), then S queued, then an interrupt with send_now for S, the
#               path whose cut puts F back on the queue (fR, "a prompt check cut for a message to
#               run"); the bridge never writes send_now.
#   a-optin     control: a-idle with F carrying requeue_if_interrupted_within_ms, the SDK field that
#               asks Claude Code to put a prompt back when an interrupt crosses its turn's take
#               (requeueTaken); the bridge never writes it.
#   b-fold      F (blocking hook) written while A's foreground Bash tool runs, so Claude Code folds
#               it into A's turn at the next model request (as cg/fold-withheld-310 did).
#   b-queued    F (blocking hook) queued behind A, whose model call the stand-in holds.
#   b-idle      F (blocking hook) to an idle process.
import argparse
import http.server
import io
import json
import os
import subprocess
import threading
import time
import traceback
import uuid

import experiments as e6
import requeue_common as rq

NOW = time.monotonic
HOLD_A = 2.0
TOOL_SECONDS = 2.5
IDLE_WATCH = 5.0


class Stand(e6.Provider):
    """e6.Provider, which logs each body to requests.jsonl, plus: a foreground Bash tool for a turn
    whose last message holds RH_TOOL_A, and a hold of HOLD_A for the first one holding RH_HOLD_A."""

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get('content-length', 0)))
        row = self.server.case
        try:
            body = json.loads(raw or b'{}')
        except ValueError:
            body = {}
        row.request(rq.request_row(self.path, body, row.markers))
        if 'count_tokens' not in self.path:
            messages = body.get('messages', [])
            last = json.dumps(messages[-1].get('content', '')) if messages else ''
            if 'RH_TOOL_A' in last and 'tool_result' not in last:
                e6.append(row.d / 'requests.jsonl', {'path': self.path, 'body': body, 'answered': 'foreground Bash'})
                return rq.sse(self, rq.foreground_bash('printf start > %s; sleep %s; printf RQ_TOOL_DONE' % (row.d / 'gate', TOOL_SECONDS)), 'tool_use')
            if 'RH_HOLD_A' in last and not row.held:
                row.held = True
                time.sleep(HOLD_A)
        connection, self.rfile = self.rfile, io.BytesIO(raw)
        try:
            super().do_POST()
        finally:
            self.rfile = connection


class Native:
    def __init__(self, name, version):
        self.name, self.version, self.held = name, version, False
        self.seconds, self.slow, self.child_started = 3, 0.02, threading.Event()
        self.d = e6.ROOT / name
        self.d.mkdir(parents=True)
        for sub in ['config', 'home', 'cwd']:
            (self.d / sub).mkdir()
        self.markers = rq.marks()
        self.rows, self.requests, self.stdin, self.events, self.lock = [], [], [], [], threading.Lock()
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Stand)
        self.server.daemon_threads, self.server.case = True, self
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        e6.dump(self.d / 'mcp.json', {'mcpServers': {}})
        plugin = rq.plugin(self.d / 'plugin', e6.TOOLS / 'requeue_hook.py')
        self.sid = str(uuid.uuid4())
        binary = e6.TOOLS / ('claude-' + version)
        env = {'PATH': os.environ['PATH'], 'SHELL': '/bin/bash', 'TERM': 'dumb', 'HOME': str(self.d / 'home'), 'TMPDIR': os.environ.get('TMPDIR', '/tmp'),
               'CLAUDE_CONFIG_DIR': str(self.d / 'config'), 'CLAUDE_CODE_DISABLE_CRON': '1', 'CLAUDE_CODE_RESUME_INTERRUPTED_TURN': '0',
               'ANTHROPIC_API_KEY': 'DUMMY_LOCAL_ONLY', 'ANTHROPIC_BASE_URL': 'http://127.0.0.1:%d' % self.server.server_address[1],
               'CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC': '1', 'RQ_HOOK_LOG': str(self.d / 'hooks.jsonl'), 'E6_DIR': str(self.d)}
        args = [str(binary), '-p', '--input-format', 'stream-json', '--output-format', 'stream-json', '--verbose', '--replay-user-messages',
                '--include-hook-events', '--permission-mode', 'bypassPermissions', '--strict-mcp-config', '--mcp-config', str(self.d / 'mcp.json'),
                '--plugin-dir', str(plugin), '--model', 'claude-sonnet-4-5', '--session-id', self.sid, '--debug-file', str(self.d / 'claude.debug.log')]
        e6.dump(self.d / 'launch.json', {'argv': args, 'env': env, 'session': self.sid, 'version': version, 'markers': self.markers,
                                         'hold_a': HOLD_A, 'tool_seconds': TOOL_SECONDS, 'idle_watch': IDLE_WATCH})
        self.transcript = rq.TranscriptWatch(self.d / 'config' / 'projects', self.d / 'transcript.timed.jsonl')
        self.err = (self.d / 'claude.stderr.log').open('wb')
        self.p = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.err, cwd=self.d / 'cwd', env=env, start_new_session=True)
        self.pid = self.p.pid
        threading.Thread(target=self.read, daemon=True).start()

    def request(self, row):
        with self.lock:
            self.requests.append(row)
            with (self.d / 'model-requests.jsonl').open('a') as f:
                f.write(json.dumps(row) + '\n')

    def event(self, what):
        with self.lock:
            self.events.append((NOW(), what))

    def read(self):
        with (self.d / 'stdout.jsonl').open('ab', buffering=0) as raw_file, (self.d / 'stdout.timed.jsonl').open('a') as timed:
            for raw in self.p.stdout:
                mono = NOW()
                raw_file.write(raw)
                try:
                    obj = json.loads(raw)
                except ValueError:
                    obj = {'unparsed': raw.decode(errors='replace')}
                timed.write(json.dumps({'mono': mono, 'line': obj}) + '\n')
                timed.flush()
                with self.lock:
                    self.rows.append((mono, obj))

    def snapshot(self):
        with self.lock:
            return list(self.rows)

    def write(self, obj):
        raw = (json.dumps(obj) + '\n').encode()
        mono = NOW()
        with self.lock:
            self.stdin.append((mono, obj))
        e6.append(self.d / 'stdin.jsonl', {'frame': obj})
        self.p.stdin.write(raw)
        self.p.stdin.flush()
        return mono

    def user(self, text, uuid_=None, **fields):
        uuid_ = uuid_ or str(uuid.uuid4())
        return uuid_, self.write(dict({'type': 'user', 'message': {'role': 'user', 'content': [{'type': 'text', 'text': text}]}, 'uuid': uuid_}, **fields))

    def control(self, subtype, **fields):
        rid = 'rq-%s-%s' % (subtype, uuid.uuid4().hex[:8])
        return rid, self.write({'type': 'control_request', 'request_id': rid, 'request': dict(subtype=subtype, **fields)})

    def until(self, pred, label, timeout):
        start = NOW()
        while not pred():
            if NOW() - start > timeout:
                raise TimeoutError(label)
            if self.p.poll() is not None:
                raise RuntimeError('claude exited %s during %s' % (self.p.returncode, label))
            time.sleep(0.02)

    def soft(self, pred, label, timeout, report):
        try:
            self.until(pred, label, timeout)
            return True
        except TimeoutError:
            report.setdefault('waits_not_met', []).append(label)
            return False

    def states(self, command):
        return [row.get('state') for _, row in self.snapshot() if row.get('type') == 'command_lifecycle' and row.get('command_uuid') == command]

    def result_of(self, command):
        return [row for _, row in self.snapshot() if row.get('type') == 'result' and command in (row.get('user_message_uuids') or [])]

    def result_after(self, mono):
        return [row for t, row in self.snapshot() if row.get('type') == 'result' and t > mono]

    def hooks(self):
        return e6.rows(self.d / 'hooks.jsonl')

    def hook_running(self, name):
        calls = [row for row in self.hooks() if self.markers[name] in (row.get('prompt') or '')]
        return bool(calls) and calls[-1].get('phase') == 'start'

    def model_request_with(self, name):
        with self.lock:
            return any(name in row['markers_last'] for row in self.requests if 'count_tokens' not in row['path'])

    def idle(self):
        """No input with a non-final lifecycle state, and no init after the last result."""
        rows = self.snapshot()
        last = {}
        for _, row in rows:
            if row.get('type') == 'command_lifecycle':
                last[row.get('command_uuid')] = row.get('state')
        if any(state not in rq.FINAL for state in last.values()):
            return False
        kinds = [i for i, (_, row) in enumerate(rows) if row.get('type') == 'result' or (row.get('type') == 'system' and row.get('subtype') == 'init')]
        return not kinds or rows[kinds[-1]][1].get('type') == 'result'

    def finish(self):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=15)
        except Exception:
            for sig, wait in ((15, 6), (9, 3)):
                try:
                    os.killpg(self.p.pid, sig)
                    self.p.wait(timeout=wait)
                    break
                except Exception:
                    pass
        self.err.close()
        self.transcript.close()
        self.server.shutdown()
        self.server.server_close()


def warm(row):
    w, _ = row.user(row.markers['W'] + ' warm-up')
    row.until(lambda: row.result_of(w), 'warm-up result', 90)
    return w


def f_line(row, token):
    return row.markers['F'] + ' the frame ' + token


def hold_a(row):
    a, _ = row.user(row.markers['A'] + ' RH_HOLD_A a long turn')
    row.until(lambda: 'started' in row.states(a) and row.model_request_with('A'), 'A at the stand-in', 30)
    return a


def interrupt(row, report, **fields):
    rid, sent = row.control('interrupt', **fields)
    row.event('interrupt written ' + json.dumps(fields))
    row.until(lambda: any(line.get('type') == 'control_response' and line.get('response', {}).get('request_id') == rid for _, line in row.snapshot()), 'interrupt answer', 15)
    report['interrupt'] = {'request_id': rid, 'fields': fields}
    return sent


def case_a_idle(row, report, **fields):
    f, _ = row.user(f_line(row, 'RH_SLOWHOOK'), **fields)
    report['F'] = f
    row.until(lambda: row.hook_running('F'), "F's hook running", 20)
    sent = interrupt(row, report)
    row.soft(lambda: row.result_after(sent), 'a result after the interrupt', 30, report)


def case_a_queued(row, report):
    a = hold_a(row)
    report['A'] = a
    f, _ = row.user(f_line(row, 'RH_SLOWHOOK'))
    report['F'] = f
    row.until(lambda: 'queued' in row.states(f), 'F queued', 15)
    row.until(lambda: row.result_of(a), "A's result", 30)
    if not row.soft(lambda: row.hook_running('F'), "F's hook running after A's result", 10, report):
        report['F_hook_before_interrupt'] = [r for r in row.hooks() if row.markers['F'] in (r.get('prompt') or '')]
    sent = interrupt(row, report)
    row.soft(lambda: row.result_after(sent), 'a result after the interrupt', 30, report)


def case_a_sendnow(row, report):
    f, _ = row.user(f_line(row, 'RH_SLOWHOOK'))
    report['F'] = f
    row.until(lambda: row.hook_running('F'), "F's hook running", 20)
    s, _ = row.user(row.markers['S'] + ' sent now')
    report['S'] = s
    row.until(lambda: 'queued' in row.states(s), 'S queued', 15)
    interrupt(row, report, send_now=True, message_uuid=s)
    row.soft(lambda: row.result_of(s), "S's result", 30, report)


def case_b_fold(row, report):
    gate = row.d / 'gate'
    a, _ = row.user(row.markers['A'] + ' RH_TOOL_A a turn with a foreground tool')
    report['A'] = a
    row.until(gate.exists, "A's tool running", 30)
    f, _ = row.user(f_line(row, 'RH_BLOCK'))
    report['F'] = f
    row.until(lambda: 'queued' in row.states(f), 'F queued', 15)
    row.until(lambda: row.result_of(a), "A's result", 30)


def case_b_queued(row, report):
    a = hold_a(row)
    report['A'] = a
    f, _ = row.user(f_line(row, 'RH_BLOCK'))
    report['F'] = f
    row.until(lambda: 'queued' in row.states(f), 'F queued', 15)
    row.until(lambda: row.result_of(a), "A's result", 30)
    row.soft(lambda: any(state in rq.FINAL for state in row.states(f)), "F's final state", 20, report)


def case_b_idle(row, report):
    f, _ = row.user(f_line(row, 'RH_BLOCK'))
    report['F'] = f
    row.soft(lambda: any(state in rq.FINAL for state in row.states(f)), "F's final state", 20, report)


CASES = {'a-idle': case_a_idle, 'a-queued': case_a_queued, 'a-sendnow': case_a_sendnow,
         'a-optin': lambda row, report: case_a_idle(row, report, requeue_if_interrupted_within_ms=10000),
         'b-fold': case_b_fold, 'b-queued': case_b_queued, 'b-idle': case_b_idle}


def sign_of(row, case, f):
    if case.startswith('a'):
        return rq.sign_a(row.snapshot(), f)
    row.soft(lambda: rq.sign_b(row.transcript.rows(), f), 'the dropped_by_hook transcript row', 5, {})
    return rq.sign_b(row.transcript.rows(), f)


def watch_on(row, report):
    """The running turn's end, an idle watch, then N1 and N2, each to its result."""
    row.soft(row.idle, 'idle after the case', 25, report)
    row.event('idle after the case')
    time.sleep(IDLE_WATCH)
    for name in ('N1', 'N2'):
        n, _ = row.user(row.markers[name] + ' a later Send')
        report[name] = n
        row.event(name + ' written')
        row.soft(lambda: row.result_of(n), name + ' result', 40, report)
        row.soft(row.idle, 'idle after ' + name, 20, report)
    time.sleep(2)


def summarize(row, case, report):
    stdout, transcript, hooks = row.snapshot(), row.transcript.rows(), row.hooks()
    f = report['F']
    if report.get('sign') is None:
        report['sign'] = rq.sign_a(stdout, f) if case.startswith('a') else rq.sign_b(transcript, f)
    zero = report['zero'] = next(mono for mono, frame in row.stdin if frame.get('uuid') == f)
    others = {name: (report.get(name), row.markers[name]) for name in ('W', 'A', 'S', 'N1', 'N2')}
    sign = report['sign']
    ref = sign or rq.reference(case, stdout, f)
    report['sign_t'] = None if sign is None else round(sign['mono'] - zero, 3)
    report['ref_t'] = None if ref is None else round(ref['mono'] - zero, 3)
    report['timeline'] = rq.timeline(zero, (f, row.markers['F']), stdout, row.stdin, row.requests, transcript, hooks, others, row.events)
    report['verdict'] = rq.verdict(ref, sign is not None, f, row.markers['F'], stdout, row.requests, transcript, hooks, row.stdin)
    report['transcript_rows_naming_F'] = [{'t': round(r['mono'] - zero, 3), 'n': r['n'], 'line': rq.describe(r['line'])} for r in transcript if rq.mentions(r['line'], f, row.markers['F'])]
    report['model_requests'] = [{'t': round(r['mono'] - zero, 3), 'path': r['path'], 'messages': r['messages'], 'markers_any': r['markers_any'], 'markers_last': r['markers_last'],
                                 'holds_F': 'F' in r['markers_any']} for r in row.requests]
    try:
        debug = (row.d / 'claude.debug.log').read_text(errors='replace').splitlines()
    except FileNotFoundError:
        debug = []
    report['debug_lines'] = [line[:400] for line in debug if any(key in line for key in (f, 'prompt check cut', 'requeueTaken', 'requeue_taken', 'put back', 'resurrect', 'Skipping duplicate',
                                                                                        'dropped_by_hook', 'Hooks: UserPromptSubmit', 'interrupt'))]


def run(case, version, repeat):
    report = {'case': case, 'version': version, 'repeat': repeat}
    row = None
    try:
        row = Native('%s-%s-r%d' % (case, version, repeat), version)
        report['pid'], report['markers'] = row.pid, row.markers
        report['W'] = warm(row)
        row.event('case starts')
        CASES[case](row, report)
        report['sign'] = sign_of(row, case, report['F'])
        row.event('case ends')
        watch_on(row, report)
        report['outcome'] = 'observed'
    except Exception:
        report['outcome'] = 'failed'
        report['error'] = traceback.format_exc()
    finally:
        if row:
            time.sleep(0.5)
            report['alive_at_end'] = row.p.poll() is None
            row.finish()
            report['exit'] = row.p.returncode
            if report.get('F'):
                try:
                    summarize(row, case, report)
                except Exception:
                    report['summary_error'] = traceback.format_exc()
            e6.dump(row.d / 'report.json', report)
    print(json.dumps({k: report.get(k) for k in ('case', 'version', 'repeat', 'outcome', 'error', 'waits_not_met', 'sign_t', 'summary_error')} | {'verdict': report.get('verdict')}), flush=True)
    return report['outcome'] == 'observed' and 'summary_error' not in report


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--version', required=True, choices=['2.1.310', '2.1.311'])
    parser.add_argument('--repeats', type=int, default=3)
    parser.add_argument('cases', nargs='*', default=list(CASES))
    args = parser.parse_args()
    ok = [run(case, args.version, repeat) for case in args.cases for repeat in range(1, args.repeats + 1)]
    raise SystemExit(0 if all(ok) else 1)


if __name__ == '__main__':
    main()
