"""Scratch only: several ClickHouse test servers started together, and what they wait for up to Keeper's first line.

Every server keeps its own files in memory, as in ci, so the program file is the one thing that they read from
the disk. A round differs in two things: whether that file is in memory when the first server starts, and what
load is on the disk. In the rounds named d the server skips the checksum check of its own program.
"""
import collections, datetime, glob, http.client, json, os, re, shutil, subprocess, sys, tempfile, threading, time

repo, out, binary, disk = sys.argv[1], sys.argv[2], os.path.realpath(sys.argv[3]), sys.argv[4]
OFFSETS = [0, 0.2, 3, 6]
LINES = {"metrics": "StatusFile: Writing pid", "checksum": "Integrity check of the executable", "keeper": "KeeperDispatcher: Initializing storage dispatcher"}
bigs = sorted(glob.glob(f"{disk}/big.*"))
number = os.stat(disk).st_dev
number = (str(os.major(number)), str(os.minor(number)))
device = next((l.split()[2] for l in open("/proc/diskstats") if tuple(l.split()[:2]) == number), None)
if device is None:
    sys.exit(f"SILENT no counters for the device {number} of {disk}")
queue = f"/sys/dev/block/{':'.join(number)}"
queue = next((p for p in (f"{queue}/queue/scheduler", f"{queue}/../queue/scheduler") if os.path.exists(p)), None)


def stamp(line):
    return datetime.datetime.strptime(line[:26], "%Y.%m.%d %H:%M:%S.%f").replace(tzinfo=datetime.timezone.utc).timestamp()


def diskstats():
    for line in open("/proc/diskstats"):
        f = line.split()
        if f[2] == device:
            return {"reads": int(f[3]), "read_mib": int(f[5]) / 2048, "read_ms": int(f[6]), "writes": int(f[7]), "write_mib": int(f[9]) / 2048, "write_ms": int(f[10]), "busy_ms": int(f[12])}


def proc(pid):
    try:
        values = dict(line.split(": ") for line in open(f"/proc/{pid}/io").read().splitlines())
        stat = open(f"/proc/{pid}/stat").read().rsplit(")", 1)[1].split()
        return {"read_mib": int(values["read_bytes"]) / 1048576, "majflt": int(stat[9])}
    except (OSError, ValueError, IndexError, KeyError):
        return None


def waits(pid):
    found = []
    for task in glob.glob(f"/proc/{pid}/task/*"):
        try:
            if open(f"{task}/stat").read().rsplit(")", 1)[1].split()[0] != "D":
                continue
            stack = subprocess.run(["sudo", "-n", "cat", f"{task}/stack"], capture_output=True, text=True).stdout
            found.append("<".join(re.findall(r"\] (?:<0>)?([a-z_0-9]+)", stack)[:7]))
        except OSError:
            pass
    return found


def answers(port):
    try:
        c = http.client.HTTPConnection("127.0.0.1", port, timeout=0.2)
        c.request("GET", "/ping")
        return c.getresponse().read().startswith(b"Ok.")
    except OSError:
        return False


def load(kind):
    running = []
    if kind.startswith("readers"):
        for i in range(int(kind[7:])):
            running.append(subprocess.Popen(["bash", "-c", f'while :; do dd if={bigs[i % len(bigs)]} of=/dev/null bs=1M iflag=direct skip=$((RANDOM % 1500)) count=400 status=none; done'], start_new_session=True))
    if kind.startswith("writers"):
        for i in range(int(kind[7:])):
            running.append(subprocess.Popen(["bash", "-c", f'while :; do dd if=/dev/zero of={disk}/load.{i} bs=1M count=64 conv=notrunc status=none; done'], start_new_session=True))
    if running:
        time.sleep(15)
    return running


def real(launcher):
    for path in glob.glob(f"/proc/{launcher}/task/{launcher}/children"):
        for pid in open(path).read().split():
            try:
                if os.path.realpath(f"/proc/{pid}/exe") == binary:
                    return int(pid)
            except OSError:
                pass
    return launcher


