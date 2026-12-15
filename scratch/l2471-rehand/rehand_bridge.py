#!/usr/bin/env python3
# LINUX-2471 scratch rows (not product code): the real `legion claude-bridge` built at b4efb051
# over real Claude Code, through the E6 harness (experiments.py, tap.py, the stand-in provider),
# for a Send F that a Stop cancels and that, the Stop having no result by its bound (not_taken),
# the bridge gives back and hands over again under F's first uuid (stop.go withdrawCancelled ->
# giveBack -> sendNext). The row shows whether Claude Code runs that second handover.
#
# A runs as the bridge's turn while a background task of Claude Code's finishes. F, delivered while
# A runs, waits for A's step (the bridge hands a queued Send over only at a step's result); once A
# ends, Claude Code starts the turn of its own finished task, whose model call the stand-in holds,
# and the bridge hands F over as the next step, so F waits behind that turn. G waits in the
# bridge's queue. tap.py holds the Stop's interrupt for HOLD_INTERRUPT seconds, past the 3 s
# bound, so the Stop answers not_taken; the interrupt then reaches Claude Code and aborts its turn.
#   false-after-bound: tap.py also holds F's line until the Stop's cancel of F has gone to Claude
#     Code, which answers the cancel false (the line not yet read), queues F behind its own turn
#     and drops F at its dispatch.
#   true-after-bound: F's line goes through; Claude Code queues F and answers the cancel true.
import argparse
import collections
import io
import json
import os
import pathlib
import socket
import threading
import time
import traceback

import experiments as e6

HOLD_INTERRUPT = 4.5
HOLD_BACKGROUND = 30.0
case = None
report = {}
background_held = threading.Event()


def text(row):
    content = row.get('message', {}).get('content', [])
    if isinstance(content, str):
        return content
    return '\n'.join(block.get('text', '') for block in content if block.get('type') == 'text')


def hold_background_turn():
    """The stand-in holds the first model request whose last message holds a task notification,
    the turn Claude Code runs for its finished background task, for HOLD_BACKGROUND seconds, and
    no later one, so a turn that carries that notification along is not held."""
    original = e6.Provider.do_POST

    def do_post(self):
        raw = self.rfile.read(int(self.headers.get('content-length', 0)))
        try:
            messages = json.loads(raw or b'{}').get('messages', [])
        except ValueError:
            messages = []
        if 'count_tokens' not in self.path and messages and 'task-notification' in json.dumps(messages[-1].get('content', '')) and not background_held.is_set():
            background_held.set()
            e6.append(self.server.case.d / 'events.jsonl', {'event': 'background_request_held', 'seconds': HOLD_BACKGROUND})
            time.sleep(HOLD_BACKGROUND)
        connection, self.rfile = self.rfile, io.BytesIO(raw)
        try:
            original(self)
        finally:
            self.rfile = connection

    e6.Provider.do_POST = do_post


def timed_native():
    out = []
    for row in e6.rows(case.d / 'owned-stdout.jsonl'):
        try:
            out.append((row['mono'], json.loads(row['native_line'])))
        except (KeyError, ValueError):
            pass
    return out


def states(uuid):
    return [row.get('state') for row in case.native() if row.get('type') == 'command_lifecycle' and row.get('command_uuid') == uuid]


def answered(delivery):
    return [row for row in case.answers if row.get('id') == delivery]


def writes():
    """Every frame tap.py wrote to Claude Code, and its holds, with tap.py's clock."""
    return [row for row in e6.rows(case.d / 'controls.jsonl') if row.get('event') in ('write', 'held_user', 'released_user', 'held_interrupt')]


def user_writes(uuid):
    return [row for row in writes() if row.get('event') == 'write' and row.get('frame', {}).get('type') == 'user' and row['frame'].get('uuid') == uuid]


def requests_naming(marker):
    return [row['mono'] for row in e6.rows(case.d / 'requests.jsonl')
            if row.get('body', {}).get('messages') and marker in json.dumps(row['body']['messages'][-1].get('content', ''))]


def soft(pred, label, timeout):
    try:
        case.until(pred, label, timeout)
        return True
    except (TimeoutError, RuntimeError) as error:
        report.setdefault('waits_not_met', []).append({'label': label, 'error': repr(error)})
        return False


class Turns:
    """The bridge's turns watch: the turn id the bridge runs, from its inbox."""

    def __init__(self, inbox):
        self.turn, self.lines = None, []
        self.sock = socket.socket(socket.AF_UNIX)
        self.sock.connect(inbox)
        self.sock.sendall(b'{"kind":"turns","id":"rehand-watch"}\n')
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
                self.lines.append(dict(state, mono=time.monotonic()))
                self.turn = state.get('turn') if state.get('running') else None

    def close(self):
        self.sock.close()


