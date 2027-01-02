# INFRA-10507, small-rows: the tester's drivers

These files are the tester's own. They are no part of pull request 20148.

- `one.sh <commit> legion-envoy-v102.5.0 all legion-envoy-v102.0.0` runs every case of the check `c-values-kept` in one cluster job. Set `DIRECT=1`, `TAGS='legion-envoy-v102.0.0 legion-envoy-v102.3.0'` and `BASE=<full commit of main that the head merged>`.
- `store.sh <commit>` runs the 30 parts of `store_test`.
- In the log, each `control-*` set must exit 1 and every other `RUN-SET` must exit 0. Read the log, not the job's exit code. The whole log is at `gs://theorem-build-io/out/legion/<run id>/pod.log`.
- The scripts expect this directory at `$TMPDIR/test10507-small-rows`.

Runs:

- `257df68dca`: run `20270102T042649Z-257df68dcae6-b04d`, job `legion-rt-fm8hq`. Beside v91.0.0 and v102.3.0. Its `migrate-untriggered` sets exit 1 because the test left 8 rows in the queue before it dropped the triggers. The test is repaired.
- `0bc8fdd540`: run `20270102T045022Z-0bc8fdd54051-30d8`, job `legion-rt-sxx8z`, beside v102.0.0 and v102.3.0. Tokens pass and the control fails as it must. The `kept` sets exit 1 on one line only: the test asked `artifacts` for a column `deleted_at` that the table never had. The test is repaired.
- `4407fe542f`: everything passes and every control fails as it must. All cases: run `20270102T050720Z-4407fe542fb3-d035` (its `kept` sets hold the old query and do not count). `kept` with the repaired test: run `20270102T053448Z-4407fe542fb3-e64a`. `store_test`: run `20270102T052411Z-4407fe542fb3-f68b`, 51 of 52 pass, `store_delivery_columns_test` ran out of its 60 s on a busy machine.
- `cae0c65691`: early signals only, since that head cannot land. All cases: run `20270102T060827Z-cae0c656911d-003b`. Sets that start an older build again exit 1 for the log line of `ci_merged_head_runs` alone; `zz_kept_test.go` now excuses that one line. `store_test`: run `20270102T061240Z-cae0c656911d-1f9e`, all 52 tests pass.

- `c5aef53665`, the head that holds #11493 (main side `be922da588`). These two runs are the ones to record. All cases: run `20270102T064634Z-c5aef536659d-ccfa`, job `legion-rt-z28ff`. `store_test`: run `20270102T065312Z-c5aef536659d-f495`, job `legion-rt-hjcsg`.

Still to do after them: read each set, give a fresh reader the evidence, record `c-values-kept` once at the head, and hand off.
