import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
conf = (tools / "params-frozen.conf").read_text()
expect = [json.loads(line.removeprefix("# EXPECT ")) for line in conf.splitlines() if line.startswith("# EXPECT ")]
observed = [json.loads(line.removeprefix("# OBSERVED ")) for line in conf.splitlines() if line.startswith("# OBSERVED ")]
records = {record["control"]: record for record in expect}
history = {record["control"]: record for record in observed}
assert len(records) == len(expect), "a control has more than one active expectation"
assert history["step1-ckept-3"]["line"] == "backlink_read_parts_test.go: GET /api/v1/issues/BRK-1 as a answers 5, want its Q, 3 (Q(NULL) = 2): off by +2"
assert "20261225T192818Z-920def2d9bd1-2bc1" in history["step1-ckept-3"]["from"]
API = "TestEveryStoredReadAnswersQOfItsReader"
PARTS = "TestTheStoredReadAddsTheReadersPart"
WORKER = "TestTheWorkerKeepsQOfRefs"
DEFINITION = "ab" * 32


def worker_log():
    actor = "Origin:<nil> Owner:<nil> Service:<nil> Project:<nil> Act:<nil> Proven:false Credential:<nil> Viewer:<nil>"
    messages = [f"definition {DEFINITION} stores ACME-4's parts map[:0], want map[:1] from the oracle's public, author, whole-credential and scoped-author bindings"]
    for kind, identity in (("user", "alice"), ("user", "bob"), ("user", "carol"), ("", "")):
        messages.append(f"the stored read of ACME-4 for {{Kind:{kind} ID:{identity} {actor}}} under definition {DEFINITION} answers the stored count 0, want the stored count Q(a) = 1")
    return f"=== RUN   {WORKER}\n=== RUN   {WORKER}/insert\n" + "".join(f"    backlink_worker_test.go:229: {message}\n" for message in messages) + f"--- FAIL: {WORKER}/insert (0.01s)\n--- FAIL: {WORKER} (0.02s)\n"


