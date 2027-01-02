import json, random, sys
r = random.Random(int(sys.argv[2])); n = int(sys.argv[3])
A = [" ", " ", "  ", "\t", "\n", "\n", "\\", "\\\n", "  \n", "&#32;", "&#9;", "&#10;", "&amp;", "&", "\f", "\v", "\u00a0", "\u2003", "\u0085", "https://a.co", "www.a.co", "a@b.co", "dispatch://INFRA-1", ":", ".", ",", "_", "*", "~", "a", "b", "\\*", "\\_", "é", "🎉", "`", "!", "\u200b", "\r", "&nbsp;", "/", "?x=1", "&lt;", "#"]
def s(k, bad): 
    return "".join(c for c in (r.choice(A) for _ in range(r.randint(1, k))) if not any(b in c for b in bad)).replace("\n\n", "\n")
def one():
    k = r.random()
    if k < .45:
        q = r.choice(["''", '""', "()"])
        dest = r.choice(["u", "https://a.co", "www.a.co/b", "<u v>", "<https://a.co/b c>", s(4, " \t\n\r\f\v<") or "u"])
        return "[%s]:%s%s%s%s" % (r.choice(["x", "x", s(4, "[]\\\n\r") or "x"]), r.choice([" ", "\n", "  \n", "\t", "  ", ""]), dest, r.choice(["", " " + q[0] + s(8, q) + q[1], "\n" + q[0] + s(6, q) + q[1], "  \n" + q[0] + s(6, q) + q[1]]), r.choice(["", "", " ", "  ", "\t"]))
    if k < .7:
        return "[%s][x]\n\n[x]: /u" % (s(4, "[]") or " ")
    if k < .8:
        return "![%s][x]\n\n[x]: /u" % (s(4, "[]") or " ")
    return "a <%s %s> d" % (r.choice(["b", "!--", "i c='", "?"]), s(8, "<>&`")) if k < .95 else "a <!-- %s --> d" % s(8, "-")
seen = set()
with open(sys.argv[1], "w") as f:
    while len(seen) < n:
        t = one()
        if r.random() < .25: t = r.choice(["> ", "- "]) .join([""] + [t.replace("\n", r.choice(["\n> ", "\n  "]))])
        if t in seen: continue
        seen.add(t); f.write(json.dumps({"id": "c%d" % len(seen), "md": t}) + "\n")
