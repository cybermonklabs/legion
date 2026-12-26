#!/usr/bin/env python3
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import select
import shutil
import signal
import subprocess
import sys
import tempfile


HERE = Path(__file__).resolve().parent
BUILD_LOG = b"".join(f"build evidence {i:03d}\n".encode() for i in range(1, 102))
BUILD_BEP = b'{"id":{"targetConfigured":{"label":"//fixture:omitted"}},"aborted":{"reason":"ANALYSIS_FAILURE"}}\n'
TEST_LOG = b"test evidence\n"
TEST_BEP = b'{"testSummary":{"overallStatus":"FAILED"}}\n'
CANARY = b"A57_UNRELATED_CREDENTIAL_CANARY_DO_NOT_PUBLISH"
IDENTITY_ERROR = "head, input pin, input archive digest or runner Job UID is unavailable or inconsistent"
MISSING_RECEIPT = "absent pre-test build receipt"


class MissingPreTestReceipt(AssertionError):
    pass


class IdentityRejectionMissing(AssertionError):
    pass


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def named(name):
    return bool(re.fullmatch(r"[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*", name)) and all(
        part not in {".", ".."} for part in name.split("/")
    )


def stub_store(args):
    root = Path(os.environ["STUB_STORE_ROOT"])
    objects = root / "objects"
    objects.mkdir(parents=True, exist_ok=True)
    with (root / "calls.jsonl").open("a") as calls:
        calls.write(json.dumps(args) + "\n")
    if len(args) == 3 and args[0] == "put" and named(args[2]):
        source, name = Path(args[1]), args[2]
        original = Path(os.environ["FIXTURE_ROOT"]) / "out" / name.rsplit("/", 1)[1]
        observation = {
            "source": str(source), "object": name, "regular": source.is_file(),
            "symlink": source.is_symlink(), "sha256": sha(source.read_bytes()),
        }
        if original.is_file() and name.rsplit("/", 1)[1] != "receipt.json":
            observation.update(original_sha256=sha(original.read_bytes()),
                               independent_inode=not os.path.samestat(source.stat(), original.stat()))
        with (root / "upload-observations.jsonl").open("a") as observations:
            observations.write(json.dumps(observation) + "\n")
        if name == os.environ.get("STUB_FAIL_NAME"):
            sys.stdout.buffer.write(b"partial store response\x00\n")
            sys.stderr.buffer.write(b"injected store refusal\n")
            return 23
        if not source.is_file():
            print("rt-store: no readable file", file=sys.stderr)
            return 1
        dest = objects / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, dest.with_name(dest.name + ".part"))
        dest.with_name(dest.name + ".part").replace(dest)
        print(f"stored {name} sha256 {sha(dest.read_bytes())}")
        return 0
    if len(args) == 2 and args[0] == "list" and (not args[1] or named(args[1].rstrip("/"))):
        for path in sorted(objects.rglob("*")):
            if path.is_file() and path.relative_to(objects).as_posix().startswith(args[1]):
                print(path.relative_to(objects).as_posix())
        return 0
    if len(args) == 3 and args[0] == "get" and named(args[1]):
        source, dest = objects / args[1], Path(args[2])
        if not source.is_file():
            print("rt-store: requested object absent", file=sys.stderr)
            return 1
        shutil.copyfile(source, dest)
        print(f"got {args[1]} sha256 {sha(dest.read_bytes())}")
        return 0
    print("usage: rt-store put <file> <name> | list <prefix> | get <name> <file>", file=sys.stderr)
    return 2


def get_object(stub, env, name, dest):
    result = subprocess.run([str(stub), "get", name, str(dest)], env=env, capture_output=True)
    outcome = {"returncode": result.returncode,
               "stdout_base64": base64.b64encode(result.stdout).decode("ascii"),
               "stderr_base64": base64.b64encode(result.stderr).decode("ascii")}
    dest.with_name(dest.name + ".get.json").write_text(json.dumps(outcome) + "\n")
    if (name == "ci-step/build/receipt.json" and result.returncode == 1
            and result.stdout == b"" and result.stderr == b"rt-store: requested object absent\n"):
        raise MissingPreTestReceipt(MISSING_RECEIPT)
    require(result.returncode == 0, f"independent get failed for {name}: {result.stderr!r}")
    return dest.read_bytes()


