# pane-environment-tmux.sh

- `pane-environment-tmux.sh`

  a pane of the tmux runtime inherits the operator's own environment, changed only where Legion needs it (dispatch://INFRA-3930 R1):
  the daemon is started inside an outer tmux server of the run's own, so it holds a `TMUX` as an operator's daemon does, and its environment carries the run's database URL, its `PGPASSWORD`, an errand service's token and that service's home beside the operator's `XDG_CONFIG_HOME`;
  the one pane it opens, and the stub Oh My Pi under it, each hold that `ERRANDS_HOME` and that `XDG_CONFIG_HOME` unchanged, the `pane_env` `PATH` and not the daemon's own, and a `TMUX` naming the daemon's private server and not the outer one, and neither holds the database URL, the password or the token;
  each condition is printed as it was read
