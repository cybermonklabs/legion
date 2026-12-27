"""Who holds the CPUs of a runner, second by second.

usage: cpu-split.py sample <out.jsonl> [seconds between samples]    as root; runs until it is killed
       cpu-split.py report <out.jsonl> [<from epoch> <to epoch>]

Each sample holds the machine's own account (/proc/stat: busy, idle, waiting for a disk, stolen by
the host) and the CPU time of each process since the last sample, put on one owner:
  test <label>      a process whose environment, or an ancestor's, has Bazel's TEST_TARGET
  action <program>  any other process under Bazel's sandbox or process wrapper: compile, link, ...
  bazel server      Bazel's own Java process: loading, analysis, hashing, transfers
  <program>         everything else
A process that starts and ends between two samples is seen by the machine's account alone, and by
its parent's account of reaped children; what neither names is reported as `not seen`.
"""
import collections
import json
import os
import sys
import time

TICK = os.sysconf("SC_CLK_TCK")


def machine():
    with open("/proc/stat") as file:
        fields = [int(n) for n in file.readline().split()[1:9]]
    user, nice, system, idle, wait, irq, soft, steal = fields
    return {"busy": user + nice + system + irq + soft, "idle": idle, "wait": wait, "steal": steal}


def read(path):
    try:
        with open(path, "rb") as file:
            return file.read()
    except OSError:
        return b""


class Owners:
    def __init__(self):
        self.known = {}

    def of(self, pid, parents, names):
        chain, at = [], pid
        while at and at not in self.known and len(chain) < 64:
            chain.append(at)
            own = self.own(at, names)
            if own:
                self.known[at] = own
                break
            at = parents.get(at, 0)
        owner = self.known.get(at)
        for one in chain:
            self.known.setdefault(one, owner)
        if owner is None:
            return names.get(pid, "?")
        return owner if owner != "under sandbox" else "action " + names.get(pid, "?")

    def own(self, pid, names):
        for entry in read(f"/proc/{pid}/environ").split(b"\0"):
            if entry.startswith(b"TEST_TARGET="):
                return "test " + entry[12:].decode(errors="replace")
        line = read(f"/proc/{pid}/cmdline")
        if b"A-server.jar" in line or names.get(pid, "").startswith("bazel("):
            return "bazel server"
        if names.get(pid) in ("linux-sandbox", "process-wrapper"):
            return "under sandbox"
        return None


def processes():
    rows = {}
    for entry in os.listdir("/proc"):
        if not entry.isdigit():
            continue
        text = read(f"/proc/{entry}/stat").decode(errors="replace")
        if not text:
            continue
        name = text[text.index("(") + 1:text.rindex(")")]
        rest = text[text.rindex(")") + 2:].split()
        rows[int(entry)] = (name, int(rest[1]), int(rest[11]) + int(rest[12]), int(rest[13]) + int(rest[14]), int(rest[19]))
    return rows


def counted(pid, before, ended):
    """What earlier samples counted of the processes under pid that ended since the last one."""
    return sum(before[child][2] + before[child][3] + counted(child, before, ended) for child in ended.get(pid, ()))


def sample(path, every):
    owners, before, stat = Owners(), processes(), machine()
    at = time.time()
    with open(path, "a", buffering=1) as out:
        while True:
            time.sleep(every)
            now, rows, account = time.time(), processes(), machine()
            names = {pid: row[0] for pid, row in rows.items()}
            parents = {pid: row[1] for pid, row in rows.items()}
            for pid in [p for p in owners.known if p not in rows or p in before and before[p][4] != rows[p][4]]:
                del owners.known[pid]
            use, ended = collections.Counter(), collections.defaultdict(list)
            for pid, old in before.items():
                if pid not in rows or rows[pid][4] != old[4]:
                    ended[old[1]].append(pid)
            for pid, (name, parent, own, reaped, started) in rows.items():
                was = before.get(pid)
                same = was is not None and was[4] == started
                spent = own - (was[2] if same else 0)
                # What a parent reaped counts whole lives: only what no sample has counted is new.
                spent += max(0, reaped - (was[3] if same else 0) - counted(pid, before, ended))
                if spent > 0:
                    use[owners.of(pid, parents, names)] += spent
            out.write(json.dumps({"at": round(at, 2), "for": round(now - at, 3),
                                  "machine": {key: (account[key] - stat[key]) / TICK for key in account},
                                  "use": {owner: ticks / TICK for owner, ticks in use.most_common(40)}}) + "\n")
            before, stat, at = rows, account, now


def report(path, start=0.0, end=float("inf")):
    rows = [json.loads(line) for line in open(path)]
    rows = [row for row in rows if start <= row["at"] < end]
    if not rows:
        print("UNKNOWN: no sample in that time")
        return 2
    wall = sum(row["for"] for row in rows)
    account, use = collections.Counter(), collections.Counter()
    for row in rows:
        account.update(row["machine"])
        use.update(row["use"])
    print(f"{len(rows)} samples over {wall:.0f} s, in cores: " + ", ".join(f"{key} {value / wall:.2f}" for key, value in account.items()))
    for owner, seconds in use.most_common(14):
        print(f"  {seconds / wall:5.2f}  {owner}")
    print(f"  {(account['busy'] - sum(use.values())) / wall:5.2f}  not seen")
    return 0


if __name__ == "__main__":
    if sys.argv[1] == "sample":
        sample(sys.argv[2], float(sys.argv[3]) if len(sys.argv) > 3 else 1.0)
    else:
        sys.exit(report(sys.argv[2], *map(float, sys.argv[3:5])))
