# Run or carry at 80176d9f (cybermonklabs/legion#15475, first part of #12926, one commit on main)

| check | part | run or carry | why |
|---|---|---|---|
| c-stream | the 10 named tests of internal/bus | run | first head of this pull request |
| c-stream | the 2 rows on nats-server 2.10.29, through their label | run, passed | the same |
| c-stream | the three controls, in process, and the third on 2.10.29 | run | bus/stream.go gained comments and constants since they last ran |
| c-stream | real listeners 9, 10, 9, 10 beside main's Dispatch | run | the listener built from this head; main's programs are 8705a3ad's |
| c-import | the rule on the unedited checkout, through its label | run, passed | the same |
| c-import | its three planted imports, each refused at 2fd67368 | carry | internal/textcheck/orbit_imports_test.go is the same file; since then container_runtime_test.go (two constants) and its line in BUILD.bazel went |
| c-burst, c-order | none | not this pull request's | the outbox is not in it; Verification v51 names legion/INFRA-9586 alone for them |
