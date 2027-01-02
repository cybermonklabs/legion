"""Merges base, ours and theirs of a generated API file into argv[4]. A description is one line there, so the lines are cut at their sentences and clauses first. Exit 1 at a true conflict."""
import json, re, subprocess, sys, tempfile, os

CUT = "\x01\n"
def cut(path, out):
    with open(path, encoding="utf-8") as f:
        text = f.read()
    with open(out, "w", encoding="utf-8") as f:
        f.write(re.sub(r"(?<=[.;,:]) ", " " + CUT, text))
with tempfile.TemporaryDirectory() as d:
    parts = [os.path.join(d, n) for n in ("base", "ours", "theirs")]
    for source, part in zip(sys.argv[1:4], parts):
        cut(source, part)
    merged = subprocess.run(["git", "merge-file", "-p", parts[1], parts[0], parts[2]], capture_output=True, text=True)
if merged.returncode != 0:
    print("true conflict in", sys.argv[4], file=sys.stderr)
    sys.exit(1)
text = merged.stdout.replace(CUT, "")
json.loads(text)
with open(sys.argv[4], "w", encoding="utf-8") as f:
    f.write(text)
