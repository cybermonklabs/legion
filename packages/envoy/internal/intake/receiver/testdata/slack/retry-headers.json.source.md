Not captured: taken from Slack's page "The Events API", sections "Retries" and "Turning retries off" (https://api.slack.com/apis/events-api, which redirects to https://docs.slack.dev/apis/events-api/; read 2026-12-07, last at 2026-12-07T11:30:15Z), since no raw Slack request is stored anywhere today.

# retry-headers.json

- Source: "With each retry attempt, you'll also be given a `x-slack-retry-num` HTTP header indicating the attempt number: `1`, `2`, or `3`." and "We'll tell you why we're retrying the request in the `x-slack-retry-reason` HTTP header", with its values `http_timeout`, `too_many_redirects`, `connection_failed`, `ssl_error`, `http_error` and `unknown_error`; and, to turn retries off, the response header `x-slack-no-retry: 1` "as part of your non-200 OK response". The page writes the names in lower case, as here (HTTP header names are case-insensitive; the same page set's "Verifying requests from Slack" says so of `X-Slack-Signature`). Retries come nearly at once, after 1 minute and after 5 minutes, when a request is not answered 2xx within three seconds.
- What it holds: `x-slack-retry-num`, the page's three attempt numbers; `x-slack-retry-reason`, the page's six reasons in its order; `first_retry`, the two request headers of a first retry after a timeout, made of those values; and `response_header_to_stop_retries`, the page's response header. The member names `first_retry` and `response_header_to_stop_retries` are this file's, not Slack's. Read with `read` on the URL and with `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/apis/events-api` at 2026-12-07T11:30:15Z.

## Redactions

None.
