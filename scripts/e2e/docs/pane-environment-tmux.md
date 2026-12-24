# pane-environment-tmux.sh

- `pane-environment-tmux.sh`

  a pane of the tmux runtime inherits the operator's own environment, changed only where Legion needs it:
  the daemon is started inside an outer tmux server of the run's own, so it holds a `TMUX` as an operator's daemon does, and its environment carries the run's database URL, its `PGPASSWORD`, an errand service's token and that service's home beside the operator's `XDG_CONFIG_HOME`;
  the one pane it opens, and the stub Oh My Pi under it, each hold that `ERRANDS_HOME` and that `XDG_CONFIG_HOME` unchanged, the `pane_env` `PATH` and not the daemon's own, and a `TMUX` naming the daemon's private server and not the outer one, and neither holds the database URL, the password or the token;
  each condition is printed as it was read

`bazel test //scripts:pane_environment_tmux_test` runs it whole on inputs its target declares ([`lib/proofs.bzl`](./lib/proofs.md#libproofsbzl)): Bazel's `legion` and `legiond`, the pinned `nats-server`, `jq`, `psql` and `tmux`, and a PostgreSQL server of the target's own, so the run builds nothing and reaches no network.
There, Python 3 and curl are the runner's.

Run by hand, the host tools are Go, Python 3, jq, tmux, psql, curl and git, and jj in a jj checkout, whose revision [`lib/built-from.sh`](./lib/built-from.md#libbuilt-fromsh) reads with jj.
The run's `legion.yaml` names no project, so the daemon's boot resolves no git, jj or gh of the host's.
The rig uses jq through `scripts/daemon-contract.sh` and Python for its own JSON reads.
Environment reads use `process-tree.sh`'s `env_of`, `env_has` and `environ_laid_out`: an unreadable or empty environment fails the proof, and an empty-valued variable still counts as present.
