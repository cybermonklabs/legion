#!/usr/bin/env python3
"""Write a pull-request body with the full measured size table."""
import os
import pathlib
import subprocess
import sys

repo, template, output, base, head = sys.argv[1:]
env = os.environ.copy()
result = subprocess.run(['python3', '/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/size-check.py', '--repo', repo, '--base', base, '--head', head, '--size-only'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
if result.returncode:
    raise SystemExit(f'size check failed ({result.returncode}):\n{result.stdout}')
body = pathlib.Path(template).read_text().split('\n### Prompt and skill size, base and head\n', 1)[0].rstrip() + '\n\n### Prompt and skill size, base and head\n\nThe checker is the `size-check.py` file attached to INFRA-8378. The head below is a local, temporary merge of the PR head into its integration base; this measures the files that would land without merging the PR branch. To reproduce it, merge the base and PR head in a temporary workspace and use that merge commit as `--head`.\n\n`python3 size-check.py --repo . --base ' + base + ' --head ' + head + ' --size-only`\n\nThe check measures the daemon prompt directory and the architect, controller and worker skill directories. S1 has no named passage from the size table. The control moved a named passage within those directories, grew a prompt and added a skill file; the check reported all three and exited 1. The only changed retro-skill file was checked separately.\n\n```text\n' + result.stdout + '```\n\nDispatch: INFRA-8378\nOmp-Session: 01a26242-9b4d-71d0-bf2d-29a55fc773e9\n'
if len(body.encode()) > 60000:
    raise SystemExit('body exceeds safe GitHub limit')
path = pathlib.Path(output)
if path.exists():
    raise SystemExit(f'refuse to overwrite {path}')
path.write_text(body)
print(f'wrote {len(body.encode())} bytes to {path}')
