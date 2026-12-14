#!/usr/bin/env python3
"""Materialize pre-rollout-fix production files for a Go negative control."""
import json
import pathlib
import subprocess

repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-s1-jj')
out = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/rollout-overlay')
out.mkdir(exist_ok=False)
paths = ['packages/daemon/internal/daemon/outbox.go', 'packages/daemon/internal/daemon/notice_routing.go', 'packages/daemon/internal/workflow/standing.go', 'packages/daemon/internal/workflow/owner_acceptance.go']
replace = {}
for i, path in enumerate(paths):
    data = subprocess.check_output(['git', 'show', '754a0715cb9791e8f13bf3c7ef9b2ecc70db302d:' + path], cwd=repo)
    target = out / f'{i}.go'
    target.write_bytes(data)
    replace[str(repo / path)] = str(target)
(out / 'overlay.json').write_text(json.dumps({'Replace': replace}))
print(f'prepared {len(replace)} pre-fix production files')
