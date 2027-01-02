import subprocess, sys, os, concurrent.futures as cf
src = sys.argv[1]; s = open(src).read()
d = os.path.dirname(src)
muts = {
 "one refused notice counts": (".status != null and .status >= 200 and .status < 300 and\n", "(.status == null or .status >= 200) and\n"),
 "looks after the end are not counted as gaps": ("unseen: (if $looks == []", "unseen: 5, unused: (if $looks == []"),
 "the mark is not read": ("unready: ([$looks[].own.unready | values] | first)", "unready: 1300"),
 "the ending is not read": ("ending: ([$looks[].own.ending | values] | first)", "ending: 1301"),
 "the probe is not read": ("probe: ([$looks[].own.probe | values] | first)", "probe: null"),
 "the record is not read": ("died: ([$claims[0][] | select(.role == \"implementer\") | .died] | first)", "died: null"),
 "notices to the controller are dropped": ("told: [$told[] | select(.to != \"implementer\") | \"\\(.to): \\(.text)\"]}", "told: []}"),
 "the event topics count as people": ('(.to | startswith("notifications.role.") or (startswith("notifications.") | not))', "true"),
 "a text payload is lost": ("kind: (.payload.kind? // null)", "kind: .payload.kind?"),
 "a cancelled call is only unknown": ("elif $r.call.cancelled != null then", "elif false then"),
 "the held time is not read": ("held: (if $base.to == null then null else $base.to - $base.from | floor end)", "held: 900"),
 "a pod that stays is fine": ("(if $r.unready == null then \"Kubernetes did not mark", "(if false then \"Kubernetes did not mark"),
 "no probe is fine": ("(if $r.probe == null then \"the pod has no", "(if false then \"the pod has no"),
 "a replaced healthy pod is fine": ("elif $run != \"paused\" and $r.replaced then", "elif false then"),
 "two pods at once are fine": ("(if $r.both then", "(if false then"),
 "the Read is not the call": ('"tool-call": "Read", "tool-call-hangs"', '"tool-call": "Bash", "tool-call-hangs"'),
"the launch message counts as a nudge": (' and .kind != "task-waiting") | .text]', ') | .text]'),
 "no message at all is fine": ("(if $r.messages == 0 then", "(if false then"),
 "a daemon that came back is fine": ("(if $r.came_back then", "(if false then"),
 "the command of no-daemon may be lost": ('elif $run == "no-daemon" and $r.call.answered == null then', "elif false then"),
 "another process is fine": ('(if $run != "paused" and ($r.before.process', '(if false and ($r.before.process'),
}
def one(item):
    name, (a, b) = item
    assert s.count(a) == 1, (name, s.count(a))
    p = os.path.join(d, "mut-%d.sh" % abs(hash(name)))
    open(p, "w").write(s.replace(a, b)); os.chmod(p, 0o755)
    try:
        r = subprocess.run([p, "--self-test"], capture_output=True, text=True, timeout=60)
    finally:
        os.unlink(p)
    return name, r.returncode, (r.stderr.strip().split("\n")[0])[:170]
with cf.ThreadPoolExecutor(2) as ex:
    for name, code, line in ex.map(one, muts.items()):
        print("caught" if code else "MISSED", "|", name, "|", line)
