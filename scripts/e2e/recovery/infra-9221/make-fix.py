from pathlib import Path
import hashlib

root = Path(__file__).resolve().parent
source = (root / "diagnostic.sh").read_text()
expected = "237658911ff3307964579839a3b4d3ffe1d586195dc2ad8a65edb64e3143cf8d"
if hashlib.sha256(source.encode()).hexdigest() != expected:
    raise SystemExit("the measured failing command changed")
old = '''    "    r.awaitLaunch(worker,1)": ("await architect launch", "    r.awaitLaunch(worker,1)"),
'''
new = r'''    "    r.awaitLaunch(worker,1)": ("await architect launch", '    implementer := r.token(issue, claim.RoleImplementer)\n    r.awaitLaunch(implementer, 1)\n    r.ready(implementer)\n    t.Logf("A25 trace %s phase owner registered before architect wait", issue)\n    r.awaitLaunch(worker,1)'),
'''
if source.count(old) != 1:
    raise SystemExit("the original launch boundary is missing or ambiguous")
repair = source.replace(old, new, 1)
with (root / "phase-owner-ready.sh").open("x") as f:
    f.write(repair)
print(hashlib.sha256(repair.encode()).hexdigest())
