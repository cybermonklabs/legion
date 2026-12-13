#!/usr/bin/env bash
# Synthetic parser and child-contract tests only: no database, broker, build or network.
set -uo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/hot-reads-check-test.XXXXXX")" || exit 1
trap 'rm -rf "$work"' EXIT
python3 - "$script_dir/hot-reads-check.sh" "$work" <<'PY'
import copy
import datetime
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

WRAPPER = Path(sys.argv[1])
WORK = Path(sys.argv[2])
ROOT = WRAPPER.parents[3]
MERGE = "a" * 40
SOURCE = "b" * 40
failures = 0
cases = 0
case_label = ""


def check(label, function):
    global failures, cases, case_label
    cases += 1
    case_label = label
    try:
        function()
        print("PASS: " + label, flush=True)
    except Exception as error:
        failures += 1
        print("FAIL: " + label + " (" + str(error) + ")", flush=True)


def executable(path, text):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    path.chmod(0o700)
    return path


def write_json(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data) + "\n")


# This git stand-in models only the producer validator's exact checkout/merged checks.
# No test creates a commit, changes a branch, accesses a remote or runs a Go command.
executable(WORK / "tools/git", """#!/usr/bin/env python3
import pathlib, sys
args = sys.argv[1:]
root = pathlib.Path(args[1]) if len(args) > 1 and args[0] == '-C' else None
if root and args[2:] == ['rev-parse', 'HEAD']:
    print((root / 'commit').read_text().strip())
elif root and args[2:4] == ['merge-base', '--is-ancestor'] and args[-1] == 'origin/main':
    sys.exit(0 if (root / 'merged').is_file() else 1)
else:
    sys.exit(90)
""")
# A missing-input run must never fall back to a compiler.
executable(WORK / "tools/go", "#!/bin/sh\nexit 91\n")
ENV = dict(os.environ, PATH=str(WORK / "tools") + ":" + os.environ["PATH"], TMPDIR=str(WORK),
           DISPATCH_TOKEN="synthetic-not-live", DISPATCH_TOKEN_EXTRA="synthetic-not-live",
           ENVOY_TOKEN="synthetic-not-live", ENVOY_TOKEN_EXTRA="synthetic-not-live", BROKER_TOKEN="synthetic-not-live",
           BROKER_DATABASE_URL="synthetic-not-live", ENVOY_TEST_GO_OVERLAY="synthetic-not-live")


def retain_reports(mode, expected, capture, result):
    outputs = os.environ.get("TEST_UNDECLARED_OUTPUTS_DIR")
    if not outputs:
        return
    # Bazel keeps hot-reads-check/case-N/{invocation.json,report.json}, including
    # all's nested reports. Copy only synthetic structured reports, never the
    # capture tree, environment, configuration, credentials or raw child output.
    destination = Path(outputs) / "hot-reads-check" / capture.name
    try:
        destination.mkdir(parents=True, exist_ok=True)
        reports = sorted(capture.rglob("report.json"))
        for source in reports:
            target = destination / source.relative_to(capture)
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, target)
        write_json(destination / "invocation.json",
                   dict(case=cases, label=case_label, mode=mode, command=result.args,
                        exit_code=result.returncode, expected_exit_code=expected,
                        report="present" if capture / "report.json" in reports else "absent"))
    except OSError as error:
        # Retention must not replace the existing case assertions or their verdict.
        print(f"hot-reads-check.test: cannot retain {capture.name} reports ({type(error).__name__})",
              file=sys.stderr, flush=True)


def invoke(mode, expected, data=None, extra=(), detail=None, env=None):
    capture = WORK / ("case-" + str(cases))
    capture.mkdir(exist_ok=True)
    if data is not None:
        write_json(capture / ("readiness.json" if mode == "index-readiness" else "production.json"), data)
    args = ["bash", str(WRAPPER), mode, "--capture-dir", str(capture)]
    if mode == "production":
        args += ["--merge", MERGE]
    result = subprocess.run(args + list(extra), env=env or ENV, text=True, capture_output=True)
    retain_reports(mode, expected, capture, result)
    assert result.returncode == expected, f"exit {result.returncode}, want {expected}: {result.stdout} {result.stderr}"
    report = json.loads((capture / "report.json").read_text())
    assert report["verdict"] == {0: "PASS", 1: "FAIL", 2: "UNKNOWN", 3: "UNKNOWN"}[expected], report
    if detail:
        assert any(detail in row.get("detail", "") for row in report.get("assertions", [])), report
    return report


