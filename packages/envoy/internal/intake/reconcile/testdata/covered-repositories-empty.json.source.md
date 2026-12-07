# covered-repositories-empty.json

Dispatch's answer on `GET /api/v2/covered-repositories?limit=1&offset=0` on an unseeded database: a 200 with an empty list.
It was read with a verified service-account token.

- **What the file holds:** the answer's body alone, byte for byte (44 bytes, the trailing newline included, which is the `Content-Length`).
  The status line and the headers are below, as curl printed them (curl printed CRLF line ends; this note drops the CR).
- **Build:** `envoy-dispatch` built from cybermonklabs/legion#6989's head `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7`.
  The pull request was still open at 2026-12-07T11:14:48Z.
  The binary's sha256 was `a840be841c624db55bdc368e16331c588a415d93e4bee5ee56244d8b6d3cc433`.
- **Captured:** 2026-12-07T11:21:36Z (the `date -u +%FT%TZ` printed before and after the curl).
- **Setup:** steps 1 to 5 of `covered-repositories-page1.json.source.md`, on the database `e2e_covrepo_1796642358`.
  The database was freshly created and migrated by the server's own boot.
  This capture was taken before step 6 seeded anything.
  Just before it, at 2026-12-07T11:21:31Z, the database held no rows in either table that the route reads:

  ```sh
  psql -X -A -t -h 127.0.0.1 -p 5433 -U legion_test -d e2e_covrepo_1796642358 -c "select 'projects', count(*) from projects union all select 'heads', count(*) from pull_request_heads"
  # projects|0
  # heads|0
  ```

## The answer's status line and headers

```
HTTP/1.1 200 OK
Cache-Control: private, no-cache
Content-Type: application/json
Etag: "6b55af3ac59d4bc7e6d86ac6271d9b2f72f0fe55a01b9aac2ae076132242cdb1"
Vary: Accept-Encoding
Vary: Dispatch-Trees
X-Content-Type-Options: nosniff
Date: Mon, 07 Dec 2026 11:21:36 GMT
Content-Length: 44
```

## The capture command

`sa.hdr` holds the single line `Authorization: Bearer <token>`. `<token>` is the service-account token that `dev-oidc-issuer` wrote for `system:serviceaccount:intake:intake-processor` and the audience `dispatch`.

```sh
curl -sS -i -H @sa.hdr 'http://127.0.0.1:18766/api/v2/covered-repositories?limit=1&offset=0' -o raw-empty.txt
```

The body of `raw-empty.txt` (everything after the blank line) is this file.
`tail -c 44 raw-empty.txt | cmp - covered-repositories-empty.json` reported no difference.

## Redactions

None were needed.
The answer echoes no Authorization header, cookie or token.
The host is `127.0.0.1`.
The token appears as `<token>`.