def count_log(control):
    public_only = control == "step1-ckept-2"
    counts = {
        "BRK-1": {"a": 4, "bob": 2, "c": 4, "c-prime": 3, "restricted": 2, "service": 3, "person-scoped": 4, "without-person-scope": 3},
        "BRK-2": {"a": 3, "bob": 2, "c": 3, "c-prime": 3, "restricted": 2, "service": 3, "person-scoped": 3, "without-person-scope": 3},
    }
    lines = [f"=== RUN   {API}"]
    routes = (
        ("sql-reader-person-scope", "the SQL stored reader", ("person-scoped", "without-person-scope"), 499),
        ("v1-no-form", "GET /api/v1/issues/{issue}", tuple(counts["BRK-1"]), 529),
        ("v1-stored-or-live", "GET /api/v1/issues/{issue}?referenced_by_count=stored_or_live", tuple(counts["BRK-1"]), 529),
        ("v1-stored", "GET /api/v1/issues/{issue}?referenced_by_count=stored", tuple(counts["BRK-1"]), 529),
        ("v2-count", "GET /api/v2/issues/{issue}?include=referenced_by_count", tuple(counts["BRK-1"]), 529),
        ("first-frame", "the first frame of {issue}", ("a", "bob", "c", "c-prime", "person-scoped", "without-person-scope"), 556),
    )
    for stage, what, readers, lineno in routes:
        lines.append(f"=== RUN   {API}/{stage}")
        for issue in counts:
            got = 2 if public_only else {"BRK-1": 6, "BRK-2": 4}[issue]
            for reader in readers:
                want = counts[issue][reader]
                if got != want:
                    lines.append(f"    backlink_read_parts_test.go:{lineno}: {what.format(issue=issue)} as {reader} answers {got}, want its Q, {want} (Q(NULL) = 2): off by {got - want:+d}")
        lines.append(f"--- FAIL: {API}/{stage} (0.01s)")
    lines.extend((
        f"=== RUN   {API}/one-read-of-the-count",
        "    backlink_read_parts_test.go:580: the statements that carried the stored read, and the reads that sent each:",
    ))
    public_readers = ("a", "bob", "c", "c-prime", "service", "person-scoped", "without-person-scope")
    coverage = {
        "the issue's row with progress, to a reader who may not": [f"{route} as restricted" for route in ("v1-no-form", "v1-stored-or-live", "v1-stored") for _ in range(2)],
        "the issue's row with progress, to a reader who may see every row": [f"{route} as {reader}" for route in ("v1-no-form", "v1-stored-or-live", "v1-stored") for _ in range(2) for reader in public_readers],
        "the issue's row, to a reader who may not": ["v2-count as restricted"] * 2,
        "the issue's row, to a reader who may see every row": [f"v2-count as {reader}" for _ in range(2) for reader in public_readers],
        "the stored read alone": ["sql-reader as person-scoped"] * 2 + ["sql-reader as without-person-scope"] * 2 + [f"first-frame as {reader}" for reader in ("a", "bob", "c", "c-prime", "person-scoped", "without-person-scope") for _ in range(2)],
    }
    for name, readers in sorted(coverage.items()):
        lines.append(f"        {name}: " + ", ".join(readers))
    lines.extend((f"--- PASS: {API}/one-read-of-the-count (0.01s)", f"--- FAIL: {API} (0.02s)", f"=== RUN   {PARTS}"))
    parts_rows = (
        ("author", "BRK-1", 2, "alice", 3, 4, 172),
        ("other-reader", "BRK-1", 2, "bob", 2, 4, 175),
        ("no-credential", "BRK-1", 2, "nobody", 2, 4, 178),
        ("proved-session", "BRK-1", 2, "session", 3, 4, 181),
        ("proved-session", "BRK-1", 2, "bob", 2, 4, 189),
        ("authors-own-constraint", "BRK-3", 1, "alice", 2, 2, 215),
        ("authors-own-constraint", "BRK-3", 1, "bob", 1, 2, 217),
        ("authors-own-constraint", "BRK-3", 1, "nobody", 1, 2, 217),
        ("authors-own-constraint", "BRK-3", 1, "session", 1, 2, 217),
    )
    for stage in ("author", "other-reader", "no-credential", "proved-session", "authors-own-constraint"):
        lines.append(f"=== RUN   {PARTS}/{stage}")
        failed = False
        for row_stage, issue, public, reader, want, all_got, lineno in parts_rows:
            if row_stage != stage:
                continue
            got = public if public_only else all_got
            if got != want:
                failed = True
                for form in ("", "stored", "stored_or_live"):
                    lines.append(f'    backlink_read_parts_test.go:{lineno}: {reader}\'s read of {issue} in the form "{form}" answers {got}, want {want}, its own live count: Q(NULL) = {public} plus its part')
        lines.append(f"--- {'FAIL' if failed else 'PASS'}: {PARTS}/{stage} (0.01s)")
    lines.append(f"--- FAIL: {PARTS} (0.02s)")
    return "\n".join(lines) + "\n"


def go_framed(text):
    lines = []
    for line in text.splitlines():
        if line.startswith(("=== ", "--- ")):
            line = "\x16" + line
        elif ".go:" in line and "the statements that carried the stored read" not in line:
            line = "\x0f" + line + "\x0e"
        lines.append(line)
    return "\n".join(lines) + "\n"


