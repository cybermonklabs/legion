import collections, json, sys

def at(values, p):
    values = sorted(values)
    return values[min(len(values) - 1, int(len(values) * p))]

def ms(value):
    return f"{value:.2f}" if value < 10 else f"{value:.1f}" if value < 100 else f"{value:.0f}"

def split(sample):
    parts = sample["parts"]
    read = parts.get("in", 0) + parts.get("parse", 0) + parts.get("tree", 0)
    write = parts.get("blocks", 0) + parts.get("text", 0) + parts.get("out", 0)
    return read, parts.get("carry", 0), parts.get("apply", 0), write

def table(rows, keys, name):
    groups = collections.defaultdict(list)
    for row in rows:
        groups[tuple(row[key] for key in keys)].append(row)
    print(f"\n{name}\n")
    print("| " + " | ".join(keys) + " | calls | median | p99 | most | read in | carry | apply and check | write out | request KB | answer KB | failed |")
    print("|" + "---|" * (len(keys) + 11))
    for key, group in groups.items():
        good = [row for row in group if not row.get("error")]
        if not good:
            print("| " + " | ".join(map(str, key)) + f" | {len(group)} |" + " |" * 9 + f" {len(group)}: {group[0]['error'][:80]} |")
            continue
        all_ = [row["all"] for row in good]
        parts = list(zip(*(split(row) for row in good)))
        cells = [ms(at(all_, 0.5)), ms(at(all_, 0.99)), ms(max(all_))] + [ms(at(part, 0.5)) for part in parts]
        cells += [f"{at([row['bytes'] for row in good], 0.5) / 1000:.1f}", f"{at([row['out'] for row in good], 0.5) / 1000:.1f}", str(len(group) - len(good))]
        print("| " + " | ".join(map(str, key)) + f" | {len(group)} | " + " | ".join(cells) + " |")

rows = [json.loads(line) for path in sys.argv[2:] for line in open(path)]
if sys.argv[1] == "calls":
    table(rows, ["engine", "form", "rows", "between"], "Single calls, ms")
elif sys.argv[1] == "kinds":
    table([row for row in rows if row["between"] in (0, 5)], ["engine", "form", "rows", "between", "edit", "near"], "By kind of edit, ms")