def stop(turn_id, answers):
    with socket.socket(socket.AF_UNIX) as sock:
        sock.settimeout(60)
        sock.connect(case.inbox)
        sent = time.monotonic()
        sock.sendall((json.dumps({'kind': 'stop', 'id': 'rehand-stop', 'turn': turn_id}) + '\n').encode())
        raw = b''
        while not raw.endswith(b'\n'):
            chunk = sock.recv(65536)
            if not chunk:
                break
            raw += chunk
    answers.append(dict(json.loads(raw) if raw else {'connection_closed': True}, sent=sent, mono=time.monotonic()))


def own_turn_after(uuid):
    """Whether Claude Code started a turn of its own (an init naming no input) after the result of
    the input uuid."""
    native = case.native()
    ends = [i for i, row in enumerate(native) if row.get('type') == 'result' and uuid in (row.get('user_message_uuids') or [])]
    return bool(ends) and any(row.get('type') == 'system' and row.get('subtype') == 'init' and not row.get('user_message_uuids') for row in native[ends[0] + 1:])


def run(cancel_false):
    case.turn('E6_BASELINE')
    case.turn('E6_START_BG')
    watch = Turns(case.inbox)
    try:
        time.sleep(2.4)
        a_id = case.deliver('E6_SLOW_RH_A the bridge turn')
        a = case.attempts[a_id]
        report['A'] = {'delivery': a_id, 'uuid': a}
        case.until(lambda: user_writes(a), "A's line", 20)
        if cancel_false:
            assert case.control(op='hold_next_user').get('outcome') == 'armed'
        assert case.control(op='hold_interrupt', seconds=HOLD_INTERRUPT).get('outcome') == 'armed'
        f_id = case.deliver('RH_F the frame the stop cancels')
        f = case.attempts[f_id]
        report['F'] = {'delivery': f_id, 'uuid': f}
        if cancel_false:
            case.until(lambda: any(r.get('event') == 'held_user' for r in writes()), "tap.py holding F's line", 30)
        else:
            case.until(lambda: 'queued' in states(f), 'F queued', 30)
        case.until(lambda: background_held.is_set() and own_turn_after(a) and watch.turn, "Claude Code's own turn held at the stand-in", 30)
        g_id = case.deliver('RH_G a later Send')
        report['G'] = {'delivery': g_id, 'uuid': case.attempts[g_id]}
        time.sleep(0.5)
        turn_id = watch.turn
        report['stop_turn'] = turn_id
        assert turn_id, 'no bridge turn was running at the Stop'
        report['F']['states_at_stop'] = states(f)
        answers = []
        threading.Thread(target=stop, args=(turn_id, answers), daemon=True).start()
        case.until(lambda: answers, 'the Stop answer', 30)
        report['stop_answer'] = answers[0]
        soft(lambda: len(user_writes(f)) >= 2, "F's second handover", 30)
        time.sleep(20)
        n_id = case.deliver('RH_N after the stop')
        report['N'] = {'delivery': n_id, 'uuid': case.attempts[n_id]}
        soft(lambda: answered(n_id) and any(row.get('type') == 'result' and case.attempts[n_id] in (row.get('user_message_uuids') or []) for row in case.native()),
             'N runs and is answered', 60)
        time.sleep(1)
        report['turns'] = watch.lines
    finally:
        watch.close()


