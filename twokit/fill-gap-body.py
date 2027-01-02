"""usage: fill-gap-body.py <kit dir> <head of the cluster runs> <head of the pull request> <out> -- fills the proof of gap-body.md from the logs x5-*"""
import re, sys
kit, ran, head, out = sys.argv[1:5]
def log(name): return open(f"{kit}/x5-{name}.log", errors="replace").read()
def run(text): return re.search(r"run (2027\d{4}T\d{6}Z-[0-9a-f]+-[0-9a-f]+)", text).group(1)
labels = log("labels")
passed = len(re.findall(r"^//\S+ +(?:\(cached\) )?PASSED", labels, re.M)); red = re.findall(r"^(//\S+) +(?:FAILED|TIMEOUT|NO STATUS)", labels, re.M)
assert passed and not red, (passed, red)
live = re.search(r"follow_live_test +PASSED in ([\d.]+)s", labels).group(1)
faults = log("faults")
words = re.findall(r"^FAULT \S+ (\S+)", faults, re.M)
assert words and set(words) == {"caught"} and "FAULTS missed: 0" in faults, {w: words.count(w) for w in set(words)}
cases = ["TestNewerComesBack", "TestBothStartTogether", "TestNewerComesBackAtOnce", "TestGapIsNotTakenBeforeTheEnd", "TestOlderGoesOnWithATopicOfItsOwn", "TestPlainRolloutWithANewTopic", "TestOlderMissesAListBetween", "TestQuietRestartAtAnOldReader"]
logs = {name: log(name) for name in ("cases-a", "cases-b", "cases-c")}
runs = []
for case in cases:
    name, text = next((n, part) for n, whole in logs.items() for part in re.split(r"^(?=== \^)", whole, flags=re.M) if part.startswith(f"== ^{case}$"))
    assert "MINE exit 0" in text and "BAD " not in text, case
    for line in re.findall(r"(?:AGAIN|ATONCE|TOGETHER|OWED|ROLLBACK) .*", text):
        lost = re.search(r"lacks (\d+)", line) or re.search(r"(\d+) of \d+ messages reached nobody", line)
        assert int(lost.group(1)) == 0 or "missing message: true" in line, line
    if f"`{run(logs[name])}`" not in runs:
        runs.append(f"`{run(logs[name])}`")
def speed(name):
    text = log(name)
    one = re.search(r"BUSY one each 25ms.*?before: median (\S+), 95% (\S+), .*?after: median (\S+), 95% (\S+),", text).groups()
    return run(text), one, text
busy, was, text = speed("busy")
assert "MINE exit 0" in text and "BAD " not in text
control, slow, text = speed("busycontrol")
assert "MINE exit 1" in text and "BAD " in text
merged = open(f"{kit}/cases5-head").read().strip()[:12]
proof = f"""on the build cluster, at `{ran[:12]}`.

- **Tests:** {passed} Bazel targets, run `{run(labels)}`, all pass. The live test of the command, which starts it against a real NATS, takes {live} s there.
- **Planted faults:** each of {len(words)} faults in the new rules makes a test fail, run `{run(faults)}`.
- **No loss without a `gap`:** eight live tests, written by the tester of INFRA-9590, count each message that no copy handed on. Wherever one is missing, a `gap` comes after the last of them. They cover a newer copy that comes back after 0.7 to 40 seconds, two copies that start together, a `gap` that the program refuses until a goodbye or a hard kill, a rollback, a list that stood only for a moment, a start beside a read service before release 104.0.0, and a plain rollout, which loses nothing. Runs {", ".join(runs)}, at `{merged}`, which is that commit merged with #22411, as the tests need it.
- **No speed lost:** a copy alone that gets 40 messages a second, compared with #22449. Median {was[2]} against {was[0]}, 95% within {was[3]} against {was[1]}, run `{busy}`. The control, slowed by 30 ms for each message, fails: median {slow[2]}, run `{control}`."""
body = open(f"{kit}/gap-body.md").read()
assert body.count("@@PROOF@@") == 1 and body.count("@@HEAD@@") == 1
open(out, "w").write(body.replace("@@PROOF@@", proof).replace("@@HEAD@@", head))
print(proof)
