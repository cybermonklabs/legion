# Runs of the whole key fill (INFRA-10514, tester, not for merge)

The test is packages/envoy/cmd/dispatch/twobuild_tester_fill_test.go, with the targets tester_fill_{pace,full,rollback,rollout,drop}_test.
Start one with tester-runs/on.sh <name> <pace|full|rollback> <pushed commit>; change the paths at its top first.

| Commit | Base |
|---|---|
| a00b60623f13e01a799a57c0c3284a52cd989083 | c1d2d269b0fa (the merge of release 1) |
| 4afdfc57c565dcae79d03b793de1cd0b6edde484 | 7619cffb (102.7.0) |
| c85e7b2604967363dc10b7c0067760b9cd4417f1, 38edede88b6d8266d38617325cefbd188c75eba7, 364a74c4d0ab89b74e7f54eec0535de6ea259b4e | 675c7b75 (103.0.0) |
| 12b64e33141a1a00fb4badf447bb61d089d3b003 (drop.sh) | 1cab19a2d3df (#22929, a draft), beside ec4ef1a3907c (#22250) |

The two stopped runs of 03:33Z: 20270102T033303Z-5064b81eefa2-41b6 and 20270102T033303Z-5064b81eefa2-a17e.

onto.sh puts the test of this branch on another release and pushes it. The scratch branches of the runs are deleted.
Result: dispatch://INFRA-10514/comment/6a7f1f11-ab49-4c58-a00f-2ded0ea5ee60. Logs: tester-fill-runs.tar.gz on the issue.

second_reading.py and second_reading.sql: the reading of production before and during the release with the deletion (#22929). In an eval cell, run the file, then `await second()`.
It needs ready.sh beside it, which prints /healthz and runs the SQL with the read-only command for Dispatch's database in agent-infra's legion/references/reads.md.
