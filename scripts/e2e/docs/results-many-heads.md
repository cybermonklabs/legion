# results-many-heads.sh

- `results-many-heads.sh`

  the default results read, `GET /api/v1/issues/{key}/results` as the packaged `dispatch results` command makes it, compares every open pull-request head of a large issue inside the client's 60 s bound, driven through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own, the e2e harness's fake Envoy and fake GitHub, the head's real Envoy listener, through which the head's CI reaches Dispatch's CI record, and a capturing proxy between the command and the server:
  the head answers what the baseline answers with no delay, in full, brief, JSON, `--at` and the v2 checks route;
  with a control delay on each commit-pulls request the baseline times out through released client 21.93.0 and the head answers whole through that client and the current one;
  three released clients read the head as they read the baseline;
  a failed GitHub discovery of a result's pull requests reads not known for `read_failed` at the head, never `other_commit` and never a pass of a narrowed comparison, and names no linked repository whose discoveries all answered;
  the head's packed client prints such a check's pass with the cause first and the heads Dispatch knows, where the released 21.104.0 prints its tally alone;
  one read asks GitHub each dependency key once;
  a merged pull request whose history is longer than GitHub's 250-commit list, which the head's listener takes from GitHub's webhook, is credited to the issue its whole history names, on its head row, on its delivery row and in the results answers, after its intake, after a delivery reconcile pass and after a later event;
  and every credential class a process reaches without a broker or an OIDC issuer is answered at the head as at the baseline

```sh
# On any Linux host with the tools below, after `bun install --frozen-lockfile` at the checkout's root:
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/results-many-heads.sh     # → "results many heads e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Record the checkout's commit with the result.
Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `git`, `tar`, `jq`, `nproc`, `sha256sum`, `base64`.
Cases: `c1`, `c2`, `c3`, `c4`, `c5a`, `c5b`, `c5b2`, `c5c`, `c5d`, `c5e`, `c5f`, `c5g`, `c5h`, `c6`, `c7`, `c9`.
It reaches the checkout's origin for the baseline and the npm registry for the released clients.
Run it on a Linux host, not in an issue pod: it builds two servers and makes about eighty cold reads.
The proof holds the head's whole answer to the answer of one frozen baseline commit, and that baseline's timeout under the control delay is its negative control, which no later commit can keep, so the first intended change to the results answer would fail a run of `main` for a change that is no defect.
The wall times are the runner's, and the evidence records its CPU count.

## What it proves

It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) on the wire, through the packaged client a reader runs:
the head's answer to an issue with ten open pull requests in three repositories, whose six history checks hold 630 results at 516 commits, equals the baseline's undelayed answer, every `before_merge` check names each of the ten heads as a subject, and nothing is cut.
It also proves what the head answers where GitHub fails it:
a failed discovery of a result's pull requests leaves the check not known, and a failure the baseline already answers as not known stays that way.
Cell 5h proves the words the head's client prints for that answer beside a released client's.
The once-per-key gate proves that one read asks GitHub for each dependency key once, by the fake GitHub's own counts.
Cell 9 proves that Delivery credits a merged pull request of more commits than GitHub lists from its whole history, through the listener's webhook, the intake, a delivery reconcile pass and a later event, on both stored rows and in the results answers that rest on them.

The delay of cells 3, 4 and 6 is 130 ms on each commit-pulls request, which the fake GitHub holds.
It is a stated control, not a measured GitHub latency:
the baseline asks for 486 historical commits one at a time, so 130 ms each is past the client's 60 s on its own, while the head asks eight at a time.
Every line of the run that names the delay says so.

## Inputs

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1` ([`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer), whose role may create databases.
  The run creates two databases of its own there, `results_many_heads_<tag>_seed` and `results_many_heads_<tag>_cell`, through [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `run_database_url`, and drops both when it passes; a failed run keeps those it created and names them.

- `RESULTS_MANY_HEADS_BASELINE` — `f6e969538d9747d457ad3cf40e39593b7e7e07c6`

  the commit the baseline server is built from, fetched by name from the checkout's origin into a repository under the work directory, so the checkout's own clone takes no object of it.
  The default is the last `main` before the results read fetched the pull requests of its historical commits eight at a time:
  it fetches them one at a time, which is the read whose timeout the head repairs, and its undelayed answer is the oracle every head answer is held to.

- `RESULTS_MANY_HEADS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`, kept and printed

  where the run writes its evidence (below)

- `RESULTS_MANY_HEADS_DISPATCH_PORT`, `RESULTS_MANY_HEADS_PROXY_PORT`, `RESULTS_MANY_HEADS_ENVOY_PORT` and `RESULTS_MANY_HEADS_GITHUB_PORT` — unset: the run holds them

  Unset, every stack's server serves on one port a [`lib/held-port.py`](lib/held-port.md) keeper holds for the whole run (`DISPATCH_LISTEN_FD`), so the seed's and each cell's server have the same URL, and each stack's proxy, fake Envoy and fake GitHub bind port 0 and report the port they got ([`lib/report-port.sh`](lib/report-port.md)); `stack.json` names them.
  Set, a port is used as given, refused when something already answers on it or when it lies inside the machine's ephemeral port range ([`lib/port-range.sh`](lib/port-range.md); a gVisor pod's is 16000–65535), where a client socket of the run itself can hold it, and the ports given must differ.

## The processes

The servers are the real `envoy-dispatch`: the head, built from the checkout, and the baseline, built from an archive of the baseline commit's `packages/envoy`.
The run prints each one's commit and SHA-256.

The clients are the packaged `dispatch` command, each run from its own package's `bin/dispatch` and never from `bin/dispatch.ts`:
`head`, this checkout packed as the release packs it ([`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh) `pi-envoy`);
and `latest`, `21.93.0`, `21.56.0` and `21.104.0`, the released `@sjawhar/pi-envoy` of the npm registry, each tarball held to its `dist.integrity`.
`latest` is whatever the registry names when the run starts, 21.93.0 is the client most reads of the route came from, and 21.56.0 is the oldest client that read it; cell 4 reads those three.
21.104.0 is the client cell 5h reads beside the head's.
The run prints each version it took.
Each run of a client gets a home of its own, the run's session, the proxy's URL and the agent token, and nothing else of the caller's (`runDispatchCommand`, [`lib/dispatch-results-rig.ts`](./lib/dispatch-results-rig.md#libdispatch-results-rigts)).
The driver also supplies the harness-only preload and its logical-read and receipt-file settings ([`lib/results-many-heads-consumed.ts`](lib/results-many-heads-consumed.md)).

