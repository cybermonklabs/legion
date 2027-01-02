import re, sys, collections
counts, lines = collections.Counter(), []
for line in sys.stdin:
    m = re.match(r" *(\d+) (.*)$", line)
    if m and not line.startswith(("changed:", "stored")):
        counts[m[2]] += int(m[1])
    else:
        lines.append(line.rstrip("\n"))
for line in sorted(lines)[:200]:
    print(line)
print(len(lines), "lines named")
for name, n in sorted(counts.items()):
    print(f"{n:7} {name}")
