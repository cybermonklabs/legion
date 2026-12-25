#!/usr/bin/env bash
set -euo pipefail
umask 077

readonly diag=/work/diag
readonly base=693099dd84f2f43f1acac4f2d4000a94999c57c4
readonly label=//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
readonly case_name=TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration
readonly shard_count=20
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
sampler_shutdown_error=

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
stdout_path = os.environ.get("DIAGNOSTIC9444_STDOUT")
stderr_path = os.environ.get("DIAGNOSTIC9444_STDERR")
if stdout_path and stderr_path:
    with open(stdout_path, "wb") as out, open(stderr_path, "wb") as err:
        child = subprocess.Popen(sys.argv[2:], stdout=out, stderr=err)
else:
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

record_command() {
  local name=$1
  shift
  python3 - "$diag/commands/$name.argv.json" "$@" <<'PY'
import json, sys
with open(sys.argv[1], "x", encoding="utf-8") as out:
    json.dump(sys.argv[2:], out, indent=2)
    out.write("\n")
PY
  printf '%q ' "$@" >"$diag/commands/$name.command"
  printf '\n' >>"$diag/commands/$name.command"
}

run_recorded() {
  local name=$1 rc=0
  shift
  record_command "$name" "$@"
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

run_info() {
  local name=$1 destination=$2 rc=0
  shift 2
  record_command "$name" "$@"
  record_event command_start "$name"
  active_name=$name
  DIAGNOSTIC9444_STDOUT=$destination DIAGNOSTIC9444_STDERR=$diag/commands/$name.stderr \
    launch_group "$diag/commands/$name.exit" "$diag/commands/$name.launcher-output" "$@"
  active_pid=$launched_pid
  wait "$active_pid" || rc=$?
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
  if [[ -n "$sampler_pid" ]]; then
    touch "$diag/sampler.stop"
    if ! python3 - "$diag/sampler.exit" "$sampler_pid" <<'PY'
import pathlib, sys, time
status, pid = pathlib.Path(sys.argv[1]), int(sys.argv[2])
end = time.monotonic() + 30
while not status.is_file():
    if not pathlib.Path("/proc", str(pid)).exists() or time.monotonic() >= end:
        raise SystemExit(1)
    time.sleep(0.1)
PY
    then
      sampler_shutdown_error="resource sampler required forced shutdown"
    fi
    if stop_group "$sampler_pid" TERM "$diag/sampler-shutdown.json" 5; then
      wait "$sampler_pid" || sampler_rc=$?
      sampler_status=$sampler_rc
      if [[ -f "$diag/sampler.exit" ]]; then
        sampler_status=$(<"$diag/sampler.exit")
      fi
    else
      sampler_shutdown_error="resource sampler could not be stopped and reaped"
      sampler_status=unavailable
    fi
  fi
  if [[ "$prebuild_status" =~ ^[0-9]+$ ]]; then
    printf '%s\n' "$prebuild_status" >"$diag/prebuild.exit"
  fi
  if [[ "$test_status" =~ ^[0-9]+$ ]]; then
    printf '%s\n' "$test_status" >"$diag/test.exit"
  fi
  record_event collection_start "$original" "$prebuild_status" "$test_status" "$sampler_status"
  python3 - "$diag" "$root" "$target_path" "$label" "$case_name" "$testlogs" "$output_base" \
    "$prebuild_status" "$test_status" "$sampler_status" "$original" "$received_signal" "$sampler_shutdown_error" "$shard_count" <<'PY'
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
import xml.etree.ElementTree as ET

(diag_text, root_text, target, label, case, testlogs_text, output_base_text,
 prebuild, native, sampler_status, original, signal, sampler_shutdown_error, shard_count) = sys.argv[1:]
shard_count = int(shard_count)
diag = Path(diag_text)
retained = diag / "retained"
errors = []
links = []
roots = {}
selected_events = []
bep_outputs = []
selected_summaries = []
test_finished = []
shard_sources = collections.defaultdict(list)
if sampler_shutdown_error:
    errors.append(sampler_shutdown_error)

def fail(message):
    if message not in errors:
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
        if (not real.is_dir() or within(real, diag) or
                not (within(real, Path(root_text).parent) or within(real, Path("/work")))):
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
                if "finished" in event:
                    test_finished.append(event["finished"])
                summary_identity = event.get("id", {}).get("testSummary")
                if summary_identity and summary_identity.get("label") == label:
                    selected_summaries.append(event.get("testSummary", {}))
                identity = event.get("id", {}).get("testResult")
                if not identity:
                    continue
                if identity.get("label") != label:
                    fail("BEP contains an unselected test result: " + str(identity.get("label")))
                    continue
                result = event.get("testResult", {})
                selected_events.append({"identity": identity, "status": result.get("status"),
                                        "cachedLocally": result.get("cachedLocally", False),
                                        "cachedRemotely": result.get("executionInfo", {}).get("cachedRemotely", False),
                                        "executionInfo": result.get("executionInfo", {})})
                for output in result.get("testActionOutput", []):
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
                        shard = identity.get("shard")
                        if type(shard) is not int or not 1 <= shard <= shard_count:
                            raise ValueError("invalid_BEP_shard")
                        if not relative.parts or relative.parts[0] != f"shard_{shard}_of_{shard_count}":
                            raise ValueError("BEP_output_shard_does_not_match_identity")
                        if name == "test.log":
                            shard_sources[shard].append((str(target_root.resolve()), relative.parent.as_posix()))
                        bep_outputs.append({"name": name, "source": str(path), "identity": identity,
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


all_retained = sorted(path for path in retained.rglob("*") if path.is_file())
logs = [path for path in all_retained if path.name == "test.log"]
counts = []
native_skips = []
selected_shards = []
shard_directories = {}
population_runs = collections.Counter()
population_ends = collections.Counter()
case_shards = collections.defaultdict(list)
expected_cases = []
try:
    proof = json.loads((diag / "source/selection-proof.json").read_text())
    expected_cases = proof["expected_top_level_cases"]
    if (not isinstance(expected_cases, list) or not expected_cases or
            any(not isinstance(name, str) for name in expected_cases) or
            len(expected_cases) != len(set(expected_cases)) or proof["shards"] != shard_count or
            case not in expected_cases):
        raise ValueError("invalid_expected_population")
except (OSError, ValueError, KeyError, TypeError):
    fail("normal selection proof missing or invalid")
if native != "not_started":
    if not roots:
        fail("no selected target output directory was retained")
    if len(selected_events) != shard_count:
        fail(f"expected {shard_count} selected target BEP results; found {len(selected_events)}")
    if len(test_finished) != 1:
        fail("test BEP completion missing or repeated")
    for event in selected_events:
        identity = event["identity"]
        shard = identity.get("shard")
        if (type(identity.get("run")) is not int or identity["run"] != 1 or
                type(identity.get("attempt")) is not int or identity["attempt"] != 1 or
                type(shard) is not int or not 1 <= shard <= shard_count):
            fail("selected target BEP result has invalid run/attempt/shard: " + str(identity))
        else:
            selected_shards.append(shard)
        if event["cachedLocally"] or event["cachedRemotely"]:
            fail("selected target BEP result was cached: " + str(identity))
        if event["status"] not in {"PASSED", "FAILED", "TIMEOUT"}:
            fail("selected target BEP result skipped or has no executable outcome: " + str(identity))
        if native == "0" and event["status"] != "PASSED":
            fail("native success disagrees with a shard BEP result")
    if sorted(selected_shards) != list(range(1, shard_count + 1)):
        fail("selected shard census has duplicate or missing shards: " + str(sorted(selected_shards)))
    if len(selected_summaries) != 1:
        fail("expected one selected target BEP test summary")
    else:
        bep_summary = selected_summaries[0]
        if (bep_summary.get("totalRunCount") != shard_count or bep_summary.get("runCount") != 1 or
                bep_summary.get("shardCount") != shard_count):
            fail("BEP summary does not describe one complete20shard run")
        if bep_summary.get("attemptCount", 1) != 1:
            fail("BEP summary includes repeated attempts")
        if bep_summary.get("totalNumCached", 0):
            fail("BEP summary includes cached shards")
    for shard in range(1, shard_count + 1):
        candidates = shard_sources[shard]
        if len(candidates) != 1:
            fail(f"shard {shard} needs one BEP test.log source; found {len(candidates)}")
            continue
        source_root, relative = candidates[0]
        destination_root = root_destinations.get(source_root)
        if destination_root is None:
            fail(f"shard {shard} has no retained target root")
            continue
        directory = diag / destination_root / relative
        shard_directories[shard] = directory
        for name in ("test.log", "test.xml"):
            path = directory / name
            if not path.is_file() or not path.stat().st_size:
                fail(f"shard {shard} required evidence missing or empty: {name}")
        outputs = directory / "test.outputs"
        if not outputs.is_dir():
            fail(f"shard {shard} test.outputs directory missing")
        else:
            if not any((outputs / name).is_file() and (outputs / name).stat().st_size
                       for name in ("services-start.json", "services-start.jsonl")):
                fail(f"shard {shard} services-start record missing")
            if not any(path.is_file() for path in outputs.rglob("postgres-*.log")):
                fail(f"shard {shard} PostgreSQL service log missing")
            records = sorted((outputs / "casecap").glob("*.jsonl"))
            if not records:
                fail(f"shard {shard} casecap JSONL missing")
            for path in records:
                try:
                    rows = [json.loads(line) for line in path.read_text().splitlines()]
                    if not rows or rows[-1] != {"complete": True}:
                        raise ValueError("casecap_not_complete")
                except (OSError, ValueError):
                    fail(f"shard {shard} casecap record incomplete: {path.name}")
    expected_logs = {directory / "test.log" for directory in shard_directories.values()}
    if set(logs) != expected_logs:
        fail("retained test.log files do not match the20 BEP shard sources")
    if not any(path.name.startswith("twobuild-consumption") and path.suffix == ".json"
               for path in all_retained):
        fail("two-build consumption observations missing")

run_re = re.compile(r"^=== RUN\s+(\S+)\s*$")
end_re = re.compile(r"^--- (PASS|FAIL|SKIP):\s+(\S+)(?:\s|$)")
for shard, directory in sorted(shard_directories.items()):
    path = directory / "test.log"
    run_counts = collections.Counter()
    end_counts = collections.Counter()
    events = []
    try:
        with path.open(encoding="utf-8", errors="replace") as source:
            for number, line in enumerate(source, 1):
                line = re.sub(r"[\x00-\x08\x0b-\x1f\x7f]", "", line.rstrip("\n"))
                run = run_re.match(line)
                end = end_re.match(line)
                if run and "/" not in run[1]:
                    run_counts[run[1]] += 1
                    case_shards[run[1]].append(shard)
                    events.append({"line": number, "event": "RUN", "case": run[1]})
                if end and "/" not in end[2]:
                    end_counts[(end[1], end[2])] += 1
                    events.append({"line": number, "event": end[1], "case": end[2]})
    except OSError:
        fail(f"shard {shard} test.log unreadable")
    counts.append({"shard": shard, "file": str(path.relative_to(diag)), "runs": dict(run_counts),
                   "outcomes": [{"event": key[0], "case": key[1], "count": value}
                                for key, value in sorted(end_counts.items())], "events": events})
    population_runs.update(run_counts)
    population_ends.update(end_counts)
    for name, count in run_counts.items():
        if count != 1 or sum(value for (event, terminal), value in end_counts.items() if terminal == name) != 1:
            fail(f"shard {shard} top-level RUN/terminal count invalid: {name}")
    if any(name not in run_counts for event, name in end_counts):
        fail(f"shard {shard} terminal case has no RUN")
    try:
        document = ET.parse(directory / "test.xml")
        xml_cases = collections.Counter()
        for node in document.iter("testcase"):
            name = node.get("name", "")
            if "/" in name:
                continue
            xml_cases[name] += 1
            skipped = node.find("skipped")
            if skipped is not None:
                native_skips.append({"shard": shard, "case": name,
                                     "file": str((directory / "test.xml").relative_to(diag)),
                                     "message": skipped.get("message", ""), "reason": "".join(skipped.itertext())})
                if end_counts[("SKIP", name)] != 1:
                    fail(f"shard {shard} XML/log skip disagreement: {name}")
        if xml_cases != run_counts:
            fail(f"shard {shard} XML top-level population differs from RUN population")
    except (OSError, ET.ParseError):
        fail(f"shard {shard} test.xml unreadable or incomplete")
if native != "not_started":
    if population_runs != {name: 1 for name in expected_cases}:
        missing = sorted(set(expected_cases) - set(population_runs))
        extra = sorted(set(population_runs) - set(expected_cases))
        repeated = sorted(name for name, count in population_runs.items() if count != 1)
        fail(f"full source-tagged RUN population mismatch: missing={missing}, extra={extra}, repeated={repeated}")
    if population_runs[case] != 1 or sum(population_ends[(event, case)] for event in ("PASS", "FAIL")) != 1 or population_ends[("SKIP", case)]:
        fail("selected migration must RUN and terminate PASS/FAIL exactly once across all shards")
    if native == "0" and any(event == "FAIL" for event, name in population_ends):
        fail("native success disagrees with a top-level FAIL")

observations = sorted(path for path in (diag / "observations").rglob("*") if path.is_file())
child_receipts = []
capture_summary = []
observation_events = collections.Counter()
observation_phases = collections.Counter()
process_observations = collections.defaultdict(list)
snapshot_summary = []
unavailable_observations = []

def attributed_shard(record):
    output_dir = record.get("outputs_dir") or ""
    matched = re.search(r"(?:^|/)shard_([1-9][0-9]*)_of_20(?:/|$)", output_dir)
    if matched and 1 <= int(matched[1]) <= shard_count:
        return int(matched[1])
    test = (record.get("test") or "").split("/", 1)[0]
    candidates = case_shards.get(test, [])
    return candidates[0] if len(candidates) == 1 else None

def captured_file(record, expected_field="bytes"):
    name = record.get("path")
    if not isinstance(name, str) or safe_relative(name).name != name:
        raise ValueError("invalid_observation_basename")
    path = diag / "observations" / name
    if path.is_symlink() or not path.is_file():
        raise ValueError("observation_file_missing")
    expected = record.get(expected_field)
    if type(expected) is not int or expected < 0 or path.stat().st_size != expected:
        raise ValueError("observation_byte_count_differs")
    if record.get("truncated"):
        raise ValueError("observation_truncated")
    return name

if native != "not_started":
    if not observations:
        fail("Go observation files missing")
    for path in observations:
        if path.suffix != ".jsonl":
            continue
        try:
            with path.open(encoding="utf-8") as source:
                for number, line in enumerate(source, 1):
                    try:
                        record = json.loads(line)
                        if not isinstance(record, dict):
                            raise ValueError("observation_not_object")
                    except ValueError:
                        fail(f"unreadable Go observation JSONL: {path.name}:{number}")
                        continue
                    event = record.get("event", "")
                    observation_events[event] += 1
                    if path.name.startswith("process-"):
                        process_observations[path.name].append(record)
                    if event in {"cmdtest_child_started", "cmdtest_child_exited"}:
                        child_receipts.append(record)
                    if (record.get("capture_error") or "capture_error" in event.lower() or
                            "receipt_error" in event.lower() or event == "cmdtest_child_start_error"):
                        fail("Go command receipt or capture error recorded in " + path.name + ": " + event)
                    if event.endswith("_unavailable") or record.get("available") is False:
                        unavailable_observations.append({"file": path.name, "line": number, "record": record})
                    if record.get("phase"):
                        observation_phases[record["phase"]] += 1
                    if event in {"stacks", "probe_output"}:
                        try:
                            if record.get("available") is not True:
                                raise ValueError("capture_unavailable")
                            captured_file(record)
                            if event == "probe_output" and record.get("written") != record.get("bytes"):
                                raise ValueError("probe_capture_written_differs")
                        except (OSError, ValueError) as error:
                            fail("Go output capture invalid in " + path.name + ": " + str(error))
        except OSError:
            fail("unreadable Go observation JSONL: " + path.name)
    ignored_observers = []
    if not observation_events["test_phase"]:
        fail("test phase observations missing")
    observer_shards = []
    for process_file, records in process_observations.items():
        pid = records[0].get("pid")
        scheduled = [row for row in records if row.get("event") == "snapshot_scheduled"]
        fired = [row for row in records if row.get("event") == "snapshot_fired"]
        stopped = [row for row in records if row.get("event") == "snapshot_stopped"]
        if not scheduled and not fired and not stopped:
            continue
        if not any(row.get("event") == "test_phase" for row in records):
            ignored_observers.append({"file": process_file, "pid": pid,
                                      "reason": "no executed test phase; selection/listing process"})
            continue
        shard = attributed_shard((scheduled or fired or stopped)[0])
        if shard is None:
            fail("snapshot observer lacks original20shard attribution: " + str(pid))
        else:
            observer_shards.append(shard)
        if len(scheduled) != 1 or len(fired) > 1 or len(stopped) != 1:
            fail("snapshot observer lifecycle incomplete or repeated: " + str(pid))
        reached = bool(fired)
        if stopped:
            remaining = stopped[-1].get("remaining_ns")
            if type(remaining) is not int:
                fail("snapshot stop lacks effective deadline: " + str(pid))
            elif remaining <= 5_000_000_000:
                reached = True
            if stopped[-1].get("fired") is not bool(fired):
                fail("snapshot stop/fired receipt disagreement: " + str(pid))
        if reached and not fired:
            fail("shard reached pre-cancellation trigger window without snapshot: " + str(shard))
        if fired:
            trigger = fired[0]
            if type(trigger.get("remaining_ns")) is not int or trigger["remaining_ns"] <= 0:
                fail("snapshot did not precede cancellation: " + str(pid))
            stacks = [row for row in records if row.get("event") == "stacks" and row.get("trigger") == "pre-cancel"]
            postgres = [row for row in records if row.get("event") in
                        {"postgres_sample", "postgres_unavailable", "postgres_sample_unavailable"}]
            finished = [row for row in records if row.get("event") == "snapshot_finished"]
            if len(stacks) != 1 or len(postgres) != 1 or len(finished) != 1:
                fail("triggered pre-cancellation snapshot missing stack/SQL/finished receipt: " + str(pid))
            for request in (row for row in records if row.get("event") == "child_stacks"):
                child_rows = [row for values in process_observations.values() for row in values
                              if row.get("pid") == request.get("child_pid")]
                if request.get("available") is True and not any(
                        row.get("event") == "stacks" and row.get("trigger") == "SIGUSR1" for row in child_rows):
                    fail("signalled child has no stack capture receipt: " + str(request.get("child_pid")))
        snapshot_summary.append({"pid": pid, "shard": shard, "reached_trigger_window": reached,
                                 "scheduled": scheduled, "fired": fired, "stopped": stopped})
    if sorted(observer_shards) != list(range(1, shard_count + 1)):
        fail("pre-cancellation observer lifecycle missing or duplicated for a shard")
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
                if not receipt.get("test") or attributed_shard(receipt) is None:
                    raise ValueError("child_receipt_test_or_shard_missing")
                if type(receipt.get("remaining_ns")) is not int:
                    raise ValueError("child_receipt_deadline_missing")
                expected, written = receipt.get("capture_expected"), receipt.get("capture_written")
                if type(expected) is not int or type(written) is not int or expected < 0 or expected != written:
                    raise ValueError("capture_byte_count_invalid")
            if end["capture_written"] < start["capture_written"] or end["capture_written"] != path.stat().st_size:
                raise ValueError("capture_byte_count_differs_from_file")
            if start.get("test") != end.get("test") or attributed_shard(start) != attributed_shard(end):
                raise ValueError("child_receipt_attribution_changed")
            capture_summary.append({"parent_pid": parent, "pid": pid, "output": output,
                                    "test": end["test"], "shard": attributed_shard(end),
                                    "bytes": end["capture_written"], "exit_code": end["exit_code"]})
        except (OSError, ValueError) as error:
            fail("child capture invalid: " + str(key) + " (" + str(error) + ")")
    for path in observations:
        if path.name.startswith("cmdtest-parent-") and path.suffix == ".log" and path.name not in captured_outputs:
            fail("child capture file has no complete receipt pair: " + path.name)
    markers = (b"DIAGNOSTIC9444_CAPTURE_ERROR", b"DIAGNOSTIC9444_RECEIPT_ERROR")
    marker_sources = set(logs) | set((diag / "commands").glob("*.output")) | {
        path for path in observations if path.suffix == ".log"}
    for path in sorted(marker_sources):
        with path.open("rb") as source:
            overlap = b""
            while chunk := source.read(1024 * 1024):
                if any(marker in overlap + chunk for marker in markers):
                    fail("explicit Go receipt or capture error marker in " + str(path.relative_to(diag)))
                    break
                overlap = chunk[-max(map(len, markers)):]

if native == "not_started":
    ignored_observers = []
resource_summary = {"starts": 0, "samples": 0, "ends": 0, "unavailable_files": {},
                    "process_records": 0, "process_cgroup_records": 0, "errors": []}
resources = diag / "resources.jsonl"
executable_identities = {}
if resources.is_file():
    try:
        with resources.open(encoding="utf-8") as source:
            for line in source:
                record = json.loads(line)
                if record.get("errors"):
                    resource_summary["errors"].extend(record["errors"])
                    fail("resource sampler recorded inventory errors")
                if record.get("event") == "start":
                    resource_summary["starts"] += 1
                    layout = record.get("cgroups", {})
                    resource_summary["cgroups"] = layout
                    if layout.get("errors") or not layout.get("mounts") or "raw" not in layout.get("membership", {}):
                        fail("resource sampler cgroup membership unavailable or invalid")
                if record.get("event") == "sample":
                    resource_summary["samples"] += 1
                    resource_summary["process_records"] += len(record.get("processes", []))
                    for process in record.get("processes", []):
                        if "raw" in process.get("cgroup", {}):
                            resource_summary["process_cgroup_records"] += 1
                        executable = process.get("exe", {})
                        if all(key in executable for key in ("path", "device", "inode", "mtime_ns", "size")):
                            key = tuple(executable[name] for name in ("device", "inode", "mtime_ns", "size"))
                            executable_identities.setdefault(key, set()).add(executable["path"])
                    for path, probe in record.get("resources", {}).items():
                        if "unavailable" in probe:
                            resource_summary["unavailable_files"][path] = probe["unavailable"]
                    for mount in resource_summary.get("cgroups", {}).get("mounts", []):
                        if mount.get("version") != 2:
                            continue
                        for name in ("cpu.max", "cpu.stat", "memory.max", "memory.events",
                                     "cpu.pressure", "io.pressure", "memory.pressure"):
                            path = str(Path(mount["path"]) / name)
                            if "raw" not in record.get("resources", {}).get(path, {}):
                                fail("required cgroup resource probe unavailable: " + path)
                elif record.get("event") == "end":
                    resource_summary["ends"] += 1
                    resource_summary["end_reason"] = record.get("reason")
                    if record.get("errors_seen"):
                        fail("resource sampler ended with recorded errors")
                elif record.get("event") == "sample_error":
                    fail("resource sampler recorded a sample error")
        if resource_summary["starts"] != 1 or resource_summary["samples"] < 1 or resource_summary["ends"] != 1:
            fail("resource observation interval is incomplete")
        if not resource_summary["process_records"]:
            fail("resource sampler captured no runner descendants")
        if not resource_summary["process_cgroup_records"]:
            fail("resource sampler captured no process cgroup membership")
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

required = ["source/scratch.diff", "source/head.commit", "source/head.sha", "source/parents.json",
            "source/base.commit", "source/run.sh", "source/sample.py", "source/selection-proof.json",
            "commands/prebuild.argv.json", "commands/prebuild.command", "commands/prebuild.output",
            "commands/prebuild.exit", "prebuild.exit", "prebuild.bep.json",
            "tools/bazelisk.expected-sha256", "tools/bazelisk.sha256", "tools/bin/bazel"]
if native != "not_started":
    required += ["commands/test.argv.json", "commands/test.command", "commands/test.output",
                 "commands/test.exit", "test.exit", "test.bep.json", "resources.jsonl", "sampler.exit",
                 "commands/sampler.argv.json", "sampler-shutdown.json"]
    required += [f"commands/{name}.{suffix}" for name in ("bazel-testlogs", "output-base", "bazel-server")
                 for suffix in ("argv.json", "command", "exit")]
    required += ["bazel-testlogs.path", "output-base.path", "bazel-server.pid"]
for name in required:
    path = diag / name
    if not path.is_file() or not path.stat().st_size:
        fail("required evidence missing or empty: " + name)
try:
    ancestry = json.loads((diag / "source/parents.json").read_text())
    if ancestry["parents"] != [ancestry["base"]] or ancestry["base"] != "693099dd84f2f43f1acac4f2d4000a94999c57c4":
        raise ValueError("scratch_not_direct_child")
    if (diag / "source/head.sha").read_text().strip() != ancestry["head"]:
        raise ValueError("head_identity_disagrees")
    head_body = (diag / "source/head.commit").read_bytes()
    base_body = (diag / "source/base.commit").read_bytes()
    commit_hash = lambda body: hashlib.sha1(b"commit " + str(len(body)).encode() + b"\0" + body).hexdigest()
    if commit_hash(head_body) != ancestry["head"] or commit_hash(base_body) != ancestry["base"]:
        raise ValueError("commit_object_digest_disagrees")
    recorded_parents = [line[7:] for line in head_body.decode().split("\n\n", 1)[0].splitlines()
                        if line.startswith("parent ")]
    if recorded_parents != [ancestry["base"]]:
        raise ValueError("head_commit_parent_disagrees")
except (OSError, ValueError, KeyError):
    fail("source direct-parent scratch ancestry invalid")
for name in ("prebuild", "test"):
    if name == "test" and native == "not_started":
        continue
    try:
        argv = json.loads((diag / f"commands/{name}.argv.json").read_text())
        if argv[1] != ("build" if name == "prebuild" else "test") or argv.count(label) != 1:
            raise ValueError("wrong_command_or_target")
        for required_flag in ("--config=ci", "--nocache_test_results", "--runs_per_test=1", "--flaky_test_attempts=1"):
            if argv.count(required_flag) != 1:
                raise ValueError("missing_or_repeated_flag:" + required_flag)
        if any(flag.startswith(("--test_arg", "--test_filter", "--test_sharding_strategy", "--local_test_jobs",
                                "--test_timeout", "--test_env=GOMAXPROCS")) for flag in argv):
            raise ValueError("caller_changes_normal_selection_or_budget")
    except (OSError, ValueError, IndexError, TypeError):
        fail("actual command argv violates normal target contract: " + name)
try:
    expected_digest = (diag / "tools/bazelisk.expected-sha256").read_text().strip()
    if digest(diag / "tools/bin/bazel") != expected_digest:
        raise ValueError("tool_digest_mismatch")
except (OSError, ValueError):
    fail("pinned Bazelisk tool digest missing or invalid")
try:
    prebuild_events = [json.loads(line) for line in (diag / "prebuild.bep.json").read_text().splitlines()]
    prebuild_finished = [event["finished"] for event in prebuild_events if "finished" in event]
    if len(prebuild_finished) != 1 or prebuild == "0" and not prebuild_finished[0].get("overallSuccess"):
        raise ValueError("prebuild_completion_invalid")
    if any(event.get("id", {}).get("testResult") for event in prebuild_events):
        raise ValueError("prebuild_executed_tests")
except (OSError, ValueError):
    fail("prebuild BEP missing, incomplete or invalid")

summary = {"prebuild_exit": prebuild, "native_test_exit": native, "sampler_exit": sampler_status,
           "incoming_runner_exit": original, "received_signal": signal,
           "selected_target": label, "selected_case": case, "selected_results": selected_events,
           "selected_shards": sorted(selected_shards), "selected_summaries": selected_summaries,
           "test_finished": test_finished,
           "expected_top_level_cases": expected_cases, "native_top_level_skips": native_skips,
           "snapshots": snapshot_summary, "unavailable_observations": unavailable_observations,
           "ignored_observers": ignored_observers,
           "interpretation": "observation-only diagnostic; no product-check pass or outside-cause inference",
           "target_roots": root_destinations, "resolved_symlinks": links, "bep_outputs": bep_outputs,
           "case_counts": counts, "resources": resource_summary,
           "child_captures": capture_summary, "executable_hashes": "executables.json",
           "observation_events": dict(observation_events), "observation_phases": dict(observation_phases),
           "missing_or_invalid": errors,
           "collected_at": datetime.datetime.now(datetime.timezone.utc).isoformat()}

manifest = []
for path in sorted(diag.rglob("*")):
    if path.name in {"collection.json", "manifest.jsonl", "manifest-validation.json"} and path.parent == diag:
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
summary["evidence_exit"] = 0 if not errors else 86
(diag / "collection.json").write_text(json.dumps(summary, indent=2, sort_keys=True) + "\n")
manifest.append({"path": "collection.json", "size": (diag / "collection.json").stat().st_size,
                 "sha256": digest(diag / "collection.json")})
manifest.sort(key=lambda entry: entry["path"])
with (diag / "manifest.jsonl").open("w", encoding="utf-8") as output:
    for entry in manifest:
        output.write(json.dumps(entry, sort_keys=True) + "\n")
verified = 0
with (diag / "manifest.jsonl").open(encoding="utf-8") as source:
    for line in source:
        try:
            entry = json.loads(line)
            path = diag / str(safe_relative(entry["path"]))
            if path.stat().st_size != entry["size"] or digest(path) != entry["sha256"]:
                raise ValueError("artifact_changed")
            verified += 1
        except (OSError, ValueError):
            fail("manifest validation failed: " + entry["path"])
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
python3 - "$diag/source/selection-proof.json" "$case_name" "$shard_count" "$base" <<'PY'
import hashlib, json, pathlib, re, subprocess, sys
output, selected_case, shards, base = sys.argv[1:]
package = pathlib.Path("packages/envoy/cmd/dispatch")
build = (package / "BUILD.bazel").read_text()
match = re.search(r'dispatch_build_test\(\s*name = "dispatch_twobuild_same_test",(.*?)\n\)', build, re.S)
if not match or any(value not in match[1] for value in [
        'deadline = 120,', 'builds = {"DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build"}',
        'tag = "twobuild",', 'shard_count = 20,', 'inner = ":dispatch_twobuild_inner",',
        'DISPATCH_TWOBUILD_DEDICATED_TESTS = ",".join(_TWOBUILD_LONG_CASES),']):
    raise SystemExit("diagnostic9444: selected target fixture, normal sharding or original 120s deadline changed")
base_build = subprocess.check_output(["git", "show", base + ":" + str(package / "BUILD.bazel")], text=True)
base_match = re.search(r'dispatch_build_test\(\s*name = "dispatch_twobuild_same_test",(.*?)\n\)', base_build, re.S)
if not base_match or base_match[0] != match[0]:
    raise SystemExit("diagnostic9444: selected target differs from the approved base")
dedicated = re.search(r"_TWOBUILD_LONG_CASES = \[(.*?)\n\]", build, re.S)
base_dedicated = re.search(r"_TWOBUILD_LONG_CASES = \[(.*?)\n\]", base_build, re.S)
if not dedicated or not base_dedicated or dedicated[0] != base_dedicated[0]:
    raise SystemExit("diagnostic9444: normal dedicated shard population differs from the base")
names = set()
sources = []
test_func = re.compile(r"^func\s+((?:Test|Fuzz|Example)(?:[^a-z][A-Za-z0-9_]*)?)\s*\(", re.M)
for path in sorted(package.glob("*_test.go")):
    body = path.read_text()
    header = re.split(r"^\s*package\s+", body, maxsplit=1, flags=re.M)[0]
    constraint = re.search(r"^\s*//go:build\s*(.*?)\s*$", header, re.M)
    if not constraint:
        continue
    expression = constraint[1]
    if expression != "twobuild":
        if "twobuild" in re.findall(r"[A-Za-z0-9_.]+", expression):
            raise SystemExit("diagnostic9444: unsupported tagged selection in " + str(path))
        continue
    declared = sorted(set(test_func.findall(body)) - {"TestMain"})
    names.update(declared)
    sources.append({"path": str(path), "sha256": hashlib.sha256(body.encode()).hexdigest(), "cases": declared})
if selected_case not in names or not names:
    raise SystemExit("diagnostic9444: selected migration absent from full source-tagged population")
selection_files = ["bazel/go/wrapper.sh", "tools/tagged-tests/tagged.go",
                   "packages/envoy/scripts/dispatch-build-test.sh", "bazel/tools/with-tools.sh",
                   "bazel/sh/deadline.sh", "packages/envoy/scripts/defs.bzl",
                   "packages/envoy/cmd/dispatch/BUILD.bazel"]
selection_sources = []
for name in selection_files:
    body = pathlib.Path(name).read_bytes()
    if not name.endswith("BUILD.bazel") and body != subprocess.check_output(["git", "show", base + ":" + name]):
        raise SystemExit("diagnostic9444: normal selection or budget wrapper changed: " + name)
    selection_sources.append({"path": name, "sha256": hashlib.sha256(body).hexdigest()})
proof = {"selected_case": selected_case, "shards": int(shards), "deadline_seconds": 120,
         "expected_top_level_cases": sorted(names), "tagged_sources": sources,
         "selection_sources": selection_sources, "target_block": match[0],
         "selection": "normal target and wrapper; no caller filter, shard override or per-case execution",
         "runtime_requirement": "all20 uncached BEP results; each source-tagged top-level RUN exactly once; native skips retained separately"}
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
        --test_output=all --nocache_test_results --runs_per_test=1 --flaky_test_attempts=1)
prebuild_status=0
run_recorded prebuild "$bazel" build "${common[@]}" "--build_event_json_file=$diag/prebuild.bep.json" "$label" || prebuild_status=$?
printf '%s\n' "$prebuild_status" >"$diag/prebuild.exit"
((prebuild_status == 0)) || exit "$prebuild_status"
mkdir -p "$diag/observations"

run_info bazel-testlogs "$diag/bazel-testlogs.path" "$bazel" info "${common[@]}" bazel-testlogs
run_info output-base "$diag/output-base.path" "$bazel" info "${common[@]}" output_base
run_info bazel-server "$diag/bazel-server.pid" "$bazel" info "${common[@]}" server_pid
testlogs=$(<"$diag/bazel-testlogs.path")
output_base=$(<"$diag/output-base.path")
server_pid=$(<"$diag/bazel-server.pid")
[[ "$server_pid" =~ ^[1-9][0-9]*$ ]] || { printf '%s\n' 'diagnostic9444: Bazel server PID unavailable' >&2; exit "$evidence_exit"; }
sampler_args=(python3 "$sampler" --output "$diag/resources.jsonl" --stop "$diag/sampler.stop"
              --ready "$diag/sampler.ready" --root-pid "$$" --root-pid "$server_pid" --max-seconds 21600)
record_command sampler "${sampler_args[@]}"
launch_group "$diag/sampler.exit" "$diag/sampler.output" "${sampler_args[@]}"
sampler_pid=$launched_pid
python3 - "$diag/sampler.ready" "$sampler_pid" <<'PY'
import pathlib, sys, time
ready, pid = pathlib.Path(sys.argv[1]), int(sys.argv[2])
end = time.monotonic() + 30
while not ready.exists():
    if not pathlib.Path("/proc", str(pid)).exists() or time.monotonic() >= end:
        raise SystemExit("diagnostic9444: sampler did not initialize; no target test launched")
    time.sleep(0.1)
PY

test_status=0
run_recorded test "$bazel" test "${common[@]}" \
  "--build_event_json_file=$diag/test.bep.json" "$label" || test_status=$?
printf '%s\n' "$test_status" >"$diag/test.exit"
exit "$test_status"
