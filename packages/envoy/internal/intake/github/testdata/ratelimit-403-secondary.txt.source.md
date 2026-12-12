Not captured: built from GitHub's REST page "Rate limits for the REST API" (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, read 2026-12-07, last at 2026-12-07T11:49:58Z), since provoking a secondary limit spends the budget every session of the pod's App shares.

# ratelimit-403-secondary.txt

- Source: the page's sections "About secondary rate limits" and "Exceeding the rate limit": "If you exceed a secondary rate limit, you will receive a `403` or `429` response and an error message that indicates that you exceeded a secondary rate limit. If the `retry-after` response header is present, you should not retry your request until after that many seconds has elapsed. If the `x-ratelimit-remaining` header is `0`, you should not retry your request until after the time, in UTC epoch seconds, specified by the `x-ratelimit-reset` header. Otherwise, wait for at least one minute before retrying." The page "Troubleshooting the REST API" (https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api, read 2026-12-07T11:25:59Z) says the same. Neither page prints a response.
- What it holds, and where each part comes from:
  - `HTTP/1.1 403 Forbidden`: the page's 403.
  - No `Retry-After`, and `X-Ratelimit-Remaining` not 0: the page's last case, where the client waits at least one minute. The 429 file (ratelimit-429.txt) carries `Retry-After`.
  - `X-Ratelimit-Limit: 15000`, `X-Ratelimit-Remaining: 10793`, `X-Ratelimit-Reset: 1796642593`, `X-Ratelimit-Resource: core`, `X-Ratelimit-Used: 4207` and `Content-Type: application/json; charset=utf-8`: the values of the real 200 in ratelimit-200.txt, so the three rate-limit files describe one moment of one budget.
  - The body's `message`, `You have exceeded a secondary rate limit. Please wait a few minutes before you try again.`: not on either page, which says only that the message "indicates that you exceeded a secondary rate limit"; these are the words this repository's own stand-ins and tests give GitHub's secondary-limit answer (`.github/scripts/gh-read-stand-in.py:236`, `packages/daemon/internal/appauth/appauth_test.go:1179`), and they hold `secondary rate limit`, the phrase Dispatch's reader looks for (`packages/envoy/internal/dispatch/githubapp/deliveries.go:418`).
  - `documentation_url` and `"status":"403"`: the shape of GitHub's real error bodies in cmd/intake-hooks/testdata/repos-hooks-403.txt (`"documentation_url":"https://docs.github.com/rest/…"`, `"status":"403"`), pointing at this page's section.
- Form: the form of the captures beside it, gh's output: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body with no newline at its end. Written with `printf` in the pod; `stat` gives its scratch copy's write time as 2026-12-07 11:50:29 UTC.

## Redactions

None.
