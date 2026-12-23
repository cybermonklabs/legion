#!/usr/bin/env python3
"""Package the preserved builder and paired driver without changing either source tree."""

import argparse
import base64
import gzip
import hashlib
import io
import json
import pathlib
import tarfile

ROOT = pathlib.Path(__file__).resolve().parent
BASE = ROOT.parent
FILES = ["corrected-10x/" + name for name in ("fixture.sql", "statements.py", "driver.py")]
FILES += ["paired-diagnosis/" + name for name in ("queries.py", "measure.py", "job.sh", "README.md", "bundle.py", "SHA256SUMS")]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("smoke", "full"))
    parser.add_argument("--output", type=pathlib.Path, required=True)
    args = parser.parse_args()
    files = list(FILES)
    if args.mode == "full":
        frozen = ROOT / "frozen"
        if not (frozen / "manifest.json").is_file():
            parser.error("full bundle requires the native smoke's frozen directory")
        files += [str(p.relative_to(BASE)) for p in sorted(frozen.iterdir())]
    raw = io.BytesIO()
    inventory = {}
    with tarfile.open(fileobj=raw, mode="w") as archive:
        for name in files:
            data = (BASE / name).read_bytes()
            inventory[name] = {"bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}
            info = tarfile.TarInfo(name)
            info.size = len(data)
            info.mode = 0o644
            archive.addfile(info, io.BytesIO(data))
    payload = base64.encodebytes(gzip.compress(raw.getvalue(), mtime=0)).decode()
    command = ("set -uo pipefail\nH=/work/tmp/paired-source\nmkdir -p \"$H\" || exit 4\n"
               "base64 -d <<'__PAIRED_SOURCE__' | tar -xz -C \"$H\" || exit 4\n"
               + payload + "__PAIRED_SOURCE__\n"
               "exec bash \"$H/paired-diagnosis/job.sh\" " + args.mode + "\n")
    args.output.write_text(command)
    inventory_path = pathlib.Path(str(args.output) + ".json")
    inventory_path.write_text(json.dumps({"mode": args.mode, "files": inventory,
        "bundle_sha256": hashlib.sha256(command.encode()).hexdigest(), "bundle_bytes": len(command.encode())}, indent=2) + "\n")
    print(f"{hashlib.sha256(command.encode()).hexdigest()}  {args.output}")
    if len(command.encode()) >= 120000:
        raise SystemExit("bundle exceeds the command environment's safe size; use the pushed checkout instead")


if __name__ == "__main__":
    main()