def inspect_build(root, stub, env):
    read = root / "independent-read"
    read.mkdir(exist_ok=True)
    receipt = json.loads(get_object(stub, env, "ci-step/build/receipt.json", read / "receipt.json"))
    require(receipt["status"] == "complete", "build checkpoint incomplete before test")
    require(receipt["raw_exit"] == int(env["FIXTURE_BUILD_RC"]), "receipt rewrote raw build exit")
    require(receipt["identity"]["actual_head"] == "c" * 40, "actual head lost")
    require(receipt["identity"]["input_pin"] == env["FIXTURE_INPUT_PIN"], "input pin lost")
    require(receipt["identity"]["input_archive_sha256"] == sha(b"fixture route archive\n"), "archive identity lost")
    require(receipt["identity"]["input_manifest_sha256"] == sha((root / "input/SHA256SUMS").read_bytes()), "manifest identity lost")
    require(receipt["identity"]["run"]["job_uid"] == "fixture-job-uid", "run identity lost")
    files = {entry["name"]: entry for entry in receipt["files"]}
    require(set(files) == {"build.log", "build.json", "steps.tsv"}, "wrong build allowlist")
    for name, entry in files.items():
        data = get_object(stub, env, entry["object"], read / name)
        require(entry["sha256"] == sha(data) and entry["bytes"] == len(data), f"wrong hash or size for {name}")
        require(entry["store"]["returncode"] == 0, f"raw store failure for {name}")
    require((read / "build.log").read_bytes() == BUILD_LOG, "full 101-line build log not retained")
    require((read / "build.json").read_bytes() == BUILD_BEP, "full build BEP not retained")
    steps = (read / "steps.tsv").read_text()
    require("build\texit " in steps and "test\tstart\t" not in steps, "steps snapshot was taken after test started")
    return receipt


def inspect_test(root, stub, env, incomplete=False):
    read = root / "independent-test-read"
    read.mkdir()
    receipt = json.loads(get_object(stub, env, "ci-step/test/receipt.json", read / "receipt.json"))
    require(receipt["status"] == ("incomplete" if incomplete else "complete"), "unexpected test checkpoint completeness")
    require(receipt["raw_exit"] == int(env["FIXTURE_TEST_RC"]), "receipt rewrote raw test exit")
    files = {entry["name"]: entry for entry in receipt["files"]}
    require(set(files) == {"test.log", "bep.json", "steps.tsv"}, "wrong test allowlist")
    for name, entry in files.items():
        data = get_object(stub, env, entry["object"], read / name)
        require(data == (root / "out" / name).read_bytes(), f"full test evidence not retained: {name}")
        require(entry["sha256"] == sha(data) and entry["bytes"] == len(data), f"wrong test hash or size: {name}")
        require(entry["store"]["returncode"] == 0, f"test store failed: {name}")
    require("test\texit " in (read / "steps.tsv").read_text(), "test snapshot precedes test completion")


def observe_before_test():
    root = Path(os.environ["FIXTURE_ROOT"])
    try:
        inspect_build(root, Path(os.environ["RT_STORE"]), dict(os.environ))
    except (AssertionError, KeyError, OSError, ValueError) as error:
        (root / "ordering-violation.json").write_text(json.dumps({
            "type": type(error).__name__, "message": str(error),
        }) + "\n")
    (root / "test-started").write_text("test invoked\n")
    return 0


def barrier():
    os.write(int(os.environ["A57_READY_FD"]), b"R")
    require(os.read(int(os.environ["A57_RELEASE_FD"]), 1) == b"G", "barrier released without permission")
    return 0


def shell_function(source, name):
    lines = source.splitlines(keepends=True)
    start = next(i for i, line in enumerate(lines) if line.startswith(name + "() {"))
    end = next(i for i in range(start + 1, len(lines)) if lines[i] == "}\n")
    return "".join(lines[start:end + 1])


