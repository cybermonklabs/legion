# covered-repositories-page1.json

The first of two pages that Dispatch answered on `GET /api/v2/covered-repositories?limit=1&offset=0`, read with a verified service-account token, on a database seeded with two projects and their default repositories, and two pull request heads.

- **What the file holds:** the answer's body alone, byte for byte (65 bytes, the trailing newline included, which is the `Content-Length`).
  The status line and the headers are below, as curl printed them (curl printed CRLF line ends; this note drops the CR).
- **Build:** `envoy-dispatch` built from cybermonklabs/legion#6989's head `ef98b5a8b0430caa72fb4cf3738b55504d9a89b7`.
  The pull request was still open at 2026-12-07T11:14:48Z, so the build is of that head, not of `main`.
  The binary's sha256 was `a840be841c624db55bdc368e16331c588a415d93e4bee5ee56244d8b6d3cc433`.
- **Captured:** 2026-12-07T11:21:55Z (the `date -u +%FT%TZ` printed before and after the curl).

## The answer's status line and headers

```
HTTP/1.1 200 OK
Cache-Control: private, no-cache
Content-Type: application/json
Etag: "731eed0245f015b3dd1bd67ce15573f984a343b170469213279fe4a26a355430"
Vary: Accept-Encoding
Vary: Dispatch-Trees
X-Content-Type-Options: nosniff
Date: Mon, 07 Dec 2026 11:21:55 GMT
Content-Length: 65
```

## The capture command

`sa.hdr` holds the single line `Authorization: Bearer <token>`. `<token>` is the service-account token that `dev-oidc-issuer` wrote (setup, step 4).

```sh
curl -sS -i -H @sa.hdr 'http://127.0.0.1:18766/api/v2/covered-repositories?limit=1&offset=0' -o raw-page1.txt
```

The body of `raw-page1.txt` (everything after the blank line) is this file.
`tail -c 65 raw-page1.txt | cmp - covered-repositories-page1.json` reported no difference.

## Setup, as run

`$TMPDIR` is the pod's scratch directory, and `$d` is the directory that `mktemp -d "$TMPDIR/covrepo.XXXXXX"` made.

1. Read the state of the pull request, then clone the repository and check out the head (11:14:48Z):

   ```sh
   gh pr view 6989 -R cybermonklabs/legion --json state,mergedAt,headRefOid,mergeCommit,baseRefName,title
   # {"state":"OPEN","mergedAt":null,"headRefOid":"ef98b5a8b0430caa72fb4cf3738b55504d9a89b7",...}
   cd "$d" && git clone -q --filter=blob:none https://github.com/cybermonklabs/legion legion && cd legion \
     && git fetch -q origin pull/6989/head && git checkout -q ef98b5a8b0430caa72fb4cf3738b55504d9a89b7
   ```

2. Build both programs from `packages/envoy`.
   The `envoy-dispatch` build ran from 11:17:28Z to 11:20:15Z, and the `dev-oidc-issuer` build from 11:20:21Z to 11:20:31Z:

   ```sh
   go build -p 1 -o "$TMPDIR/intake-fix/envoy-dispatch" ./cmd/dispatch
   go build -p 1 -o "$d/bin/dev-oidc-issuer" ./cmd/dev-oidc-issuer
   ```

3. Make a database of its own on the server that `LEGION_TEST_PG_DSN` names, which takes no password (the command finished by 11:19:18Z):

   ```sh
   createdb -h 127.0.0.1 -p 5433 -U legion_test e2e_covrepo_1796642358
   ```

4. Start the service-account token issuer.
   `cmd/dev-oidc-issuer` is the repository's local stand-in for a cluster's ServiceAccount issuer.
   It writes a token of the subject for the audience `dispatch` to the file:

   ```sh
   mkdir -p "$d/run/home" "$d/run/web"
   env -i PATH=/usr/bin:/bin HOME="$d/run/home" "$d/bin/dev-oidc-issuer" \
     --token dispatch=system:serviceaccount:intake:intake-processor="$d/run/sa-token"
   # dev-oidc-issuer: issuer listening url=http://127.0.0.1:59909
   ```

