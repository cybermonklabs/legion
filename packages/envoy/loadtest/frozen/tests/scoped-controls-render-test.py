import base64
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

from external_runner_fixture import check_receipt, pin_fixture


tools = Path(sys.argv[1]).resolve() if len(sys.argv) > 1 else Path(__file__).resolve().parent.parent
judge = tools / "inputs/step1-m9/scoped-controls/judge-control.py"
assert judge.is_file(), f"collect the canonical control judge first: {judge}"
with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    local = root / "tools"
    (local / "render").mkdir(parents=True)
    (local / "inputs").mkdir()
    shutil.copy2(tools / "render/step1.sh", local / "render/step1.sh")
    shutil.copytree(tools / "step1", local / "step1")
    external = root / "external"
    external.mkdir()
    remote = external / "legion-remote-test.sh"
    remote.write_text('''#!/usr/bin/env python3
import json
from pathlib import Path
import sys
args = sys.argv[1:]
out = Path(args[args.index("--out") + 1])
out.with_suffix(".job.json").write_text(json.dumps(args))
''')
    remote.chmod(0o755)
    bundle = pin_fixture(tools, local, remote)
    repo = root / "repo"
    source = repo / "packages/envoy/fixture_test.go"
    source.parent.mkdir(parents=True)
    source.write_text("package envoy\nfunc TestGoingRunsBacklinkCountDistinguishesPersonScope() {}\nfunc TestEveryStoredReadAnswersQOfItsReader() {}\n")
    for args in (("init", "-q"), ("add", "."), ("-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "render fixture")):
        result = subprocess.run(["/usr/bin/git", "-C", str(repo), *args], text=True, capture_output=True)
        assert result.returncode == 0, result.stdout + result.stderr
    result = subprocess.run(["/usr/bin/git", "-C", str(repo), "rev-parse", "HEAD"], text=True, capture_output=True)
    assert result.returncode == 0, result.stderr
    head = result.stdout.strip()
    controls = root / "controls.txt"
    controls.write_text("".join(f"{index} {name} {head}\n" for index, name in enumerate(("ckept-4", "ckept-6a", "ckept-6b"), 9)))
    env = {**os.environ, "FROZEN_REMOTE_TEST_DIR": str(bundle), "HEAD": head, "BASE": head, "REPO_GIT": str(repo / ".git"), "STEP1_CONTROLS": str(controls), "SCOPED_CONTROLS_JUDGE": str(judge)}
    for name, mutation in (("ckept-4", "omit-credential"), ("ckept-6a", "omit-scoped"), ("ckept-6b", "recorded-frame")):
        output = root / f"{name}.json"
        result = subprocess.run(["bash", str(local / "render/step1.sh"), name], text=True, capture_output=True, env={**env, "OUT": str(output)})
        assert result.returncode == 0, result.stdout + result.stderr
        check_receipt(output.with_suffix(".remote-test.receipt"), remote)
        args = json.loads(output.read_text())
        assert args[args.index("--ref") + 1] == head
        assert args[args.index("--artifacts") + 1] == "/work/out/scoped-controls"
        payload = args[args.index("--sh") + 1]
        payload = payload.split("<<'FROZEN_STEP1_JOB'\n", 1)[1].split("\nFROZEN_STEP1_JOB\n", 1)[0]
        encoded = payload.split("judge=", 1)[1].splitlines()[0]
        assert base64.b64decode(encoded) == judge.read_bytes(), "rendered judge differs from the collected judge"
        variables = subprocess.run(["bash", "-c", '\n'.join(payload.splitlines()[:3]) + '\nprintf "%s\\n%s\\n" "$mutation" "$selector"'], text=True, capture_output=True)
        assert variables.returncode == 0, variables.stderr
        actual_mutation, selector = variables.stdout.splitlines()
        assert actual_mutation == mutation
        wanted = "^TestEveryStoredReadAnswersQOfItsReader$" + ("/^first-frame$" if mutation == "recorded-frame" else "")
        assert selector == wanted, selector
    output = root / "missing.json"
    controls.write_text("")
    result = subprocess.run(["bash", str(local / "render/step1.sh"), "ckept-6a"], text=True, capture_output=True, env={**env, "OUT": str(output)})
    assert result.returncode != 0 and not output.exists(), result.stdout + result.stderr

print("PASS scoped-controls-render-test: separate control refs, exact judge payload, narrow recorded-frame selector, missing IDs refused")