FIRST = {
    "": "",
    "cat": 'cat "/$CLICKHOUSE" > /dev/null; ',
    "parts": 'size=$(stat -c %s "/$CLICKHOUSE"); each=$((size / 16 / 1048576 + 1)); for ((part = 0; part < 16; part++)); do dd if="/$CLICKHOUSE" of=/dev/null bs=1M skip=$((part * each)) count=$each status=none & done; wait; ',
    "all": 'size=$(stat -c %s "/$CLICKHOUSE"); each=$((size / 16 / 1048576 + 1)); for ((part = 0; part < 16; part++)); do dd if="/$CLICKHOUSE" of=/dev/null bs=1M skip=$((part * each)) count=$each status=none & done; find "/$CLICKHOUSE_STATE" -type f -print0 | xargs -0 -P 16 -n 32 cat > /dev/null & wait; ',
}


def server(i, begin, base, result, skip, first, offsets):
    time.sleep(max(0, begin + offsets[i] - time.time()))
    port = 18100 + 10 * i
    test = f"{base}/{i}"
    os.makedirs(f"{test}/clickhouse-{port}/config.d")
    with open(f"{test}/clickhouse-{port}/config.d/zzz-variant.xml", "w") as f:
        f.write("<clickhouse><logger><level>trace</level></logger>" + ("<skip_binary_checksum_checks>1</skip_binary_checksum_checks>" if skip else "") + "</clickhouse>\n")
    env = dict(os.environ, TEST_TMPDIR=test, CLICKHOUSE_HTTP_PORT=str(port), CLICKHOUSE_NATIVE_PORT=str(port + 1), CLICKHOUSE_KEEPER_PORT=str(port + 2), CLICKHOUSE_RAFT_PORT=str(port + 3), CLICKHOUSE_INTERSERVER_PORT=str(port + 4))
    path = f"{test}/log"
    started = time.time()
    child = subprocess.Popen(["bash", "-c", FIRST[first] + "date +%s.%N > \"$TEST_TMPDIR/read\"; exec bash bazel/clickhouse/run-clickhouse.sh"], cwd=repo, env=env, stdout=open(path, "wb"), stderr=subprocess.STDOUT)
    reader, tail, seen, at, kernel, sampled = open(path, errors="replace"), "", {}, {}, collections.Counter(), 0
    while child.poll() is None and time.time() - started < 420 and "restored" not in seen:
        tail += reader.read()
        *whole, tail = tail.split("\n")
        for line in whole:
            for key, text in LINES.items():
                if key not in seen and text in line:
                    seen[key], at[key] = stamp(line), proc(real(child.pid))
        if "keeper" in seen and "answers" not in seen and answers(port):
            seen["answers"], at["answers"] = time.time(), proc(real(child.pid))
        if "answers" in seen and os.path.exists(f"{test}/clickhouse-{port}/.restored"):
            seen["restored"], at["restored"] = time.time(), proc(real(child.pid))
        if time.time() - sampled > 0.5:
            sampled = time.time()
            kernel.update(waits(real(child.pid)))
        time.sleep(0.005)
    result[i] = {"started": started - begin, "read_first": float(open(f"{test}/read").read()) - started if os.path.exists(f"{test}/read") else None, **{k: seen[k] - begin for k in seen}, "at": at, "kernel": dict(kernel.most_common(4)), "exit": child.poll(), "said": "Binary checksum checks disabled" in open(path, errors="replace").read()}
    child.terminate()
    child.wait()


