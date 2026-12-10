Not captured: written by hand in the form of the Prometheus HTTP API's answer to an instant query, since no listener serves the webhook series with an `action` label yet. The check that needs a captured read of such a listener is still to come; this file stands in for it in the test until then.

# with-action-label.json

- Form: the answer of `GET /api/v1/query` as Prometheus's page "HTTP API" (https://prometheus.io/docs/prometheus/latest/querying/api/, read 2026-12-07) gives it: `status` `success`, and `data` with `resultType` `vector` and `result`, a list of samples, each its `metric` (the series' labels) and its `value` (the evaluation time in seconds and the value as a string).
- The query it stands for: `sum by (route, event, action, hook, le) (increase(<the listener's webhook body-size histogram>_bucket[7d]))`, the mix builder's query (README.md, "The mix builder"). An aggregation drops `__name__`, so the read names no series.
- What it holds: the cumulative bucket counts (`le` 8192 to 1048576, then `+Inf`) of six GitHub pairs under one hook (`check_run` `completed` 4,000 and `created` 3,800, `check_suite` `completed` 700, `workflow_run` `in_progress` 120, `pull_request` `edited` 60, and `push`, which has no action, 80) and one Slack pair (`event_callback` `reaction_added` 3): 8,763 deliveries. Two of the pairs take a derived payload, so a corpus of the mix built from it holds both kinds. The counts are invented test values; the evaluation time 1796601600 is 2026-12-07T00:00:00Z.
- `TestAMixFileIsBuiltFromAReading` builds a mix file from it with `webhook-corpus mix`, holds the mix's shares and histograms to these counts, and holds a corpus of that mix to the read's shares and to the mix's p50 and p99.

## Redactions

None: nothing here was read from a deployment. The hook `1000001` is a test value of the scrub's form.
