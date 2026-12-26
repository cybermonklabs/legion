#!/usr/bin/env python3
import argparse
import copy
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import shutil
import signal
import stat
import subprocess
import sys
import threading
import time

sys.dont_write_bytecode = True

from fixtures import PROJECT, cases, tiny


HERE = Path(__file__).resolve().parent
TOKEN = b"synthetic-a47-token-not-a-real-credential"
ROOT_KEYS = {"schema", "run_id", "project", "exporter_sha256", "helper_sha256", "started_at", "updated_at", "ended_at", "stage", "complete", "exit_code", "counters", "current", "corpus", "census"}
COUNTER_KEYS = {"requests", "issues_listed", "issues_read", "done_issues_read", "issues_exported", "pair_records", "spec_reads", "event_pages", "pairs_found", "pairs_kept"}
CURRENT_KEYS = {"issue_index", "version", "request_kind", "http_status", "curl_exit", "response_bytes"}
STAGES = {"starting", "issue_keys", "issue_metadata", "projects", "close_reasons", "pair_selection", "pair_direction", "issue_versions", "title_history", "issue_output", "pair_output", "counts", "corpus_digest", "publish_corpus", "stdout_counts", "complete"}
REQUEST_KINDS = {"none", "issue_list", "projects", "messages", "events", "markdown", "issue", "other"}
RETAINED_ROOT = Path("/legion/scratch/tmp/a47-synthetic-parent-proof")
ORIGINAL_ORACLE_SHA256 = "f6f366ee2e1528f61660c3f001e951158cf52d6dfd20b6c6882fae45d21aee38"
RETAINED_HASHES = {
    "full/results.json": "e99533860e8d06079375d4630086d50c830d5477b143d403f9ca192e1a2db0d2",
    "known-wrong/results.json": "4f84fcceef4b737c7901f17c64c2962b41406ca920e7f93e090626367eb7d5a9",
    "full.stdout": "adc9857ae83e5ad582ac7d865bc4e5df4558ffe4ece982b7bff9a5749dc85bbc",
    "full.stderr": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "full.exit": "4355a46b19d348dc2f57c046f8ef63d4538ebb936000f3c9ee954a27460dd865",
    "known-wrong.stdout": "6a9fb8d2cb0e16cb6c1797d4a6f116745d6b8bbf385779cfc79960b88491af43",
    "known-wrong.stderr": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "known-wrong.exit": "4355a46b19d348dc2f57c046f8ef63d4538ebb936000f3c9ee954a27460dd865",
    "wrong-input.stdout": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
    "wrong-input.stderr": "0514afd6233dcd920e2a7243f68e45c2284d1f9aa81f8cb6ce8c330e6348610f",
    "wrong-input.exit": "53c234e5e8472b6ac51c1ae1cab3fe06fad053beb8ebfd8977b010655bfdd3c3",
}
LIMITS = {"process_wait_seconds": 35, "signal_route_wait_seconds": 8, "handler_wait_seconds": 12}


def within(path, root):
    return path == root or root in path.parents


def digest(data):
    return hashlib.sha256(data).hexdigest()


def file_info(path):
    if not path.is_file():
        return {"exists": False}
    data = path.read_bytes()
    return {"exists": True, "bytes": len(data), "sha256": digest(data), "mode": oct(stat.S_IMODE(path.stat().st_mode))}