def summarize():
    native = timed_native()
    press = report.get('stop_answer', {}).get('sent')
    rel = (lambda t: None if t is None or press is None else round(t - press, 3))

    def story(uuid):
        out = []
        for mono, row in native:
            kind = row.get('type')
            if kind == 'command_lifecycle' and row.get('command_uuid') == uuid:
                out.append({'t': rel(mono), 'line': 'command_lifecycle ' + row.get('state')})
            elif kind == 'system' and row.get('subtype') == 'init' and uuid in (row.get('user_message_uuids') or []):
                out.append({'t': rel(mono), 'line': 'init naming it'})
            elif kind == 'user' and row.get('uuid') == uuid:
                out.append({'t': rel(mono), 'line': 'echo isReplay=%s' % row.get('isReplay')})
            elif kind == 'result' and uuid in (row.get('user_message_uuids') or []):
                out.append({'t': rel(mono), 'line': 'result %s %s num_turns=%s names=%s' % (row.get('subtype'), row.get('terminal_reason'), row.get('num_turns'), row.get('user_message_uuids'))})
        return out

    transcript = []
    for path in sorted((case.d / 'config' / 'projects').rglob('*.jsonl')):
        for row in e6.rows(path):
            if row.get('type') == 'user' and row.get('uuid'):
                transcript.append({'uuid': row['uuid'], 'text': text(row)[:80]})
    journal = [r for path in sorted((case.d / 'config' / 'legion-bridge').glob('*.jsonl')) for r in e6.rows(path)]
    log = (case.d / 'bridge.stderr.log').read_text(errors='replace').splitlines()
    debug = []
    for path in sorted(case.d.glob('claude.debug.*.log')):
        debug.extend(path.read_text(errors='replace').splitlines())
    answers = {row['id']: row for row in case.answers}
    out = {'stop': {'pressed_to_answer_s': rel(report.get('stop_answer', {}).get('mono')), 'answer': report.get('stop_answer')}}
    for name, marker in (('A', 'RH_A'), ('F', 'RH_F'), ('G', 'RH_G'), ('N', 'RH_N')):
        item = report.get(name)
        if not item:
            continue
        uuid = item['uuid']
        out[name] = {'uuid': uuid, 'delivery': item['delivery'],
                     'writes_t': [rel(r['mono']) for r in user_writes(uuid)],
                     'story': story(uuid),
                     'answer': answers.get(item['delivery']),
                     'answer_count': sum(1 for row in case.answers if row.get('id') == item['delivery']),
                     'stand_in_requests_t': [rel(t) for t in requests_naming(marker)],
                     'transcript_rows': sum(1 for r in transcript if r['uuid'] == uuid),
                     'journal': [{k: r.get(k) for k in ('seq', 'kind', 'reason') if r.get(k) is not None} for r in journal if r.get('uuid') == uuid],
                     'bridge_log': [line for line in log if uuid in line or item['delivery'] in line],
                     'claude_debug': [line for line in debug if uuid in line]}
    out['tap'] = [{'t': rel(r['mono']), 'event': r['event'], 'source': r.get('source'),
                   'frame': {k: r.get('frame', {}).get(k) for k in ('type', 'uuid')} | {'request': r.get('frame', {}).get('request')}} for r in writes()
                  if r['event'] != 'write' or r.get('frame', {}).get('type') == 'control_request' or r.get('frame', {}).get('uuid') in {report.get(n, {}).get('uuid') for n in 'AFGN'}]
    out['background_request_held_t'] = [rel(r['mono']) for r in e6.rows(case.d / 'events.jsonl') if r.get('event') == 'background_request_held']
    out['own_turn_rows'] = [{'t': rel(mono), 'type': row.get('type'), 'subtype': row.get('subtype'), 'terminal_reason': row.get('terminal_reason'), 'origin': row.get('origin')}
                            for mono, row in native if row.get('type') in ('system', 'result') and row.get('subtype') in ('init', 'success', 'error_during_execution') and not row.get('user_message_uuids')]
    out['control_responses'] = [{'t': rel(mono), 'response': row.get('response')} for mono, row in native if row.get('type') == 'control_response']
    out['results'] = [{'t': rel(mono), 'subtype': row.get('subtype'), 'terminal_reason': row.get('terminal_reason'), 'names': row.get('user_message_uuids')}
                      for mono, row in native if row.get('type') == 'result']
    out['inits'] = [{'t': rel(mono), 'names': row.get('user_message_uuids')} for mono, row in native if row.get('type') == 'system' and row.get('subtype') == 'init']
    out['bridge_log_after_press'] = log
    report['summary'] = out
    report['answer_counts'] = dict(collections.Counter(row.get('id') for row in case.answers))


def main():
    global case
    parser = argparse.ArgumentParser()
    parser.add_argument('--head', required=True)
    parser.add_argument('--version', required=True, choices=['2.1.310', '2.1.311'])
    parser.add_argument('--row', required=True, choices=['false-after-bound', 'true-after-bound'])
    args = parser.parse_args()
    e6.HEAD = args.head
    name = 'bridge-' + args.row + '-' + args.version
    report.update(head=args.head, version=args.version, row=args.row)
    hold_background_turn()
    try:
        case = e6.Case(name, args.version, seconds=3, slow=1.0)
        run(args.row == 'false-after-bound')
        report['outcome'] = 'observed'
    except Exception:
        report['outcome'] = 'failed'
        report['error'] = traceback.format_exc()
    finally:
        if case:
            try:
                summarize()
            except Exception:
                report['summary_error'] = traceback.format_exc()
            report.update(answers=case.answers, deliveries=case.deliveries, errors=case.errors)
            case.finish()
        root = pathlib.Path(os.environ['E6_ROOT'])
        root.mkdir(parents=True, exist_ok=True)
        (root / (name + '-report.json')).write_text(json.dumps(report, indent=2) + '\n')
        print(json.dumps({k: report.get(k) for k in ('version', 'row', 'outcome', 'error', 'waits_not_met')}), flush=True)
    raise SystemExit(0 if report.get('outcome') == 'observed' else 1)


if __name__ == '__main__':
    main()
