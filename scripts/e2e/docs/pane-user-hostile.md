# pane-user-hostile.sh

- `pane-user-hostile.sh`

  a pane of a deployment whose panes run as a Unix user of their own holds no act of the daemon's past its bound, fills no line of its log and stops no boot:
  on the box `pane-user-sudo.sh` provisions, a daemon under `runtime.tmux.pane_user` whose worker pane is hostile, its stub planting, as the pane user, a symlink, a directory of its own, an empty `.git` and a `.git` at a name no repository has below `repos/github.com`, a symlink to a directory of its own at `panes/credentials`, and thirty symlinks at 250-byte names in `workspaces`;
  a launch whose gate helper the stub stops with SIGSTOP fails at its gate's bound, the claim's start failure and the daemon's log naming the gate op and the bound, the helper is gone afterwards, the daemon answers `/healthz` and a claims read throughout, and the retry starts its pane;
  the stub's write of long log lines on a gate helper's output through `/proc/<pid>/fd/1` is refused `Permission denied`, since that pipe is the daemon's user's, and the claim's pane starts;
  a launch whose gate the stub answers with a MiB of text fails with that text cut in the claim's start failure and in the log, the bytes cut named, and the retry starts its pane;
  with the stub's loop ended, `legion config check` as the daemon user passes the state directory as the pane left it, and a restart boots over it and serves, renaming the symlink at `panes/credentials` aside, naming the symlink below the shared clones, naming at most ten of the thirty workspaces entries and counting the rest in one line, with no line of the log longer than 8 KiB;
  with the stub's loop started again and forty clones of its own made below `repos/github.com`, a start of the daemon whose credential fix-up's helper the stub stops with SIGSTOP answers no `/healthz` while the helper stands stopped, serves no sooner than the fix-up's own deadline of two minutes and within that deadline, the end of the helper and 58 s for the rest of the boot, logs one warning naming the `configure-credential` op and that deadline, and leaves no process of the pane user's stopped;
  and a start whose boot probe's helper the stub kills logs one warning naming the op it killed and serves, a launch while the stub still kills is refused, its start failure naming the probe's reason, and the launch's next try, the stub's kills over, runs the probe again and starts its pane, the run's `launch_failure_limit` being 10 so that the kills fail no claim.
  Throwaway container only

It mounts the checkout read-only: [`lib/pane-user-box.sh`](./lib/pane-user-box.md#libpane-user-boxsh) builds `legion` from a disposable checkout of the same HEAD and working files, so no mode, owner or git and jj file of the checkout changes.
A provisioning that fails ends on `pane-user-hostile: FAIL …` after the last 80 lines of each of its logs, which the container's own output keeps.
Each stop and start of the daemon holds its signals and its wait for the exit to the start time the daemon's pid had at its launch.

```sh
docker run --rm -v "$PWD:/legion:ro" -w /legion golang:1.27.5-trixie bash scripts/e2e/pane-user-hostile.sh
```
