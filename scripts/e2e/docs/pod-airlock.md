# pod-airlock.sh

`pod-airlock.sh` drives the path a pod's gh calls take through the secrets broker, on the broker's local stack with the stand-in GitHub answering GitHub's own names.

It starts `packages/envoy/scripts/dev-airlock.sh` with `DEV_AIRLOCK_PROXIED_GITHUB=1` and `DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME=5m30s`.
Two brokers then sit behind one API front and one proxy front, and the `github-tls` stand answers `github.com`, `api.github.com` and `uploads.github.com` on 127.0.0.7:443.
The script points those three names at that address in `/etc/hosts` and adds the stands' authority to the system store.
So a direct call and a call through the brokers reach one stand, and nothing leaves the machine.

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

- `c4`: every gh call of a 100-second run exits 0, and each broker mints the scope's token again within about a minute of its first.
  A token lasts 5m30s, and a broker serves a scope's token only while 5 minutes of it remain, so calls that span 100 seconds make each broker mint twice.

## How it fails

The script exits 0 when every check passed and 1 when one failed.
It exits 2, before it changes anything, anywhere but a GitHub-hosted runner.
It exits 3, UNKNOWN, when the stack never came up or a step every check rests on could not be taken, such as gh's download or `sudo`.

`c3` fails against a stand whose credential check is removed: the stand then answers the placeholder 200, so gh exits 0.

## Where it runs

It runs on a GitHub-hosted runner alone, where `GITHUB_ACTIONS=true` and `RUNNER_ENVIRONMENT=github-hosted`:

```sh
gh workflow run e2e.yaml --ref <branch> -f script=pod-airlock
```

For the run, every process on the machine that calls GitHub reaches the stand, under an authority the machine trusts, and the stand-in service keeps the token that process sends.
A hosted runner is a fresh machine with no credential but the job's, and is thrown away after it.

It needs `sudo`, and its exit trap restores each change it makes:
it sets `net.ipv4.ip_unprivileged_port_start` to 443, since every stand a kind binds listens on port 443;
it appends the three names to `/etc/hosts`;
and it adds the stands' authority to the system store.

It installs gh 2.98.0, the worker image's `ARG GH_TOOL`, from cli/cli's release archive held to its sha256, before GitHub's names point at the stand.

It needs bash, go, git, curl, jq, psql and setsid, and a PostgreSQL server that `DEV_BROKER_POSTGRES_URL` or `LEGION_TEST_PG_DSN` names.

## Evidence

`POD_AIRLOCK_EVIDENCE` (default a fresh directory under `TMPDIR`, printed) keeps the transcript, each check's observations, both brokers' logs, the stack's log and the stand's calls.
No file there holds a token: the stand's calls (`/calls/github`) name each credential by its SHA-256, and the brokers mask every placeholder.
The stand-in service under the stand keeps each request's headers whole, `Authorization` among them, at `GET <records URL>/records/<stand>` on loopback, and the proof copies none of that into the evidence.
