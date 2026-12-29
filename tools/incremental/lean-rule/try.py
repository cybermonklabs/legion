"""try.py LIBRARY CASES: the compiled rule inside a Python process: the cases, the start, one check, threads and fork."""
import concurrent.futures, ctypes, json, os, random, statistics, struct, subprocess, sys, threading, time

LIB, CASES = sys.argv[1], sys.argv[2]


def memory():
    held = dict(line.split(":", 1) for line in open("/proc/self/smaps_rollup").read().splitlines()[1:])
    return int(held["Rss"].split()[0]) / 1024, (int(held["Private_Dirty"].split()[0]) + int(held["Private_Clean"].split()[0])) / 1024


def start():
    lib = ctypes.CDLL(LIB)
    lib.rule_check.argtypes, lib.rule_check.restype = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_size_t], ctypes.c_size_t
    lib.rule_decide.argtypes, lib.rule_decide.restype = lib.rule_check.argtypes, ctypes.c_size_t
    lib.rule_keys.argtypes = [ctypes.c_char_p, ctypes.c_size_t] * 2
    assert lib.rule_start() == 1
    return lib


def text(value):
    raw = value.encode()
    return struct.pack("<i", len(raw)) + raw


def note(one):
    question, answer = one
    return text(question) + (struct.pack("<i", -1) if answer is None else struct.pack("<i", -2) if answer is False else text(answer))


def pack(found, entries):
    parts = [struct.pack("<i", len(found)), *map(note, found), struct.pack("<i", len(entries))]
    for entry in entries:
        why = entry.get("excluded")
        parts += [struct.pack("<i", -1) if why is None else text(why), struct.pack("<i", len(entry["notes"])), *map(note, entry["notes"])]
    return b"".join(parts)


def check(lib, blob, rule="rule_check"):
    out = ctypes.create_string_buffer(4096)
    size = getattr(lib, rule)(blob, out, 4096)
    return out.raw[:size].decode()


def words(verdict):
    if verdict == "refused":
        return verdict
    if "reuse" in verdict:
        return f"reuse {verdict['reuse']}"
    why = verdict["run"]
    if why is None:
        return "run"
    if "excluded" in why:
        return "excluded " + why["excluded"]
    question, answer = why["changed"]
    return f"changed {question}\n" + ("?" if answer is None else "-" if answer is False else "=" + answer)


def cases(lib, planted=None):
    wrong = []
    for number, case in enumerate(json.load(open(CASES))["rule"]):
        expected = "reuse 7" if number == planted else words(case["verdict"])
        if check(lib, pack(case["found"], case["entries"])) != expected:
            wrong.append(case["name"])
    return wrong


def stage(count, changed=False):
    notes = [[f"data/demo/part-{i:03}.yaml", f"{random.getrandbits(256):064x}"] for i in range(count)]
    found = [list(one) for one in notes]
    if changed:
        found[-1][1] = "other"
    return found, [{"notes": notes}]


def per(work, times):
    began = time.perf_counter_ns()
    for _ in range(times):
        work()
    return (time.perf_counter_ns() - began) / times / 1000


if len(sys.argv) > 3:  # one start, in a process of its own
    before, began = memory(), time.perf_counter()
    lib = start()
    took, after = (time.perf_counter() - began) * 1000, memory()
    print(json.dumps([took, after[0] - before[0], after[1] - before[1]]))
    sys.exit()


def show(what, values, unit):
    print(f"{what}: {statistics.median(values):.3g} {unit} ({min(values):.3g} to {max(values):.3g}), n={len(values)}", flush=True)


print("the file:", round(os.path.getsize(LIB) / 2**20, 1), "MiB")
starts = [json.loads(subprocess.run([sys.executable, __file__, LIB, CASES, "start"], capture_output=True, text=True, check=True).stdout) for _ in range(6)][1:]
for place, (what, unit) in enumerate((("load and start", "ms"), ("memory, all", "MiB"), ("memory, this process alone", "MiB"))):
    show(what, [one[place] for one in starts], unit)
lib = start()
total = len(json.load(open(CASES))["rule"])
print(f"cases.json: {total} cases, wrong: {cases(lib)}; with the first planted wrong: {cases(lib, 0)}")
for changed in (False, True):
    found, entries = stage(30, changed)
    blob, today = pack(found, entries), {question: answer for question, answer in found}
    assert check(lib, blob).startswith("changed data/demo/part-029" if changed else "reuse 0")
    label = "30 entries, the last changed" if changed else "30 entries, none changed"
    show(f"{label}, bytes made in Python and the check", [per(lambda: check(lib, pack(found, entries)), 2000) for _ in range(5)], "us")
    show(f"{label}, the check alone, Lean's objects made", [per(lambda: check(lib, blob), 5000) for _ in range(5)], "us")
    assert check(lib, blob, "rule_decide") == check(lib, blob)
    show(f"{label}, the form with a hash table (rule_decide), bytes included", [per(lambda: check(lib, pack(found, entries), "rule_decide"), 2000) for _ in range(5)], "us")
    show(f"{label}, the form with a hash table, the call alone", [per(lambda: check(lib, blob, "rule_decide"), 5000) for _ in range(5)], "us")
    show(f"{label}, the same comparison written in Python", [per(lambda: next((q for q, a in entries[0]["notes"] if a is None or today.get(q) != a), None), 5000) for _ in range(5)], "us")
keys = sorted(random.getrandbits(64) for _ in range(32700))
raw = struct.pack("<32700Q", *keys)
apart = struct.pack("<5Q", *(random.getrandbits(64) for _ in range(5)))
hit = struct.pack("<5Q", *(random.getrandbits(64) for _ in range(4)), keys[-1])
assert lib.rule_keys(raw, len(raw), apart, 40) == 1 and lib.rule_keys(raw, len(raw), hit, 40) == 0
show("32,700 keys, 5 changed and none of them read", [per(lambda: lib.rule_keys(raw, len(raw), apart, 40), 200) for _ in range(5)], "us")
show("32,700 keys, 5 changed and the last one read", [per(lambda: lib.rule_keys(raw, len(raw), hit, 40), 200) for _ in range(5)], "us")

blobs = [(pack(*stage(30, bool(i % 2))), "changed" if i % 2 else "reuse 0") for i in range(8)]


def many(times=3000):
    return sum(not check(lib, blob).startswith(expected) for _ in range(times // 8) for blob, expected in blobs)


with concurrent.futures.ThreadPoolExecutor(8) as pool:
    print("8 threads at once, wrong verdicts:", sum(pool.map(lambda _: many(), range(32))), flush=True)
short = [threading.Thread(target=many, args=(80,)) for _ in range(300)]
for one in short:
    one.start()
for one in short:
    one.join()
print("300 short threads: ended", flush=True)
busy = threading.Event()
beside = [threading.Thread(target=lambda: [many(80) for _ in iter(busy.is_set, True)]) for _ in range(4)]
for one in beside:
    one.start()
ends = []
for _ in range(50):
    child = os.fork()
    if not child:
        os._exit(3 if many(400) else 0)
    until = time.monotonic() + 20
    while time.monotonic() < until:
        pid, status = os.waitpid(child, os.WNOHANG)
        if pid:
            ends.append(os.waitstatus_to_exitcode(status))
            break
        time.sleep(0.005)
    else:
        os.kill(child, 9)
        os.waitpid(child, 0)
        ends.append("hangs")
busy.set()
for one in beside:
    one.join()
print("50 forks while 4 threads check, how the children ended:", {end: ends.count(end) for end in ends}, "; the parent after it, wrong:", many())
