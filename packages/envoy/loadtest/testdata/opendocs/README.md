# Fixtures of the open-documents commands

Each file here but `logging-forms-ws-doc.json` was captured on 2026-12-02 from the system it stands for, then scrubbed.
The credential and private-name protection tests in `opendocs_*_test.go`, and its tests of the open-documents readers' two forms, read them.
The Dispatch lines the captured files hold are in the slog text form Dispatch wrote then, `textPayload` in Cloud Logging, so the commands below name `textPayload`, as they ran.
A build of today writes each line as one JSON object, `jsonPayload` in Cloud Logging (`docs/site/src/content/docs/dispatch/server/access-log.md`, "Log lines"), and the open-documents readers take both forms, with the filter term `(textPayload:"route=/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`.

## How each file was captured

Each command ran on a Legion issue pod as the pod's own Google identity, inside a `bash` of its own, with the metadata server's token on fd 3, so that no process's arguments held the token.
`<project>` is the production project of Dispatch.
Each command is the body of this frame:

```sh
bash <<'CAPTURE'
set -o pipefail
tok=$(curl -s -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
<the command>
CAPTURE
```

- `logging-prod-ws-doc-paged.json`: `entries:list` pages of production's document-socket lines in the two minutes of the peak of 2026-11-30, with `pageSize: 20`:

  ```sh
  f='resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"route=/ws/doc/{room}" AND timestamp>="2026-11-30T23:13:00Z" AND timestamp<"2026-11-30T23:15:00Z"'
  jq -n --arg f "$f" '{resourceNames: ["projects/<project>"], filter: $f, orderBy: "timestamp asc", pageSize: 20}' |
    curl -sS -H @/dev/fd/3 -H 'Content-Type: application/json' -d @- https://logging.googleapis.com/v2/entries:list 3<<EOF
  Authorization: Bearer $tok
  EOF
  ```

  The same body was sent with `pageToken` set to each page's `nextPageToken` until a page had none. The file is the JSON array of the four pages, in order. The four pages hold 71 entries, 68 of them distinct: Cloud Logging gave three entries on two pages.

- `logging-forms-ws-doc.json`: made from one `entries:list` page of production's document-socket lines in the two minutes of the peak of 2026-11-30 (the filter of `logging-prod-ws-doc-paged.json`, with `pageSize: 100`), not captured as a whole: that page's first entry as captured, then its second entry with `textPayload` replaced by a `jsonPayload` that holds the line's fields in the JSON form's types and with `severity` `INFO`, the line's own, as Cloud Logging stores a line of `logging.NewCloudHandler`:

  ```sh
  jq '{entries: [.entries[0], (.entries[1] | del(.textPayload) | .severity = "INFO" | .jsonPayload = {<the line'"'"'s fields>})]}' <that page>
  ```

- `monitoring-used-bytes.json`, `monitoring-limit-bytes.json` and `monitoring-restart-count.json`: one `timeSeries.list` page each over the rollout of 2026-11-30T15:38Z to 15:48Z, in which two pods end and two start:

  ```sh
  curl -sS -G -H @/dev/fd/3 "https://monitoring.googleapis.com/v3/projects/<project>/timeSeries" \
    --data-urlencode 'filter=metric.type="kubernetes.io/container/memory/used_bytes" AND metric.labels.memory_type="non-evictable" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch"' \
    --data-urlencode 'interval.startTime=2026-11-30T15:38:00Z' --data-urlencode 'interval.endTime=2026-11-30T15:48:00Z' \
    --data-urlencode 'pageSize=1000' 3<<EOF
  Authorization: Bearer $tok
  EOF
  ```

  The limit's command has `metric.type="kubernetes.io/container/memory/limit_bytes"` and no `memory_type` term; the restart count's has `metric.type="kubernetes.io/container/restart_count"` and no `memory_type` term.

- `monitoring-used-bytes-paged.json`: the used-bytes command with `pageSize=2`, then the same command with the query parameter `pageToken` set to the page's `nextPageToken`, until a page has none. The file is the JSON array of the twelve pages, in order. A pod's points run over more than one page.

- `artifact-versions.json`: `dispatch api --path /api/v1/artifacts/<one document open at the peak>`.

## How each file was scrubbed

The scrub replaced each value below with a placeholder, the same placeholder for the same value in every file, and changed nothing else: field names, their order, their types, the room ids and Cloud Logging's paging tokens are as captured. Cloud Monitoring's paging tokens in `monitoring-used-bytes-paged.json` are synthetic, `page-2` to `page-12` in page order: a Cloud Monitoring `nextPageToken` is base64 of a message that holds the project's number and a pod name as plain text, and the reader only sends each token back for the next page.

- The GCP project id: `example-project`.
- Dispatch's host: `dispatch.internal.example`.
- Each pod name: `dispatch-pod-a`, `dispatch-pod-b`, … in the order the scrub met them; each node name: `example-node-a`, …; each pod-template hash: `example-hash-a`, ….
- Each caller's login and each owner: `person-1`, `person-2`, ….
- Each `address=`: `192.0.2.<n>`; each `peer=`: `198.51.100.<n>` (the documentation ranges of RFC 5737).
- In `artifact-versions.json`: the issue key `ACME-1`, the project `ACME`, the document's name `doc-a.md`, each author's session and origin, and each version's summary (`version <n>`).
