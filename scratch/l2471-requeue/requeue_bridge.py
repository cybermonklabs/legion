#!/usr/bin/env python3
# LINUX-2471 requeue rows (scratch, not product code), through the real `legion claude-bridge`: the
# E6 harness's bridge path (experiments.Case: the bridge, tap.py as its argv[0] with real Claude Code
# under it, the stand-in provider, deliveries through the bridge's inbox socket), with
# requeue_hook.py as the UserPromptSubmit hook. One repeat per run: a baseline turn, the case, the
# running turn's end, an idle watch, then two later Sends N1 and N2, each run to its result.
#
#   a        F (slow hook) delivered to an idle bridge; a Stop of the bridge's turn while F's hook
#            runs, so the bridge's plain interrupt lands inside F's prompt check.
#   b-idle   F (blocking hook) delivered to an idle bridge.
#   b-fold   the rehand rows' skeleton: a background task, then A as the bridge's turn while the task
#            finishes; F waits in the bridge's queue and is handed over at A's result, while Claude
#            Code's own turn for the finished task runs a foreground Bash tool, so F is folded into
#            that turn at its next model request.
import argparse
import io
import json
import os
import pathlib
import socket
import threading
import time
import traceback

import experiments as e6
import requeue_common as rq

NOW = time.monotonic
IDLE_WATCH = 5.0
OWN_TOOL_SECONDS = 3
case = None
report = {}
events = []
own_tool = threading.Event()


def event(what):
    events.append((NOW(), what))


def own_turn_runs_a_tool():
    """The stand-in answers the first model request of Claude Code's own turn for its finished
    background task (the last message holds the task notification) with a foreground Bash tool."""
    original = e6.Provider.do_POST

    def do_post(self):
        raw = self.rfile.read(int(self.headers.get('content-length', 0)))
        try:
            messages = json.loads(raw or b'{}').get('messages', [])
        except ValueError:
            messages = []
        last = json.dumps(messages[-1].get('content', '')) if messages else ''
        if 'count_tokens' not in self.path and 'task-notification' in last and 'tool_result' not in last and not own_tool.is_set():
            own_tool.set()
            e6.append(self.server.case.d / 'requests.jsonl', {'path': self.path, 'body': json.loads(raw), 'answered': 'foreground Bash'})
            e6.append(self.server.case.d / 'events.jsonl', {'event': 'own_turn_tool', 'seconds': OWN_TOOL_SECONDS})
            return rq.sse(self, rq.foreground_bash('sleep %d; printf RQ_OWN_TOOL_DONE' % OWN_TOOL_SECONDS), 'tool_use')
        connection, self.rfile = self.rfile, io.BytesIO(raw)
        try:
            original(self)
        finally:
            self.rfile = connection

    e6.Provider.do_POST = do_post


def native():
    out = []
    for row in e6.rows(case.d / 'owned-stdout.jsonl'):
        try:
            out.append((row['mono'], json.loads(row['native_line'])))
        except (KeyError, ValueError):
            pass
    return out


def stdin():
    return [(row['mono'], row['frame']) for row in e6.rows(case.d / 'controls.jsonl') if row.get('event') == 'write']


def user_writes(uuid_):
    return [mono for mono, frame in stdin() if frame.get('type') == 'user' and frame.get('uuid') == uuid_]


def requests(markers):
    out = []
    for row in e6.rows(case.d / 'requests.jsonl'):
        r = rq.request_row(row.get('path', ''), row.get('body') or {}, markers)
        r['mono'] = row['mono']
        out.append(r)
    return out


def hooks():
    return e6.rows(case.d / 'hooks.jsonl')


def hook_running(marker):
    calls = [row for row in hooks() if marker in (row.get('prompt') or '')]
    return bool(calls) and calls[-1].get('phase') == 'start'


def answered(delivery):
    return [row for row in case.answers if row.get('id') == delivery]


def result_naming(uuid_, after=0):
    return [row for mono, row in native() if mono > after and row.get('type') == 'result' and uuid_ in (row.get('user_message_uuids') or [])]


def soft(pred, label, timeout):
    try:
        case.until(pred, label, timeout)
        return True
    except (TimeoutError, RuntimeError) as error:
        report.setdefault('waits_not_met', []).append({'label': label, 'error': repr(error)})
        return False