def usage(args):
    result = subprocess.run(["bash", str(WRAPPER)] + args, env=ENV, text=True, capture_output=True)
    assert result.returncode == 2, (result.returncode, result.stdout, result.stderr)
    assert json.loads(result.stdout)["exit_code"] == 2


check("help exits zero", lambda: subprocess.run(["bash", str(WRAPPER), "--help"], env=ENV,
      stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True))
for label, args in [
    ("missing mode", []), ("unknown mode", ["unknown"]),
    ("missing capture directory", ["pending"]),
    ("unknown flag", ["pending", "--mystery", "x"]),
    ("missing option value", ["pending", "--capture-dir"]),
    ("relative capture path", ["pending", "--capture-dir", "relative"]),
    ("relative binary path", ["pending", "--binaries", "relative"]),
    ("relative mutants path", ["pending", "--mutants-dir", "relative"]),
    ("relative deployment path", ["index-readiness", "--deployment-input", "relative"]),
    ("duplicate option", ["pending", "--baseline", "x", "--baseline", "y"]),
    ("production without merge", ["production", "--capture-dir", str(WORK / "no-merge")]),
    ("malformed merge", ["production", "--merge", "abc"]),
]:
    check("usage refuses " + label, lambda args=args: usage(args))
for mode in ("plans", "pending", "skew", "held", "page-accounting", "membership-migrate"):
    check(mode + " refuses missing supplied executable (UNKNOWN)",
          lambda mode=mode: invoke(mode, 3, extra=("--binaries", str(WORK / "absent"))))
check("index-readiness refuses missing authorized export", lambda: invoke("index-readiness", 3))
check("production refuses missing authorized export", lambda: invoke("production", 3))
check("production refuses empty export", lambda: invoke("production", 3, {}))

producer = WORK / "producer"
producer.mkdir()
(producer / "commit").write_text(SOURCE + "\n")
(producer / "merged").touch()
(producer / "declaration.json").write_text('{"synthetic":true}\n')
validator = executable(producer / "validator", """#!/usr/bin/env python3
import json, os, sys
assert not any(k.startswith(('DISPATCH_TOKEN', 'ENVOY_TOKEN')) or k.startswith('BROKER_') for k in os.environ)
x = json.load(open(sys.argv[1]))
ok = x.get('merged') is True and x.get('applied') is True and x.get('first_compatible_pin_change') is True
ok = ok and x.get('changed_image') is True and x.get('runner_image') == x.get('released_runner_image')
ok = ok and bool(x.get('serving_database_target')) and x.get('order') == ['versions-success', 'migrate-success', 'serving-mutation']
sys.exit(0 if ok else 1)
""")
READBACK = dict(merged=True, applied=True, first_compatible_pin_change=True, changed_image=True,
                runner_image="example/runner@sha256:synthetic", released_runner_image="example/runner@sha256:synthetic",
                serving_database_target="disposable-test-target", order=["versions-success", "migrate-success", "serving-mutation"])
write_json(producer / "readback.json", READBACK)
DEPLOYMENT = dict(source_root=str(producer), source_commit=SOURCE, declaration=str(producer / "declaration.json"),
                  readback=str(producer / "readback.json"), validator_command=[str(validator), str(producer / "readback.json")])
check("index-readiness invokes the exact producer validator", lambda: invoke("index-readiness", 0, DEPLOYMENT))


def readiness_control(field, value):
    bad = dict(READBACK, **{field: value})
    write_json(producer / "readback.json", bad)
    try:
        invoke("index-readiness", 1, DEPLOYMENT, detail="producer validator refused")
    finally:
        write_json(producer / "readback.json", READBACK)


