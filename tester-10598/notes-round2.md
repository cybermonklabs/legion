Round 2: head to come 1e7de6a033b39df510d04230448cfa7ed1eaa784 (scratch-infra-10598-round1). Bar: spec version 8, checks version 5. Its command equals a6bf9be19770 and fe98395d; its tree equals the one under the trial main 205b1c3b6c6f.
- my sets at a6bf9be19770 (the command is equal at fe98395d): runs/zz-round1.*, runs/zz-round1-wait.*
- the real cut on main b317e90be3: runs/real3.* ; then beside.sh <artifacts> 205b1c3b6c6f, and run all 69 targets of the check (list: bazel query 'tests(//packages/envoy/internal/dispatch/store:all)' less store_calibration_test, testsOfACut less coldmigration_test, and the three)
- 33 breaks: runs/mut-a|b|c.*
- running at the head: runs/bytes2.*, runs/old2.*; then labels2.shards, labels2.store, labels2.rest beside the new baseline
- 33 breaks at fe98395d: 30 seen. M28 no finding (pgmigrate/set.go:215). M29, M30: names.patch adds two rows to rights_test.go (a sequence and a type of one name); green at the head, each break red in its own row only (runs/names-M29.txt, names-M30.txt). A function and a table of one name do NOT show it, since a function carries its "()".
