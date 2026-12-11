# lib/pane-user-box.sh

The throwaway container provisioning and the start of the daemon user's run shared by [`pane-user-sudo.sh`](../pane-user-sudo.md#pane-user-sudosh) and [`pane-user-hostile.sh`](../pane-user-hostile.md#pane-user-hostilesh).

```sh
. "$root/scripts/e2e/lib/pane-user-box.sh"     # sourced after lib/pane-rig.sh, never run
```

- `pane_user_box_provision SLUG EVIDENCE`

  installs tmux, sudo, PostgreSQL, Debian's gh and the pinned jj (`ci_tools_fetch jj`), starts a cluster whose `pg_hba` asks the daemon's role for a password, makes the daemon user, the pane user and its group, installs the two plugin manifests the boot gate reads into the pane user's own Oh My Pi profile and gives it to that user, writes the sudo rule under `/etc/sudoers.d` and checks it with `visudo -c`, and builds `legion` at the path that rule names

- `pane_user_box_become_the_daemon_user SCRIPT NAME=VALUE…`

  gives the evidence directory to the daemon user, ends the provisioning check, and `exec`s SCRIPT again as that user with `LEGION_E2E_PG_DSN` and the names given

- `pane_user_box_daemon LABEL SLUG EVIDENCE SETTING…`

  starts the daemon user's half: lays out the run, writes the daemon's own keys (`~/.pgpass`, `~/.postgresql/postgresql.key`, the daemon NATS seed) mode `0600` under the run's `HOME`, builds nothing (taking the binary the sudo rule names) and starts `pane_rig_daemon` under the pane user with each SETTING in `legion.yaml`

- `pane_user_box_nothing_left`, `pane_user_box_gone PID START` and `pane_user_box_ancestors_of DIR`

  whether `ps -u <pane user>` lists no process at all, whether one process identified by pid and start time is gone, and DIR's ancestors below `/`