check("index-readiness refuses no-change apply", lambda: readiness_control("changed_image", False))
check("index-readiness refuses pre-wiring export", lambda: readiness_control("applied", False))
check("index-readiness refuses out-of-order rollout", lambda: readiness_control("order", ["serving-mutation", "migrate-success", "versions-success"]))
check("index-readiness refuses wrong released runner", lambda: readiness_control("runner_image", "example/other"))
check("index-readiness refuses missing serving database", lambda: readiness_control("serving_database_target", ""))
check("index-readiness refuses absent producer validator", lambda: invoke("index-readiness", 3, dict(DEPLOYMENT, validator_command=[])))

NOW = datetime.datetime.now(datetime.timezone.utc).isoformat()


def plan(blocks, loading=False, serialized=0):
    envelope = {"Plan": {"Shared Hit Blocks": blocks, "Shared Read Blocks": 0}}
    if loading:
        envelope["Serialization"] = {"Shared Hit Blocks": serialized, "Shared Read Blocks": 0}
    return [envelope]


def observation(kind, blocks, **fields):
    name = kind + "-" + fields.get("phase", "lookup")
    return dict(kind=kind, statement=name, statement_fingerprint="fingerprint-" + name,
                build_commit=MERGE, sql_commit=MERGE, period_seconds=3600, published_at=NOW,
                explain=plan(blocks, kind == "pending" and fields.get("phase") == "loading"), **fields)


ids = ["candidate-" + str(n) for n in range(101)]
PAIR = dict(replica="synthetic-replica", sample_id="synthetic-pass", variant="no-state", batch="first", candidate_ids=ids, candidate_count=101)
OBSERVATIONS = [observation("reuse", 49), observation("legacy", 70000),
                observation("pending", 456, phase="selection", **PAIR),
                observation("pending", 4444, phase="loading", **PAIR)]
PRODUCTION = dict(collection_commands=[["synthetic-capacity-reader", "--export"]], deployment=DEPLOYMENT,
                  build_commit=MERGE, sql_commit=MERGE,
                  indexes=[dict(name=name, indisvalid=True, indisready=True) for name in
                           ("grants_enrollment_live_expiry", "grants_request", "grants_live_expiry",
                            "pending_memberships_stored_pending", "pending_memberships_pending",
                            "pending_memberships_expired_stored", "pending_memberships_expired_due", "pending_memberships_uncomputed",
                            "pending_membership_entries_stored_pending", "pending_membership_entries_pending",
                            "pending_membership_entries_expired_stored", "pending_membership_entries_expired_due")],
                  statements={row["statement"]: row["statement_fingerprint"] for row in OBSERVATIONS}, observations=OBSERVATIONS)


def production_change(change, expected=1, detail=None):
    data = copy.deepcopy(PRODUCTION)
    change(data)
    return invoke("production", expected, data, detail=detail)


check("production accepts S=456 H=44*C C=101 T=4900 and reuse=49", lambda: invoke("production", 0, PRODUCTION))
check("production refuses selection at exactly 457", lambda: production_change(
    lambda x: x["observations"][2].update(explain=plan(457)), detail="strictly below 457"))
check("production refuses loading at 44*C+1", lambda: production_change(
    lambda x: x["observations"][3].update(explain=plan(4445, True)), detail="loading exceeds 44*C"))
check("production charges outside-root loading serialization", lambda: production_change(
    lambda x: x["observations"][3].update(explain=plan(4444, True, 1)), detail="loading exceeds 44*C"))


def loading_boundary(count, blocks, expected):
    data = copy.deepcopy(PRODUCTION)
    for row in data["observations"][2:]:
        row.update(candidate_ids=ids[:count], candidate_count=count)
    data["observations"][3].update(explain=plan(blocks, True))
    invoke("production", expected, data, detail="loading exceeds 44*C" if expected else None)


for count, blocks, expected in ((1, 44, 0), (1, 45, 1), (2, 88, 0), (2, 89, 1)):
    check(f"production C={count} H={blocks} exits {expected}",
          lambda count=count, blocks=blocks, expected=expected: loading_boundary(count, blocks, expected))

