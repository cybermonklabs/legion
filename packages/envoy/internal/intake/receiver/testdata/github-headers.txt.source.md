Not captured: taken from GitHub's page "Webhook events and payloads", section "Delivery headers" (https://docs.github.com/en/webhooks/webhook-events-and-payloads#delivery-headers, read 2026-12-07T11:26:21Z), and from the architect's sample of the listener's log lines, since no raw delivery's headers are stored anywhere today.

# github-headers.txt

Two request heads, each a request line and its header lines, ending in `\n`, with one empty line between them and no body after either (each keeps the page's `Content-Length: 6615` though no body follows; a test reads the heads alone).

## The first head: the page's example

The page's "Example webhook delivery", its request line and every header line in the page's order and spelling, with the page's `> ` prompt taken off each line, read with `read` on https://docs.github.com/en/webhooks/webhook-events-and-payloads and as markdown (`curl -fsSL -H 'Accept: text/markdown' https://docs.github.com/en/webhooks/webhook-events-and-payloads`, whose copy `stat` dates 2026-12-07 11:26:21 UTC). It is a repository webhook's delivery: `X-GitHub-Hook-Installation-Target-Type: repository`, `X-GitHub-Hook-Installation-Target-ID: 79929171`, `X-GitHub-Hook-ID: 292430182`, `X-GitHub-Event: issues`, `X-GitHub-Delivery: 72d3162e-cc78-11e3-81ab-4c9367dc0958`, both signatures and `User-Agent: GitHub-Hookshot/044aadd`. The section "Delivery headers" lists these headers: `X-GitHub-Hook-ID`, `X-GitHub-Event`, `X-GitHub-Delivery`, `X-Hub-Signature`, `X-Hub-Signature-256`, `User-Agent` (always prefixed `GitHub-Hookshot/`), `X-GitHub-Hook-Installation-Target-Type` and `X-GitHub-Hook-Installation-Target-ID`.

## The second head: the App's webhook

The same head as the App `legion-envoy`'s webhook sends it: every line is the first head's but the two target lines, `X-GitHub-Hook-Installation-Target-ID: 5341305` and `X-GitHub-Hook-Installation-Target-Type: integration`. Those two values are the `target_type` and `target_id` that the in-cluster listener's `github sender` lines carried for every delivery in the architect's sample of 2026-12-06T09:30Z to 2026-12-07T08:30Z (dispatch://INFRA-8421/comment/87c01761-f981-4964-8ec1-bca014c1c30d: "the webhook of the App `legion-envoy` (`target_type` `integration`, id 5341305)"), the values of these two headers as `packages/envoy/internal/webhook/github.go:145-153` logs them. The sample names no hook id, so `X-GitHub-Hook-ID` keeps the page's 292430182, and the delivery GUID, event, signatures and agent are the page's too: they are not the App's.

## Redactions

None.
