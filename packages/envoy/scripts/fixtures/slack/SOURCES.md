# Slack's published event body

This directory holds a literal JSON example from Slack's documentation, not a captured webhook request.
It has no source-repository commit pin and has not been put through the GitHub scrub command.
No scrub-command hash, jq version or redaction history applies to it.

The source is Slack's page “The Events API”: https://api.slack.com/apis/events-api, which redirects to https://docs.slack.dev/apis/events-api/.
The original source read was on 2026-12-07 at 11:30:15Z, with `read` and `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/apis/events-api`.
The page was fetched again on 2026-12-11 with `curl -fsSL -H 'Accept: text/markdown' https://docs.slack.dev/apis/events-api/`.
That documentation response has SHA256 `d2a0f2d23cf63cb6c21e2ed2c255469f04c893cae71d0f70b13734b5099d8f6b`.
Its complete `reaction_added` example, extracted from the JSON code block with one final newline, matches the committed file byte for byte.
Slack prints four-space indentation; it does not claim that these are a delivered request's wire bytes.

## event_callback.json

- Source: https://docs.slack.dev/apis/events-api/#event-type-structure, the section “Event type structure”, “a full example of a dispatched event for the `reaction_added` event”.
- Raw example SHA256: `c97805cc3870f2c0e0986875f3c17faf6c644ea41dcbc3cc010bf384f5ebf3cc`.
  This hashes the literal documentation JSON plus its final newline, not the surrounding page or a captured request.
- Committed SHA256: `c97805cc3870f2c0e0986875f3c17faf6c644ea41dcbc3cc010bf384f5ebf3cc`.
- Redactions: none.
  Every field and value is Slack's, including its public example `token`, `z26uFbvR1xHJEdHE1OQiO6t8`; that value is not a credential.
- Use: pair `slack/message` (the listener's Slack kind, with an empty action) in `packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json`.
  The generator's `loadPayload` reads this file, checks its outer type and inner event type, records its SHA256, then compacts and pads each delivery body.
  `sharedCorpus` and `TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret` in `corpus_test.go` consume those deliveries.

The earlier “Events dispatched as JSON” block on the page is not a complete JSON body: it contains `...` and a trailing comma.
This file uses the complete example without filling in or changing any fields.
