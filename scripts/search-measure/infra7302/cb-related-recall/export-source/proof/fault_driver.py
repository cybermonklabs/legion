#!/usr/bin/env python3
import json
import os
from pathlib import Path
import subprocess
import sys
from urllib.parse import urlsplit


def main():
    command = Path(sys.argv[0]).name
    config = json.loads(Path(os.environ["SYNTHETIC_FAULT_CONFIG"]).read_text())
    args = sys.argv[1:]
    fault = config["fault"]
    trigger = False
    after = False
    if command == "curl" and fault == "transport":
        path = urlsplit(args[-1]).path.removeprefix("/api/v1")
        trigger = path == config["fault_route"]
        if trigger and "@-" in args:
            sys.stdin.buffer.read()
    elif command == "jq":
        if fault in ("first_record", "mid_record") and "--rawfile" in args and "spec" in args:
            counter = Path(config["counter"])
            ordinal = int(counter.read_text()) + 1 if counter.exists() else 1
            counter.write_text(str(ordinal))
            trigger = ordinal == (1 if fault == "first_record" else 2)
        elif fault == "counts":
            trigger = "-rs" in args
    elif command == "sha256sum" and fault == "digest":
        trigger = any(arg.endswith("/corpus.jsonl") for arg in args)
    elif command == "mv":
        if fault == "after_corpus_rename":
            trigger = any(arg.endswith("/corpus.jsonl") for arg in args)
            after = trigger
        elif fault == "receipt_rename":
            trigger = any(arg.endswith("/receipt.json") for arg in args)
    if trigger:
        if after:
            code = subprocess.run([config["tools"][command], *args], check=False).returncode
            if code:
                return code
        Path(config["triggered"]).write_text(json.dumps({"command": command, "fault": fault, "after_real_command": after}) + "\n")
        if command == "curl":
            sys.stdout.write("000")
            return 7
        return 74
    os.execv(config["tools"][command], [config["tools"][command], *args])


if __name__ == "__main__":
    sys.exit(main())