The capturing proxy, `results-many-heads-proxy.ts`, sits between the client and the server.
It records each exchange's status, its bytes and whether the answer ended, because the server logs `status=200` for an answer whose client gave up after part of it.
It writes every credential header as `<redacted>`.
The preload tags each request with its CLI invocation's logical-read id, which the proxy records and removes before forwarding.
The proxy appends `results-exchange/<n>` to the upstream user agent so its response can be paired with the exact server access line, and returns the exchange number in `x-results-exchange` on results and checks responses.
The observer records the exchange number, status, byte count and SHA-256 only after the client has consumed the whole response body.
The hedged client buffers each attempt's stream before choosing one and then reads the chosen response as text, preserving its headers, so a cancelled loser leaves an exchange but no consumed-response receipt.
The judge requires the receipt to name an attempt of that invocation, match its captured bytes and exactly one server request, and, for `--json`, equal the answer printed by the client.
Missing, conflicting or uncorrelated evidence fails a read that expects an answer, except in a base cell that is only recorded; no first, last or merely successful exchange substitutes for the consumed answer.
The timeout controls expect no consumed response, so an empty receipt list is valid only there, when the client exits with the required timeout after the unchanged deadline, and in a base cell that is only recorded.
The invocation's wall time remains the bound, including the time before a second attempt starts.
Every attempt, cancelled response, byte count and access line remains recorded, and the once-per-key gate still counts all attempts together.
Captures without consumed-response receipts cannot establish which response the client consumed.

The fake GitHub (`packages/dispatch/e2e/fake-github.ts`) answers every route the results read calls, and counts each request by its route, its key, its page (each page of a comparison counts as page 1) and its attempt, which `GET /__fixture/requests` answers beside the check-runs counts.
A key is what the results read keys a dependency by: a repository and a commit for a commit's pull requests and, for the baseline, a head's check runs, a repository and a number for a pull request and its commits, a repository and the two sides of a comparison, a repository for its installation and repository reads, and an installation id for its grant and token.
A request is the next attempt of the one before it at that key and page only where that one was answered 502 or 504, or its caller went away first, the answers Dispatch's GitHub reads retry;
a fetch is the first page of a key at a first attempt, so a key fetched again later in the read is a second fetch.
The driver sets each cell's delay (`PUT /__fixture/delays`), faults (`PUT /__fixture/faults`, a status and a count for each key) and gate (`PUT /__fixture/gate`, `POST /__fixture/gate/release`), and empties the counts before each read (`PUT /__fixture/requests`).
None of them is set until a fixture sets it.
It also answers a seeded pull request's commits from its `messages` list, an empty list when unset, and 404 for an unseeded pull request.
As GitHub does, it lists the newest 250 of those commits alone, answers a read of the pull request with `commits`, the length of the whole list, and with `base.sha` where the seed names `base_sha`, serves a comparison at up to 250 commits a page, and names the next page of either list in a `Link` header while one remains.

