# The cquery fixtures of bazel-tags' tests

Each JSON file is a `bazel cquery` result captured with Bazel 8.9.0 from the commit that added this directory.
The captures used `--output=jsonproto --transitions=lite --proto:output_rule_attrs=srcs --noproto:locations`, abbreviated as `$OUT` below.
The live command also requests `tags`, `args`, `host_go`, `embed`, `env` and `env_inherit` to exclude wildcard-only manual targets, follow embedded `go_source` rules and read configured host-Go metadata.
The tests add those attributes and configured edges to a captured rule without changing its captured native sources.

- `runnerlog-top.json`: `bazel cquery --config=ci $OUT 'tests("//packages/envoy/internal/runnerlog:runnerlog_test")'`
- `runnerlog-closure.json`: `bazel cquery --config=ci $OUT 'kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))'`
- `runnerlog-race-e2e-top.json`: `bazel cquery --config=ci --config=race --config=e2e $OUT 'tests("//packages/envoy/internal/runnerlog:runnerlog_test")'`
- `runnerlog-race-e2e-closure.json`: `bazel cquery --config=ci --config=race --config=e2e $OUT 'kind("rule", filter("^//", deps(tests("//packages/envoy/internal/runnerlog:runnerlog_test"))))'`
- `vet-top.json`: `bazel cquery --config=ci $OUT 'tests("//packages/envoy:go_vet_darwin")'`

The closure of `//packages/envoy:go_vet_darwin` is the 354 filegroups of its tree and no Go rule (3 MB of output), so the tests answer its closure query with `vet-top.json`, the rule the walk starts from.

The CLI test runs the command against a temporary repository.
Its Bazel child serves these captures, while `go work`, `go list` and all default configuration reads run normally.
Set `BAZEL_TAGS_CLI` to an absolute command path to exercise a separately built binary.
Without that variable, the test calls the same `main` entry point in a copy of its test binary.

To capture one again, run its command and replace the file; a change to Bazel's output that the tests no longer read fails them.
