# audit-check fixtures

This directory holds three sets of fixtures: Cloud Storage API responses, `/proc` captures the reader-resources parsers read, and test2json captures `audit-check.test.sh` reads.

## Cloud Storage API response fixtures

Captured from the public `cloud-samples-data` bucket with the commands under "Capture commands" below.
No credentials were used. These are read-only response-shape fixtures, not evidence that an upload
reached production.

| Body | HTTP status file | Request |
| --- | --- | --- |
| `gcs-object.json` | `gcs-object.status` (`200`) | Existing object metadata |
| `gcs-precondition.json` | `gcs-precondition.status` (`412`) | Existing object metadata with `ifGenerationMatch=0` |
| `gcs-missing.json` | `gcs-missing.status` (`404`) | Missing object metadata |

The JSON bodies are the curl output, copied without changes. They contain no volatile
request identifiers, so no normalization was needed. The object's generation and
2018 timestamps describe the public object and were preserved. Response headers
were captured separately in scratch; they are not fixtures because the adapter
parses no headers from these JSON responses. The `.status` files contain the observed
HTTP status, separate from the response bodies.

`internal/gcstest/gcs_test.go` compares the shared stand's object and error shapes with these captures.
The audit-export adapter (`internal/cipher/auditexport/gcs.go`) classifies errors by `googleapi.Error.Code`, never message text.
The stand also serves `internal/dispatch/files/gcs.go`, whose `isGCSNotFound` reads the message to tell a missing bucket from a missing object.
The conditional GET's 412 establishes the error envelope's shape; it is not an insert-time response capture.

### Capture commands

`AUDIT_CAPTURE_DIR` is a scratch directory made with `mktemp -d` under `$TMPDIR`.
The three commands used for this capture printed `200`, `412` and `404`, in that
order. To retain those statuses as files during a new capture, redirect each
command's stdout to its matching `.status` file.

```sh
curl -sS -D "$AUDIT_CAPTURE_DIR/gcs-object.headers" \
  -o "$AUDIT_CAPTURE_DIR/gcs-object.json" -w '%{http_code}\n' \
  'https://storage.googleapis.com/storage/v1/b/cloud-samples-data/o/storage%2F'
curl -sS -D "$AUDIT_CAPTURE_DIR/gcs-precondition.headers" \
  -o "$AUDIT_CAPTURE_DIR/gcs-precondition.json" -w '%{http_code}\n' \
  'https://storage.googleapis.com/storage/v1/b/cloud-samples-data/o/storage%2F?ifGenerationMatch=0'
curl -sS -D "$AUDIT_CAPTURE_DIR/gcs-missing.headers" \
  -o "$AUDIT_CAPTURE_DIR/gcs-missing.json" -w '%{http_code}\n' \
  'https://storage.googleapis.com/storage/v1/b/cloud-samples-data/o/audit-check-absent-fixture-7123'
```

## Reader-resources `/proc` captures

`resources-proc-status-gvisor.txt` and `resources-clear-refs-gvisor.txt` are real outputs from a gVisor sandbox.
Each `.capture.json` beside them records the command, the time, the exit status and the file's SHA-256, in the shape the reader-resources rig writes its own captures in.
`cmd/cipherd/audit_resources_parser_test.go` checks each hash and parses each file: the status lacks `VmHWM`, `RssAnon` and `RssShmem`, and the refused `clear_refs` write is no reset.

Two facts the records do not show:

- The status capture's `cp` ran inside the capturing harness's own process rather than as a separate program, so the file is that process's status (`Name: omp`), not a `cp` process's.
  The field set is the same as a `cp` process's.

- The `clear_refs` capture holds stderr as well as stdout: the harness kept both, although the recorded `bash -c` command does not redirect stderr.

## test2json captures

`test2json-pass-skip-fail.jsonl` and `test2json-no-match.jsonl` are `go test -json` output of the `audit-fixture` package; `audit-check.test.sh`'s header gives the two commands.
That script reads them to test `audit-check.sh`'s `test_verdict`.
