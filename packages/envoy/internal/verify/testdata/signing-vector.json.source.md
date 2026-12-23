Not captured: taken from Slack's page "Verifying requests from Slack" (https://api.slack.com/authentication/verifying-requests-from-slack, which redirects to https://docs.slack.dev/authentication/verifying-requests-from-slack; read 2026-12-07, last at 2026-12-07T11:49:59Z), since no raw Slack request is stored anywhere today.

# signing-vector.json

- Source: the page's section "Validating a request", its worked example: the signing secret `8f742231b10e8888abcd99yyyzzz85a5` ("You don't need to convert the Signing Secret to binary. Treat it as a standard UTF-8 string."), the `X-Slack-Request-Timestamp` `1531420618`, the raw request body (a slash command's form body), the base string `v0:<timestamp>:<body>` and the `X-Slack-Signature` `v0=a2114d57b48eac39b9ad189dd8316235a7b4a8d21a10bd27519666489c69b503`. Each value is the page's, byte for byte. Read with `read` on the URL and with `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/authentication/verifying-requests-from-slack` at 2026-12-07T11:49:59Z (`date -u +%FT%TZ` just before it).
- Checked in the pod: `printf 'v0:1531420618:%s' "$body" | openssl dgst -sha256 -hmac '8f742231b10e8888abcd99yyyzzz85a5'`, with `body` the file's `body`, printed `a2114d57b48eac39b9ad189dd8316235a7b4a8d21a10bd27519666489c69b503` (the date printed beside it: 2026-12-07T11:49:47Z), the page's digest.
- The page also says to refuse a request whose timestamp is more than five minutes from local time, and to compare signatures with a constant-time compare.
- The member names are this file's: `signing_secret`, `x_slack_request_timestamp`, `body`, `basestring` and `x_slack_signature`.

## Redactions

None: every value is Slack's published example (the secret and the `token` in the body are Slack's example values, not credentials; the body's `hooks.slack.com` URL is Slack's own public host, as the page prints it).