def round_(name, cold, kind, skip=False, first="", offsets=OFFSETS):
    base = tempfile.mkdtemp(prefix="silent.", dir="/dev/shm")
    running = load(kind)
    if cold:
        subprocess.run(["sudo", "-n", "sh", "-c", "sync -f /; echo 3 > /proc/sys/vm/drop_caches"], check=True)
        if kind.startswith("burst"):
            subprocess.run(["dd", "if=/dev/zero", f"of={disk}/burst.{time.time()}", "bs=1M", f"count={kind[5:]}", "status=none"], check=True)
    else:
        subprocess.run(["cat", binary], stdout=subprocess.DEVNULL, check=True)
        subprocess.run(["bash", "-c", 'find "/$CLICKHOUSE_STATE" -type f -print0 | xargs -0 cat > /dev/null'], check=True)
    samples, stop = [], threading.Event()

    def sample():
        while not stop.wait(0.25):
            samples.append({"t": time.time() - begin, **diskstats()})

    probes = []

    def probe():
        fd = os.open(f"{disk}/probe", os.O_CREAT | os.O_WRONLY)
        while not stop.wait(1):
            at = time.time()
            os.pwrite(fd, os.urandom(4096), 0)
            os.fsync(fd)
            probes.append({"t": at - begin, "ms": (time.time() - at) * 1000})
        os.close(fd)

    begin, result = time.time(), {}
    watcher, prober = threading.Thread(target=sample), threading.Thread(target=probe)
    watcher.start()
    prober.start()
    before = diskstats()
    threads = [threading.Thread(target=server, args=(i, begin, base, result, skip, first, offsets)) for i in range(len(OFFSETS))]
    [t.start() for t in threads]
    [t.join() for t in threads]
    after = diskstats()
    stop.set()
    watcher.join()
    prober.join()
    for p in running:
        os.killpg(p.pid, 9)
        p.wait()
    shutil.rmtree(base, ignore_errors=True)
    took = samples[-1]["t"] if samples else 1
    n = after["reads"] - before["reads"]
    slow = sorted(p["ms"] for p in probes) or [0]
    seconds, last = [], None
    for s in samples:
        if last is None or s["t"] - last["t"] >= 1:
            if last:
                seconds.append(((s["read_mib"] - last["read_mib"]) + (s["write_mib"] - last["write_mib"])) / (s["t"] - last["t"]))
            last = s
    print(f"SILENT {name} program {'on the disk' if cold else 'in memory'}, load {kind}, {'check skipped' if skip else 'check on'}, read first: {first or 'no'}: disk {(after['read_mib'] - before['read_mib']) / took:.0f} MiB/s read, {(after['write_mib'] - before['write_mib']) / took:.0f} written, {(after['read_ms'] - before['read_ms']) / max(n, 1):.0f} ms for a read, busy {(after['busy_ms'] - before['busy_ms']) / took / 10:.0f} %, slowest second {min(seconds or [0]):.0f} MiB; a synced 4 KiB write took {slow[len(slow) // 2]:.0f} ms, at most {slow[-1]:.0f}", flush=True)
    for i in sorted(result):
        r = result[i]
        g = lambda k: f"{r[k]:.3f}" if k in r else "never"
        silent = f"{r['keeper'] - r['metrics']:.2f}" if "keeper" in r and "metrics" in r else "?"
        reads = {k: f"{v['read_mib']:.0f} MiB/{v['majflt']}" for k, v in r["at"].items() if v}
        print(f"SILENT   server {i} started {r['started']:.2f}: metrics {g('metrics')}, checked {g('checksum')}, Keeper {g('keeper')}, answers {g('answers')}, restored {g('restored')}; silent for {silent} s; its own reads/major faults {reads}; waits {r['kernel']}" + ("" if r["said"] == skip else " WRONG CHECK SETTING"), flush=True)
    return {"name": name, "cold": cold, "load": kind, "skip": skip, "first": first, "servers": result, "samples": samples, "probes": probes}


print(f"SILENT program {os.path.getsize(binary) / 1048576:.0f} MiB on {device}, scheduler {open(queue).read().strip() if queue else '?'}", flush=True)
ARMS = {"a": (False, ""), "b": (True, ""), "c-cat": (False, "cat"), "c-parts": (False, "parts"), "c-all": (False, "all"), "d-all": (True, "all")}
rounds = [round_("warmup", False, "none")]
for k in (1, 2, 3):
    for kind in ("burst1024", "burst4096"):
        for arm, (skip, first) in (list(ARMS.items()) if k % 2 else list(ARMS.items())[::-1]):
            rounds.append(round_(f"{k}.{arm}", True, kind, skip, first))
            for old in glob.glob(f"{disk}/burst.*"):
                os.remove(old)
            json.dump(rounds, open(f"{out}/silent.json", "w"), indent=1)
json.dump(rounds, open(f"{out}/silent.json", "w"), indent=1)

print("TABLE arm, load: seconds from each server's start to its first answer | to the end of its restore | the restore alone | the reading first | read by the servers, MiB")
for r in rounds:
    servers = [r["servers"][k] for k in sorted(r["servers"])]
    since = lambda key: " ".join(f"{s[key] - s['started']:.1f}" if key in s else "never" for s in servers)
    read = sum((s["at"].get("restored") or {}).get("read_mib", 0) for s in servers)
    print(f"TABLE {r['name']:14s} {r['load']:9s}: {since('answers')} | {since('restored')} | {' '.join(f"{s['restored'] - s['answers']:.1f}" if 'restored' in s else 'never' for s in servers)} | {' '.join(f"{s['read_first']:.1f}" if s['read_first'] is not None else '-' for s in servers)} | {read:.0f}", flush=True)
