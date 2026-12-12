Not captured: built from GitHub's REST reference page "List deliveries for an app webhook" (https://docs.github.com/en/rest/apps/webhooks#list-deliveries-for-an-app-webhook, read 2026-12-07T11:26Z), since no account a pod holds signs the App's token (dispatch://INFRA-8403 and dispatch://INFRA-8472 are not built).

# app-deliveries-2.json

The second and last page of `GET /app/hook/deliveries`, after app-deliveries-1.json, whose note gives the page's source, the form of these files and what they were checked against (bucket-golden.json at cybermonklabs/legion#6989's head).

## Form

The file is the answer's JSON body alone. Its status line and headers:

```http
GET /app/hook/deliveries?per_page=2&cursor=v1_12345677

HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
Link: <https://api.github.com/app/hook/deliveries?per_page=2>; rel="first"
```

No `rel="next"`: the list ends here. The `rel="first"` link is the one GitHub's pagination page names for the first page ("Using pagination in the REST API", https://docs.github.com/en/rest/using-the-rest-api/using-pagination-in-the-rest-api, read 2026-12-07T11:26:21Z), and the one this repository's Link reader's test pairs with `rel="next"` (`packages/envoy/internal/dispatch/githubapp/deliveries_link_test.go:12`).

## Where each part comes from

The page's example holds no failed delivery, so this page's one delivery is built on the page's schema `Simple webhook delivery` (`hook-delivery-item`), every field of it, `repository_id` included:

- `status` `Invalid HTTP Response: 503`, `status_code` 503, `event` `pull_request_review`, `action` `submitted`, `redelivery` false and `guid` `10000000-0000-4000-8000-000000000001`: the values of the first record's `delivery` in `packages/envoy/internal/dispatch/redeliver/testdata/bucket-golden.json` at cybermonklabs/legion#6989's head (read 2026-12-07T11:26:54Z), which Dispatch's sweep writes from the same answers. The page counts a status code from 400 to 599 as a failure (its `status` parameter: "A status of failure returns deliveries with a status_code in the 400-599 range").
- `id` 12345677 and `delivered_at` 2019-06-02T00:57:16Z: below and before the page's own example deliveries on page 1, since GitHub lists the newest first; the cursor of page 1's `Link` names this id.
- `installation_id` 123 and `repository_id` 456: the page's example values, the same installation and repository as page 1.
- `duration` 0.31: chosen, a number as the schema requires, beside the page's 0.27 and 0.28.
- `throttled_at` null: the page's second example's value.

## Redactions

None.
