# Fixtures of the open-documents commands

Each file here but `logging-forms-ws-doc.json` was captured on 2026-12-02 from the system it stands for, then scrubbed.
The tests of `opendocs_*_test.go` read them.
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

- `logging-prod-ws-doc.json`: one `entries:list` page of production's document-socket lines in the two minutes of the peak of 2026-11-30 (68 entries on two pods):

  ```sh
  f='resource.type="k8s_container" AND resource.labels.namespace_name="dispatch" AND resource.labels.container_name="envoy-dispatch" AND textPayload:"route=/ws/doc/{room}" AND timestamp>="2026-11-30T23:13:00Z" AND timestamp<"2026-11-30T23:15:00Z"'
  jq -n --arg f "$f" '{resourceNames: ["projects/<project>"], filter: $f, orderBy: "timestamp asc", pageSize: 100}' |
    curl -sS -H @/dev/fd/3 -H 'Content-Type: application/json' -d @- https://logging.googleapis.com/v2/entries:list 3<<EOF
  Authorization: Bearer $tok
  EOF
  ```

- `logging-prod-ws-doc-paged.json`: the same command with `pageSize: 20`, then the same body with `pageToken` set to each page's `nextPageToken` until a page has none. The file is the JSON array of the four pages, in order. The four pages hold 71 entries, 68 of them distinct: Cloud Logging gave three entries on two pages.

- `logging-prod-refused.json`: the first command with `AND (textPayload:"status=401" OR textPayload:"status=503")` added to `f`, over the day, `timestamp>="2026-11-30T04:00:00Z" AND timestamp<"2026-12-01T04:00:00Z"` (15 entries).

- `logging-view-ws-doc.json`: the first command with `resourceNames: ["projects/<project>/locations/global/buckets/<bucket>/views/<view>"]`, the deployment's 90-day view of Dispatch's request lines. It gave the same 68 entries.

- `logging-forms-ws-doc.json`: made from `logging-prod-ws-doc.json`, not captured as a whole: that file's first entry as captured, then its second entry with `textPayload` replaced by a `jsonPayload` that holds the line's fields in the JSON form's types and with `severity` `INFO`, the line's own, as Cloud Logging stores a line of `logging.NewCloudHandler`:

  ```sh
  jq '{entries: [.entries[0], (.entries[1] | del(.textPayload) | .severity = "INFO" | .jsonPayload = {<the line'"'"'s fields>})]}' logging-prod-ws-doc.json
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

- `access-log-raw.txt`: Dispatch's own stderr text, as `kubectl logs` prints it (and `docker logs` on a VM): `kubectl -n dispatch logs <a dispatch pod> -c envoy-dispatch --since=30m | grep -F 'route=/ws/doc/{room}'` (15 lines, each `status=101`).

- `artifact-versions.json`: `dispatch api --path /api/v1/artifacts/<one document open at the peak>`.

- `logging-copy-ws-doc.json`: one `entries:list` page of the cluster copy's document-socket lines, from a run of the drive alone at multiple 1 (49 entries on one pod, each caller `opendocs-<d>-<k>`).
  It is the first command with `resource.labels.namespace_name="<copy namespace>"` in `f` in place of production's namespace, `AND labels."k8s-pod/dispatch-loadtest/run"="<run id>"` added to `f`, and, as its window, the two minutes in which the drive closed its sockets.

- `cgroup-sample.txt`: one block of the cgroup sampler's output (`SAMPLE_SCRIPT` of `cluster/cluster.sh`) from the Dispatch container of a copy whose Dispatch has a 32Gi limit, `kubectl -n <copy namespace> exec <the copy's Dispatch pod> -c envoy-dispatch -- sh -c '<SAMPLE_SCRIPT with its loop run once and its sleep left out>'` (`memory_max 34359738368`, 32 GiB).

## How each file was scrubbed

The scrub replaced each value below with a placeholder, the same placeholder for the same value in every file, and changed nothing else: field names, their order, their types, the room ids and Cloud Logging's paging tokens are as captured. Cloud Monitoring's paging tokens in `monitoring-used-bytes-paged.json` are synthetic, `page-2` to `page-12` in page order: a Cloud Monitoring `nextPageToken` is base64 of a message that holds the project's number and a pod name as plain text, and the reader only sends each token back for the next page.

- The GCP project id: `example-project`.
- Dispatch's host: `dispatch.internal.example`.
- Each pod name: `dispatch-pod-a`, `dispatch-pod-b`, … in the order the scrub met them; each node name: `example-node-a`, …; each pod-template hash: `example-hash-a`, ….
- Each caller's login and each owner: `person-1`, `person-2`, ….
- Each `address=`: `192.0.2.<n>`; each `peer=`: `198.51.100.<n>` (the documentation ranges of RFC 5737).
- In `artifact-versions.json`: the issue key `ACME-1`, the project `ACME`, the document's name `doc-a.md`, each author's session and origin, and each version's summary (`version <n>`).
- In `logging-copy-ws-doc.json`: the pod-template hash, the node, the copy's Dispatch pod, the session label's value (`example-session`) and each address were replaced as for the other files, with placeholders numbered for this file alone, so its `dispatch-pod-a` is the copy's Dispatch pod and no pod of production.
  Its `address=` and `peer=` held the same address, so both read `192.0.2.1`.
