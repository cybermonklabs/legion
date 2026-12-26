#!/usr/bin/env python3
"""Proof parsing, selection, and packaging helpers for INFRA-7290 physical corpus proofs."""
import argparse
import hashlib
import json
import math
import pathlib
import re
import sys

HEX40 = re.compile(r"^[0-9a-f]{40}$")
HEX64 = re.compile(r"^[0-9a-f]{64}$")
DIGITS = re.compile(r"^[0-9]+$")
FORBIDDEN = ("SNAPSHOT_TEMPLATE", "STOP_AFTER", "LIMITS_PART", "LIMITS_PHASES", "STATEMENT_CAPTURE",
             "COVERAGE_ONLY", "HEAD_LOAD_ONLY")
DEFAULT_BASE = "86f1deaeeefb2fe0d5c6b66d9ef27ec652a7fa53"
DEFAULT_MEASURE = "3176f7a37bd36ab21b62a5e5eab02ee933375a4f"
DEFAULT_DEPLOYED = "27e1d7d46385609815ad105be1fdf5466c481393"
CORPUS_HASHES = {
    "shapes.json": "15ef6ba7b815ecde2839cb2e0ddc01d352ac7d965193097cff357e2599f63b35",
    "writes.json": "c09f47038e9e48e35162c77112e2dc840a46901d01dfe1f0fb5d815644dd6340",
    "skeletons.json": "97a9858c69f0eedaa12db4ed297f9dad49be062ccf04e6bdc06e5d1c7a493a71",
    "links-read.jsonl": "d79a3d100ecf1326c6df44d5c3935dacb7cda8557ab4563bc3da51979b9bb2df",
    "counted-relations.txt": "2ccc4f0a29fdb3e8f6d708f954a554a3f671e1f05100534d13378fd63844e576",
}
HEAD_BYTES_LIMIT = 100000
V2_P95_MS = 300
V2_P99_MS = 1000
V2_LIST = "/api/v2/projects/PRJC/artifacts"
V1_LIST = "/api/v1/projects/PRJC/artifacts"
NATIVE_STATUS = re.compile(r"^--- (PASS|FAIL|SKIP): TestSearchReadsOnCorpus\b", re.M)
NATIVE_READ = re.compile(
    r"reads: statement=(fused|keyword) query=([^ ]+) class=([^ ]+) shared_hit=(\d+) shared_read=(\d+) total=(\d+) rows=(\d+)"
)


def fail(message):
    raise ValueError(message)




def commit(value, name):
    if not isinstance(value, str) or not HEX40.fullmatch(value):
        fail(f"{name}: require a full 40-hex commit")
    return value


def pin(value, name):
    if not isinstance(value, dict):
        fail(f"{name}: require {{object, generation, sha256}}")
    obj = value.get("object")
    generation = str(value.get("generation", ""))
    sha = value.get("sha256")
    if not isinstance(obj, str) or not obj or any(c.isspace() for c in obj):
        fail(f"{name}.object: require a non-empty object path without whitespace")
    if not DIGITS.fullmatch(generation):
        fail(f"{name}.generation: require an exact numeric generation")
    if not isinstance(sha, str) or not HEX64.fullmatch(sha):
        fail(f"{name}.sha256: require a 64-hex SHA-256")
    return {"object": obj, "generation": generation, "sha256": sha}


def validate_corpus_inputs(text):
    found = {}
    for line in text.splitlines():
        if not line.strip():
            continue
        parts = line.split()
        if len(parts) != 4 or parts[0] in found:
            fail("INPUTS: require unique '<name> <object> <generation> <sha256>' entries")
        name, obj, generation, sha = parts
        found[name] = pin({"object": obj, "generation": generation, "sha256": sha}, name)
    if set(found) != set(CORPUS_HASHES):
        fail("INPUTS: require exactly the five copy86 corpus inputs and no workload.json")
    for name, expected in CORPUS_HASHES.items():
        if found[name]["sha256"] != expected:
            fail(f"INPUTS: {name} SHA-256 differs from copy86")
    return found