def write_json(path, value):
    path.write_text(json.dumps(value, sort_keys=True, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    path.chmod(0o600)


def equal_bytes(left, right):
    return left == right


def qualified(corpus, receipt, observed_exit):
    return (
        observed_exit == 0 and isinstance(receipt, dict)
        and receipt.get("schema") == 1 and receipt.get("complete") is True
        and receipt.get("stage") == "complete" and receipt.get("exit_code") == 0
        and receipt.get("corpus", {}).get("published") is True
        and receipt["corpus"].get("bytes") == len(corpus)
        and receipt["corpus"].get("sha256") == digest(corpus)
    )


def metadata_errors(data, source_hashes, *, complete):
    errors = []
    if not isinstance(data, dict) or set(data) != ROOT_KEYS:
        return ["metadata-root-fields"]
    expected_nested = {"counters": COUNTER_KEYS, "current": CURRENT_KEYS, "corpus": {"published", "bytes", "sha256"}}
    for key, fields in expected_nested.items():
        if not isinstance(data[key], dict) or set(data[key]) != fields:
            errors.append("metadata-fields-" + key)
    if errors:
        return errors
    if data["schema"] != 1 or data["project"] != PROJECT or data["stage"] not in STAGES:
        errors.append("metadata-schema-project-stage")
    if data["exporter_sha256"] != source_hashes[0] or data["helper_sha256"] != source_hashes[1]:
        errors.append("metadata-source-hashes")
    if not isinstance(data["run_id"], str):
        return errors + ["metadata-run-id-type"]
    if not data["run_id"].startswith(".related-recall."):
        errors.append("metadata-run-id")
    for key in ("started_at", "updated_at"):
        if not isinstance(data[key], str) or len(data[key]) != 20 or not data[key].endswith("Z"):
            errors.append("metadata-time-" + key)
    if complete and (not isinstance(data["ended_at"], str) or len(data["ended_at"]) != 20):
        errors.append("metadata-ended-at")
    if type(data["corpus"]["published"]) is not bool or not isinstance(data["corpus"]["sha256"], str) or (data["corpus"]["sha256"] and (len(data["corpus"]["sha256"]) != 64 or any(c not in "0123456789abcdef" for c in data["corpus"]["sha256"]))):
        errors.append("metadata-corpus-types")
    if "/" in data["run_id"] or len(data["run_id"]) > 64:
        errors.append("metadata-run-id-format")
    if type(data["complete"]) is not bool or (data["exit_code"] is not None and type(data["exit_code"]) is not int):
        errors.append("metadata-completion-types")
    integers = list(data["counters"].values()) + [data["current"][k] for k in ("issue_index", "version", "curl_exit", "response_bytes")] + [data["corpus"]["bytes"]]
    if any(type(v) is not int or v < 0 for v in integers):
        errors.append("metadata-counter-types")
    current = data["current"]
    if current["request_kind"] not in REQUEST_KINDS or not isinstance(current["http_status"], str) or (current["http_status"] and (len(current["http_status"]) != 3 or not current["http_status"].isdigit())):
        errors.append("metadata-current-request")
    census = data["census"]
    if not isinstance(census, dict) or set(census) not in (set(), {"done_issues", "pairs_kept", "forward", "reversed"}) or any(type(v) is not int or v < 0 for v in census.values()):
        errors.append("metadata-census-fields")
    encoded = json.dumps(data, ensure_ascii=False).encode()
    if len(encoded) > 16384 or any(marker in encoded for marker in (TOKEN, b"Authorization:", b"SYNTHETIC_TITLE_", b"SYNTHETIC_BODY_", b"SYNTHETIC_MARKDOWN_", b"http://", b"https://", b"token-input")):
        errors.append("metadata-content-or-credential")
    return errors


class FixtureServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, fixture):
        super().__init__(("127.0.0.1", 0), FixtureHandler)
        self.fixture = fixture
        self.ledger = []
        self.active = 0
        self.maximum_active = 0
        self.lock = threading.Lock()
        self.entered = threading.Event()
        self.release = threading.Event()
        self.block_route = fixture.get("block_route")

    def __enter__(self):
        self.thread = threading.Thread(target=self.serve_forever, daemon=True)
        self.thread.start()
        return self

    def __exit__(self, *_):
        self.release.set()
        self.shutdown()
        self.server_close()
        self.thread.join(timeout=2)


class FixtureHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def log_message(self, *_):
        pass

    def do_GET(self):
        server = self.server
        path = self.path.removeprefix("/api/v1")
        answer = server.fixture["routes"].get(path)
        authorized = self.headers.get("Authorization", "").encode() == b"Bearer " + TOKEN
        with server.lock:
            server.active += 1
            server.maximum_active = max(server.maximum_active, server.active)
            entry = {"ordinal": len(server.ledger) + 1, "method": self.command, "route": path, "authorized": authorized, "known": answer is not None}
            server.ledger.append(entry)
        try:
            if path == server.block_route:
                server.entered.set()
                server.release.wait(timeout=LIMITS["handler_wait_seconds"])
            answer = answer or {"status": 400, "headers": {}, "body": "synthetic unknown route"}
            body = answer["body"].encode("utf-8")
            entry["status"] = answer["status"]
            entry["response_bytes"] = len(body)
            self.send_response(answer["status"] if authorized else 401)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            for key, value in answer["headers"].items():
                self.send_header(key, value)
            self.end_headers()
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            entry["client_disconnected"] = True
        finally:
            with server.lock:
                server.active -= 1

    do_POST = do_GET
    do_PUT = do_GET
    do_DELETE = do_GET
    do_PATCH = do_GET


def credential_files(root):
    found = []
    needles = (TOKEN,)
    for path in sorted(root.rglob("*")):
        if not path.is_file() or path.is_symlink():
            continue
        with path.open("rb") as stream:
            suffix = b""
            while True:
                chunk = stream.read(65536)
                if not chunk:
                    break
                data = suffix + chunk
                if any(needle in data for needle in needles):
                    found.append(str(path.relative_to(root)))
                    break
                suffix = data[-128:]
    return found


def source_snapshots(manifest_path, output):
    manifest = json.loads(manifest_path.read_text())
    sources = {"original": [], "candidate": []}
    for entry in manifest["files"]:
        for kind, field, hash_field in (("original", "original", "original_sha256"), ("candidate", "changed", "changed_sha256")):
            source = Path(entry[field])
            data = source.read_bytes()
            if digest(data) != entry[hash_field]:
                raise ValueError("source-hash-mismatch")
            relative = Path("packages/envoy/scripts") / ("lib/dispatch-export.sh" if source.name == "dispatch-export.sh" else "related-recall.sh")
            target = output / "inputs" / kind / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
            target.chmod(0o400)
            sources[kind].append({"source": str(source), "snapshot": str(target), "sha256": digest(data)})
    for kind in sources:
        sources[kind].sort(key=lambda item: item["snapshot"].endswith("lib/dispatch-export.sh"))
        if len(sources[kind]) != 2:
            raise ValueError("source-manifest-file-count")
    return manifest, sources


def installed_tools():
    names = ("bash", "curl", "jq", "sha256sum", "mv", "cat")
    tools = {name: shutil.which(name) for name in names}
    if any(value is None for value in tools.values()):
        raise ValueError("required-tool-missing")
    return {name: str(Path(path).resolve()) for name, path in tools.items()}


def faults(fixture):
    if fixture.get("fault") in ("transport", "first_record", "mid_record", "counts", "digest", "after_corpus_rename", "receipt_rename"):
        return fixture["fault"]
    return "none"


def run_one(fixture, kind, destination, root, sources, tools, prior, deadline):
    root.mkdir(parents=True)
    scratch = root / "scratch"
    scratch.mkdir()
    (root / "home").mkdir()
    output = root / "corpus.jsonl"
    receipt_path = root / "corpus.jsonl.receipt.json"
    if destination == "prior":
        output.write_bytes(prior[0])
        receipt_path.write_bytes(prior[1])
    token_path = root / "token-input"
    token_path.write_bytes(TOKEN + b"\r\n")
    token_path.chmod(0o600)
    environment = {
        "PATH": os.environ.get("PATH", os.defpath), "HOME": str(root / "home"),
        "TMPDIR": str(scratch), "LANG": "C.UTF-8", "LC_ALL": "C.UTF-8",
        "DISPATCH_TOKEN_FILE": str(token_path), "NO_PROXY": "*",
        "CURL_HOME": str(root / "home"), "PYTHONDONTWRITEBYTECODE": "1",
    }
    fault = faults(fixture)
    if fault != "none":
        bin_dir = root / "bin"
        bin_dir.mkdir()
        wrapped = "curl" if fault == "transport" else "jq" if fault in ("first_record", "mid_record", "counts") else "sha256sum" if fault == "digest" else "mv"
        (bin_dir / wrapped).symlink_to(HERE / "fault_driver.py")
        config = {"fault": fault, "fault_route": fixture.get("fault_route"), "tools": tools, "counter": str(root / "fault-count"), "triggered": str(root / "fault-triggered.json")}
        write_json(root / "fault-config.json", config)
        environment["SYNTHETIC_FAULT_CONFIG"] = str(root / "fault-config.json")
        environment["PATH"] = str(bin_dir) + os.pathsep + environment["PATH"]
    script = sources[kind][0]["snapshot"]
    if fixture.get("mode") == "issue_keys":
        command = [tools["bash"], "-c", '. "$1"; dispatch_export_open related-recall; list_issue_keys "$2" "$workdir/keys"; cat "$workdir/keys"', "synthetic-key-reader", sources[kind][1]["snapshot"], PROJECT]
    else:
        command = [tools["bash"], script, PROJECT, str(output)]
    started = time.monotonic()
    timed_out = False
    signal_sent = None
    signal_ready = True
    try:
        with FixtureServer(fixture) as server, (root / "stdout.bin").open("wb") as stdout, (root / "stderr.bin").open("wb") as stderr:
            environment["DISPATCH_URL"] = "http://127.0.0.1:" + str(server.server_port)
            broken_read = broken_write = None
            child_stdout = stdout
            if fixture.get("fault") == "broken_stdout":
                broken_read, broken_write = os.pipe()
                os.close(broken_read)
                child_stdout = broken_write
            process = subprocess.Popen(command, cwd=root, env=environment, stdin=subprocess.DEVNULL, stdout=child_stdout, stderr=stderr, start_new_session=True)
            if broken_write is not None:
                os.close(broken_write)
            if fixture.get("signal"):
                signal_ready = server.entered.wait(timeout=min(LIMITS["signal_route_wait_seconds"], max(0.1, deadline - time.monotonic())))
                if signal_ready:
                    signal_sent = fixture["signal"]
                    os.killpg(process.pid, getattr(signal, "SIG" + signal_sent))
                server.release.set()
            try:
                code = process.wait(timeout=min(LIMITS["process_wait_seconds"], max(0.1, deadline - time.monotonic())))
            except subprocess.TimeoutExpired:
                timed_out = True
                os.killpg(process.pid, signal.SIGKILL)
                code = process.wait()
            server.release.set()
            ledger = copy.deepcopy(server.ledger)
            maximum_active = server.maximum_active
    finally:
        token_path.unlink(missing_ok=True)
    write_json(root / "requests.json", {"requests": ledger, "maximum_active": maximum_active})
    result = {
        "kind": kind, "destination": destination, "exit_code": code, "timed_out": timed_out,
        "elapsed_seconds": round(time.monotonic() - started, 3), "signal_sent": signal_sent,
        "signal_route_reached": signal_ready, "requests": ledger, "maximum_active": maximum_active,
        "fault_triggered": (root / "fault-triggered.json").exists(),
        "authentication_input_removed": not token_path.exists(),
    }
    result = evaluate_run(fixture, root, result, sources, prior)
    write_json(root / "result.json", result)
    return result


def evaluate_run(fixture, root, observation, sources, prior):
    result = copy.deepcopy(observation)
    result["errors"] = []
    result["metadata"] = []
    kind, destination, code = result["kind"], result["destination"], result["exit_code"]
    ledger = result["requests"]
    timed_out, signal_ready = result["timed_out"], result["signal_route_reached"]
    maximum_active = result["maximum_active"]
    output, receipt_path = root / "corpus.jsonl", root / "corpus.jsonl.receipt.json"
    fault = faults(fixture)
    result.update(stdout=file_info(root / "stdout.bin"), stderr=file_info(root / "stderr.bin"),
                  corpus=file_info(output), receipt=file_info(receipt_path), credential_files=credential_files(root))
    errors = result["errors"]
    if timed_out:
        errors.append("bounded-process-timeout")
    if not signal_ready:
        errors.append("signal-fixture-route-not-reached")
    if fixture.get("signal") and result["signal_sent"] != fixture["signal"]:
        errors.append("fixture-signal-not-sent")
    if maximum_active > 1 or any(entry["method"] != "GET" or not entry["authorized"] or not entry["known"] for entry in ledger):
        errors.append("request-serial-get-auth-route")
    if result["credential_files"]:
        errors.append("persisted-synthetic-credential")
    if fault != "none" and not result["fault_triggered"]:
        errors.append("injected-fault-not-reached")
    if not result["authentication_input_removed"] or (root / "token-input").exists():
        errors.append("authentication-input-not-removed")
    if kind == "candidate" and fixture["expect"] == "failure" and fixture.get("fault_route") and fault != "transport":
        if not ledger or ledger[-1]["route"] != fixture["fault_route"]:
            errors.append("required-input-refusal-route")
    if fixture["expect"] == "success":
        stdout_bytes = (root / "stdout.bin").read_bytes()
        if any(line.encode() + b"\n" not in stdout_bytes for line in fixture.get("stdout_contains", [])):
            errors.append("literal-rejection-reason-census")
    for route in fixture.get("required_routes", []):
        if route not in [entry["route"] for entry in ledger]:
            errors.append("required-cursor-not-reached")
    if kind == "candidate" and fixture.get("mode") != "issue_keys":
        result["credential_scan_scope"] = "all owned attempt files after removing the caller-supplied synthetic token"
        hashes = [entry["sha256"] for entry in sources[kind]]
        metadata_paths = sorted(root.glob(".related-recall.*/progress.json")) + sorted(root.glob(".related-recall.*/failure.json"))
        if receipt_path.exists():
            metadata_paths.append(receipt_path)
        for path in metadata_paths:
            try:
                metadata = json.loads(path.read_bytes())
                is_old = destination == "prior" and path == receipt_path and path.read_bytes() == prior[1]
                if not is_old:
                    errors.extend(metadata_errors(metadata, hashes, complete=fixture["expect"] == "success"))
                result["metadata"].append({"path": str(path.relative_to(root)), "sha256": digest(path.read_bytes()), "value": metadata if not metadata_errors(metadata, hashes, complete=False) else None})
            except (ValueError, TypeError, KeyError):
                errors.append("metadata-not-json")
        if not metadata_paths:
            errors.append("no-progress-metadata")
        stage_paths = list(root.glob(".related-recall.*"))
        if any(stat.S_IMODE(path.stat().st_mode) != 0o700 for path in stage_paths):
            errors.append("staging-directory-mode")
        if len(stage_paths) != 1 or len(list(root.glob(".related-recall.*/progress.json"))) != 1:
            errors.append("progress-stage-directory-count")
        for path in root.glob(".related-recall.*/progress.json"):
            try:
                progress = json.loads(path.read_bytes())
                expected_stage = fixture.get("expected_stage")
                if expected_stage and progress.get("stage") != expected_stage:
                    errors.append("failure-stage-mismatch")
            except ValueError:
                errors.append("progress-not-json")
        corpus = output.read_bytes() if output.exists() else b""
        try:
            receipt = json.loads(receipt_path.read_bytes()) if receipt_path.exists() else None
        except ValueError:
            receipt = None
        result["qualifies_observed_run"] = qualified(corpus, receipt, code)
        result["qualifies_bytes_receipt_only"] = qualified(corpus, receipt, 0)
        if fixture["expect"] == "success":
            if code != 0 or not result["qualifies_observed_run"]:
                errors.append("completed-export-not-qualified")
            else:
                try:
                    records = [json.loads(line) for line in corpus.splitlines()]
                    issue_records = [r for r in records if r["record"] == "issue"]
                    pairs = [r for r in records if r["record"] == "pair"]
                    done = sum(json.loads(fixture["routes"]["/issues/" + key]["body"])["status"] == "done" for key in fixture["keys"])
                    expected = {"issues_listed": len(fixture["keys"]), "issues_read": len(fixture["keys"]), "issues_exported": len(fixture["keys"]), "done_issues_read": done, "pair_records": len(pairs), "pairs_kept": len(pairs), "requests": len(ledger)}
                    expected["spec_reads"] = sum(entry["route"].startswith("/artifacts/") for entry in ledger)
                    expected["event_pages"] = sum("/events?" in entry["route"] for entry in ledger)
                    if any(receipt["counters"][key] != value for key, value in expected.items()) or [r["key"] for r in issue_records] != fixture["keys"] or len(records) != len(issue_records) + len(pairs):
                        errors.append("independent-record-census")
                    forward = sum(r["direction"] == "forward" for r in pairs)
                    reverse = sum(r["direction"] == "reversed" for r in pairs)
                    if forward + reverse != len(pairs) or receipt["census"] != {"done_issues": receipt["counters"]["done_issues_read"], "pairs_kept": len(pairs), "forward": forward, "reversed": reverse} or receipt["counters"]["pairs_found"] < len(pairs):
                        errors.append("independent-pair-census")
                    if fixture["name"] == "core":
                        pair_shapes = {(r["closed"], r["survivor"], r["direction"]) for r in pairs}
                        if len(pairs) != 6 or ("PX-5", "PX-6", "reversed") not in pair_shapes or ("PX-6", "PX-5", "forward") in pair_shapes or ("PX-2", "PX-4", "forward") not in pair_shapes:
                            errors.append("literal-core-direction-dedup-chain")
                except (ValueError, TypeError, KeyError):
                    errors.append("corpus-or-receipt-schema")
                if stat.S_IMODE(output.stat().st_mode) != 0o600 or stat.S_IMODE(receipt_path.stat().st_mode) != 0o600:
                    errors.append("published-file-mode")
        else:
            errors.extend(failure_publication_errors(fixture, destination, output, receipt_path, prior, code, result["qualifies_observed_run"]))
            if fixture.get("signal") != "KILL":
                failures = list(root.glob(".related-recall.*/failure.json"))
                if len(failures) != 1:
                    errors.append("failure-metadata-missing")
                else:
                    try:
                        failure = json.loads(failures[0].read_bytes())
                        if failure["complete"] is not False or failure["exit_code"] in (None, 0) or failure["exit_code"] != (code if code >= 0 else 128 - code):
                            errors.append("failure-exit-completion")
                    except (ValueError, KeyError, TypeError):
                        errors.append("failure-metadata-invalid")
    elif fixture["expect"] == "success" and code != 0:
        errors.append("expected-success-exit")
    elif fixture["expect"] == "failure" and code == 0:
        result["baseline_diagnosis"] = ["expected-refusal-exit"]
    if kind == "original" and output.exists() and fixture["expect"] == "success" and stat.S_IMODE(output.stat().st_mode) != 0o600:
        errors.append("original-corpus-mode")
    return result


def failure_publication_errors(fixture, destination, output, receipt_path, prior, code, qualifies):
    errors = []
    if code == 0 or qualifies:
        errors.append("incomplete-export-qualified")
    publication = fixture.get("fault") in ("after_corpus_rename", "receipt_rename", "broken_stdout")
    unchanged_prior = (
        destination == "prior" and output.is_file() and receipt_path.is_file()
        and output.read_bytes() == prior[0] and receipt_path.read_bytes() == prior[1]
    )
    if not publication:
        if destination == "fresh" and output.exists():
            errors.append("premature-canonical-corpus")
        if destination == "prior" and not unchanged_prior:
            errors.append("prior-destination-changed-before-publication")
    if receipt_path.exists() and not unchanged_prior:
        errors.append("new-receipt-on-failure")
    if publication and receipt_path.exists():
        errors.append("receipt-survives-failed-publication")
    return errors


def compare_runs(original, candidate, original_root, candidate_root, *, known_wrong=False, key_mode=False):
    errors = []
    left = (original_root / "stdout.bin").read_bytes()
    right = (candidate_root / "stdout.bin").read_bytes()
    if not equal_bytes(left, right):
        errors.append("stdout-byte-mismatch")
    left_routes = [(r["method"], r["route"]) for r in original["requests"]]
    right_routes = [(r["method"], r["route"]) for r in candidate["requests"]]
    if left_routes != right_routes:
        errors.append("ordered-get-route-mismatch")
    if original["exit_code"] == 0 and candidate["exit_code"] == 0 and not key_mode:
        left_path = original_root / "corpus.jsonl"
        right_path = candidate_root / "corpus.jsonl"
        if not left_path.exists() or not right_path.exists():
            errors.append("successful-corpus-absent")
        elif not equal_bytes(left_path.read_bytes(), right_path.read_bytes() + (b"\n" if known_wrong else b"")):
            errors.append("corpus-byte-mismatch-known-wrong" if known_wrong else "corpus-byte-mismatch")
    return errors


def qualification_controls(corpus, receipt):
    variants = []
    for field, value in (("complete", False), ("stage", "counts"), ("exit_code", 1)):
        altered = copy.deepcopy(receipt)
        altered[field] = value
        variants.append(("receipt-" + field, corpus, altered, 0))
    altered = copy.deepcopy(receipt)
    altered["corpus"]["published"] = False
    variants.extend([("not-published", corpus, altered, 0), ("missing-receipt", corpus, None, 0), ("changed-corpus", corpus + b"\n", receipt, 0), ("failed-os-exit", corpus, receipt, 1)])
    return [{"name": name, "rejected": not qualified(body, meta, code)} for name, body, meta, code in variants]


def prior_pair(root):
    corpus = (root / "corpus.jsonl").read_bytes().replace(b"SYNTHETIC_MARKDOWN_", b"SYNTHETIC_PRIOR_MARKDOWN_", 1)
    receipt = json.loads((root / "corpus.jsonl.receipt.json").read_bytes())
    receipt["corpus"].update(bytes=len(corpus), sha256=digest(corpus))
    return corpus, (json.dumps(receipt, sort_keys=True, indent=2) + "\n").encode()


def evaluate_case(fixture, case_result, case_dir, *, known_wrong=False, tiny_corpus=None):
    original = next((run for run in case_result["runs"] if run["kind"] == "original"), None)
    case_result["baseline_diagnosis"] = {"original_errors": [], "comparison_errors": []}
    if original and fixture["expect"] == "failure":
        case_result["baseline_diagnosis"]["original_errors"] = original.get("baseline_diagnosis", [])
        original_corpus = case_dir / "original-fresh/corpus.jsonl"
        if original["exit_code"] == 0 and original_corpus.is_file():
            case_result["baseline_diagnosis"]["published_with_exit_zero"] = True
            case_result["baseline_diagnosis"]["canonical_corpus"] = file_info(original_corpus)
            if fixture.get("fault_route", "").endswith("/events?after=0&limit=200"):
                key = fixture["fault_route"].split("/")[2]
                records = [json.loads(line) for line in original_corpus.read_bytes().splitlines()]
                case_result["baseline_diagnosis"]["required_title_history_missing"] = any(
                    record.get("record") == "issue" and record.get("key") == key and "title_versions" not in record
                    for record in records)
    for candidate in (run for run in case_result["runs"] if run["kind"] == "candidate"):
        run_dir = case_dir / ("candidate-" + candidate["destination"])
        if original:
            comparisons = compare_runs(original, candidate, case_dir / "original-fresh", run_dir,
                                       known_wrong=known_wrong, key_mode=fixture.get("mode") == "issue_keys")
            target = case_result["errors"] if fixture["expect"] == "success" else case_result["baseline_diagnosis"]["comparison_errors"]
            target.extend(comparisons)
            if fixture["expect"] == "failure":
                expected_routes = [(run["method"], run["route"]) for run in original["requests"]]
                boundary = fixture.get("fault_route")
                if boundary and faults(fixture) != "transport":
                    boundary_index = next((index for index, route in enumerate(expected_routes) if route == ("GET", boundary)), None)
                    if boundary_index is None:
                        case_result["errors"].append("baseline-required-input-route-absent")
                    else:
                        expected_routes = expected_routes[:boundary_index + 1]
                if [(run["method"], run["route"]) for run in candidate["requests"]] != expected_routes:
                    case_result["errors"].append("required-input-get-route-mismatch")
        if fixture.get("same_output_as") == "tiny" and tiny_corpus is not None and candidate["exit_code"] == 0:
            if (run_dir / "corpus.jsonl").read_bytes() != tiny_corpus:
                case_result["errors"].append("irrelevant-payload-changed-output")
        if fixture["name"] == "tiny" and candidate["destination"] == "fresh" and candidate["exit_code"] == 0 and (run_dir / "corpus.jsonl.receipt.json").exists():
            corpus = (run_dir / "corpus.jsonl").read_bytes()
            receipt = json.loads((run_dir / "corpus.jsonl.receipt.json").read_bytes())
            case_result["qualification_controls"] = qualification_controls(corpus, receipt)
            case_result["oracle_controls"] = {
                "corpus_newline_rejected": not equal_bytes(corpus, corpus + b"\n"),
                "stdout_newline_rejected": not equal_bytes((run_dir / "stdout.bin").read_bytes(), (run_dir / "stdout.bin").read_bytes() + b"\n"),
                "route_reorder_rejected": candidate["requests"] != list(reversed(candidate["requests"])),
            }
            if not all(control["rejected"] for control in case_result["qualification_controls"]) or not all(case_result["oracle_controls"].values()):
                case_result["errors"].append("qualification-or-oracle-control-not-caught")
    if fixture.get("mode") == "issue_keys":
        expected = ("\n".join(fixture["keys"]) + "\n").encode()
        if any((case_dir / (run["kind"] + "-" + run["destination"]) / "stdout.bin").read_bytes() != expected for run in case_result["runs"]):
            case_result["errors"].append("literal-key-page-census")
    case_result["status"] = "fail" if case_result["errors"] or any(run["errors"] for run in case_result["runs"]) else "pass"


def interruption_cases():
    result = []
    for fault in ("first_record", "mid_record", "counts", "digest", "after_corpus_rename", "receipt_rename", "broken_stdout"):
        case = tiny()
        case.update(name="injected-" + fault.replace("_", "-"), expect="failure", fault=fault, transport="real-loopback-curl-with-injected-local-publication-fault", coverage=["injected " + fault])
        case["expected_stage"] = {"first_record": "issue_output", "mid_record": "issue_output", "counts": "counts", "digest": "corpus_digest", "after_corpus_rename": "publish_corpus", "receipt_rename": "complete", "broken_stdout": "stdout_counts"}[fault]
        result.append(case)
    for name in ("TERM", "KILL"):
        case = tiny()
        case.update(name="signal-" + name.lower(), expect="failure", signal=name, block_route="/issues/PX-1/messages", transport="real-loopback-curl-with-owned-process-group-signal", coverage=[name + " while owned loopback request is blocked", "last progress stage and counters", "no authorization file after signal"])
        case["expected_stage"] = "close_reasons"
        result.append(case)
    return result


def bind_evidence(root, recorded, result, *, retained):
    if recorded["schema"] != 1 or recorded["proof_kind"] != "synthetic-only":
        raise ValueError("evidence-schema")
    if recorded["source_revision"] != result["source_revision"] or recorded["source_manifest_sha256"] != result["source_manifest_sha256"]:
        raise ValueError("evidence-source-manifest")
    for kind, entries in result["sources"].items():
        if len(recorded["sources"][kind]) != len(entries):
            raise ValueError("evidence-source-count")
        for entry, old in zip(entries, recorded["sources"][kind]):
            if old["source"] != entry["source"] or old["sha256"] != entry["sha256"] or digest(Path(old["snapshot"]).read_bytes()) != entry["sha256"]:
                raise ValueError("evidence-source-identity")
            if not within(Path(old["snapshot"]).resolve(), root.resolve() / "inputs"):
                raise ValueError("evidence-snapshot-path")
    proof_names = ("synthetic_parity.py", "fixtures.py", "fault_driver.py") if retained else result["proof_sources"]
    for name in proof_names:
        expected = ORIGINAL_ORACLE_SHA256 if retained and name == "synthetic_parity.py" else result["proof_sources"][name]["sha256"]
        if recorded["proof_sources"][name]["sha256"] != expected:
            raise ValueError("evidence-proof-identity")
    if recorded["tools"] != result["tools"]:
        raise ValueError("evidence-tool-identity")
    if recorded["errors"] or recorded["not_run"] or recorded["credential_files"]:
        raise ValueError("evidence-infrastructure-errors")


def retained_evidence(result):
    result["retained_bindings"] = {}
    for relative, expected in RETAINED_HASHES.items():
        path = RETAINED_ROOT / relative
        actual = digest(path.read_bytes())
        if actual != expected:
            raise ValueError("retained-file-identity-" + relative)
        result["retained_bindings"][relative] = actual
    full = json.loads((RETAINED_ROOT / "full/results.json").read_bytes())
    bind_evidence(RETAINED_ROOT / "full", full, result, retained=True)
    known_wrong = json.loads((RETAINED_ROOT / "known-wrong/results.json").read_bytes())
    bind_evidence(RETAINED_ROOT / "known-wrong", known_wrong, result, retained=True)
    if (not known_wrong["known_wrong"] or not known_wrong["known_wrong_detected"]
            or known_wrong["status"] != "fail" or known_wrong["exit_code"] != 1
            or known_wrong["selected_cases"] != ["tiny"]
            or {error for case in known_wrong["cases"] for error in case["errors"]} != {"corpus-byte-mismatch-known-wrong"}
            or any(run["errors"] for case in known_wrong["cases"] for run in case["runs"])):
        raise ValueError("retained-known-wrong-control")
    result["original_attempt"] = {
        "results": str(RETAINED_ROOT / "full/results.json"), "status": full["status"],
        "exit_code": full["exit_code"], "complete_matrix": full["complete_matrix"],
        "failed_cases": [case["name"] for case in full["cases"] if case["status"] != "pass"],
        "oracle_sha256": ORIGINAL_ORACLE_SHA256,
    }
    return full


def bound_run(fixture, root, observation, sources, prior):
    if json.loads((root / "result.json").read_bytes()) != observation:
        raise ValueError("evidence-run-record")
    ledger = json.loads((root / "requests.json").read_bytes())
    if ledger != {"requests": observation["requests"], "maximum_active": observation["maximum_active"]}:
        raise ValueError("evidence-request-ledger")
    evaluated = evaluate_run(fixture, root, observation, sources, prior)
    for field in ("stdout", "stderr", "corpus", "receipt", "credential_files", "metadata"):
        if evaluated[field] != observation[field]:
            raise ValueError("evidence-observed-files-" + field)
    if evaluated["fault_triggered"] != (root / "fault-triggered.json").exists():
        raise ValueError("evidence-fault-trigger")
    for error in observation["errors"]:
        if observation["kind"] == "original" and fixture["expect"] == "failure" and error == "expected-refusal-exit":
            continue
        if error not in evaluated["errors"]:
            evaluated["errors"].append(error)
    return evaluated


def retained_prior(full, sources):
    fixture = tiny()
    case = next(case for case in full["cases"] if case["name"] == "tiny")
    root = RETAINED_ROOT / "full/cases/tiny/candidate-fresh"
    observation = next(run for run in case["runs"] if run["kind"] == "candidate" and run["destination"] == "fresh")
    evaluated = bound_run(fixture, root, observation, sources, None)
    fixture_bytes = (json.dumps(fixture, sort_keys=True, indent=2, ensure_ascii=False) + "\n").encode()
    if digest(fixture_bytes) != case["fixture_sha256"] or (root.parent / "fixture.json").read_bytes() != fixture_bytes:
        raise ValueError("retained-prior-fixture-identity")
    if evaluated["errors"]:
        raise ValueError("retained-prior-seed-invalid")
    return prior_pair(root)


def reevaluate_case(fixture, root, recorded, sources, prior, *, known_wrong=False, tiny_corpus=None, publication_control=False):
    case_dir = root / "cases" / fixture["name"]
    if json.loads((case_dir / "result.json").read_bytes()) != recorded:
        raise ValueError("evidence-case-record")
    fixture_bytes = (json.dumps(fixture, sort_keys=True, indent=2, ensure_ascii=False) + "\n").encode()
    if digest(fixture_bytes) != recorded["fixture_sha256"] or (case_dir / "fixture.json").read_bytes() != fixture_bytes:
        raise ValueError("evidence-fixture-identity")
    publication_case = fixture.get("fault") not in (None, "transport") or fixture.get("signal")
    expected_runs = [] if publication_case else [("original", "fresh")]
    expected_runs += [("candidate", "fresh")]
    if fixture["expect"] == "failure" or fixture["name"] == "tiny":
        expected_runs.append(("candidate", "prior"))
    if [(run["kind"], run["destination"]) for run in recorded["runs"]] != expected_runs:
        raise ValueError("evidence-run-selection")
    if fixture["expect"] == "success" and any(error != "corpus-byte-mismatch-known-wrong" or not known_wrong for error in recorded["errors"]):
        raise ValueError("evidence-success-case-errors")
    if fixture["expect"] == "failure" and any(error not in {"stdout-byte-mismatch", "ordered-get-route-mismatch"} for error in recorded["errors"]):
        raise ValueError("evidence-unrelated-case-errors")
    evaluated = {
        "name": fixture["name"], "expect": fixture["expect"], "transport": fixture["transport"],
        "coverage": fixture["coverage"], "fixture_sha256": recorded["fixture_sha256"],
        "original_status": recorded["status"], "original_errors": recorded["errors"],
        "original_run_errors": [{"kind": run["kind"], "destination": run["destination"], "errors": run["errors"]} for run in recorded["runs"]],
        "runs": [], "errors": [], "evidence_root": str(root),
    }
    for observation in recorded["runs"]:
        run_dir = case_dir / (observation["kind"] + "-" + observation["destination"])
        evaluated["runs"].append(bound_run(fixture, run_dir, observation, sources, prior))
    evaluate_case(fixture, evaluated, case_dir, known_wrong=known_wrong, tiny_corpus=tiny_corpus)
    if publication_control:
        original = next(run for run in recorded["runs"] if run["kind"] == "original")
        control_observation = copy.deepcopy(original)
        control_observation["kind"] = "candidate"
        control = evaluate_run(fixture, case_dir / "original-fresh", control_observation, sources, None)
        evaluated["candidate_before_control"] = {"status": evaluated["status"], "errors": evaluated["errors"],
                                                "run_errors": [run["errors"] for run in evaluated["runs"]]}
        evaluated["runs"] = [control]
        evaluated["publication_control_detected"] = "premature-canonical-corpus" in control["errors"]
        evaluated["status"] = "fail" if evaluated["errors"] or control["errors"] else "pass"
    return evaluated


def evaluate_retained(args, result, all_cases, sources):
    full = retained_evidence(result)
    if full["selected_cases"] != [fixture["name"] for fixture in all_cases] or not full["complete_matrix"] or full["known_wrong"]:
        raise ValueError("retained-matrix-selection")
    prior = retained_prior(full, sources)
    tiny_corpus = (RETAINED_ROOT / "full/cases/tiny/candidate-fresh/corpus.jsonl").read_bytes()
    known_record = json.loads((RETAINED_ROOT / "known-wrong/results.json").read_bytes())["cases"][0]
    known_prior = prior_pair(RETAINED_ROOT / "known-wrong/cases/tiny/candidate-fresh")
    known = reevaluate_case(tiny(), RETAINED_ROOT / "known-wrong", known_record, sources, known_prior, known_wrong=True)
    result["retained_known_wrong_control"] = known
    if (set(known["errors"]) != {"corpus-byte-mismatch-known-wrong"}
            or any(run["errors"] for run in known["runs"])):
        raise ValueError("retained-known-wrong-rejudgement")
    selected_root = selected = None
    if args.selected_results:
        selected_path = args.selected_results.resolve()
        selected_root = selected_path.parent
        if selected_path.name != "results.json" or within(selected_root, RETAINED_ROOT):
            raise ValueError("selected-results-path")
        selected = json.loads(selected_path.read_bytes())
        bind_evidence(selected_root, selected, result, retained=False)
        if (selected["selected_cases"] != ["signal-kill"] or selected["complete_matrix"] or selected["known_wrong"]
                or selected["status"] != "pass" or selected["exit_code"] != 0
                or len(selected["cases"]) != 1 or selected["cases"][0]["status"] != "pass"
                or selected["cases"][0]["errors"] or any(run["errors"] for run in selected["cases"][0]["runs"])
                or selected.get("evaluation_mode") != "live" or selected.get("budget_seconds") != 35
                or selected.get("limits") != LIMITS or selected.get("prior_source") != str(RETAINED_ROOT / "full")):
            raise ValueError("selected-results-shape-or-limits")
        result["selected_evidence"] = {"results": str(selected_path), "sha256": digest(selected_path.read_bytes())}
    chosen = [fixture for fixture in all_cases if not args.case or fixture["name"] in args.case]
    result.update(selected_cases=[fixture["name"] for fixture in chosen],
                  unselected_cases=[fixture["name"] for fixture in all_cases if fixture not in chosen],
                  complete_matrix=False, composite_complete=False,
                  evaluation_mode="identity-bound-composite" if selected else "retained-evaluation")
    for fixture in chosen:
        replacement = selected is not None and fixture["name"] == "signal-kill"
        root = selected_root if replacement else RETAINED_ROOT / "full"
        evidence = selected if replacement else full
        recorded = next(case for case in evidence["cases"] if case["name"] == fixture["name"])
        case = reevaluate_case(fixture, root, recorded, sources, prior, known_wrong=args.known_wrong,
                               tiny_corpus=tiny_corpus, publication_control=args.publication_control)
        if replacement:
            retained_case = next(item for item in full["cases"] if item["name"] == fixture["name"])
            case["superseded_retained_evaluation"] = reevaluate_case(fixture, RETAINED_ROOT / "full", retained_case, sources, prior, tiny_corpus=tiny_corpus)
        case["reuse_decision"] = ("selected-live-evidence" if replacement else "retained-observations-rejudged") if case["status"] == "pass" else "not-qualified"
        case["retained_original_status"] = next(item["status"] for item in full["cases"] if item["name"] == fixture["name"])
        result["cases"].append(case)
        if case.get("qualification_controls"):
            result["qualification_controls"] = case["qualification_controls"]
            result["oracle_controls"] = case["oracle_controls"]
    if args.publication_control:
        result["publication_control_detected"] = all(case["publication_control_detected"] for case in result["cases"])
    if selected:
        result["composite_complete"] = len(chosen) == len(all_cases) and all(case["status"] == "pass" for case in result["cases"])
    for root in (RETAINED_ROOT / "full", RETAINED_ROOT / "known-wrong", selected_root):
        if root is not None and credential_files(root):
            result["errors"].append("credential-persisted-in-evidence")


def run_live(args, result, all_cases, sources, tools, output, deadline, save):
    selected = [case for case in all_cases if not args.case or case["name"] in args.case]
    result.update(selected_cases=[case["name"] for case in selected],
                  unselected_cases=[case["name"] for case in all_cases if case not in selected],
                  complete_matrix=len(selected) == len(all_cases), evaluation_mode="live",
                  budget_seconds=args.budget_seconds, limits=LIMITS)
    prior = None
    if not any(fixture["name"] == "tiny" for fixture in selected):
        full = retained_evidence(result)
        prior = retained_prior(full, sources)
        result["prior_source"] = str(RETAINED_ROOT / "full")
    tiny_corpus = None
    for ordinal, fixture in enumerate(selected):
        if time.monotonic() >= deadline:
            result["not_run"] = [case["name"] for case in selected[ordinal:]]
            result["errors"].append("suite-deadline")
            break
        case_dir = output / "cases" / fixture["name"]
        case_dir.mkdir(parents=True)
        write_json(case_dir / "fixture.json", fixture)
        (case_dir / "fixture.json").chmod(0o400)
        case_result = {"name": fixture["name"], "expect": fixture["expect"], "transport": fixture["transport"],
                       "coverage": fixture["coverage"], "fixture_sha256": digest((case_dir / "fixture.json").read_bytes()),
                       "runs": [], "errors": []}
        result["cases"].append(case_result)
        save()
        try:
            publication_case = fixture.get("fault") not in (None, "transport") or fixture.get("signal")
            if not publication_case:
                case_result["runs"].append(run_one(fixture, "original", "fresh", case_dir / "original-fresh", sources, tools, None, deadline))
            destinations = ["fresh"]
            if fixture["expect"] == "failure" or fixture["name"] == "tiny":
                if prior is None and fixture["name"] != "tiny":
                    raise ValueError("prior-seed-not-complete")
                if prior is not None:
                    destinations.append("prior")
            for destination in destinations:
                run_dir = case_dir / ("candidate-" + destination)
                candidate = run_one(fixture, "candidate", destination, run_dir, sources, tools, prior, deadline)
                case_result["runs"].append(candidate)
                if fixture["name"] == "tiny" and destination == "fresh" and candidate["exit_code"] == 0 and (run_dir / "corpus.jsonl.receipt.json").exists():
                    tiny_corpus = (run_dir / "corpus.jsonl").read_bytes()
                    prior = prior_pair(run_dir)
                    if "prior" not in destinations:
                        destinations.append("prior")
            evaluate_case(fixture, case_result, case_dir, known_wrong=args.known_wrong, tiny_corpus=tiny_corpus)
            if case_result.get("qualification_controls"):
                result["qualification_controls"] = case_result["qualification_controls"]
                result["oracle_controls"] = case_result["oracle_controls"]
        except Exception as error:
            case_result["errors"].append("orchestrator-" + type(error).__name__)
        case_result["status"] = "fail" if case_result["errors"] or any(run["errors"] for run in case_result["runs"]) else "pass"
        write_json(case_dir / "result.json", case_result)
        save()


def main():
    parser = argparse.ArgumentParser(description="Bounded synthetic old/candidate Bash/jq/curl parity; no external service or corpus input.")
    parser.add_argument("--output", type=Path)
    parser.add_argument("--source-manifest", type=Path, default=HERE.parent / "source-hashes.json")
    parser.add_argument("--case", action="append", default=[])
    parser.add_argument("--budget-seconds", type=int, default=240)
    parser.add_argument("--known-wrong", action="store_true", help="Deliberately add one comparison-only corpus newline; expected exit is 1.")
    parser.add_argument("--list-cases", action="store_true")
    parser.add_argument("--retained-evaluation", action="store_true", help="Rejudge immutable retained observations without executing exporters.")
    parser.add_argument("--publication-control", action="store_true", help="Judge original incomplete event publications as candidate outputs; expected exit is 1.")
    parser.add_argument("--selected-results", type=Path, help="Bind a separately executed signal-kill result into a retained composite.")
    args = parser.parse_args()
    all_cases = cases() + interruption_cases()
    names = {case["name"] for case in all_cases}
    if args.list_cases:
        print(json.dumps([{"name": case["name"], "expect": case["expect"], "coverage": case["coverage"], "transport": case["transport"]} for case in all_cases], indent=2))
        return 0
    if args.output is None or args.output.exists() or not 1 <= args.budget_seconds <= 600 or set(args.case) - names:
        parser.error("use a new --output path, a 1..600 second budget, and only names from --list-cases")
    if args.known_wrong and args.case != ["tiny"]:
        parser.error("--known-wrong requires exactly --case tiny")
    if within(args.output.resolve(), RETAINED_ROOT):
        parser.error("--output must be outside the immutable retained evidence")
    if args.publication_control and (not args.retained_evaluation or args.known_wrong or set(args.case) != {"attachment-events", "invalid-json-events"}):
        parser.error("--publication-control requires retained evaluation of exactly the two event refusal cases")
    if args.selected_results and (not args.retained_evaluation or args.case or args.known_wrong or args.publication_control):
        parser.error("--selected-results requires an unfiltered retained composite")
    os.umask(0o077)
    output = args.output.resolve()
    output.mkdir(parents=True)
    result = {"schema": 1, "status": "running", "proof_kind": "synthetic-only", "known_wrong": args.known_wrong, "cases": [], "errors": [], "not_run": [], "missing": ["near-copy-replay compatibility", "measured RSS or asymptotic bound", "disk-full/fsync/power-loss durability", "concurrent writers", "invalid endpoint schemas, duplicate object keys, multiple top-level JSON values", "INT and HUP signal variants", "real network transport outage and retry exhaustion", "full exporter at 250/251 issues; page cursor proof calls the actual helper", "live API, private corpus, database load and scoring are unauthorized"]}
    def save():
        write_json(output / "results.next.json", result)
        (output / "results.next.json").replace(output / "results.json")
    save()
    deadline = time.monotonic() + args.budget_seconds
    try:
        tools = installed_tools()
        manifest, sources = source_snapshots(args.source_manifest.resolve(), output)
        result["source_revision"] = manifest["original_export_head"]
        result["sources"] = sources
        result["source_manifest_sha256"] = digest(args.source_manifest.read_bytes())
        result["proof_sources"] = {name: file_info(HERE / name) for name in ("synthetic_parity.py", "fixtures.py", "fault_driver.py", "parent-checks.sh", "README.md")}
        result["tools"] = {name: {"path": path, **file_info(Path(path))} for name, path in tools.items()}
        if args.retained_evaluation:
            evaluate_retained(args, result, all_cases, sources)
        else:
            run_live(args, result, all_cases, sources, tools, output, deadline, save)
        for kind, entries in sources.items():
            for entry in entries:
                if digest(Path(entry["source"]).read_bytes()) != entry["sha256"] or digest(Path(entry["snapshot"]).read_bytes()) != entry["sha256"]:
                    result["errors"].append("source-mutated-" + kind)
        for relative, expected in result.get("retained_bindings", {}).items():
            if digest((RETAINED_ROOT / relative).read_bytes()) != expected:
                result["errors"].append("retained-evidence-mutated")
        for name, expected in result["proof_sources"].items():
            if file_info(HERE / name) != expected:
                result["errors"].append("proof-mutated-" + name)
        for info in result["tools"].values():
            if file_info(Path(info["path"])) != {key: value for key, value in info.items() if key != "path"}:
                result["errors"].append("tool-mutated")
        if result.get("selected_evidence") and digest(Path(result["selected_evidence"]["results"]).read_bytes()) != result["selected_evidence"]["sha256"]:
            result["errors"].append("selected-evidence-mutated")
        result["credential_files"] = credential_files(output)
        if result["credential_files"]:
            result["errors"].append("credential-persisted-anywhere")
    except Exception as error:
        result["errors"].append("setup-or-finalization-" + type(error).__name__ + (":" + str(error) if isinstance(error, ValueError) else ""))
    result["status"] = "fail" if result["errors"] or result["not_run"] or any(case.get("status") != "pass" for case in result["cases"]) else "pass"
    result["known_wrong_detected"] = args.known_wrong and any("corpus-byte-mismatch-known-wrong" in case["errors"] for case in result["cases"])
    result["exit_code"] = 0 if result["status"] == "pass" else 1
    save()
    print(json.dumps({"status": result["status"], "exit_code": result["exit_code"], "cases": len(result["cases"]), "failed_cases": [case["name"] for case in result["cases"] if case.get("status") != "pass"], "results": str(output / "results.json")}, sort_keys=True))
    return result["exit_code"]


if __name__ == "__main__":
    sys.exit(main())
