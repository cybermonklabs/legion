# Merged-head CI

Run `CHECK_STATES_E2E_CASES=merged-head-ci bash scripts/e2e/check-states.sh`.

Dispatch keeps the CI runs of each merged pull request's final head in its table `ci_merged_head_runs`, from the listener's CI record of that head, through the real Envoy listener's GitHub webhook route and the real `envoy-dispatch`'s delivery intake (case group `merged-head-ci`).
The driver is `packages/daemon/internal/daemon/check_states_live_merged_head_test.go`.

The case `merged-head-ci` files no issue and drives two pull requests of its own on `acme/widgets`; each row reads Dispatch's `ci_merged_head_runs` with `psql` from Dispatch's own database, so the run needs `psql` on `PATH`:

| case | row | driven by | read back as |
| :--- | :--- | :--- | :--- |
| `merged-head-ci` | `merge-keeps` | #a opened at H, a commit of 64 hexadecimal digits as a SHA-256 repository names one; `acme-unit`'s terminal success under `acme/widgets` and `acme-lint`'s terminal failure under `Acme/Widgets`; the listener settles #a; then #a's `closed` delivery with `merged` true | the record holds both runs under two keys (`record-held`); no row while #a is open (`open-keeps-nothing`); #a stored merged at H and one row per run name (`rows-written`), each the record's run under both keys folded, `source` merge (`rows-equal-record`) |
| | `redelivery` | the same `closed` delivery under its own id, then the same body under a new id | Dispatch claims the new id (`redelivery-reached-dispatch`); no row changes, `written_at` included (`no-row-changed`) |
| | `unmerged-close` | #b opened at H2 with `acme-unit`'s terminal success; #b's `closed` delivery with `merged` false | #b stored closed (`close-stored`); no row at H2 (`unmerged-keeps-nothing`) |
| | `rerun-after-merge` | `acme-unit` rerun at H after the merge: in progress, then its terminal success | no row moves before a settlement (`no-move-without-settlement`); after the listener's settlement `acme-unit`'s row is the rerun, `source` settlement, and `acme-lint`'s row is unchanged (`row-moves-to-rerun`) |
| | `rerun-as-github-sends` | `acme-lint`, failed at the merge, rerun at H after the merge and passing, its terminal `check_run` delivery as GitHub sends one for a merged pull request's head: `pull_requests` empty (GitHub lists open pull requests only), `check_suite.head_branch` #a's branch | the listener writes the run onto the record it holds of H and settles #a again, naming H; `acme-lint`'s row is the rerun's success, `source` settlement, `pull_request` #a (`row-moves-to-rerun`) |
| | `unheld-commit` | the same delivery at H3, a commit no pull request of the run heads, `check_suite.head_branch` `merged-head/c` | the CI record's bucket holds no key at H3 (`no-record-at-the-commit`), and no settlement names H3 (`no-settlement`) |
| | `restart` | Dispatch stopped and started again | every row as before (`rows-survive-restart`) |
| | `record-expired` | the record of #a at H leaves the bucket at its age limit | every row as before (`rows-outlive-record`) |
