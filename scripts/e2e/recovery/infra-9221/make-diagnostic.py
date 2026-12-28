from pathlib import Path
import hashlib
import sys


source = Path(sys.argv[1]).read_text()
destination = Path(sys.argv[2])
if hashlib.sha256(source.encode()).hexdigest() != "445192cbbdfe6716cac5052efe6382571599efc39b34a30041ac614bd9cecf0e":
    raise SystemExit("unexpected source command; cb2a bytes required")

insertion = r'''python3 - <<'PYDIAGNOSTIC'
from pathlib import Path


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise SystemExit(f"diagnostic anchor must occur once: {old!r}")
    return text.replace(old, new, 1)


child = Path("packages/daemon/internal/answerloop/registered_architect_live_test.go")
child_text = replace_once(
    child.read_text(),
    '"-test.v","-test.run=^TestRegisteredPauseBridge$"',
    '"-test.v","-test.run=^TestRegisteredPauseBridge$","-test.timeout=80s"',
)
child.write_text(child_text)

bridge = Path("packages/daemon/internal/daemon/pause_held_role_message_test.go")
text = bridge.read_text()
start = text.index('    checkHeld("after-restart")\n') + len('    checkHeld("after-restart")\n')
end = text.index('    sent:=r.envoy.sentDirect()\n', start)
original = text[start:end]
steps = {
    "    r.resumeProject()": ("resume API", '    resumed := r.resumeProject()\n    t.Logf("A25 trace %s resume response=%+v", issue, resumed)'),
    "    r.awaitLaunch(worker,1)": ("await architect launch", "    r.awaitLaunch(worker,1)"),
    "    r.ready(worker)": ("mark architect ready", "    r.ready(worker)"),
    '    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}': ("read resumed session", '    if r.claim(worker).Session!=seed.Session {t.Fatal("resume replaced native session")}'),
    "    r.envoy.registered(worker,seed.Session)": ("register original recipient", "    r.envoy.registered(worker,seed.Session)"),
    "    r.makeDue(record.OutboxKindAgentMessage,issue)": ("make held row due", "    r.makeDue(record.OutboxKindAgentMessage,issue)"),
    '    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})': ("await held row removal", '    r.eventually("original decision completed after resume",func()bool{return r.count(rows,issue)==0})'),
    "    r.settled(worker)": ("await supervisor settlement", "    r.settled(worker)"),
}
if original.splitlines() != list(steps):
    raise SystemExit("the original post-restart calls changed")
lines = []
for old, (stage, call) in steps.items():
    lines.extend([
        f'    t.Logf("A25 trace %s begin {stage}", issue)',
        call,
        f'    t.Logf("A25 trace %s end {stage}", issue)',
    ])
    if old == "    r.resumeProject()":
        lines.append('    t.Logf("A25 trace %s before launch phase=%s state=%s architect launches=%d implementer launches=%d architect starts=%v implementer starts=%v", issue, r.recordOf(issue).Phase, r.claim(worker).State, len(r.rt.launchesOf(worker)), len(r.rt.launchesOf(r.token(issue,claim.RoleImplementer))), r.startRows(issue,claim.RoleArchitect), r.startRows(issue,claim.RoleImplementer))')
    if old == "    r.makeDue(record.OutboxKindAgentMessage,issue)":
        lines.append('    t.Logf("A25 trace %s outbox rows=%d lane attempts=%+v", issue, r.count(rows,issue), trace.passes(record.LaneKey{Issue:issue,Lane:record.LaneOf(record.OutboxKindAgentMessage)}))')
bridge.write_text(text[:start] + '\n'.join(lines) + '\n' + text[end:])
PYDIAGNOSTIC
'''

anchor = 'cp packages/daemon/internal/answerloop/registered_architect_live_test.go packages/daemon/internal/daemon/pause_held_role_message_test.go packages/daemon/internal/daemon/dispatch_broker_live_test.go "$report/"\n'
if source.count(anchor) != 1:
    raise SystemExit("expected exactly one archived-source copy boundary")
patched = source.replace(anchor, insertion + anchor, 1)
if destination.exists():
    raise SystemExit(f"refusing to replace {destination}")
destination.write_text(patched)
print(hashlib.sha256(patched.encode()).hexdigest(), destination)
