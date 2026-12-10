Not captured: written by hand in the form of the Prometheus HTTP API's answer to an instant query, since no listener serves the webhook series yet.

# no-action-label.json

- Form: the answer of `GET /api/v1/query` as Prometheus's page "HTTP API" (https://prometheus.io/docs/prometheus/latest/querying/api/, read 2026-12-07) gives it: `status` `success`, and `data` with `resultType` `vector` and `result`, a list of samples, each its `metric` (the series' labels) and its `value` (the evaluation time in seconds and the value as a string).
- The query it stands for: `sum by (route, event, hook, le) (increase(<the listener's webhook body-size histogram>_bucket[7d]))` over the listener's webhook delivery series, whose labels are route, event and hook, with a body-size histogram, as the spec of the listener's traffic series gives them. That spec names the labels, not the series, and an aggregation drops `__name__` from its answer, so the read names no series.
- What it holds: the cumulative bucket counts (`le`, `+Inf` last) of three GitHub events (`check_run`, `pull_request`, `push`) and one Slack event (`event_callback`), each under one hook. Every series lacks the `action` label, as a listener whose series carry route, event and hook alone answers. The counts are invented test values; the evaluation time 1796601600 is 2026-12-07T00:00:00Z.
- The mix builder's test `TestTheMixBuilderRefusesAReadWithNoActionLabel` gives it this read and holds it to its refusal; the same read with an `action` label added to each series, which the test builds, is its control.

## Redactions

None: nothing here was read from a deployment. The hook `1000001` is a test value of the scrub's form.
