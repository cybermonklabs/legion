Not captured: taken from Slack's page "url_verification event" (https://api.slack.com/events/url_verification, which redirects to https://docs.slack.dev/reference/events/url_verification; read 2026-12-07, last at 2026-12-07T11:49:59Z), since no raw Slack body is stored anywhere today.

# url_verification.json

- Source: the page's section "Usage info", the payload it says an Events API request URL receives: its JSON code block, byte for byte, with a newline at its end (`token` `Jhj5dZrVaK7ZwHHjRyZWjbDl`, `challenge` `3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P`, `type` `url_verification`). Read with `read` on the URL and with `curl -fsSL -H 'Accept: text/markdown' https://api.slack.com/events/url_verification` at 2026-12-07T11:49:59Z (`date -u +%FT%TZ` just before it).
- The page's answer to it: respond `200` with the `challenge` value, as `text/plain` (`3eZbrw1aBm2rZgRNFdxV2595E9CY3gmdALWMmHkvFXO7tYXAYM8P`), as `application/x-www-form-urlencoded` (`challenge=…`), or as JSON (`{"challenge":"…"}`), after verifying the request's signature (https://api.slack.com/authentication/verifying-requests-from-slack). The `token` is the deprecated verification token, which the page says to ignore.
- Form: the page prints the body with four spaces of indentation; the bytes Slack sends on the wire are not shown, so a test that signs this body signs these bytes.

## Redactions

None: every value is the page's (the token and challenge are Slack's published example values, not a credential).
