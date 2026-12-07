Not captured: built for GitHub's REST reference page "Redeliver a delivery for an app webhook" (https://docs.github.com/en/rest/apps/webhooks#redeliver-a-delivery-for-an-app-webhook, read 2026-12-07T11:26Z), since no account a pod holds signs the App's token (dispatch://INFRA-8403 and dispatch://INFRA-8472 are not built).

# attempts-404.txt

The answer to `POST /app/hook/deliveries/{delivery_id}/attempts` for a delivery GitHub no longer has.

- Source: the page lists only the codes `202`, `400` and `422`; it names no 404. The 404 is what Dispatch's reader treats as "GitHub no longer has the delivery" (GitHub keeps a delivery three days), its `ErrNoDelivery` (`packages/envoy/internal/dispatch/githubapp/deliveries.go:88-95`, `112-114`), and what the sweep records as `expired` in `bucket-golden.json` at cybermonklabs/legion#6989's head (record `guid.50000000-0000-4000-8000-000000000005`, `expired_reason` "GitHub no longer has the delivery").
- What it holds: `HTTP/1.1 404 Not Found`, `Content-Type: application/json; charset=utf-8` and the body `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/apps/webhooks#redeliver-a-delivery-for-an-app-webhook","status":"404"}`. The message `Not Found` is chosen: no page read prints a 404 body (the repository and organization webhook pages, https://docs.github.com/en/rest/repos/webhooks and https://docs.github.com/en/rest/orgs/webhooks, read 2026-12-07T11:26Z, describe their 404 as "Resource not found"). The shape of the body, `message`, `documentation_url` without `/en/` and `status` as a string, is that of GitHub's real error bodies captured beside these files (cmd/intake-hooks/testdata/repos-hooks-403.txt, 2026-12-07T11:20:48Z). Dispatch reads only the status.
- Form: the form of the gh captures under internal/intake/github/testdata: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body with no newline at its end. Written with `printf` in the pod; `stat` gives its scratch copy's write time as 2026-12-07 11:50:29 UTC.

## Redactions

None.
