# covered-repositories-401.json

Dispatch's answer on `GET /api/v2/covered-repositories?limit=1&offset=0` with no credential: a `401 NO_IDENTITY`.
The request carried no `Authorization`, no cookie and no `X-Dispatch-User` header.
It went to the same server and the same seeded database as `covered-repositories-page1.json`.

- **What the file holds:** the answer's body alone, byte for byte (46 bytes, the trailing newline included, which is the `Content-Length`).
  The status line and the headers are below, as curl printed them (curl printed CRLF line ends; this note drops the CR).
- **Build:** `envoy-dispatch` built from cybermonklabs/legion#6989's head `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7`.
  The pull request was still open at 2026-12-07T11:14:48Z.
  The binary's sha256 was `a840be841c624db55bdc368e16331c588a415d93e4bee5ee56244d8b6d3cc433`.
- **Captured:** 2026-12-07T11:22:06Z (the `date -u +%FT%TZ` printed before and after the curl).
- **Setup:** steps 1 to 6 of `covered-repositories-page1.json.source.md`, on the database `e2e_covrepo_1796642358`.
  The server ran under the header identity of tests and local harnesses.
  The body comes from `identity.Refusal` (`internal/dispatch/identity/identity.go`), which answers `NO_IDENTITY` with the fixed message `unauthorized` under every identity mode.

## The answer's status line and headers

```
HTTP/1.1 401 Unauthorized
Content-Type: application/json
Vary: Accept-Encoding
Vary: Dispatch-Trees
X-Content-Type-Options: nosniff
Date: Mon, 07 Dec 2026 11:22:06 GMT
Content-Length: 46
```

## The capture command

```sh
curl -sS -i 'http://127.0.0.1:18766/api/v2/covered-repositories?limit=1&offset=0' -o raw-401.txt
```

The body of `raw-401.txt` (everything after the blank line) is this file.
`tail -c 46 raw-401.txt | cmp - covered-repositories-401.json` reported no difference.

## Redactions

None were needed.
The request carried no credential, and the answer echoes none.
The host is `127.0.0.1`.
