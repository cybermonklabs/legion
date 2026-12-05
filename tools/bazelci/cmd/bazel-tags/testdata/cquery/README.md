# The cquery fixtures of bazel-tags' tests

Each file is the standard output of one `bazel cquery` that bazel-tags runs, captured with Bazel 8.9.0 from the root of the checkout at the commit that added this directory.
Every command takes the output flags `--output=jsonproto --transitions=lite --proto:output_rule_attrs=srcs --noproto:locations` (`cqueryFlags` in `cquery.go`); the commands below write them as `$OUT`.

- `runnerlog-top.json`: `bazel cquery --config=ci $OUT 'tests("//packages/envoy/internal/runnerlog:runnerlog_test")'`
- `runnerlog-closure.json`: `bazel cquery --config=ci $OUT 'kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))'`
- `runnerlog-race-e2e-top.json`: `bazel cquery --config=ci --config=race --config=e2e $OUT 'tests("//packages/envoy/internal/runnerlog:runnerlog_test")'`
- `runnerlog-race-e2e-closure.json`: `bazel cquery --config=ci --config=race --config=e2e $OUT 'kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))'`
- `vet-top.json`: `bazel cquery --config=ci $OUT 'tests("//packages/envoy:go_vet_darwin")'`

The closure of `//packages/envoy:go_vet_darwin` is the 354 filegroups of its tree and no Go rule (3 MB of output), so the tests answer its closure query with `vet-top.json`, the rule the walk starts from.

To capture one again, run its command and replace the file; a change to Bazel's output that the tests no longer read fails them.
