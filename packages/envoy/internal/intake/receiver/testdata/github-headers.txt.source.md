Not captured: taken from GitHub's page "Webhook events and payloads", section "Delivery headers" (https://docs.github.com/en/webhooks/webhook-events-and-payloads#delivery-headers, read 2026-12-07T11:26:21Z), with its second head constructed from the first for an example App, since no raw delivery's headers are stored anywhere today.

# github-headers.txt

Two request heads, each a request line and its header lines, ending in `\n`, with one empty line between them and no body after either (each keeps the page's `Content-Length: 6615` though no body follows; a test reads the heads alone).

## The first head: the page's example

The page's "Example webhook delivery", its request line and every header line in the page's order and spelling, with the page's `> ` prompt taken off each line, read with `read` on https://docs.github.com/en/webhooks/webhook-events-and-payloads and as markdown (`curl -fsSL -H 'Accept: text/markdown' https://docs.github.com/en/webhooks/webhook-events-and-payloads`, whose copy `stat` dates 2026-12-07 11:26:21 UTC). It is a repository webhook's delivery: `X-GitHub-Hook-Installation-Target-Type: repository`, `X-GitHub-Hook-Installation-Target-ID: 79929171`, `X-GitHub-Hook-ID: 292430182`, `X-GitHub-Event: issues`, `X-GitHub-Delivery: 72d3162e-cc78-11e3-81ab-4c9367dc0958`, both signatures and `User-Agent: GitHub-Hookshot/044aadd`. The section "Delivery headers" lists these headers: `X-GitHub-Hook-ID`, `X-GitHub-Event`, `X-GitHub-Delivery`, `X-Hub-Signature`, `X-Hub-Signature-256`, `User-Agent` (always prefixed `GitHub-Hookshot/`), `X-GitHub-Hook-Installation-Target-Type` and `X-GitHub-Hook-Installation-Target-ID`.

## The second head: an example App's webhook

Constructed, not captured: the head a delivery of the webhook of intake's first example App (`FirstApp` in `packages/envoy/internal/intake/intaketest/requests.go`: webhook id 500000001, App id 900000001) would carry. Every line is the first head's but the three hook lines: `X-GitHub-Hook-ID: 500000001`, the example App's webhook id; `X-GitHub-Hook-Installation-Target-ID: 900000001`, its App id; and `X-GitHub-Hook-Installation-Target-Type: integration`, the target type of an App's webhook, which the in-cluster listener's `github sender` lines carried for every delivery in the architect's sample of 2026-12-06T09:30Z to 2026-12-07T08:30Z, as `packages/envoy/internal/webhook/github.go:145-153` logs that header. The two ids are test values and no App's, and they differ from each other, so a reader that takes the App id for the webhook id reads another hook. The delivery GUID, event, signatures and agent are the page's: they are not the example App's.

## Redactions

None.