check("production refuses duplicate candidate allowance", lambda: production_change(
    lambda x: x["observations"][2]["candidate_ids"].__setitem__(100, "candidate-0"), detail="duplicate candidate IDs"))
check("production refuses multiplied denominator", lambda: production_change(
    lambda x: x["observations"][2].update(candidate_count=202), detail="multiplied candidate denominator"))
check("production refuses more than 101 distinct candidates", lambda: production_change(
    lambda x: x["observations"][2].update(candidate_count=102, candidate_ids=ids + ["extra"]), detail="more than 101"))
check("production refuses missing loading phase for C>0", lambda: production_change(
    lambda x: x["observations"].pop(3), detail="missing loading phase"))
check("production refuses missing paired selection", lambda: production_change(
    lambda x: x["observations"].pop(2), detail="missing paired selection"))
check("production refuses empty read", lambda: production_change(
    lambda x: x.update(observations=[]), 3, "empty production observation set"))
check("production refuses reuse at exactly 50", lambda: production_change(
    lambda x: x["observations"][0].update(explain=plan(50)), detail="reuse lookup reads 50"))
check("production refuses stale sample", lambda: production_change(
    lambda x: x["observations"][0].update(published_at=(datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(hours=3)).isoformat()), detail="sample is stale"))
check("production refuses sample at exactly two periods", lambda: production_change(
    lambda x: x["observations"][0].update(published_at=(datetime.datetime.now(datetime.timezone.utc) - datetime.timedelta(hours=2)).isoformat()), detail="sample is stale"))
check("production refuses wrong executing build", lambda: production_change(
    lambda x: x["observations"][0].update(build_commit="c" * 40), detail="executing build"))
check("production refuses wrong SQL commit", lambda: production_change(
    lambda x: x["observations"][0].update(sql_commit="c" * 40), detail="sampled SQL"))
check("production refuses unknown statement fingerprint", lambda: production_change(
    lambda x: x["observations"][0].update(statement_fingerprint="wrong"), detail="unknown sampled SQL fingerprint"))
check("production refuses invalid index", lambda: production_change(
    lambda x: x["indexes"][0].update(indisvalid=False), detail="invalid or unready index"))
check("production refuses unready index", lambda: production_change(
    lambda x: x["indexes"][0].update(indisready=False), detail="invalid or unready index"))
check("production refuses missing exact index", lambda: production_change(
    lambda x: x["indexes"].pop(0), detail="invalid or unready index"))
check("production refuses missing active-entry expired-due index", lambda: production_change(
    lambda x: x.update(indexes=[index for index in x["indexes"] if index["name"] != "pending_membership_entries_expired_due"]),
    detail="missing, duplicate, invalid or unready index: pending_membership_entries_expired_due"))
check("production refuses missing raw plan", lambda: production_change(
    lambda x: x["observations"][0].pop("explain"), 3, "missing complete raw EXPLAIN"))
check("production refuses absent SERIALIZE counters", lambda: production_change(
    lambda x: x["observations"][3]["explain"][0].pop("Serialization"), 3, "missing loading SERIALIZE"))
check("production refuses cross-batch loading", lambda: production_change(
    lambda x: x["observations"][3].update(batch="other"), detail="missing loading phase"))
check("production refuses duplicate selection phase", lambda: production_change(
    lambda x: x["observations"].append(copy.deepcopy(x["observations"][2])), detail="duplicate phase"))


def empty_candidates(data, loading=False):
    for row in data["observations"][2:]:
        row.update(candidate_ids=[], candidate_count=0, explain=plan(1 if loading else 0, row["phase"] == "loading"))
    if not loading:
        data["observations"].pop(3)


check("production accepts paired empty selection without loading", lambda: production_change(empty_candidates, 0))
check("production refuses C=0 H>0", lambda: production_change(lambda x: empty_candidates(x, True), detail="C=0 has nonzero loading"))

