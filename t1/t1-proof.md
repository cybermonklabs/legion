**Proven by:** this draft contains release 1's product code from abbb4dc7d8b. The current head is 8376393986d8337fd6d5d38c5a5bd18be581bbf0. Tests at that head are still running. The results below distinguish that tree from earlier trials. Commands run in `packages/envoy`.

- At the current tree, all four vet tag sets pass over `./internal/dispatch/... ./cmd/dispatch/...`: `testhooks`, `e2e,testhooks`, `bazel,testhooks`, and `multiprocess,testhooks`. The 104 selected Go files are clean under `gofmt -l`. Earlier focused checks also passed: `go vet -tags multiprocess,testhooks ./cmd/dispatch` and `go vet -tags testhooks ./internal/dispatch/api/apitest/... ./internal/dispatch/api/tests/delivery ./internal/dispatch/api/tests/rest ./internal/dispatch/api/tests/conversations` pass.
- The current tree restores `CarriedMessage` and `SeedKeptAttempt` to release 1's versions. This preserves the real message rows required by tests of the older sender and an older build's delete. The two tests that exposed the incompatible seed changes now pass: 2 tests, 42 subtests. The full delivery package also passes: 403 tests, 1,061 subtests.
- At the first head, d5b9577f3eb, all six Bazel targets passed: `//packages/dispatch:preview_links_seed_test`, `//packages/dispatch:e2e_full_shard_1067`, `//packages/envoy/cmd/dispatch:dispatch_multiprocess_test`, `//packages/envoy/cmd/dispatch:dispatch_bm25_indexes_test`, and the two `//packages/envoy/internal/dispatch/outbox:outbox_publish_order*_test` model targets. They run again at the current head.
- At the current head, all 303 selected non-API tests pass, with 996 subtests. Both benchmarks pass there too. The API and tagged-target reruns are still pending.
- Earlier trials passed 57 tests in `asof`, 439 in `refs`, 116 in `graphcensus`, 773 in `outbox`, 493 in `api/tests/asks`, 409 in `api/tests/documents`, 293 in `api/tests/graph`, 145 in `api/tests/inbox`, and 493 in `api/tests/requests`. The nine smaller packages passed 606 tests. These counts include tests outside the selected files and do not establish a green run at the current head.
- The two changed benchmarks ran once on release 1: `BenchmarkBind` and `BenchmarkTheRulesReRead`, the latter with 20,000 events and 20 posts.
- Gazelle ran successfully and produced only the committed line in `refs/BUILD.bazel`.
- `git merge-tree` of the current head and #22191 at b78a558e4a0 has no conflict. The merged tree equals #22191 with the same repair to `textversions/reread_bench_test.go`.

**Red in earlier runs:**

- `TestAProcessCountsCatalogueDeferredFunctionsAndKeepsBothFactsInEvidence` also fails at the plain base: "the child summary did not count the catalogue-deferred function" and "the process wrote [], want one process.json in a directory of its own".
- `TestALimitedMemberWritesToAnAgentOfTheirProjectAndReadsItsAnswer` also fails at the plain base in both its message and comment cases. Its file stays in #22191.
- The two outbox model tests fail outside Bazel when `quint` is absent. Both pass in their Bazel targets.
- `TestReleaseOneSendsNoStatementThatNamesAMessageTable` also fails at the plain base because the ordinary test server does not preload `pg_stat_statements`. Its dedicated Bazel target is still to run.
- `TestEachCodeKeepsItsRenderedBytes` also fails at the plain base because three milestone code-rendering fixtures are absent.
- The unchanged issuetree chain test missed its 200 ms bound by 5 ms under load and passed in the plain-base run.
- `TestUnreadableRowsLive` also fails at the plain base: "store the target of the thread between two people: 0 rows changed, want 1". Its file stays in #22191.

**Not proven yet:** the remaining tests at the current head, including the `plain` and `roundtrips` callers of the shared dismissed-thread seed. The source audit of selected helpers found no further dependency on an older server or an older build's delete. It does not replace those test runs.