def shell_block(source, first, last):
    start = source.index(first + "\n")
    end = source.index(last + "\n", start) + len(last) + 1
    return source[start:end]


def fixture_source(source, control):
    flow = shell_block(source, "step build run_build", 'checkpoint test "$test_rc"')
    if control == "bypass":
        flow = "".join(line for line in flow.splitlines(keepends=True) if not line.startswith("checkpoint "))
    elif control == "late":
        require('checkpoint build "$build_rc"\n' in flow, "no build checkpoint to move")
        flow = flow.replace('checkpoint build "$build_rc"\n', "") + 'checkpoint build "$build_rc"\n'
    return """#!/usr/bin/env bash
set -uo pipefail
head=cccccccccccccccccccccccccccccccccccccccc
actual_head=$FIXTURE_ACTUAL_HEAD
input_pin=$FIXTURE_INPUT_PIN
in=$FIXTURE_ROOT/input
out=$FIXTURE_ROOT/out
facts=()
: >"$out/steps.tsv"
""" + "\n".join(shell_function(source, name) for name in ("fact", "step", "checkpoint")) + """
run_build() {
    cat "$FIXTURE_ROOT/build-fixture.log"
    if [[ ${FIXTURE_MISSING_BEP:-0} != 1 && ${FIXTURE_SYMLINK:-0} != 1 ]]; then cp "$FIXTURE_ROOT/build-fixture.json" "$out/build.json"; fi
    return "$FIXTURE_BUILD_RC"
}
run_test() {
    if [[ ${FIXTURE_OBSERVE:-0} == 1 ]]; then python3 "$FIXTURE_PROOF" --observe-before-test; fi
    if [[ ${FIXTURE_BARRIER:-0} == 1 ]]; then python3 "$FIXTURE_PROOF" --barrier; fi
    printf 'test evidence\\n'
    printf '{"testSummary":{"overallStatus":"FAILED"}}\\n' >"$out/bep.json"
    return "$FIXTURE_TEST_RC"
}
""" + flow + shell_block(source, "if [[ $build_rc != 0 ]]; then", "fi") + """
printf '%s\\t%s\\t%s\\n' "$build_rc" "$test_rc" "$job_rc" >"$FIXTURE_ROOT/raw-exits.tsv"
exit "$job_rc"
"""


def prepare_case(root, source, build, test, control="none", missing=False, failure=None, observe=False, held=False, no_store=False, symlink=False, identity=None):
    root.mkdir()
    (root / "input").mkdir()
    (root / "out").mkdir()
    helper = (HERE / "checkpoint.py").read_text()
    if control == "identity-rejection":
        rejection = '        errors.append({"error": "' + IDENTITY_ERROR + '"})'
        require(helper.count(rejection) == 1, "identity rejection mutation anchor is not unique")
        helper = helper.replace(rejection, "        pass")
    (root / "input/checkpoint.py").write_text(helper)
    (root / "input/route").write_bytes(b"fixture route archive\n")
    manifest = f"{sha((root / 'input/checkpoint.py').read_bytes())}  checkpoint.py\n"
    (root / "input/SHA256SUMS").write_text(manifest)
    (root / "build-fixture.log").write_bytes(BUILD_LOG)
    (root / "build-fixture.json").write_bytes(BUILD_BEP)
    (root / "out/credential-canary").write_bytes(CANARY)
    (root / "out/unrelated-directory").mkdir()
    (root / "out/unrelated-directory/canary").write_bytes(CANARY)
    if symlink:
        (root / "out/build.json").symlink_to(root / "out/credential-canary")
    stub = root / "rt-store"
    stub.write_text("#!/usr/bin/env python3\nimport os, sys\nos.execv(" + repr(sys.executable) + ", [" + repr(sys.executable) + ", " + repr(str(Path(__file__).resolve())) + ", '--stub-store', *sys.argv[1:]])\n")
    stub.chmod(0o700)
    fixture = root / "fixture.sh"
    fixture.write_text(fixture_source(source, control))
    env = {"PATH": os.environ["PATH"], "LC_ALL": "C", "HOME": str(root)}
    env.update({
        "FIXTURE_ROOT": str(root), "FIXTURE_PROOF": str(Path(__file__).resolve()),
        "FIXTURE_BUILD_RC": str(build), "FIXTURE_TEST_RC": str(test),
        "FIXTURE_ACTUAL_HEAD": "c" * 40,
        "FIXTURE_INPUT_PIN": "route=fixture/route.tar.gz#1@" + sha(b"fixture route archive\n"),
        "FIXTURE_MISSING_BEP": str(int(missing)), "FIXTURE_OBSERVE": str(int(observe)),
        "FIXTURE_BARRIER": str(int(held)), "STUB_STORE_ROOT": str(root / "store"),
        "FIXTURE_SYMLINK": str(int(symlink)),
        "RT_STORE": str(stub), "RT_INPUTS": str(root / "input"),
        "PROOF_JOB_NAME": "fixture-job", "PROOF_JOB_UID": "fixture-job-uid",
        "PROOF_POD_NAME": "fixture-pod", "PROOF_POD_UID": "fixture-pod-uid",
        "PROOF_NAMESPACE": "fixture-namespace", "PROOF_IMAGE": "fixture-image@sha256:" + "a" * 64,
        "A57_CREDENTIAL_CANARY": CANARY.decode(),
    })
    if failure:
        env["STUB_FAIL_NAME"] = failure
    if no_store:
        env.pop("RT_STORE", None)
    if identity == "head":
        env["FIXTURE_ACTUAL_HEAD"] = "d" * 40
    elif identity == "input-pin":
        env["FIXTURE_INPUT_PIN"] = ""
    elif identity == "job-uid":
        env.pop("PROOF_JOB_UID")
    elif identity == "archive-digest":
        env["FIXTURE_INPUT_PIN"] = "route=fixture/route.tar.gz#1@" + "0" * 64
    return fixture, stub, env


