# pane-user-sudo.sh

- `pane-user-sudo.sh`

  a deployment whose panes run as a Unix user of their own keeps the daemon's keys from its agents (dispatch://INFRA-3930 R4):
  as root in a throwaway container it makes the daemon user, the pane user and its group, the sudo rule `visudo -c` accepts, a PostgreSQL cluster that asks the daemon's role for a password, and the daemon's keys as an operator writes them;
  then, as the daemon user, a daemon under `runtime.tmux.pane_user` with a tree's root claim and two worker claims:
  each stub runs as the pane user with that user's `HOME`, `USER` and `LOGNAME`, every read of a key of the daemon's and of `/proc/<daemon pid>/environ` is refused Permission denied, every file its own launch gave it is read, its shim's hello reached the worker stream socket, `legion claims stop` of the first ends it through the daemon's shutdown frame and of the second through `kill-pane` after the stop grace, and once the tree is closed `ps -u <pane user>` lists nothing;
  last, the six Go rows that need a real second user and a real sudo, each of which must print `--- PASS`: `TestRealTmuxAPaneUnderThePaneUser`, `TestRealBootProbeThroughTheSudoRule`, `TestTheRealSwitchRoundTripsEachOpWithTheHost`, `TestTheRealSwitchEndsAHelperThatWillNotStop`, `TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails`, where the end of a helper that stopped fails too and the daemon still continues, kills and reaps the sudo it started for that helper, and `TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline`, where the helper waits for the lock of a shared clone that another process holds only until the act's deadline.
  Throwaway container only
