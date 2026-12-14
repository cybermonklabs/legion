#!/usr/bin/env python3
"""Attach the measured size check to the S4a draft pull-request body."""
import pathlib
import subprocess
import sys

repo, template, output, base, head = sys.argv[1:]
result = subprocess.run(["python3", "/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/size-check.py", "--repo", repo, "--base", base, "--head", head, "--size-only"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
if result.returncode:
    raise SystemExit(f"size check failed ({result.returncode}):\n{result.stdout}")
body = pathlib.Path(template).read_text().rstrip() + "\n\n## Prompt and skill size\n\n"
body += "`python3 size-check.py --repo . --base " + base + " --head " + head + " --size-only`\n\n"
body += "S4a changes no prompt or skill text and has no named passage in the slice's size table. The check rejects a larger or new protected file. Its control also detects a named passage moved to another protected file; the planted larger, new and moved cases each failed. The retro skill is unchanged.\n\n```text\n" + result.stdout + "```\n\n"
body += "Dispatch: INFRA-8378\nOmp-Session: 01a26242-9b4d-71d0-bf2d-29a55fc773e9\n"
if len(body.encode()) > 60000:
    raise SystemExit("body exceeds safe GitHub limit")
path = pathlib.Path(output)
if path.exists():
    raise SystemExit(f"refuse to overwrite {path}")
path.write_text(body)
print(f"wrote {len(body.encode())} bytes to {path}")
