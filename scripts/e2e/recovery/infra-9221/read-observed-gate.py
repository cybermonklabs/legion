from datetime import datetime, timedelta
from hashlib import sha256
from pathlib import Path
import re
import sys
import tarfile


ROOT_TEST = "TestStoppedArchitectAtTheBroker"
BACKENDS = ("files", "postgres")
CONTROLS = (
    "wrong claim or session",
    "wrong decision",
    "question replay",
    "early worker",
    "early delivery",
    "early relay",
    "delivery count",
    "wrong recipient",
    "repeated answerable question",
)
ARCHIVE_SHA = "b225bbc804082c0cef6defd41fc227ce4177cffa8b1250647d32ed1a49604526"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def one(pattern, text):
    matches = list(re.finditer(pattern, text, re.M))
    require(len(matches) == 1, f"expected one {pattern!r}, found {len(matches)}")
    return matches[0]


def check_case(backend, case):
    held = list(re.finditer(
        r"A25 (\S+) (before-restart|after-restart) claim=(\S+) session=(\S+) question=(\S+) "
        r"decision=(\S+) ref=(\S+) key=(\S+) durable=1 tree starts=0 direct=0 relays=0$",
        case, re.M,
    ))
    require(len(held) == 2, f"{backend}: expected two held row reads")
    issue, before, claim, session, question, decision, ref, key = held[0].groups()
    require(before == "before-restart" and held[1].groups() == (
        issue, "after-restart", claim, session, question, decision, ref, key,
    ), f"{backend}: held row changed across restart")
    prefix = re.escape(f"A25 {issue}")
    controls = re.findall(prefix + r" rejected (.+)$", case, re.M)
    require(tuple(controls) == CONTROLS, f"{backend}: wrong pause controls {controls!r}")
    stages = [
        "architect generation 2 waiting before pod clock advance",
        "phase owner pod load ended by registration",
        "architect pod start followed phase owner load end",
        "end await held row removal",
        "end await supervisor settlement",
    ]
    positions = [one(re.escape(f"A25 trace {issue} {stage}") + "$", case).start() for stage in stages]
    require(positions == sorted(positions), f"{backend}: gate and settlement witnesses out of order")
    direct = f"A25 {issue} resumed session={session} decision={decision} ref={ref} key={key} "
    one(re.escape(direct + "direct=1 relays=0 architect launches=1 repeated question=0") + "$", case)
    for name in ("TestRegisteredPauseBridge", "TestRegisteredPausedArchitectProcess"):
        one(r"^--- PASS: " + name + r" \([0-9.]+s\)$", case)
    one(re.escape(f"A04 {issue}") + r" process execs=\d+ native_rpc=\d+ worker starts=0 all descendants exited$", case)
    for resource in ("Pod", "Sandbox"):
        one(re.escape(f"A04 {issue} client-go fake {resource}: short-lived start caught between identical snapshots, gap unknown, clean watch 7 to 8") + "$", case)
    one(r"foreign registrar denied twice; neither delivery acknowledged or sent upstream$", case)
    one(r"negative control: wrong fact, own daemon identity and duplicate answer rejected$", case)
    one(r"A03 valid 241-second stored control rejected by timestamp, no observer timeout$", case)
    facts = {}
    for table in ("late_comments", "comments"):
        row = one(
            rf"A03 {table} issue={re.escape(issue)} ask=(\S+) delivery=(\S+) answer=(\S+) "
            r"sent=(\S+) answered=(\S+) interval=(\S+)$", case,
        )
        ask, person, answer, sent, answered, _ = row.groups()
        require(person == decision.removeprefix("dispatch:"), f"{backend}: decision and stored row differ")
        interval = datetime.fromisoformat(answered) - datetime.fromisoformat(sent)
        facts[table] = (ask, person, answer, sent, interval)
    reject = facts["late_comments"]
    ask, person, answer, sent, interval = facts["comments"]
    require(reject[:4] == (ask, person, answer, sent) and reject[4] == timedelta(seconds=241),
            f"{backend}: late control changed identity or interval")
    require(timedelta(0) <= interval <= timedelta(seconds=240), f"{backend}: positive timestamp outside bound")
    one(re.escape(f"{backend}: foreign registrar refused, native session {session}, ask {ask}, reply {answer}, ") +
        r"acting daemon \S+, one POST after \S+$", case)
    return f"{backend} {issue}: {len(controls)} controls, one kept decision in {session}, stored reply {answer} in {interval.total_seconds()}s"


def judge(log):
    top = one(rf"^=== RUN   {ROOT_TEST}$", log)
    summary = one(rf"^--- PASS: {ROOT_TEST} \([0-9.]+s\)$", log)
    one(r"^ok\s+github.com/sjawhar/legion/daemon/internal/daemon\s+[0-9.]+s$", log)
    require(not re.search(r"^\s*--- (?:FAIL|SKIP):", log, re.M), "failed or skipped Go test")
    edges = [one(rf"^=== RUN   {ROOT_TEST}/{backend}$", log) for backend in BACKENDS]
    require(top.end() < edges[0].start() < edges[1].start() < summary.start(), "invalid Go result order")
    end = log[summary.end():]
    for backend in BACKENDS:
        one(rf"^    --- PASS: {ROOT_TEST}/{backend} \([0-9.]+s\)$", end)
    ranges = zip(BACKENDS, edges, [edges[1], summary])
    return [check_case(backend, log[start.end():stop.start()]) for backend, start, stop in ranges]


archive = Path(sys.argv[1])
require(sha256(archive.read_bytes()).hexdigest() == ARCHIVE_SHA, "changed run 961a archive")
with tarfile.open(archive) as source:
    name = "receipt-evidence/positive.log"
    members = [entry for entry in source.getmembers() if entry.name == name]
    require(len(members) == 1 and members[0].isfile(), "missing, duplicate or non-file positive.log")
    with source.extractfile(members[0]) as contents:
        log = contents.read().decode()

late_control = one(r"A03 late_comments issue=ACME-1 [^\n]+ answered=(\S+) interval=4m1s$", log)
at_240 = (datetime.fromisoformat(late_control[1]) - timedelta(seconds=1)).isoformat()
changed_control = late_control[0].replace(late_control[1], at_240).replace("4m1s", "4m0s")
files_summary = one(rf"^    --- PASS: {ROOT_TEST}/files \([0-9.]+s\)$", log)

for old, new in (
    (files_summary[0], ""),
    ("A25 ACME-1 rejected wrong recipient", "A25 ACME-2 rejected wrong recipient"),
    ("worker starts=0 all descendants exited", "worker starts=1 all descendants exited"),
    (late_control[0], changed_control),
):
    require(old in log, f"missing fault injection anchor {old!r}")
    try:
        judge(log.replace(old, new, 1))
    except ValueError as error:
        print(f"Rejected altered record: {error}")
    else:
        raise SystemExit(f"the reader accepted the fault {new!r}")
for verdict in judge(log):
    print(verdict)
