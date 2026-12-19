Not captured: built from GitHub's REST page "Rate limits for the REST API" (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api, read 2026-12-07, last at 2026-12-07T11:49:58Z), since provoking a rate limit spends the budget every session of the pod's App shares.

# ratelimit-429.txt

- Source: the page's section "Exceeding the rate limit": a secondary limit answers "a `403` or `429` response and an error message that indicates that you exceeded a secondary rate limit. If the `retry-after` response header is present, you should not retry your request until after that many seconds has elapsed." The page prints no response.
- What it holds, and where each part comes from:
  - `HTTP/1.1 429 Too Many Requests`: the page's 429.
  - `Retry-After: 60`: the page's `retry-after` header, in seconds; 60 is the page's "at least one minute", chosen here.
  - `X-Ratelimit-Limit: 15000`, `X-Ratelimit-Remaining: 10793`, `X-Ratelimit-Reset: 1796642593`, `X-Ratelimit-Resource: core`, `X-Ratelimit-Used: 4207` and `Content-Type: application/json; charset=utf-8`: the values of the real 200 in ratelimit-200.txt. The remaining count is not 0: a secondary limit, not the primary one.
  - The body: the message of ratelimit-403-secondary.txt (whose note says where its words come from), with `"status":"429"`.
- Form: the form of the captures beside it, gh's output: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body with no newline at its end. Written with `printf` in the pod; `stat` gives its scratch copy's write time as 2026-12-07 11:50:29 UTC.

## Redactions

None.
