from hashlib import sha256
from pathlib import Path
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory


root = Path(__file__).resolve().parent
old = (root / "phase-owner-observed.sh").read_bytes()
if sha256(old).hexdigest() != "ef651a7c70ffeda00ff7211ff34f9081bf0078bd3261e122bdfe1c154a357e36":
    raise SystemExit("the original 961a command changed")
old = old.decode()
old_split = r'''parts = re.split(r"^=== RUN   TestStoppedArchitectAtTheBroker/(files|postgres)\s*$", log, flags=re.M)
'''
new_split = r'''summary = re.split(r"^--- PASS: TestStoppedArchitectAtTheBroker \([0-9.]+s\)$", log, flags=re.M)
if len(summary) != 2:
    raise SystemExit("expected one terminal TestStoppedArchitectAtTheBroker summary")
trace, terminal = summary
parts = re.split(r"^=== RUN   TestStoppedArchitectAtTheBroker/(files|postgres)[ \t]*$", trace, flags=re.M)
'''
old_loop = '''for backend, case in zip(parts[1::2], parts[2::2]):
    for check in (*checks, f"PASS: TestStoppedArchitectAtTheBroker/{backend}", f"{backend}: foreign registrar refused, native session"):
'''
new_loop = r'''for backend, case in zip(parts[1::2], parts[2::2]):
    verdict = rf"^    --- PASS: TestStoppedArchitectAtTheBroker/{backend} \([0-9.]+s\)$"
    if len(re.findall(verdict, terminal, flags=re.M)) != 1:
        raise SystemExit(f"{backend}: expected one PASS in the terminal summary")
    for check in (*checks, f"{backend}: foreign registrar refused, native session"):
'''
new = old
for before, after in ((old_split, new_split), (old_loop, new_loop)):
    if new.count(before) != 1:
        raise SystemExit("the log reader's exact edit anchor changed")
    new = new.replace(before, after, 1)


def judge(script, log):
    program = script.split("<<'PYSTORE'\n", 1)[1].split("\nPYSTORE\n", 1)[0]
    return subprocess.run([sys.executable, "-c", program, log], capture_output=True, text=True, check=False)


archive = root / "phase-owner-observed.tar.gz"
if sha256(archive.read_bytes()).hexdigest() != "b225bbc804082c0cef6defd41fc227ce4177cffa8b1250647d32ed1a49604526":
    raise SystemExit("the original 961a artifacts changed")
with tarfile.open(archive) as run:
    with run.extractfile("receipt-evidence/positive.log") as contents:
        archived_log = contents.read()
with TemporaryDirectory(prefix="task62-summary-") as tmp:
    log = Path(tmp) / "positive.log"
    log.write_bytes(archived_log)
    original = judge(old, log)
    if original.returncode != 1 or "files: 'PASS: TestStoppedArchitectAtTheBroker/files' count = 0" not in original.stderr:
        raise SystemExit(f"old reader did not reproduce the exact failure: {original.stderr}")
    for fault, expected in (
        (b"    --- PASS: TestStoppedArchitectAtTheBroker/files ", "files: expected one PASS in the terminal summary"),
        (b"    --- PASS: TestStoppedArchitectAtTheBroker/postgres ", "postgres: expected one PASS in the terminal summary"),
        (b"ACME-1 architect generation 2 waiting before pod clock advance", "files: 'waiting before pod clock advance' count = 0"),
        (b"ACME-2 architect generation 2 waiting before pod clock advance", "postgres: 'waiting before pod clock advance' count = 0"),
    ):
        if archived_log.count(fault) != 1:
            raise SystemExit(f"missing or repeated control anchor {fault!r}")
        log.write_bytes(archived_log.replace(fault, b"omitted-test-witness", 1))
        refusal = judge(new, log)
        if refusal.returncode != 1 or expected not in refusal.stderr:
            raise SystemExit(f"corrected reader missed {expected!r}: {refusal.stderr}")
        print(f"rejected {expected}")
    log.write_bytes(archived_log)
    accepted = judge(new, log)
    if accepted.returncode != 0:
        raise SystemExit(f"corrected reader rejected the original archive: {accepted.stderr}")
    print("corrected reader verified both original Go traces and terminal verdicts")

out = root / "phase-owner-observed-summary.sh"
if not out.exists():
    with out.open("x") as file:
        file.write(new)
elif out.read_text() != new:
    raise SystemExit("a different prepared variant already exists")
print(f"{sha256(new.encode()).hexdigest()} {out.name}")