The run keeps `verification-results.sh`'s isolation.
It drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything.
Each stack gets a NATS of its own, the fake Envoy, the fake GitHub, the server with only the settings it names, given through its environment (`start_with_settings`), with an agent token minted for the run and a throwaway RSA App key, and the proxy.
Among those settings the delivery reconcile's interval is 720 hours (`DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL`), in place of five minutes, so its first pass, drawn uniformly within one interval of each server's start, almost never lands in a cell: the stacks run one after another for about 950 s in a run, so the chance is about 950 s in 720 hours, 0.04%.
That pass reads GitHub on its own timer with the client the results read uses, and the client carries a caller's kind in the request's context alone, never on the wire, so the fake GitHub cannot tell its requests from the read's.
A pass inside a read counted its fetches as the read's and failed the once-per-key gate in one cell of two runs in a row (`c5d-head`, then `c4-latest-head-delay-full`).
Cell 9 alone runs a pass on purpose, at a second start of its server, and runs no read while that pass runs (below).
A head cell's stack also gets the head's real Envoy listener on its NATS, started before the server through `packages/dispatch/e2e/run-github-listener.sh`, with GitHub's webhooks and the CI copies on (`ENVOY_GITHUB_CI_COPIES=on`) and a webhook secret minted for the run.
The head build reads a check CI proves only from Dispatch's CI record, which its CI intake fills from those copies, so before the cell's reads the driver posts each CI run of the case to that listener as GitHub delivers it, signed (`feedCIRecord`): the run's `check_run`, its suite's `workflow_run` and the suite's completed `check_suite`, with the ids, times and URL the baseline reads of the same run at the fake GitHub (`ciRunsOf`, `ciDeliveriesOf`).
The `check_run` and the `check_suite` also carry the suite's `created_at`, the workflow run's start, as GitHub's do.
It first waits until the intake has recorded its position `dispatch-ci-copies` (a row of `ci_event_positions`), then records an activation of the CI lane on 2000-01-01 in the cell's database (a `ci_lane_controls` row, generation 1, as the intake writes one but for its time), and then waits until the intake has applied each delivery (its `ci_*` claim in `applied_deliveries`, no hold of it in `ci_event_held`; a row of `ci_event_parked` fails the cell).
The record reads no head whole before an activation, and reads a fact whose GitHub time is not more than 5 minutes after the latest activation as incomplete, so without it c-ci would read unread at every head.
Cell 7 reads no check's answer and counts the events around its first read, and cell 9 reads no check that CI proves, so their stacks are fed nothing.
No credential is printed or written.

Every cell starts cold: the cell's database is dropped and copied again from the seeded one (`CREATE DATABASE … TEMPLATE`), and a new NATS, fakes, server and proxy start for it, so no cell takes another's claims, branch answers or learned heads.
A cell the driver's `cells` list marks `reconcile`, cell 9 alone, has its database prepared before its server starts (`results-many-heads.ts prepare <id>`), and its server is stopped and started again once, with the same settings and `DISPATCH_TEST_RECONCILE_AT_START=1`, between the driver's two calls (`cell <id> <stack.json>`, then `cell <id> <stack.json> reconciled`).

## The represented case

The driver, `results-many-heads.ts`, seeds it once, on the baseline server, through Dispatch's routes and the normalized `pull_request` envelopes, as `verification-results.ts` seeds its cases; `results-many-heads-fixture.ts` is its one definition, and every name and commit in it is synthetic.
The head migrates each copy forward as it boots, as a release that rolls over the baseline's database does.
Cell 9 adds its own issues and pull request to its cell's copy alone, so the seed holds none of them.

- The issue's project resolves to `acme/many-heads-own`.

- Ten open pull requests: four in the own repository and three in each of `acme/many-heads-linked-a` and `acme/many-heads-linked-b`, which the issue's external links claim.

- 196 merged and 36 closed pull requests in the own repository.

- Six history checks holding 630 results at 516 distinct commits (529 at 515, 50 at 40, 38 at 37, 7 at 4, 4 at 4 and 2 at 2), with commits repeated across sibling checks.

- `h-selectors` holds a pass at nine heads and none at the tenth, so it reads `no`; `h-root` holds a pass at every head and reads `yes`; `h-view-scope` holds a pass at one head beside a fail at another and reads `no`.

