"""lockcount.py <log>: results and messages of each test of the journal's lock, over all shards of one run."""
import collections, re, sys
res, times, msgs, current = collections.Counter(), collections.defaultdict(list), collections.Counter(), ""
head = re.compile(rb"^[\x00-\x20]*--- (PASS|FAIL): (\S+) \(([0-9.]+)s\)")
note = re.compile(rb"^[\x00-\x20]*check_run_journal_mirror_migration_test\.go:(\d+): (.*)")
want = re.compile(rb"^Test(Control|NoWriteWaitsThree|NoWritePasses|AStoppedProcess|TheAnswerToAPost|AWriteOfAnAttempt|TheCheckRunJournal|EachJournal|AnAttemptCounts)")
for line in open(sys.argv[1], "rb"):
    m = head.match(line)
    if m and want.match(m.group(2)):
        name = m.group(2).decode()
        if name.startswith("TestAWriteOfAnAttempt") and "/" in name:
            continue
        res[(name, m.group(1).decode())] += 1
        times[(name, m.group(1).decode())].append(float(m.group(3)))
        continue
    m = note.match(line)
    if m:
        msgs[(int(m.group(1)), m.group(2).decode(errors="replace")[:230])] += 1
for key in sorted(res):
    print(f"{res[key]:4} {key[1]} {key[0]} {min(times[key])}-{max(times[key])} s")
print("-- messages")
for key, n in sorted(msgs.items()):
    print(f"{n:4} line {key[0]}: {key[1]}")
