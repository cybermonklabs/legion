# agent-tree-stop.sh

- `agent-tree-stop.sh --program NAME --case backlog|control --spec-file FILE --run-dir DIR [--limit SECONDS] [--quiet SECONDS]`

  a person stops the root of a tree of issues, and the agents of every issue below it end (`v-tree-stop` of INFRA-3570, on one tree).
  It runs as `scripts/e2e/agent-tree-stop.runs` lists the runs, on a system that `agent-staging.ts` reads, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issues.
  On staging, `STAGING_RUN_STOP_COMMAND` moves an issue to Backlog as the person, and `STAGING_RUN_BACK_COMMAND` moves it back to Todo; each takes `--issue KEY --expected-sequence N`.

  The run makes four issues from `FILE`, which is `agent-tree-stop-texts/work.md`: a root, its child, the child's child, and one issue outside the tree.
  On each, one implementer writes the time to a file each second in its turn, and has left a job in a session of its own that writes to a second file.
  The project's admission cap must let the four run at once, as the default of 4 does.

  In the case `backlog`, the script moves the root to Backlog.
  No file of the tree may get a line later than the limit, 10 seconds, and no process of its three issues may be left.
  No agent may start on the tree in the minute after that, and at the end of that minute the same two writers of the outside issue must still write.
  The script then moves the root back: an agent of the root must run again, and for 10 minutes (`--quiet`) none may start on the child or the grandchild.
  Last, it moves the child to Backlog and back: an agent of the child must run again, and none may start on the grandchild for a minute.

  In the case `control`, the script makes the grandchild outside the tree and judges it as one below the child, so the stop cannot reach it.
  The case holds only when the check names that grandchild for both files, for its processes and for its agents, and names no other issue.

  It answers UNKNOWN, with exit 2, when an issue does not get its two writers, when a file does not grow before the stop, when it cannot list the processes or read the agents, or when Dispatch does not move an issue.
  The evidence is in `DIR/stop`, and `record.json` there is what the script judged.
  `--self-test` gives the judge the record of a good run and one record for each fault that it must name.
  Each run starts with the same check.

  Not in this script: a descendant in another project, a team outside the tree that holds tasks inside it, a start, wake or retry that is held at its last check while the person moves the root, the label's removal, the cancellation of a child and the removal of a task.
