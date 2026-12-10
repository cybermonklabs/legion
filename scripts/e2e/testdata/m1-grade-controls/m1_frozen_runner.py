"""Verbatim segments of the frozen step runner, the module the frozen M1 producer calls m2, and
the one function of its support module that a step reads, for the hosted-runner diagnostic of the
grade controls.

Generated, never edited by hand. Each "# ---- frozen:" line opens one segment: the exact text of
one statement, class or function of the frozen module. frozen-provenance.json beside this file
names each segment's lines here, its lines there and its SHA-256, and m1_grade_controls.py holds
this file and every segment to those before it imports it. The text outside the segments is this
file's own: the imports the segments read, the directories the adapter sets before any step, and
the support namespace.
"""
import datetime
import hashlib
import json
import os
import re
import signal
import subprocess
import time
import types
from pathlib import Path

# Set by the adapter before any step, as the frozen producer's make_root sets them on this module.
ROOT = INPUTS = BIN = OUT = RAW = OV = None


# ---- frozen: function utc (support_module lines 183-184, sha256 b2ec73e37ebecba5f9dacb2de3a299174db65bc75126b47b0287da977ae2f250)
def utc():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


# The frozen step runner reads one name of its support module: utc.
support = types.SimpleNamespace(utc=utc)


# ---- frozen: assign PKG (step_runner lines 93-93, sha256 7b6d7ade26c54f7da0ab40ef0ae48aea23ab953bfc9531433417f2a8db958c1a)
PKG = 'github.com/sjawhar/legion/daemon/internal/daemon'


# ---- frozen: assign UPLOAD_RESERVE (step_runner lines 113-113, sha256 9ce01cf6cd81db951f32eaf43d9778b0f2393763ef4655a538716c064996116d)
UPLOAD_RESERVE = 600


# ---- frozen: assign PASS/FAIL/EXPECTED/CONTRARY/UNKNOWN/NOT_RUN (step_runner lines 115-115, sha256 10a772b7ef8a0e910e68df2a7b1c426fd953bfd4c5fe79854d3dbfb3b2718abf)
PASS, FAIL, EXPECTED, CONTRARY, UNKNOWN, NOT_RUN = 'PASS', 'FAIL', 'EXPECTED', 'CONTRARY', 'UNKNOWN', 'NOT-RUN'


# ---- frozen: assign T0 (step_runner lines 409-409, sha256 989867a15634dd4621dc48535e7abd20a079bd59cd331c37f12af4f296ffc135)
T0 = time.monotonic()


# ---- frozen: assign BUDGET (step_runner lines 410-410, sha256 6cb61299c5d5810807b8cd7370fcb6a113ae530d615a13f46dd5467cf8ff8903)
BUDGET = 12600.0


# ---- frozen: assign ENV (step_runner lines 411-411, sha256 2cb9f5165835e9c74e3ed6b2743e37db7763838d59b5cb65a1f0e707cc9136eb)
ENV = {}


# ---- frozen: assign record (step_runner lines 413-413, sha256 bcc02f4c9f1fbde068a4961e6dfe13bc5f0558f1347a620ae273c3a77d5b73f5)
record = {}


# ---- frozen: class Blocked (step_runner lines 416-417, sha256 c6b487f1fd7e99951e843f85c0dfa49f2199e0957b2a942794e053066f182889)
class Blocked(Exception):
    """A step a phase depends on did not hold, or the budget is spent."""


# ---- frozen: function left (step_runner lines 428-429, sha256 16c83e2a4dd00e862fcddd13be6c20f281a57ea832cd22789d1dd7df4dfd6797)
def left():
    return BUDGET - (time.monotonic() - T0) - UPLOAD_RESERVE


# ---- frozen: function sha_file (step_runner lines 432-434, sha256 288e422d0f75a43d60812761bc7131dc9c0c6a31d3e2919b3e1aba0b15fd2059)
def sha_file(path):
    with open(path, 'rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


# ---- frozen: function parse_time (step_runner lines 441-446, sha256 0bc6e83f23a3b537ce5621eed94d0055c6bbfc4f22e9bd9b05e73f7c610793be)
def parse_time(text):
    m = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?Z', text or '')
    if not m:
        return None
    whole = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc)
    return whole.timestamp() + float('0.' + (m.group(2) or '0'))


# ---- frozen: function session_members (step_runner lines 451-470, sha256 1a0be32bbffb719f317dd70c78b4bc23c2f7de08b2b97e9b70b63e47097be804)
def session_members(sid):
    members = []
    for entry in os.listdir('/proc'):
        if not entry.isdigit():
            continue
        try:
            stat = Path('/proc', entry, 'stat').read_text()
        except OSError:
            continue
        fields = stat[stat.rfind(')') + 2:].split()
        if len(fields) < 4 or fields[0] in ('Z', 'X'):
            continue
        if int(fields[2]) != sid and int(fields[3]) != sid:
            continue
        try:
            cmdline = Path('/proc', entry, 'cmdline').read_bytes().replace(b'\0', b' ').decode('utf-8', 'replace')
        except OSError:
            cmdline = ''
        members.append({'pid': int(entry), 'state': fields[0], 'cmdline': cmdline.strip()[:500]})
    return members


