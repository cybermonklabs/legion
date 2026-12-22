# lib/pane-user-box.sh

The throwaway container provisioning and the start of the daemon user's run shared by [`pane-user-sudo.sh`](../pane-user-sudo.md#pane-user-sudosh) and [`pane-user-hostile.sh`](../pane-user-hostile.md#pane-user-hostilesh).

```sh
. "$root/scripts/e2e/lib/pane-user-box.sh"     # sourced after lib/pane-rig.sh, never run
```

- `pane_user_box_provision SLUG EVIDENCE`

  sets the proof label and enables bounded failure-log printing before provisioning starts, so apt, checkout or build failures remain readable after a `--rm` container exits.
  It makes a disposable git checkout of the source HEAD and its current tracked and non-ignored untracked working files, retaining modifications and deletions but copying no host git/jj configuration, hooks or private metadata.
  The original checkout can be mounted read-only; no original file mode, ownership or VCS state is changed.
  Both the binary build and Go rows use that disposable checkout, and `built-from.sh` still checks its revision and modified stamp.
  It installs tmux, sudo, PostgreSQL, Python, jq for `scripts/daemon-contract.sh`, Debian's gh and the pinned jj, fetched from the `mirror_from` tarball of `.github/ci-tools.yaml`'s `jj` row and held to that row's `digest`, starts a cluster whose `pg_hba` asks the daemon's role for a password, makes the daemon user, the pane user and its group, installs the two plugin manifests the boot gate reads into the pane user's own Oh My Pi profile and gives it to that user, writes the sudo rule under `/etc/sudoers.d` and checks it with `visudo -c`, and builds `legion` at the path that rule names.
  It reads that row itself rather than source `.github/scripts/ci-tools.sh`, whose fetch function is named at run time and which the source scan of `lib/start-settings.test.ts` cannot read.
  The disposable checkout belongs to the daemon user and is made readable for the pane user; git's `safe.directory` is set before root builds in that other user's checkout

- `pane_user_box_become_the_daemon_user SCRIPT NAME=VALUE…`

  gives the evidence directory to the daemon user, ends the provisioning check, and `exec`s the disposable checkout's copy of SCRIPT as that user with `LEGION_E2E_PG_DSN` and the names given

- `pane_user_box_daemon LABEL SLUG EVIDENCE SETTING…`

  starts the daemon user's half: lays out the run, writes the daemon's own keys (`~/.pgpass`, `~/.postgresql/postgresql.key`, the daemon NATS seed) mode `0600` under the run's `HOME`, builds nothing (taking the binary the sudo rule names) and starts `pane_rig_daemon` under the pane user with each SETTING in `legion.yaml`

- `pane_user_box_nothing_left`, `pane_user_box_gone PID START` and `pane_user_box_ancestors_of DIR`

  whether `ps -u <pane user>` lists no process at all, whether one process identified by pid and start time is gone, and DIR's ancestors below `/`

The disposable checkout and the default evidence directory are made under the container's own `/tmp`.
Mount the source read-only and no host credential directory:

```sh
docker run --rm -v "$PWD:/legion:ro" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-sudo.sh
docker run --rm -v "$PWD:/legion:ro" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-hostile.sh
```
