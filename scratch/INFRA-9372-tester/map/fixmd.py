#!/usr/bin/env python3
"""Tester's throwaway: retry dispatch artifact --dry-run and apply blank-line fixes at the line Dispatch names."""
import re, subprocess, sys
p = sys.argv[1]
for attempt in range(60):
    r = subprocess.run(["dispatch", "artifact", "--issue", "INFRA-9372", "--name", "senders-coverage-map.md",
                        "--content-file", p, "--dry-run"], capture_output=True, text=True)
    out = r.stdout + r.stderr
    m = re.search(r"line (\d+) reads (?:the word|the space|the character|the text) \"(.*?)\" at character (\d+), where Dispatch ends the line", out)
    if "was not called" not in out:
        print("ok after", attempt); break
    m2 = re.search(r"line (\d+) ends after character (\d+), where Dispatch goes on with", out)
    if not m and m2:
        n = int(m2.group(1)); L = open(p).read().split("\n")
        L.insert(n, ""); open(p, "w").write("\n".join(L)); print("blank after line", n); continue
    m3 = re.search(r'line (\d+) reads the word "(.*?)" at character (\d+), where Dispatch stores the word "(.*?)"\.', out)
    if not m and m3:
        n, w1, c, w2 = int(m3.group(1)), m3.group(2), int(m3.group(3)), m3.group(4).replace("\\\\", "\\")
        L = open(p).read().split("\n"); line = L[n-1]
        assert line[c-1:c-1+len(w1)] == w1, (line[c-1:c-1+len(w1)], w1)
        L[n-1] = line[:c-1] + w2 + line[c-1+len(w1):]; open(p, "w").write("\n".join(L)); print("word", n, w1, "->", w2); continue
    m4 = re.search(r'the store drops line (\d+), "', out)
    if not m and m4:
        n = int(m4.group(1)); L = open(p).read().split("\n"); del L[n-1]; open(p, "w").write("\n".join(L)); print("drop line", n); continue
    if not m:
        print(out[:600]); break
    n, col = int(m.group(1)), int(m.group(3))
    L = open(p).read().split("\n")
    line = L[n-1]
    if col == 1:
        L.insert(n-1, "")
    else:
        L[n-1:n] = [line[:col-1].rstrip(), line[col-1:]]
    print("fix line", n, "col", col, repr(line[:60]))
    open(p, "w").write("\n".join(L))
