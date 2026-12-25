#!/usr/bin/env bash
set -euo pipefail
umask 077

readonly diag=/work/diag
readonly base=693099dd84f2f43f1acac4f2d4000a94999c57c4
readonly label=//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
readonly case_name=TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration
readonly target_path=packages/envoy/cmd/dispatch/dispatch_twobuild_same_test
readonly evidence_exit=86
root=$(pwd -P)
script=$(realpath -e -- "${BASH_SOURCE[0]}")
sampler=${script%/*}/sample.py
mkdir -p "$diag"
[[ ! -e "$diag/runner.started" ]] || { printf '%s\n' 'diagnostic9444: refusing to reuse an artifact directory' >&2; exit 87; }
printf '%s\n' "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" >"$diag/runner.started"
mkdir -p "$diag/commands" "$diag/source" "$diag/tools" "$diag/retained"
prebuild_status=not_started
test_status=not_started
sampler_status=not_started
sampler_pid=
active_pid=
active_name=
received_signal=
output_base=
testlogs=
bazel=
head=

record_event() {
  python3 - "$diag/lifecycle.jsonl" "$@" <<'PY'
import datetime, json, sys, time
with open(sys.argv[1], "a", encoding="utf-8") as out:
    out.write(json.dumps({"utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
                          "monotonic": time.monotonic(), "event": sys.argv[2],
                          "values": sys.argv[3:]}, sort_keys=True) + "\n")
PY
}

launch_group() {
  local status_file=$1 output_file=$2
  shift 2
  python3 -c '
import os, signal, subprocess, sys
os.setsid()
for kind in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
    signal.signal(kind, lambda *_: None)
child = subprocess.Popen(sys.argv[2:])
status = child.wait()
status = status if status >= 0 else 128 - status
with open(sys.argv[1] + ".tmp", "w", encoding="utf-8") as output:
    output.write(str(status) + "\n")
os.replace(sys.argv[1] + ".tmp", sys.argv[1])
sys.exit(status)
' "$status_file" "$@" >"$output_file" 2>&1 &
  launched_pid=$!
}

stop_group() {
  local pid=$1 kind=$2 report=$3 grace=$4 reapable=0
  python3 - "$pid" "$kind" "$report" "$grace" <<'PY'
import json, os, pathlib, signal, sys, time
pid, kind, report, grace = int(sys.argv[1]), sys.argv[2], pathlib.Path(sys.argv[3]), int(sys.argv[4])
stages = []
def live():
    result = []
    for path in pathlib.Path("/proc").iterdir():
        if not path.name.isdigit():
            continue
        try:
            if path.stat().st_uid != os.getuid():
                continue
            fields = (path / "stat").read_text().rsplit(")", 1)[1].split()
            if (int(path.name) == pid or int(fields[2]) == pid) and fields[0] not in {"Z", "X"}:
                result.append(int(path.name))
        except (OSError, ValueError, IndexError):
            continue
    return result
def send(kind):
    try:
        if pid != os.getpgrp():
            if os.getpgid(pid) == pid:
                os.killpg(pid, kind)
            else:
                os.kill(pid, kind)
    except ProcessLookupError:
        try:
            os.killpg(pid, kind)
        except ProcessLookupError:
            pass
for name, seconds in ((kind, grace), ("TERM", 5), ("KILL", 2)):
    if not live():
        break
    send(getattr(signal, "SIG" + name))
    end = time.monotonic() + seconds
    while live() and time.monotonic() < end:
        time.sleep(0.1)
    stages.append(name)
    if not live():
        break
remaining = live()
try:
    fields = pathlib.Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()
    reapable = fields[0] in {"Z", "X"}
except FileNotFoundError:
    reapable = True
report.write_text(json.dumps({"signals": stages, "remaining_pids": remaining, "reapable": reapable}) + "\n")
sys.exit(0 if reapable and not remaining else 1)
PY
}

stop_active() {
  local kind=$1 status=143 reapable=0
  [[ -n "$active_pid" ]] || return 0
  stop_group "$active_pid" "$kind" "$diag/commands/$active_name.cancellation.json" 15 || reapable=$?
  if ((reapable == 0)); then
    status=0
    wait "$active_pid" || status=$?
  fi
  if [[ -n "$active_name" && -f "$diag/commands/$active_name.exit" ]]; then
    status=$(<"$diag/commands/$active_name.exit")
  fi
  case "$active_name" in
    prebuild) prebuild_status=$status ;;
    test) test_status=$status ;;
  esac
  active_pid=
  active_name=
}

run_recorded() {
  local name=$1 rc=0
  shift
  python3 - "$diag/commands/$name.argv.json" "$@" <<'PY'
import json, sys
with open(sys.argv[1], "x", encoding="utf-8") as out:
    json.dump(sys.argv[2:], out, indent=2)
    out.write("\n")
PY
  printf '%q ' "$@" >"$diag/commands/$name.command"
  printf '\n' >>"$diag/commands/$name.command"
  record_event command_start "$name"
  active_name=$name
  launch_group "$diag/commands/$name.exit" "$diag/commands/$name.output" "$@"
  active_pid=$launched_pid
  wait "$active_pid" || rc=$?
  cat -- "$diag/commands/$name.output" || :
  active_pid=
  active_name=
  record_event command_end "$name" "$rc"
  return "$rc"
}

on_signal() {
  received_signal=$1
  trap '' INT TERM HUP
  set +e
  record_event runner_signal "$1" || :
  stop_active "$1"
  case "$1" in INT) exit 130 ;; TERM) exit 143 ;; HUP) exit 129 ;; esac
}

finish() {
  local original=$? collector_status=0 result sampler_rc=0
  trap - EXIT
  trap '' INT TERM HUP
  set +e
  stop_active TERM
  record_event collection_start "$original" "$prebuild_status" "$test_status" "$sampler_status"
  python3 - "$diag" "$root" "$target_path" "$label" "$case_name" "$testlogs" "$output_base" \
    "$prebuild_status" "$test_status" "$sampler_status" "$original" "$received_signal" "$sampler_pid" <<'PY'
import collections
import datetime
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import sys
import urllib.parse
import time

(diag_text, root_text, target, label, case, testlogs_text, output_base_text,
 prebuild, native, sampler_status, original, signal, sampler_pid) = sys.argv[1:]
diag = Path(diag_text)
retained = diag / "retained"
errors = []
links = []
roots = {}
selected_events = []
bep_outputs = []

def fail(message):
    errors.append(message)

def within(path, parent):
    return path == parent or parent in path.parents

def digest(path):
    value = hashlib.sha256()
    with open(path, "rb") as source:
        while chunk := source.read(1024 * 1024):
            value.update(chunk)
    return value.hexdigest()

def safe_relative(name):
    path = PurePosixPath(name)
    if not name or path.is_absolute() or any(part in {".", ".."} for part in name.split("/")):
        raise ValueError("unsafe_relative_filename")
    if any(ord(char) < 32 or ord(char) == 127 for char in name):
        raise ValueError("control_character_in_filename")
    return path

def add_root(path):
    try:
        real = path.resolve(strict=True)
        if not real.is_dir() or not within(real, Path("/work")) or within(real, diag):
            raise ValueError("target_root_not_a_work_directory")
        if tuple(real.parts[-len(Path(target).parts):]) != Path(target).parts:
            raise ValueError("not_the_selected_target_root")
        roots[str(real)] = real
    except (OSError, ValueError, RuntimeError):
        fail("unavailable or unsafe selected target directory: " + str(path))

if testlogs_text:
    candidate = Path(testlogs_text) / target
    if candidate.exists():
        add_root(candidate)
workspace_link = Path(root_text) / "bazel-testlogs" / target
if workspace_link.exists():
    add_root(workspace_link)

bep = diag / "test.bep.json"
if bep.is_file():
    try:
        with bep.open(encoding="utf-8") as source:
            for number, line in enumerate(source, 1):
                try:
                    event = json.loads(line)
                except json.JSONDecodeError:
                    fail("test BEP has an incomplete JSON event at line " + str(number))
                    continue
                identity = event.get("id", {}).get("testResult")
                if not identity:
                    continue
                if identity.get("label") != label:
                    fail("BEP contains an unselected test result: " + str(identity.get("label")))
                    continue
                selected_events.append({"identity": identity,
                                        "status": event.get("testResult", {}).get("status"),
                                        "executionInfo": event.get("testResult", {}).get("executionInfo", {})})
                for output in event.get("testResult", {}).get("testActionOutput", []):
                    name, uri = output.get("name", ""), output.get("uri", "")
                    try:
                        safe_relative(name)
                        parsed = urllib.parse.urlsplit(uri)
                        if parsed.scheme != "file" or parsed.netloc not in {"", "localhost"}:
                            raise ValueError("output_is_not_a_local_file")
                        path = Path(urllib.parse.unquote(parsed.path))
                        parts = path.parts
                        marker = ("testlogs",) + Path(target).parts
                        offsets = [index for index in range(len(parts) - len(marker) + 1)
                                   if parts[index:index + len(marker)] == marker]
                        if len(offsets) != 1:
                            raise ValueError("output_outside_selected_target")
                        end = offsets[0] + len(marker)
                        target_root = Path(*parts[:end])
                        add_root(target_root)
                        relative = path.relative_to(target_root)
                        if not within(path.resolve(strict=True), target_root.resolve(strict=True)):
                            raise ValueError("BEP_symlink_escapes_selected_target")
                        if not path.is_file():
                            raise ValueError("BEP_output_missing")
                        bep_outputs.append({"name": name, "source": str(path),
                                            "root": str(target_root.resolve()), "relative": relative.as_posix(),
                                            "size": path.stat().st_size, "sha256": digest(path)})
                    except (OSError, ValueError, RuntimeError) as error:
                        fail("selected BEP output unavailable or unsafe: " + name + " (" + type(error).__name__ + ")")
    except OSError as error:
        fail("test BEP unreadable: " + type(error).__name__)
elif native != "not_started":
    fail("test BEP missing")

root_destinations = {}

def copy_tree(source, destination, allowed_root, ancestors=()):
    try:
        info = source.lstat()
        if stat.S_ISLNK(info.st_mode):
            resolved = source.resolve(strict=True)
            if not within(resolved, allowed_root):
                raise ValueError("symlink_escapes_selected_target")
            links.append({"source": str(source), "resolved": str(resolved),
                          "destination": str(destination.relative_to(diag))})
            source = resolved
            info = source.stat()
        identity = (info.st_dev, info.st_ino)
        if stat.S_ISDIR(info.st_mode):
            if identity in ancestors:
                raise ValueError("directory_symlink_cycle")
            destination.mkdir(parents=True, exist_ok=True)
            for child in sorted(source.iterdir()):
                safe_relative(child.name)
                copy_tree(child, destination / child.name, allowed_root, ancestors + (identity,))
        elif stat.S_ISREG(info.st_mode):
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, destination, follow_symlinks=False)
            if destination.stat().st_size != info.st_size or digest(source) != digest(destination):
                raise ValueError("copy_verification_failed")
        else:
            raise ValueError("unsupported_output_file_type")
    except (OSError, ValueError, RuntimeError) as error:
        fail("could not retain " + str(destination.relative_to(diag)) + ": " + type(error).__name__ +
             ("/" + str(error) if isinstance(error, ValueError) else ""))

for index, source in enumerate(sorted(roots.values()), 1):
    destination = retained / ("target-" + str(index))
    root_destinations[str(source)] = str(destination.relative_to(diag))
    copy_tree(source, destination, source)

for output in bep_outputs:
    destination_root = root_destinations.get(output["root"])
    destination = diag / destination_root / output["relative"] if destination_root else None
    if destination is None or not destination.is_file():
        fail("BEP output absent from retained tree: " + output["name"])
    elif destination.stat().st_size != output["size"] or digest(destination) != output["sha256"]:
        fail("BEP output differs in retained tree: " + output["name"])

if sampler_pid:
    (diag / "sampler.stop").touch()
    stop_deadline = time.monotonic() + 30
    while not (diag / "sampler.exit").is_file() and time.monotonic() < stop_deadline:
        time.sleep(0.1)
    if not (diag / "sampler.exit").is_file():
        fail("resource sampler required forced shutdown after target collection")
        import signal as signals
        for kind, seconds in ((signals.SIGTERM, 5), (signals.SIGKILL, 2)):
            try:
                os.killpg(int(sampler_pid), kind)
            except ProcessLookupError:
                break
            end = time.monotonic() + seconds
            while not (diag / "sampler.exit").is_file() and time.monotonic() < end:
                time.sleep(0.1)
            if (diag / "sampler.exit").is_file():
                break
    if (diag / "sampler.exit").is_file():
        sampler_status = (diag / "sampler.exit").read_text().strip()
    else:
        sampler_status = "unavailable"
        fail("resource sampler final status unavailable after bounded shutdown")

all_retained = sorted(path for path in retained.rglob("*") if path.is_file())
logs = [path for path in all_retained if path.name == "test.log"]
xml = [path for path in all_retained if path.name == "test.xml"]
outputs_dirs = [path for path in retained.rglob("test.outputs") if path.is_dir()]
if native != "not_started":
    if not roots:
        fail("no selected target output directory was retained")
    if not logs:
        fail("selected target test.log missing")
    if not xml:
        fail("selected target test.xml missing")
    if not outputs_dirs:
        fail("selected target test.outputs directory missing")
    if len(selected_events) != 1:
        fail("expected one selected target BEP result; found " + str(len(selected_events)))
    for event in selected_events:
        identity = event["identity"]
        if identity.get("run", 1) != 1 or identity.get("attempt", 1) != 1 or identity.get("shard", 1) != 1:
            fail("selected target BEP result is repeated or sharded")

run_re = re.compile(r"^=== RUN\s+(\S+)\s*$")
end_re = re.compile(r"^--- (PASS|FAIL|SKIP):\s+(\S+)(?:\s|$)")
counts = []
for path in logs:
    run_counts = collections.Counter()
    end_counts = collections.Counter()
    events = []
    with path.open(encoding="utf-8", errors="replace") as source:
        for number, line in enumerate(source, 1):
            line = re.sub(r"[\x00-\x08\x0b-\x1f\x7f]", "", line.rstrip("\n"))
            run = run_re.match(line)
            end = end_re.match(line)
            if run and "/" not in run[1]:
                run_counts[run[1]] += 1
                events.append({"line": number, "event": "RUN", "case": run[1]})
            if end and "/" not in end[2]:
                end_counts[(end[1], end[2])] += 1
                events.append({"line": number, "event": end[1], "case": end[2]})
    counts.append({"file": str(path.relative_to(diag)), "runs": dict(run_counts),
                   "outcomes": [{"event": key[0], "case": key[1], "count": value}
                                for key, value in sorted(end_counts.items())], "events": events})
    if run_counts != {case: 1}:
        fail("exact-case RUN count failed in " + str(path.relative_to(diag)))
    terminals = sum(end_counts.values())
    if any(name != case or event == "SKIP" for event, name in end_counts) or terminals != 1:
        fail("exact-case PASS/FAIL count failed in " + str(path.relative_to(diag)))
    if native == "0" and end_counts != {("PASS", case): 1}:
        fail("native success lacks exactly one selected-case PASS")

observations = sorted(path for path in (diag / "observations").rglob("*") if path.is_file())
child_receipts = []
capture_summary = []
if native != "not_started":
    if not observations:
        fail("Go observation files missing")
    if not any(path.name.startswith("stacks-") and path.stat().st_size for path in observations):
        fail("Go goroutine stack observations missing")
    observation_events = collections.Counter()
    observation_phases = collections.Counter()
    for path in observations:
        if path.suffix != ".jsonl":
            continue
        try:
            with path.open(encoding="utf-8") as source:
                for line in source:
                    record = json.loads(line)
                    observation_events[record.get("event", "")] += 1
                    if record.get("event") in {"cmdtest_child_started", "cmdtest_child_exited"}:
                        child_receipts.append(record)
                    if record.get("capture_error") or "capture_error" in record.get("event", "").lower():
                        fail("child output capture error recorded in " + path.name)
                    if record.get("phase"):
                        observation_phases[record["phase"]] += 1
        except (OSError, ValueError):
            fail("unreadable or incomplete Go observation JSONL: " + path.name)
    if not observation_events["test_phase"]:
        fail("whole-case phase observations missing")
    if not (observation_events["postgres_sample"] or observation_events["postgres_unavailable"] or
            observation_events["postgres_sample_unavailable"]):
        fail("PostgreSQL observation or explicit unavailability missing")
    starts = collections.defaultdict(list)
    exits = collections.defaultdict(list)
    for receipt in child_receipts:
        key = (receipt.get("parent_pid"), receipt.get("pid"), receipt.get("output"))
        (starts if receipt["event"] == "cmdtest_child_started" else exits)[key].append(receipt)
    if not starts:
        fail("no cmdtest child-start receipts retained")
    captured_outputs = set()
    for key in sorted(set(starts) | set(exits), key=str):
        parent, pid, output = key
        if len(starts[key]) != 1 or len(exits[key]) != 1:
            fail("child capture requires one start and one exit receipt: " + str(key))
            continue
        try:
            if not isinstance(output, str) or safe_relative(output).name != output or not output.startswith("cmdtest-parent-"):
                raise ValueError("invalid_capture_basename")
            path = diag / "observations" / output
            if path.is_symlink() or not path.is_file():
                raise ValueError("capture_file_missing_or_symlink")
            if output in captured_outputs:
                raise ValueError("capture_file_shared_by_children")
            captured_outputs.add(output)
            start, end = starts[key][0], exits[key][0]
            if start.get("capture_error") != "" or end.get("capture_error") != "":
                raise ValueError("capture_error_receipt")
            if "exit_code" not in end or start.get("executable") != end.get("executable"):
                raise ValueError("incomplete_child_exit_identity")
            for receipt in (start, end):
                expected, written = receipt.get("capture_expected"), receipt.get("capture_written")
                if type(expected) is not int or type(written) is not int or expected < 0 or expected != written:
                    raise ValueError("capture_byte_count_invalid")
            if end["capture_written"] < start["capture_written"] or end["capture_written"] != path.stat().st_size:
                raise ValueError("capture_byte_count_differs_from_file")
            capture_summary.append({"parent_pid": parent, "pid": pid, "output": output,
                                    "bytes": end["capture_written"], "exit_code": end["exit_code"]})
        except (OSError, ValueError) as error:
            fail("child capture invalid: " + str(key) + " (" + str(error) + ")")
    for path in observations:
        if path.name.startswith("cmdtest-parent-") and path.suffix == ".log" and path.name not in captured_outputs:
            fail("child capture file has no complete receipt pair: " + path.name)
    marker = b"DIAGNOSTIC9444_CAPTURE_ERROR"
    marker_sources = set(logs) | set((diag / "commands").glob("*.output")) | {
        path for path in observations if path.suffix == ".log"}
    for path in sorted(marker_sources):
        with path.open("rb") as source:
            overlap = b""
            while chunk := source.read(1024 * 1024):
                if marker in overlap + chunk:
                    fail("explicit child capture error marker in " + str(path.relative_to(diag)))
                    break
                overlap = chunk[-len(marker):]
    if not any(path.name.startswith("postgres-") and path.suffix == ".log" for path in all_retained):
        fail("PostgreSQL service log missing from selected target outputs")
else:
    observation_events, observation_phases = {}, {}

resource_summary = {"samples": 0, "ends": 0, "unavailable_files": {}, "process_records": 0}
resources = diag / "resources.jsonl"
executable_identities = {}
if resources.is_file():
    try:
        with resources.open(encoding="utf-8") as source:
            for line in source:
                record = json.loads(line)
                if record.get("event") == "sample":
                    resource_summary["samples"] += 1
                    resource_summary["process_records"] += len(record.get("processes", []))
                    for process in record.get("processes", []):
                        executable = process.get("exe", {})
                        if all(key in executable for key in ("path", "device", "inode", "mtime_ns", "size")):
                            key = tuple(executable[name] for name in ("device", "inode", "mtime_ns", "size"))
                            executable_identities.setdefault(key, set()).add(executable["path"])
                    for path, probe in record.get("resources", {}).items():
                        if "unavailable" in probe:
                            resource_summary["unavailable_files"][path] = probe["unavailable"]
                elif record.get("event") == "end":
                    resource_summary["ends"] += 1
                    resource_summary["end_reason"] = record.get("reason")
                elif record.get("event") == "sample_error":
                    fail("resource sampler recorded a sample error")
        if resource_summary["samples"] < 2 or resource_summary["ends"] != 1:
            fail("resource observation interval is incomplete")
        if not resource_summary["process_records"]:
            fail("resource sampler captured no runner descendants")
        if resource_summary.get("end_reason") != "stop_file":
            fail("resource sampler reached its bound before collection ended")
    except (OSError, ValueError):
        fail("resource JSONL unreadable or incomplete")
elif native != "not_started":
    fail("resource samples missing")
if sampler_status not in {"0", "not_started"}:
    fail("resource sampler exited " + sampler_status)

executable_hashes = []
for identity, paths in sorted(executable_identities.items()):
    entry = dict(zip(("device", "inode", "mtime_ns", "size"), identity))
    entry["paths"] = sorted(paths)
    failures = []
    for name in sorted(paths):
        try:
            path = Path(name)
            before = path.stat()
            current = (before.st_dev, before.st_ino, before.st_mtime_ns, before.st_size)
            if current != identity:
                raise ValueError("identity_changed_since_sample")
            value = digest(path)
            after = path.stat()
            if (after.st_dev, after.st_ino, after.st_mtime_ns, after.st_size) != identity:
                raise ValueError("identity_changed_during_hash")
            entry["sha256"] = value
            entry["hashed_path"] = name
            break
        except (OSError, ValueError) as error:
            failures.append({"path": name, "unavailable": type(error).__name__,
                             "errno": getattr(error, "errno", None)})
    if "sha256" not in entry:
        entry["sha256_unavailable"] = failures
    executable_hashes.append(entry)
(diag / "executables.json").write_text(json.dumps(executable_hashes, indent=2, sort_keys=True) + "\n")

required = ["source/scratch.diff", "source/head.commit", "source/parents.json", "source/base.commit",
            "source/run.sh", "source/sample.py", "source/filter-proof.json", "commands/prebuild.argv.json",
            "commands/prebuild.command", "commands/prebuild.output", "prebuild.bep.json"]
if native != "not_started":
    required += ["commands/test.argv.json", "commands/test.command", "commands/test.output",
                 "commands/test.exit", "test.bep.json", "resources.jsonl", "sampler.exit"]
for name in required:
    path = diag / name
    if not path.is_file() or not path.stat().st_size:
        fail("required evidence missing or empty: " + name)

summary = {"prebuild_exit": prebuild, "native_test_exit": native, "sampler_exit": sampler_status,
           "incoming_runner_exit": original, "received_signal": signal,
           "selected_target": label, "selected_case": case, "selected_results": selected_events,
           "target_roots": root_destinations, "resolved_symlinks": links, "bep_outputs": bep_outputs,
           "case_counts": counts, "resources": resource_summary,
           "child_captures": capture_summary, "executable_hashes": "executables.json",
           "observation_events": dict(observation_events), "observation_phases": dict(observation_phases),
           "missing_or_invalid": errors,
           "collected_at": datetime.datetime.now(datetime.timezone.utc).isoformat()}
(diag / "collection.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")

manifest = []
for path in sorted(diag.rglob("*")):
    if path.name in {"manifest.jsonl", "manifest-validation.json"} and path.parent == diag:
        continue
    try:
        name = path.relative_to(diag).as_posix()
        safe_relative(name)
        if path.is_symlink():
            raise ValueError("unresolved_symlink_in_artifacts")
        if path.is_dir():
            continue
        if not path.is_file():
            raise ValueError("nonregular_artifact")
        manifest.append({"path": name, "size": path.stat().st_size, "sha256": digest(path)})
    except (OSError, ValueError) as error:
        fail("manifest cannot name artifact: " + str(path.relative_to(diag)) + " (" + type(error).__name__ + ")")
with (diag / "manifest.jsonl").open("w", encoding="utf-8") as output:
    for entry in manifest:
        output.write(json.dumps(entry, sort_keys=True) + "\n")
verified = 0
with (diag / "manifest.jsonl").open(encoding="utf-8") as source:
    for line in source:
        entry = json.loads(line)
        path = diag / str(safe_relative(entry["path"]))
        if path.stat().st_size != entry["size"] or digest(path) != entry["sha256"]:
            fail("manifest validation failed: " + entry["path"])
        else:
            verified += 1
validation = {"files": len(manifest), "verified": verified, "missing_or_invalid": errors,
              "manifest_sha256": digest(diag / "manifest.jsonl"),
              "excludes_self": ["manifest.jsonl", "manifest-validation.json"]}
(diag / "manifest-validation.json").write_text(json.dumps(validation, indent=2, sort_keys=True) + "\n")
print("diagnostic9444: native_test_exit=" + native + " prebuild_exit=" + prebuild +
      " retained_files=" + str(verified) + " evidence_errors=" + str(len(errors)))
for error in errors:
    print("diagnostic9444: evidence: " + error, file=sys.stderr)
sys.exit(0 if not errors else 86)
PY
  collector_status=$?
  if [[ -n "$sampler_pid" ]]; then
    if stop_group "$sampler_pid" TERM /dev/null 5; then
      wait "$sampler_pid" || sampler_rc=$?
      sampler_status=$sampler_rc
    else
      collector_status=$evidence_exit
      sampler_status=unavailable
    fi
  fi
  result=$original
  if [[ "$test_status" =~ ^[0-9]+$ ]] && ((test_status != 0)); then
    result=$test_status
  elif [[ "$prebuild_status" =~ ^[0-9]+$ ]] && ((prebuild_status != 0)); then
    result=$prebuild_status
  elif ((result == 0 && collector_status != 0)); then
    result=$evidence_exit
  fi
  printf 'diagnostic9444: runner_exit=%s native_test_exit=%s prebuild_exit=%s collection_exit=%s\n' \
    "$result" "$test_status" "$prebuild_status" "$collector_status"
  exit "$result"
}
trap finish EXIT
trap 'on_signal INT' INT
trap 'on_signal TERM' TERM
trap 'on_signal HUP' HUP

cp -- "$script" "$diag/source/run.sh"
cp -- "$sampler" "$diag/source/sample.py"
head=$(git rev-parse --verify HEAD)
printf '%s\n' "$head" >"$diag/source/head.sha"
git cat-file commit "$head" >"$diag/source/head.commit"
if ! git cat-file -e "$base^{commit}" 2>/dev/null; then
  if ! git fetch --no-tags --depth=2 origin "$base" >"$diag/source/base-fetch.output" 2>&1; then
    printf '%s\n' "base commit $base unavailable after depth-2 fetch" >"$diag/source/base-unavailable.txt"
    printf '%s\n' 'diagnostic9444: approved base unavailable; no prebuild or test launched' >&2
    exit "$evidence_exit"
  fi
fi
git cat-file commit "$base" >"$diag/source/base.commit"
git diff --binary --full-index --no-ext-diff --no-textconv "$base..HEAD" >"$diag/source/scratch.diff"
python3 - "$base" "$head" "$diag/source" <<'PY'
import json, pathlib, subprocess, sys
base, head, destination = sys.argv[1:]
path = pathlib.Path(destination)
parents = [line.split(" ", 1)[1] for line in (path / "head.commit").read_text().split("\n\n", 1)[0].splitlines()
           if line.startswith("parent ")]
for parent in parents:
    (path / (parent + ".commit")).write_bytes(subprocess.check_output(["git", "cat-file", "commit", parent]))
(path / "parents.json").write_text(json.dumps({"head": head, "parents": parents, "base": base}, indent=2) + "\n")
if parents != [base]:
    raise SystemExit("diagnostic9444: scratch HEAD must be one commit directly on the approved base")
if subprocess.check_output(["git", "status", "--porcelain", "--untracked-files=normal"]):
    raise SystemExit("diagnostic9444: checkout is not clean; committed diff would not describe the run")
PY
python3 - "$diag/source/filter-proof.json" "$case_name" <<'PY'
import hashlib, json, pathlib, re, sys
output, case = sys.argv[1:]
checks = {
    "bazel/go/wrapper.sh": ['set -- -test.run "$pattern" "$@"', 'run_inner "$@"',
                             'LEGION_GO_CASE_RECORD=$record GO_TEST_WRAP=1 "$inner" "$@"'],
    "packages/envoy/scripts/dispatch-build-test.sh": [
        'if [[ -n "$dedicated" && ${TEST_TOTAL_SHARDS:-0} != 0 ]]; then',
        'exec "$wrapper" ${wrapper_args[@]+"${wrapper_args[@]}"} "$inner" ${filter[@]+"${filter[@]}"} "$@"'],
    "bazel/tools/with-tools.sh": ['exec "$wrapped" "$@"'],
    "bazel/sh/deadline.sh": ['timeout --signal=TERM --kill-after=30s "$seconds" "$@"'],
}
receipts = []
for name, snippets in checks.items():
    body = pathlib.Path(name).read_text()
    if any(snippet not in body for snippet in snippets):
        raise SystemExit("diagnostic9444: unsupported filter forwarding in " + name)
    receipts.append({"path": name, "sha256": hashlib.sha256(body.encode()).hexdigest(), "required_snippets": snippets})
build = pathlib.Path("packages/envoy/cmd/dispatch/BUILD.bazel").read_text()
match = re.search(r'dispatch_build_test\(\s*name = "dispatch_twobuild_same_test",(.*?)\n\)', build, re.S)
if not match or any(value not in match[1] for value in [
        'deadline = 120,', 'builds = {"DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build"}',
        'tag = "twobuild",', 'shard_count = 20,', 'inner = ":dispatch_twobuild_inner",']):
    raise SystemExit("diagnostic9444: selected target fixture or original 120s deadline changed")
proof = {"case": case, "filter": "^" + case + "$", "flag": "--test_arg=-test.run=^" + case + "$",
         "sharding": "disabled; dedicated shard filter branch requires TEST_TOTAL_SHARDS != 0",
         "ordering": "tagged wrapper prepends its -test.run; explicit Bazel test_arg remains last; Go flag parsing keeps its last value",
         "runtime_requirement": "one RUN and one PASS/FAIL for this case and no other top-level case, checked independently of native exit",
         "forwarding": receipts, "target_block": match[0]}
pathlib.Path(output).write_text(json.dumps(proof, indent=2, sort_keys=True) + "\n")
PY

source .github/scripts/ci-tools.sh
mkdir -p "$diag/tools/bin"
ci_tools_fetch bazelisk "$diag/tools/bin/bazel" >"$diag/tools/bazelisk-fetch.log" 2>&1
chmod +x "$diag/tools/bin/bazel"
bazel=$diag/tools/bin/bazel
ci_tools_digest bazelisk >"$diag/tools/bazelisk.expected-sha256"
sha256sum "$bazel" >"$diag/tools/bazelisk.sha256"
export PATH="$diag/tools/bin:$PATH"
export LEGION_BASE_SHA=$base
run_recorded bazel-version "$bazel" --version
run_recorded bun-install /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
common=(--config=ci --jobs=8 --local_resources=cpu=8 --local_resources=memory=24000
        "--build_metadata=COMMIT_SHA=$head" --sandbox_writable_path=/work/diag
        --nobuild_event_json_file_path_conversion
        --test_sharding_strategy=disabled --local_test_jobs=1 --test_output=all
        --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1
        "--test_arg=-test.run=^${case_name}\$")
prebuild_status=0
run_recorded prebuild "$bazel" build "${common[@]}" "--build_event_json_file=$diag/prebuild.bep.json" "$label" || prebuild_status=$?
printf '%s\n' "$prebuild_status" >"$diag/prebuild.exit"
((prebuild_status == 0)) || exit "$prebuild_status"
mkdir -p "$diag/observations"

"$bazel" info "${common[@]}" bazel-testlogs >"$diag/bazel-testlogs.path" 2>"$diag/bazel-testlogs.info-output"
"$bazel" info "${common[@]}" output_base >"$diag/output-base.path" 2>"$diag/output-base.info-output"
"$bazel" info "${common[@]}" server_pid >"$diag/bazel-server.pid" 2>"$diag/bazel-server.info-output"
testlogs=$(<"$diag/bazel-testlogs.path")
output_base=$(<"$diag/output-base.path")
server_pid=$(<"$diag/bazel-server.pid")
[[ "$server_pid" =~ ^[1-9][0-9]*$ ]] || { printf '%s\n' 'diagnostic9444: Bazel server PID unavailable' >&2; exit "$evidence_exit"; }
launch_group "$diag/sampler.exit" "$diag/sampler.output" python3 "$sampler" \
  --output "$diag/resources.jsonl" --stop "$diag/sampler.stop" --ready "$diag/sampler.ready" \
  --root-pid "$$" --root-pid "$server_pid" --max-seconds 600
sampler_pid=$launched_pid
python3 - "$diag/sampler.ready" "$sampler_pid" <<'PY'
import pathlib, sys, time
ready, pid = pathlib.Path(sys.argv[1]), int(sys.argv[2])
end = time.monotonic() + 30
while not ready.exists():
    if not pathlib.Path("/proc", str(pid)).exists() or time.monotonic() >= end:
        raise SystemExit("diagnostic9444: sampler did not initialize; no case launched")
    time.sleep(0.1)
PY

test_status=0
run_recorded test "$bazel" test "${common[@]}" \
  "--build_event_json_file=$diag/test.bep.json" "$label" || test_status=$?
printf '%s\n' "$test_status" >"$diag/test.exit"
exit "$test_status"