# A synthetic driver checks the wrapper's interface, not broker behavior. Its PASS can only
# satisfy these standalone wiring tests; it is never supplied as real process evidence.
DRIVER = """#!/usr/bin/env python3
import json, os, pathlib, sys
(pathlib.Path(__file__).parents[1] / 'invoked').touch()
m = json.load(open(pathlib.Path(__file__).parents[1] / 'manifest.json'))
test = m['fixture_test']
if '-test.list' in sys.argv:
    if m.get('fixture_behavior') != 'absent-test': print(test)
    sys.exit(0)
prefix, label = m['fixture_prefix'], m['label']
assert os.environ[prefix+'_ACTION'] == 'run'
assert os.environ[prefix+'_LABEL'] == label
assert os.environ[prefix+'_INPUTS'] == str(pathlib.Path(__file__).parents[1])
assert os.environ[prefix+'_SOURCE_ROOT'] == m['source_root']
assert os.path.isabs(os.environ[prefix+'_CAPTURE']) and os.path.isabs(os.environ['TMPDIR'])
assert not any(k.startswith(('DISPATCH_TOKEN', 'ENVOY_TOKEN')) or (k.startswith('BROKER_') and k != 'BROKER_TEST_DATABASE_URL') for k in os.environ)
assert 'ENVOY_TEST_GO_OVERLAY' not in os.environ
if prefix == 'PAGE_ACCOUNTING': assert os.environ['PAGE_ACCOUNTING_SCALE'] == 'full'
if prefix == 'MEMBERSHIP' and 'fixture_deployment' in m: assert os.environ['MEMBERSHIP_DEPLOYMENT_INPUT'] == m['fixture_deployment']
if prefix == 'HELD' and label != 'head':
    head = pathlib.Path(os.environ[prefix+'_HEAD_CAPTURE'])
    assert (head / 'test-exit-code').read_text().strip() == '0'
out = pathlib.Path(os.environ[prefix+'_CAPTURE'])
assert out.name == label
out.mkdir(parents=True, exist_ok=True)
b = m.get('fixture_behavior')
verdict = 'FAIL' if label != 'head' or b == 'failure' else 'PASS'
rows = [{'row':'synthetic-contract', 'verdict': verdict}]
summary = {'row':'summary', 'verdict':verdict, 'control':'CAUGHT' if label != 'head' else 'not-a-control'}
if b == 'uncaught': summary['control'] = 'NOT_CAUGHT'
if b == 'failed-row': rows[0]['verdict'] = 'FAIL'
if b == 'unknown-row': rows[0]['verdict'] = 'UNKNOWN'
if b == 'unknown': summary['verdict'] = 'UNKNOWN'
if b == 'smoke': summary.update(verdict='SMOKE_PASS', smoke=True)
if b != 'missing-summary': rows.append(summary)
if b == 'duplicate-summary': rows.append(summary)
(out / 'evidence.jsonl').write_text(''.join(json.dumps(r)+'\\n' for r in rows))
status = 'SKIP' if b == 'skip' else verdict
print('--- '+status+': '+test+' (0.00s)')
if b == 'crash': sys.exit(2)
sys.exit(0 if status in ('PASS', 'SKIP') else 1)
"""
SYNTHETIC_MODES = {
    "pending": ("PENDING", "TestCipherdPendingProcess", ["truncated-continuation", "capped-legacy", "appended-mixed-prefix"]),
    "skew": ("PENDING", "TestCipherdPendingSkewProcess", ["truncated-continuation", "capped-legacy", "appended-mixed-prefix"]),
    "held": ("HELD", "TestCipherdHeldReadProcess", ["omitted-notify", "synchronous-listener", "polling-500ms"]),
    "page-accounting": ("PAGE_ACCOUNTING", "TestCipherdPageAccountingProcess", ["history_scan", "per_id_loading", "drop_loading_from_total", "multiply_denominator", "second_visible_lookahead", "second_selection_batch", "empty_cursor_on_short_page", "delete_overdue_membership_on_dismiss", "delay_interval_until_sweep", "disable_old_writer_trigger", "stale_backfill_resurrect", "changed_tenfold_stream", "dropped_membership_indexes"]),
    "membership-migrate": ("MEMBERSHIP", "TestCipherdMembershipMigrateProcess", ["early-checkpoint", "early-ready", "stale-backfill", "missing-old-trigger", "second-pool-acquisition", "boot-backfill", "ignored-cancellation", "early-seed-trigger", "long-source-lock", "waiting-backfill", "explicit-unready-page", "silent-fallback", "false-success", "phase-local-deadline-reset", "historical-0026-omission", "fresh-boot-delayed-marker", "fresh-boot-extra-probe", "fresh-boot-cached-fallback", "early-active-trigger", "first-cutover-only"]),
}


