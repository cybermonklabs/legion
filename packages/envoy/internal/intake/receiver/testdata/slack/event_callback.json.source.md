Not captured: taken from Slack's page "The Events API" (https://api.slack.com/apis/events-api, which redirects to https://docs.slack.dev/apis/events-api/; read 2026-12-07, last at 2026-12-07T11:30:15Z), since no raw Slack body is stored anywhere today.

# event_callback.json

- Source: the page's section "Event type structure", "a full example of a dispatched event for the `reaction_added` event": its JSON code block, byte for byte, with a newline at its end. It is an `event_callback` with `token`, `team_id`, `api_app_id`, the inner `event` (`reaction_added` on a message item), `authorizations`, `event_id`, `event_context` and `event_time`. Read with `read` on the URL and with `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/apis/events-api` at 2026-12-07T11:30:15Z (`date -u +%FT%TZ` just before it).
- Why this example: the page's first `event_callback` example (section "Events dispatched as JSON") is not JSON: it holds `...` in place of fields and a comma before a closing brace. This one parses whole.
- Form: the page prints the body with four spaces of indentation; the bytes Slack sends on the wire are not shown.

## Redactions

None: every value is the page's (the `token` is Slack's published example value, not a credential).
