"""Record one tester result through dispatch result, passing every text by file, and return the
Checks line it prints. Kept on disk so a lost kernel can reload it."""
import os
import re
import subprocess
import tempfile

WS = "/legion/workspaces/cybermonklabs/legion/infra-4113"


def record(check, commit, surface, run, observed, negative, verdict="pass", issue="INFRA-4113", dry=False):
    d = tempfile.mkdtemp(dir="/legion/scratch/tmp", prefix="rec.")
    paths = {}
    for name, text in (("surface", surface), ("run", run), ("observed", observed), ("negative", negative)):
        paths[name] = os.path.join(d, name)
        with open(paths[name], "w") as f:
            f.write(text)
    cmd = ["dispatch", "result", "--issue", issue, "--check", check, "--verdict", verdict,
           "--commit", commit, "--surface-file", paths["surface"], "--run-file", paths["run"],
           "--observed-file", paths["observed"], "--negative-control-file", paths["negative"]]
    if dry:
        cmd.append("--dry-run")
    p = subprocess.run(cmd, cwd=WS, capture_output=True, text=True)
    for name in paths.values():
        os.remove(name)
    os.rmdir(d)
    m = re.search(r"(?m)^- Check .*$", p.stdout)
    return p.returncode, p.stdout, p.stderr, (m.group(0) if m else None)
