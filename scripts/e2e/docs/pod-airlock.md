# pod-airlock.sh

`pod-airlock.sh` drives the path a pod's gh calls take through the secrets broker, on the broker's local stack with the stand-in GitHub answering GitHub's own names.

It starts `packages/envoy/scripts/dev-airlock.sh` with `DEV_AIRLOCK_PROXIED_GITHUB=1` and `DEV_AIRLOCK_GITHUB_TOKEN_LIFETIME=5m30s`.
Two brokers then sit behind one API front and one proxy front, and the `github-tls` stand answers `github.com`, `api.github.com` and `uploads.github.com` on 127.0.0.7:443.
The script points those three names at that address in `/etc/hosts` and adds the stands' authority to the system store.
So a direct call and a call through the brokers reach one stand, and nothing leaves the machine.

The stack's `POD_GITHUB_WRITE` profile is a pod's own GitHub profile, as `GITHUB_WRITE` is a deployment's:
a value token of `GITHUB_WRITE`'s permissions on each of the owners `acme`, `globex` and `initech`, asked for by the service the pod session enrols as.

## The roles

The p checks drive the roles of three issue pods, `a` (LEGION-301), `b` (LEGION-302) and `c` (LEGION-303), each an implementer.
The daemon's own writer makes each role's gh files and launch environment:
`TestPodAirlockProjection` (`packages/daemon/internal/runtime/sandbox/pod_airlock_live_test.go`, built with `-tags e2e`) launches the role under the `github_airlock` switch's implement profile `POD_GITHUB_WRITE`,
refreshes its gh files with `writeSlotCredential` over leases the implement App's key mints at the stand,
and lays them out under the role's own directory as its pod projects them, with the role's launch environment beside them.

Each role enrols a session of its own in a slot of the stack's pod (`dev-airlock-stands enroll-pod`), as the daemon enrols each role, and runs that session's renewer, as the shim runs one.
The role's keeper is the compiled `legion gh-airlock keep --once`.
Each `legion gh` runs below a stand-in of the role's worker shim, on whose standard error, a pipe, it writes its `legion_gh_calls` line with `route`, `marked` and `armed`.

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

- `p1`: role a's keeper releases its owner's grant.
  The mirror holds the grant's id and an end equal, to the second, to the one `agent-secrets self` prints, and records the attempt `ok`.
  Roles b and c are held to the same at `p3c` and `p7b`.

- `p2`: a's `legion gh api repos/acme/widget` exits 0 on the `airlock` route.
  A broker's call line names that read, under a's enrollment and grant, with its upstream status,
  and the stand recorded it under a scope token a broker minted, neither a's placeholder nor a's lease.

- `p3`: once each broker's scope token is past the 30 seconds it is served for, a reads four times, each read a connection of its own, so the front alternates the brokers.
  The stand sees one token of each broker, under each one charged 200 and then 304s, and every validator it was sent is one it gave that very token.
  Each broker's line of a later read says `cache=revalidated`, `upstream_status=304`.

- `p3b`, the rotation: once those tokens are past their 30 seconds, a's next four reads hold `p3` again, each under a token newer than `p3`'s.

- `p3c`: b's first release, within those tokens' 30 seconds, logs `reason=release-cache` on a broker.

- `p3d`, the share across pods: b's two reads, one through each broker, are each a 304 at the stand under `p3b`'s tokens, and `cache=revalidated`, `upstream_status=304` on that broker's line.
  Its control re-renders b's files for `acme/widget` and `acme/other`, so b's keeper releases a grant of another scope:
  the same two reads must then fail the check with a charged 200 under a token of the new scope.

- `p4`: a's read of a job's log follows the 302 to S directly.
  S answers it, no broker logged a call to S's address, and a broker logged the log's API read with `upstream_status=302`.

- `p5`, the rollback: a's files re-rendered by a daemon restarted with the switch removed carry no marker.
  One keeper tick takes the owner out of the mirror, and a's read goes direct (`route` `direct`, `marked` false, `armed` true) under its projection's lease, with no broker line.

- `p6`: b's `legion gh auth token` and `gh auth status --show-token` print its projection's lease,
  and `gh repo clone acme/widget` clones with no broker line for `github.com`.

- `p7`: b's files are re-rendered, as the daemon's refresh tick does, and both brokers are stopped (the stack's brokers' drill).
  b's read then exits 0 on `direct-fallback` under its fresh lease.
  Once they are started again, b's next read is on the `airlock` route and a broker's line names it.

