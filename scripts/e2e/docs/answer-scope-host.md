# answer-scope-host.sh

- `answer-scope-host.sh`

  on a GitHub-hosted Linux VM, the daemon's answer starter creates a 2 GiB systemd user scope with no swap.
  It preserves stdin and exit status, and an out-of-memory kill leaves the driver able to start another answer.

```sh
gh workflow run e2e.yaml --ref <branch> -f script=answer-scope-host.sh
bash scripts/e2e/answer-scope-host.sh
ANSWER_SCOPE_HOST_CONTROL=1 bash scripts/e2e/answer-scope-host.sh
ANSWER_SCOPE_HOST_CONTROL=2 bash scripts/e2e/answer-scope-host.sh
```

Run on a disposable amd64 Linux host, not in an issue pod.
The proof needs Go, `gh`, `jq`, passwordless `sudo`, systemd and a unified cgroup v2 hierarchy with the memory controller delegated to the user manager.
The hosted job has a 20-minute budget.
The script builds `legion` and a tagged driver from the checkout.
It enables linger for the runner account so systemd starts a user manager even without a login session, then disables linger on exit.
The config uses `runtime: tmux` with local session files, a model route with an unused provider key command, and a loopback database URL that config validation does not dial.
It uses the runner's `gh`, an executable leak-check stand-in that validation only resolves, and an Oh My Pi stand-in that only prints its version.

| Check | Evidence |
| :--- | :--- |
| `user-manager` | The user bus answers, and `user-controllers.txt` lists `memory` for the user manager's cgroup. |
| `config-check-scope-line` | `config-check.log` contains the exact line `answers: each answer's Oh My Pi runs in a 2 GiB systemd user scope`. |
| `scope-leg2` | The driver's stand-in reads its own `memory.max=2147483648` and `memory.swap.max=0`, echoes stdin and exits 7. |
| `scope-leg3` | The driver logs each completed 256 MiB allocation, sees signal 9 before the child prints `touched 2048 MiB`, and stays alive to start another child that exits 0. |
| `negative-control-no-user-manager` | With linger disabled and the user bus absent, leg 1 reports shared memory and the actual `systemd-run` probe failure. |
| `negative-control-no-memory-max` | With only `MemoryMax` removed by the Go overlay, legs 1 and 2 report `memory.max is "max", want 2147483648`. |

The default run requires all three legs to pass and both controls to fail for their stated reasons.
Running a control alone exits nonzero by design.
Control 1 stops the user manager if disabling linger leaves its bus active.
Run that control outside the user manager's cgroup so it cannot stop the proof itself.

`ANSWER_SCOPE_EVIDENCE_DIR` keeps the transcript and individual leg logs, and the control subdirectories keep their own logs and the overlay diff.
If unset, the script prints and keeps a fresh evidence directory under `${TMPDIR:-/tmp}`.
