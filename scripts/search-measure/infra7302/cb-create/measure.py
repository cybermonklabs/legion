#!/usr/bin/env python3
"""The near-copy replay of Verification v63's cb-create at an application head, as a measurement.

The near-copy mode builds the head's committed packages/envoy with near_copy_replay_measure_test.go.txt
installed in its api package, holding the lock file NEAR_COPY_BUILD_LOCK where that is set. It checks the replay's inputs with the replay's own parsers in a run
that opens no database, then runs TestNearCopyRefusalReplay once. A pass needs the binary's exit 0,
the measurement's own run and pass events, no skip, and one result line whose two rates and named
pairs hold their bars; a test summary alone is no pass.

    DISPATCH_TEST_DATABASE_URL=<server> DISPATCH_NEARCOPY_CORPUS=<corpus.jsonl> \\
      python3 measure.py near-copy --repo <application repository> --head <application commit> \\
        --measurement-revision <commit holding this file> --out <new evidence directory>

DISPATCH_NEARCOPY_DUPLICATES optionally adds comma-separated keys to the replay's marked
duplicates. --compile-only builds the harness and reports no measurement.

Exit: 0 for a pass (or a build under --compile-only); 2 for a refused input or binding; the
subprocess's own status where the build, the input check or the replay exits nonzero; 1 where the
replay exits 0 but its events or its result line give no pass.
"""

import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
ASSET = "near_copy_replay_measure_test.go.txt"
OWN_FILES = ("measure.py", ASSET)
INSTALLED = "packages/envoy/internal/dispatch/api/near_copy_replay_measure_test.go"
MODULE = "packages/envoy"
PACKAGE = "./internal/dispatch/api"
IMPORT_PATH = "github.com/sjawhar/envoy/internal/dispatch/api"
INPUTS_TEST = "TestNearCopyRefusalReplayInputs"
INPUTS_BUDGET = "10m"
MEASUREMENT = "TestNearCopyRefusalReplay"
BUDGET = "4h"
RESULT_LINE = re.compile(r"NEAR_COPY_REPLAY_RESULT (\{.*\})\s*$")
DATABASE_VARIABLES = ("DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_DATABASE_URL_FROM")
CEILINGS = {"false_refusal_ceiling": 0.05, "nudged_ceiling": 0.15}
COMMIT = re.compile(r"^[0-9a-f]{40}$")


