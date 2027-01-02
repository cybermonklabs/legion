import re, sys
log, name, out = sys.argv[1:]
on, kept = False, []
for l in open(log, errors="replace").read().replace("\r", "\n").replace("\x16", "").split("\n"):
    m = re.match(r"=== (?:NAME|CONT|RUN|PAUSE)\s+(\S+)", l)
    if m:
        on = m.group(1).split("/")[0] == name
        continue
    if l.startswith("--- ") or l.startswith("    --- "):
        on = name in l
    if on and "storetest:" not in l and ("level=INFO" not in l or " status=5" in l):
        kept.append(l[:1300])
open(out, "w").write(f"{len(kept)} lines\n" + "\n".join(kept[:40]))