def validate_cli_provenance(root, base, head, base_sha, head_sha):
    root = pathlib.Path(root)
    manifest = json.loads((root / "builds/manifest.json").read_text(encoding="utf-8"))
    if (manifest["base_commit"], manifest["head_commit"], manifest["base_sha256"], manifest["head_sha256"]) != (
            base, head, base_sha, head_sha):
        fail("retained CLI provenance manifest does not match the exact source commits and bundle hashes")
    records = json.loads((root / "commands.json").read_text(encoding="utf-8"))
    for label, source in (("base", base), ("head", head)):
        archives = [r for r in records if r.get("code") == 0 and r.get("argv", [])[:1] == ["git"]
                    and "archive" in r["argv"] and r["argv"][-1] == source]
        if not archives:
            fail(f"{label}: no successful git archive of the exact source commit")
        source_dir = str(pathlib.PurePosixPath(archives[0]["argv"][archives[0]["argv"].index("-o") + 1]).with_suffix(""))
        for step in ("install", "contracts", "cli-build"):
            matches = [r for r in records if r.get("label") == f"{label}-{step}"]
            if len(matches) != 1 or matches[0].get("code") != 0 or matches[0].get("cwd") != source_dir:
                fail(f"{label}: missing successful {step} in the exact archived source directory")
        metafile = root / f"{label}-cli-metafile.json"
        if not json.loads(metafile.read_text(encoding="utf-8")).get("inputs"):
            fail(f"{label}: retained CLI metafile contains no source inputs")

def validate_config(config):
    snapshot = pin(config.get("template_snapshot"), "template_snapshot")
    mode = config.get("mode", "search-prerequisite")
    if mode not in ("caller-cost", "search-prerequisite"):
        fail("mode: require caller-cost or search-prerequisite")
    out = {
        "mode": mode,
        "base": commit(config.get("base", DEFAULT_BASE), "base"),
        "measure": commit(config.get("measure", DEFAULT_MEASURE), "measure"),
        "deployed_release": commit(config.get("deployed_release", DEFAULT_DEPLOYED), "deployed_release"),
        "template_snapshot": snapshot,
    }
    if out["base"] != DEFAULT_BASE or out["measure"] != DEFAULT_MEASURE:
        fail("base/measure: require the pinned copy86 base and base-only measuring tree")
    if mode == "caller-cost":
        out["caller_head"] = commit(config.get("caller_head"), "caller_head")
    else:
        out["count_head"] = commit(config.get("count_head"), "count_head")
    return out


def load_access_fields(lib_path):
    # Extract the frozen Go-logfmt parser verbatim so access-log quoting matches limits-job.
    text = pathlib.Path(lib_path).read_text(encoding="utf-8")
    start = text.index("\ndef access_fields(text):\n") + 1
    end = text.index("\n\ncondition(", start)
    namespace = {"re": re}
    exec(text[start:end], namespace)
    return namespace["access_fields"]


def percentile(values, rank):
    if not values:
        return None
    ordered = sorted(values)
    index = max(0, math.ceil(rank * len(ordered)) - 1)
    return ordered[min(index, len(ordered) - 1)]


