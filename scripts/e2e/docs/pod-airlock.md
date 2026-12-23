# pod-airlock.sh

`pod-airlock.sh` drives the path a pod's gh calls take through the secrets broker, on the broker's local stack with the stand-in GitHub answering GitHub's own names.

It starts `packages/envoy/scripts/dev-airlock.sh` with `DEV_AIRLOCK_PROXIED_GITHUB=1`, `DEV_AIRLOCK_EPHEMERAL_PORTS=1` and `DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME=5m04s`.
Two brokers sit behind one API front and one proxy front.
The `github-tls` stand answers `github.com`, `api.github.com` and `uploads.github.com` on an unprivileged port at 127.0.0.7.
The brokers still check CONNECT and Host on port 443.
Only the final dial uses the stand's assigned port.
The direct clients read the same address from `stands.json` and pin it with `curl --connect-to` and Git's `http.curloptResolve`.
They trust the stand's CA for that call only.

The stack's `POD_GITHUB_WRITE` profile is a pod's own GitHub profile, as `GITHUB_WRITE` is a deployment's:
a value token of `GITHUB_WRITE`'s permissions on the owner `acme`, asked for by the service the pod session enrols as.

## The checks

Each check prints `== <name>`, then what it observed, then `ok <name>` or `FAIL <name>: <why>`.

- `c1`: the stand serves git (an `ls-remote` of `acme/widget` over smart HTTP) and the REST read of `repos/acme/widget` only to a token it minted, and refuses a token it never minted and no token.
  It answers a job's log as GitHub does: 403 to a token of `contents` alone, and 302 to a token of `actions` at read.
  The log redirects to S by its address, which answers there directly.

- `c2`, the control on today's path: `agent-secrets POD_GITHUB_WRITE=GH_TOKEN --target acme/widget -- gh api repos/acme/widget` exits 0.
  A broker's call line names that read with its upstream status, and the stand recorded a token it minted, never the placeholder.

- `c3`, a control: the same placeholder sent straight to `api.github.com`, with no proxy, draws the stand's 401.
  The stand records it under the placeholder's SHA-256 as no token it minted.

- `c4`: every gh call of an 18-second run exits 0, and each broker mints the scope's token again within a minute of its first.
  A token lasts 5m04s, and a broker serves a scope's token only while 5 minutes of it remain.
  The proxy front hands each new connection to the next broker, so each broker's calls are 6 seconds apart, and each of its later calls needs a new token.

## How it fails

The script exits 0 when every check passed and 1 when one failed.
It exits 3 if the stack cannot start.

`c3` fails against a stand whose credential check is removed: the stand then answers the placeholder 200, so the direct read succeeds.

## Where it runs

Run `bazel test //scripts:pod_airlock_test` on Linux.
Bazel supplies the six broker programs, gh, jq, psql and a PostgreSQL service.

The kernel assigns the stands' listening ports.
No process needs permission to bind port 443, `sudo`, `unshare` or a system-wide certificate update.

## Evidence

`POD_AIRLOCK_EVIDENCE` (default a fresh directory under `TMPDIR`, printed) keeps the transcript, each check's observations, both brokers' logs, the stack's log and the stand's calls.
No file there holds a token: the stand's calls (`/calls/github`) name each credential by its SHA-256, and the brokers mask every placeholder.
The stand-in service under the stand keeps each request's headers whole, `Authorization` among them, at `GET <records URL>/records/<stand>` on loopback, and the proof copies none of that into the evidence.