# ---- frozen: function kill_members (step_runner lines 473-478, sha256 9c9e10a98a0425a18186763bbc63aa994fe49d9db3e2ef3de9dc5ceebaacf37b)
def kill_members(sid):
    for member in session_members(sid):
        try:
            os.kill(member['pid'], signal.SIGKILL)
        except OSError:
            pass


# ---- frozen: function settle (step_runner lines 481-493, sha256 f9dee255ddf485d552b79c3b64510703ecd17027cf0894192877e49f889d7a5b)
def settle(sid, grace=15.0):
    """Waits grace for the step's session to empty; names and kills what is left."""
    end = time.monotonic() + grace
    while time.monotonic() < end:
        if not session_members(sid):
            return []
        time.sleep(0.5)
    lost = session_members(sid)
    kill_members(sid)
    end = time.monotonic() + 5
    while time.monotonic() < end and session_members(sid):
        time.sleep(0.2)
    return lost


# ---- frozen: function run_step (step_runner lines 496-549, sha256 1f96eeba05528369126a2a7fbb66a6f52019115a2307ef3f3623af5c6828a81f)
def run_step(name, argv, cwd, extra=None, cap=3600, stdin=None, kind='setup', daemonizes=False):
    budget = left()
    if budget <= 0:
        raise Blocked(f'{name}: the run budget (RUN_BUDGET_SECONDS) is spent')
    cap = int(max(1, min(cap, budget)))
    extra = {k: str(v) for k, v in (extra or {}).items()}
    env = dict(ENV, **extra)
    argv = [str(a) for a in argv]
    rd = RAW / name
    rd.mkdir(parents=True)
    rec = {'name': name, 'kind': kind, 'argv': argv, 'cwd': str(cwd), 'env_extra': extra, 'cap_seconds': cap,
           'stdin': str(stdin) if stdin else None, 'started_at': support.utc(),
           'exit': None, 'timed_out': False, 'error': None, 'lost_children': []}
    record['steps'].append(rec)
    print(f'STEP {name} start: {" ".join(argv)} (cwd {cwd})', flush=True)
    t0 = time.monotonic()
    proc = None
    try:
        with (rd / 'stdout.log').open('wb') as out, (rd / 'stderr.log').open('wb') as err, \
                open(stdin if stdin else os.devnull, 'rb') as source:
            try:
                proc = subprocess.Popen(argv, cwd=str(cwd), env=env, stdin=source, stdout=out, stderr=err,
                                        start_new_session=True)
            except OSError as error:
                rec['error'] = f'{type(error).__name__}: {error}'
            if proc is not None:
                try:
                    rec['exit'] = proc.wait(timeout=cap)
                except subprocess.TimeoutExpired:
                    rec['timed_out'] = True
                    kill_members(proc.pid)
                    rec['exit'] = proc.wait()
    finally:
        if proc is not None and proc.returncode is None:
            kill_members(proc.pid)
            try:
                proc.wait(timeout=30)
            except subprocess.TimeoutExpired:
                pass
        rec['seconds'] = round(time.monotonic() - t0, 3)
        rec['finished_at'] = support.utc()
        if daemonizes:
            rec['session_check'] = 'not made: the step starts a daemon that outlives it by design'
        elif proc is not None:
            rec['lost_children'] = settle(proc.pid)
        for stream in ('stdout', 'stderr'):
            path = rd / f'{stream}.log'
            if path.exists():
                rec[f'{stream}_bytes'] = path.stat().st_size
                rec[f'{stream}_sha256'] = sha_file(path)
        (rd / 'record.json').write_text(json.dumps(rec, indent=2) + '\n')
        print(f'STEP {name} exit={rec["exit"]} timed_out={rec["timed_out"]} {rec["seconds"]}s '
              f'lost={len(rec["lost_children"])}', flush=True)
    return rec


# ---- frozen: function ok (step_runner lines 552-553, sha256 d63fa446709d40246d5f8bd0a585174ff55701f2d0cae6a2fb5c96a1513527b3)
def ok(rec):
    return rec['exit'] == 0 and not rec['timed_out'] and not rec['error'] and not rec['lost_children']


# ---- frozen: function stdout_text (step_runner lines 562-564, sha256 88f83971bb3b6129564559bec89827594c4329fef32fa21eb3a0826fb9efa2a2)
def stdout_text(rec):
    path = RAW / rec['name'] / 'stdout.log'
    return path.read_bytes().decode('utf-8', 'replace') if path.exists() else ''