class Turns:
    """The bridge's turns watch: the turn id the bridge runs, from its inbox (as rehand_bridge.py)."""

    def __init__(self, inbox):
        self.turn, self.lines = None, []
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.connect(inbox)
        self.sock.sendall(b'{"kind":"turns","id":"requeue-watch"}\n')
        threading.Thread(target=self.read, daemon=True).start()

    def read(self):
        buffer = b''
        while True:
            try:
                chunk = self.sock.recv(65536)
            except OSError:
                return
            if not chunk:
                return
            buffer += chunk
            while b'\n' in buffer:
                line, buffer = buffer.split(b'\n', 1)
                state = json.loads(line)
                self.lines.append(dict(state, mono=NOW()))
                self.turn = state.get('turn') if state.get('running') else None

    def close(self):
        self.sock.close()


def stop(turn_id, answers):
    with socket.socket(socket.AF_UNIX) as sock:
        sock.settimeout(60)
        sock.connect(case.inbox)
        sent = NOW()
        sock.sendall((json.dumps({'kind': 'stop', 'id': 'requeue-stop', 'turn': turn_id}) + '\n').encode())
        raw = b''
        while not raw.endswith(b'\n'):
            chunk = sock.recv(65536)
            if not chunk:
                break
            raw += chunk
    answers.append(dict(json.loads(raw) if raw else {'connection_closed': True}, sent=sent, mono=NOW()))


def deliver(name, text):
    delivery = case.deliver(text)
    report[name] = {'delivery': delivery, 'uuid': case.attempts[delivery]}
    event(name + ' delivered')
    return delivery, case.attempts[delivery]


def case_a(markers, watch):
    f_id, f = deliver('F', markers['F'] + ' the frame RH_SLOWHOOK')
    case.until(lambda: hook_running(markers['F']), "F's hook running", 20)
    case.until(lambda: watch.turn, 'a bridge turn running', 10)
    report['stop_turn'] = watch.turn
    answers = []
    event('Stop sent')
    threading.Thread(target=stop, args=(watch.turn, answers), daemon=True).start()
    case.until(lambda: answers, 'the Stop answer', 30)
    report['stop_answer'] = answers[0]
    soft(lambda: result_naming(f), 'a result naming F', 15)


def case_b_idle(markers, watch):
    f_id, f = deliver('F', markers['F'] + ' the frame RH_BLOCK')
    soft(lambda: answered(f_id), "F's answer", 30)


def case_b_fold(markers, watch):
    case.turn('E6_START_BG')
    time.sleep(2.4)
    a_id, a = deliver('A', 'E6_SLOW_' + markers['A'] + ' the bridge turn')
    case.until(lambda: user_writes(a), "A's line", 20)
    f_id, f = deliver('F', markers['F'] + ' the frame RH_BLOCK')
    soft(own_tool.is_set, "Claude Code's own turn at its tool", 30)
    soft(lambda: user_writes(f), "F's line written", 30)
    soft(lambda: answered(f_id), "F's answer", 40)


CASES = {'a': case_a, 'b-idle': case_b_idle, 'b-fold': case_b_fold}


def idle():
    state = case.control(op='state')
    return state.get('idle') and not state.get('active')


def run(name, markers, transcript):
    case.turn('E6_BASELINE')
    watch = Turns(case.inbox)
    try:
        event('case starts')
        CASES[name](markers, watch)
        f = report['F']['uuid']
        report['sign'] = rq.sign_a(native(), f) if name == 'a' else None
        if name != 'a':
            soft(lambda: rq.sign_b(transcript.rows(), f), 'the dropped_by_hook transcript row', 10)
            report['sign'] = rq.sign_b(transcript.rows(), f)
        event('case ends')
        soft(lambda: idle() and answered(report['F']['delivery']), "idle, F's line answered", 25)
        event('idle after the case')
        time.sleep(IDLE_WATCH)
        for later in ('N1', 'N2'):
            n_id, n = deliver(later, markers[later] + ' a later Send')
            soft(lambda: answered(n_id) and result_naming(n), later + ' runs and is answered', 40)
            soft(idle, 'idle after ' + later, 20)
        time.sleep(2)
    finally:
        report['turns'] = watch.lines
        watch.close()