- `c-left-behind` holds a pass at the head a push left behind (`other_commit`); `c-retracted` holds a pass at every head with the one at #402 retracted; `c-closed` holds passes at earlier heads of closed pull requests only; `c-ci` is proved by CI, from a passing check run at each open head, which the baseline lists at the fake GitHub and the head reads from Dispatch's CI record; `c-after` is an `after_merge` check and `c-default` a `default_branch` one, each with a pass at a merge commit the default branch holds; empty checks make the document's 34.

- The own repository's #404 is announced by no envelope.
  Its head is the commit of recorded results, the fake's commit-pulls answer of that commit names it, its title, body and branch name no issue, and its commit message names the issue, so only the read's discovery and attribution make it one of the ten.
  The seed records the results while the fake's commit-pulls answers name no unannounced pull request, since recording a result reads its commit's pull requests through and would otherwise store the head the read must find.
  `h-selectors`' missing tenth head is #404, so a read that leaves it out reads a pass that does not stand.

- A second issue has three merged pull requests and an open one, #2010, that no envelope announces:
  only the discovery of one historical result's commit reveals it.
  It holds a pass at the final head of its last merge.

The manifest the seed writes holds the case's keys, the fake's seed, and what a whole read must answer.

## Equal to the oracle

"Equal to the oracle" means the two answers are equal as JSON after this normalization, applied to both (`normalizeAnswer` in `results-many-heads-answers.ts`):
every UUID wherever it stands in a string becomes `<id:n>`, numbered in the order a walk of the answer with sorted keys meets them;
every RFC 3339 time becomes `<time>`;
every URL that has a query becomes `<url …>` with its query's parameters sorted by name, each value decoded and encoded again, so two spellings of one value (`:` and `%3A`, `%20` and `+`) compare equal and a different value still differs ([`lib/url-query.ts`](lib/url-query.md));
each fake GitHub origin the run's stacks recorded (the `github_url` of the seed's and every cell's `stack.json`) becomes `<fake-github>`, where it stands as a whole origin, since each stack's fake GitHub listens on a port the kernel chose and a CI detail names the URL it failed on; another host or port still compares;
and object keys are sorted.
Before that, two fields the head adds are taken off the answer under test, each only where the answer it is held to lacks it at the same place and it holds the one value the run knows (`withoutKnownAdditions`):
a check's `repo` (under `checks`, or `items` on the v2 checks route) where it names the check's own repository, the repository of the check's issue (`issue_key`), `acme/many-heads-own` for both issues, the project's default, since neither names one of its own;
and the `url` of a check's `ci` or of a subject's `ci` where it is the link of the CI run the run fed at that object's own repository and commit (`ci.repo`, `ci.commit`), `https://github.com/<repo>/runs/<id>` (`checkRunLink`), as the fed `check_run`'s `html_url` is.
A `repo` naming any other repository or on a check of an issue the run did not write, and a `url` naming any other link, stay a difference; where both answers hold the field, the two compare as they are.
A missing field is no difference: the rules take a field off where it is, and do not require it, so an answer that stopped naming `repo` or `url` would still equal the baseline's.
The URL rule is there because a query's order carries no meaning and two builds may write the same request's query in either order: since #9595 (`6261507a`) the GitHub client builds it with Go's `net/url`, whose `Encode` sorts the keys (`?filter=all&page=1&per_page=100`), where the frozen baseline wrote it by hand (`?filter=all&per_page=100&page=1`), and a CI detail names that URL.
The `repo` rule is there because since #12616 (`278819222ed2`) each check names its issue's repository, and the `url` rule because since #11860 (`f21cc71f56fd`) each CI object names its run's link; the frozen baseline names neither, and moving the baseline would lose its timeout under the control delay, the run's negative control.
Nothing else changes: an answer, a reason, a commit, a pull request's number, a count and the order of every array compare as they are.
The mapping of each id is kept beside each oracle's normalized answer.
The printed text is compared the same way, line by line, with a printed date and time and an age (`12 minutes ago`) replaced too (`normalizeText`).
A `--json` read's printed text is the answer.
Where each side's printed text is exactly its parsed answer printed again with two-space indents and a closing newline, the two fields are taken off the one under test by the same rules and it is printed again that way before the comparison; otherwise the two texts compare as they are, so a change of whitespace, escaping or number format in either side's printing is a difference (`printedPair`).
Every comparison lists every difference, with no limit and each value whole, in a file of the cell's directory: a cell held to another cell's read (cells 2, 3 and 4) and cell 6 in `diff.txt`, path by path and, for the printed text, line by line; cell 5d in `base-difference-<n>.txt`, cell 5e in `oracle-difference-<n>.txt` and cell 5f's second read in `first-read-difference-<n>.txt`, where `<n>` is the read's number.
Where two arrays differ in length, the line `<path>: N items, want M` comes first, then each item one side lacks, whole, with neither added field taken off: `<path>[i]: <item>, want absent`, or `absent, want <item>`.
Cell 5h names its words in the cell's problems alone.
A problem line counts an answer's differences by kind, each path with its indices written `[*]` beside its two values, cut at 200 characters for the count alone, and names the first five kinds (`diffSummary`), so a line like `34 differences: 34× $.checks[*].repo: "acme/many-heads-own", want absent` says that one kind is every difference.

