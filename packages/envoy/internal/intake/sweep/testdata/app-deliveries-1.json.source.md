Not captured: taken from GitHub's REST reference page "List deliveries for an app webhook" (https://docs.github.com/en/rest/apps/webhooks#list-deliveries-for-an-app-webhook, read 2026-12-07T11:26Z), since no account a pod holds signs the App's token (dispatch://INFRA-8403 and dispatch://INFRA-8472 are not built).

# app-deliveries-1.json

The first of two pages of `GET /app/hook/deliveries`, split by `cursor`; app-deliveries-2.json is the second. The capture from the App itself is dispatch://INFRA-7056's `i-listing`, once dispatch://INFRA-8422 has applied; it replaces these files there.

## Form

The file is the answer's JSON body alone. Its status line and headers are here, since a fake GitHub that serves the page writes its own `Link` to its own address:

```http
GET /app/hook/deliveries?per_page=2

HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
Link: <https://api.github.com/app/hook/deliveries?per_page=2&cursor=v1_12345677>; rel="next"
```

## Where each part comes from

- The two deliveries: the page's own example response (Status: 200), every field as the page gives it, read from the page's data (`curl -fsSL 'https://docs.github.com/en/rest/apps/webhooks?apiVersion=2022-11-28'`, whose copy `stat` dates 2026-12-07 11:26:34 UTC, the example under `props.pageProps.restOperations[2].codeExamples[0].response.example`) and with `read` on https://docs.github.com/en/rest/apps/webhooks. Each has all twelve fields of the page's schema `Simple webhook delivery` (`hook-delivery-item`): `id`, `guid`, `delivered_at`, `redelivery`, `duration`, `status`, `status_code`, `event`, `action`, `installation_id`, `repository_id` and `throttled_at` (the last the one the schema does not require).
- Their order: newest first, as GitHub lists deliveries and as Dispatch's reader stops at the first one older than its window (`packages/envoy/internal/dispatch/githubapp/deliveries.go:35-43`). The page's example lists the 2019-06-03 delivery before the 2019-06-04 one; here they are swapped. Both are one GUID: the first delivery (`redelivery` false) and its redelivery (`redelivery` true), both `OK`.
- The request's `per_page=2`: the page's `per_page` parameter, set to the page's size so the list takes two pages.
- The `Link` header: the page says only "Refer to the link header for the next and previous page cursors", and prints no header. The form `cursor=v1_<id of the next page's first delivery>` is the one this repository's fake App webhook writes (`packages/envoy/internal/dispatch/githubapp/githubapptest/webhook.go:301-305`) and its Link reader's test reads (`packages/envoy/internal/dispatch/githubapp/deliveries_link_test.go:12`). No `rel="prev"` is written, since the page does not give its form.
- The API version: GitHub's REST answers to this pod name `X-Github-Api-Version-Selected: 2022-11-28` (internal/intake/github/testdata); the page's data, asked for `apiVersion=2022-11-28`, names `2026-03-10` as the one version it documents. No answer of the 2022-11-28 version was compared with it.

## Checked against bucket-golden.json

Read with `gh api 'repos/cybermonklabs/legion/contents/packages/envoy/internal/dispatch/redeliver/testdata/bucket-golden.json?ref=ef98b5a8b0430caa72fb4cf3738b55504d9a89b7' -H 'Accept: application/vnd.github.raw'` (cybermonklabs/legion#6989's head) at 2026-12-07T11:26:54Z. Its six records' `delivery` members are `action`, `delivered_at`, `event`, `guid`, `id`, `redelivery`, `repository_id`, `status` and `status_code`, the fields `githubapp.Delivery` decodes (`packages/envoy/internal/dispatch/githubapp/deliveries.go:22-33`). Each of the nine is a field of `hook-delivery-item` under the same name with the same JSON type, so these pages decode to those records' shape. The item's other three, `duration`, `installation_id` and `throttled_at`, are in no record. Two differences a decoder meets: the golden's ids are near 3.8 × 10^18, past the 2^53 a float64 holds exactly, where the page's are eight and nine digits; and its last record is a Go zero value (`action` "", `delivered_at` 0001-01-01T00:00:00Z, `id` 0), no shape GitHub sends.

## Redactions

None: every value is the page's.