with tempfile.TemporaryDirectory() as directory:
    run = Path(directory) / "run"
    (run / "ends").mkdir(parents=True)
    (run / "keep").mkdir()
    (run / "run.conf").write_text(conf)
    entries = []
    logs = {"step1-ckept-1": worker_log(), "step1-ckept-2": count_log("step1-ckept-2"), "step1-ckept-3": count_log("step1-ckept-3")}
    for name, mutation in (("ckept-4", "omit-credential"), ("ckept-6a", "omit-scoped"), ("ckept-6b", "recorded-frame")):
        logs["step1-" + name] = f"SCOPED-CONTROL mutation={mutation} tree={'1' * 40}\nSCOPED-CONTROL-VERDICT mutation={mutation} status=MATCH\n"
    for name, text in logs.items():
        job = "fixture-" + name
        entries.append({"id": name, "job": job})
        (run / "ends" / f"{job}.json").write_text("{}\n")
        (run / "keep" / job).mkdir()
        (run / "keep" / job / "pod.log").write_text(text)
    (run / "submitted.jsonl").write_text("".join(json.dumps(entry) + "\n" for entry in entries))

    def judge():
        return subprocess.run(["bash", str(tools / "analyze/controls.sh"), str(run)], text=True, capture_output=True, env={**os.environ, "FROZEN": str(tools)})

    def rejected(name, text):
        path = run / "keep" / ("fixture-" + name) / "pod.log"
        original = path.read_text()
        path.write_text(text)
        result = judge()
        assert result.returncode == 1 and f"MATCH {name} " not in result.stdout, result.stdout + result.stderr
        path.write_text(original)

    result = judge()
    assert result.returncode == 0, result.stdout + result.stderr
    assert result.stdout.count("\nMATCH ") + result.stdout.startswith("MATCH ") == 6, result.stdout
    for name in ("step1-ckept-1", "step1-ckept-2", "step1-ckept-3"):
        path = run / "keep" / ("fixture-" + name) / "pod.log"
        original = path.read_text()
        framed = go_framed(original)
        path.write_text(framed)
        assert judge().returncode == 0
        path.write_text(original)
        rejected(name, framed + "\x16=== NAME  " + (WORKER + "/insert" if name.endswith("1") else API + "/v1-no-form") + "\n\x0f    helper.go:1: another assertion\x0e\n")
        rejected(name, framed.replace("\x0e", "", 1))
        rejected(name, framed.replace("\x0f", "", 1))
        rejected(name, framed.replace("\x0f", "\x1b\x0f", 1))
        rejected(name, framed.replace("\x0e", "\x1b\x0e", 1))
        rejected(name, framed.replace("\x0f", "\x0f\x0f", 1))
        rejected(name, framed.replace("want map[:1]", "want map[:2]") if name.endswith("1") else framed.replace("want its Q, 4", "want its Q, 5"))
        rejected(name, framed.replace("ID:alice", "ID:mallory") if name.endswith("1") else framed.replace(" as a ", " as bob "))
        answered = "2" if name.endswith("2") else "6"
        rejected(name, framed.replace("stored count 0", "stored count \x0f0\x0e") if name.endswith("1") else framed.replace(f"answers {answered},", f"answers \x0f{answered}\x0e,"))
        for assertion in (line for line in framed.splitlines() if line.startswith("\x0f")):
            rejected(name, framed.replace(assertion + "\n", "", 1))
            rejected(name, framed + assertion + "\n")
        rejected(name, framed.replace("\x16=== RUN", "\x1b\x16=== RUN", 1))
        rejected(name, framed.replace("\x16--- FAIL:", "\x1b\x16--- FAIL:", 1))
        escaped = framed + "a log message with escaped Go markers: \x1b\x0f \x1b\x0e \x1b\x16 \x1b\x1b\n"
        path.write_text(escaped)
        assert judge().returncode == 0
        path.write_text(original)
        if name == "step1-ckept-3":
            rejected(name, framed + f"\x16=== NAME  {API}/v1-no-form\n\x0f    backlink_read_parts_test.go:530: v1-no-form as a reads the stored counts by a statement that does not hold the stored read's text once and name them nowhere else:\n        select pg_catalog.sum(c.count) from public.issue_backlink_counts c\x0e\n")
        rejected(name, original + "--- FAIL: TestSomethingElse (0.01s)\n")
        rejected(name, original + "=== NAME  " + (WORKER if name.endswith("1") else API) + "\n    helper.go:1: another assertion\n")
        rejected(name, original.replace("--- FAIL:", "--- PASS:"))
        assertion = next(line for line in original.splitlines() if ".go:" in line)
        rejected(name, original.replace(assertion + "\n", "", 1))
        rejected(name, original + assertion + "\n")
        for frame in ("=== RUN ", "--- FAIL:", "--- PASS:"):
            line = next((line for line in original.splitlines() if line.startswith(frame)), None)
            if line is not None:
                rejected(name, original.replace(line + "\n", "", 1))
                rejected(name, original + line + "\n")
    original = logs["step1-ckept-1"]
    for old, new in (("Count:0", "Count:2"), ("stored count 0", "stored count 2"), ("ID:alice", "ID:mallory"), ("map[:0]", "map[:2]"), ("/insert", "/delete")):
        if old in original:
            rejected("step1-ckept-1", original.replace(old, new))
    rejected("step1-ckept-1", original.replace(DEFINITION, "cd" * 32, 1))
    rejected("step1-ckept-1", original + f"--- FAIL: {WORKER}/insert (0.01s)\n")
    for name in ("step1-ckept-2", "step1-ckept-3"):
        original = logs[name]
        for old, new in (("as a answers", "as c-prime answers"), ("want its Q, 4", "want its Q, 5"), ("answers 2,", "answers 1,")):
            if old in original:
                rejected(name, original.replace(old, new))
        rejected(name, original + f"=== NAME  {API}/one-read-of-the-count\n    backlink_read_parts_test.go:568: no read sent the issue's row, to a reader who may not\n--- FAIL: {API}/one-read-of-the-count (0.01s)\n")
        rejected(name, original + f"=== NAME  {API}/v1-no-form\n    backlink_read_parts_test.go:530: read the parts of the reader bound as : ERROR: invalid input syntax for type json (SQLSTATE 22P02)\n")
        file, message = history[name]["line"].split(": ", 1)
        rejected(name, f"--- FAIL: {API} (0.01s)\n    {file}:421: {message}\n")
        for evidence in (
            "panic: count control stopped\n",
            "fatal error: runtime failed\n",
            "ERROR: could not determine data type of parameter $3 (SQLSTATE 42P18)\n",
            "signal: aborted\n",
            "test timed out after 5m\n",
        ):
            rejected(name, original + evidence)
        for stage in ("sql-reader-person-scope", "v1-no-form", "v1-stored-or-live", "v1-stored", "v2-count", "first-frame"):
            rejected(name, original.replace(f"--- FAIL: {API}/{stage}", f"--- PASS: {API}/{stage}"))
            rejected(name, original.replace(f"--- FAIL: {API}/{stage}", f"--- SKIP: {API}/{stage}"))
        for stage in ("author", "other-reader", "no-credential", "proved-session", "authors-own-constraint"):
            terminal = f"--- {'PASS' if name.endswith('2') and stage in ('other-reader', 'no-credential') else 'FAIL'}: {PARTS}/{stage} (0.01s)\n"
            rejected(name, original.replace(terminal, "", 1))
            rejected(name, original + terminal)
        marker = next(line for line in original.splitlines() if "the statements that carried the stored read" in line)
        rejected(name, original.replace(marker + "\n", "", 1))
        coverage_lines = [line for line in original.splitlines() if line.startswith("        the ")]
        for coverage in coverage_lines:
            rejected(name, original.replace(coverage + "\n", "", 1))
            rejected(name, original + coverage + "\n")
            rejected(name, original.replace(coverage, coverage.rsplit(": ", 1)[0] + ": ", 1))
            rejected(name, original.replace(coverage, coverage.replace(" as ", " for ", 1), 1))
        rejected(name, original + "=== NAME  " + API + "/v1-no-form\n" + coverage_lines[0] + "\n")
        rejected(name, original + "        the unexpected stored statement: v1-no-form as a\n")
        witness = "alice" if name.endswith("2") else "bob"
        witness_line = next(line for line in original.splitlines() if f"{witness}'s read of BRK-3" in line)
        rejected(name, original.replace(witness_line, witness_line.replace("answers 1, want 2", "answers 0, want 2").replace("answers 2, want 1", "answers 3, want 1"), 1))
        rejected(name, original.replace(witness_line, witness_line.replace("BRK-3", "BRK-2"), 1))
        legacy = "\n".join(
            line for line in original.splitlines()
            if PARTS not in line and "'s read of BRK-" not in line and "the SQL stored reader as " not in line
            and "the first frame of BRK-" not in line and "?referenced_by_count=stored" not in line
        ) + "\n"
        rejected(name, legacy)
    for name in ("step1-ckept-4", "step1-ckept-6a", "step1-ckept-6b"):
        rejected(name, logs[name].replace("status=MATCH", "status=FAIL"))

print("PASS kept-controls-test: exact worker and shared-membership faults, raw Go frames, complete routes and single-author witnesses")
