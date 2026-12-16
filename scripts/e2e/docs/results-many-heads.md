# results-many-heads.sh

- `results-many-heads.sh`

  the default results read, `GET /api/v1/issues/{key}/results` as the packaged `dispatch results` command makes it, compares every open pull-request head of a large issue inside the client's 60 s bound, driven through the real `envoy-dispatch` against a loopback PostgreSQL the caller names, a NATS of the run's own, the e2e harness's fake Envoy and fake GitHub, and a capturing proxy between the command and the server:
  the head answers what the baseline answers with no delay, in full, brief, JSON, `--at` and the v2 checks route;
  with a control delay on each commit-pulls request the baseline times out and the head answers whole;
  three released clients read the head as they read the baseline;
  a GitHub discovery of a result's pull requests that keeps failing leaves the head's stored answer missing, and the head reads it not known for `read_failed`, never `other_commit` and never a pass of a narrowed comparison, and names no linked repository whose discoveries all answered;
  the head's packed client prints such a check's pass with the cause first and the heads Dispatch knows, where the released 21.104.0 prints its tally alone;
  one read of the head asks GitHub for its check runs alone, each key once, and for no commit's pull requests;
  and every credential class a process reaches without a broker or an OIDC issuer is answered at the head as at the baseline

```sh
# On a GitHub-hosted runner, the way it runs (scripts/e2e/docs/github-hosted-runner.md):
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=results-many-heads.sh
gh run list --repo cybermonklabs/legion --workflow e2e.yaml --branch <branch> --event workflow_dispatch --limit 1 --json databaseId,headSha,status,conclusion,url
gh run download <databaseId> --repo cybermonklabs/legion --dir "$(mktemp -d "$TMPDIR/results-many-heads.XXXXXX")"

# On any Linux host with the tools below, after `bun install --frozen-lockfile` at the checkout's root:
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/results-many-heads.sh     # → "results many heads e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

The run's `headSha` is the head a result is recorded at.
It needs `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `git`, `tar`, `jq`, `nproc`, `sha256sum` and `base64`, reaches the checkout's origin for the baseline and the npm registry for the released clients, and starts no container.
It builds two servers and makes about seventy cold reads, so it runs on a hosted runner and never in an issue pod; its row of `.github/e2e-scripts.json` gives it 60 minutes.
The row is `dispatch_only`, so the nightly run of `main` does not run it: only a dispatch at a branch does, on that branch's head.
The proof holds the head's whole answer to the answer of one frozen baseline commit, and that baseline's timeout under the control delay is its negative control, which no later commit can keep, so the first intended change to the results answer would fail a run of `main` for a change that is no defect.
The wall times are the runner's, and the evidence records its CPU count.

## What it proves

It proves `comparisonReader` (`packages/envoy/internal/dispatch/api/results_comparison.go`) on the wire, through the packaged client a reader runs:
the head's answer to an issue with ten open pull requests in three repositories, whose six history checks hold 630 results at 516 commits, equals the baseline's undelayed answer, every `before_merge` check names each of the ten heads as a subject, and nothing is cut.
It also proves what the head answers where GitHub fails it:
a failed discovery of a result's pull requests leaves the check not known, and a failure the baseline already answers as not known stays that way.
Cell 5h proves the words the head's client prints for that answer beside a released client's.
The once-per-key gate proves that one read asks GitHub for each dependency key once, by the fake GitHub's own counts.

