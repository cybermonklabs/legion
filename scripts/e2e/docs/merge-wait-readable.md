# merge-wait-readable.sh

- `merge-wait-readable.sh`

  a reader of the state can tell a head that stopped from a head that is moving, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with CI's settlements, the reviews, the push, the synchronize and the pushes onto the base as GitHub envelopes and every assertion a read of `GET /legion/v1/state`:
  an approved head GitHub answers `draft` for carries a `mergeWait` object naming the head, the state, when it was read, when GitHub last moved the pull request, the head's own concluded check runs and the head and state the architect and the reviewer were told of;
  a read that only confirms that answer moves `stateReadAt` and nothing else, which is what tells a head read a minute ago from one nothing has read for a day;
  a read that answers `unknown` moves the state and the stamp together without telling the architect and reviewer again;
  a push with no proof of a clean base merge takes the object away, and the reviewer's approval of the new head brings it back on that head, with no `stateReadAt` until a read answers there and the new head's own check runs counted;
  an issue whose round waits on nothing and an issue whose pull request the record does not hold open carry no `mergeWait` key at all;
  and the wait ends when GitHub answers `behind`, which a settlement alone never does

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/merge-wait-readable.sh     # → "merge wait readable e2e: PASS in <n>s", exit 0
```

Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh).
The fixture uses a one-second interval between merge-state retries; the proof checks the results of those reads, not how long the daemon waits between them.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` and `child-adoption.sh` make too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestTheMergeWaitSaysWhatAReviewRoundWaitsOnFromGitHubLive` (`internal/daemon/merge_wait_readable_live_test.go`, `-tags e2e`) |
| `proof` | the six steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds three roots in reviewing, each holding its tree's slot:
one on an open pull request GitHub answers `draft` for, which is the issue the six steps drive;
one on an open pull request whose reviewer requests changes in step 5;
and one whose pull request the record holds closed, its reviewer's approval standing at the head it was closed at.
Facts enter only as production's do, as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream:
CI's settlements, the reviews, the branch push, the synchronize, and the pushes onto the base that ask the daemon to read every open pull request recorded there again (`basePush`, `mergeStateOwed`), which is how a step asks for a read of GitHub without changing anything the round is judged by.
Every assertion is a read of `GET /legion/v1/state`:
of the `mergeWait` object it decodes to for what the wait says, and of the body's own keys for what the daemon leaves off, since a key written empty and a key left off decode to one Go value and only one of them is what the daemon writes.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `merge-wait-appears` | CI's settlement of the head's own `lint` and `unit`, both concluded, then the reviewer's `APPROVE` of that head, which GitHub answers `draft` for | `mergeWait` names the approved head, state, read time, head update time and two check runs. The notice marks name the head and state the architect was told of. |
| `a-confirming-read-moves-the-stamp` | CI settles the same head again and GitHub still answers `draft` | `stateReadAt` moves on a new GitHub read. The rest of the wait and the notice marks stay unchanged. |
| `a-changing-read` | GitHub answers `unknown` after a push to the base | The state and stamp change on the same head. The previous notice mark stays unchanged. |
| `a-push-moves-the-head` | GitHub records a new head and gives no merge state for it. Dispatch reports that the move was not a clean base merge. Then CI reports one run and the reviewer approves it. | No `mergeWait` key until the new approval. The new wait names that head and its one check run, with no notice marks or read stamp until GitHub answers. |
| `the-negative-control` | the second issue's reviewer requesting changes, which ends its round | out of one state body: the driven issue carries `mergeWait`, the issue whose round ended carries no such key, and neither does the issue whose pull request the record holds closed, though its reviewer's approval stands at that head — the object is for an open pull request alone |
| `the-wait-ends` | GitHub answers `behind` after another push to the base | The issue moves to `accepting`. Its pull request still reads `behind`, but it has no `mergeWait`. |

A settlement does not end this wait.
The final step reads GitHub's merge state and advances the round on `behind`.
The repository's rules still control the merge.

What the proof stands in for lies outside the rule:
the broker is a native `nats-server`, GitHub is a REST stand-in for the pull requests the proof drives, whose answer for a head — `mergeable`, `mergeable_state`, `head.sha`, `base.ref` and `updated_at` — the steps set between them and which step 4 makes answer nothing at all, and which takes the reviews the daemon creates (`githubReviews`), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), Envoy's listener is the package's `noticeListener`, and the two Apps' tokens are placeholders — which is where the review App's login comes from too, `legion-review[bot]`.
No agent runs:
the package's fake runtime launches whatever claim a move starts, provisioning its own workspace so the daemon clones nothing, and the proof acts as one role, the reviewer.
The three issues, their pull requests and their slots are seeded through the store, as every daemon test seeds its fixture, and so is the closed issue's reviewer decision, which no review of the proof's writes.
Each of the two reviewer claims whose reviews the proof submits is suspended as the release of an idle pod leaves it, with its own issue-specific session and file kept.
The seeded reviewer runs retain entry 1, its task and its pull-request snapshot.
Before its first review the operator resumes the claim, and the proof registers each launch the fake runtime records under the session the claim kept, as the reviewer's pane does, again after the head moves and the daemon starts the reviewer again.
The configuration, the store and its migrations, the HTTP API, the JetStream consumers, the review round and its stuck notice, the merge-state ladder and the state build are the real ones.
The proof reads workflow outcomes through `GET /legion/v1/state` after each envelope's own transaction has written its `processed_events` row.
Each review goes through `POST /legion/v1/reviews/submit` with that claim's grant, which posts it as the review App at the head the record holds and records it as the reviewer's, at the claim's run entry, so the review handler and state projection read the same round.
`MERGE_WAIT_READABLE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
