# results-many-heads.sh

- `results-many-heads.sh`

  the default results read, `GET /api/v1/issues/{key}/results` as the packaged `dispatch results` command makes it, compares every open pull-request head of a large issue inside the client's 60 s bound, driven through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own, the e2e harness's fake Envoy and fake GitHub, the head's real Envoy listener, through which the head's CI reaches Dispatch's CI record, and a capturing proxy between the command and the server:
  the head answers what the baseline answers with no delay, in full, brief, JSON, `--at` and the v2 checks route;
  with a control delay on each commit-pulls request the baseline times out and the head answers whole;
  three released clients read the head as they read the baseline;
  a failed GitHub discovery of a result's pull requests reads not known for `read_failed` at the head, never `other_commit` and never a pass of a narrowed comparison, and names no linked repository whose discoveries all answered, in the full, brief and JSON reads, while a read at an open head answers as the baseline's;
  the head's packed client prints such a check's pass with the cause first and the heads Dispatch knows, where the released 21.104.0 prints its tally alone;
  one read asks GitHub each dependency key once;
  every credential class a process reaches without a broker or an OIDC issuer is answered at the head as at the baseline;
  the default read and Delivery read a pull request's whole history where GitHub lists its newest 250 commits alone, inside the client's bound at a measured history latency, with the cause of each check whose answer rests on a read that did not answer (by its pass, a result, a subject of its pass or its CI) written at Info on its own request, beside a prior build that counts the cut list whole and a build before that walks the history one page at a time;
  Delivery's intake reads a history of 9,999 commits whole inside its own 40 s deadline at that latency, two compare pages at a time, beside the build before, which asks them one at a time and leaves the row incomplete;
  a GitHub that never answers one route of the read, at production's timeouts, leaves the read not known with its cause inside 50 s, beside the build before, which waits out a commit's pull requests, a pull request's read, the compares and the repositories' reads past the client's bound;
  and a cold read of the large issue at production's latency, on each GitHub route `productionLatency` names and, through the delay proxy by default, on its database, ends 10 s inside the client's bound with its time, statements, GitHub calls and calls in flight recorded, beside the prior build's, which does not

- `results-many-heads-history.sh`

  the history cells, the never-answering cells and the cold-read cells of `results-many-heads.sh` alone ([its own document](./results-many-heads-history.md))

```sh
# On any Linux host with the tools below, after `bun install --frozen-lockfile` at the checkout's root:
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_PRIOR=<commit>] \
  [RESULTS_MANY_HEADS_BEFORE=<commit>] [RESULTS_MANY_HEADS_CELLS=<id,...>] \
  [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] \
  [RESULTS_MANY_HEADS_PG_DELAY=on|off] \
  bash scripts/e2e/results-many-heads.sh     # → "results many heads e2e: PASS in <n>s (evidence: <dir>)", exit 0

# One cell in an issue pod, as iteration, on a database of the pod's PostgreSQL server:
DATABASE_URL="$LEGION_TEST_PG_DSN" RESULTS_MANY_HEADS_CELLS=c9e-a10-head bash scripts/e2e/results-many-heads.sh

# The cold read after expiry in an issue pod, then the same with no delay proxy, which must fail its statement-cost judge:
DATABASE_URL="$LEGION_TEST_PG_DSN" RESULTS_MANY_HEADS_CELLS=c9l-expired-read-head bash scripts/e2e/results-many-heads.sh
DATABASE_URL="$LEGION_TEST_PG_DSN" RESULTS_MANY_HEADS_CELLS=c9l-expired-read-head RESULTS_MANY_HEADS_PG_DELAY=off \
  bash scripts/e2e/results-many-heads.sh     # → "FAIL c9l-expired-read-head: its statements cost … under 3 ms …", exit 1
```

Record the checkout's commit with the result.
Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `git`, `tar`, `jq`, `nproc`, `sha256sum`, `base64`.
Cases: `c1`, `c2`, `c3`, `c4`, `c5a`, `c5b`, `c5b2`, `c5c`, `c5d`, `c5e`, `c5f`, `c5g`, `c5h`, `c5i`, `c5j`, `c6`, `c7`, `c9a`, `c9b`, `c9c`, `c9d`, `c9e`, `c9f`, `c9g`, `c9h`, `c9i`, `c9j`, `c9k`, `c9l`, `c9m`, `c9n`, `c9o`, `c9q`, `c9r`.
Every invocation fetches the baseline and each required prior or before commit by name from the checkout's origin, builds them into the `bin` directory of its own fresh work directory, and packs the checkout's client into that directory's `pack`.
It reaches the npm registry for the released clients a chosen cell reads, and starts no container.
A whole run builds four servers and the head's supporting binaries, packs the head's client, seeds three times (the third seed the head's cold read of the large issue) and makes about a hundred and fifty cold reads, so run it whole on a Linux host, not in an issue pod.
An issue pod runs one cell at a time through `RESULTS_MANY_HEADS_CELLS`, as iteration and never as the check: every invocation rebuilds its required servers and supporting binaries and repacks the client, even when the checkout is unchanged.
Those builds may pass three minutes; a cell whose own run passes three minutes runs on a Linux host instead.
No invocation takes a server binary or the head's packed client from an earlier run, including when `RESULTS_MANY_HEADS_CACHE_DIR` is inherited, so each server's SHA-256 and the head client's integrity that `provenance.json` records are of what that invocation built or packed from its named source.
Its Go builds use Go's build and module caches as the caller's environment sets them, or Go's defaults, and the run never empties them, so a rebuild of unchanged source can take less time while each server and supporting binary is still built into the invocation's own work directory.
The run prints how long the builds, the clients, each seed and each cell took as each ends, and `timings.txt` in the evidence directory records the same times.
The proof holds the head's whole answer to the answer of one frozen baseline commit, and that baseline's timeout under the control delay is its negative control, which no later commit can keep, so the first intended change to the results answer would fail a run of `main` for a change that is no defect.
The wall times are the runner's, and the evidence records its CPU count.

## What it proves

It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) on the wire, through the packaged client a reader runs:
the head's answer to an issue with ten open pull requests in three repositories, whose six history checks hold 630 results at 516 commits, equals the baseline's undelayed answer, every `before_merge` check names each of the ten heads as a subject, and nothing is cut.
It also proves what the head answers where GitHub fails it:
a failed discovery of a result's pull requests leaves the check not known in the full, `--brief` and `--json` reads, while a read `--at` an open head, which the failure does not reach, answers as the baseline's does under the same fault (cell 5i); a failure the baseline already answers as not known, a failed compare, stays that way in `--json` (cell 5d), while a failed check-runs read, which a head that reads CI from Dispatch's CI record never makes, leaves the head's answer the undelayed oracle's (cell 5e).
Cell 5h proves the words the head's client prints for that answer beside a released client's.
The once-per-key gate proves that one read asks GitHub for each dependency key once, by the fake GitHub's own counts.
The history cells (9a to 9j and 9q) prove the history read of `delivery/commit_history.go` on the same wire and through Delivery's intake and reconcile: a pull request whose commits GitHub lists only the newest 250 of is attributed from its whole history, a results read asks its compare pages side by side inside its deadline, Delivery's intake reads a history of 9,999 commits inside its own deadline two compare pages at a time (9q), and each check a planted failure leaves not known names its cause on its own request, a failed installation lookup or token mint of a linked repository among them, which leaves every check that rests on no read it reached as the oracle's.
The never-answering cells (9m) prove that where GitHub never answers one route of a history read or a head's check runs (three routes: a history's commit list or compare pages, a head's check runs), at production's timeouts, the read answers inside 50 s, not known where that route could change a check, with the cause on its own request; cells 9n and 9o plant a rate limit on a history's commit list and a failed read of a pull request read again; and the one-timeout cells (9r) prove that where GitHub holds the first request of one of the read's other routes until the client's own 20 s ends it (a commit's pull requests, a pull request read again as unproven or for its time of merge, the holds compare, the own repository's read), the read answers inside 50 s, not known where that route could change a check, with the cause on its own request.
The cold-read cells (9k and 9l) prove the whole default read of that issue, its answer phase included, at production's latency on each GitHub route `productionLatency` names and, through the delay proxy by default, on the database: the first read after a deploy, which also reads again 41 merged rows credited by title, and a read after the records of the read before expired each end at least 10 s inside the client's 60 s, beside the prior build's first read, which does not.

The delay of cells 3, 4 and 6 is 130 ms on each commit-pulls request, which the fake GitHub holds.
It is a stated control, not a measured GitHub latency:
the baseline asks for 486 historical commits one at a time, so 130 ms each is past the client's 60 s on its own, while the head asks up to 32 at a time, the most one read takes of the process's results calls.
Each delayed cell's notes and `summary.md` say so.

The history cells' fake GitHub serves each history call (a pull request's commit pages, its read and its history's compare pages) at 1,370 ms in cells 9a, 9b, 9c and 9q: the slowest compare page timed from an issue pod for pull request 10241 of cybermonklabs/legion, whose 6,829 commits are 28 compare pages, timed at 0.87 to 1.37 s a page.
Only the history routes are slowed there, as only theirs was measured; every other read keeps its own cost and is timed at no measured latency in those cells.

