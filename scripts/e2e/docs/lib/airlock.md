# lib/airlock.sh

The daemon's Airlock proxy run and the guard on its grant.
[`lib/tmux-deployment.sh`](./tmux-deployment.md#libtmux-deploymentsh)'s `start_daemon` runs the daemon inside `airlock_daemon_run` on the proxy route.
`bun test scripts/e2e/lib/airlock.test.ts` checks each function, and the proxy route's App block that [`lib/github-apps.sh`](./github-apps.md#libgithub-appssh) writes (`write_github_apps --proxy`).

```sh
. "$root/scripts/e2e/lib/airlock.sh"     # sourced, never run
airlock_daemon_run "<why the daemon runs as the implement App on $repo>"
daemon=("${airlock_run[@]}" env "${dispatch_broker_daemon_env[@]}" "$kit/legion" start --config "$work/legion.yaml")
```

The caller sets `repo`, `work`, `evidence`, `airlock_bundle`, `daemon_pid` and `ptoken`, defines `note` and `fail`, and sources [`lib/github-apps.sh`](./github-apps.md#libgithub-appssh) for `app_proxy_write_profile`, [`lib/process-tree.sh`](./process-tree.md#libprocess-treesh) for `stop_pid` and `jq`.

Each item below names a function, then what it does.

- `airlock_ttl`

  prints the `--ttl` an airlock run asks for: just under six hours, one of eight lifetimes from 21592 to 21599 seconds by the hour it starts in (hours since the epoch, modulo 8);
  the broker hands a run the session's live grant of the same profile, target and lifetime, with that grant's own end, so the grant a run holds was made that hour, with at least 4 h 59 min left

- `airlock_daemon_run REASON`

  sets `airlock_run` to the prefix that runs a daemon command inside one `agent-secrets GITHUB_WRITE --target <repo>` run, whose proxy every GitHub call of the daemon's and its panes' goes through, with `REASON` as the grant's reason;
  inside that run an `sh` copies the run's certificate bundle (`GIT_SSL_CAINFO`) to `airlock_bundle`, which the panes take as their `GIT_SSL_CAINFO`, writes the run's grant id to `$work/airlock-grant`, from the directory agent-secrets names the bundle for (`<grant id>.<hash>`), and execs the command, so the daemon keeps the process ID the run started with;
  a run that gives no `GIT_SSL_CAINFO` ends with exit 1, naming it

- `airlock_grant_end`

  prints the end of the grant `$work/airlock-grant` names, in seconds since the epoch, from the session's live grants (`agent-secrets self --json`), or fails naming why

- `airlock_guard END`

  ends the daemon and its tmux server five minutes before `END`, or at the first airlock refusal in the daemon's log, whichever comes first, and writes why to `$evidence/pane-endpoint-violation.txt`, which [`lib/rig.sh`](./rig.md#librigsh)'s `until_true` reads to end the run's next wait, naming why;
  a refusal is a proxy answer `airlock: <reason> (answer <id>)`, the only form the proxy gives a refusal of a call (`PLACEHOLDER_NOT_SWAPPED`, `GRANT_NOT_LIVE` and the others), the words `placeholder after the swap`, or a refused `CONNECT` as Go's HTTP client reports it (`Proxy Authentication Required`) or as curl, and so `git`, reports it (`CONNECT tunnel failed, response 407`);
  an `airlock:` answer with no answer id, such as a grant read that asks the caller to make the call again, is no refusal and does not end the daemon;
  a refusal that only a pane meets is not in that log

- `guard_airlock_grant`

  ends the guard of an earlier daemon (`retire_airlock_guard`), reads the end of the daemon's grant (`airlock_grant_end`), keeps in `airlock_end` the earliest end of every grant it has read, since a pane that a new daemon adopts keeps the settings it started with, and starts `airlock_guard` on that end in a process group of its own, as `guard_pid`;
  a grant end it cannot read fails the run, naming why

- `retire_airlock_guard`

  ends the process group of `guard_pid` and waits for it, so a deliberate stop of the daemon is not read as the guard's;
  with no guard it does nothing