def served_prjc_documents(shapes_path, targets_path, live_rows):
    shapes = json.loads(pathlib.Path(shapes_path).read_text(encoding="utf-8"))
    targets = json.loads(pathlib.Path(targets_path).read_text(encoding="utf-8"))
    served = set()
    for shape in shapes:
        for artifact in shape.get("artifacts") or ():
            owner_kind = artifact.get("owner_kind") or "issue"
            owner = artifact.get("owner") or shape.get("key")
            if owner_kind != "project" or owner != "PRJC" or artifact.get("kind") != "doc":
                continue
            if artifact.get("text_target") or any(read.get("served") for read in (artifact.get("reads") or ())):
                served.add(artifact["name"])
    by_id = {row["id"]: row for row in live_rows}
    active = [row for row in live_rows if not row.get("retired") and not row.get("deleted")]
    slugs = {row["slug"] for row in active}
    name_counts = {}
    for row in active:
        name_counts[row["name"]] = name_counts.get(row["name"], 0) + 1
    candidates = []
    for placeholder, item in (targets.get("artifacts") or {}).items():
        if placeholder not in served:
            continue
        if item.get("owner_kind") != "project" or item.get("owner") != "PRJC" or item.get("kind") != "doc":
            continue
        filename = item.get("filename") or ""
        row = by_id.get(item.get("id"))
        if not filename or not row or row["name"] != filename or row.get("kind") != "doc":
            continue
        if row.get("retired") or row.get("deleted"):
            continue
        if filename in slugs or name_counts.get(filename, 0) != 1:
            continue
        candidates.append({
            "placeholder": placeholder,
            "id": row["id"],
            "slug": row["slug"],
            "filename": filename,
            "versions": row["versions"],
        })
    candidates.sort(key=lambda entry: (entry["filename"], entry["id"]))
    if not candidates:
        fail("no eligible live, non-retired, unambiguous served PRJC document with a non-slug filename")
    return {"selected": candidates[0], "eligible_count": len(candidates)}


# DISPATCH_COMMAND_SOURCE_USER_AGENT of packages/envoy-client/src/dispatch-cli.ts: a bundle built from source names itself so.
CLI_AGENT = "dispatch/0.0.0-dev (source)"


def parse_access_span(lib_path, log_path, start_offset, build, command, repetition, result_path, before, after):
    access_fields = load_access_fields(lib_path)
    with open(log_path, "rb") as handle:
        size = pathlib.Path(log_path).stat().st_size
        if not 0 <= int(start_offset) <= size:
            fail("access-log start offset is outside the completed log")
        if start_offset:
            handle.seek(start_offset - 1)
            if handle.read(1) != b"\n":
                fail("access-log start offset cuts an incomplete line")
        handle.seek(start_offset)
        raw = handle.read()
    if raw and not raw.endswith(b"\n"):
        fail(f"incomplete trailing access-log line in {log_path}")
    text = raw.decode("utf-8")
    cli_requests, unexpected, raw_lines = [], [], []
    for line in text.splitlines():
        if 'msg="dispatch: request"' not in line:
            continue
        fields = access_fields(line)
        if fields.get("msg") != "dispatch: request":
            continue
        raw_lines.append(line)
        agent = fields.get("user_agent", "")
        entry = {
            "method": fields["method"],
            "route": fields.get("route", ""),
            "path": fields["path"],
            "status": int(fields["status"]),
            "elapsed_ms": int(fields["elapsed_ms"]),
            "bytes": int(fields["bytes"]),
            "user_agent": agent,
            "caller": fields.get("caller", ""),
        }
        if agent == CLI_AGENT:
            cli_requests.append(entry)
        else:
            unexpected.append(entry)
    result = json.loads(pathlib.Path(result_path).read_text(encoding="utf-8"))
    total_bytes = sum(req["bytes"] for req in cli_requests)
    v2_times = [req["elapsed_ms"] for req in cli_requests if req["path"] == V2_LIST]
    legacy_list = any(req["path"] == V1_LIST for req in cli_requests)
    mutated = before != after
    reasons = []
    if unexpected:
        reasons.append(f"unexpected non-CLI requests in span: {len(unexpected)}")
    if not cli_requests:
        reasons.append(f"no access-log lines of {CLI_AGENT!r} captured")
    if len({req["user_agent"] for req in cli_requests}) != 1:
        reasons.append("ambiguous CLI user-agent attribution")
    for req in cli_requests:
        if req["bytes"] < 0 or req["elapsed_ms"] < 0:
            reasons.append("negative access-log bytes or elapsed_ms")
        if req["path"] in (V1_LIST, V2_LIST) and req["status"] != 200:
            reasons.append(f"project list answered {req['status']}, not 200")
    if mutated:
        reasons.append(f"PRJC artifact/version counts mutated: before={before} after={after}")
    if command == "doc-read":
        if result["code"] != 0:
            reasons.append(f"doc-read exited {result['code']}, expected 0")
    else:
        if result["code"] != 2:
            reasons.append(f"held-name exited {result['code']}, expected 2")
        if "already holds" not in (result["stdout"] + "\n" + result["stderr"]):
            reasons.append("held-name refusal missing 'already holds'")
    if build == "head":
        if legacy_list:
            reasons.append("head command hit legacy /api/v1/projects/PRJC/artifacts")
        if not v2_times:
            reasons.append("head command recorded no /api/v2/projects/PRJC/artifacts request")
        if total_bytes >= HEAD_BYTES_LIMIT:
            reasons.append(f"head total_bytes={total_bytes} reached limit {HEAD_BYTES_LIMIT}")
    else:
        if not legacy_list:
            reasons.append("base negative control did not hit legacy /api/v1/projects/PRJC/artifacts")
    return {
        "build": build,
        "command": command,
        "repetition": int(repetition),
        "code": result["code"],
        "requests": cli_requests,
        "unexpected_requests": unexpected,
        "raw_access_lines": raw_lines,
        "total_bytes": total_bytes,
        "v2_times_ms": v2_times,
        "legacy_list": legacy_list,
        "counts_before": before,
        "counts_after": after,
        "pass": not reasons,
        "reasons": reasons,
    }


