# INFRA-10507, small-rows: the tester's drivers

These files are the tester's own. They are no part of pull request 20148.

- `one.sh <commit> legion-envoy-v102.5.0 all legion-envoy-v102.0.0` runs every case of the check `c-values-kept` in one cluster job. Set `DIRECT=1`, `TAGS='legion-envoy-v102.0.0 legion-envoy-v102.3.0'` and `BASE=<full commit of main that the head merged>`.
- `store.sh <commit>` runs the 30 parts of `store_test`.
- In the log, each `control-*` set must exit 1 and every other `RUN-SET` must exit 0. Read the log, not the job's exit code. The whole log is at `gs://theorem-build-io/out/legion/<run id>/pod.log`.
- The scripts expect this directory at `$TMPDIR/test10507-small-rows`.

Runs:

- `257df68dca`: run `20270102T042649Z-257df68dcae6-b04d`, job `legion-rt-fm8hq`. Beside v91.0.0 and v102.3.0. Its `migrate-untriggered` sets exit 1 because the test left 8 rows in the queue before it dropped the triggers. The test is repaired.
- `0bc8fdd540`: run `20270102T045022Z-0bc8fdd54051-30d8`, job `legion-rt-sxx8z`, beside v102.0.0 and v102.3.0. Tokens pass and the control fails as it must. The `kept` sets exit 1 on one line only: the test asked `artifacts` for a column `deleted_at` that the table never had. The test is repaired.
- `4407fe542f`, all cases: run `20270102T050720Z-4407fe542fb3-d035`, job `legion-rt-qlx9d`. It holds the old query, so its `kept` sets exit 1 at that line. Every other set of it counts.
- `4407fe542f`, `kept` again with the repaired test (`ONLY_KEPT=1`, mode `kept`), and `store_test`: both were queued at 05:30Z on 2027-01-02. Find their ids with `gcloud storage ls gs://theorem-build-io/out/legion/ | grep 4407fe542fb3`.
