import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

from external_runner_fixture import check_receipt, pin_fixture

tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
cases = {
    "cdb": ("api", "^TestIssueReadCostDoesNotGrowWithTheIssue$"),
    "cdb-base": ("api", "^TestIssueReadCostDoesNotGrowWithTheIssue$"),
    "cdbcalls-2": ("api", "^TestIssueReadCostDoesNotGrowWithTheIssue$"),
    "ckept-1": ("refs", "^TestTheWorkerKeepsQOfRefs$/^insert$"),
    "ckept-2": ("api", "^(TestEveryStoredReadAnswersQOfItsReader|TestTheStoredReadAddsTheReadersPart)$"),
    "ckept-3": ("api", "^(TestEveryStoredReadAnswersQOfItsReader|TestTheStoredReadAddsTheReadersPart)$"),
    "ckept-5": ("refs", "^TestTheFillHoldsAtMostNPassesAcrossProcesses$"),
}
with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    local = root / "tools"
    (local / "render").mkdir(parents=True)
    (local / "inputs").mkdir()
    shutil.copy2(tools / "render/step1.sh", local / "render/step1.sh")
    external = root / "external"
    external.mkdir()
    remote = external / "legion-remote-test.sh"
    remote.write_text('''#!/usr/bin/env python3
import json
from pathlib import Path
import sys
args = sys.argv[1:]
assert "--go" not in args and "--sh" not in args
out = Path(args[args.index("--out") + 1])
out.with_suffix(".job.json").write_text(json.dumps(args))
''')
    remote.chmod(0o755)
    bundle = pin_fixture(tools, local, remote)
    repo = root / "repo"
    source = repo / "packages/envoy/fixture_test.go"
    source.parent.mkdir(parents=True)
    names = {name for _, selector in cases.values() for name in re.findall(r"\bTest[A-Z][A-Za-z0-9_]*", selector)}
    source.write_text("package envoy\n" + "".join(f"func {name}() {{}}\n" for name in sorted(names)))
    env = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(bundle), "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"}

    def git(*args):
        result = subprocess.run(["git", "-C", str(repo), *args], env=env, text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
        return result.stdout.strip()

    git("init", "-q")
    git("add", ".")
    git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "base fixture")
    base = git("rev-parse", "HEAD")
    git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--allow-empty", "-qm", "head fixture")
    head = git("rev-parse", "HEAD")
    controls = root / "controls.txt"
    controls.write_text("".join(f"{index} {name} {head}\n" for index, name in enumerate(cases) if name not in ("cdb", "cdb-base")))
    for mode, (package, selector) in cases.items():
        output = root / (mode + ".json")
        result = subprocess.run(["bash", str(local / "render/step1.sh"), mode], env={**env, "HEAD": head, "BASE": base, "REPO_GIT": str(repo / ".git"), "STEP1_CONTROLS": str(controls), "OUT": str(output)}, text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
        check_receipt(output.with_suffix(".remote-test.receipt"), remote)
        args = json.loads(output.read_text())
        assert args[args.index("--ref") + 1] == (base if mode == "cdb-base" else head), args
        assert args[args.index("--bazel") + 1] == f"//packages/envoy/internal/dispatch/{package}:{package}_test", args
        want_args = ["-test.run=" + selector, "-test.count=1", "-test.v"] + (["-test.parallel=1"] if mode in ("ckept-2", "ckept-3") else [])
        assert [args[index + 1] for index, word in enumerate(args) if word == "--test-arg"] == want_args, args
        assert not any(word.startswith("--postgres-") for word in args), args
    output = root / "wrong.json"
    result = subprocess.run(["bash", str(local / "render/step1.sh"), "unknown"], env={**env, "HEAD": head, "BASE": base, "OUT": str(output)}, text=True, capture_output=True)
    assert result.returncode != 0 and not output.exists(), result.stdout + result.stderr
    for missing in ("TestEveryStoredReadAnswersQOfItsReader", "TestTheStoredReadAddsTheReadersPart"):
        source.write_text("package envoy\n" + "".join(f"func {name}() {{}}\n" for name in sorted(names - {missing})))
        git("add", ".")
        git("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "missing-case fixture")
        incomplete = git("rev-parse", "HEAD")
        controls.write_text(f"2 ckept-2 {incomplete}\n3 ckept-3 {incomplete}\n")
        for mode in ("ckept-2", "ckept-3"):
            output = root / f"{mode}-missing-{missing}.json"
            result = subprocess.run(["bash", str(local / "render/step1.sh"), mode], env={**env, "HEAD": head, "BASE": base, "REPO_GIT": str(repo / ".git"), "STEP1_CONTROLS": str(controls), "OUT": str(output)}, text=True, capture_output=True)
            assert result.returncode != 0 and not output.exists(), result.stdout + result.stderr
            assert f"names tests that {incomplete} does not hold: {missing}" in result.stderr, result.stdout + result.stderr

print("PASS step1-native-render-test: exact labels and selectors/count/verbosity, base/head/control refs, either missing witness and unknown mode refused")