def summarize(name, markers, transcript_rows):
    out = native()
    writes = stdin()
    reqs = requests(markers)
    calls = hooks()
    f = report['F']['uuid']
    zero = report['F']['zero'] = next((mono for mono, frame in writes if frame.get('uuid') == f), None) or case.deliveries[-1]['arrived']
    if report.get('sign') is None:
        report['sign'] = rq.sign_a(out, f) if name == 'a' else rq.sign_b(transcript_rows, f)
    sign = report['sign']
    ref = sign or rq.reference(name, out, f)
    report['sign_t'] = None if sign is None else round(sign['mono'] - zero, 3)
    report['ref_t'] = None if ref is None else round(ref['mono'] - zero, 3)
    others = {key: ((report.get(key) or {}).get('uuid'), markers[key]) for key in ('A', 'N1', 'N2')}
    driver = list(events) + [(row['mono'], row['event'] + ' ' + json.dumps(row.get('answer') or row.get('frame', {}).get('id') or '')[:200])
                             for row in e6.rows(case.d / 'events.jsonl') if row.get('event') in ('bridge_answer', 'delivery_arrived', 'own_turn_tool')]
    report['timeline'] = rq.timeline(zero, (f, markers['F']), out, writes, reqs, transcript_rows, calls, others, driver)
    report['verdict'] = rq.verdict(ref, sign is not None, f, markers['F'], out, reqs, transcript_rows, calls, writes)
    report['transcript_rows_naming_F'] = [{'t': round(r['mono'] - zero, 3), 'n': r['n'], 'line': rq.describe(r['line'])} for r in transcript_rows if rq.mentions(r['line'], f, markers['F'])]
    report['model_requests'] = [{'t': round(r['mono'] - zero, 3), 'path': r['path'], 'messages': r['messages'], 'markers_any': r['markers_any'], 'markers_last': r['markers_last'],
                                 'holds_F': 'F' in r['markers_any']} for r in reqs]
    journal = [r for path in sorted((case.d / 'config' / 'legion-bridge').glob('*.jsonl')) for r in e6.rows(path)]
    log = (case.d / 'bridge.stderr.log').read_text(errors='replace').splitlines()
    debug = [line for path in sorted(case.d.glob('claude.debug.*.log')) for line in path.read_text(errors='replace').splitlines()]
    for key in ('A', 'F', 'N1', 'N2'):
        item = report.get(key)
        if not item:
            continue
        item['writes_t'] = [round(mono - zero, 3) for mono in user_writes(item['uuid'])]
        item['answers'] = answered(item['delivery'])
        item['journal'] = [{k: r.get(k) for k in ('seq', 'kind', 'reason', 'evidence') if r.get(k) is not None} for r in journal if r.get('uuid') == item['uuid'] or r.get('id') == item['delivery']]
        item['bridge_log'] = [line[:400] for line in log if item['uuid'] in line or item['delivery'] in line]
        item['claude_debug'] = [line[:400] for line in debug if item['uuid'] in line]
    report['claude_debug_cuts'] = [line[:400] for line in debug if any(key in line for key in ('prompt check cut', 'requeueTaken', 'requeue_taken', 'put back', 'Skipping duplicate',
                                                                                             'dropped_by_hook', 'Hooks: UserPromptSubmit'))]
    report['bridge_log'] = log


def main():
    global case
    parser = argparse.ArgumentParser()
    parser.add_argument('--head', required=True)
    parser.add_argument('--version', required=True, choices=['2.1.310', '2.1.311'])
    parser.add_argument('--case', required=True, choices=list(CASES))
    parser.add_argument('--repeat', type=int, required=True)
    args = parser.parse_args()
    e6.HEAD = args.head
    e6.plugin = lambda: rq.plugin(e6.TOOLS / 'rq-plugin', e6.TOOLS / 'requeue_hook.py')
    name = 'bridge-%s-%s-r%d' % (args.case, args.version, args.repeat)
    markers = rq.marks()
    report.update(head=args.head, version=args.version, case=args.case, repeat=args.repeat, markers=markers)
    own_turn_runs_a_tool()
    transcript = None
    try:
        case = e6.Case(name, args.version, seconds=3, slow=1.0)
        transcript = rq.TranscriptWatch(case.d / 'config' / 'projects', case.d / 'transcript.timed.jsonl')
        run(args.case, markers, transcript)
        report['outcome'] = 'observed'
    except Exception:
        report['outcome'] = 'failed'
        report['error'] = traceback.format_exc()
    finally:
        if case:
            transcript.close()
            try:
                if report.get('F'):
                    summarize(args.case, markers, transcript.rows())
            except Exception:
                report['summary_error'] = traceback.format_exc()
            report.update(answers=case.answers, deliveries=case.deliveries, errors=case.errors)
            case.finish()
        root = pathlib.Path(os.environ['E6_ROOT'])
        root.mkdir(parents=True, exist_ok=True)
        (root / (name + '-report.json')).write_text(json.dumps(report, indent=2) + '\n')
        print(json.dumps({k: report.get(k) for k in ('version', 'case', 'repeat', 'outcome', 'error', 'waits_not_met', 'sign_t', 'summary_error')} | {'verdict': report.get('verdict')}), flush=True)
    raise SystemExit(0 if report.get('outcome') == 'observed' else 1)


if __name__ == '__main__':
    main()
