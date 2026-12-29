# Run or carry at c7016f11 (cybermonklabs/legion#15475)

Diff 63f960f3..c7016f11, whole, in try/F.diff: one file, packages/envoy/infra/core/layout_containment_live_test.go, two lines: the test's connection takes testnats.SeedOnly(r.seed), and its import.

| Check | Part | Run or carry | Reason |
|---|---|---|---|
| c-stream | all: the ten named cases with -race, controls s1 to s3, legacycap on nats-server 2.10.29 and s3 there, the drive of real listeners | carry from 63f960f3 (result 987895c0) | the changed file is a test of infra/core; no package under packages/envoy/internal, cmd or natsgrant differs, and none of the runs compiles infra/core |
| c-import | the import rule on the whole tree | run | it reads every Go file, the changed one too |
| c-import | three planted imports | carry from 63f960f3 (result 9d36aa6e) | the rule's code is the same, and each control plants a file of its own that the rule must name |