- `p7b`: role c, enrolled before the brokers stop.
  Its keeper's first attempt records `failed`, and its read exits 0 on `direct-fallback` with `armed` true in under 2 seconds.
  Once the brokers are back, its keeper's next attempt is `ok` and its read goes through the airlock.

- `p8`: a's key directory is a 1 MiB tmpfs.
  Its files are re-rendered for three owners (`acme`, `globex`, `initech`), and its keeper's ticks under `--ttl 70m --renew-before 69m` release each owner,
  renew `globex`'s and `initech`'s grants a minute later by successors that end later, and release `acme`'s again for a changed target set.
  Every tick exits 0, the directory uses at most 16 KiB and holds no capture's directory, and `agent-secrets self` still answers.

- `p9`, the control of `p2`: a's `acme` release taken out of its mirror by hand.
  `legion gh` still exits 0, on `direct-fallback`, and `p2`'s check of a broker's line must fail for that read,
  so `p2` reads the broker, not the route the relay reports about itself.

## How it fails

The script exits 0 when every check passed and 1 when one failed.
It exits 2, before it changes anything, anywhere but a GitHub-hosted runner.
It exits 3, UNKNOWN, when the stack never came up or a step every check rests on could not be taken, such as gh's download or `sudo`.
When the stack never came up, it first writes every listener on port 443, with its process (`sudo ss -ltnp 'sport = :443'`), to `listeners-443.txt` in the evidence and to standard error, so a stand that could not bind its address names what held it.

`c3` fails against a stand whose credential check is removed: the stand then answers the placeholder 200, so gh exits 0.

Each p check fails with the first property it found missing, named in its `FAIL` line, and its observations say what the role, the brokers and the stand saw:

- `p1`, `p3c` and `p7b` fail when the keeper exits non-zero, its latest attempt is not `ok`, the session's live grants do not name the mirror's grant, or the two ends differ.

- `p2` fails when the read exits non-zero or is not on the `airlock` route, when no broker logged one call line under the role's enrollment and grant, or when the stand recorded the read under the role's lease, its placeholder, or a token no broker logged minting.

- `p3`, `p3b` and `p3d` fail when the reads are not one token of each broker, when the stand was sent a validator it never gave that token, or when a broker's line of a repeat read is not `cache=revalidated`, `upstream_status=304`.
  `p3` fails against a relay that keeps its own cache on for airlock requests, the mutant each change to the relay's cache is checked against.

- `p3d` also fails when its control passes or fails for any other reason than a charged 200 under a token of the new scope: then the check cannot tell a shared token from another.

- `p4` fails when S was not sent the log's GET once, or a broker logged a call to S.

- `p5` fails when a marker survives the rollback, the mirror still holds the owner, or the read is not direct under the lease.

- `p6` fails when the token printed is not the lease, or the clone fails or went through a broker.

- `p7` fails when the read with both brokers stopped is not `direct-fallback` under the lease, or the read after their restart is not through the airlock.

- `p8` fails when a tick exits non-zero, an owner is not released, a renewal is not a later successor, the target change is not followed, or the key directory grows past 16 KiB or keeps a capture's directory.

- `p9` fails when the read is not `direct-fallback`, or when `p2`'s check holds for a read that went direct.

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
it adds the stands' authority to the system store;
and it mounts a 1 MiB tmpfs at role a's key directory.

It installs gh 2.98.0, the worker image's `ARG GH_TOOL`, from cli/cli's release archive held to its sha256, and builds `legion` and the projection driver (`go test -c -tags e2e`), all before GitHub's names point at the stand.

It needs bash, go, git, curl, jq, psql and setsid, and a PostgreSQL server that `DEV_BROKER_POSTGRES_URL` or `LEGION_TEST_PG_DSN` names.

## Evidence

`POD_AIRLOCK_EVIDENCE` (default a fresh directory under `TMPDIR`, printed) keeps the transcript, each check's observations, both brokers' logs, the stack's log, the stand's calls,
each role's call lines (`calls-<role>.jsonl`), keeper logs (`keeper-<role>.log`), renewer logs and renders (`render-<n>-<role>.log`), and the builds' log.
No file there holds a token: the stand's calls (`/calls/github`) name each credential by its SHA-256, and the brokers mask every placeholder.
Each role's gh files, mirror and key directory, and each call's own output, stay in the work directory, which the exit trap removes.
The stand-in service under the stand keeps each request's headers whole, `Authorization` among them, at `GET <records URL>/records/<stand>` on loopback, and the proof copies none of that into the evidence.
