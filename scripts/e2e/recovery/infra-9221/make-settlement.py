import hashlib
from pathlib import Path

root = Path(__file__).resolve().parent
source = (root / "phase-owner-ready.sh").read_text()
if hashlib.sha256(source.encode()).hexdigest() != "e956471212d2d712baf3a0513c52ca4c981f6583532d964d43ac284f5300f2eb":
    raise SystemExit("the measured phase-owner command changed")


def replace_once(old, new):
    global source
    if source.count(old) != 1:
        raise SystemExit(f"expected one fixture anchor for {old!r}")
    source = source.replace(old, new, 1)


replace_once(
    'bridge.write_text(text[:start] + \'\\n\'.join(lines) + \'\\n\' + text[end:])',
    '''repaired = text[:start] + '\\n'.join(lines) + '\\n' + text[end:]
restart = '    r.restart()\\n    checkHeld("after-restart")'
new_restart = '    podClock := newWaveClock()\\n    r.o.podStartClock = podClock\\n' + restart
wait_edge = '    r.ready(implementer)\\n    t.Logf("A25 trace %s phase owner registered before architect wait", issue)'
settle_edge = """    beforeRegister := r.mark()
    r.ready(implementer)
    t.Logf("A25 trace %s phase owner registered before architect wait", issue)
    const podLoadEnd = "supervise: a role's session load in its issue pod ended"
    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {
        t.Fatal("pod start advanced before the phase owner's settlement timer")
    }
    if !podClock.fireNext() {
        t.Fatal("the phase owner's registration did not arm a pod settlement timer")
    }
    ended := r.linesAfter(beforeRegister, podLoadEnd)
    if len(ended) != 1 || ended[0]["claim"] != string(implementer) || ended[0]["pod"] != issue ||
        ended[0]["generation"] != float64(r.claim(implementer).Generation) || ended[0]["endedBy"] != "registration" {
        t.Fatalf("phase owner's load did not settle after registration: %+v", ended)
    }
    t.Logf("A25 trace %s phase owner pod load ended by registration", issue)"""
for before, after in ((restart, new_restart), (wait_edge, settle_edge)):
    if repaired.count(before) != 1:
        raise SystemExit("phase-owner repair anchor changed")
    repaired = repaired.replace(before, after, 1)
bridge.write_text(repaired)''',
)
replace_once(
    "'direct=1 relays=0 architect launches=1 repeated question=0'",
    "'phase owner pod load ended by registration' 'direct=1 relays=0 architect launches=1 repeated question=0'",
)
with (root / "phase-owner-settled.sh").open("x") as out:
    out.write(source)
print(hashlib.sha256(source.encode()).hexdigest())
