import hashlib
from pathlib import Path

root = Path(__file__).resolve().parent
source = (root / "phase-owner-settled.sh").read_text()
if hashlib.sha256(source.encode()).hexdigest() != "870f36308ef10f8aa5309417dc70400f4f152bfa0c303c4238499582d3dac722":
    raise SystemExit("the preserved settlement fixture changed")

injector = r'''gate_wait = """    const architectGateWait = "supervise: the launch waits for its issue pod's start while another role of the pod starts or loads its session"
    r.eventually("the original architect is parked at its pod start gate", func() bool {
        for _, wake := range r.state().WakesWaiting {
            if wake.Claim == worker {
                r.clock.advanceTo(wake.DueAt)
            }
        }
        if len(r.rt.launchesOf(worker)) != 0 {
            t.Fatal("the architect started while the phase owner's settlement was held")
        }
        return slices.ContainsFunc(r.linesAfter(beforeResume, architectGateWait), func(line map[string]any) bool {
            return line["claim"] == string(worker) && line["pod"] == issue && line["generation"] == float64(architectGeneration)
        })
    })
    t.Logf("A25 trace %s architect generation %d waiting before pod clock advance", issue, architectGeneration)
"""
start_witness = """    const architectPodStart = "supervise: started a role's process in its issue pod"
    r.eventually("the architect started after its phase owner's registered load ended", func() bool {
        return slices.ContainsFunc(r.linesAfter(beforeRegister, architectPodStart), func(line map[string]any) bool {
            return line["claim"] == string(worker) && line["pod"] == issue && line["generation"] == float64(architectGeneration) &&
                line["waitedFor"] == string(implementer) && line["waitEndedBy"] == "load end"
        })
    })
    t.Logf("A25 trace %s architect pod start followed phase owner load end", issue)"""
for anchor, replacement in (
    ('    resumed := r.resumeProject()', '    beforeResume := r.mark()\n    architectGeneration := r.claim(worker).Generation + 1\n    resumed := r.resumeProject()'),
    ('    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {', gate_wait + '    if len(r.rt.launchesOf(worker)) != 0 || len(r.linesAfter(beforeRegister, podLoadEnd)) != 0 {'),
    ('    r.awaitLaunch(worker,1)', '    r.awaitLaunch(worker,1)\n' + start_witness),
):
    if repaired.count(anchor) != 1:
        raise SystemExit("gate observation anchor changed")
    repaired = repaired.replace(anchor, replacement, 1)
'''
anchor = "bridge.write_text(repaired)\n"
if source.count(anchor) != 1:
    raise SystemExit("missing unique fixture injector final write")
source = source.replace(anchor, injector + anchor, 1)

per_store = r'''python3 - "$report/positive.log" <<'PYSTORE'
from pathlib import Path
import re
import sys

log = Path(sys.argv[1]).read_text()
parts = re.split(r"^=== RUN   TestStoppedArchitectAtTheBroker/(files|postgres)\s*$", log, flags=re.M)
if len(parts) != 5 or parts[1::2] != ["files", "postgres"]:
    raise SystemExit("missing or duplicated Files or PostgreSQL subtest")
checks = (
    "waiting before pod clock advance",
    "phase owner pod load ended by registration",
    "architect pod start followed phase owner load end",
    "--- PASS: TestRegisteredPauseBridge (",
    "--- PASS: TestRegisteredPausedArchitectProcess (",
    "A03 valid 241-second stored control rejected by timestamp",
    "direct=1 relays=0 architect launches=1 repeated question=0",
    "worker starts=0 all descendants exited",
)
for backend, case in zip(parts[1::2], parts[2::2]):
    for check in (*checks, f"PASS: TestStoppedArchitectAtTheBroker/{backend}", f"{backend}: foreign registrar refused, native session"):
        count = case.count(check)
        if count != 1:
            raise SystemExit(f"{backend}: {check!r} count = {count}, expected 1")
    if len(re.findall(r"A25 trace \S+ (?:begin|end) ", case)) != 16:
        raise SystemExit(f"{backend}: eight complete bridge stages required")
PYSTORE
'''
anchor = 'exit "$status"\n'
if source.count(anchor) != 1:
    raise SystemExit("missing unique fixture exit")
source = source.replace(anchor, per_store + anchor, 1)
with (root / "phase-owner-observed.sh").open("x") as out:
    out.write(source)
print(hashlib.sha256(source.encode()).hexdigest())