Beside the oracle, each healthy default read is held to the manifest itself (`defaultAnswerProblems`):
every check in the document's order, each `before_merge` check comparing with the ten open heads and the 196 merged ones and naming exactly the ten as subjects by repository, number and commit, each stated pass, each result standing where the manifest says, and the retraction.

## The cells

Each item below names a cell, then what it runs and what must hold.
The driver's `cells` list is the order they run in.
The `Cases:` field above names these cells, `c1` to `c7` and `c9`, and the report writes a receipt for each one whose cells all ran, which a build Job holds the run to ([Script steps](daemon-go-job.md#script-steps)).
It writes them before it runs cell 8, so a run that judged every cell and then could not read what they kept is a failed run, not a run without evidence.
Cell 8 is no case of its own: a run that reports every cell and exits 0 reached the end of the report, which runs cell 8 on the way.

- 1, the oracle (`c1-*`) — the baseline with no delay and the head's packed client:
  default full, `--brief`, `--json`, `--at` an open head, `--at` a commit that heads nothing, `GET /api/v2/issues/{key}/checks`, and `--json` of the second issue

  each exits 0 with a complete answer that the manifest's checks accept, but for the v2 checks route's, which is held to its completeness alone here and to cell 1's answer in cell 2; a failed oracle fails the run, since nothing can be judged against it

- 2, the head with no delay (`c2-*`) — the same reads

  each equals its oracle, in its answer and its printed text, inside the client's bound, no key is fetched twice, and no check runs are asked of GitHub: every head read (`boundProblems`) takes CI from Dispatch's CI record alone

- 3, the control delay (`c3-*`) — the baseline full and brief through released client 21.93.0, then the head full, `--brief` and `--json` through the head's packed client

  the baseline's two reads are the negative control: each must exit non-zero at the client's 60 s with `The operation timed out.`, and a baseline read that completes fails the run.
  Client 21.93.0 asks only once and has the same 60 s deadline.
  The current client asks again after 10 s without progress, and the baseline can share work between those requests and finish before 60 s, so that client no longer demonstrates the baseline timeout.
  The guide's most-used released client, 21.93.0, is the control client, not an identified version from the original report.
  Its paired head reads are `c4-21.93.0-head-delay-full` and `c4-21.93.0-head-delay-brief`, with the same issue, data, delay and bound, held to that client's undelayed baseline answers.
  The head's three current-client reads exit 0 under 60 s, each equal to the oracle, with every physical attempt counted by the once-per-key gate.

- 4, each released client (`c4-<client>-*`) — the baseline with no delay, full, `--brief` and `--at`, which are that client's own oracle; the head with no delay, the same three; and the head with the delay, full and brief

  the head's reads equal the client's own baseline reads, and the delayed ones exit 0 under 60 s

- 5a–5f, including 5b2, faults, base beside head, each read in `--json` (`c5*-base` and their paired `c5*-head` cells).
  Dispatch retries a timeout, a 502 and a 504 alone, so a 502 is three requests and one fetch, and a 500 or a 403 is one request.
  Each base cell in 5a–5f is recorded, and each paired head cell keeps a file of its differences from the base (`base-difference-<n>.txt`).

  - Where the head reads a failed discovery as not known (`failedDiscoveryProblems`): each result at the failed commit reads `unknown` for `read_failed`, every other result of a `before_merge` check holding one that the oracle places at no basis reads the same, a result of such a check the oracle places at a basis stays there, each `before_merge` check reads its pass `unknown` for `read_failed`, from `yes` and from `no` alike, and each subject the read still names keeps the oracle's answer.

  - An `after_merge` or `default_branch` check under (a), (b) and (c): every issue of the fixture holds a known merge, so a failed discovery of a repository can change only that repository's merges, and each result of the check that is of a repository whose discovery the cell fails reads `unknown` for `read_failed`, while every other result stands as the oracle's does.
    The check's pass follows the newest result that counts, in the order the answer lists them, as the server's `newestResultStands` does: the first of a failed repository makes it `unknown` for `not_placed`, the first the oracle reads at a basis or unknown makes it the oracle's pass, and with neither it is the oracle's pass.
    So `c-after` and `c-default`, each holding one pass at an own merge commit, read that result `unknown` for `read_failed` and the pass `unknown` for `not_placed`.
    The case of no known merge, where a failed discovery in any repository leaves every result and the pass of a branch check unknown while it keeps its bases, is held by the Go rows of `TestAFailedDiscoveryLeavesTheCheckNotKnown` and not by this proof.
    In (b2) such a check may read its pass not known, or else answers as the oracle does.

  A result that reads `unknown` for `read_failed` names a repository (`commit_stands.repo`, which a client prints as the repository whose read did not answer) only where it is of a linked repository whose discovery the cell fails, and then names that one, so a result of a linked repository whose discoveries all answered, or of the own repository, names none.
  The fixture's discovery faults affect the own repository alone, so the live repository judge requires omission of `commit_stands.repo` on results of answered linked repositories and of the own repository.
  The existing Go test `TestAFailedDiscoveryLeavesTheCheckNotKnown` covers the positive rows that require naming the linked repository whose discovery failed; this live fixture does not exercise them.
  The driver derives the repositories each cell fails from its fault and the manifest (`failedDiscoveryRuleOf`): (a), (b) and (c) fail commits of the own repository alone.
  (b2) fails the own repository's alone too: the fake answers each repository under the installation its seed names, mints each installation a token of its own and holds a request by the installation of the token it carries, and the manifest gives each of the three repositories an installation of its own, so the gate on the own repository's installation holds no request of a linked one

- The individual faults in cells 5a–5f:
  (a) the commit-pulls of the commit whose discovery names the unannounced #404 answers 502 until the retries are spent: the base reads `other_commit` and leaves the checks as they were, `h-selectors` among them reading a pass over nine heads; the head reads as above, after three requests.
  (b) the same commit answers 500: the same, after one request.
  (b2) the first commit-pulls request under the own repository's installation answers 403 with GitHub's rate-limit body and headers, and the fake gate holds every later request under that installation until the server has recorded the installation's hold (`github_rate_limits`), or 45 s have passed, then releases them: no request under that installation may arrive after the release, every discovery the hold refused reads as above at the head, and the requests the gate held are kept apart, never read as duplicates.
  (c) the commit-pulls of five earlier heads of closed pull requests answer 500: the base reads `other_commit`, the head as above.
  (d) every comparison of the own repository answers 500 once: base and head give the same answer, a branch check's result the failed compare decides is `unknown` and none reads `other_commit`, while a result a stored fact places (the merge commit itself) keeps its basis.
  (e) the check runs of #401's head answer 500: the baseline, which lists them, reads `c-ci`'s pass not standing, while the head asks GitHub for no check runs and reads `c-ci` from Dispatch's CI record, so its answer equals the undelayed oracle's, with `c-ci`'s pass standing; the base's answer is recorded beside it.
  (f) #404's commits answer 500 every time: the base compares without that head and with no error, while the head reads every `before_merge` check's pass `unknown` for `read_failed`, and a second read on the same server and database, after the first stored the incomplete row, reads the same, compared with the first read as it came, with neither field taken off.
  The differences in (a) to (c) and (f) are the failed-discovery rule's, named in the cell's notes

- 5g, the second issue — its revealing commit's commit-pulls answers 500, read in full, `--brief` and `--json`, base beside head

  the head keeps the three merged bases and the last merge's final head as a subject with its pass, and reads the check's pass `unknown` for `read_failed`, never a pass of the merged-only comparison; the base's answer is recorded beside it

- 5h, the words of a pass not known (`c5h-head`) — the head with (b)'s fault, set again before the second read, and two reads of `--brief` on its one cold stack: the head's packed client, then the released 21.104.0

  each read exits 0 inside the client's bound with a complete answer, and no key is fetched twice in it.
  Each `before_merge` check of the head client's answer that reads its pass `unknown` for `read_failed` and names heads (`readFailedWordsProblems`), `h-selectors` among them, prints in the head's text `A pass stands: not known, as a read Dispatch made did not answer, so a head may be missing; <k> of the <n> heads Dispatch knows read yes.`, and in the released text `A pass stands: not known, as <k> of <n> heads read yes.` with the same counts and neither `so a head may be missing` nor `heads Dispatch knows read yes`.
  `h-selectors` reads 9 of the 9 heads Dispatch knows, every open head but the unannounced #404.
  The head's text names no linked repository whose discoveries all answered as one whose read did not answer (no `a read Dispatch made of acme/many-heads-linked-a did not answer`, and none of linked-b), since (b) fails the own repository's discovery alone.
  The cell's notes name the pass line each client printed for `h-selectors`, and `read-1.stdout` and `read-2.stdout` hold both texts whole.
  The released client is a fixed version because the cell needs one that predates these words and prints the tally: 21.104.0 is the first release that prints `<k> of <n> heads read yes` for such a check (21.103.0 prints no tally, and 21.93.0 prints `A pass stands: not known` alone), and it predates the head's words, so the cell reads the same on every run however the registry's `latest` moves

- 6, two default reads at once — the head with the delay, and the baseline with no delay

  both head reads exit 0 under 60 s, and each invocation's independently correlated consumed answer and printed text equal the oracle's; any difference, missing receipt or uncorrelated response fails the head cell.
  The fake cannot tell which read made a request, so the cell records the fetches and the requests of the two reads together, the baseline's beside the head's, claims no count for either read alone, and gates nothing on them

- 7, credentials (`c7-base`, `c7-head`) — the person mints a personal token of scope `person`, a read-only one and one it revokes at once; then each class `credentialOf` (`packages/envoy/internal/dispatch/api/server.go`) resolves without a broker or an OIDC issuer reads the issue's results through the proxy, the read-only token's read first, with the rows of `pull_request_heads`, `branch_commits` and `events` counted on both sides of it

  the head answers each row as the base does (`credentialProblems`): the sign-in cookie 200, no credential 401, a Basic header and an empty bearer 401, the shared agent token 200, the personal token 200, the read-only token 200 with the three counts unchanged and 403 `READ_ONLY_TOKEN` on a write route, a revoked token, an unknown bearer and a JWT-shaped bearer 401, and a `DPoP` presentation with no broker 401 `UNAUTHORIZED`

- 8, the checker's own negative controls, run by the report over what the cells kept

  each planted input must be rejected for the fault it plants, or the run fails: the oracle with one open head removed (a missing basis or subject naming that head), the oracle with `c-left-behind`'s stale pass moved to `yes` (that pass), the `--at` answer in place of the default answer (a count of bases), a CI detail whose GitHub URL differs from the one it is held to in a query value and not only in its order (that detail, so the query rule moves order alone), a CI detail on one recorded fake GitHub origin whose path differs from the one it is held to on another (that detail, so the origin rule replaces the origin alone), a CI detail on a host no stack recorded, and one on `127.0.0.1` at a port no stack recorded (that detail, so only recorded origins are replaced, not any loopback port), `c2-json`'s answer with its first check's `repo` naming the first linked repository, held to `c1-json`'s (that check's `repo`, so the `repo` rule accepts the check's own repository alone), `c2-json`'s answer with `c-ci`'s first subject naming the second subject's CI run link, held to `c1-json`'s (that subject's `url`, so the `url` rule accepts the link of the run fed at that subject's own head alone), `c2-json`'s answer with `c-ci`'s own `ci` naming a subject's run link, not its own run's, held to `c1-json`'s (that check's `url`, the same rule on a check's own `ci`), `c2-v2`'s answer with its first item's `repo` naming the first linked repository, held to `c1-v2`'s (that item's `repo`, the same rule under the v2 route's `items`), `c2-json`'s answer with `c-ci` holding one extra subject, a copy of its first at another commit, held to `c1-json`'s (that subject, written whole as `…subjects[10]: {…}, want absent`, so a longer array lists what it adds), `c2-json`'s printed `--json` with only its indent changed to four spaces, held to `c1-json`'s printed text (its lines, so a change in the printing alone is a difference), `c2-full`'s GitHub counts with one key fetched once more inside its read (that key, by `oncePerKeyProblems`, so the gate still sees an extra fetch in a read), a credential table in which the unknown bearer, refused at the base, is answered 200 at the head (that row's difference), `c5b-head`'s answer with one linked result that reads `unknown` for `read_failed` naming its linked repository, whose discoveries all answered under (b) (that result's repository, by `failedDiscoveryProblems` under (b)'s rule), `c5b-head`'s answer with `c-after`'s own result and pass put back to the oracle's, `at_basis` and `yes`, under the own repository's failed discovery (that result, by `failedDiscoveryProblems` under (b)'s rule), and `c5h-head`'s head text with `h-selectors`' words replaced by the released tally line (`h-selectors`' pass line, by `readFailedWordsProblems` under 5h's rule)

