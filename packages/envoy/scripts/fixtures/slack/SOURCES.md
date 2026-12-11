# Slack's published event body

This directory holds a literal JSON example from Slack's documentation, not a captured webhook request.
It has no source-repository commit pin and has not been put through the GitHub scrub command.
No scrub-command hash, jq version or redaction history applies to it.

The source is Slack's page “The Events API”: https://api.slack.com/apis/events-api, which redirects to https://docs.slack.dev/apis/events-api/.
The original source read was on 2026-12-07 at 11:30:15Z, with `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/apis/events-api`.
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
- Use: pair `slack/message/none` (the listener's Slack kind `message`, with the action `none`) in `packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json`.
  The generator's `loadSlackPayload` reads this file and records its SHA256, `validateSlackPayload` checks its outer type and inner event type, and `loadPayload` compacts and pads each delivery body.
  `sharedCorpus` and `TestEveryCorpusDeliveryVerifiesWithTheManifestsSecret` in `corpus_test.go` consume those deliveries.
- Use: the source of the generated `slack/mention/none` body in a mix that has that pair.
  `loadSlackPayload` in `packages/envoy/loadtest/cmd/webhook-corpus/slack.go` derives it in the corpus only, as `payloads/derived/slack-mention.json`, with inline `setField`, `addField` and `removeField` calls: it changes `event.type` to `app_mention`, adds `event.channel`, `event.text` and `event.ts` with test values, removes `event.item`, `event.item_user` and `event.reaction`, and keeps `event.user` and `event.event_ts`.
  `validateSlackPayload` then checks its kind and the fields Slack's `AppMentionEvent` documents.
  The manifest marks that body derived, with this file as its `from` and the committed SHA256 above as its `from_sha256`; this file's bytes do not change.
  `TestTheGeneratedSlackMentionIsDerivedAndSigned` and `TestTheSlackMentionRequiresItsDocumentedFields` in `slack_test.go` check it; the first reads the corpus that `sharedReadCorpus` in `corpus_test.go` generates from the session capture's mix.

The earlier “Events dispatched as JSON” block on the page is not a complete JSON body: it contains `...` and a trailing comma.
This file uses the complete example without filling in or changing any fields.
