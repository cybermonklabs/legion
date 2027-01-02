`scripts/e2e/agent-restart.sh` has runs that stop the daemon of the tested project (`daemon-down`, `daemon-stops`, `daemon-rollout`).
Its EXIT trap starts the daemon again, ends the fault and moves the issue to `backlog`.
On a cancel or at its time limit, the staging Job sends TERM through `timeout` to the run and to its whole process group.
Four faults can then stop that clean-up.

## What changes

- **TERM, HUP and INT run the clean-up themselves** and then exit with 143, 129 and 130.
  Without a trap of its own, a signal can end bash before the EXIT trap has run; #21707 measured this for `lib/agent-run.sh`.
  And an `exit` in a signal's trap ends an EXIT trap that has just begun, so a signal at that moment skipped the whole clean-up.
  `lib/agent-run.sh` had the same gap, and it has the same repair here.
- **A stale lock no longer refuses the clean-up.**
  `staging-run.ts` holds `.lock` in the run's directory while it works.
  A signal that ends it there leaves the lock, and `capture` and `cleanup --abort` then fail, so the issue keeps its slot.
  The EXIT trap now removes the lock before `capture`, and again when `capture` fails.
  No `staging-run.ts` of the run is alive then, because the script runs each one in the foreground.
- **The last `capture` has 120 seconds**, as in `lib/agent-run.sh`.
  The clean-up ignores signals, so a slow capture could use up the time until the Job's KILL, and the issue then kept its slot.

No verdict and no exit code of a run that ends by itself changes.
No agent and no server uses this script.

## How it was checked

- A stand-in for the staging side gets the calls.
  GNU `timeout` passes the signal on, as in the Job, while the script blocks in the command that the table names.
  A try is good when the script ordered the start of a daemon that it had stopped, and when its call of `cleanup` was not refused.

  |Signal, and where the script was|main|this change|
  |---|---|---|
  |TERM during `start`|0 of 40|40 of 40|
  |HUP during `start`|0 of 16|16 of 16|
  |TERM while the daemon is stopped, two places|80 of 80|80 of 80|
  |HUP while the daemon is stopped|14 of 16|16 of 16|
  |INT while the daemon is stopped|8 of 8|8 of 8|

  In the 40 tries of the first row on main, the lock refused the clean-up 39 times, and bash skipped the EXIT trap once.
  In the two bad tries of the fourth row, the daemon stayed stopped.

- A signal that is put before the first command of the clean-up (a `DEBUG` trap in a copy of the exact functions and traps of both files), for HUP, INT and TERM: before, no step of the clean-up ran; now each step runs once, with the exit codes above.
  The exit codes 0, 1, 2, 3 and 42 of a run that ends by itself stay as they are.
- `--self-test`: `ok self-test`; `bash -n` and `shellcheck` are clean.

## Limits

- KILL still skips the clean-up, and the daemon then stays stopped.
  The Job sends it 240 seconds after TERM.
- A signal to the script alone, not to its group, waits until the running command ends, which can take minutes.
- Not run on staging.

## Way back

Revert this commit.

