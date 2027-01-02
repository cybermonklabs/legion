# v-restored-turn notes

- All three controls run on the single restored-turn subtest ("the reconnected shim replays the end of a turn a restart left open") in packages/daemon/internal/supervise/stale_contract_test.go. That subtest restarts a daemon with an open turn, restores the working claim, holds the stale-plugin relaunch through the turn, and relaunches once the turn ends with a task owed behind it. The three controls each fail at their own assertion in that one scenario.
- The subtest was extended in two ways. After the daemon's contract is raised it asserts the restored claim still carries a Legion-plugin contract below the daemon's (the role genuinely uses the plugin, not a converted session). At the turn's end it captures the relaunch call and asserts it resumed the claim's own session file, so the scenario reports the actual relaunch execution rather than state alone.
- Control 1 (1.patch, machine.go): the restart gives a working claim the earlier question precondition instead of the restored open turn, so the restored-claim assertion fails.
- Control 2 (2.patch, plugin.go refreshPlugin): the StateWorking hold is removed, so the open turn holds no relaunch; the held-relaunch assertion fails.
- Control 3 (3.patch, table.go afterTurn): the held relaunch is dropped when the turn ends with a task owed behind it, so the relaunch-after-turn-end state assertion fails.
- Each fault has its own patch and its own failing assertion line on this subtest; no patch serves two fault numbers. Each patch's Expect matches that subtest's own failure and not the clean run.