def cost_result(records):
    reasons = []
    if len(records) != 12:
        reasons.append(f"expected 12 command measurements, got {len(records)}")
    keys = {(r["build"], r["command"], r["repetition"]) for r in records}
    expected = {(b, c, n) for b in ("base", "head") for c in ("doc-read", "held-name") for n in (1, 2, 3)}
    if keys != expected:
        reasons.append("measurement matrix does not cover base/head x doc-read/held-name x 1..3")
    per_set = {}
    for build in ("base", "head"):
        for command in ("doc-read", "held-name"):
            group = [r for r in records if r["build"] == build and r["command"] == command]
            v2_times = [ms for r in group for ms in r["v2_times_ms"]]
            p95, p99 = percentile(v2_times, 0.95), percentile(v2_times, 0.99)
            per_set[f"{build}:{command}"] = {
                "totals_bytes": [r["total_bytes"] for r in group],
                "v2_times_ms": v2_times,
                "v2_p95_ms": p95,
                "v2_p99_ms": p99,
            }
            if build == "head":
                if any(r["total_bytes"] >= HEAD_BYTES_LIMIT for r in group):
                    reasons.append(f"{build}:{command} exceeded <{HEAD_BYTES_LIMIT} bytes")
                if p95 is None or p95 > V2_P95_MS:
                    reasons.append(f"{build}:{command} v2 p95={p95} > {V2_P95_MS} ms")
                if p99 is None or p99 > V2_P99_MS:
                    reasons.append(f"{build}:{command} v2 p99={p99} > {V2_P99_MS} ms")
            else:
                if not all(r["legacy_list"] for r in group):
                    reasons.append(f"{build}:{command} missing legacy whole-list negative control")
                if any(r["total_bytes"] < HEAD_BYTES_LIMIT for r in group):
                    reasons.append(f"{build}:{command} whole-list negative did not reach 100000 bytes")
    for rec in records:
        if not rec["pass"]:
            reasons.append(f"{rec['build']}:{rec['command']}#{rec['repetition']}: " + "; ".join(rec.get("reasons", ["failed"])))
    return {"pass": not reasons, "reasons": reasons, "sets": per_set, "commands": records}


def native_result(log_text, exit_code):
    statuses = NATIVE_STATUS.findall(log_text)
    named_status = statuses[-1] if statuses else "MISSING"
    reads = [
        {"statement": m[0], "query": m[1], "class": m[2], "shared_hit": int(m[3]),
         "shared_read": int(m[4]), "total": int(m[5]), "rows": int(m[6])}
        for m in NATIVE_READ.findall(log_text)
    ]
    pairs = {(r["class"], r["statement"]) for r in reads}
    reasons = []
    if int(exit_code) != 0:
        reasons.append(f"native binary exited {exit_code}")
    if named_status != "PASS":
        reasons.append(f"named test status is {named_status}, not PASS")
    classes = {r["class"] for r in reads}
    expected_pairs = {(c, f) for c in classes for f in ("fused", "keyword")}
    if len(reads) != 10 or len(classes) != 5 or pairs != expected_pairs:
        reasons.append(f"expected 10 reads (5 classes x fused/keyword), got {len(reads)} ({len(pairs)} distinct)")
    return {"pass": not reasons, "exit_code": int(exit_code), "named_status": named_status,
            "named_lines": re.findall(r"^--- (?:PASS|FAIL|SKIP): TestSearchReadsOnCorpus.*$", log_text, re.M),
            "reads_lines": [line for line in log_text.splitlines() if "reads:" in line],
            "reads": reads, "reasons": reasons}


