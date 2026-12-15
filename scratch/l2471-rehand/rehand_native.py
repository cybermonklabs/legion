#!/usr/bin/env python3
# LINUX-2471 scratch rows (not product code): what real Claude Code does with a second stdin line
# that carries the uuid of a line it already read, after a cancel_async_message of that uuid. The
# bridge's give-back writes the frame again under its first uuid (stop.go giveBack -> sendNext at
# b4efb051). Drives `claude -p --input-format stream-json --output-format stream-json --verbose
# --replay-user-messages` against the E6 harness's stand-in provider, as stopq_native.py did, and
# keeps Claude Code's stdout and stdin with a monotonic clock, its debug log, its transcript and
# the stand-in's request log.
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

NOW = time.monotonic
F_TEXT = 'RH_F the frame the stop cancelled'


class Stand(e6.Provider):
    """The harness's stand-in provider: it logs the markers of each request's last message and
    holds the first request naming RH_HOLD_A for the row's hold seconds."""

    def do_POST(self):
        raw = self.rfile.read(int(self.headers.get('content-length', 0)))
        row = self.server.case
        try:
            messages = json.loads(raw or b'{}').get('messages', [])
        except ValueError:
            messages = []
        if 'count_tokens' not in self.path:
            last = json.dumps(messages[-1].get('content', '')) if messages else ''
            row.arrival({'path': self.path, 'last': [m for m in row.markers if m in last]})
            if 'RH_HOLD_A' in last and not row.held_once:
                row.held_once = True
                time.sleep(row.hold)
        connection, self.rfile = self.rfile, io.BytesIO(raw)
        try:
            super().do_POST()
        finally:
            self.rfile = connection


class Native:
    def __init__(self, name, version, hold):
        self.name, self.version, self.hold, self.held_once = name, version, hold, False
        self.seconds, self.slow, self.child_started = 3, 0.02, threading.Event()
        self.d = e6.ROOT / name
        self.d.mkdir()
        for sub in ['config', 'home', 'cwd']:
            (self.d / sub).mkdir()
        self.rows, self.markers, self.lock = [], ['RH_W', 'RH_HOLD_A', 'RH_F', 'RH_FNEW'], threading.Lock()
        self.server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Stand)
        self.server.daemon_threads, self.server.case = True, self
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        e6.dump(self.d / 'mcp.json', {'mcpServers': {}})
        self.sid = str(uuid.uuid4())
        binary = e6.TOOLS / ('claude-' + version)
        env = {'PATH': os.environ['PATH'], 'SHELL': '/bin/bash', 'TERM': 'dumb', 'HOME': str(self.d / 'home'), 'TMPDIR': os.environ.get('TMPDIR', '/tmp'),
               'CLAUDE_CONFIG_DIR': str(self.d / 'config'), 'CLAUDE_CODE_DISABLE_CRON': '1', 'CLAUDE_CODE_RESUME_INTERRUPTED_TURN': '0',
               'ANTHROPIC_API_KEY': 'DUMMY_LOCAL_ONLY', 'ANTHROPIC_BASE_URL': 'http://127.0.0.1:%d' % self.server.server_address[1],
               'CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC': '1'}
        args = [str(binary), '-p', '--input-format', 'stream-json', '--output-format', 'stream-json', '--verbose', '--replay-user-messages',
                '--permission-mode', 'bypassPermissions', '--strict-mcp-config', '--mcp-config', str(self.d / 'mcp.json'),
                '--model', 'claude-sonnet-4-5', '--session-id', self.sid, '--debug-file', str(self.d / 'claude.debug.log')]
        e6.dump(self.d / 'launch.json', {'argv': args, 'env': env, 'session': self.sid, 'version': version, 'hold': hold})
        self.err = (self.d / 'claude.stderr.log').open('wb')
        self.p = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=self.err, cwd=self.d / 'cwd', env=env, start_new_session=True)
        self.pid = self.p.pid
        threading.Thread(target=self.read, daemon=True).start()

    def arrival(self, row):
        e6.append(self.d / 'arrivals.jsonl', row)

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
        e6.append(self.d / 'stdin.jsonl', {'frame': obj})
        self.p.stdin.write(raw)
        self.p.stdin.flush()
        return mono

    def user(self, text, uuid_=None):
        uuid_ = uuid_ or str(uuid.uuid4())
        return uuid_, self.write({'type': 'user', 'message': {'role': 'user', 'content': [{'type': 'text', 'text': text}]}, 'uuid': uuid_})

    def control(self, subtype, **fields):
        rid = 'rehand-%s-%s' % (subtype, uuid.uuid4().hex[:8])
        return rid, self.write({'type': 'control_request', 'request_id': rid, 'request': dict(subtype=subtype, **fields)})

    def until(self, pred, label, timeout):
        start = NOW()
        while not pred():
            if NOW() - start > timeout:
                raise TimeoutError(label)
            if self.p.poll() is not None:
                raise RuntimeError('claude exited %s during %s' % (self.p.returncode, label))
            time.sleep(0.02)

    def response(self, rid):
        for mono, row in self.snapshot():
            if row.get('type') == 'control_response' and row.get('response', {}).get('request_id') == rid:
                return mono, row['response']
        return None

    def states(self, command):
        return [row.get('state') for _, row in self.snapshot() if row.get('type') == 'command_lifecycle' and row.get('command_uuid') == command]

    def result_of(self, command):
        return [row for _, row in self.snapshot() if row.get('type') == 'result' and command in (row.get('user_message_uuids') or [])]

    def arrivals(self):
        return e6.rows(self.d / 'arrivals.jsonl')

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
        self.server.shutdown()
        self.server.server_close()


