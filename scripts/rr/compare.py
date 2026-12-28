#!/usr/bin/env python3
"""compare.py <out dir>: which public Go tests have a key by main's reader over main's tree (before), by this
head's reader over its own tree (after), and by the control (broken), by name. Scratch, never merged."""
import collections, sys

out = sys.argv[1]


def read(name):
    said = {}
    for line in open("%s/%s.tsv" % (out, name)):
        target, rest = line.rstrip("\n").split("\t", 1)
        # the reason names the file of the sweep's own side, which is no difference between the readers
        said[target] = [p.replace("/work/runner-temp/main.sweep.json", "SWEEP").replace("/work/runner-temp/head.sweep.json", "SWEEP") for p in rest.split("\t")]
    return said


def targets(side):
    return open("%s/%s.targets.txt" % (out, side)).read().split()


before, after, broken = read("before"), read("after"), read("broken")
main_targets, head_targets = targets("main"), targets("head")
print("RR    public Go tests: %d at main, %d at this head; %d only at main %s, %d only at this head %s" % (
    len(main_targets), len(head_targets), len(set(main_targets) - set(head_targets)), sorted(set(main_targets) - set(head_targets))[:5],
    len(set(head_targets) - set(main_targets)), sorted(set(head_targets) - set(main_targets))[:5]))
for name, said, all_ in (("before", before, main_targets), ("after", after, head_targets), ("broken", broken, head_targets)):
    keyed = sum(said.get(t, [""])[0] == "key" for t in all_)
    none = sum(said.get(t, [""])[0] == "none" for t in all_)
    print("RR    %s: %d have a key, %d have none, %d are not in the answer" % (name, keyed, none, len(set(all_) - set(said))))
    if not said:
        print("RR    %s: UNKNOWN, the sweep wrote nothing" % name)
both = sorted(set(main_targets) & set(head_targets))
lost = [t for t in both if before.get(t, [""])[0] == "key" and after.get(t, [""])[0] != "key"]
won = [t for t in both if before.get(t, [""])[0] != "key" and after.get(t, [""])[0] == "key"]
print("RR    LOST their key by this change: %d" % len(lost))
for t in lost:
    print("RR      lost %s: %s" % (t, after.get(t, ["", "not in the answer"])[1][:400]))
print("RR    GOT a key by this change: %d" % len(won))
reasons = collections.Counter(before[t][1][:160] for t in won)
for reason, n in reasons.most_common(10):
    print("RR      got %d, whose reason at main was: %s" % (n, reason))
with open(out + "/won.txt", "w") as f:
    for t in won:
        f.write("%s\t%s\n" % (t, before[t][1]))
with open(out + "/keys.tsv", "w") as f:
    for t in sorted(set(main_targets) | set(head_targets)):
        f.write("%s\t%s\t%s\n" % (t, before.get(t, ["absent"])[0], after.get(t, ["absent"])[0]))
same_reason = sum(before.get(t) == after.get(t) for t in both if before.get(t, [""])[0] == "none" and after.get(t, [""])[0] == "none")
print("RR    without a key both times: %d, the same reason for %d" % (sum(before.get(t, [""])[0] == after.get(t, [""])[0] == "none" for t in both), same_reason))
for t in both:
    if before.get(t, [""])[0] == after.get(t, [""])[0] == "none" and before.get(t) != after.get(t):
        print("RR      reason moved %s: %s -> %s" % (t, before[t][1][:160], after[t][1][:160]))
kinds = collections.Counter(k for t in head_targets if after.get(t, [""])[0] == "key" for k in after[t][1].split(" of ", 1)[1].split("\t")[0].split(","))
print("RR    after, tests with a key that get what a rule of the kind makes or runs:", dict(kinds))
dropped = [t for t in head_targets if after.get(t, [""])[0] == "key" and broken.get(t, [""])[0] != "key"]
print("RR    control, a digest of _clickhouse_state one off: %d tests lose their key; %d of them for that rule; %d have it after and get a state" % (
    len(dropped), sum("_clickhouse_state" in broken.get(t, ["", ""])[1] for t in dropped), kinds.get("_clickhouse_state", 0)))
if not dropped:
    print("RR    control: UNKNOWN, the comparison saw no loss where it had to")