def assert_allowlist(root):
    objects = root / "store/objects"
    if objects.exists():
        allowed = {f"ci-step/{stage}/{name}" for stage, names in (
            ("build", ("build.log", "build.json", "steps.tsv", "receipt.json")),
            ("test", ("test.log", "bep.json", "steps.tsv", "receipt.json")),
        ) for name in names}
        for path in objects.rglob("*"):
            if path.is_file():
                require(path.relative_to(objects).as_posix() in allowed, f"unallowlisted upload: {path}")
                require(CANARY not in path.read_bytes(), "credential or unrelated canary published")
    calls_path = root / "store/calls.jsonl"
    if calls_path.exists():
        puts = [json.loads(line) for line in calls_path.read_text().splitlines() if json.loads(line)[0] == "put"]
        if not puts:
            return
        for stage in ("build", "test"):
            names = [call[2] for call in puts if call[2].startswith(f"ci-step/{stage}/")]
            if names:
                require(names[-1] == f"ci-step/{stage}/receipt.json", f"{stage} receipt not published last")
        for call in puts:
            require(Path(call[1]).is_file() and not Path(call[1]).is_symlink(), "non-regular upload source")
            _, stage, leaf = call[2].split("/")
            require(Path(call[1]) == root / "out/checkpoints" / stage / leaf, "upload did not use frozen checkpoint copy")
        observations = [json.loads(line) for line in (root / "store/upload-observations.jsonl").read_text().splitlines()]
        require(len(observations) == len(puts), "missing upload-time observation")
        for call, observation in zip(puts, observations):
            require(observation["source"] == call[1] and observation["object"] == call[2], "upload observation names changed")
            require(observation["regular"] and not observation["symlink"], "upload-time source was not regular")
            require(observation["sha256"] == sha(Path(call[1]).read_bytes()), "frozen upload source changed after put")
            if not call[2].endswith("/receipt.json"):
                require(observation["independent_inode"], "checkpoint upload aliases original evidence")
                require(observation["sha256"] == observation["original_sha256"], "snapshot did not retain original bytes at put")


