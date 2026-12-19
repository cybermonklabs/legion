task5a working notes (scratch; not the report)

Chain: C1 hook -> C2 parts -> C3 node-visibility -> C4 scratch revert (controls, not integrated)
Push bookmark legion/INFRA-7290.wip-task5a at C4 so C1..C4 are all fetchable.

Job A (C1): api+refs route/hook tests by name.
Job B (C3): TestTheSweepRecordsItsLength TestSweep + hook tests at head.
Job C (C4): fail-before of the four new tests.
Job D (C3): nv-case.sh (node-visibility + 2 controls).

C4 reverts:
- refs HoldBacklinkIssues replaces the set; ReleaseBacklinkIssues(keys...) frees every key.
- SweepBacklinksOnce uses BacklinkSweepPeriod and time.Now().
- backlinkCountOwedSQL keeps the issue_backlink_owes_issue clause alone.
- sweep end line drops parts.