class Refusal(Exception):
    """An input or a binding the command refuses before it measures anything."""


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def sha256_of(path):
    digest = hashlib.sha256()
    with open(path, "rb") as file:
        for block in iter(lambda: file.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def git(repo, *args):
    answer = subprocess.run(["git", "-C", repo, *args], capture_output=True)
    if answer.returncode != 0:
        raise Refusal(f"git -C {repo} {' '.join(args)}: {answer.stderr.decode(errors='replace').strip()}")
    return answer.stdout


def bind_measurement(revision):
    """The measurement checkout must be at revision and hold this command's files as committed."""
    root = git(HERE, "rev-parse", "--show-toplevel").decode().strip()
    at = git(root, "rev-parse", "HEAD").decode().strip()
    if at != revision:
        raise Refusal(f"the measurement checkout {root} is at {at}, not --measurement-revision {revision}")
    files = {}
    for name in OWN_FILES:
        path = os.path.join(HERE, name)
        relative = os.path.relpath(path, root)
        with open(path, "rb") as file:
            held = file.read()
        if held != git(root, "show", f"{revision}:{relative}"):
            raise Refusal(f"{relative} differs from its bytes at {revision}")
        files[relative] = hashlib.sha256(held).hexdigest()
    return files


def unpack_head(repo, head, source):
    """Writes head's committed packages/envoy, not repo's working copy, to source."""
    at = git(repo, "rev-parse", "--verify", "--end-of-options", f"{head}^{{commit}}").decode().strip()
    if at != head:
        raise Refusal(f"{repo} reads --head {head} as {at}")
    os.mkdir(source)
    archive = subprocess.Popen(["git", "-C", repo, "archive", "--format=tar", head, MODULE], stdout=subprocess.PIPE)
    unpacked = subprocess.run(["tar", "-x", "-C", source], stdin=archive.stdout)
    archive.stdout.close()
    if archive.wait() != 0 or unpacked.returncode != 0:
        raise Refusal(f"git archive {head} {MODULE} | tar -x exited {archive.returncode} and {unpacked.returncode}")
    target = os.path.join(source, INSTALLED)
    if not os.path.isdir(os.path.dirname(target)):
        raise Refusal(f"{head} holds no {os.path.dirname(INSTALLED)}")
    if os.path.exists(target):
        raise Refusal(f"{head} already holds {INSTALLED}")
    shutil.copyfile(os.path.join(HERE, ASSET), target)


def run_logged(argv, cwd, env, log):
    with open(log, "wb") as out:
        return subprocess.run(argv, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT).returncode


def go_facts(module):
    env = subprocess.run(["go", "env", "-json", "GOVERSION", "GOTOOLCHAIN", "GOFLAGS", "GOWORK", "GOOS", "GOARCH"],
                         cwd=module, capture_output=True, text=True)
    return json.loads(env.stdout) if env.returncode == 0 else {"error": env.stderr.strip()}


def test_events(module, raw, events):
    """test2json's events of a binary run with -test.v=test2json, written to events."""
    with open(raw, "rb") as source, open(events, "wb") as out:
        subprocess.run(["go", "tool", "test2json", "-t", "-p", IMPORT_PATH], cwd=module, stdin=source, stdout=out)
    parsed = []
    with open(events, encoding="utf-8", errors="replace") as lines:
        for line in lines:
            try:
                parsed.append(json.loads(line))
            except json.JSONDecodeError:
                continue
    return parsed


def own_events(events, name):
    actions = {event.get("Action") for event in events if event.get("Test") == name}
    return {"ran": "run" in actions, "passed": "pass" in actions,
            "skipped": "skip" in actions, "failed": "fail" in actions}


def run_test(binary, name, budget, env, package_dir, module, out, label):
    argv = [binary, f"-test.run=^{name}$", "-test.count=1", "-test.v=test2json", f"-test.timeout={budget}"]
    raw = os.path.join(out, f"{label}.log")
    code = run_logged(argv, package_dir, env, raw)
    return argv, code, own_events(test_events(module, raw, os.path.join(out, f"{label}.events.jsonl")), name), raw


def result_line(raw):
    found = []
    with open(raw, encoding="utf-8", errors="replace") as lines:
        for line in lines:
            match = RESULT_LINE.search(line)
            if match:
                found.append(match.group(1))
    if len(found) != 1:
        return None, f"the replay wrote {len(found)} result lines, not one"
    try:
        return json.loads(found[0]), None
    except json.JSONDecodeError as err:
        return None, f"the result line does not parse: {err}"


def judge_result(result):
    """The reasons result misses the check's bars; none where both rates and every pair hold."""
    misses = []
    for field, ceiling in CEILINGS.items():
        if result.get(field) != ceiling:
            misses.append(f"the replay's {field} is {result.get(field)}, not the check's {ceiling}")
    if result["false_refusal_share"] > result["false_refusal_ceiling"]:
        misses.append("false refusals over 5%")
    if result["nudged_share"] > result["nudged_ceiling"]:
        misses.append("nudged creates over 15%")
    misses += [f"named pair {pair['query']} against {pair['target']} not refused"
               for pair in result["named_pairs"] if not pair["refused"]]
    return misses


def summary(manifest, result):
    lines = [f"near-copy replay of cb-create: {manifest['verdict']}"
             + (f" ({'; '.join(manifest['reasons'])})" if manifest["reasons"] else "")]
    lines.append(f"head {manifest['head']}; measurement revision {manifest['measurement_revision']}")
    lines.append(f"command: python3 {' '.join(manifest['invocation'])}")
    for relative, digest in manifest.get("measurement_files", {}).items():
        lines.append(f"measurement file {relative} sha256 {digest}")
    if result:
        holds = {True: "holds", False: "misses"}
        lines.append(f"measurement version {result['measurement_version']}; corpus sha256 {manifest['corpus']['sha256']}, "
                     f"{result['issues']} issues, {result['creates_replayed']} creates replayed, "
                     f"{result['creates_answered']} answered, {result['creates_past_replay_bound']} past the replay's bound, "
                     f"search items drained after each of {result['corpus_events_drained']} corpus events")
        lines.append(f"false refusals at the refuse bar {result['refuse_bar']:.2f}: {result['false_refusals']} of the "
                     f"{result['creates_not_marked']} creates not marked duplicates ({100 * result['false_refusal_share']:.2f}%), "
                     f"ceiling 5%: {holds[result['false_refusal_share'] <= result['false_refusal_ceiling']]}")
        lines.append(f"nudged at the nudge bar {result['nudge_bar']:.2f}: {result['nudged']} of the {result['creates_answered']} "
                     f"creates ({100 * result['nudged_share']:.2f}%), ceiling 15%: "
                     f"{holds[result['nudged_share'] <= result['nudged_ceiling']]}")
        for pair in result["named_pairs"]:
            lines.append(f"named pair {pair['query']} against {pair['target']}: "
                         f"{'refused' if pair['refused'] else 'not refused'}, closest {pair['closest'] or 'none'} "
                         f"at {pair['score']:.3f} ({pair['shared_terms']} shared terms)")
        lines.append(f"the gate's time over the answered creates: p50 {result['gate_p50_ms']:.0f} ms, "
                     f"p95 {result['gate_p95_ms']:.0f} ms, max {result['gate_max_ms']:.0f} ms; "
                     f"{result['answered_at_or_past_production_bound']} at or past production's "
                     f"{result['production_bound_ms']} ms bound")
    for name, argv in manifest["commands"].items():
        lines.append(f"{name}: {' '.join(argv)}")
    lines.append(f"evidence: {manifest['out']}")
    return "\n".join(lines)


def measure(args, manifest, work):
    out = manifest["out"]
    if not args.compile_only:
        missing = [name for name in ("DISPATCH_TEST_DATABASE_URL", "DISPATCH_NEARCOPY_CORPUS") if not os.environ.get(name)]
        if missing:
            raise Refusal(f"{' and '.join(missing)} must be set")
        corpus = os.path.abspath(os.environ["DISPATCH_NEARCOPY_CORPUS"])
        if not os.path.isfile(corpus):
            raise Refusal(f"DISPATCH_NEARCOPY_CORPUS names no file: {corpus}")
        # The test binary runs in the package's directory of the copy, where a relative path misses.
        os.environ["DISPATCH_NEARCOPY_CORPUS"] = corpus
        manifest["corpus"] = {"path": corpus, "bytes": os.path.getsize(corpus), "sha256": sha256_of(corpus)}
        manifest["duplicates"] = os.environ.get("DISPATCH_NEARCOPY_DUPLICATES", "")
    manifest["measurement_files"] = bind_measurement(args.measurement_revision)
    source = os.path.join(work, "src")
    unpack_head(args.repo, args.head, source)
    module = os.path.join(source, MODULE)
    package_dir = os.path.join(module, PACKAGE)
    binary = os.path.join(work, "near-copy.test")
    manifest["go"] = go_facts(module)

    compile_argv = ["go", "test", "-c", "-vet=off", "-tags", "testhooks", "-o", binary, PACKAGE]
    if os.environ.get("NEAR_COPY_BINARY"):
        # Built by a Job from the same head and the same measurement file with --compile-only, whose digest the caller names.
        if sha256_of(os.environ["NEAR_COPY_BINARY"]) != os.environ.get("NEAR_COPY_BINARY_SHA256"):
            raise Refusal("NEAR_COPY_BINARY has other bytes than NEAR_COPY_BINARY_SHA256")
        compile_argv = ["cp", os.environ["NEAR_COPY_BINARY"], binary]
    elif os.environ.get("NEAR_COPY_BUILD_LOCK"):
        compile_argv = ["flock", os.environ["NEAR_COPY_BUILD_LOCK"], *compile_argv]
    manifest["commands"]["compile"] = compile_argv
    step = {"name": "compile", "started": now()}
    code = run_logged(compile_argv, module, os.environ, os.path.join(out, "compile.log"))
    step.update(ended=now(), exit=code)
    manifest["steps"].append(step)
    if code != 0:
        manifest["reasons"].append(f"the build exited {code}")
        return code
    manifest["binary_sha256"] = sha256_of(binary)
    if args.compile_only:
        shutil.copyfile(binary, os.path.join(out, "near-copy.test"))
        manifest["verdict"] = "built, no measurement"
        return 0

    inputs_env = {name: value for name, value in os.environ.items() if name not in DATABASE_VARIABLES}
    inputs_env["TEST_UNDECLARED_OUTPUTS_DIR"] = os.path.join(out, "inputs-outputs")
    os.mkdir(inputs_env["TEST_UNDECLARED_OUTPUTS_DIR"])
    step = {"name": "inputs", "started": now()}
    argv, code, own, _ = run_test(binary, INPUTS_TEST, INPUTS_BUDGET, inputs_env, package_dir, module, out, "inputs")
    step.update(ended=now(), exit=code, events=own)
    manifest["steps"].append(step)
    manifest["commands"]["inputs"] = argv
    if code != 0:
        manifest["reasons"].append(f"the input check exited {code}")
        return code
    if not (own["ran"] and own["passed"]) or own["skipped"]:
        manifest["reasons"].append(f"the input check's own events read {own}")
        return 1

    replay_env = dict(os.environ, TEST_UNDECLARED_OUTPUTS_DIR=os.path.join(out, "outputs"))
    os.mkdir(replay_env["TEST_UNDECLARED_OUTPUTS_DIR"])
    step = {"name": "replay", "started": now()}
    argv, code, own, raw = run_test(binary, MEASUREMENT, BUDGET, replay_env, package_dir, module, out, "replay")
    step.update(ended=now(), exit=code, events=own)
    manifest["steps"].append(step)
    manifest["commands"]["replay"] = argv
    result, unread = result_line(raw)
    if result is not None:
        manifest["measurement_version"] = result.get("measurement_version")
        with open(os.path.join(out, "result.json"), "w") as file:
            json.dump(result, file, indent=2)
    manifest["result"] = result
    if code != 0:
        manifest["reasons"].append(f"the replay exited {code}")
    if not (own["ran"] and own["passed"]) or own["skipped"] or own["failed"]:
        manifest["reasons"].append(f"the replay's own events read {own}")
    if unread:
        manifest["reasons"].append(unread)
    if result is not None:
        manifest["reasons"] += judge_result(result)
    if manifest["reasons"]:
        return code or 1
    manifest["verdict"] = "pass"
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("mode", choices=["near-copy"])
    parser.add_argument("--repo", required=True, help="the application repository that holds --head")
    parser.add_argument("--head", required=True, help="the application commit, 40 hex")
    parser.add_argument("--measurement-revision", required=True, help="the commit that holds this file, 40 hex")
    parser.add_argument("--out", required=True, help="a new evidence directory")
    parser.add_argument("--compile-only", action="store_true", help="build the harness; report no measurement")
    args = parser.parse_args()
    for name in ("head", "measurement_revision"):
        if not COMMIT.match(getattr(args, name)):
            parser.error(f"--{name.replace('_', '-')} must be a full commit: 40 lowercase hex")
    out = os.path.abspath(args.out)
    try:
        os.mkdir(out)
    except OSError as err:
        parser.error(f"--out must name a new directory: {err}")
    manifest = {"mode": args.mode, "head": args.head, "measurement_revision": args.measurement_revision,
                "repo": os.path.abspath(args.repo), "out": out, "invocation": sys.argv, "started": now(),
                "corpus": {}, "commands": {}, "steps": [], "verdict": "fail", "reasons": []}
    work = tempfile.mkdtemp(prefix="near-copy-measure-")
    code = 2
    try:
        code = measure(args, manifest, work)
    except Refusal as refusal:
        manifest["reasons"].append(f"refused: {refusal}")
    except OSError as err:
        manifest["reasons"].append(f"could not run: {err}")
    finally:
        shutil.rmtree(work, ignore_errors=True)
        manifest["ended"] = now()
        manifest["exit"] = code
        with open(os.path.join(out, "manifest.json"), "w") as file:
            json.dump(manifest, file, indent=2)
    text = summary(manifest, manifest.get("result"))
    with open(os.path.join(out, "summary.txt"), "w") as file:
        file.write(text + "\n")
    print(text)
    return code


if __name__ == "__main__":
    sys.exit(main())