def assert_originals(root, missing=False, symlink=False, test_finished=True):
    require((root / "build-fixture.log").read_bytes() == BUILD_LOG, "original synthetic build log changed")
    require((root / "build-fixture.json").read_bytes() == BUILD_BEP, "original synthetic build BEP changed")
    require((root / "out/build.log").read_bytes() == BUILD_LOG, "checkpoint changed original build log")
    if missing:
        require(not (root / "out/build.json").exists(), "checkpoint fabricated the missing original BEP")
    if symlink:
        require((root / "out/build.json").is_symlink(), "checkpoint replaced the original BEP symlink")
        require((root / "out/credential-canary").read_bytes() == CANARY, "checkpoint changed the unrelated canary")
    if not missing and not symlink:
        require((root / "out/build.json").read_bytes() == BUILD_BEP, "checkpoint changed original build BEP")
    if test_finished:
        require((root / "out/test.log").read_bytes() == TEST_LOG, "checkpoint changed original test log")
        require((root / "out/bep.json").read_bytes() == TEST_BEP, "checkpoint changed original test BEP")


def inspect_identity_rejection(root, stub, env, identity):
    for stage, raw in (("build", env["FIXTURE_BUILD_RC"]), ("test", env["FIXTURE_TEST_RC"])):
        receipt = json.loads(get_object(stub, env, f"ci-step/{stage}/receipt.json", root / f"identity-{stage}.json"))
        if receipt["status"] != "incomplete":
            raise IdentityRejectionMissing(f"{stage}: {identity} identity rejection disabled")
        require(receipt["errors"] == [{"error": IDENTITY_ERROR}], f"{identity}: wrong identity error")
        require(receipt["raw_exit"] == int(raw), f"{identity}: raw {stage} exit changed")
        actual = receipt["identity"]
        require(actual["actual_head"] == env["FIXTURE_ACTUAL_HEAD"] and actual["expected_head"] == "c" * 40, "head evidence changed")
        require(actual["input_pin"] == env["FIXTURE_INPUT_PIN"], "invalid input pin was hidden")
        require(actual["input_archive_sha256"] == sha(b"fixture route archive\n"), "actual archive digest changed")
        require(actual["run"]["job_uid"] == env.get("PROOF_JOB_UID"), "absent Job UID was hidden")
        require(all(entry["status"] == "present" and entry["store"]["returncode"] == 0 for entry in receipt["files"]), "identity case failed for a payload reason")
        outcome = json.loads((root / f"out/checkpoints/{stage}/receipt-store.json").read_text())
        require(outcome["returncode"] == 0, "identity case receipt was not stored")


