# covered-repositories-page2.json

The second of two pages that Dispatch answered on `GET /api/v2/covered-repositories?limit=1&offset=1`.
It was read with a verified service-account token, from the same server and the same seeded database as `covered-repositories-page1.json`.

- **What the file holds:** the answer's body alone, byte for byte (64 bytes, the trailing newline included, which is the `Content-Length`).
  The status line and the headers are below, as curl printed them (curl printed CRLF line ends; this note drops the CR).
- **Build:** `envoy-dispatch` built from cybermonklabs/legion#6989's head `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7`.
  The pull request was still open at 2026-12-07T11:14:48Z.
  The binary's sha256 was `a840be841c624db55bdc368e16331c588a415d93e4bee5ee56244d8b6d3cc433`.
- **Captured:** 2026-12-07T11:21:55Z (the `date -u +%FT%TZ` printed before and after the curl).
- **Setup:** steps 1 to 6 of `covered-repositories-page1.json.source.md`, the seeding included, on the database `e2e_covrepo_1796642358`.

## The answer's status line and headers

```
HTTP/1.1 200 OK
Cache-Control: private, no-cache
Content-Type: application/json
Etag: "620e69a96d0ce5b264e560fee84eb9318a84780e0c8aa68dbd3b5e39d2a88b6a"
Vary: Accept-Encoding
Vary: Dispatch-Trees
X-Content-Type-Options: nosniff
Date: Mon, 07 Dec 2026 11:21:55 GMT
Content-Length: 64
```

## The capture command

`sa.hdr` holds the single line `Authorization: Bearer <token>`. `<token>` is the service-account token that `dev-oidc-issuer` wrote for `system:serviceaccount:intake:intake-processor` and the audience `dispatch`.

```sh
curl -sS -i -H @sa.hdr 'http://127.0.0.1:18766/api/v2/covered-repositories?limit=1&offset=1' -o raw-page2.txt
```

The body of `raw-page2.txt` (everything after the blank line) is this file.
`tail -c 64 raw-page2.txt | cmp - covered-repositories-page2.json` reported no difference.

## Redactions

None were needed.
The answer echoes no Authorization header, cookie or token.
The host is `127.0.0.1`.
`acme/beta` is a placeholder repository made for this capture.
The token appears as `<token>`.
