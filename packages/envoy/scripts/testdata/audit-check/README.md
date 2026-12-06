# Cloud Storage API response fixtures

Captured from the public `cloud-samples-data` bucket on 2026-12-06, starting at
17:01:29 UTC. No credentials were used. These are read-only response-shape fixtures,
not evidence that an upload reached production.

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

`internal/gcstest/gcs_test.go` compares the shared stand's object and error shapes
with these captures. Production error classification uses `googleapi.Error.Code`,
never message text. The conditional GET's 412 establishes the error envelope's
shape; it is not an insert-time response capture.

## Capture commands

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