def inputs(mode, behavior=None, behavior_label="head"):
    prefix, test, labels = SYNTHETIC_MODES[mode]
    base = WORK / ("inputs-" + str(cases))
    for label in ["head"] + labels:
        path = base / label
        programs = (["broker", "dev-oidc-issuer", "dev-airlock-stands", "agent-secrets", "agent-secrets-helper", "agent-secrets-devrelay"]
                    if mode == "held" else ["broker", "baseline-broker"] if mode == "membership-migrate" else
                    ["broker", "dispatch", "dev-oidc-issuer", "listener", "agent-secrets", "agent-secrets-helper", "natsd", "natsprobe"] + (["baseline-broker"] if mode in ("pending", "skew") else []))
        manifest = dict(label=label, source_root=str(ROOT), binaries={}, fixture_prefix=prefix, fixture_test=test,
                        fixture_behavior=behavior if label == behavior_label else None, fixture_deployment=str(producer / "readback.json"))
        for name in programs + ["driver"]:
            binary = executable(path / "bin" / name, DRIVER if name == "driver" else "#!/bin/sh\nexit 92\n")
            manifest["binaries"][name] = dict(sha256=hashlib.sha256(binary.read_bytes()).hexdigest())
        write_json(path / "manifest.json", manifest)
    return base


def wiring(mode):
    base = inputs(mode)
    report = invoke(mode, 0, extra=("--binaries", str(base), "--mutants-dir", str(base),
                                    "--deployment-input", str(producer / "readback.json")))
    assert len(report["controls"]) == len(SYNTHETIC_MODES[mode][2])
    assert all(row["control"] == "CAUGHT" for row in report["controls"])
    assert len(report["runs"]) == 1 + len(report["controls"])
    assert {row["row"] for row in report["controls"]} == set(SYNTHETIC_MODES[mode][2])
    assert all((base / label / "invoked").is_file() for label in ["head"] + SYNTHETIC_MODES[mode][2])


for mode in SYNTHETIC_MODES:
    check(mode + " synthetic driver receives exact run inputs, isolates credentials and catches every declared control", lambda mode=mode: wiring(mode))


def broken_driver(behavior, mode="page-accounting", expected=3):
    base = inputs(mode, behavior)
    report = invoke(mode, expected, extra=("--binaries", str(base), "--mutants-dir", str(base),
                                         "--deployment-input", str(producer / "readback.json")))
    assert (base / "head/invoked").is_file()
    assert not any((base / label / "invoked").exists() for label in SYNTHETIC_MODES[mode][2])
    assert report["controls"] == []
    assert [run["label"] for run in report["runs"]] == ([] if behavior == "absent-test" else ["head"])


for behavior in ("absent-test", "skip", "crash", "unknown", "smoke", "missing-summary", "duplicate-summary"):
    check("page-accounting refuses synthetic " + behavior + " evidence", lambda behavior=behavior: broken_driver(behavior))
check("page-accounting failed head assertion stops controls despite a passing summary",
      lambda: broken_driver("failed-row", expected=1))
check("page-accounting unknown head assertion stops controls despite a passing summary",
      lambda: broken_driver("unknown-row"))