def run_case(base, source, name, build, test, expected, **options):
    root = base / name
    fixture, stub, env = prepare_case(root, source, build, test, **options)
    result = subprocess.run(["bash", str(fixture)], env=env, capture_output=True, timeout=20)
    (root / "console.stdout").write_bytes(result.stdout)
    (root / "console.stderr").write_bytes(result.stderr)
    require(result.returncode == expected, f"{name}: exit {result.returncode}, expected {expected}; {result.stderr!r}")
    require((root / "raw-exits.tsv").read_text() == f"{build}\t{test}\t{expected}\n", f"{name}: raw exits rewritten")
    steps = (root / "out/steps.tsv").read_text()
    require("test\tstart\t" in steps, f"{name}: test skipped")
    assert_allowlist(root)
    assert_originals(root, missing=options.get("missing"), symlink=options.get("symlink"))
    if options.get("observe"):
        require((root / "test-started").read_text() == "test invoked\n", f"{name}: pre-test observer did not finish")
        violation = root / "ordering-violation.json"
        if violation.exists():
            error = json.loads(violation.read_text())
            require(error == {"type": "MissingPreTestReceipt", "message": MISSING_RECEIPT},
                    f"{name}: observer failed for a different reason: {error}")
            outcome = json.loads((root / "independent-read/receipt.json.get.json").read_text())
            require(outcome == {"returncode": 1, "stdout_base64": "",
                                "stderr_base64": base64.b64encode(b"rt-store: requested object absent\n").decode("ascii")},
                    f"{name}: observer did not retain an absent receipt get")
            raise MissingPreTestReceipt(MISSING_RECEIPT)
        try:
            inspect_build(root, stub, env)
        except MissingPreTestReceipt as error:
            raise AssertionError(f"{name}: build receipt disappeared after the pre-test observation") from error
        require((root / "out/checkpoints/build/steps.tsv").read_text() != steps, "snapshot mutated with later test steps")
    if options.get("missing"):
        receipt = json.loads((root / "store/objects/ci-step/build/receipt.json").read_text())
        entry = next(item for item in receipt["files"] if item["name"] == "build.json")
        require(entry["status"] == "missing" and entry["store"] is None, "missing BEP not explicit")
        require(receipt["status"] == "incomplete", "missing BEP checkpoint silently complete")
    if options.get("symlink"):
        receipt = json.loads((root / "store/objects/ci-step/build/receipt.json").read_text())
        entry = next(item for item in receipt["files"] if item["name"] == "build.json")
        require(entry["status"] == "unavailable" and entry["store"] is None, "symlink allowed to publish credential canary")
        require(receipt["status"] == "incomplete", "symlink checkpoint silently complete")
    if options.get("failure"):
        stage, leaf = options["failure"].split("/")[1:]
        outcome = json.loads((root / f"out/checkpoints/{stage}/receipt-store.json").read_text())
        if leaf == "receipt.json":
            require(outcome["returncode"] == 23, "receipt-store raw failure lost")
        else:
            receipt = json.loads((root / f"store/objects/ci-step/{stage}/receipt.json").read_text())
            failed = next(entry for entry in receipt["files"] if entry["name"] == leaf)
            require(failed["store"]["returncode"] == 23, "payload-store raw failure lost")
            require(base64.b64decode(failed["store"]["stdout_base64"]) == b"partial store response\x00\n", "raw store stdout changed")
            require(base64.b64decode(failed["store"]["stderr_base64"]) == b"injected store refusal\n", "raw store stderr changed")
            require(receipt["status"] == "incomplete", "store failure silently complete")
    if options.get("identity"):
        inspect_identity_rejection(root, stub, env, options["identity"])
    if not options.get("no_store"):
        inspect_test(root, stub, env, incomplete=bool(options.get("identity")))
    if options.get("missing") or options.get("failure") or options.get("no_store") or options.get("symlink") or options.get("identity"):
        require(b"checkpoint build: exit 1" in result.stdout, f"{name}: checkpoint failure not visible")
        require("build\t1\t" in (root / "out/checkpoints.tsv").read_text(), "checkpoint failure not retained")
        if options.get("identity"):
            require("test\t1\t" in (root / "out/checkpoints.tsv").read_text(), "test identity failure not retained")
    print(f"PASS {name}: build={build} test={test} job={result.returncode}")