def make_manifest(args):
    producer = json.loads(pathlib.Path(args.producer_manifest).read_text(encoding="utf-8"))
    inputs_text = pathlib.Path(args.corpus_inputs).read_text(encoding="utf-8")
    validate_corpus_inputs(inputs_text)
    if len(args.template_snapshot.split()) != 3:
        fail("--template-snapshot requires '<object> <generation> <sha256>'")
    snapshot = pin(dict(zip(("object", "generation", "sha256"), args.template_snapshot.split())), "template_snapshot")
    if len(args.driver_bundle.split()) != 3:
        fail("--driver-bundle requires '<object> <generation> <sha256>'")
    bundle_pin = pin(dict(zip(("object", "generation", "sha256"), args.driver_bundle.split())), "driver_bundle")
    commit(args.scripts_commit, "scripts_commit")
    config = validate_config({
        "mode": args.mode,
        "base": args.base,
        "measure": args.measure,
        "deployed_release": args.deployed_release,
        "caller_head": args.caller_head,
        "count_head": args.count_head,
        "template_snapshot": snapshot,
    })
    envs = [
        f"RUN_ID={args.run_id}",
        f"PROOF_MODE={config['mode']}",
        f"TEMPLATE_SNAPSHOT={snapshot['object']} {snapshot['generation']} {snapshot['sha256']}",
        f"SCRIPTS_COMMIT={args.scripts_commit}",
        f"DEPLOYED_RELEASE={config['deployed_release']}",
        f"INPUTS={inputs_text}",
        f"PROOF_BUNDLE_OBJECT={bundle_pin['object']}",
        f"PROOF_BUNDLE_GENERATION={bundle_pin['generation']}",
        f"PROOF_BUNDLE_SHA256={bundle_pin['sha256']}",
        f"PROOF_BASE={config['base']}",
        f"PROOF_MEASURE={config['measure']}",
    ]
    if config["mode"] == "caller-cost":
        envs.append(f"CALLER_HEAD={config['caller_head']}")
        reuse_pins = (args.base_cli, args.head_cli, args.cli_manifest, args.cli_provenance)
        if any(reuse_pins) and not all(reuse_pins):
            fail("CLI reuse requires --base-cli, --head-cli, --cli-manifest and --cli-provenance")
        for flag, env_name in ((args.base_cli, "BASE_CLI_PIN"), (args.head_cli, "HEAD_CLI_PIN"),
                               (args.cli_manifest, "CLI_MANIFEST_PIN"), (args.cli_provenance, "CLI_PROVENANCE_PIN")):
            if flag:
                parts = flag.split()
                if len(parts) != 3:
                    fail(f"{env_name} requires '<object> <generation> <sha256>'")
                pin(dict(zip(("object", "generation", "sha256"), parts)), env_name)
                envs.append(f"{env_name}={flag}")
    else:
        envs.append(f"COUNT_HEAD={config['count_head']}")
    job = producer
    job["metadata"]["generateName"] = f"infra-7290-{args.name}-"
    job["metadata"].pop("name", None)
    job["metadata"]["labels"]["theorem.dev/omp-session"] = args.session
    job["metadata"]["labels"]["infra-7290-reading"] = "corpus-proof"
    title = f"INFRA-7290 corpus proof: {args.name}"
    job["metadata"]["annotations"]["theorem.dev/omp-session-title"] = title
    template_meta = job["spec"]["template"]["metadata"]
    template_meta["labels"]["theorem.dev/omp-session"] = args.session
    template_meta["labels"]["infra-7290-reading"] = "corpus-proof"
    template_meta["annotations"]["theorem.dev/omp-session-title"] = title
    containers = job["spec"]["template"]["spec"]["containers"]
    if len(containers) != 1:
        fail("producer manifest must contain exactly one run container")
    container = containers[0]
    expected_image = "mirror.gcr.io/library/golang@sha256:af1bfc2614ebb1dbd31af514b78740fd678850e76498762b425ecee4c5c6ea80"
    if container["image"] != expected_image:
        fail("producer image differs from the pinned Go maker image")
    original_env = {entry["name"]: entry.get("value") for entry in container["env"]}
    if original_env.get("RUN_ARGS", "").split() != [DEFAULT_BASE, DEFAULT_BASE, DEFAULT_MEASURE]:
        fail("producer RUN_ARGS are not copy86 B B M")
    if original_env.get("SCRIPTS_COMMIT") != args.scripts_commit:
        fail("producer SCRIPTS_COMMIT differs from --scripts-commit")
    if original_env.get("DEPLOYED_RELEASE") != config["deployed_release"]:
        fail("producer DEPLOYED_RELEASE differs from the requested release")
    validate_corpus_inputs(original_env.get("INPUTS", ""))
    replaced = {pair.split("=", 1)[0] for pair in envs}
    container["env"] = [entry for entry in container["env"]
                        if entry["name"] not in set(FORBIDDEN) | replaced]
    container["env"].extend({"name": pair.split("=", 1)[0], "value": pair.split("=", 1)[1]} for pair in envs)
    root = container["command"][2]
    original_exec = 'exec setpriv --reuid=1000 --regid=1000 --init-groups env HOME=/work/home USER=runner PATH="$PATH" bash "/work/job/$RUN_SCRIPT" "${args[@]}"'
    if original_exec not in root:
        fail("frozen maker root setup changed unexpectedly")
    bootstrap = (
        'exec setpriv --reuid=1000 --regid=1000 --init-groups env HOME=/work/home USER=runner PATH="$PATH" bash -c \'\n'
        '  set -uo pipefail\n'
        '  source /work/job/lib.sh\n'
        '  stage_in corpus-proof-driver.tar.gz "$PROOF_BUNDLE_OBJECT" "$PROOF_BUNDLE_GENERATION" "$PROOF_BUNDLE_SHA256"\n'
        '  mkdir -p /work/proof-driver && tar -xzf "$IN/corpus-proof-driver.tar.gz" -C /work/proof-driver || exit $?\n'
        '  exec bash /work/proof-driver/corpus-proof.sh "$@"\n'
        "' corpus-proof"
    )
    container["command"][2] = root.replace(original_exec, bootstrap, 1)
    bundle_b64 = next(entry["value"] for entry in container["env"] if entry["name"] == "JOB_FILES_BUNDLE")
    if len(bundle_b64) > 127 * 1024:
        fail("frozen JOB_FILES_BUNDLE exceeded 127 KiB")
    job["metadata"]["annotations"]["corpus-proof-driver-sha256"] = bundle_pin["sha256"]
    job["metadata"]["annotations"]["corpus-proof-frozen-bundle-sha256"] = hashlib.sha256(bundle_b64.encode()).hexdigest()
    return job