def story(row, command, zero, since=None):
    """What Claude Code wrote of one input after `since` (default: all), relative to zero."""
    out = []
    for mono, line in row.snapshot():
        if since is not None and mono < since:
            continue
        kind = line.get('type')
        t = round(mono - zero, 3)
        if kind == 'command_lifecycle' and line.get('command_uuid') == command:
            out.append({'t': t, 'line': 'command_lifecycle ' + line.get('state')})
        elif kind == 'system' and line.get('subtype') == 'init' and command in (line.get('user_message_uuids') or []):
            out.append({'t': t, 'line': 'init naming it'})
        elif kind == 'user' and line.get('uuid') == command:
            out.append({'t': t, 'line': 'echo isReplay=%s' % line.get('isReplay')})
        elif kind == 'result' and command in (line.get('user_message_uuids') or []):
            out.append({'t': t, 'line': 'result %s %s num_turns=%s names=%s' % (line.get('subtype'), line.get('terminal_reason'), line.get('num_turns'), line.get('user_message_uuids'))})
    return out


def transcript(row):
    out = []
    for path in sorted((row.d / 'config' / 'projects').rglob('*.jsonl')):
        for line in e6.rows(path):
            if line.get('type') == 'user' and line.get('uuid'):
                content = line.get('message', {}).get('content')
                body = content if isinstance(content, str) else ' '.join(block.get('text', '') for block in content or [] if isinstance(block, dict))
                out.append({'uuid': line['uuid'], 'markers': [m for m in row.markers if m in body]})
    return out


def debug_lines(row, needle):
    try:
        return [line for line in (row.d / 'claude.debug.log').read_text(errors='replace').splitlines() if needle in line]
    except FileNotFoundError:
        return []


def warm(row):
    w, _ = row.user('RH_W warm-up')
    row.until(lambda: row.result_of(w), 'warm-up result', 90)


def long_turn(row):
    """A starts a turn whose model call the stand-in holds row.hold seconds."""
    a, _ = row.user('RH_HOLD_A long turn')
    row.until(lambda: 'started' in row.states(a) and any('RH_HOLD_A' in r['last'] for r in row.arrivals()), 'A under way at the stand-in', 30)
    return a


def answer(row, rid, zero, sent):
    row.until(lambda: row.response(rid), 'control response ' + rid, 15)
    mono, response = row.response(rid)
    return {'written_t': round(sent - zero, 3), 'answered_t': round(mono - zero, 3), 'response': response}


def rehand(row, report, f, zero):
    """The give-back: F's line once more, with F's uuid and text. Then F's text under a new uuid,
    which shows the process still runs new lines and that F's content runs under another uuid."""
    since = row.write({'type': 'user', 'message': {'role': 'user', 'content': [{'type': 'text', 'text': F_TEXT}]}, 'uuid': f})
    report['F']['second_write_t'] = round(since - zero, 3)
    time.sleep(8)
    report['F']['after_second_write'] = story(row, f, zero, since)
    report['F']['stand_in_requests_after_second_write'] = [r for r in row.arrivals() if 'RH_F' in r['last'] and r['mono'] >= since]
    report['F']['states_total'] = row.states(f)
    fnew, sent = row.user('RH_FNEW ' + F_TEXT)
    report['FNEW'] = {'uuid': fnew, 'written_t': round(sent - zero, 3)}
    try:
        row.until(lambda: row.result_of(fnew), 'FNEW result', 40)
    finally:
        report['FNEW']['story'] = story(row, fnew, zero)
        report['FNEW']['stand_in_requests'] = [r for r in row.arrivals() if 'RH_FNEW' in r['last']]
        report['alive_at_end'] = row.p.poll() is None