def deadline_case(base, source):
    root = base / "deadline-after-build-checkpoint"
    fixture, stub, env = prepare_case(root, source, 1, 7, observe=True, held=True)
    ready_read, ready_write = os.pipe()
    release_read, release_write = os.pipe()
    env.update(A57_READY_FD=str(ready_write), A57_RELEASE_FD=str(release_read))
    with (root / "console.stdout").open("wb") as stdout, (root / "console.stderr").open("wb") as stderr:
        process = subprocess.Popen(["bash", str(fixture)], env=env, stdout=stdout, stderr=stderr,
                                   pass_fds=(ready_write, release_read), start_new_session=True)
        os.close(ready_write)
        os.close(release_read)
        try:
            ready, _, _ = select.select([ready_read], [], [], 10)
            require(bool(ready) and os.read(ready_read, 1) == b"R", "owned test subprocess never reached barrier")
            require(not (root / "ordering-violation.json").exists(), "deadline case checkpoint absent before test")
            os.killpg(process.pid, signal.SIGTERM)
            require(process.wait(timeout=5) == -signal.SIGTERM, "SIGTERM did not terminate the fixture shell")
        finally:
            if process.poll() is None:
                os.killpg(process.pid, signal.SIGKILL)
                process.wait(timeout=5)
            os.close(ready_read)
            os.close(release_write)
    inspect_build(root, stub, env)
    require(not (root / "store/objects/ci-step/test/receipt.json").exists(), "test checkpoint invented after termination")
    assert_allowlist(root)
    assert_originals(root, test_finished=False)
    (root / "deadline.json").write_text(json.dumps({
        "signal": "SIGTERM", "fixture_shell_returncode": process.returncode,
        "process_group_teardown": "not established",
    }) + "\n")
    print("PASS deadline-after-build-checkpoint: fixture shell exited on SIGTERM; independent receipt/log/BEP/steps get succeeded; full process-group teardown not established")


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "--stub-store":
        return stub_store(sys.argv[2:])
    if sys.argv[1:] == ["--observe-before-test"]:
        return observe_before_test()
    if sys.argv[1:] == ["--barrier"]:
        return barrier()
    parser = argparse.ArgumentParser()
    parser.add_argument("--control", choices=("bypass", "late", "identity-rejection"))
    parser.add_argument("--evidence-parent", type=Path, default=Path(tempfile.gettempdir()))
    args = parser.parse_args()
    base = Path(tempfile.mkdtemp(prefix="a57-checkpoint-proof.", dir=args.evidence_parent))
    print(f"evidence: {base}", flush=True)
    source = (HERE / "job.sh").read_text()
    try:
        if args.control:
            expected_error = IdentityRejectionMissing if args.control == "identity-rejection" else MissingPreTestReceipt
            expected_message = "build: head identity rejection disabled" if args.control == "identity-rejection" else MISSING_RECEIPT
            try:
                if args.control == "identity-rejection":
                    run_case(base, source, "control-identity-rejection", 1, 7, 1, control=args.control, identity="head")
                else:
                    run_case(base, source, "control-" + args.control, 1, 7, 1, control=args.control, observe=True)
            except expected_error as error:
                require(str(error) == expected_message, f"control failed for wrong reason: {error}")
                print(f"REJECTED {args.control}: {error}", file=sys.stderr)
                return 1
            print("FAIL control escaped detection", file=sys.stderr)
            return 2
        for name, build, test, expected, options in (
            ("build-precedence", 1, 7, 1, {"observe": True}),
            ("test-precedence", 0, 7, 7, {}),
            ("no-eligible-test", 0, 4, 0, {}),
            ("both-success", 0, 0, 0, {}),
            ("build-failure-test-success", 9, 0, 9, {}),
            ("missing-bep", 1, 7, 1, {"missing": True}),
            ("symlink-bep", 1, 7, 1, {"symlink": True}),
            ("payload-store-failure", 1, 7, 1, {"failure": "ci-step/build/build.log"}),
            ("receipt-store-failure", 0, 0, 0, {"failure": "ci-step/build/receipt.json"}),
            ("store-unavailable", 0, 7, 7, {"no_store": True}),
            ("inconsistent-head", 1, 7, 1, {"identity": "head"}),
            ("absent-input-pin", 0, 7, 7, {"identity": "input-pin"}),
            ("absent-job-uid", 1, 0, 1, {"identity": "job-uid"}),
            ("mismatched-archive-digest", 0, 4, 0, {"identity": "archive-digest"}),
        ):
            run_case(base, source, name, build, test, expected, **options)
        deadline_case(base, source)
        for control in ("bypass", "late"):
            try:
                run_case(base, source, "control-" + control, 1, 7, 1, control=control, observe=True)
            except MissingPreTestReceipt as error:
                require(str(error) == MISSING_RECEIPT, f"control failed for wrong reason: {error}")
                print(f"PASS rejected {control} control: {error}; retained get returned object absent")
            else:
                raise AssertionError(f"{control} control escaped detection")
        try:
            run_case(base, source, "control-identity-rejection", 1, 7, 1, control="identity-rejection", identity="head")
        except IdentityRejectionMissing as error:
            require(str(error) == "build: head identity rejection disabled", f"identity control failed for wrong reason: {error}")
            print(f"PASS rejected identity-rejection control: {error}")
        else:
            raise AssertionError("identity-rejection control escaped detection")
        print("PASS all checkpoint proofs and failing controls")
        return 0
    except (AssertionError, KeyError, OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"FAIL {error}", file=sys.stderr)
        return 2 if args.control else 1


if __name__ == "__main__":
    sys.exit(main())