The head answers a results read from stored answers alone and sends GitHub only the check-run read (`packages/envoy/internal/dispatch/api/results_no_github_test.go`):
each answer it misses, it owes to its delivery reconcile, which reads GitHub in the background and stores the answer.
A cold head on the baseline's seed has none of those answers, so a head cell first settles (`settleHead` in `results-many-heads.ts`):
it reads the two issues straight from the server, waits for passes of the reconcile, and reads again, until a read owes nothing but what the cell's faults fail and answers as the read before it.
The reconcile runs every 2 s on the head, its first pass at start (`DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL` and `DISPATCH_TEST_RECONCILE_AT_START`, the driver's `head-settings`); the baseline gets neither.
A settle that leaves a read owed past 300 s fails the cell, naming the reads still owed.
The cell's reads then judge what the stored answers say, held to what the baseline's read of GitHub said, and a GitHub fault acts through the reconcile.
In the window of each head read, the requests on the routes the read sends (check runs, the installation and its token) are the read's own, and every other request is the reconcile's, counted apart (`background_requests`);
a request for a commit's pull requests that the reconcile was not owed as the read began is the read's own, and fails the cell.

The delay of cells 3, 4 and 6 is 130 ms on each commit-pulls request, which the fake GitHub holds.
It is a stated control, not a measured GitHub latency:
the baseline asks for 486 historical commits one at a time, so 130 ms each is past the client's 60 s on its own, while the head's read asks for none, since its settle has had them stored before the delay is set.
Every line of the run that names the delay says so.

## Inputs

Each item below names an input and its default, then what it means.

- `DATABASE_URL` — required

  a PostgreSQL server on `127.0.0.1`, `localhost` or `::1` ([`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy) asks libpq which host the DSN names, and the run refuses every other answer), whose role may create databases.
  The run creates two databases of its own there, `results_many_heads_<tag>_seed` and `results_many_heads_<tag>_cell`, through [`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `run_database_url`, and drops both when it passes; a failed run keeps those it created and names them.
  The CI job's service, whose role is `postgres`, serves it: `.github/workflows/e2e.yaml` sets `DATABASE_URL` to `postgres://postgres:ci@localhost:5432/postgres?sslmode=disable`.

- `RESULTS_MANY_HEADS_BASELINE` — `f6e969538d9747d457ad3cf40e39593b7e7e07c6`

  the commit the baseline server is built from, fetched by name from the checkout's origin into a repository under the work directory, so the checkout's own clone takes no object of it.
  The default is the last `main` before the results read fetched the pull requests of its historical commits eight at a time:
  it fetches them one at a time, which is the read whose timeout the head repairs, and its undelayed answer is the oracle every head answer is held to.

- `RESULTS_MANY_HEADS_EVIDENCE_DIR` — a fresh directory under `TMPDIR`, kept and printed

  where the run writes what it keeps (below); the hosted job sets it to the directory it uploads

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

The capturing proxy, `results-many-heads-proxy.ts`, sits between the client and the server.
It records each exchange's status, its bytes and whether the answer ended, because the server logs `status=200` for an answer whose client gave up after part of it.
It writes every credential header as `<redacted>`.

Each cell's server, proxy, fake Envoy, fake GitHub and NATS listen on ports the kernel picks for that cell.
The server serves on a socket [`lib/rig.sh`](./lib/rig.md)'s `start_held` holds for it; the proxy and the fakes log the port they bound, which the script reads back.
A fixed port can be the local port of an outbound connection the run closed a moment before (a gVisor sandbox gives those ports 16000–65535), and no listener, Bun or Go, can bind it while that connection waits out TIME_WAIT.

The fake GitHub (`packages/dispatch/e2e/fake-github.ts`) answers every route the results read calls, and counts each request by its route, its key, its page and its attempt, which `GET /__fixture/requests` answers beside the check-runs counts.
A key is what the results read keys a dependency by: a repository and a commit for a commit's pull requests and a head's check runs, a repository and a number for a pull request and its commits, a repository and the two sides of a comparison, a repository for its installation and repository reads, and an installation id for its grant and token.
A request is the next attempt of the one before it at that key and page only where that one was answered 502 or 504, or its caller went away first, the answers Dispatch's GitHub reads retry;
a fetch is the first page of a key at a first attempt, so a key fetched again later in the read is a second fetch.
The driver sets each cell's delay (`PUT /__fixture/delays`), faults (`PUT /__fixture/faults`, a status and a count for each key) and gate (`PUT /__fixture/gate`, `POST /__fixture/gate/release`), and empties the counts before each read (`PUT /__fixture/requests`).
None of them is set until a fixture sets it.
It also answers a seeded pull request's commits from its `messages` list, an empty list when unset, and 404 for an unseeded pull request.

The run keeps `verification-results.sh`'s isolation.
It drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `FAKE_*` variable (and `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`) before it starts anything.
Each stack gets a NATS of its own, the fake Envoy, the fake GitHub, the server with only the settings it names, given through its environment (`start_with_settings`), with an agent token minted for the run and a throwaway RSA App key, and the proxy.
No credential is printed or written.

Every cell starts cold: the cell's database is dropped and copied again from the seeded one (`CREATE DATABASE … TEMPLATE`), and a new NATS, fakes, server and proxy start for it, so no cell takes another's claims, branch answers or learned heads.

## The represented case

The driver, `results-many-heads.ts`, seeds it once, on the baseline server, through Dispatch's routes and the normalized `pull_request` envelopes, as `verification-results.ts` seeds its cases; `results-many-heads-fixture.ts` is its one definition, and every name and commit in it is synthetic.
The head migrates each copy forward as it boots, as a release that rolls over the baseline's database does.

- The issue's project resolves to `acme/many-heads-own`.

- Ten open pull requests: four in the own repository and three in each of `acme/many-heads-linked-a` and `acme/many-heads-linked-b`, which the issue's external links claim.

- 196 merged and 36 closed pull requests in the own repository.

- Six history checks holding 630 results at 516 distinct commits (529 at 515, 50 at 40, 38 at 37, 7 at 4, 4 at 4 and 2 at 2), with commits repeated across sibling checks.

- `h-selectors` holds a pass at nine heads and none at the tenth, so it reads `no`; `h-root` holds a pass at every head and reads `yes`; `h-view-scope` holds a pass at one head beside a fail at another and reads `no`.

- `c-left-behind` holds a pass at the head a push left behind (`other_commit`); `c-retracted` holds a pass at every head with the one at #402 retracted; `c-closed` holds passes at earlier heads of closed pull requests only; `c-ci` is proved by CI, from a passing check run at each head; `c-after` is an `after_merge` check and `c-default` a `default_branch` one, each with a pass at a merge commit the default branch holds; empty checks make the document's 34.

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
and object keys are sorted.
Nothing else changes but the pull request bases: an answer, a reason, a commit, a pull request's number, a count and the order of every other array compare as they are.
The pull request bases of each `compared_with` and `subjects` list compare as a set, each in a place a pull request basis holds, with each basis's `learned_at` named alike (`withBasesAsSets` in `results-many-heads.ts`), and each branch basis keeps its place.
The baseline orders them, and names their learned time, by when its server last read each pull request, which follows the order one server happened to read the rows in; the head orders them by GitHub's update time of each pull request, and by its read time only where a row holds none (`delivery.HeadsAttributedTo`), and names that time.
So each read of a head cell is also held to GitHub's order itself (`headBaseOrderProblems`): its pull request bases newest `updated_at` of the fixture first, then by number and repository, each naming that time as `updated_at`.
The mapping of each id is kept beside each oracle's normalized answer.
The printed text is compared the same way, line by line, with a printed date and time and an age (`12 minutes ago`) replaced too (`normalizeText`), each run of pull request basis lines sorted and the learned time each names (`Dispatch read it …`, `GitHub updated it …`) named alike.
A cell held to another cell's read (cells 2, 3 and 4) writes each difference to its `diff.txt`, path by path; cells 5d, 5e, 5f, 5h and 6 name theirs in the cell's problems alone.

Beside the oracle, each healthy default read is held to the manifest itself (`defaultAnswerProblems`):
every check in the document's order, each `before_merge` check comparing with the ten open heads and the 196 merged ones and naming exactly the ten as subjects by repository, number and commit, each stated pass, each result standing where the manifest says, and the retraction.

## The cells

Each item below names a cell, then what it runs and what must hold.
The driver's `cells` list is the order they run in.

- 1, the oracle (`c1-*`) — the baseline with no delay and the head's packed client:
  default full, `--brief`, `--json`, `--at` an open head, `--at` a commit that heads nothing, `GET /api/v2/issues/{key}/checks`, and `--json` of the second issue

  each exits 0 with a complete answer that the manifest's checks accept, but for the v2 checks route's, which is held to its completeness alone here and to cell 1's answer in cell 2; a failed oracle fails the run, since nothing can be judged against it

  A read at one commit discovers no pull request, so before a `--at` read (here and in cell 4) the baseline reads the issue by default once, and so knows the unannounced #404 and the CI results at it, as the head's settle teaches the head

- 2, the head with no delay (`c2-*`) — the same reads

  each equals its oracle, in its answer and its printed text, inside the client's bound, and no key is fetched twice

- 3, the control delay (`c3-*`) — the baseline full and brief, then the head full, `--brief` and `--json`

  the baseline's two reads are the negative control: each must exit non-zero at the client's 60 s with `The operation timed out.`, and a baseline read that completes fails the run.
  The head's three exit 0 under 60 s, each equal to the oracle

- 4, each released client (`c4-<client>-*`) — the baseline with no delay, full, `--brief` and `--at`, which are that client's own oracle; the head with no delay, the same three; and the head with the delay, full and brief

  the head's reads equal the client's own baseline reads, and the delayed ones exit 0 under 60 s

- 5a–5f, including 5b2, faults, base beside head, each read in `--json` (`c5*-base` and their paired `c5*-head` cells).
  Dispatch retries a timeout, a 502 and a 504 alone, so a 502 is three requests and one fetch, and a 500 or a 403 is one request.
  The base meets each fault in its read.
  The head meets a fault of a commit's pull requests, a comparison or a pull request's commits through its delivery reconcile, which reads the owed answer again at each pass until GitHub answers it, so on the head such a fault stands for the whole cell, as a GitHub that keeps failing that read does, and the settle waits until only the reads it fails are owed.
  A fault of a head's check runs is the head read's own: it is set again right before each read, since the settle's reads spend it.
  Each base cell in 5a–5f is recorded, and each paired head cell keeps a file of its differences from the base (`base-difference-<n>.txt`).
  Where the head reads a failed discovery as not known (`failedDiscoveryProblems`): each result at the failed commit reads `unknown` for `read_failed`, every other result of a `before_merge` check holding one that the oracle places at no basis reads the same, a result of such a check the oracle places at a basis stays there, each `before_merge` check reads its pass `unknown` for `read_failed`, from `yes` and from `no` alike, and each subject the read still names keeps the oracle's answer.

  - An `after_merge` or `default_branch` check under (a), (b) and (c): every issue of the fixture holds a known merge, so a failed discovery of a repository can change only that repository's merges, and each result of the check that is of a repository whose discovery the cell fails reads `unknown` for `read_failed`, while every other result stands as the oracle's does.
    The check's pass follows the newest result that counts, in the order the answer lists them, as the server's `newestResultStands` does: the first of a failed repository makes it `unknown` for `not_placed`, the first the oracle reads at a basis or unknown makes it the oracle's pass, and with neither it is the oracle's pass.
    So `c-after` and `c-default`, each holding one pass at an own merge commit, read that result `unknown` for `read_failed` and the pass `unknown` for `not_placed`.
    The case of no known merge, where a failed discovery in any repository leaves every result and the pass of a branch check unknown while it keeps its bases, is held by the Go rows of `TestABranchCheckReadsAFailedDiscoveryAsItsKnownMergesAllow` and not by this proof.
    In (b2) such a check may read its pass not known, or else answers as the oracle does.

  A result that reads `unknown` for `read_failed` names a repository (`commit_stands.repo`, which a client prints as the repository whose read did not answer) only where it is of a linked repository whose discovery the cell fails, and then names that one, so a result of a linked repository whose discoveries all answered, or of the own repository, names none.
  The fixture's discovery faults affect the own repository alone, so the live repository judge requires omission of `commit_stands.repo` on results of answered linked repositories and of the own repository.
  The Go tests `TestAFailedDiscoveryOfALinkedCommitNamesTheLinkedRepository`, `TestAnOwnAndALinkedResultAtOneCommitAreDiscoveredInEachRepository`, `TestABranchCheckReadsAFailedDiscoveryAsItsKnownMergesAllow` and `TestAScopedCheckReadsOnlyTheFailedDiscoveriesItsScopeReads` (`packages/envoy/internal/dispatch/api/results_stored_discovery_test.go`) cover the positive rows that require naming the linked repository whose discovery failed; this live fixture does not exercise them.
  The driver derives the repositories each cell fails from its fault and the manifest (`failedDiscoveryRuleOf`): (a), (b) and (c) fail commits of the own repository alone.
  (b2) fails the own repository's alone too: the fake answers each repository under the installation its seed names, mints each installation a token of its own and holds a request by the installation of the token it carries, and the manifest gives each of the three repositories an installation of its own, so the gate on the own repository's installation holds no request of a linked one

  - (a) the commit-pulls of the commit whose discovery names the unannounced #404 answers 502 until the retries are spent: the base reads `other_commit` and leaves the checks as they were, `h-selectors` among them reading a pass over nine heads, after three requests; the head reads as above, its reconcile having sent at least three requests of that key in the settle, each answered 502.

  - (b) the same commit answers 500: the same, the base after one request and the head's reconcile after at least one, each answered 500.

  - (b2) the first commit-pulls request under the own repository's installation answers 403 with GitHub's rate-limit body and headers, and the fake gate holds every later request under that installation until the server has recorded the installation's hold (`github_rate_limits`), or 45 s have passed, then releases them: no request under that installation may arrive after the release, every discovery the hold refused reads as above at the head, and the requests the gate held are kept apart, never read as duplicates.
    On the head the gate is set once, before the settle, whose first pass of the reconcile fires it, and released during the settle; the hold's 600 s outlast the cell, so every own discovery stays owed.

  - (c) the commit-pulls of five earlier heads of closed pull requests answer 500: the base reads `other_commit`, the head as above.

  - (d) every comparison of the own repository answers 500 once, and (e) the check runs of #401's head answer 500: base and head give the same answer; in (d) a branch check's result the failed compare decides is `unknown` and none reads `other_commit`, while a result a stored fact places (the merge commit itself) keeps its basis, and in (e) `c-ci`'s pass does not stand.

  - (f) #404's commits answer 500 every time: the base compares without that head and with no error, while the head reads every `before_merge` check's pass `unknown` for `read_failed`, and a second read on the same server and database, after the first stored the incomplete row, reads the same.
    On the head, its reconcile's read of #404's head stores #404's row with its attribution incomplete, which leaves the discovery failed.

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

  both head reads exit 0 under 60 s, and each answer and each printed text equals the oracle's; any difference fails the cell.
  The fake cannot tell which read made a request, so the cell records the fetches and the requests of the two reads together, the baseline's beside the head's, claims no count for either read alone, and gates nothing on them

- 7, credentials (`c7-base`, `c7-head`) — the person mints a personal token of scope `person`, a read-only one and one it revokes at once; then each class `credentialOf` (`packages/envoy/internal/dispatch/api/server.go`) resolves without a broker or an OIDC issuer reads the issue's results through the proxy, the read-only token's read first, with the rows of `pull_request_heads`, `branch_commits` and `events` counted on both sides of it

  the head answers each row as the base does (`credentialProblems`): the sign-in cookie 200, no credential 401, a Basic header and an empty bearer 401, the shared agent token 200, the personal token 200, the read-only token 200 with the three counts unchanged and 403 `READ_ONLY_TOKEN` on a write route, a revoked token, an unknown bearer and a JWT-shaped bearer 401, and a `DPoP` presentation with no broker 401 `UNAUTHORIZED`

- 8, the checker's own negative controls, run by the report over what the cells kept

  each planted input must be rejected for the fault it plants, or the run fails: the oracle with one open head removed (a missing basis or subject naming that head), the oracle with `c-left-behind`'s stale pass moved to `yes` (that pass), the `--at` answer in place of the default answer (a count of bases), the oracle held to GitHub's order as a head read is (its bases listed by its server's read times, by `headBaseOrderProblems`), a credential table in which the unknown bearer, refused at the base, is answered 200 at the head (that row's difference), `c5b-head`'s answer with one linked result that reads `unknown` for `read_failed` naming its linked repository, whose discoveries all answered under (b) (that result's repository, by `failedDiscoveryProblems` under (b)'s rule), `c5b-head`'s answer with `c-after`'s own result and pass put back to the oracle's, `at_basis` and `yes`, under the own repository's failed discovery (that result, by `failedDiscoveryProblems` under (b)'s rule), and `c5h-head`'s head text with `h-selectors`' words replaced by the released tally line (`h-selectors`' pass line, by `readFailedWordsProblems` under 5h's rule)

The once-per-key gate holds every head cell that runs one read at a time (cells 2 to 5): a key fetched twice in that read, a page past the route's bound, or a page past three attempts fails the cell.
On the head it counts the routes the read sends, apart from its delivery reconcile's requests in the same window.
Cell 6's GitHub counts are recorded and not gated.

## What it keeps

Each cell's directory, `cells/<id>/` under the evidence directory, holds:

- `cell.json`: the server's label, commit and binary SHA-256, each read's client with its version and integrity, its command, exit status, wall time, its answers (status, bytes, whether each ended), the server's access-log lines for it (`elapsed_ms`, `db_calls`, `bytes`), its GitHub requests and fetches in total with the peak in flight and the keys fetched twice, on the head beside its reconcile's requests in the read's window, the delay, faults and gate the cell set, a head cell's settle (its warm reads, its time and the owed reads the faults keep), the runner's CPU count, the credential table of cell 7, the notes and the verdict

- `settle.github-requests.json` for a head cell: the fake GitHub's counts of the settle, every request of its warm reads and its delivery reconcile

- `<read>.stdout` and `<read>.stderr`, whole

- `<read>.github-requests.json`: the fake GitHub's counts of the read by route and key, page and attempt, its totals, its peaks and the log of each request

- `exchanges/`: the proxy's record of each exchange and each answer's bytes

- `logs/`: the server's, natsd's, the fakes' and the proxy's logs

- `answer.normalized.json` for an oracle, `diff.txt` where a read of cells 2 to 4 differs from the read it is held to, and `base-difference-<n>.txt` for a fault cell

The evidence directory also holds `manifest.json`, `provenance.json`, the seed's `seed/` directory, and `summary.json` and `summary.md`, which lay every cell side by side with the negative controls and every failure.
The run prints `results many heads e2e: PASS` and exits 0 only when every head cell and oracle passed, both negative controls of cell 3 failed and every planted input of cell 8 was rejected.