def row_false(row, report, interrupt):
    """cancel_async_message(F) before F's line (answered false), then F's line, which Claude Code
    queues behind A; with an interrupt, as the stop writes after its cancel; F is dropped at its
    dispatch by the pending mark. Then the give-back (rehand)."""
    a = long_turn(row)
    f = str(uuid.uuid4())
    report['A'], report['F'] = {'uuid': a}, {'uuid': f}
    zero = NOW()
    rid, sent = row.control('cancel_async_message', message_uuid=f)
    report['controls'] = {'cancel_async_message': answer(row, rid, zero, sent)}
    _, sent = row.user(F_TEXT, uuid_=f)
    report['F']['first_write_t'] = round(sent - zero, 3)
    row.until(lambda: 'queued' in row.states(f), 'F queued', 15)
    if interrupt:
        rid, sent = row.control('interrupt')
        report['controls']['interrupt'] = answer(row, rid, zero, sent)
    row.until(lambda: 'cancelled' in row.states(f) or 'started' in row.states(f), "F's drop or start", 40)
    time.sleep(1)
    report['F']['before_second_write'] = story(row, f, zero)
    report['A']['story'] = story(row, a, zero)
    rehand(row, report, f, zero)


def row_true(row, report):
    """F's line, queued behind A; cancel_async_message(F) answered true; the stop's interrupt; A
    aborted. Then the give-back (rehand)."""
    a = long_turn(row)
    f, sent = row.user(F_TEXT)
    report['A'], report['F'] = {'uuid': a}, {'uuid': f}
    zero = sent
    report['F']['first_write_t'] = 0.0
    row.until(lambda: 'queued' in row.states(f), 'F queued', 15)
    rid, sent = row.control('cancel_async_message', message_uuid=f)
    report['controls'] = {'cancel_async_message': answer(row, rid, zero, sent)}
    rid, sent = row.control('interrupt')
    report['controls']['interrupt'] = answer(row, rid, zero, sent)
    row.until(lambda: any(line.get('type') == 'result' for mono, line in row.snapshot() if mono >= sent), 'a result after the interrupt', 30)
    time.sleep(1)
    report['F']['before_second_write'] = story(row, f, zero)
    report['A']['story'] = story(row, a, zero)
    rehand(row, report, f, zero)


def row_completed(row, report):
    """Control: F runs to its result, then F's line once more with F's uuid."""
    f, zero = row.user(F_TEXT)
    report['F'] = {'uuid': f, 'first_write_t': 0.0}
    row.until(lambda: row.result_of(f), "F's result", 30)
    time.sleep(1)
    report['F']['before_second_write'] = story(row, f, zero)
    rehand(row, report, f, zero)


ROWS = {
    'false-dropped-at-dispatch': lambda row, report: row_false(row, report, interrupt=False),
    'false-interrupt-dropped-at-dispatch': lambda row, report: row_false(row, report, interrupt=True),
    'true-interrupt': row_true,
    'completed-control': row_completed,
}


def run(name, version):
    report = {'row': name, 'version': version}
    row = None
    try:
        row = Native(name + '-' + version, version, hold=0.02 if name == 'completed-control' else 4.0)
        report['pid'] = row.pid
        warm(row)
        ROWS[name](row, report)
        report['outcome'] = 'observed'
    except Exception:
        report['outcome'] = 'failed'
        report['error'] = traceback.format_exc()
    finally:
        if row:
            f = report.get('F', {}).get('uuid')
            report['transcript'] = transcript(row)
            report['transcript_rows_of_F'] = sum(1 for r in report['transcript'] if r['uuid'] == f)
            report['debug_lines_naming_F'] = debug_lines(row, f) if f else []
            report['stand_in_arrivals'] = row.arrivals()
            row.finish()
            report['exit'] = row.p.returncode
            e6.dump(row.d / 'report.json', report)
    print(json.dumps({k: v for k, v in report.items() if k not in ('stand_in_arrivals', 'transcript')}), flush=True)
    return report['outcome'] == 'observed'


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--version', required=True, choices=['2.1.310', '2.1.311'])
    parser.add_argument('rows', nargs='*', default=list(ROWS))
    args = parser.parse_args()
    ok = [run(name, args.version) for name in args.rows]
    raise SystemExit(0 if all(ok) else 1)


if __name__ == '__main__':
    main()
