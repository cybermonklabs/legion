#!/usr/bin/env python3
import base64
import datetime
import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys


FILES = {
    "build": ("build.log", "build.json", "steps.tsv"),
    "test": ("test.log", "bep.json", "steps.tsv"),
}


def digest(path):
    result = hashlib.sha256()
    with path.open("rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            result.update(block)
    return result.hexdigest()


def write_json(path, value):
    path.write_text(json.dumps(value, sort_keys=True, indent=2) + "\n")


def put(store, source, name, *, command_prefix=()):
    if not store:
        return {"attempted": False, "returncode": None, "error": "RT_STORE is unset"}
    try:
        result = subprocess.run([*command_prefix, store, "put", str(source), name], capture_output=True)
    except OSError as error:
        return {"attempted": False, "returncode": None, "error": str(error)}
    return {
        "attempted": True,
        "returncode": result.returncode,
        "stdout_base64": base64.b64encode(result.stdout).decode("ascii"),
        "stderr_base64": base64.b64encode(result.stderr).decode("ascii"),
    }


def snapshot(source, dest, *, at_open=False):
    descriptor = os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(descriptor, "rb") as stream:
        size = os.fstat(stream.fileno())
        if not stat.S_ISREG(size.st_mode):
            raise ValueError("not a regular file")
        with dest.open("xb") as output:
            if at_open:
                remaining = size.st_size
                while remaining:
                    block = stream.read(min(remaining, 1024 * 1024))
                    if not block:
                        raise ValueError("file shrank while snapshotting")
                    output.write(block)
                    remaining -= len(block)
            else:
                shutil.copyfileobj(stream, output)
    return {"sha256": digest(dest), "bytes": dest.stat().st_size}


def main():
    if len(sys.argv) != 8 or sys.argv[1] not in FILES:
        print("usage: checkpoint.py build|test RAW_EXIT ACTUAL_HEAD EXPECTED_HEAD INPUT_PIN INPUT_DIR OUTPUT_DIR", file=sys.stderr)
        return 2
    stage, raw_exit, actual_head, expected_head, input_pin, input_dir, output_dir = sys.argv[1:]
    source = Path(input_dir)
    output = Path(output_dir)
    dest = output / "checkpoints" / stage
    dest.mkdir(parents=True, exist_ok=False)
    identity = {
        "actual_head": actual_head,
        "expected_head": expected_head,
        "input_pin": input_pin,
        "run": {key: os.environ.get(env) for key, env in (
            ("job_name", "PROOF_JOB_NAME"), ("job_uid", "PROOF_JOB_UID"),
            ("pod_name", "PROOF_POD_NAME"), ("pod_uid", "PROOF_POD_UID"),
            ("namespace", "PROOF_NAMESPACE"), ("image", "PROOF_IMAGE"),
        )},
    }
    errors = []
    for key, path in (("input_archive_sha256", Path(os.environ.get("RT_INPUTS", input_dir)) / "route"),
                      ("input_manifest_sha256", source / "SHA256SUMS")):
        try:
            identity[key] = digest(path)
        except OSError as error:
            identity[key] = None
            errors.append({"path": str(path), "error": str(error)})
    pin_sha256 = input_pin.rsplit("@", 1)[1] if "@" in input_pin else None
    if (not input_pin or actual_head != expected_head or not identity["run"]["job_uid"]
            or identity["input_archive_sha256"] != pin_sha256):
        errors.append({"error": "head, input pin, input archive digest or runner Job UID is unavailable or inconsistent"})
    receipt = {
        "schema": "ci-step-checkpoint-v1", "stage": stage, "raw_exit": int(raw_exit),
        "created_at": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "identity": identity, "errors": errors, "files": [],
    }
    store = os.environ.get("RT_STORE")
    complete = not errors
    for name in FILES[stage]:
        entry = {"name": name, "object": f"ci-step/{stage}/{name}", "store": None}
        try:
            entry.update(snapshot(output / name, dest / name))
        except FileNotFoundError:
            entry["status"] = "missing"
            complete = False
        except (OSError, ValueError) as error:
            entry.update(status="unavailable", error=str(error))
            complete = False
        else:
            entry["status"] = "present"
            entry["store"] = put(store, dest / name, entry["object"])
            if entry["store"]["returncode"] != 0:
                complete = False
        receipt["files"].append(entry)
    receipt["status"] = "complete" if complete else "incomplete"
    receipt_path = dest / "receipt.json"
    write_json(receipt_path, receipt)
    receipt_store = put(store, receipt_path, f"ci-step/{stage}/receipt.json")
    write_json(dest / "receipt-store.json", {
        "object": f"ci-step/{stage}/receipt.json", "sha256": digest(receipt_path), **receipt_store,
    })
    complete = complete and receipt_store["returncode"] == 0
    print(f"checkpoint {stage}: {'complete' if complete else 'incomplete'}; receipt put exit {receipt_store['returncode']}")
    for entry in receipt["files"]:
        print(f"checkpoint {stage}: {entry['name']} {entry['status']}; put exit {(entry['store'] or {}).get('returncode')}")
    return 0 if complete else 1


if __name__ == "__main__":
    sys.exit(main())