def main():
    parser = argparse.ArgumentParser(description="INFRA-7290 corpus proof helper and Job manifest builder")
    sub = parser.add_subparsers(dest="cmd", required=True)

    val = sub.add_parser("validate-inputs", help="Validate corpus INPUTS without contacting any service")
    val.add_argument("--file")

    prov = sub.add_parser("validate-cli-provenance", help="Validate retained CLI archive and build records")
    prov.add_argument("--root", required=True)
    prov.add_argument("--base", required=True)
    prov.add_argument("--head", required=True)
    prov.add_argument("--base-sha", required=True)
    prov.add_argument("--head-sha", required=True)

    sel = sub.add_parser("select-prjc", help="Deterministically choose one eligible PRJC document filename")
    sel.add_argument("--shapes", required=True)
    sel.add_argument("--targets", required=True)
    sel.add_argument("--live-json", required=True)

    acc = sub.add_parser("parse-access", help="Parse one command access-log span using frozen access_fields")
    acc.add_argument("--lib", required=True)
    acc.add_argument("--log", required=True)
    acc.add_argument("--offset", required=True, type=int)
    acc.add_argument("--build", required=True, choices=("base", "head"))
    acc.add_argument("--command", required=True, choices=("doc-read", "held-name"))
    acc.add_argument("--repetition", required=True, type=int)
    acc.add_argument("--result", required=True)
    acc.add_argument("--before", required=True)
    acc.add_argument("--after", required=True)

    cost = sub.add_parser("summarize-cost", help="Judge all 12 caller-cost measurements")
    cost.add_argument("files", nargs="+")

    nat = sub.add_parser("summarize-native", help="Judge native TestSearchReadsOnCorpus output")
    nat.add_argument("--log", required=True)
    nat.add_argument("--exit-code", required=True, type=int)

    man = sub.add_parser("make-job", help="Wrap frozen make-job.py with pinned scratch driver bootstrap")
    man.add_argument("--producer-manifest", required=True)
    man.add_argument("--corpus-inputs", required=True)
    man.add_argument("--name", required=True)
    man.add_argument("--run-id", required=True)
    man.add_argument("--mode", required=True, choices=("caller-cost", "search-prerequisite"))
    man.add_argument("--template-snapshot", required=True)
    man.add_argument("--driver-bundle", required=True)
    man.add_argument("--base", default=DEFAULT_BASE)
    man.add_argument("--measure", default=DEFAULT_MEASURE)
    man.add_argument("--deployed-release", default=DEFAULT_DEPLOYED)
    man.add_argument("--scripts-commit", required=True)
    man.add_argument("--caller-head")
    man.add_argument("--count-head")
    man.add_argument("--base-cli")
    man.add_argument("--head-cli")
    man.add_argument("--cli-manifest")
    man.add_argument("--cli-provenance")
    man.add_argument("--session", required=True)
    man.add_argument("--out")

    args = parser.parse_args()
    if args.cmd == "validate-inputs":
        text = pathlib.Path(args.file).read_text(encoding="utf-8") if args.file else sys.stdin.read()
        validate_corpus_inputs(text)
        print("corpus INPUTS identities valid")
    elif args.cmd == "validate-cli-provenance":
        validate_cli_provenance(args.root, args.base, args.head, args.base_sha, args.head_sha)
        print("retained CLI source and hash provenance valid")
    elif args.cmd == "select-prjc":
        live = json.loads(pathlib.Path(args.live_json).read_text(encoding="utf-8"))
        print(json.dumps(served_prjc_documents(args.shapes, args.targets, live), indent=2))
    elif args.cmd == "parse-access":
        out = parse_access_span(
            args.lib, args.log, args.offset, args.build, args.command, args.repetition,
            args.result, json.loads(args.before), json.loads(args.after),
        )
        print(json.dumps(out, indent=2))
    elif args.cmd == "summarize-cost":
        records = [json.loads(pathlib.Path(path).read_text(encoding="utf-8")) for path in args.files]
        out = cost_result(records)
        print(json.dumps(out, indent=2))
        sys.exit(0 if out["pass"] else 1)
    elif args.cmd == "summarize-native":
        out = native_result(pathlib.Path(args.log).read_text(encoding="utf-8"), args.exit_code)
        print(json.dumps(out, indent=2))
        sys.exit(0 if out["pass"] else 1)
    elif args.cmd == "make-job":
        job = make_manifest(args)
        rendered = json.dumps(job, indent=1) + "\n"
        if args.out:
            pathlib.Path(args.out).write_text(rendered, encoding="utf-8")
        else:
            sys.stdout.write(rendered)


if __name__ == "__main__":
    try:
        main()
    except ValueError as err:
        print(f"proof.py: {err}", file=sys.stderr)
        sys.exit(2)
