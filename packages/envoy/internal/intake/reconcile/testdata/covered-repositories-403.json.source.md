# covered-repositories-403.json

Dispatch's answer on `GET /api/v2/covered-repositories?limit=1&offset=0` read with a person's token: a `403 SERVICE_CALLER_REQUIRED`.
The token is a personal `dsp_` agent token that the person `person@example.com` minted.
The read went to the same server and the same seeded database as `covered-repositories-page1.json`, so the set held `acme/alpha` and `acme/beta` when the server refused the read.
The refusal names no project and no repository.

- **What the file holds:** the answer's body alone, byte for byte (192 bytes, the trailing newline included, which is the `Content-Length`).
  The status line and the headers are below, as curl printed them (curl printed CRLF line ends; this note drops the CR).
- **Build:** `envoy-dispatch` built from cybermonklabs/legion#6989's head `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7`.
  The pull request was still open at 2026-12-07T11:14:48Z.
  The binary's sha256 was `a840be841c624db55bdc368e16331c588a415d93e4bee5ee56244d8b6d3cc433`.
- **Captured:** 2026-12-07T11:22:06Z (the `date -u +%FT%TZ` printed before and after the curl).
- **Setup:** steps 1 to 6 of `covered-repositories-page1.json.source.md`, the seeding included, on the database `e2e_covrepo_1796642358`.

## The person's token

The person signs in through the server's header identity (`DISPATCH_IDENTITY=header:X-Dispatch-User`) and mints a personal agent token.
The mint answered 201 at 2026-12-07T11:22:01Z, with a token of 48 characters that starts with `dsp_`.
The answer was saved to `mint.json`, and the token was never printed:

```sh
curl -sS -o mint.json -w '%{http_code}\n' -H 'X-Dispatch-User: person@example.com' -H 'Content-Type: application/json' \
  -X POST http://127.0.0.1:18766/api/v1/me/agent-tokens -d '{"name":"covered-repositories-403"}'
# 201
jq -er .token mint.json > person-token
printf 'Authorization: Bearer %s' "$(cat person-token)" > person.hdr
curl -sS -H @person.hdr http://127.0.0.1:18766/api/v1/whoami
# {"cut":null,"kind":"agent","owner":"person@example.com","project":null,"scopes":["person","approve"],"service":null,"session":null,"sign_in_required":false}
```

## The answer's status line and headers

```
HTTP/1.1 403 Forbidden
Content-Type: application/json
Vary: Accept-Encoding
Vary: Dispatch-Trees
X-Content-Type-Options: nosniff
Date: Mon, 07 Dec 2026 11:22:06 GMT
Content-Length: 192
```

## The capture command

`person.hdr` holds the single line `Authorization: Bearer <token>`. `<token>` is the person's `dsp_` token minted above.

```sh
curl -sS -i -H @person.hdr 'http://127.0.0.1:18766/api/v2/covered-repositories?limit=1&offset=0' -o raw-403.txt
```

The body of `raw-403.txt` (everything after the blank line) is this file.
`tail -c 192 raw-403.txt | cmp - covered-repositories-403.json` reported no difference.

## Redactions

None were needed.
The answer echoes no Authorization header, cookie or token.
The host is `127.0.0.1`.
`person@example.com` is a placeholder person made for this capture.
The token appears as `<token>`.
