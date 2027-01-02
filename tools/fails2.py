"""fails.py <log>...: the failed tests of a log and the first lines of each reason, read as a stream."""
import collections
import re
import sys

for path in sys.argv[1:]:
    fails, reasons, labels = collections.Counter(), collections.Counter(), []
    with open(path, "rb") as f:
        for raw in f:
            line = raw[:400].decode("utf-8", "replace").rstrip()
            s = line.strip()
            if "storetest: " in s or "verdicts, " in s or "sent " in s:
                continue
            if m := re.search(r"--- FAIL: (\S+)", s):
                fails[m[1]] += 1
            elif re.match(r"^//\S+ +(FAILED|TIMEOUT)", line) or line.startswith("Executed "):
                labels.append(line)
            elif re.match(r"^[a-z_0-9]+_test\.go:\d+: |^harness\.go:\d+: ", s) or "panic: " in s or "changes before its row" in s or "WARNING: DATA RACE" in s:
                reasons[re.sub(r"\b[0-9a-f]{40}\b|\d{4,}|attempt \d+", "N", s)[:210]] += 1
    print("==", path.rsplit("/", 1)[-1], *labels, sep="\n")
    print(len(fails), "failed tests")
    for name, _ in sorted(fails.items())[:60]:
        print("  ", name[:150])
    for text, n in reasons.most_common(28):
        print(f"  {n:4} {text}")