5. Start Dispatch with only the settings it needs.
   People sign in through the header identity of tests and local harnesses.
   The service-account tokens verify against the issuer from step 4.
   NATS is off.
   `DISPATCH_AGENT_TOKEN` must be set for the boot to go on: without it, the boot stopped with `DISPATCH_AGENT_TOKEN required`.
   Here it is a random throwaway value.

   ```sh
   env -i PATH=/usr/bin:/bin \
     HOME="$d/run/home" XDG_CONFIG_HOME="$d/run/home" XDG_DATA_HOME="$d/run/home" \
     DATABASE_URL='postgres://legion_test@127.0.0.1:5433/e2e_covrepo_1796642358?sslmode=disable' \
     DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
     DISPATCH_AGENT_TOKEN='<shared token>' \
     DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=18766 DISPATCH_WEB_DIST="$d/run/web" \
     DISPATCH_NATS_DISABLED=1 \
     DISPATCH_OIDC_ISSUER=http://127.0.0.1:59909 DISPATCH_OIDC_AUDIENCE=dispatch \
     "$TMPDIR/intake-fix/envoy-dispatch"
   # dispatch: verifying service-account tokens issuer=http://127.0.0.1:59909 audience=dispatch
   # oidc: discovered the issuer issuer=http://127.0.0.1:59909
   # dispatch: listening addr=127.0.0.1:18766 since_start_ms=5920   (logged at 11:21:04.434Z)
   printf 'Authorization: Bearer %s' "$(cat "$d/run/sa-token")" > sa.hdr
   curl -sS -H @sa.hdr http://127.0.0.1:18766/api/v1/whoami
   # {"cut":null,"kind":"agent","owner":null,"project":null,"scopes":[],"service":"system:serviceaccount:intake:intake-processor","session":null,"sign_in_required":false}
   ```

6. Seed the database, after the empty capture (`covered-repositories-empty.json`).
   The projects were made at 11:21:45Z and the heads at 11:21:50Z.
   Both heads name repositories that a project already has as its default, and `Acme/Beta` folds to lower case, so the set holds two repositories:

   ```sh
   for p in ALPHA:Alpha:acme/alpha BETA:Beta:acme/beta; do key=${p%%:*}; rest=${p#*:}; name=${rest%%:*}; repo=${rest#*:}
     curl -sS -w ' -> %{http_code}\n' -H 'X-Dispatch-User: person@example.com' -H 'Content-Type: application/json' \
       -X POST http://127.0.0.1:18766/api/v1/projects -d "{\"key\":\"$key\",\"name\":\"$name\"}"
     curl -sS -w ' -> %{http_code}\n' -H 'X-Dispatch-User: person@example.com' -H 'Content-Type: application/json' \
       -X PUT "http://127.0.0.1:18766/api/v1/projects/$key/default-repository" -d "{\"repo\":\"$repo\"}"
   done
   # ALPHA -> 201, {"project":"ALPHA","repo":"acme/alpha"} -> 200; BETA -> 201, {"project":"BETA","repo":"acme/beta"} -> 200
   psql -X -h 127.0.0.1 -p 5433 -U legion_test -d e2e_covrepo_1796642358 -c "insert into pull_request_heads (repo, number, head_sha, state) values ('acme/alpha', 1, repeat('a', 40), 'open'), ('Acme/Beta', 2, repeat('b', 40), 'merged')"
   # INSERT 0 2
   ```

## Redactions

None were needed.
The answer echoes no Authorization header, cookie or token.
The only host is the loopback address `127.0.0.1`, on ports the run picked for itself.
Every name is a placeholder made for this capture: `acme/alpha`, `acme/beta`, the projects `ALPHA` and `BETA`, `person@example.com`, and the subject `system:serviceaccount:intake:intake-processor`.
Each token (the service-account token and the shared token) appears as `<token>` or `<shared token>`.
