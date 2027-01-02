import collections, json, re, sys
count, first, bad = collections.Counter(), {}, 0
rounds = collections.defaultdict(set)
for line in open(sys.argv[1], errors="replace"):
    try:
        one = json.loads(line)
    except ValueError:
        bad += 1
        continue
    if one.get("level") not in ("WARN", "ERROR"):
        continue
    text = one["level"] + " " + re.sub(r"Z[A-Z][0-9A-F]{8}(-\d+)?", "KEY", one.get("msg", ""))
    text = re.sub(r"\d+(\.\d+)?(ms|s)\b", "N", text)
    count[text] += 1
    first.setdefault(text, line.strip())
    rounds[text].update(re.findall(r"Z[A-Z][0-9A-F]{8}", line))
print(f"ZZLEVELS {sum(count.values())} warnings and errors of {len(count)} texts, {bad} lines are no JSON")
for text, n in count.most_common():
    print(f"ZZTEXT {n} | projects {len(rounds[text])} | {text[:260]}")
for text in count:
    print(f"ZZEXAMPLE {first[text][:700]}")
