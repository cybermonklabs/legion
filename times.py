"""times.py RUN T0: each test's true start and its seconds, from the last write of its test.log less its duration. Bazel stamps
testAttemptStart when it schedules a test, so that stamp is not the start."""
import json, sys
d, t0 = sys.argv[1], float(open(sys.argv[2]).read()); took = {}
for l in open(d + "/bep.json"):
    e = json.loads(l)
    if "testResult" in e.get("id", {}) and "testResult" in e:
        took[e["id"]["testResult"]["label"].split(":")[1]] = float(e["testResult"]["testAttemptDuration"].rstrip("s"))
r = sorted((float(y) - took[n] - t0, took[n], n) for n, y in (l.split() for l in open(d + "/ends.txt")) if n in took)
one = all(r[i][0] + r[i][1] <= r[i + 1][0] + 0.3 for i in range(len(r) - 1))
print(" | " + ", ".join(f"{n.replace('check_private_names', '').lstrip('_') or 'whole'} from {a:.1f} s for {b:.1f} s" for a, b, n in r) + ("" if len(r) < 2 else "; one at a time" if one else "; OVERLAP"))
