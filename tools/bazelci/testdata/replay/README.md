# tools/bazelci/testdata/replay

The fixtures of `tools/bazelci/cmd/bazel-replay`: real `ci.yaml` runs of cybermonklabs/legion as GitHub's API answered, saved whole.
The JSON captures are saved without hand edits.
The tests read the graph from `../bazel/query/deps.streamed_jsonproto` and the build events from `../bazel/<shape>/bep.json` (`../README.md` has their commands).

| File | Command | What it holds |
| --- | --- | --- |
| `runs-merge_group.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&created=2026-12-04T14:00:00Z..2026-12-04T15:20:00Z&per_page=5' > runs-merge_group.json` | Two pages (5 and 3 runs), one after the other as `--paginate` prints them: a queue of five merge-group builds started within three seconds, each built on the head of the one ahead (#6948, #6713, #6762, #6967, #6201), two cancelled builds of an earlier queue, and #3729's build. `per_page=5` makes the second page. |
| `runs-pull_request.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&created=2026-12-04T14:00:00Z..2026-12-04T14:03:00Z&per_page=100' > runs-pull_request.json` | Five pull-request runs, three of them cancelled; GitHub gives no `pull_requests` for two. |

The commands ran on 2026-12-05 from this directory, read-only, with the pod's `gh` (an App installation token of cybermonklabs).

## Real S3 request recorder proof

From the repository root, use the release executable supplied by the `bazel-remote` or `bazel-remote-aarch64` CI-tools row:

```sh
BAZEL_REMOTE_BIN=/absolute/path/to/bazel-remote GOFLAGS=-p=1 GOWORK=off \
  go -C tools test -count=1 -v \
  -run '^TestBazelRemoteRecorderMatchesBucketLog$' \
  ./bazelci/cmd/bazel-cache
```

`TestBazelRemoteRecorderMatchesBucketLog` starts the pinned public release, not a source build.
It sends real REAPI `BatchUpdateBlobs`, `FindMissingBlobs` and ByteStream `Read` calls.
The production `s3record.NewProxy` forwards the release's signed S3 requests over verified TLS to the upload harness's `bucketfake`.
The neutral S3 hostname prevents Go's loopback `HTTP_PROXY` bypass.
The test compares every outbound request with the bucket's independent log, including method, key, status and bytes in both directions.
It removes the bucket copy after download, then proves repeated local reads and local `FindMissingBlobs` calls add no record.
The verbose output prints the full matching sequence and the one request-record directory.

Outside CI, an unset `BAZEL_REMOTE_BIN` skips the real protocol case with instructions.
In CI or Bazel, its absence fails.
The Bazel test must include `recorder_test.go`, declare the architecture-selected release executable as data, and set `BAZEL_REMOTE_BIN` to its runfiles path.
Resolve that executable through the existing CI-tools pin mechanism, not another URL or digest pin.
The frozen upload checkout has no Bazel scaffolding, so its parent must add these entries to the final test target.