The cold-read cells' fake GitHub serves production's latency on each route `productionLatency` names (`results-many-heads.ts`): a commit's pull requests at 750 ms, the median timed on 2026-12-21 at 32 calls at once, and every tenth of them at 1,200 ms, the slowest tenth then; each history call at 1,370 ms; and a pull request's read, a head's check runs, the branch and holds compares and the repository's read at 750 ms, a stated value no measurement gives.
It answers the App's own calls at once: a repository's installation lookup, which a fresh server makes before its first token for that repository, and an installation's token mint, where no earlier call of the process minted one.
Where `RESULTS_MANY_HEADS_PG_DELAY` is `on`, the default, their server reads its database through the delay proxy ([`lib/pg-delay-proxy.ts`](#the-delay-proxy)), so a statement costs about the 3.5 ms production's did on 2026-12-21 (29,902 ms over 8,532 statements).

The never-answering and one-timeout cells' servers keep production's GitHub settings: each try of a call ends at `githubapp.RequestTimeout`, 20 s, at the latest (a check runs' read at its own 10 s, and at the head the read's 40 s history deadline may end a history read sooner), and a page of a list or a pull request's read takes three tries, so a read that waits each one out costs 63 s, past the client's 60 s.
The never-answering cells' fake GitHub holds each request of the route it never answers until its caller goes away, however long that is; the one-timeout cells' fake holds only the route's first request so, and answers a page's two retries 502.

## Inputs

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1` ([`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer), whose role may create databases.
  The run creates up to four databases of its own there, `results_many_heads_<tag>_seed`, `results_many_heads_<tag>_prior` (where a chosen cell starts from the prior build's writes), `results_many_heads_<tag>_read` (where a cold-read cell is chosen) and `results_many_heads_<tag>_cell`, through [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `run_database_url`, and drops them when it passes; a failed run keeps those it created and names them.

- `RESULTS_MANY_HEADS_BASELINE` — `f6e969538d9747d457ad3cf40e39593b7e7e07c6`

  the commit the baseline server is built from, fetched by name from the checkout's origin into a repository under the work directory, so the checkout's own clone takes no object of it.
  The default is a `main` whose results read fetches the pull requests of its historical commits one at a time (its `api/results_comparison.go` reads each result's commit through in turn):
  it is the read whose timeout the head repairs, and its undelayed answer is the oracle every head answer is held to.

- `RESULTS_MANY_HEADS_PRIOR` — `8e79a10179f1c7ecc5bdb72e02010c3f33810ec3`

  the commit the prior server is built from, as the baseline is.
  The default is a `main` that reads each page of a commit's pull requests within the 1 MiB a read takes by default (its `githubapp.ListCommitPullRequests`) and counts a pull request's commit list whole where GitHub cuts it at the newest 250 commits (its `fetchCommitMessagesWithToken` reads the list alone), which the history cells' controls hold the head beside.
  A run whose chosen cells need no prior build builds none.

- `RESULTS_MANY_HEADS_BEFORE` — `414408504cf30abd606e70c350baac1ca2f548f0`

  the commit the build before is built from, as the baseline is.
  The default is the change's head before the read's history deadline and the side-by-side compare pages: it reads a history's commit list and its compare pages, the compare pages one at a time, under a 40 s history deadline of its own, in a results read and in Delivery's intake alike, ends a head's check runs' read at 10 s, and waits out every try of each other GitHub read; 9a's and 9b's controls and 9q's control hold the head beside it.
  A run whose chosen cells need no build before builds none.

- `RESULTS_MANY_HEADS_CELLS` — unset

  the cells the run runs, comma-separated, each an id whole or a prefix ending in `*` (`c9*` is every history cell, every never-answering cell, every one-timeout cell and the three cold-read cells), beside the cells each one is judged against (its oracle, its base or the prior cell it stands beside); unset, every cell.
  A name that chooses no cell stops the run at its prerequisites.
  The released clients a chosen cell reads are the only ones downloaded, and cell 8 runs only the negative controls whose input cells ran.

- `RESULTS_MANY_HEADS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`, kept and printed

  where the run writes its evidence (below)

- `RESULTS_MANY_HEADS_PG_DELAY` — `on`

  whether a cold-read cell's server reads its database through the delay proxy (`on`) or directly (`off`).
  `off` is the negative control of the cells' judge of a statement's cost, which a read on the database directly fails where its own statements cost under 3.0 ms each; `calibration.json`'s `statement_ms` is the seed read's measure of that cost on this runner.

- `RESULTS_MANY_HEADS_DISPATCH_PORT`, `RESULTS_MANY_HEADS_PROXY_PORT`, `RESULTS_MANY_HEADS_ENVOY_PORT`, `RESULTS_MANY_HEADS_GITHUB_PORT` and `RESULTS_MANY_HEADS_PG_PROXY_PORT` — unset: the run holds them

  Unset, every stack's server serves on one port a [`lib/held-port.py`](lib/held-port.md) keeper holds for the whole run (`DISPATCH_LISTEN_FD`), so the seed's and each cell's server have the same URL, and each stack's proxy, fake Envoy and fake GitHub, and the delay proxy of a stack that has one, bind port 0 and report the port they got ([`lib/report-port.sh`](lib/report-port.md)); `stack.json` names the URL of the server, the proxy, the fake GitHub, the delay proxy (`pg_proxy_url`) and, in a stack of the head build, the listener (`listener_url`).
  Set, a port is used as given, refused when something already answers on it or when it lies inside the machine's ephemeral port range ([`lib/port-range.sh`](lib/port-range.md); a gVisor pod's is 16000–65535), where a client socket of the run itself can hold it, and the ports given must differ.

## The processes

The servers are the real `envoy-dispatch`: the head, built from the checkout, and the baseline, the prior build and the build before, each built from an archive of its commit's `packages/envoy`.
The run prints each one's commit and SHA-256.
Every head server and every server of the build before takes `DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=8760h`, but the reconcile cell's, and so does the head's cold read the cold-read seed makes: a reconcile's first head pass falls anywhere in its first interval, and their migration leaves the seeded at-risk rows unproven, so a pass inside a judged read would fetch a key twice.
The baseline and the prior build keep their environment.
The driver's `before` mode names any other setting a cell's server takes of its own, and runs the cell's steps before its server starts: the fake GitHub's and its database's.

The clients are the packaged `dispatch` command, each run from its own package's `bin/dispatch` and never from `bin/dispatch.ts`:
`head`, this checkout packed as the release packs it ([`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh) `pi-envoy`);
and `latest`, `21.93.0`, `21.56.0` and `21.104.0`, the released `@sjawhar/pi-envoy` of the npm registry, each tarball held to its `dist.integrity`.
`latest` is whatever the registry names when the run asks it, after the builds; 21.93.0 is the client most reads of the route came from, and 21.56.0 is the oldest client that read it; cell 4 reads those three.
21.104.0 is the client cell 5h reads beside the head's.
The run prints each version it took.
Each run of a client gets a home of its own, a host name, the run's session, the proxy's URL, the agent token and the caller's `PATH` as its whole environment, and runs in the caller's working directory (`runDispatchCommand`, [`lib/dispatch-results-rig.ts`](./lib/dispatch-results-rig.md#libdispatch-results-rigts)).

The capturing proxy, `results-many-heads-proxy.ts`, sits between the client and the server.
It records each exchange's status, its bytes and whether the answer ended, because the server logs `status=200` for an answer whose client gave up after part of it.
It writes every credential header as `<redacted>`.

The fake GitHub (`packages/dispatch/e2e/fake-github.ts`) answers every route the results read calls, and counts each request by its route, its key, its page and its attempt, which `GET /__fixture/requests` answers beside the check-runs counts.
A key is what the results read keys a dependency by: a repository and a commit for a commit's pull requests and, for the baseline and a head that serves CI legacy, a head's check runs, a repository and a number for a pull request and its commits, a repository and the two sides of a comparison, a repository for its installation and repository reads, and an installation id for its grant and token.
A request is the next attempt of the one before it at that key and page only where that one was answered 502 or 504, or its caller went away first, the answers Dispatch's GitHub reads retry;
a fetch is the first page of a key at a first attempt, so a key fetched again later in the read is a second fetch.
The driver sets each cell's delay (`PUT /__fixture/delays`, by route, for every history call under `history`, and for each n-th request of a route under `every_nth`, `{"<route>": {"nth": <n>, "ms": <ms>}}`, counted again from each emptying of the counts), faults (`PUT /__fixture/faults`, a status and a count for each key, or the status `never`, which holds each request it matches unanswered until its caller goes away and counts it with status 0) and gate (`PUT /__fixture/gate`, `POST /__fixture/gate/release`), and empties the counts before each read and before a cell publishes its envelopes (`PUT /__fixture/requests`).
None of them is set until a fixture sets it.
The counts keep each route's peak of requests in flight.
It also answers a seeded pull request's commits from its `messages` list, the last of them at the pull request's head, as GitHub's list ends there, one commit at the head, whose message names no issue, where `messages` is unset, and 404 for an unseeded pull request.
A pull request with a `history` lists its newest 250 commits with next links, answers its count of commits and its base commit, and is read whole through the compare of its base and head, which the counts key apart as `compare_history`, page by page; a repository with `commit_pulls_paged` answers its commits' pull requests 30 a page with next links; a repository with `token_lifetime_s` has each token of its installation minted with an expiry that many seconds away, where GitHub's is an hour; and `PUT /__fixture/rate_limit` turns on a core counter, which answers `GET /rate_limit` and puts GitHub's `X-RateLimit-*` headers on each of its own answers (no fault's) to a REST call an installation's token makes but `GET /rate_limit`, its reset the setting's seconds after the first core call, a moment `GET /__fixture/requests` answers as `rate_limit.first_core_read_ms`.
None of these answers is given to a fixture that does not ask for it.

The run keeps `verification-results.sh`'s isolation.
It drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything.
Each stack gets a NATS of its own, the fake Envoy, the fake GitHub, the server with only the settings it names, given through its environment (`start_with_settings`), with an agent token minted for the run and a throwaway RSA App key, and the proxy.
Each stack of the head build, the cold-read seed's among them, also gets the head's real Envoy listener on its NATS, started before the server through `packages/dispatch/e2e/run-github-listener.sh`, with GitHub's webhooks and the CI copies on (`ENVOY_GITHUB_CI_COPIES=on`) and a webhook secret minted for the run.
Once event serving is selected, the head build reads a check CI proves only from Dispatch's CI record, which its CI intake fills from those copies, so before a fed cell's reads the driver posts each CI run of the case to that listener as GitHub delivers it, signed (`feedCIRecord`): the run's `check_run`, its suite's `workflow_run` and the suite's completed `check_suite`, with the ids, times and URL the baseline reads of the same run at the fake GitHub (`ciRunsOf`, `ciDeliveriesOf`).
The `check_run` and the `check_suite` also carry the suite's `created_at`, the workflow run's start, as GitHub's do.
It first waits until the intake has bound the durable of the CI copies (a row of `ci_event_positions` under `dispatch-ci-copies`, the dedicated copy stream's, or `dispatch-ci`, the combined stream's that a build before the dedicated streams binds), then records an activation of the CI lane on 2000-01-01 in the cell's database (a `ci_lane_controls` row, generation 1, as the intake writes one but for its time), and then waits until the intake has applied each delivery (its `ci_*` claim in `applied_deliveries`, no hold of it in `ci_event_held`; a row of `ci_event_parked` fails the cell).
Last it selects event serving for that activation, as `envoy-dispatch ci-lane serve` does after a full backfill (`serving` and `backfill_completed_at` on the row), and wakes the server (`pg_notify('dispatch_ci_serving')`), so the head lists no check runs at GitHub.
The record reads no head whole before an activation, and reads a fact whose GitHub time is not more than 5 minutes after the latest activation as incomplete, so without it c-ci would read unread at every head.
Cell 7 reads no check's answer and counts the events around its first read, so its stack is fed nothing.
Nor are the stacks of the cells that plant a failure on the head's check-runs read or on the token it lists them with: `c9j-check-runs-<status>-head`, `c9m-check-runs-head`, `c9j-installation-<status>-head` and `c9j-mint-<status>-head` (`feedsCIRecord`).
Only legacy serving, which a server keeps until `ci-lane serve`, lists a head's check runs at GitHub, so their head serves CI legacy and the planted failure reaches its read.
No credential is printed or written.

Every cell starts cold: the cell's database is dropped and copied again from the seeded one (`CREATE DATABASE … TEMPLATE`), the baseline's, or for a cell that starts from the prior build's writes the prior build's, or for the cold read after expiry the head's cold-read seed, and a new NATS, fakes, server and proxy start for it, so no cell takes another's claims, branch answers or learned heads.

### The delay proxy

Where `RESULTS_MANY_HEADS_PG_DELAY` is `on`, the default, a cold-read cell's server reaches its database through `lib/pg-delay-proxy.ts`, a TCP proxy on `127.0.0.1` in front of the address and port the PostgreSQL server accepts the run on.
It holds each chunk for one hold before it forwards it, in each direction and in the order the chunks came, so a burst of chunks waits one hold and a statement's round trip about two; it reads nothing of the protocol.
Each socket sends with Nagle's algorithm off, since it would hold a statement's small chunks for an acknowledgement on top of the hold, as long as the peer's delayed acknowledgement.
Both sides are half-open, so an end reaches the other side only after the chunks before it have.
The server's connection string is the cell's with the proxy's `host` and `port` after it, the values libpq and pgx read of a keyword given twice.
The hold is half of 3.5 ms less this runner's own cost of a statement, which the head's cold read on the cold-read seed measures with no proxy (its request line's `db_ms` over `db_calls`), its statements overlapping its GitHub calls as a cell's do: on a runner whose statements cost 0.86 ms the hold is 1.32 ms each way.
A timer fires on whole milliseconds, so a hold with a fraction of one waits up to that millisecond more; the cells judge the cost a statement then has, never the hold.
`calibration.json` keeps the measured cost and the hold.

## The represented case

The driver, `results-many-heads.ts`, seeds it once, on the baseline server, through Dispatch's routes and the normalized `pull_request` envelopes, as `verification-results.ts` seeds its cases; `results-many-heads-fixture.ts` is its one definition, and every name and commit in it is synthetic.
The head migrates each copy forward as it boots, as a release that rolls over the baseline's database does.
That migration takes trust from each open or merged row the baseline stored complete with a source a commit history can change, the six open pull requests of the two linked repositories among them: their branches, titles, bodies and commits name no issue, so the baseline stores each complete and credited to nobody.
The issue's links make each of those six its head whatever credit its row holds (`delivery.AttributedHead.Proven`), so a read of the issue reads the pull requests of none of their head commits through and reads none of the six pull requests or their commit lists again.
The linked heads judge (`linkedHeadReadProblems` in `results-many-heads-answers.ts`) holds each read of the main issue that names no commit (every form but `--at`), the baseline's and the head's, in every cell but the negative controls, to a `<read>.github-requests.json` that holds no commit-pulls request of the head commit of any of the six and no request of any of the six pull requests or of its commit list, by the keys the manifest names for them (`targets.linked_heads`); where a cell makes two reads at once (cell 6 and 9h's overlap cell), its one file holds both reads' requests, and the judge holds that file to the same.

- The issue's project resolves to `acme/many-heads-own`.

- Ten open pull requests: four in the own repository and three in each of `acme/many-heads-linked-a` and `acme/many-heads-linked-b`, which the issue's external links claim.

- 196 merged and 36 closed pull requests in the own repository.

- Six history checks holding 630 results at 516 distinct commits (529 at 515, 50 at 40, 38 at 37, 7 at 4, 4 at 4 and 2 at 2), with commits repeated across sibling checks.

- `h-selectors` holds a pass at nine heads and none at the tenth, so it reads `no`; `h-root` holds a pass at every head and reads `yes`; `h-view-scope` holds a pass at one head beside a fail at another and reads `no`.

- `c-left-behind` holds a pass at the head a push left behind (`other_commit`); `c-retracted` holds a pass at every head with the one at #402 retracted; `c-closed` holds passes at earlier heads of closed pull requests only; `c-ci` is proved by CI, from a passing check run at each open head, which the baseline and a head that serves CI legacy list at the fake GitHub and a fed head reads from Dispatch's CI record; `c-after` is an `after_merge` check and `c-default` a `default_branch` one, each with a pass at a merge commit the default branch holds; empty checks make the document's 38.

- Four more `default_branch` checks, `d-branch-1` to `d-branch-4`, hold 64 passes at 48 commits the default branch does not hold: the earlier heads of the five closed pull requests that had one, and 43 commits of the own repository that no pull request holds, which the fake's branch compare answers as not on `main`.
  Each result stands `other_commit` and each pass reads `no`.
  The seed leaves no answer of `branch_commits` for those commits, so each cold read compares all 48 with the branch.

- The own repository's #404 is announced by no envelope.
  Its head is the commit of recorded results, the fake's commit-pulls answer of that commit names it, its title, body and branch name no issue, and its commit message names the issue, so only the read's discovery and attribution make it one of the ten.
  The seed records the results while the fake's commit-pulls answers name no unannounced pull request, since recording a result reads its commit's pull requests through and would otherwise store the head the read must find.
  `h-selectors`' missing tenth head is #404, so a read that leaves it out reads a pass that does not stand.

- A second issue has three merged pull requests and an open one, #2010, that no envelope announces:
  only the discovery of one historical result's commit reveals it.
  It holds a pass at the final head of its last merge.

The manifest the seed writes holds the case's keys, the fake's seed, and what a whole read must answer.

## The history case

The seed writes it beside the represented case, in a project of its own, `RMHH`, which resolves to `acme/many-heads-history` (installation 804), so no read of the ten-head case meets one of its pull requests, issues or results (`historyCaseOf` in `results-many-heads-fixture.ts`).
It announces none of the pull requests below but #13001 and the three issues' own open pull requests, each credited by its branch, so no stored at-risk row of them sits in the seed for a head pass to read inside a judged read.
The repository pages its commits' pull requests 30 a page, and each pull request with a history holds the commits the fixture names, of which GitHub lists the newest 250.

- `merged31`, a merged issue: its merged pull request #13001 has a final head, at which each of its four checks passes, and four earlier heads its other results are at.
  Each earlier head's commit-pulls answer names #13001 and 31 open pull requests of other issues, and its page 1 comes to about 1.4 MB, past 1 MiB.
  28 of the 31 name `held_branch` by their branches.
  #10241, #10593 and #10759 hold 6,829, 2,292 and 2,313 commits (28, 10 and 10 compare pages), as GitHub answered them on 2026-12-21, whose oldest commit trailers `held_oldest` and newest `held_newest`, neither `merged31`; #10241's compare pages are sized as below, and #10593's page 1 is the 1,055,087 bytes measured for that history.
  The first earlier head's answer names the sized pull request too, so the read walks four histories, 32 + 14 + 14 + 32 = 92 history calls, about 126 s one after another at 1,370 ms each; side by side, each history's compare pages after page 1 asked up to the read's 32 calls at once, about 11 s.

- The sized pull request #10900, merged, by the population author, its head in its own repository, holds #10241's 6,829 commits, whose links, cited issue, branch, body and commits name no held issue, so neither a stronger source nor an early stop decides it.
  Its 28 compare pages are sized as #10241's at 250 commits a page: page 1 the 1,347,317 bytes GitHub served for it, listing the 19 files page 1 listed when #10241 held 4,205 commits; each full page after it, since only page 1 of the merged history was measured, one of the full pages GitHub served then (1,074,200 to 732,960 bytes) in turn; and the last, its 79 commits, the 359,029 bytes of that history's last page, as the Go tests' copies of these sizes give it.
  `sized`'s one result is at its oldest commit, which no other pull request holds.

- #12003, #12004, #12005 and #12007 hold 300 commits each: #12003's newest commit trailers `held_newest` and its oldest `y3`; #12004's oldest alone trailers `y4`; #12005's newest alone trailers `x5`; #12007 is #12003's case for `y7`, with a compare page 1 of 1,200,000 bytes and 300 files.
  Each of those issues passes at its pull request's head.

- #12010, open, and #12110, closed, answer a compare total of 10,001 commits, past the 9,999 Dispatch reads; #12108, closed, answers a total of 299 beside its 300 commits.
  `y10` passes at #12010's head and at its own open pull request's; `w8` and `w10` pass at their closed pull request's head and at their own open one's.

- #12200 is #12003's case for `x_seeded` (its oldest commit) and `y_seeded` (its newest): `x_seeded` passes at its oldest commit and `y_seeded` at its head.

- #12015 is #12003's case for `y15`, which passes at its head.

The seed records the history case's results while the fake's commit-pulls answers name only the pull requests it announced, as it records the represented case's.

## The seeded row

Where a chosen cell starts from the prior build's writes, the run copies the baseline's seed and starts the prior build on the copy, which migrates it forward (the driver's `seed-prior` mode).
The prior build's intake reads #12200's envelope and credits `y_seeded`, whom the newest 250 commits name, complete.
Then its read of `x_seeded`, whose result commit #12200 holds, settles that commit's pull requests in `commit_pull_reads`.
The seed-prior step fails where either is not so.
The cells of 9g start from that copy, so the head migrates the prior build's writes as a release that rolls over it does.
The first cold read of 9k starts from it too, since the prior build's seed reads nothing of the main issue.

## The cold-read seed

Where a chosen cell is a cold-read cell, the run copies the baseline's seed and starts the head on the copy with the far reconcile interval (the driver's `seed-read` mode).
The head migrates it forward and makes one default read of the main issue at production's latency, on the database with no delay proxy, and stops.
Its request line's `db_ms` over `db_calls` is this runner's own cost of a statement, from which the delay proxy's hold is set (["The delay proxy"](#the-delay-proxy)); `calibration.json` keeps the read's elapsed time, statements, statement time, GitHub calls and the hold.
The cell of 9l starts from that copy, whose commit-pulls records and branch answers the read wrote.
The seed-read step fails where the read's request line counts no statement.

## Equal to the oracle

"Equal to the oracle" means the two answers are equal as JSON after this normalization, applied to both (`normalizeAnswer` in `results-many-heads-answers.ts`):
every UUID wherever it stands in a string becomes `<id:n>`, numbered in the order a walk of the answer with sorted keys meets them;
every RFC 3339 time becomes `<time>`;
every URL that has a query becomes `<url …>` with its query's parameters sorted by name, each value decoded and encoded again, so two spellings of one value (`:` and `%3A`, `%20` and `+`) compare equal and a different value still differs ([`lib/url-query.ts`](lib/url-query.md));
each fake GitHub origin the run's stacks recorded (the `github_url` of the seed's and every cell's `stack.json`) becomes `<fake-github>`, where it stands as a whole origin, since each stack's fake GitHub listens on a port the kernel chose and a CI detail names the URL it failed on; another host or port still compares;
and object keys are sorted.
Held to an answer that lacks them, as every answer of the baseline, prior or before build does, an answer is also compared without each CI job link (`ci.url`) and each check's own repository (a check's `repo`) at the same place (`withoutFieldsTheOracleLacks`); two answers that both carry one compare it, and any other field the older answer lacks still differs, as four of the checker's negative controls (8) plant: a link that names another run where both answers carry one, a CI field other than the link that the older answer lacks, a check's repository that names another repository where both answers carry one, and a result's repository that the older answer lacks.
A `--json` read's printed text, its answer as `JSON.stringify` prints it with two spaces, is compared without the same fields (`printedWithoutFieldsTheOracleLacks`), and a fifth control plants a printed link that names another run; printed text of any other shape is compared as it is.
The URL rule is there because a query's order carries no meaning and two builds may write the same request's query in either order: the head's GitHub client builds it with Go's `net/url`, whose `Encode` sorts the keys (`?filter=all&page=1&per_page=100`), where the frozen baseline writes it by hand (`?filter=all&per_page=100&page=1`), and a CI detail names that URL.
Nothing else changes: an answer, a reason, a commit, a pull request's number, a count and the order of every array compare as they are.
The mapping of each id is kept beside each oracle's normalized answer.
The printed text is compared the same way, line by line, with a printed date and time and an age (`12 minutes ago`) replaced too (`normalizeText`).
A cell held to another cell's read (cells 2, 3 and 4, and 5i's `--at` read) writes its differences to its `diff.txt`, up to 20 of the answer, path by path, and 10 lines of the printed text; a fault cell's head read keeps up to 60 of its differences from the base's read in `base-difference-<n>.txt` where both answered whole, and cells 5h and 6 name theirs in the cell's problems alone.

Beside the oracle, each healthy default read of the main issue in cells 1 to 4 and in a cold-read head cell is held to the manifest itself (`defaultAnswerProblems`):
every check in the document's order, each `before_merge` check comparing with the ten open heads and the 196 merged ones and naming exactly the ten as subjects by repository, number and commit, each stated pass, each result standing where the manifest says, and the retraction.
Cell 6's two reads are held to cell 1's full read alone.

## The cells

Each item below names a cell, then what it runs and what must hold.
The driver's `cells` list is the order they run in.
The `Cases:` field above names these cells, `c1` to `c9q`, and the report writes a receipt for each one whose cells all ran, which a build Job holds the run to ([Script steps](daemon-go-job.md#script-steps)).
It writes them before it runs cell 8, so a run that judged every cell and then could not read what they kept is a failed run, not a run without evidence.
Cell 8 is no case of its own: a run that reports every cell and exits 0 reached the end of the report, which runs cell 8 on the way.

- 1, the oracle (`c1-*`) — the baseline with no delay and the head's packed client:
  default full, `--brief`, `--json`, `--at` an open head, `--at` a commit that heads nothing, `GET /api/v2/issues/{key}/checks`, and `--json` of the second issue

  each exits 0 with a complete answer that the manifest's checks accept, but for the v2 checks route's, which is held to its completeness alone here and to cell 1's answer in cell 2; a failed oracle fails the run, since nothing can be judged against it

- 2, the head with no delay (`c2-*`) — the same reads

  each equals its oracle, in its answer and, but for the v2 checks route's read, in its printed text, inside the client's bound, no key is fetched twice, and no check runs are asked of GitHub: every read of a fed head (`boundProblems`) takes CI from Dispatch's CI record alone

- 3, the control delay (`c3-*`) — the baseline full and brief, then the head full, `--brief` and `--json`

  the baseline's two reads are the negative control: each must exit non-zero at the client's 60 s with `The operation timed out.`, and a baseline read that completes fails the run.
  The head's three exit 0 under 60 s, each equal to the oracle

- 4, each released client (`c4-<client>-*`) — the baseline with no delay, full, `--brief` and `--at`, which are that client's own oracle; the head with no delay, the same three; and the head with the delay, full and brief

  the head's reads equal the client's own baseline reads, and the delayed ones exit 0 under 60 s

- 5a–5f, including 5b2, faults, base beside head, each read in `--json` (`c5*-base` and their paired `c5*-head` cells).
  Dispatch retries a timeout, a 502 and a 504 alone, so a 502 is three requests and one fetch, and a 500 or a 403 is one request.
  Each base cell in 5a–5f is recorded, and each paired head cell keeps up to 60 of its differences from the base in `base-difference-<n>.txt` where both answered whole.

  - Where the head reads a failed discovery as not known (`failedDiscoveryProblems`): each result at the failed commit reads `unknown` for `read_failed`, every other result of a `before_merge` check holding one that the oracle places at no basis reads the same, a result of such a check the oracle places at a basis stays there, each `before_merge` check reads its pass `unknown` for `read_failed`, from `yes` and from `no` alike, and each subject the read still names keeps the oracle's answer, but in (b2) `c-ci`'s, which the hold may move too.

  - An `after_merge` or `default_branch` check under (a), (b) and (c): every issue of the fixture holds a known merge, so a failed discovery of a repository can change only that repository's merges, and each result of the check that is of a repository whose discovery the cell fails reads `unknown` for `read_failed`, while every other result stands as the oracle's does.
    The check's pass follows the newest result that counts, in the order the answer lists them, as the server's `newestResultStands` does: the first of a failed repository makes it `unknown` for `not_placed`, the first the oracle reads at a basis or unknown makes it the oracle's pass, and with neither it is the oracle's pass.
    So `c-after` and `c-default`, each holding one pass at an own merge commit, read that result `unknown` for `read_failed` and the pass `unknown` for `not_placed`.
    So do `d-branch-1` to `d-branch-4`, whose results are all at commits of the own repository: each of their results reads `unknown` for `read_failed`, and each pass `unknown` for `not_placed` in place of the oracle's `no`.
    The no-known-merge cases are held by the Go rows of `TestAFailedDiscoveryLeavesTheCheckNotKnown`, not by this proof.
    A failed discovery makes the branch check's pass and its results in scope unknown for `read_failed` only when it fails in a repository the check uses for merge selection; an unreadable linked result keeps `repository_unreadable`.
    A `default_branch` check whose `ci_repo` names the issue's own repository uses that repository alone, so a failed linked discovery does not change its answer; a scoped `after_merge` check uses only its named repository.
    A `default_branch` check keeps its default-branch bases, while an `after_merge` check with no eligible merge compares with nothing for `read_failed` instead of `not_merged` when discovery in its selection scope failed.
    In (b2) such a check may read its pass not known, or else reads the oracle's pass, and its results are not held.

  A result that reads `unknown` for `read_failed` names a repository (`commit_stands.repo`, which a client prints as the repository whose read did not answer) only where it is of a linked repository whose discovery the cell fails, and then names that one, so a result of a linked repository whose discoveries all answered, or of the own repository, names none.
  The fixture's discovery faults affect the own repository alone, so the live repository judge requires omission of `commit_stands.repo` on results of answered linked repositories and of the own repository.
  The existing Go test `TestAFailedDiscoveryLeavesTheCheckNotKnown` covers the positive rows that require naming the linked repository whose discovery failed; this live fixture does not exercise them.
  The driver derives the repositories each cell fails from its fault and the manifest (`failedDiscoveryRuleOf`): (a), (b) and (c) fail commits of the own repository alone.
  (b2) fails the own repository's alone too: the fake answers each repository under the installation its seed names, mints each installation a token of its own and holds a request by the installation of the token it carries, and the manifest gives each of the three repositories an installation of its own, so the gate on the own repository's installation holds no request of a linked one

- The individual faults in cells 5a–5f:
  (a) the commit-pulls of the commit whose discovery names the unannounced #404 answers 502 until the retries are spent: the head reads as above, after three requests.
  (b) the same commit answers 500: the same, after one request.
  (b2) the first commit-pulls request under the own repository's installation answers 403 with GitHub's rate-limit body and headers, and the fake gate holds every later request under that installation until the server has recorded the installation's hold (`github_rate_limits`), or 45 s have passed, then releases them: no request under that installation may arrive after the release, every discovery the hold refused reads as above at the head, and the requests the gate held are kept apart, never read as duplicates.
  (c) the commit-pulls of five earlier heads of closed pull requests answer 500: the head reads as above, after one request of each.
  (d) every comparison of the own repository answers 500 once: base and head give the same answer, and no result of `c-after` or `c-default` reads `other_commit` and one of them reads `unknown`.
  (e) the check runs of #401's head answer 500: the head asks GitHub for no check runs and reads `c-ci` from Dispatch's CI record, so its answer equals the undelayed oracle's, with `c-ci`'s pass standing; the base's answer is recorded beside it.
  (f) #404's commits answer 500 every time: the head reads every `before_merge` check's pass `unknown` for `read_failed`, and a second read on the same server and database reads the same.
  In (a) to (c) the failed-discovery rule judges the head, and in (f) `unreadAttributionProblems` does; the cell's notes count the head's differences from the base

- 5g, the second issue — its revealing commit's commit-pulls answers 500, read in full, `--brief` and `--json`, base beside head

  the head keeps the three merged bases and the last merge's final head as a subject with its pass, and reads the check's pass `unknown` for `read_failed`, never a pass of the merged-only comparison; the base's answer is recorded beside it

- 5h, the words of a pass not known (`c5h-head`) — the head with (b)'s fault, set again before the second read, and two reads of `--brief` on its one cold stack: the head's packed client, then the released 21.104.0

  each read exits 0 inside the client's bound with a complete answer, and no key is fetched twice in it.
  Each `before_merge` check of the head client's answer that reads its pass `unknown` for `read_failed` and names heads (`readFailedWordsProblems`), `h-selectors` among them, prints in the head's text `A pass stands: not known, as a read Dispatch made did not answer, so a head may be missing; <k> of the <n> heads Dispatch knows read yes.`, and in the released text `A pass stands: not known, as <k> of <n> heads read yes.` with the same counts and neither `so a head may be missing` nor `heads Dispatch knows read yes`.
  `h-selectors` reads 9 of the 9 heads Dispatch knows, every open head but the unannounced #404.
  The head's text names no linked repository whose discoveries all answered as one whose read did not answer (no `a read Dispatch made of acme/many-heads-linked-a did not answer`, and none of linked-b), since (b) fails the own repository's discovery alone.
  The cell's notes name the pass line each client printed for `h-selectors`, and `read-1.stdout` and `read-2.stdout` hold both texts whole.
  The released client is a fixed version because the cell needs one that predates these words and prints the tally: 21.104.0 is the first release that prints `<k> of <n> heads read yes` for such a check (21.103.0 prints no tally, and 21.93.0 prints `A pass stands: not known` alone), and it predates the head's words, so the cell reads the same on every run however the registry's `latest` moves

- 5i, a fault in the full, brief, JSON and `--at` reads (`c5i-base-<form>`, `c5i-head-<form>`) — (b)'s fault, read in full, `--brief`, `--json` and `--at` #401's head, base beside head, each read on a cold stack of its own

  each head read exits 0 inside the client's bound with a complete answer, and no key is fetched twice in it.
  The full, brief and JSON reads answer as (b)'s head does (`failedDiscoveryProblems` under (b)'s rule, after one request of the faulted commit), and the full and brief texts print each `before_merge` check that reads its pass `unknown` for `read_failed` and names heads in the head's words, as 5h's head text does (`headReadFailedWordsProblems`), `h-selectors` reading 9 of the 9 heads Dispatch knows.
  A read at #401's head places every other result at another commit with no discovery, so the fault reaches none of it: the `--at` read answers what a read at one commit must (`atAnswerProblems`) and equals the base's `--at` read under the same fault, in its answer and its printed text (`diff.txt` holds the differences).
  Each base read is recorded, and each head read keeps up to 60 of its differences from the base's in `base-difference-1.txt` where both answered whole

- 5j, independent uncertain merge credits (`c5j-middle-merge-read-only-head`, `c5j-middle-merge-writer-head`) — the head's packed client in `--json`, once with a personal read-only token and once with the shared writer token, on separate cold stacks.
  Each cell creates an issue in its own project, with own repository `acme/widgets` and externally linked merged pull request `acme/tools#9`.
  Three own merged rows have distinct heads and merge commits: #69 at 09:00, proven, into `side-a`; #70 at 10:00, unproven, into `main` at M; and #71 at 11:00, unproven, into `side-b`.
  Neither side branch has a landing pull request, own main holds M, and both unproven detail refreshes answer 502.
  The scoped `default_branch` check `k8` holds a pass at M and reads `unknown:not_placed`, not known absence.
  The unscoped `default_branch` check `k6` holds an older pass at the proven linked merge L and a newer failure at M; it reads `unknown:not_placed`, never a pass that discarded M as `other_commit`.
  The same results under `after_merge`, whose distinct rule selects the newest landed merge, also stay unknown: the unscoped `k5` reads `unknown:not_placed` beside the linked pass, and the scoped `k7`, whose own selection has no basis while #70 is unproven, reads `unknown:read_failed`.
  Every read exits 0 with a complete HTTP answer and packaged-client JSON inside 60 s, and fetches no key twice.
  Both answers must satisfy the same check, result, repository and ordering assertions.
  Each unknown check appears in a cause line on its request's `log_id`, and diagnostic lines name both failed pull-request reads, their repository, numbers and status 502.
  The cause for #70 names exactly `k5`, `k6`, `k7` and `k8`; the cause for the unlanded #71 names exactly `k6` and `k8`, since its credit cannot change an `after_merge` selection.
  `middle-merge.json` records the issue and planted rows, with the answer, packaged-client output, dependency counts and logs kept beside it.

- 6, two default reads at once — the head with the delay, and the baseline with no delay

  both head reads exit 0 under 60 s, and each answer and each printed text equals the oracle's; any difference fails the cell.
  The fake cannot tell which read made a request, so the cell records the fetches and the requests of the two reads together, the baseline's beside the head's, claims no count for either read alone, and gates on them only the linked heads judge, which holds the two reads' file to no request of a linked head (["The represented case"](#the-represented-case))

- 7, credentials (`c7-base`, `c7-head`) — the person mints a personal token of scope `person`, a read-only one and one it revokes at once; then each class `credentialOf` (`packages/envoy/internal/dispatch/api/server.go`) resolves without a broker or an OIDC issuer reads the issue's results through the proxy, the read-only token's read first, with the rows of `pull_request_heads`, `branch_commits` and `events` counted on both sides of it

  the head answers each row as the base does (`credentialProblems`): the sign-in cookie 200, no credential 401, a Basic header and an empty bearer 401, the shared agent token 200, the personal token 200, the read-only token 200 with the three counts unchanged and 403 `READ_ONLY_TOKEN` on a write route, a revoked token, an unknown bearer and a JWT-shaped bearer 401, and a `DPoP` presentation with no broker 401 `UNAUTHORIZED`

- 8, the checker's own negative controls, run by the report over what the cells kept

  each planted input below must be rejected for the fault it plants, named in its parentheses, or the run fails.
  A control whose input cells the run did not choose is skipped, and the summary names it.

  - the oracle with one open head removed (a missing basis or subject naming that head), the oracle with `c-left-behind`'s stale pass moved to `yes` and its results to `at_basis` (that pass), and the `--at` answer in place of the default answer (a count of bases)

  - a CI detail whose GitHub URL differs from the one it is held to in a query value and not only in its order (that detail, so the query rule moves order alone), a CI detail on one recorded fake GitHub origin whose path differs from the one it is held to on another (that detail, so the origin rule replaces the origin alone), a CI detail on a host no stack recorded, and one on `127.0.0.1` at a port no stack recorded (that detail, so only recorded origins are replaced, not any loopback port)

  - a CI job link that names another run where both answers carry one (that link), a CI field other than its job link that the oracle's answer lacks (that field), a check's own repository that names another repository where both answers carry one (that repository), a result's repository that the oracle's answer lacks (that repository), and a printed `--json` answer whose CI job link names another run where both prints carry one (that link)

  - a credential table in which the unknown bearer, refused at the base, is answered 200 at the head (that row's difference)

  - `c5b-head`'s answer with one linked result that reads `unknown` for `read_failed` naming its linked repository, whose discoveries all answered under (b) (that result's repository, by `failedDiscoveryProblems` under (b)'s rule), and `c5b-head`'s answer with `c-after`'s own result and pass put back to the oracle's, `at_basis` and `yes`, under the own repository's failed discovery (that result, by `failedDiscoveryProblems` under (b)'s rule)

  - `c5h-head`'s head text with `h-selectors`' words replaced by the released tally line (`h-selectors`' pass line, by `readFailedWordsProblems` under 5h's rule), and `c5i-head-full`'s text with the same replacement (that pass line, by `headReadFailedWordsProblems`)

  - `c9j-commit-pulls-502-head`'s log with its cause lines taken out (a not-known check no line names, by `diagnosticsProblems`), `c9h-overlap-head`'s log with its two requests' `log_id` swapped on their cause lines (a cause line naming the other read's failure), `c9i-a15-head`'s log with no `earlier_log_id` (the earlier read no cause line carries), and `c9h-claim-head`'s log with no `earlier_at` and no `earlier_error` (the earlier read's moment and error its cause line leaves out)

  - `c9a-merged31-head`'s last history page moved to 31 s after its request started (the history deadline's margin, by `historyTimingProblems`), and `c9b-sized-head`'s log with a line of its history read stopped at the history deadline (a stop the head's read must not meet, by `historyStopProblems`)

  - `c9k-first-read-head`'s figures with `elapsed_ms` moved to 50,001 (the read's bound, by `coldReadProblems`), and `c9l-expired-read-head`'s figures with its commit-pulls peak moved to 8 in flight (the read's calls in flight, by `coldReadProblems`)

  - `c9m-compare-head`'s request line with `elapsed_ms` moved to 50,001 (the read's bound, by `answerBoundProblems`), and each `c9m-<route>-head`'s and `c9r-<route>-head`'s log with its cause lines of the route GitHub held naming another dependency (that cause, by `hungCauseProblems`) and with the bound that ended each call taken out of their errors (that cause's error, by `hungCauseProblems`)

  - `c9n-commit-list-403-head`'s log with Delivery's line of the history read that met the rate limit taken out (that line, by `diagnosticsProblems`), and the log of `c9o-pull-unproven-502-head` and of `c9o-pull-merge-502-head` with its cause line of the pull request moved to the pull request's history (that cause, by `diagnosticsProblems`)

  - for each 5j caller: its scoped `k8` pass changed to definite `no`, its unscoped `k6` pass changed to definite `yes` (that pass, by `middleMergeAnswerProblems`), its packaged-client JSON with `k8` changed to definite `no` or made malformed (`middleMergePrintedProblems`), its log with each of #70's and #71's diagnostic lines removed separately (that failed read, by `diagnosticsProblems`), and its cause lines with `k5` omitted from #70 or with `k5` and `k7` added to #71 (the exact target-to-checks mapping, by `middleMergeCauseProblems`)

  - for each of the four 9j cells of the App's own calls: its answer with `h-selectors`' pass and results put back to the oracle's (that check, by `readFailedProblems` and `failedDiscoveryProblems`) and with `c-default`'s pass read `unknown` for `read_failed` (that check's difference from the oracle), its log with the status taken out of its cause lines' errors (the planted call's cause, by `diagnosticsProblems`), its GitHub counts with one request of the planted key past the rule (that count, by `appCallRetryProblems`), and, for a 429, its GitHub log with a lookup of the own repository's installation after the limit (that call, by `appCallRetryProblems`)

  - `c9q-intake-width-head`'s evidence with its `compare_history` peak moved to 3 (the intake's width, by `intakeWidthProblems`), with its row read whole 40,001 ms after the envelope, and with its row stored incomplete with no whole read's marker (the intake's history deadline, by `intakeWidthProblems`), and `c9q-intake-width-before`'s evidence with its `compare_history` peak moved to 2 (the pages one at a time the control must show, by `intakeWidthControlProblems`), and with its last history call ending 39,999 ms after the envelope and its deadline error replaced by a status 500 (the history deadline the control must meet, by `intakeWidthControlProblems`)

The once-per-key gate holds every head cell that runs one read at a time (cells 2 to 5 and 9): a key fetched twice in that read, a page past the route's bound, or a page past three attempts fails the cell.
A route's bound is 100 pages of a head's check runs, which a head lists only where it serves CI legacy, 3 of a pull request's commits (the newest 250 GitHub lists), 10 of a commit's pull requests (30 a page), 40 of a history's compare (10,000 commits at the 250 page 1 holds) and 1 of every other route.
In the 9j cells of the App's own calls it leaves out the App's own routes (an installation lookup, an installation's grant, its token mint and the App's installations), which a failed lookup or mint asks again; those cells hold the planted one to the client's rule (["The App's own calls"](#the-apps-own-calls)).
Cell 6's GitHub counts are recorded, and only the linked heads judge gates them.

## The history cells

Each item below names a cell of the history case, then what it runs and what must hold.
Every one reads with the head's packed client in `--json`, and every head cell's read exits 0 inside the client's bound with a complete answer, fetches no key twice, and keeps `compare_history` at most 32 in flight, the most one results computation takes of the process's results calls, but for the reconcile cell and the two intake-width cells, which make no read, and the overlap cell, whose two computations run at once, so neither its fetches nor its peak are held to one read.
A prior cell but 9f's two, which are recorded beside the head's, or a cell of the build before, is a control: it must show the defect the head repairs, and one that does not fails the run as a negative control that did not fail does.

- 9a, the merged issue held by 31 open pull requests (`c9a-merged31-prior`, `c9a-merged31-before`, `c9a-merged31-head`) — `merged31` read at 1,370 ms a history call

  the prior build, which reads a commit's pull requests within 1 MiB, reads each of the four checks' pass not known.
  The build before, which walks each history's compare pages one after another, meets the read's 40 s history deadline: its log holds a line of a history read stopped there, or its client stops at its own 60 s, exiting non-zero with `The operation timed out.` as cell 3's controls must (`stopControlProblems`).
  Without such a line, a whole answer fails the control, and so does any failure other than that client timeout, named by its exit status, its time and the first line it printed.
  The head reads each `yes` and nothing not known; walks the four histories whole (3 list pages and every compare page each, 28, 10, 10 and 28); keeps `compare_history` at least 2 in flight, so a serial walk fails; writes no line of a history read stopped at the 40 s deadline; ends its last history page at most 30 s after the request started (the proxy's record of it), leaving 10 s of the deadline; and ends the request inside 60 s.
  The one-slot control is the Go test of the history's cost: no production setting gives a real process one slot

- 9b, the sized history (`c9b-sized-before`, `c9b-sized-head`) — `sized` read at 1,370 ms a history call, the head's server started with `DISPATCH_TEST_RATE_READING_BEFORE_RESET=10s` after the fake's core counter is set to reset 75 s after the first core read

  the build before walks the history's 32 calls one after another, about 44 s at 1,370 ms, so it meets the deadline as in 9a.
  At the head nothing reads not known, and the result at the sized pull request's oldest commit stands `other_commit`, since its whole history credits nobody.
  The read walks the one history (3 list pages and 28 compare pages), with the same deadline, margin and bound as 9a, and no line of a history read stopped at the deadline.
  The request line's `github_history_calls` equals the fake's count of the read's history calls and 32 (3 list pages, the read of the pull request and 28 compare pages); `/metrics` counts at least that many calls of `envoy_dispatch_github_requests_total{caller="commit_history"}` for installation 804; and the rate reading's line before the core reset of installation 804, which the cell waits for at most 90 s after the first core read the fake recorded, counts at least that many `commit_history` calls in `core_own`

- 9c, the reconcile (`c9c-reconcile-head`) — no read.
  Before its only server start the cell's SQL writes, in the baseline's schema, the sized pull request's head row complete from a cut list at rule 14 and read, which the head's migration leaves incomplete and its rule arm offers; an unread delivery row of it; the delivery settings `PutSettings` writes, with `acme/many-heads-history` as the deploy repository and `octocat`, the sized pull request's author, as the population; and it deletes the reconcile lease's served periods the seed left (`lease = 'delivery-reconcile' or starts_with(lease, 'delivery-reconcile/')`).
  The server starts with `DISPATCH_TEST_RECONCILE_AT_START=1` and its default reconcile interval, and the fake serves history calls at 1,370 ms from before it starts

  the first pass completes the head row and the delivery row, each with a whole read's marker; the head row's refresh writes its Delivery line (`dispatch delivery: a pull request's history was read`) with 31 calls (3 list pages and 28 compare pages; it reads the pull request itself, so the fake serves the row 32) and a whole history, and a later line of the backfill row, which the refresh's memo answers, names 0 calls; the fake serves 3 list pages and 28 compare pages of it, each once, within the pass's 120 calls

- 9d, the histories past the 250 commits GitHub lists (`c9d-read-*` through the results read-through, `c9d-intake-*` through Delivery's intake) — the read-through cells read `y3`, `y4`, `x5` and `y7` in turn, each pull request unannounced, so discovery finds it; the intake cells publish the envelopes of #12003, #12004 and #12005, wait for their head rows, and read `y3`, `y4` and `x5`

  the head credits #12003 to `y3`, #12004 to `y4` and #12005 to `x5`, each complete with a whole read's marker, after the reads and, in the intake cells, after the intake too; the read-through cells also credit #12007 to `y7` the same way after the reads, and the fake answers a page of #12007's compare, whose page 1 passes 1 MiB, with status 200.
  The head reads the pass of each issue its cell reads `yes`.
  The prior build credits #12003 to `held_newest`, #12004 to nobody and, in the read-through cells, #12007 to `held_newest`, from the cut list, so `y3`, `y4` and `y7` read no `yes`; it credits #12005 to `x5`, whom the whole history names too, which reads `yes` beside the head (the control the two builds agree on)

- 9e, a history past the 9,999 commits Dispatch reads (`c9e-a10-head`) — `y10`, with #12010 unannounced

  `y10`'s pass and its result at #12010's head read not known, #12010's head row is incomplete, its compare is read at page 1 alone, and the not-known answer's cause names `acme/many-heads-history` and #12010 on its own request (["Diagnostics"](#diagnostics))

- 9f, a closed, unmerged pull request whose history read is incomplete (`c9f-a8-closed-*` with #12108 and `w8`; `c9f-a10-closed-*` with #12110 and `w10`) — the prior build's read is recorded, and the head's held beside it

  nothing reads not known, and the head's answer equals the prior build's

- 9g, the seeded row (`c9g-seeded-x-*` and `c9g-seeded-y-*`, each starting from the prior build's seed) — `x_seeded` or `y_seeded`, each read first on its server, with no read of the other

  the head reads `x_seeded`'s check as comparing with #12200's head, as a basis and as a subject, fetches the pull requests of `x_seeded`'s result commit once (the prior build's settled answer holds off no read), reads #12200's history, and leaves #12200 credited to `x_seeded` complete with a whole read's marker.
  The head reads `y_seeded`'s pass as no `yes` and #12200 as no basis of it: the cut list's credit is never the answer, for the issue it credits or any other.
  The prior build reads `x_seeded` with no basis of #12200 and `y_seeded`'s pass `yes`, the cut list's credit

- 9h, an earlier request's failed claim (`c9h-claim-head`) and two overlapping reads of two issues (`c9h-overlap-head`) — the claim cell reads the main issue twice in turn under 5(b)'s fault, spent by the first read; the overlap cell reads the main issue under 5(b)'s fault and the second issue under 5(g)'s, at once

  in the claim cell the second read asks GitHub for none of the faulted commit's pull requests, and its cause, the first read's failed claim of that commit, carries the first read's `log_id` as `earlier_log_id` with the claim's moment and error; in both cells each read's causes are on its own `log_id`, and in the overlap cell no diagnostic line of one read names the other's faulted commit (["Diagnostics"](#diagnostics))

- 9i, a stored incomplete row an earlier read left (`c9i-a15-head`) — the fake holds #12015's compare pages 45 s, past the intake's own 40 s history deadline; the cell publishes #12015's envelope and waits for its head row, then writes a record in `commit_pull_reads` that holds #12015's head commit for an hour with this build's marker, answers each of #12015's compare pages 502, and reads `y15`

  the intake leaves #12015's head row incomplete; the read reads some check not known, a diagnostic line of its request names #12015, a cause line of it carries the intake's delivery id, the envelope's event id, as `earlier_log_id` with that read's moment and error, and a line at Info or above names that id as its `log_id` or `read_id`.
  A read that read #12015's history again would meet the 502 and name its own failed read instead, which the judge rejects

- 9j, a planted 502 and 429 on each dependency the comparison reads (`c9j-<dependency>-<status>-head`) — 3 answers of the status for each key the fault matches (a 429 with GitHub's secondary-limit body and `retry-after: 60`), on the commit pulls of the unannounced #404's head (`commit-pulls`), #12003's history compare and its read (`history`, `pull`, each read through `y3`), every compare of the own repository (`merge`), the check runs of #401's head (`check-runs`), and the own repository's read (`repository`)

  some check reads not known, and each not-known check's cause names it on its own request; a diagnostic line of that request names the planted read's repository, its keys and the planted status in its error (["Diagnostics"](#diagnostics)).
  The main issue's read makes one merge read of the own repository, whether the issue's last merge (#1196's merge commit) holds #1100's, where `c-default`'s result is, so the `merge` cells' line names that `commit` and `merge`.
  For `history` and `pull`, the diagnostic line names #12003 in the history repository, for a 429 as for a 502.
  The `check-runs` cells' head is fed no CI and serves it legacy, so its read lists #401's check runs at the fake (["The processes"](#the-processes)).
  A failed read of the stored heads cannot be planted in the real process; the rows of `packages/envoy/internal/dispatch/api/results_diagnostics_test.go` prove it, and each 9j cell's notes say so.
  A GitHub that never answers a history read or a head's check runs is cell 9m's, and one that holds the first request of another route past one try's timeout is cell 9r's

- 9j, a planted 502 and 429 on the App's own calls for a linked repository (`c9j-installation-<status>-head`, `c9j-mint-<status>-head`) — every request of the planted key answers the status (a 429 with GitHub's secondary-limit body and `retry-after: 60`), on the installation lookup of `acme/many-heads-linked-a` (`installation`, the fake's `installation` keyed by the repository) or the mint of its installation's token (`mint`, the fake's `access_token` keyed by installation 802), each read through the main issue.
  The server's rate reading mints a token of each installation as the server starts (`readRates`, `packages/envoy/cmd/dispatch/ratereading.go`), so for `mint` the step before the server starts has the fake mint installation 802's tokens with an expiry 60 s away (`token_lifetime_s`), inside the five minutes before an expiry in which the client takes a token as spent (`tokenExpirySlack`), and each ask of that token mints again.
  Before it sets the fault, the cell waits until the fake has answered a mint of each installation's token, and reads the second issue once, whose reads are all of the own repository, so the own repository's installation and token are known: a rate limit on a call the App's key signs holds every later such call for its Retry-After, and with the own repository's lookup among them every check would rest on the planted call.
  Their head is fed no CI and serves it legacy (["The processes"](#the-processes)), since their judge of `c-ci` rests on the check runs its read lists with the planted repository's token.

  the read exits 0 with a complete answer inside the client's 60 s, and its request line's `elapsed_ms` is at most 50,000, as 9m's and 9r's.
  The read of the linked repository's default branch is the read's first ask of its token, so it fails, and the discovery of each of that repository's results fails with it; a failed discovery in any repository leaves every `before_merge` comparison of the issue unread, as the pull request it missed could be a head of any of them, so every `before_merge` check reads not known for `read_failed` (`readFailedProblems`, and `failedDiscoveryProblems` with the repositories the failure reached as the failed ones), and each is among a cause line's `checks` on the read's `log_id`.
  A result of a repository the failure reached reads `unknown` naming that repository, and a subject of `c-ci` at a head of such a repository reads `unknown` for `read_failed`, since its check runs are read with the same token.
  A cause line names `the repository's default branch` of `acme/many-heads-linked-a`, with an error that holds `mint installation token for acme/many-heads-linked-a` (`delivery.ErrTokenMint`, which wraps a failed lookup and a failed mint alike) and the planted status, and for a 502 the path of the planted call; a rate limit's words name its status and its wait, and no path.
  The branch checks, `c-after`, `c-default` and `d-branch-1` to `d-branch-4`, rest on the own repository alone, whose merges are known, so each answers as the oracle's does, equal as JSON after the normalization of ["Equal to the oracle"](#equal-to-the-oracle).
  The repositories the failure reached are the planted one, and for a 429 each linked repository whose installation the read had not looked up when the limit came, which the fake's counts show as no lookup of it in the read.
  The fake's counts of the planted route and key hold the read to the client's rule (["The App's own calls"](#the-apps-own-calls)): a 502 is 1 to 4 requests, each answered 502, and a 429 is one, after which no call the App's key signs reaches the fake.
  Their control is the head with two changes, run as the head with `RESULTS_MANY_HEADS_CELLS=c9j-installation-*,c9j-mint-*`: a repository read whose token mint failed is read through as one with nothing to learn (`readThroughHead`), and a check runs' read whose token mint failed answers no runs (`scanLegacyCIRuns`), so every check the failure reached answers pass or fail, and each of the four cells must fail on it

- 9m, a GitHub that never answers one route of a history read or a head's check runs, at production's timeouts (`c9m-<route>-head`) — the fake holds every request of the route unanswered until its caller goes away (`never`), and the server keeps production's GitHub settings: each try ends at 20 s at the latest (a check runs' read at 10 s, and the read's 40 s history deadline may end a history read sooner), and a page of a list takes three tries.
  The routes are #12003's commit list (`commit-list`) and its compare pages (`compare`), read through `y3`, and the check runs of #401's head (`check-runs`)

  the head's read exits 0 with a complete answer inside the client's 60 s, its request line's `elapsed_ms` is at most 50,000, and it fetches no key twice.
  Each check the cell names for its route reads its pass, a result or a subject of its pass `unknown` for `read_failed`, or its CI `unread` (`readFailedProblems`): `y3`'s check for the commit list and the compare pages, and `c-ci` for the check runs.
  The `check-runs` cell's head is fed no CI and serves it legacy, so its read lists #401's check runs at the fake (["The processes"](#the-processes)).
  Each check it reads not known is among a cause line's `checks` on its `log_id`, and a cause line of that request names the route's dependency and keys (`hungCauseProblems`): `a pull request's history` and #12003, and `a head's check runs` and the commit.
  A history read of three tries waits out a try past the read's history deadline, 40 s from its wait for a results slot, so the error of its cause line holds `the results read's GitHub deadline passed`; a check runs' read ends at its own 10 s, so its error holds that text or `deadline exceeded`.
  The build before stops a history's commit list and compare pages at its own 40 s history deadline and a check runs' read at 10 s, so it answers those inside the bound too: their controls are cell 8's plants, as each kind's are

- 9r, a GitHub that holds the first request of one route of the read past one try's timeout, inside the bounds `main` keeps (`c9r-<route>-head`) — the fake holds the route's first request unanswered until its caller goes away (`never`, count 1), so the client's own 20 s ends that try, and answers the two retries of a page 502 (count 2); the server keeps production's GitHub settings.
  The routes, each read through the main issue on the 9m fixtures, are a commit's pull requests (the unannounced #404's head, `commit-pulls`); the read of a pull request again, #1001, the merged pull request a pass of `h-selectors` is at, as unproven (`pull-unproven`: before its server starts the cell's SQL credits it by its title, which the migration leaves unproven) or for its time of merge (`pull-merge`: the SQL takes its time of merge away and stamps it with a rule below every build's), whose fake then names #1001 at none of the main issue's commits; the holds compare of `c-default`'s commit and `c-after`'s merge (`compares`); and the own repository's read (`repository`).
  The pages, a commit's pull requests and a pull request's read, retry the timed-out try and meet the two 502s, three tries in all; the holds compare and the repository's read are one call each and make no retry

  the head's read exits 0 with a complete answer inside the client's 60 s, its request line's `elapsed_ms` is at most 50,000, and it fetches no key twice.
  Each check the cell names for its route reads its pass, a result or a subject of its pass `unknown` for `read_failed` (`readFailedProblems`): every `before_merge` check for `commit-pulls`, `c-after` and `c-default` for both pull reads, `c-default` for the holds compare, and every check of the main issue for `repository`.
  Each check it reads not known is among a cause line's `checks` on its `log_id`, and a cause line of that request names the route's dependency and keys (`hungCauseProblems`): `a commit's pull requests` and the commit, `a pull request` and #1001, `a merge a commit holds` with `c-default`'s commit and `c-after`'s merge, and `the repository's default branch` of the own repository, its error holding `deadline exceeded` or `502`.
  Its controls are cell 8's plants, as 9m's are

- 9n, a rate limit on a history's commit list (`c9n-commit-list-403-head`, `c9n-commit-list-429-head`) — `y3` read with #12003's commit list answered 403 with GitHub's rate-limit headers (`x-ratelimit-remaining: 0` and its reset) or 429 with its secondary-limit body and `retry-after: 60`

  as in 9j, some check reads not known with its cause on its own request; Delivery's line of the history read, `dispatch delivery: a pull request's history read met a rate limit`, names the history repository, #12003 and the planted status in its error on that request's `log_id`

- 9o, a pull request read again that fails (`c9o-pull-unproven-<status>-head`, `c9o-pull-merge-<status>-head`) — #1001 prepared as in 9r's `pull-unproven` and `pull-merge`, and its read answered 502 at every try or 429 with GitHub's secondary-limit body

  some check reads not known with its cause on its own request, and a cause line names `a pull request`, the own repository, #1001 and the planted status in its error

- 9q, the intake of a history of 9,999 commits at the history latency (`c9q-intake-width-before`, `c9q-intake-width-head`) — no read.
  Each cell publishes the envelope of #12020, an open pull request of 9,999 commits, the most Dispatch reads whole, one under GitHub's cap of 10,000, whose title, body, branch and commits name no issue, so only a whole read of its history completes its row; the fake serves each of its history calls at 1,370 ms, and its counts start at the envelope

  the head stores #12020's head row complete with a whole read's marker, whose moment (`attribution_whole_read_at`) is less than 40 s, the intake's own history deadline (`intakeTuning.historyTimeout`), after the driver published the envelope; the fake served its 3 list pages and its 40 compare pages and kept `compare_history` at most 2 in flight, the intake's width (`intakeHistoryWidth`).
  Its 44 calls, the 3 list pages, the read of the pull request, compare page 1 and the 39 pages after it two at a time, take 25 rounds of 1,370 ms, about 34 s, about 6 s inside the deadline; the cell's notes give the time from the envelope to the whole read and the peak in flight, so a slow runner shows as a number.
  The build before, which asks the compare pages one at a time, is the control: its 44 calls one after another take about 60 s, so its history read meets the deadline and leaves the row incomplete.
  Its judge (`intakeWidthControlProblems`) holds it to that evidence: `compare_history` at 1 in flight; its last history call ending at least 40 s after the envelope, or a server line of a failed history read of #12020 (`dispatch delivery: a pull request head is attributed without its commit messages`, or the history read's rate-limit line) holding `deadline exceeded` in its `error`; and no whole read of the row inside 40 s of the envelope.
  Where the last history call ends inside 40 s, a history read cut short for another cause, however few compare pages it asked, shows no deadline.
  A control short of any of these fails the run as a negative control that did not fail does.
  Cell 8 holds the head's judge to the head cell's own evidence with its peak moved to 3, with its row read whole 40,001 ms after the envelope, and with its row stored incomplete, and the control's judge to the build before's own evidence with its peak moved to 2, and with its last history call ending 39,999 ms after the envelope and its failed history read's error a status 500 in place of the deadline

### The App's own calls

The 9j cells of the App's own calls hold the fake's counts of the planted route and key to the client's rule, whose files below are under `packages/envoy/internal/dispatch/`.
The lookup and the mint are one request at each ask of the token: `installation` (`githubapp/client.go`) sends one `readREST`, which retries nothing (`readRESTResponse`, `githubapp/rest.go`), and only a context carrying `WithInstallationReadRetry` retries the lookup (`readInstallation`, `githubapp/pages.go`), which the merge window's reconcile alone sets (`WindowReconcile.Refresh` in `delivery/window_reconcile.go`, and `sweep` in `delivery/window_repair.go`, which `Pass` and `Repair` run); `token` (`githubapp/client.go`) sends the mint once.
Neither failure is kept: `ttlCache.get` keeps a lookup only where it answered, and the asks that wait on it at once share one; a mint answered with no rate limit and no 201 forgets the installation's grant (`token`); and `RepositoryTokenWithStatuses` forgets the repository's installation after a failed mint, all in `githubapp/client.go`, so each later ask of the token asks again.
The read asks for the linked repository's token once for its repository read, which `defaultBranchIn` keeps for the read (`api/results_comparison.go`), and once for the check runs of each of its three heads (`readLegacyCIHeads` and `scanLegacyCIRuns`, `api/results_ci_legacy.go`), so a 502 is 1 to 4 requests, each answered 502.
A rate limit GitHub answers is recorded under the scope of its call (`recordRESTLimit`), the App's own for the lookup and the mint, and each later call under that scope is refused before it is sent while the limit holds (`heldLimit`, and the REST transport `buildREST` sets up, all in `githubapp/rest.go`), so a 429 is one request, and no lookup, grant or mint of any installation reaches the fake after it.
The fault answers every request of its key (`count` 1,000,000, where the other 9j cells' is 3), as each ask of the token asks again and a fault spent before the read ends would let a later ask answer.

## The cold-read cells

Each item below names a cold-read cell, then what it runs and what must hold.
Each reads the main issue once with the head's packed client in `--json`, the answer phase included, at production's latency on each GitHub route `productionLatency` names, and, where `RESULTS_MANY_HEADS_PG_DELAY` is `on`, the default, its server reads its database through the delay proxy (["The delay proxy"](#the-delay-proxy)).
Before its server starts, the cell moves every `commit_pull_reads` record past its end, a long hold's as well as a settle's, and the `branch_commits` answers of the 48 commits of the `d-branch` checks past their five minutes, as production's were at the read the cells stand for.
Each records five figures: its request line's `elapsed_ms`, `db_calls`, `db_ms` and `github_calls`, and the fake's peak in flight of each route.
The fake's request counts by route are recorded beside `github_calls` and not compared with it, since a server loop running during the read (the redelivery sweep, the rate reading's boot pass) asks GitHub too.
A head cell's read exits 0 inside the client's bound with a complete answer that the manifest's checks accept (`defaultAnswerProblems`), fetches no key twice and keeps `compare_history` at most 32 in flight, and `coldReadProblems` holds it to:

- `elapsed_ms` at most 50,000, 10 s inside the client's 60 s;

- `db_ms` over `db_calls` at least 3.0 ms a statement, so the read ran at production's database latency, which a read on the database directly (`RESULTS_MANY_HEADS_PG_DELAY=off`) fails where its own statements cost under 3.0 ms each;

- the commit-pulls route's peak in flight at least 17 and at most 32, the most one read takes of the process's results calls;

- and a `github_calls` count on its line.

`coldReadRouteProblems` holds it to a branch compare of each of the 48 commits, as each cold read compares all of them.
The Go tests of the read's GitHub calls (`api/results_call_pool_test.go`, `api/results_history_cost_test.go`, `delivery/commit_history_cost_test.go`) hold their counts and peaks in flight at small scale; only the real process at the fake's latency and through the delay proxy shows the whole read's time.

- 9k, the first read after a deploy (`c9k-first-read-prior`, `c9k-first-read-head`) — from the prior build's seed, on which the prior build read nothing of the main issue.
  Before its server starts the cell credits 41 of the 196 merged pull requests, #1101 to #1141, by title (`title_body`) with no whole read's marker, which the head's migration leaves unproven, and the fake serves each with a branch and a body that name no issue and a title that names it

  the head reads each of those 41 pull requests again once and credits it to the main issue by its title, which names exactly one issue of the repository and so decides with no commit list read: `coldReadRouteProblems` also holds the read to a read of each of the 41.
  The prior build's read is the control: it asks a commit's pull requests 8 at a time, which at 750 ms alone takes about 46 s, so it must end past 50 s, by its request line's `elapsed_ms` or, where the server wrote none, the client's wall time; one that ends inside 50 s fails the run as a negative control that did not fail does, and its five figures are recorded

- 9l, a read after expiry (`c9l-expired-read-head`) — from the cold-read seed (["The cold-read seed"](#the-cold-read-seed)), whose commit-pulls records and branch answers the head's read before wrote; the server starts fresh, so no claim of its own holds a commit

  the head reads the main issue whole again, as above, with no commit-pulls record of the read before holding a commit off GitHub, and compares all 48 commits with the branch again

## Diagnostics

The diagnostics judge (`diagnosticsProblems` in `results-many-heads-answers.ts`) reads the server's whole log, JSON lines and log/slog's text lines alike, and holds each head read of a 5j, 9e, 9h, 9i, 9j, 9m, 9n or 9o cell to its causes.
It reads a cause line's message, the request's and the earlier read's ids and the earlier read's moment and error by the names in `diagnosticFields`:

- the read's request line, the access log's `msg="dispatch: request"` of its route and path, carries the request's id as `log_id`;

- a cause line is `msg="dispatch: a results read could not learn a fact its answer rests on"` at Info or above (the judge takes `INFO`, `WARN` and `ERROR`) with that `log_id`, the `dependency` it read, the keys that name the read (`issue`, `repo`, `commit`, `branch`, `merge`, `number`), the `checks` it served, a list of block ids the text handler writes as `[a b c]`, and the `error`.
  Each check whose answer rests on a not-known read (below) is among some cause line's `checks`;

- a diagnostic line of the request is one of its cause lines, or Delivery's line of a history read of its own that failed (`msg="dispatch delivery: a pull request head is attributed without its commit messages"`, or `msg="dispatch delivery: a pull request's history read met a rate limit"`), which carries the same `log_id`, the `repo`, the `number` and the `error`.
  A diagnostic line names the planted read's `repo`, each key of the read (`commit`, `number`, `merge`, or, for the repository's own read and for 9o's pull request read again, its `dependency`) and the planted status in its `error` (`status 502`, `status 429`, `status 403`); for 9n it is Delivery's line of the history read that met the rate limit, and for the App's own calls the cause line of the planted repository's default branch, whose `error` also holds `mint installation token for` that repository and, for a 502, the planted call's path;

- a never-answering cell's cause lines are held apart (`hungCauseProblems`): a cause line names the route's `dependency`, its `repo` and keys, and an `error` holding the bound that ended the call;

- a cause that rests on an earlier read carries that read's id as `earlier_log_id` where the read named one, its moment as `earlier_at` (Go's zero time where it kept none) and its error as `earlier_error`; the judge holds the claim cell's second read and the 9i read to an id, a moment no later than the cause line, and an error.
  It holds each of the two to a line at Info or above that names that id as its `log_id` or `read_id`.
  [`access-log.md`](../../../docs/site/src/content/docs/dispatch/server/access-log.md) states which lines carry which id on every path of a read.

No diagnostic line of one read names the other read's planted `repo` and keys, so two overlapping reads of two issues never cross.
The claim cell's second read names the first read's commit, since its cause is the first read's failed claim of it.

A not-known check is one whose answer rests on a not-known read, as the server's `restsOnNotKnownRead` counts it: its pass or a result's commit reads `unknown`, its CI or a subject's CI reads `unread`, or a subject of its pass reads `unknown` for `read_failed`, a check whose pass reads `no` beside such a subject among them.
A subject `unknown` for `pass_and_fail` rests on no read: beside a failing subject, which makes the pass `no`, the check asks for no cause line.
A read whose answer is not known nowhere fails, since its planted failure reached no answer.

## What it keeps

Each cell's directory, `cells/<id>/` under the evidence directory, holds:

- `cell.json`: the server's label, commit and binary SHA-256, each read's client with its version and integrity, its command, exit status, wall time, its answers (status, bytes, whether each ended, and when its request reached the proxy and its answer ended), the server's access-log lines for it (`elapsed_ms`, `db_calls`, `db_ms`, `bytes`, `github_calls`, `github_history_calls`, `log_id`) and its own request line, its GitHub requests and fetches in total, its requests by route and the peak in flight in total and by route, the history calls and when the last ended, and the keys fetched twice, the control delay, each delay setting (`delays_set`), the faults and the gate the cell set, the runner's CPU count, the credential table of cell 7, a history cell's evidence (the envelopes it published and when, its judged pull requests' head rows after the intake and after its reads, `/metrics`' `commit_history` calls by installation, the first core read, the reconcile's pass, the intake-width cells' intake) and the reads its diagnostics judge held to their causes, a cold-read cell's five figures (`cold_read`), the notes and the verdict

- `<read>.stdout` and `<read>.stderr`, whole

- `<read>.github-requests.json`: the fake GitHub's counts of the read by route and key, page and attempt, its totals, its peaks and the log of each request

- `exchanges/`: the proxy's record of each exchange and each answer's bytes

- `logs/`: the server's, natsd's, the fakes', the proxy's and, in a stack of the head build, the listener's logs

- `answer.normalized.json` for an oracle, `diff.txt` where a read of cells 2 to 4 or 5i's `--at` read differs from the read it is held to, and `base-difference-<n>.txt` for a fault cell's head read where it and the base's read both answered whole

- `metrics.txt` for c9b-sized-head, `/metrics` after its read, `pass.github-requests.json` for 9c, the fake's counts since its server started, and `intake.github-requests.json` for each 9q cell, the fake's counts since its envelope

The evidence directory also holds `manifest.json`, `provenance.json`, `timings.txt`, the seed's `seed/` directory, the prior build's `seed-prior/` where it ran, the head's cold read's `seed-read/` and `calibration.json` where a cold-read cell was chosen, and `summary.json` and `summary.md`, which lay every chosen cell side by side with the negative controls and every failure.
The run prints `results many heads e2e: PASS` and exits 0 only when every chosen head cell and oracle passed, every chosen control (cell 3's two; the prior build's cells of 9a, 9d, 9g and 9k; the build before's cells of 9a, 9b, 9m and 9q) failed as it must, and every planted input of cell 8 whose input cells ran was rejected.
