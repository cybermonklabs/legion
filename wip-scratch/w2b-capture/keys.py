"""Scratch: the step keys of each workflow at a commit and at the working tree; print the in-steps whose key differs."""
import importlib.util
import subprocess
import sys
from pathlib import Path

import yaml

ws = Path("/legion/workspaces/cybermonklabs/legion/infra-7846")
spec = importlib.util.spec_from_file_location("sl", ws / ".github/scripts/step-limits.py")
sl = importlib.util.module_from_spec(spec)
sys.modules["sl"] = sl
spec.loader.exec_module(sl)
commit = sys.argv[1]


def keys(text, rel):
    doc = yaml.load(text, Loader=sl.YAML_LOADER)
    out = {}
    for jid, job in (doc.get("jobs") or {}).items():
        counts = {}
        for i, st in enumerate(job.get("steps") or [], 1):
            ident = sl.step_identity(st)
            counts[ident] = counts.get(ident, 0) + 1
            out[f"{rel}::{jid}::{ident}::{counts[ident]}"] = (jid, i, sl.step_display_name(st))
    return out


records = sl.inventory_steps(ws)
in_keys = {r.key for r in records if r.disposition.startswith("in:")}
files = sorted({r.workflow for r in records})
for rel in files:
    head = keys((ws / rel).read_text(), rel)
    try:
        old_text = subprocess.run(["git", "-C", str(ws), "show", f"{commit}:{rel}"], capture_output=True, check=True, text=True).stdout
    except subprocess.CalledProcessError:
        print(f"NEW FILE {rel}")
        continue
    old = keys(old_text, rel)
    for k, (jid, i, name) in head.items():
        if k in in_keys and k not in old:
            cands = [ok for ok, (oj, oi, oname) in old.items() if oj == jid and ok not in head and (oname == name or oi == i)]
            print(f"{rel}#{jid} step {i} {name!r}\n  head {k}\n  old  {cands}")
