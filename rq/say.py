import re, sys
# say.py <log> <test>…: everything that each named test and its cases printed, but for server logs
L = [l.lstrip("\x16") for l in open(sys.argv[1], errors="replace").read().split("\n")]
for n in sys.argv[2:]:
    print("#####", n); cur = None; k = 0
    for l in L:
        m = re.match(r"=== (?:RUN|CONT|NAME|PAUSE)\s+(\S+)", l)
        if m: cur = m.group(1); continue
        m = re.match(r"\s*--- (\w+): (\S+)", l)
        if m:
            cur = m.group(2)
            if cur.startswith(n) and m.group(1) == "FAIL": print("  ", l.strip()[:160])
            continue
        if cur and cur.startswith(n) and l.strip() and not re.search(r"^\d{4}/\d\d/\d\d|level=|cloned from", l):
            k += 1
            if k <= 45: print("      ", l.rstrip()[:700])
