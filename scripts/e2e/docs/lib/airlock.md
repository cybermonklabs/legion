# lib/airlock.sh

The daemon's Airlock proxy run, which [`lib/tmux-deployment.sh`](./tmux-deployment.md#libtmux-deploymentsh)'s `start_daemon` uses on the proxy route.

```sh
. "$root/scripts/e2e/lib/airlock.sh"     # sourced, never run
airlock_daemon_run "<why the daemon runs as the implement App on $repo>"
daemon=("${airlock_run[@]}" env "${dispatch_broker_daemon_env[@]}" "$kit/legion" start --config "$work/legion.yaml")
```

The caller sets `repo`, `work` and `airlock_bundle`, and sources [`lib/github-apps.sh`](./github-apps.md#libgithub-appssh) for `app_proxy_write_profile`.

Each item below names a function, then what it does.

- `airlock_ttl`

  prints the `--ttl` an airlock run asks for: just under six hours, one of eight lifetimes from 21592 to 21599 seconds by the hour it starts in (hours since the epoch, modulo 8);
  the broker hands a run the session's live grant of the same profile, target and lifetime, with that grant's own end, so the grant a run holds was made that hour, with at least 4 h 59 min left

- `airlock_daemon_run REASON`

  sets `airlock_run` to the prefix that runs a daemon command inside one `agent-secrets GITHUB_WRITE --target <repo>` run, whose proxy every GitHub call of the daemon's and its panes' goes through, with `REASON` as the grant's reason;
  inside that run an `sh` copies the run's certificate bundle (`GIT_SSL_CAINFO`) to `airlock_bundle`, which the panes take as their `GIT_SSL_CAINFO`, writes the run's grant id to `$work/airlock-grant`, from the directory agent-secrets names the bundle for (`<grant id>.<hash>`), and execs the command, so the daemon keeps the process ID the run started with;
  a run that gives no `GIT_SSL_CAINFO` ends with exit 1, naming it