# ---- frozen: function raw_text (step_runner lines 567-569, sha256 a55dab7abafcfab030702291a802238d03d0a6f30e51a85c47dcb5a2656760f2)
def raw_text(rec):
    path = RAW / rec['name'] / 'stderr.log'
    return stdout_text(rec) + '\n' + (path.read_bytes().decode('utf-8', 'replace') if path.exists() else '')


# ---- frozen: function go_events (step_runner lines 572-580, sha256 76eb6e40ae8804ffb8d154963abb3d0e417ff74ceff5d0316954e2ac255e8c70)
def go_events(rec):
    events = []
    for line in stdout_text(rec).splitlines():
        if line.startswith('{'):
            try:
                events.append(json.loads(line))
            except ValueError:
                pass
    return events


# ---- frozen: function go_text (step_runner lines 583-585, sha256 cc6d09d526164b375547093dae354daa704efc796431e067ef82303fc99a904d)
def go_text(rec):
    """What the test binary printed, decoded from test2json's events, then the raw streams."""
    return ''.join(e.get('Output', '') for e in go_events(rec)) + '\n' + raw_text(rec)


# ---- frozen: function go_timing (step_runner lines 588-606, sha256 02e3dc5b2f9e579d975b619fbc2fd20ea7cf306bdaf80db4d3a4170077ee8eac)
def go_timing(rec, test=None):
    """The run's own interval, read from test2json's event times: no compile is inside it."""
    events = go_events(rec)
    stamped = [(parse_time(e.get('Time')), e.get('Time')) for e in events]
    stamped = [s for s in stamped if s[0] is not None]
    timing = {'events': len(events), 'wall_seconds': rec.get('seconds')}
    if stamped:
        first, last = min(stamped), max(stamped)
        timing.update(first_event=first[1], last_event=last[1], interval_seconds=round(last[0] - first[0], 3))
    final = [e for e in events if e.get('Action') in ('pass', 'fail', 'skip') and not e.get('Test')]
    if final:
        timing['binary_action'] = final[-1]['Action']
        timing['binary_elapsed_seconds'] = final[-1].get('Elapsed')
    if test:
        own = [e for e in events if e.get('Test') == test and e.get('Action') in ('pass', 'fail', 'skip')]
        if own:
            timing['test_action'] = own[-1]['Action']
            timing['test_elapsed_seconds'] = own[-1].get('Elapsed')
    return timing


# ---- frozen: function exit_judgement (step_runner lines 627-641, sha256 6babe3fab175df71f1413166fc94d81a72f4253e8adc9e68cc777ea879367e3c)
def exit_judgement(rec):
    reasons = []
    if rec['error']:
        reasons.append(rec['error'])
    if rec['timed_out']:
        reasons.append(f'ran past its cap of {rec["cap_seconds"]}s')
    if rec['lost_children']:
        reasons.append(f'{len(rec["lost_children"])} child processes outlived it')
    if rec['exit'] is None or rec['exit'] < 0:
        reasons.append(f'ended with status {rec["exit"]}, by a signal or not at all')
    if reasons:
        return UNKNOWN, reasons
    if rec['exit'] == 0:
        return PASS, []
    return FAIL, [f'exit {rec["exit"]}; see raw/{rec["name"]}/']


# ---- frozen: function test2json_argv (step_runner lines 924-926, sha256 233c0fb859e43b3ddabf043400071b166b6362a118e8d766dddfe95fe6589b07)
def test2json_argv(binary, test, timeout):
    return ['go', 'tool', 'test2json', '-t', '-p', PKG, binary, '-test.v=test2json', '-test.paniconexit0',
            '-test.count=1', f'-test.timeout={timeout}', f'-test.run=^{test}$']


# ---- frozen: function named_judgement (step_runner lines 934-953, sha256 31505e4986ac0b8f9c8794fb26455575a03cbff0324acfd12ea5055321ffa5d1)
def named_judgement(test, rec):
    verdict, reasons = exit_judgement(rec)
    if verdict == UNKNOWN:
        return UNKNOWN, reasons
    text = go_text(rec)
    problems = []
    if f'=== RUN   {test}' not in text:
        problems.append('no === RUN line of the test')
    for marker in ('--- SKIP', '[build failed]', '[setup failed]', 'testing: warning: no tests to run'):
        if marker in text:
            problems.append(f'printed {marker!r}')
    if rec['exit'] == 0:
        if f'--- PASS: {test} (' not in text:
            problems.append('no --- PASS line of its own')
        if '--- FAIL' in text:
            problems.append('a --- FAIL line in a run that exited 0')
        return (PASS, []) if not problems else (UNKNOWN, problems)
    if f'--- FAIL: {test} (' in text and not problems:
        return FAIL, [f'exit {rec["exit"]}: --- FAIL: {test}; see raw/{rec["name"]}/']
    return UNKNOWN, problems + [f'exit {rec["exit"]} with no --- FAIL line of its own']