- 9, whole-history credit (`c9-whole-history`) — the head alone, the one cell that holds a pull request past GitHub's 250-commit list

  Before its server starts, the driver writes the cell's delivery settings: `acme/many-heads-own` is their deploy repository and the pull request's author their one population author.
  The cell makes three issues of the project, own, bystander and unrelated, each with one `before_merge` check, `w-history`, and one result at a commit of its own that no pull request holds.
  It seeds the fake GitHub with `acme/many-heads-own#3001`, merged, labeled `non-task`, of 300 commits: commit 20 carries the trailer `Dispatch: <own>`, commit 280 `Dispatch: <bystander>`, and its title, body and branch name no issue.
  So GitHub's 250-commit list of #3001, commits 51 to 300, names bystander alone, and its whole history names own first.
  Then it takes three steps, and after each one reads the results of the three issues with the head's packed client (`--json`) and keeps #3001's head row and delivery row:
  the intake, which takes GitHub's `pull_request` `closed` delivery of the merge, posted signed to the stack's listener, until the intake has claimed its `pull_request_head` and `pull_request` effects and acknowledged it;
  a delivery reconcile pass, which the server runs as it starts again with `DISPATCH_TEST_RECONCILE_AT_START=1` on the same database, fakes and listener, until the pass has recorded its period in `duty_passes`;
  and a later event, a `labeled` delivery, until the intake has claimed its `pull_request_head` effect and acknowledged it.

  each read exits 0 inside the client's bound with a complete answer; after each step #3001's head is a basis of own's answer alone, never of bystander's or unrelated's, and the head row and the delivery row each credit own; unrelated's answer after the pass and after the `labeled` delivery equals its answer after intake; the intake's effects are claimed, the pass records no error, and no pass ran before the restart.
  A build that takes a merged pull request's 250-commit list as its whole history credits bystander, and fails the cell with bystander named after each step.
  The cell's notes name, after each step, the answers that hold #3001's head, the two rows, the GitHub calls of the step whose keys name #3001 or its head, with its calls of every other key counted by route, and each read's calls by key

