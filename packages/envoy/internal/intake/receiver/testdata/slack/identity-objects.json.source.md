# Slack receipt identity cases

These synthetic receiver-owned envelopes exercise exact-case `event_id` lookup.
They are not captured payloads and do not change the signed Slack fixtures.

- Source: The `app_rate_limited` shape follows https://docs.slack.dev/reference/events/app_rate_limited/.

The other rows vary only the supplied-ID field to prove missing, null, numeric, empty and wrong-case handling.

## Redactions

None. These synthetic envelopes contain no captured data.