def stopped_control(behavior, expected):
    mode = "membership-migrate"
    labels = SYNTHETIC_MODES[mode][2]
    stop_at = 1
    stopped = labels[stop_at]
    base = inputs(mode, behavior, stopped)
    report = invoke(mode, expected, extra=("--binaries", str(base), "--mutants-dir", str(base),
                                         "--deployment-input", str(producer / "readback.json")))
    completed = labels[:stop_at]
    assert [run["label"] for run in report["runs"]] == ["head"] + completed + [stopped]
    assert all((base / label / "invoked").is_file() for label in ["head"] + completed + [stopped])
    assert not any((base / label / "invoked").exists() for label in labels[stop_at + 1:])
    assert report["runs"][0]["summary"]["verdict"] == "PASS"
    assert all(row["control"] == "CAUGHT" and row["verdict"] == "PASS" for row in report["controls"][:len(completed)])
    assert [row["row"] for row in report["controls"]] == completed + ([stopped] if expected == 1 else [])
    if expected == 1:
        assert report["controls"][-1]["verdict"] == "FAIL"


check("membership-migrate failed head stops before any control executable",
      lambda: broken_driver("failure", "membership-migrate", 1))
check("membership-migrate uncaught control stops before downstream control executables",
      lambda: stopped_control("uncaught", 1))
check("membership-migrate incomplete control stops before downstream control executables",
      lambda: stopped_control("missing-summary", 3))


def scale_control_refusal(label, behavior):
    base = inputs("page-accounting", behavior, label)
    if behavior == "missing":
        (base / label / "manifest.json").unlink()
    report = invoke("page-accounting", 3 if behavior == "missing" else 1,
                    extra=("--binaries", str(base), "--mutants-dir", str(base)))
    labels = SYNTHETIC_MODES["page-accounting"][2]
    prior = labels[:labels.index(label)]
    assert [run["label"] for run in report["runs"]] == ["head"] + prior + ([] if behavior == "missing" else [label])
    assert not any(row["row"] == label and row["verdict"] == "PASS" for row in report["controls"])
    assert not any((base / later / "invoked").exists() for later in labels[labels.index(label) + 1:])


for label in ("changed_tenfold_stream", "dropped_membership_indexes"):
    for behavior in ("missing", "uncaught"):
        check(f"page-accounting refuses {behavior} {label} control",
              lambda label=label, behavior=behavior: scale_control_refusal(label, behavior))


def missing_program():
    base = inputs("page-accounting")
    (base / "head/bin/broker").unlink()
    invoke("page-accounting", 3, extra=("--binaries", str(base), "--mutants-dir", str(base)), detail="missing required executable")
    assert not any((base / label / "invoked").exists() for label in ["head"] + SYNTHETIC_MODES["page-accounting"][2])


check("page-accounting refuses a missing M3 stack executable without building", missing_program)


def missing_m3():
    base = inputs("page-accounting")
    (base / "head/bin/driver").unlink()
    invoke("page-accounting", 3, extra=("--binaries", str(base), "--mutants-dir", str(base)), detail="missing required executable")


check("page-accounting refuses missing real M3 driver binary", missing_m3)


def sampler_absent():
    base = WORK / ("plans-" + str(cases))
    # The supplied store binary has no named S1 sampler. A package pass is not evidence.
    executable(base / "store.test", "#!/bin/sh\nexit 0\n")
    report = invoke("plans", 3, extra=("--binaries", str(base)), detail="S1 revised R13a sampler producer")
    assert not any(row["verdict"] == "PASS" for row in report["assertions"])


check("plans names the missing S1 revised sampler instead of accepting a package pass", sampler_absent)


def all_reports():
    report = invoke("all", 3, extra=("--binaries", str(WORK / "absent")))
    assert "checks" in report, report
    assert set(report["checks"]) == {"c-hot-process", "c-page-accounting", "c-membership-migrate"}
    assert {row["row"] for row in report["assertions"]} == {"plans", "pending", "skew", "held", "membership-migrate", "page-accounting"}
    assert all(row["verdict"] == "UNKNOWN" for row in report["assertions"])
    assert report["separate_proofs"] == [{"requirement": "R4", "entrypoint": "TestCipherdRereadProcess",
                                          "verdict": "NOT_RUN", "report": None}]


check("all retains six executed mode reports and separates the direct reread proof", all_reports)
print(f"hot-reads-check.test: {cases - failures} passed, {failures} failed, 0 skips", flush=True)
sys.exit(1 if failures else 0)
PY
