Not captured: taken from GitHub's REST reference page "Redeliver a delivery for an app webhook" (https://docs.github.com/en/rest/apps/webhooks#redeliver-a-delivery-for-an-app-webhook, read 2026-12-07T11:26Z), since no account a pod holds signs the App's token (dispatch://INFRA-8403 and dispatch://INFRA-8472 are not built).

# attempts-202.txt

The answer to `POST /app/hook/deliveries/{delivery_id}/attempts` that accepts a redelivery.

- Source: the page lists the codes `202` (Accepted), `400` and `422`, and gives the 202's response schema as `object` with no example (`example` null in the page's data, `props.pageProps.restOperations[4].codeExamples[0].response`, from `curl -fsSL 'https://docs.github.com/en/rest/apps/webhooks?apiVersion=2022-11-28'`, whose copy `stat` dates 2026-12-07 11:26:34 UTC; and with `read` on https://docs.github.com/en/rest/apps/webhooks).
- What it holds: `HTTP/1.1 202 Accepted`, `Content-Type: application/json; charset=utf-8` and the body `{}`, the smallest value of the schema `object`, which this repository's fake App webhook answers too (`packages/envoy/internal/dispatch/githubapp/githubapptest/webhook.go:365-366`). Dispatch reads only the status (`packages/envoy/internal/dispatch/githubapp/deliveries.go:96-119`).
- Form: the form of the gh captures under internal/intake/github/testdata: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body with no newline at its end. Written with `printf` in the pod; `stat` gives its scratch copy's write time as 2026-12-07 11:50:29 UTC.

## Redactions

None.
