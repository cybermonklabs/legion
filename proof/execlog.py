"""Rows of a Bazel compact execution log: start queue wall runner cache mnemonic label."""
import subprocess, sys
def varint(b, i):
    r = s = 0
    while True:
        c = b[i]; i += 1
        r |= (c & 127) << s
        if c < 128: return r, i
        s += 7
def fields(b):
    i, n = 0, len(b)
    while i < n:
        k, i = varint(b, i)
        w = k & 7
        if w == 0: v, i = varint(b, i)
        elif w == 2:
            l, i = varint(b, i); v = b[i:i+l]; i += l
        elif w == 1: v = b[i:i+8]; i += 8
        elif w == 5: v = b[i:i+4]; i += 4
        else: raise ValueError(w)
        yield k >> 3, v
def dur(b):
    d = dict(fields(b))
    n = d.get(2, 0)
    return d.get(1, 0) + n / 1e9
def spawns(path):
    p = subprocess.Popen(["zstd", "-dc", path], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    f = p.stdout
    while True:
        r = s = 0
        try:
            while True:
                c = f.read(1)[0]
                r |= (c & 127) << s
                if c < 128: break
                s += 7
        except IndexError: return
        b = f.read(r)
        if len(b) < r: return
        i = 0
        if b[0] == 8: _, i = varint(b, 1)
        if b[i] != (7 << 3 | 2): continue
        l, i = varint(b, i + 1)
        row = {"label": "", "mnemonic": "", "runner": "", "hit": 0, "status": "", "outs": 0, "bytes": 0}
        for k, v in fields(b[i:i+l]):
            if k == 7: row["label"] = v.decode()
            elif k == 8: row["mnemonic"] = v.decode()
            elif k == 9: row["exit"] = v
            elif k == 11: row["runner"] = v.decode()
            elif k == 12: row["hit"] = v
            elif k == 16:
                for kk, vv in fields(v):
                    if kk == 1: row["digest"] = vv.decode()
            elif k == 18:
                for kk, vv in fields(v):
                    name = {1: "total", 4: "fetch", 5: "queue", 6: "setup", 7: "upload", 8: "wall", 9: "process", 20: "start"}.get(kk)
                    if name: row[name] = dur(vv)
        yield row
if __name__ == "__main__":
    rows = list(spawns(sys.argv[1]))
    t0 = min(r["start"] for r in rows if r.get("start"))
    print("start\tqueue\twall\ttotal\trunner\thit\tmnemonic\tlabel")
    for r in rows:
        print("%.1f\t%.1f\t%.1f\t%.1f\t%s\t%s\t%s\t%s" % (r.get("start", t0) - t0, r.get("queue", 0), r.get("wall", 0), r.get("total", 0), r["runner"] or "-", r["hit"], r["mnemonic"], r["label"]))
