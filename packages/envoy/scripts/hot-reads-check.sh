#!/usr/bin/env bash
# Run retained process drivers or validate captured observations; never build runtime inputs.
set -uo pipefail
if [[ ${BASH_SOURCE[0]} == */* ]]; then script_dir="${BASH_SOURCE[0]%/*}"; else script_dir=.; fi
script_dir="$(cd "$script_dir" && pwd)"
# shellcheck source=lib/exec-env.sh
source "$script_dir/lib/exec-env.sh"

# Only these explicit disposable-server inputs cross the credential boundary. In particular,
# no token, broker configuration, inherited HOME, Python startup hook or Go overlay crosses it.
settings=("PATH=$PATH" "LANG=C.UTF-8" "TMPDIR=${TMPDIR:-/tmp}" "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0")
for name in BASELINE_SHA PENDING_POSTGRES_URL HELD_POSTGRES_URL DEV_BROKER_POSTGRES_URL \
	MEMBERSHIP_POSTGRES_URL PAGE_ACCOUNTING_POSTGRES_URL LEGION_TEST_PG_DSN \
	BROKER_TEST_DATABASE_URL HOT_READS_COMPARISON_DATABASE_URL PAGE_ACCOUNTING_SCALE \
	PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF GOCACHE GOMODCACHE GOTMPDIR GOTOOLCHAIN \
	GOMAXPROCS PLAYWRIGHT_BROWSERS_PATH; do
	[[ -z "${!name:-}" ]] || settings+=("$name=${!name}")
done
exec_with_env "${settings[@]}" -- python3 - "$script_dir" "$@" <<'PY'
import datetime
import hashlib
import json
import math
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

SCRIPT = Path(sys.argv[1])
ROOT = SCRIPT.parents[2]
USAGE = """usage: hot-reads-check.sh MODE --capture-dir ABS_DIR [options]
modes: plans pending skew held reread page-accounting membership-migrate all
       index-readiness production
options: --baseline SHA --binaries ABS_DIR --mutants-dir ABS_DIR
         --merge SHA --deployment-input ABS_FILE
Process modes consume prebuilt retained inputs; no mode builds missing binaries.
production requires --merge (40 hexadecimal digits).
Exit: 0 PASS, 1 measured FAIL, 2 usage, 3 UNKNOWN/incomplete evidence.
See packages/envoy/scripts/README.md for retained-input and export contracts.
"""
MODES = ("plans", "pending", "skew", "held", "reread", "page-accounting",
         "membership-migrate", "all", "index-readiness", "production")
CONTROLS = {
    "pending": ["truncated-continuation", "capped-legacy", "appended-mixed-prefix"],
    "skew": ["truncated-continuation", "capped-legacy", "appended-mixed-prefix"],
    "held": ["omitted-notify", "synchronous-listener", "polling-500ms"],
    "reread": ["writer-lock", "obsolete-metadata"],
    "page-accounting": ["history_scan", "per_id_loading", "drop_loading_from_total",
                        "multiply_denominator", "second_visible_lookahead", "second_selection_batch",
                        "empty_cursor_on_short_page", "delete_overdue_membership_on_dismiss",
                        "delay_interval_until_sweep", "disable_old_writer_trigger", "stale_backfill_resurrect"],
    "membership-migrate": ["early-checkpoint", "early-ready", "stale-backfill", "missing-old-trigger",
                           "second-pool-acquisition", "boot-backfill", "ignored-cancellation",
                           "early-seed-trigger", "long-source-lock", "waiting-backfill",
                           "explicit-unready-page", "silent-fallback", "false-success", "phase-local-deadline-reset",
                           "historical-0026-omission", "fresh-boot-delayed-marker",
                           "early-active-trigger", "first-cutover-only",
                           "fresh-boot-extra-probe", "fresh-boot-cached-fallback"],
}
DRIVERS = {
    "pending": ("PENDING", "TestCipherdPendingProcess", "15m"),
    "skew": ("PENDING", "TestCipherdPendingSkewProcess", "15m"),
    "held": ("HELD", "TestCipherdHeldReadProcess", "90m"),
    "reread": ("REREAD", "TestCipherdRereadProcess", "45m"),
    "page-accounting": ("PAGE_ACCOUNTING", "TestCipherdPageAccountingProcess", "180m"),
    "membership-migrate": ("MEMBERSHIP", "TestCipherdMembershipMigrateProcess", "180m"),
}
STACK = ["broker", "dispatch", "dev-oidc-issuer", "listener", "agent-secrets",
         "agent-secrets-helper", "natsd", "natsprobe"]
SMALL_STACK = ["broker", "dev-oidc-issuer", "dev-airlock-stands", "agent-secrets",
               "agent-secrets-helper", "agent-secrets-devrelay"]
INDEXES = ["grants_enrollment_live_expiry", "grants_request", "grants_live_expiry",
           "pending_memberships_stored_pending", "pending_memberships_pending",
           "pending_memberships_expired_stored", "pending_memberships_expired_due",
           "pending_memberships_uncomputed", "pending_membership_entries_stored_pending",
           "pending_membership_entries_pending", "pending_membership_entries_expired_stored",
           "pending_membership_entries_expired_due"]
# The producer validator and its git checks read deployment metadata alone. They get what the
# membership driver gives the same validator (pendingEnv): the private home, the locale, PATH,
# TMPDIR and the Go and tool locations, and none of the disposable database inputs the process
# drivers take.
PRODUCER_INPUTS = ("HOME", "LANG", "BUN_RUNTIME_TRANSPILER_CACHE_PATH", "PATH", "TMPDIR", "GOCACHE",
                   "GOMODCACHE", "GOTMPDIR", "GOTOOLCHAIN", "GOMAXPROCS", "PLAYWRIGHT_BROWSERS_PATH")


class EvidenceError(Exception):
    def __init__(self, detail, verdict="UNKNOWN"):
        super().__init__(detail)
        self.verdict = verdict


def digest(path):
    with open(path, "rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def read_json(path):
    try:
        with open(path) as stream:
            return json.load(stream)
    except (OSError, ValueError):
        raise EvidenceError("missing, empty or malformed JSON: " + str(path)) from None


def require(condition, detail, verdict="UNKNOWN"):
    if not condition:
        raise EvidenceError(detail, verdict)


def assertion(report, row, verdict, detail="", **observed):
    report["assertions"].append(dict(row=row, verdict=verdict, detail=detail, **observed))


def report_for(mode, options):
    return dict(command=["bash", str(SCRIPT / "hot-reads-check.sh"), mode], mode=mode,
                options=options.copy(), source_root=str(ROOT), wrapper_sha256=digest(SCRIPT / "hot-reads-check.sh"),
                assertions=[], controls=[], runs=[], verdict="UNKNOWN")


def finish(report, capture):
    states = [row["verdict"] for row in report["assertions"] + report["controls"]]
    verdict = "UNKNOWN" if not states or "UNKNOWN" in states else "FAIL" if "FAIL" in states else "PASS"
    report["verdict"] = verdict
    code = {"PASS": 0, "FAIL": 1, "UNKNOWN": 3}[verdict]
    report["exit_code"] = code
    capture.mkdir(parents=True, exist_ok=True, mode=0o700)
    (capture / "report.json").write_text(json.dumps(report, indent=2) + "\n")
    print(json.dumps(dict(mode=report["mode"], verdict=verdict, exit_code=code, report=str(capture / "report.json"))))
    return code


def attempt(report, row, function):
    try:
        return function()
    except EvidenceError as error:
        assertion(report, row, error.verdict, str(error))
        return None


def execute(argv, env, cwd, timeout=None):
    # Raw test output can contain a database URL. Keep it only in this owned private scratch;
    # public reports keep native terminal events and the drivers' safe structured evidence.
    with tempfile.TemporaryFile(mode="w+b") as output:
        try:
            result = subprocess.run(argv, cwd=cwd, env=env, stdout=output, stderr=subprocess.STDOUT, timeout=timeout)
        except (OSError, subprocess.TimeoutExpired):
            raise EvidenceError("executable unavailable or did not finish: " + str(argv[0])) from None
        output.seek(0)
        return result.returncode, output.read().decode("utf-8", errors="replace")


def named_test(driver, test, env, cwd):
    code, text = execute([str(driver), "-test.list", "^" + test + "$"], env, cwd, timeout=60)
    require(code == 0 and test in text.splitlines(), "missing required driver binary/test: " + str(driver) + "::" + test)


def native_events(text):
    return [dict(status=match[1], test=match[2]) for match in
            re.finditer(r"^\s*--- (PASS|FAIL|SKIP): (\S+)(?: |$)", text, re.MULTILINE)]


def native_judgment(text, test, code):
    events = native_events(text)
    terminal = [event["status"] for event in events if event["test"] == test]
    require(len(terminal) == 1 and terminal[0] != "SKIP" and
            not any(event["status"] == "SKIP" for event in events), "missing terminal test event or skipped required work")
    want = 0 if terminal[0] == "PASS" else 1
    require(code == want and "cmdtest: remove the tests' binaries:" not in text,
            "test exit or cleanup disagrees with native terminal event")
    return terminal[0], events


def retained_inputs(base, mode, label):
    require(base, "missing --binaries" if label == "head" else "missing --mutants-dir for required control " + label)
    base = Path(base)
    family = "pending" if mode == "skew" else mode
    candidates = [base / family / label, base / label]
    if label == "head":
        candidates.append(base)
    for candidate in candidates:
        if (candidate / "manifest.json").is_file():
            return candidate
    raise EvidenceError("missing retained manifest/driver for " + mode + "/" + label + " under " + str(base))


def process_run(report, options, capture, mode, label, env):
    if label != "head":
        require(any(row["row"] == "head/terminal" and row["verdict"] == "PASS" for row in report["assertions"]) and
                all(row["verdict"] == "PASS" for row in report["assertions"]),
                "control requires a passing head run")
    prefix, test, timeout = DRIVERS[mode]
    inputs = retained_inputs(options.get("binaries") if label == "head" else options.get("mutants-dir"), mode, label)
    manifest = read_json(inputs / "manifest.json")
    require(isinstance(manifest, dict) and manifest.get("label") == label, "retained manifest label mismatch")
    require(isinstance(manifest.get("binaries"), dict) and
            all(isinstance(value, dict) for value in manifest["binaries"].values()), "malformed retained executable identities")
    driver = inputs / "bin/driver"
    programs = (SMALL_STACK if mode in ("held", "reread") else
                ["broker", "baseline-broker"] if mode == "membership-migrate" else STACK)
    if mode in ("pending", "skew"):
        programs = programs + ["baseline-broker"]
    identities = {}
    for name in programs + ["driver"]:
        path = inputs / "bin" / name
        require(path.is_file() and os.access(path, os.X_OK), "missing required executable: " + str(path))
        identities[name] = dict(path=str(path), sha256=digest(path))
        expected = manifest.get("binaries", {}).get(name, {}).get("sha256")
        if name == "driver" and mode == "reread":
            expected = manifest.get("driver_sha256")
        # The held builder retains command identities but not its external assertion executable.
        require(expected == identities[name]["sha256"] or name == "driver" and mode == "held",
                "retained executable digest mismatch: " + str(path))
    out = capture / label
    require(not (out / "evidence.jsonl").exists(), "refusing existing process evidence: " + str(out))
    out.mkdir(parents=True, exist_ok=True, mode=0o700)
    child = env.copy()
    child.update({prefix + "_ACTION": "run", prefix + "_LABEL": label,
                  prefix + "_INPUTS": str(inputs), prefix + "_CAPTURE": str(out), prefix + "_SOURCE_ROOT": str(ROOT)})
    if mode in ("held", "reread") and label != "head":
        child[prefix + "_HEAD_CAPTURE"] = str(capture / "head")
    if mode == "page-accounting":
        child["PAGE_ACCOUNTING_SCALE"] = os.environ.get("PAGE_ACCOUNTING_SCALE", "full")
    if options.get("deployment-input"):
        child["MEMBERSHIP_DEPLOYMENT_INPUT"] = options["deployment-input"]
    baseline = options.get("baseline") or manifest.get("baseline") or env.get("BASELINE_SHA")
    if baseline:
        child["BASELINE_SHA"] = baseline
    cwd = ROOT / "packages/envoy/cmd/cipherd"
    named_test(driver, test, child, cwd)
    argv = [str(driver), "-test.run", "^" + test + "$", "-test.v", "-test.timeout=" + timeout]
    code, text = execute(argv, child, cwd)
    (out / "test-exit-code").write_text(str(code) + "\n")
    run = dict(label=label, command=argv, exit_code=code, inputs=str(inputs),
               manifest_sha256=digest(inputs / "manifest.json"), identities=identities, evidence=str(out / "evidence.jsonl"))
    report["runs"].append(run)
    native, events = native_judgment(text, test, code)
    run["events"] = events
    try:
        records = [json.loads(line) for line in (out / "evidence.jsonl").read_text().splitlines() if line.strip()]
    except (OSError, ValueError):
        raise EvidenceError("missing or malformed driver evidence: " + str(out / "evidence.jsonl")) from None
    require(all(isinstance(record, dict) for record in records), "malformed driver evidence row")
    summaries = [record for record in records if record.get("row") == "summary"]
    require(len(summaries) == 1 and records[-1] == summaries[0], "missing, duplicate or nonterminal driver summary")
    summary = summaries[0]
    run["summary"] = summary
    run["records"] = records
    require(not summary.get("smoke") and summary.get("verdict") in ("PASS", "FAIL"),
            "driver evidence is incomplete or smoke-only")
    require(native == summary["verdict"], "driver summary disagrees with native test event")
    rows = [record for record in records if record.get("row") not in (None, "summary")]
    require(rows, "driver returned no assertion rows")
    for row in rows:
        status = row.get("verdict")
        if status is None and type(row.get("passed")) is bool:
            status = "PASS" if row["passed"] else "FAIL"
        if status in ("PASS", "FAIL", "UNKNOWN"):
            # A control's expected failures are judged as a group, not candidate failures.
            run.setdefault("assertions", []).append(dict(row=row["row"], verdict=status))
            if label == "head":
                assertion(report, row["row"], status)
    if label == "head":
        assertion(report, "head/terminal", summary["verdict"])
        return summary["verdict"] == "PASS" and all(row["verdict"] == "PASS" for row in report["assertions"])
    caught = summary.get("control") == "CAUGHT"
    report["controls"].append(dict(row=label, verdict="PASS" if caught else "FAIL", control=summary.get("control")))
    return caught


def process_mode(report, options, capture, mode, env):
    if not attempt(report, "head/inputs-or-run", lambda: process_run(report, options, capture, mode, "head", env)):
        return
    for label in CONTROLS[mode]:
        if not attempt(report, "control/" + label, lambda label=label: process_run(report, options, capture, mode, label, env)):
            return


def plans_mode(report, options, capture, env):
    require(options.get("binaries"), "missing --binaries; prebuilt requests.test and store.test are required")
    base = Path(options["binaries"])
    if (base / "plans").is_dir():
        base /= "plans"
    tests = [("requests.test", "TestReuseReadsWithinTheWholeCallAllowance"),
             ("requests.test", "TestChangedReadsWithoutNewIndexesReadNoMoreBlocksThanTheMergeBase"),
             ("requests.test", "TestTheNewQueriesAnswerWhatTodaysAnswer"),
             ("store.test", "TestThePlanSampleRecordsEachPageVariantBatchAndTheLegacyShapes")]
    for binary, test in tests:
        def run(binary=binary, test=test):
            driver = base / binary
            producer = "S1 revised R13a sampler producer: " if binary == "store.test" else "query-plan producer: "
            require(driver.is_file() and os.access(driver, os.X_OK), "missing " + producer + str(driver) + "::" + test)
            cwd = ROOT / "packages/envoy/internal/cipher" / ("store" if binary == "store.test" else "requests")
            try:
                named_test(driver, test, env, cwd)
            except EvidenceError:
                raise EvidenceError("missing " + producer + str(driver) + "::" + test) from None
            argv = [str(driver), "-test.run", "^" + test + "$", "-test.v", "-test.timeout=90m"]
            code, text = execute(argv, env, cwd)
            native, events = native_judgment(text, test, code)
            report["runs"].append(dict(command=argv, exit_code=code, binary_sha256=digest(driver), events=events))
            assertion(report, test, native)
        attempt(report, test, run)


def producer_validator(report, export, env):
    require(isinstance(export, dict) and export, "missing authorized producer deployment export")
    source = export.get("source_root")
    commit = export.get("source_commit")
    argv = export.get("validator_command")
    require(isinstance(source, str) and Path(source).is_absolute() and re.fullmatch(r"[0-9a-fA-F]{40}", commit or ""),
            "missing producer validator source checkout/commit")
    require(isinstance(argv, list) and argv and all(isinstance(word, str) for word in argv) and
            Path(argv[0]).is_absolute() and os.access(argv[0], os.X_OK), "missing exact producer validator_command executable")
    # A filtered copy: the caller's environment keeps every input the process drivers take.
    producer_env = {name: value for name, value in env.items() if name in PRODUCER_INPUTS}
    code, actual = execute(["git", "-C", source, "rev-parse", "HEAD"], producer_env, ROOT)
    require(code == 0 and actual.strip() == commit, "producer validator checkout differs from source_commit")
    code, _ = execute(["git", "-C", source, "merge-base", "--is-ancestor", commit, "origin/main"], producer_env, ROOT)
    require(code == 0, "producer validator source is not recorded as merged in origin/main")
    for name in ("declaration", "readback"):
        path = export.get(name)
        require(isinstance(path, str) and Path(path).is_absolute() and Path(path).is_file() and Path(path).stat().st_size > 0,
                "missing non-empty producer " + name + " capture")
        report.setdefault("exports", []).append(dict(kind=name, path=path, sha256=digest(path)))
    code, _ = execute(argv, producer_env, source)
    report["runs"].append(dict(command=argv, source_root=source, source_commit=commit,
                               executable_sha256=digest(argv[0]), exit_code=code))
    require(code in (0, 1), "producer validator could not judge export (exit " + str(code) + ")")
    require(code == 0, "producer validator refused ordered pin-changing deployment witness", "FAIL")
    assertion(report, "producer/ordered-deployment-witness", "PASS")


def readiness_mode(report, options, capture, env):
    path = Path(options.get("deployment-input", str(capture / "readiness.json")))
    export = read_json(path)
    require(isinstance(export, dict) and export, "missing authorized deployment export")
    report["input"] = dict(path=str(path), sha256=digest(path))
    # The existing producer owns image/ReplicaSet, database and versions -> migrate ->
    # serving order. Invoke it from its exact merged checkout, not a second order validator.
    producer_validator(report, export, env)


def nonnegative(value):
    return type(value) is int and value >= 0


def timestamp(value):
    require(isinstance(value, str), "missing sample publication time")
    try:
        parsed = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
        require(parsed.tzinfo is not None, "sample publication time has no timezone", "FAIL")
        return parsed.timestamp()
    except ValueError:
        raise EvidenceError("malformed sample publication time", "FAIL") from None


def plan_blocks(record, loading=False):
    raw = record.get("explain")
    require(isinstance(raw, list) and len(raw) == 1 and isinstance(raw[0], dict) and
            isinstance(raw[0].get("Plan"), dict), "missing complete raw EXPLAIN envelope")
    root = raw[0]["Plan"]
    hit, read = root.get("Shared Hit Blocks"), root.get("Shared Read Blocks")
    require(nonnegative(hit) and nonnegative(read), "missing root shared hit/read counters")
    total = hit + read
    if loading:
        serialize = raw[0].get("Serialization")
        require(isinstance(serialize, dict), "missing loading SERIALIZE accounting")
        hit, read = serialize.get("Shared Hit Blocks"), serialize.get("Shared Read Blocks")
        require(nonnegative(hit) and nonnegative(read), "missing outside-root serialization counters")
        total += hit + read
    return total


def production_mode(report, options, capture, env):
    path = capture / "production.json"
    data = read_json(path)
    require(isinstance(data, dict), "malformed production export")
    report["input"] = dict(path=str(path), sha256=digest(path))
    merge = options["merge"].lower()
    observations = data.get("observations")
    require(isinstance(observations, list) and observations, "empty production observation set; missing authorized production/S1 sampler export")
    require(data.get("collection_commands"), "missing authorized production collection commands")
    report["collection_commands"] = data["collection_commands"]
    # The export retains the actual producer's deployment witness and its own validator.
    producer_validator(report, data.get("deployment", {}), env)
    require(data.get("build_commit") == merge and data.get("sql_commit") == merge,
            "executing build or sampled SQL does not match --merge", "FAIL")
    indexes = data.get("indexes")
    require(isinstance(indexes, list) and indexes, "missing index catalog readback")
    for name in INDEXES:
        found = [index for index in indexes if isinstance(index, dict) and index.get("name") == name]
        require(len(found) == 1 and found[0].get("indisvalid") is True and found[0].get("indisready") is True,
                "missing, duplicate, invalid or unready index: " + name, "FAIL")
        assertion(report, "index/" + name, "PASS")
    statements = data.get("statements")
    require(isinstance(statements, dict) and statements, "missing merge SQL fingerprint inventory")
    batches = {}
    kinds = set()
    now = datetime.datetime.now(datetime.timezone.utc).timestamp()
    for number, record in enumerate(observations):
        require(isinstance(record, dict), "malformed production observation", "FAIL")
        require(record.get("build_commit") == merge and record.get("sql_commit") == merge,
                "observation executing build or sampled SQL differs from --merge", "FAIL")
        statement = record.get("statement")
        require(isinstance(statement, str) and statements.get(statement) == record.get("statement_fingerprint") and
                bool(record.get("statement_fingerprint")), "unknown sampled SQL fingerprint", "FAIL")
        period = record.get("period_seconds")
        require(type(period) in (int, float) and math.isfinite(period) and period > 0, "missing actual sampling period")
        age = now - timestamp(record.get("published_at"))
        require(0 <= age < 2 * period, "sample is stale (age must be strictly younger than two periods) or future-dated", "FAIL")
        kind = record.get("kind")
        kinds.add(kind)
        if kind == "reuse":
            blocks = plan_blocks(record)
            require(blocks < 50, "reuse lookup reads 50 or more blocks", "FAIL")
            assertion(report, "reuse/" + str(number), "PASS", blocks=blocks, age_seconds=age)
        elif kind == "legacy":
            assertion(report, "legacy/" + str(number), "PASS", blocks=plan_blocks(record), age_seconds=age)
        elif kind == "pending":
            key = tuple(record.get(field) for field in ("replica", "sample_id", "variant", "batch"))
            require(all(isinstance(part, str) and part for part in key), "missing correlated replica/sample/variant/batch identity", "FAIL")
            phase = record.get("phase")
            require(phase in ("selection", "loading"), "unknown correlated phase", "FAIL")
            phases = batches.setdefault(key, {})
            require(phase not in phases, "duplicate phase or multiplied candidate allowance", "FAIL")
            phases[phase] = record
        else:
            raise EvidenceError("unknown production observation kind", "FAIL")
    require({"reuse", "pending", "legacy"} <= kinds, "missing reuse, paired explicit-page or legacy sampler observations")
    for key, phases in batches.items():
        require("selection" in phases, "missing paired selection phase", "FAIL")
        selection = phases["selection"]
        ids = selection.get("candidate_ids")
        count = selection.get("candidate_count")
        require(isinstance(ids, list) and all(isinstance(value, str) and value for value in ids) and
                nonnegative(count) and len(set(ids)) == len(ids) == count,
                "duplicate candidate IDs or multiplied candidate denominator", "FAIL")
        require(count <= 101, "more than 101 distinct candidates", "FAIL")
        require(count == 0 or "loading" in phases, "missing loading phase for non-empty selection", "FAIL")
        selected = plan_blocks(selection)
        loaded = 0
        if "loading" in phases:
            loading = phases["loading"]
            require(loading.get("candidate_count") == count and loading.get("candidate_ids") == ids,
                    "loading candidates differ from paired distinct selection", "FAIL")
            loaded = plan_blocks(loading, loading=True)
        require(selected < 457, "selection must be strictly below 457 blocks", "FAIL")
        require(loaded <= 41 * count and (count != 0 or loaded == 0), "loading exceeds 41*C or C=0 has nonzero loading", "FAIL")
        require(selected + loaded <= 4597, "page total exceeds 4597 blocks", "FAIL")
        assertion(report, "batch/" + "/".join(key), "PASS", C=count, S=selected, H=loaded, T=selected + loaded)


def run_mode(mode, options, capture, env):
    report = report_for(mode, options)
    if mode == "all":
        # M3 consumes same-head M4 evidence, so complete M4 before M3.
        for child_mode in ("plans", "pending", "skew", "held", "reread", "membership-migrate", "page-accounting"):
            child_env = env.copy()
            if child_mode == "page-accounting" and "PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF" not in child_env:
                child_env["PAGE_ACCOUNTING_MEMBERSHIP_MIGRATE_REF"] = str(capture / "membership-migrate/head/evidence.jsonl")
            child_report, _ = run_mode(child_mode, options, capture / child_mode, child_env)
            assertion(report, child_mode, child_report["verdict"], report_path=str(capture / child_mode / "report.json"))
        report["checks"] = {
            "c-hot-process": {"reports": [str(capture / name / "report.json") for name in ("plans", "pending", "skew", "held", "reread")]},
            "c-page-accounting": {"reports": [str(capture / "page-accounting/report.json")]},
            "c-membership-migrate": {"reports": [str(capture / "membership-migrate/report.json")]},
        }
        for check in report["checks"].values():
            states = [read_json(path)["verdict"] for path in check["reports"]]
            check["verdict"] = "UNKNOWN" if "UNKNOWN" in states else "FAIL" if "FAIL" in states else "PASS"
    else:
        def perform():
            if mode in DRIVERS:
                process_mode(report, options, capture, mode, env)
            elif mode == "plans":
                plans_mode(report, options, capture, env)
            elif mode == "index-readiness":
                readiness_mode(report, options, capture, env)
            elif mode == "production":
                production_mode(report, options, capture, env)
        attempt(report, mode, perform)
    return report, finish(report, capture)


def main():
    args = sys.argv[2:]
    if args in (["--help"], ["-h"]):
        print(USAGE, end="")
        return 0
    options = {}
    mode = args[0] if args else ""
    try:
        require(mode in MODES, "missing or unknown mode", "USAGE")
        require((len(args) - 1) % 2 == 0, "option requires a value", "USAGE")
        for flag, value in zip(args[1::2], args[2::2]):
            name = flag.removeprefix("--")
            require(flag.startswith("--") and name in ("baseline", "capture-dir", "binaries", "mutants-dir", "merge", "deployment-input") and
                    name not in options and value and not value.startswith("--"), "unknown/duplicate option or missing value: " + flag, "USAGE")
            if name in ("capture-dir", "binaries", "mutants-dir", "deployment-input"):
                require(Path(value).is_absolute(), flag + " must be absolute", "USAGE")
            options[name] = value
        require("capture-dir" in options, "--capture-dir is required", "USAGE")
        if "merge" in options:
            require(re.fullmatch(r"[0-9a-fA-F]{40}", options["merge"]), "--merge must have 40 hexadecimal digits", "USAGE")
        require(mode != "production" or "merge" in options, "production requires --merge", "USAGE")
        require(Path(os.environ["TMPDIR"]).is_absolute(), "TMPDIR must be absolute", "USAGE")
    except EvidenceError as error:
        report = dict(mode=mode, verdict="UNKNOWN", exit_code=2, error=str(error))
        if options.get("capture-dir"):
            capture = Path(options["capture-dir"])
            capture.mkdir(parents=True, exist_ok=True, mode=0o700)
            (capture / "report.json").write_text(json.dumps(report, indent=2) + "\n")
        print(json.dumps(report))
        print(USAGE, file=sys.stderr, end="")
        return 2
    capture = Path(options["capture-dir"])
    with tempfile.TemporaryDirectory(prefix="hot-reads-check-", dir=os.environ["TMPDIR"]) as work:
        env = dict(os.environ, HOME=work)
        if options.get("baseline"):
            env["BASELINE_SHA"] = options["baseline"]
        try:
            _, code = run_mode(mode, options, capture, env)
            return code
        except (OSError, ValueError, TypeError, KeyError) as error:
            report = report_for(mode, options)
            assertion(report, "input-or-output", "UNKNOWN", "cannot read complete evidence (" + type(error).__name__ + ")")
            return finish(report, capture)


sys.exit(main())
PY