The once-per-key gate holds every head cell that runs one read at a time (cells 2 to 5): a key fetched twice in that read, a page past the route's bound, or a page past three attempts fails the cell.
Cell 8 plants `c2-full`'s counts with one key fetched once more, which the gate must reject.
Cell 6's GitHub counts are recorded and not gated.
Cell 9's reads are held to the client's bound and to a complete answer, and not to the gate: its notes record their GitHub calls by key.

## What it keeps

Each cell's directory, `cells/<id>/` under the evidence directory, holds:

- `cell.json`: the server's label, commit and binary SHA-256, each logical read's id, client with its version and integrity, command, exit status, wall time, consumed-response receipts, every physical answer (exchange number, status, bytes, whether each ended), the server's access-log lines paired by exchange (`elapsed_ms`, `db_calls`, `bytes`, read by name in either form the server writes the line, [`lib/dispatch-request-line.ts`](lib/dispatch-request-line.md)), any uncorrelated exchanges or access lines, GitHub requests and fetches in total with the peak in flight and the keys fetched twice, the delay, faults and gate the cell set, the runner's CPU count, the credential table of cell 7, the notes and the verdict

- for cell 9, `whole-history.json`: the keys of its three issues and, for each step, what the step did, its rows, its reads and its GitHub calls; `<step>.github-requests.json`, the fake GitHub's counts of each step (`intake`, `pass` and `labeled`); and its reads, named `<step>-<issue>` (`intake-own`, …)

- `<read>.stdout` and `<read>.stderr`, whole

- `<read>.consumed.jsonl`, when a response body was consumed: every whole-body consumption receipt from that invocation, without response content or credentials; a timeout control that consumes no body creates no file

- `<read>.github-requests.json`: the fake GitHub's counts of the read by route and key, page and attempt, its totals, its peaks and the log of each request

- `exchanges/`: the proxy's record of each exchange and each answer's bytes

- `logs/`: the server's, natsd's, the fakes' and the proxy's logs

- `answer.normalized.json` for an oracle, `diff.txt` where a read of cells 2 to 4 or cell 6 differs from the read it is held to, `base-difference-<n>.txt` for a fault cell, `oracle-difference-<n>.txt` for cell 5e and `first-read-difference-<n>.txt` for cell 5f's second read

The evidence directory also holds `manifest.json`, `provenance.json`, the seed's `seed/` directory, and `summary.json` and `summary.md`, which lay every cell side by side with the negative controls and every failure.
The run prints `results many heads e2e: PASS` and exits 0 only when every head cell and oracle passed, both negative controls of cell 3 failed and every planted input of cell 8 was rejected.
