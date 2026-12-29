# Conflict notices for sessions outside Legion

A session that follows a particular pull request receives a notice after two reads of the same
head report `CONFLICTING`, at least 60 seconds apart, under the delivery and recovery assumptions
below. A new head has its own notice. A later session receives its own copy while the confirmed
conflict stands. A monitor that follows every pull request does not cause Envoy to read every
open pull request.

## Claims

Each row is one claim of the Envoy path for a session subscribed to a pull request's topics
(`notifications.github.<owner>.<repo>.pr.<n>.>`). Its last column names the manifest properties
that check it: holds, temporal holds, witnesses the checker must reach, and the controls that must
fail without the claim's premise. "Under the premises" means the fairness and the three transport
bounds that [Fairness](#fairness) and the premise table below state.

| Claim | Who is told | By which event | When | How many times | Who is not told | Properties |
| --- | --- | --- | --- | --- | --- | --- |
| Told of a conflict | each session subscribed to the pull request's topics | a `merge_state` envelope on the session's own consumer, `notifications.agent.<session>` | after two `CONFLICTING` reads of one head at least 60 seconds apart, under the premises, also after the session was offline | at least once while the head stays conflicting and the session stays subscribed | a session subscribed to no topic of the pull request | `told`, `toldCurrent`, `toldInTime`, `toldOnce`, `toldAfterOffline` |
| Once for each head | each subscribed session | the same envelope, one stream identity for each head and session | the first confirmation of the head; a republish after a crash keeps the identity | once for each head and session, across base pushes, restarts and returns to an earlier head | the same session again for the same head | `onceWithinDuplicateWindow`, `oneEventAcrossBasePushes`, `republishDeduped` |
| Again for a new head | each subscribed session | a new envelope for the new head | when the new head is confirmed conflicting | once for each conflicting head | nobody for a head that stays clean | `toldTwoHeads` |
| Never falsely | nobody | none | an `UNKNOWN` answer or one `CONFLICTING` read confirms nothing | never | a session whose head was read clean, or read `CONFLICTING` only once, or read `MERGEABLE` between the two reads | `toldOnlyConfirmed`, `unknownThenConfirmed` |
| Reads on each push | nobody yet: a read is owed | a head delivery or a base push of a subscribed pull request | at the webhook delivery; a stale answer leaves the read owed | one read owed for each trigger, retried while interest lives | nobody is told from an answer older than the trigger | `readsOnEachPush`, `noTriggerLost`, `staleAnswerKeptOwed`, `toldAfterABasePush` |
| A late subscriber | a session that subscribes while a confirmed conflict stands | its own copy of the envelope | at the scan that finds the new session | once for each head | a later session after a push it has not seen read, or after the conflict cleared | `lateSubscriberTold`, `foundByScan`, `knownTriggersBlockStaleCopies`, `toldWithoutLateCopies` |
| No read without a subscriber | nobody | none | a trigger of a pull request with no live subscriber owes no GitHub read | never | every session of a pull request nobody follows | `owedOnlySubscribed` |
| Crash recovered within the duplicate window | each subscribed session | the republished envelope, deduplicated by the stream | a listener that crashes between publishing and recording recovers within the stream's 72-hour duplicate window | once | nobody twice; past the window a duplicate can reach the session | `onceForEachHead` |
| Read within retention | each subscribed session | its stored envelope | the session reads it within the stream's 72-hour retention | once | a session whose unread copy expired | `toldWithoutRetention` |
| Interest renewed within the lease | each subscribed session | none: the scan renews the read's interest | every 30 seconds, within the 90-second lease | not an event | none | `subscriberLeaseLive`, `toldWithoutScanDeadline` |
| The right repository | sessions of each canonical repository a topic names | an envelope naming the canonical repository | after discovery reads the installation's repositories fresh | once for each canonical repository and head | sessions of a repository the topic only resembles | `canonicalRepositoryIdentity`, `canonicalDiscoveryAgreesWithTheModel` |
| One reader for each record | nobody | none | each record's claim is taken with a fresh clock, so no second reader starts while one holds it | not an event | none | `freshChunkClaims`, `claimClockAgreesWithTheModel` |
| Envoy's code follows the model | the sessions the model tells | the envelopes production code publishes to real consumers | at each step of each replayed trace | as the model says | as the model says | `envoyAgreesWithTheModel` |
| Nobody before the change | nobody | none | Envoy before the change reads no merge state | never | every subscribed session | `toldBeforeTheChange` |
| A lost event | nobody, possibly | none | a webhook delivery lost past the 72-hour redelivery sweep owes no read | possibly never | a session whose base push was lost | `toldDespiteALostEvent` |
| Each fairness premise | nobody, possibly | none | without one fairness premise a stable conflict can stay untold | possibly never | a session left untold on the control's trace | `toldWithoutEvents`, `toldWithoutGitHub`, `toldWithoutReads`, `toldWithoutTicks`, `toldWithoutPublish`, `toldWithoutSessions` |

## Fairness

`told` and `toldCurrent` hold under eight premises, each a conjunct a control removes alone.
The six fairness premises are weak fairness of the actions they name.

| Premise | Actions or bound | Control without it |
| --- | --- | --- |
| `fairEvents` | `applyHeadEvent`, `applyBaseEvent`: each webhook delivery reaches the listener | `toldWithoutEvents` |
| `fairGitHub` | `compute`: GitHub computes `mergeable` | `toldWithoutGitHub` |
| `fairReads` | `readStart`, `applyAnswer`, `scan`, `copyToLateSubscriber`, `requestNamespace`, `discoverNamespace` | `toldWithoutReads` |
| `fairTicks` | `tick`: time passes | `toldWithoutTicks` |
| `fairPublish` | `publish` | `toldWithoutPublish` |
| `fairSessions` | `online`, `deliver`: a session reconnects and reads | `toldWithoutSessions` |
| `scanWithinLease` | the scan renews a live subscription within its 90-second lease | `toldWithoutScanDeadline` |
| `consumedBeforeExpiry` | the session reads within the 72-hour retention | `toldWithoutRetention` |

Both forms also assume `healthy`: Envoy carries the change, and no delivery is lost, expired or
recovered late. `toldBeforeTheChange` drops the change, and `toldDespiteALostEvent` drops lossless
delivery. `toldWithoutLateCopies` drops only the fairness of `copyToLateSubscriber`. Each control's
counterexample in CI must refute the original and the current form on one trace.

## Interface with the daemon's model

This model and the daemon's stall-notice model share the pull request, its head and its base:
a push to the head or to the base changes whether the head conflicts, and GitHub answers
`mergeable` from them, `UNKNOWN` until it has computed. This model adds the subscribed session,
its consumer and the transport bounds; the daemon's model adds the issue, its phase and the
phase's owner. Neither model's notice credits the other's.

## Gaps

- How GitHub computes a conflict: the environment chooses it freely, so every answer the code can
  get is in the model.
- A session subscribed to no topic of its pull request: nothing can tell it.
- A webhook delivery lost past the redelivery sweep's 72 hours: no periodic read repairs it, so
  `toldDespiteALostEvent` is a counterexample, not a claim.
- Listener start-up readiness: outside the bounded model; the readiness Go tests hold accepted
  triggers before readiness to retained read obligations (see "Model and replay").
- Time moves in ticks of 30 seconds, the reader's retry wait: the minute between two confirming
  reads is two ticks and the 90-second lease three; the claim-clock projection alone uses ticks of
  ten seconds. Spacing within a tick is not modeled.
- A query of up to 100 pull requests of one App installation is a scheduler detail the claim-clock
  projection and its replay check, not the delivery scenarios.
- Which Dispatch process reads, and its pace, are outside the model: they only delay `readStart`,
  and `fairReads` states that a due record is read at last. The Go tests of
  `internal/mergestate/paced_reader_test.go` and `load_test.go` check both.
- An `UNKNOWN` answer is read again after 4, 8, 16 and then each 30 seconds. The model has one tick
  for each of these waits. The earlier reads add no state: such an answer changes only the wait.
- Repository moves keep the model's pull-request identity; the move regressions check that
  boundary.

## Historical scenarios

`stall_notice_envoy_test.qnt` replays five pull requests that stalled on a conflict outside
Legion, each once before the change (`READS` false) and once with it. A replay keeps every head
push and every base push that changes whether the head conflicts, in the order GitHub's records
give them; it condenses a run of base pushes that changes nothing to one or two, and its comment
names each condensation. Head k is the k-th push the replay keeps.

| Run | Pull request | Window (UTC) | Before the change | With the change |
| --- | --- | --- | --- | --- |
| `case6204` | #6204 | 2026-11-29 05:02:42 to 07:58:55 | no event | head 0 |
| `case6058` | #6058 | 2026-11-28 15:18:45 to 2026-11-29 07:13:09 | no event | heads 1 and 2 |
| `case4206` | #4206 | 2026-11-28 23:00 to 2026-11-29 10:30 | no event | head 1 |
| `case4206Long` | #4206 | 2026-11-20 20:38:08 to 2026-11-27 23:38:57 | no event | heads 0 and 1 |
| `case4230` | #4230 | 2026-11-22 13:28:10 to 2026-11-28 00:00:27 | no event | heads 0 to 13 |
| `case4209` | #4209 | 2026-11-28 18:40:53 to 21:28:21 | no event | heads 0 to 3 |
| `case6082` | #4206, #4230, #6058 | 2026-11-29 03:54:33 to 07:13:09 | no event | head 0 of each |

The records the timelines rest on are GitHub's: each pushed head's first check suite on the pull
request's branch (its push time), each force push's before and after commits, and the `mergedAt`
of each pull request merged into `main` (each move of the base). No record holds these parts,
which the replays therefore reconstruct or leave out:

- GitHub keeps no history of `mergeable`. Whether a head conflicted with the base at a given time
  was rebuilt with `git merge-tree --write-tree --name-only <base at that time> <head>`, which
  exits 1 on a conflict. The base push that starts each conflict, and each `CONFLICTING` or
  `MERGEABLE` answer and its time in the replays, are that reconstruction, not readings.
- The model's reads, confirmation times and publications are what Envoy with the change would do;
  no record holds them, since Envoy before the change read nothing.
- A head a later force push removed is lost unless it was a force push's before commit.
- In `case4206Long` the head pushed during the conflict has a count and no time.

## Rates the bounds rest on

The fixed half-open window is 2026-11-22T10:29:26Z to 2026-11-29T10:29:26Z in
`cybermonklabs/legion`. The population is every pull request merged into `main` in the window,
read through GitHub's search with every page; a merge-queue batch merges its pull requests in one
second, so each distinct `mergedAt` second is one push to the base. The buckets are the 168
consecutive hours from the window's start, each counting the pushes in it, hours with none
included; a median of the even count averages the middle pair, and the 90th percentile is the
nearest rank. From the repository root, with an authenticated `gh`:

```sh
gh api graphql --paginate -f query='query($endCursor: String) { search(type: ISSUE, first: 100, after: $endCursor, query: "repo:cybermonklabs/legion is:pr is:merged base:main merged:2026-11-22T10:29:26Z..2026-11-29T10:29:26Z") { issueCount pageInfo { hasNextPage endCursor } nodes { ... on PullRequest { number mergedAt } } } }' | jq -s '(.[0].data.search.issueCount) as $n | [.[].data.search.nodes[]] as $prs | if ($prs | length) != $n then error("read \($prs | length) of \($n) pull requests") else . end | ("2026-11-22T10:29:26Z" | fromdate) as $start | [$prs[] | select((.mergedAt | fromdate) >= $start and (.mergedAt | fromdate) < $start + 604800)] as $in | [$in[].mergedAt | fromdate] | unique as $pushes | [range(168) as $h | [$pushes[] | select(. >= $start + $h * 3600 and . < $start + ($h + 1) * 3600)] | length] | sort as $b | {search_results: $n, merged_prs: ($in | length), main_pushes: ($pushes | length), hourly_buckets: ($b | length), median: (($b[83] + $b[84]) / 2), p90: $b[151], max: $b[167]}'
```

Run on 2026-12-14, it printed 955 search results, 955 merged pull requests, 593 pushes to `main`,
168 hourly buckets, and pushes per hour of median 3, 90th percentile 6 and maximum 11. A search
that returns fewer results than its `issueCount` fails rather than counting a part.

The bounds are cases of this traffic, not its whole population. The base moves several times an
hour, so the fast instance has a base-push case and deep has three base pushes; one event across
many base pushes is the witness `oneEventAcrossBasePushes`, and `case4230` keeps one base push
after each of its thirteen conflicting heads. Three pull requests on one base in deep simulation
stand for the 2026-11-29 base push that made #4206, #4230 and #6058 conflict at once.

## Request, read, publish

| Component | Responsibility |
| --- | --- |
| GitHub webhook route, `internal/webhook/github.go` | Calls the observer installed by `WithMergeState` after publishing a webhook. Observer errors leave the delivery available for redelivery. |
| Listener, `internal/mergestate/listener.go` | Records reads owed by head deliveries and base pushes. Every 30 seconds it scans live subscription rows, renews read interest, finds new sessions, and copies standing conflicts. |
| Dispatch, `internal/mergestate/reader.go`, `run.go`, `topics.go` | `Reader.Run` calls `Reader.Pass`, and `Reader.ResolveTopics` beside it, in the one process that has the hold. `Reader.ResolveTopics` finds the pull requests of each topic that owes a discovery. `Reader.Pass` claims due records, reads up to 100 pull requests of one App installation in one GraphQL call, and applies answers with their claim generation. |
| Listener publisher | Sends a separate `merge_state` envelope to each interested session's existing inbox and records that session's sent identity. |
| Session consumer | Receives its inbox message. The replay checks this receipt, not just a publication counter. |

The subscription name remains `notifications.github.<owner>.<repo>.pr.<number>.merge_state`.
The physical publication goes only to `notifications.agent.<session>`; its payload has
`kind: merge_state`, the canonical repository, pull-request number, head, base, URL, and
confirmation time. `Copy` creates the envelope and names `(repository, pull request, head,
session)` in its upstream event identity and duplicate key.

This direct path avoids a broadcast/copy race that subscriber snapshots cannot settle. With a
broadcast, a session can subscribe after the snapshot but before publication, receive the
broadcast, and then receive a late copy. Conversely, a retry can incorrectly credit a later
session with a broadcast it never received. Inbox-only delivery has one server-owned identity
per session and head. There is no client change or new notification transport.

## Retained identity and explicit limits

`envoy_merge_state` is a dedicated key/value bucket, opened by `mergestate.Open` and included in
`bus.ListenerBuckets()`. It has **no bucket-wide expiry**. Open pull requests retain all sent
`(head, session)` identities, without a 64-head trim, even with no current subscriber. CI
observations keep their separate seven-day expiry. A return to an earlier SHA does not repeat
that session's notice, including across closes and reopens.

The listener removes merged records immediately: merged pull requests cannot reopen. For a
closed pull request, **60 days after the close that this listener observed**, it compacts the
inactive read state but keeps all sent `(head, session)` identities and queued deliveries.
An observed reopen wins the revision-fenced compaction. The live-subscription scan remembers
retired merged records until their subscribers leave. Open and closed sent identities have no
expiry; neither a reopen nor a listener restart starts a new notification identity.

For static authorization, deploy the nine ordinary `envoy_merge_state` bucket permissions first,
plus `$JS.API.STREAM.PURGE.KV_envoy_merge_state` through the deployed webhook listener's listener
grant. A Dispatch-user update alone does not grant the webhook credential purge. Then deploy
the listener and reader. If all new permissions lag, webhook routes remain open while
the optional store open retries in the background (1 s doubling to 1 min). Merge-state triggers
are accepted and published to the stream before that store is ready. Once it opens, the observer
starts recording new triggers, then owes a fresh read for every retained canonical pull-request
record with a live subscriber before starting publication. This also catches up after a listener
crashes before readiness; ordinary scans discover subscribed pull requests without records.
Merge-state delivery requires both store and reader readiness.
Missing only purge postpones retirement, which later scans retry without losing sent identities.
Preserve the bucket on rollback and keep its grants while upgraded listeners remain.
`openIdentityExpiryCanRepeatTest` and the planted `delete-open-identity` fault demonstrate why
using the CI bucket's age or deleting an open record would violate the claim.

Publication precedes the sent-identity write. A crash between them retries the same stream
identity. The once-per-head claim assumes recovery within the stream's **72-hour duplicate
window**. `packages/contracts/src/dispatch-api-limits.ts:DELIVERY_DUPLICATE_WINDOW_MS` sets
72 hours; `internal/bus/stream.go` uses its generated Go constant for both `MaxAge` and
`Duplicates`. No client ledger is needed for this guarantee. `onceWithinDuplicateWindow` is the
conditional hold property. The unconditional receipt invariant `onceForEachHead` never erases
duplicate evidence; it is an expected violation when `recoverPastDuplicateWindow` removes the
recovery premise. That control shows the duplicate after a longer restart, rather than exempting
it from the invariant.

Delivery also assumes that a subscribed session consumes its stored notification before
transport expiry. `consumedBeforeExpiry` names this premise of `told`. The notification stream's
`MaxAge` is 72 hours, not 60 days. The model's closed-retirement macro advances 60 days, using
`internal/mergestate/record.go:ClosedRetention`, and expires that pull request's stored and buffered
copies. It records `expiredUnreadCopy` if an unread copy is lost. `toldWithoutRetention` removes
only the consumption premise: S1 receives H, S2's copy is published but unread, and expiry removes
S2's copy without another publication. Receipt history still records S1, not S2.

`told` also assumes that the listener refreshes a continuously subscribed record **before its
90-second interest lease expires**. `internal/mergestate/listener.go:ScanInterval` is 30 seconds;
`scanOne` sets `InterestUntil` to `now.Add(3 * ScanInterval)`. The model's `scanWithinLease`
premise states this bound. Bounded-scan scenarios prevent a clock tick from expiring the lease;
`subscriberLeaseLive` checks that the bound is obeyed. Other scenarios allow expiry with a
continuous subscriber: `toldWithoutScanDeadline` drops only this premise and must fail, while
the `unbounded-scan-delay` fault removes the bound from a scenario that promises it and must
break `subscriberLeaseLive`. Weak fairness alone is insufficient: scans immediately after each
expiry can leave the reader enabled only intermittently and starve it forever. This is a stated
timing premise, not a claim that arbitrary NATS I/O finishes within the lease.

Webhook delivery has a separate limit: failed webhook events expire from the redelivery sweep
after 72 hours. `toldDespiteALostEvent` removes reliable webhook delivery and has a
counterexample. The model adds no periodic GitHub polling to repair a lost base push.

| Premise | Production bound | Control without the premise |
| --- | --- | --- |
| Publisher recovers inside the duplicate window | Stream `Duplicates`, 72 hours | `onceForEachHead`; late recovery can repeat an actual receipt |
| A subscribed session consumes before transport expiry | Stream `MaxAge`, 72 hours; the closed-retirement macro exceeds this at 60 days | `toldWithoutRetention`; S1's receipt cannot cover S2's expired unread copy |
| Listener renews live interest before expiry | 30-second scan, 90-second lease | `toldWithoutScanDeadline` |

## Read lifecycle

- A claim is taken with a fresh clock for each record, not with the clock at the start of the
  whole pass. A query has a 25-second deadline inside its 30-second claim.
- An answer from an older owed generation cannot close the record, replace its current head,
  or discharge a reopened pull request's read.
- An `UNKNOWN` answer is read again after 4, 8, 16 and then each 30 seconds while interest
  remains, and a pull request that GitHub leaves out of its answer after 30. One whose query fails
  while it is alone waits 30 seconds to 8 minutes, longer after each failure. There is no finite
  give-up counter that abandons a subscribed pull request.
- Head and base triggers and subscription scans renew a 90-second interest lease. Retries stop
  after the lease expires, including a session that leaves before the first scan.
- A fresh session refreshes an existing clean record, and so does a session that returns after
  a scan removed its topic record: the scan that makes the topic record again owes each record of
  the topic that is clean, owes no read and is not merged one return read, also while the
  record's own lease is live (`TestAReturnIsReadWhenItsTopicRecordWasRemovedBeforeTheRecordLeaseLapsed`).
  The return counts from that removal, not from a lease. The start's first scan owes it only to a
  record the start has not yet covered and to a record whose own lease is set and lapsed; a
  record whose last read found the pull request closed has no lease, so no lapse. A scan writes
  the topic record that owes discovery, then each record of the topic, also when one of those
  writes failed, so discovery still finds a repository of the topic that has no record yet
  (`TestAFailedRecordWriteHoldsBackNoDiscoveryOfAnotherRepository`). The topic record holds each
  record still owed its return read until a scan writes it, also when its write failed or its
  lookup of sessions found none, and the record keeps, for each spelling of the topic, the
  incarnation of the topic record whose return it was owed, so the next scans owe it its return
  read once, also after a scan could not drop it from the topic record and the topic record of
  another spelling owed the record its return, and repeat no read of another record
  (`TestASiblingWriteFailureRepeatsNoReadOfAWrittenRecord`,
  `TestDiscoveryCannotHideASessionThatJoinedOrReturned`,
  `TestAReturnTheTopicRecordCouldNotDropIsReadOnce`,
  `TestTwoSpellingsOfATopicRepeatNoReturnReadThatOneTopicRecordCouldNotDrop`). While the bucket
  refuses to make a missing topic record, no scan owes a return read; the scan that makes it does
  (`TestASecondReturnIsReadAfterTheTopicRecordCouldNotBeMade`,
  `TestATopicLookupGapRepeatsNoReturnReadWhileTheTopicRecordCannotBeMade`). Such a scan owes a
  clean record that the start's listing did not hold and no scan of the listener wrote, such as
  one discovery made after the start, the read main's first scan of it owes, so a session that
  came back to it is read while the bucket refuses the topic record, and once more when the topic
  record is made, as on main
  (`TestAReturnWhileTheTopicRecordCannotBeMadeReadsARecordNoScanWrote`). A scan removes no topic record
  while the interest cache reports a session for it. Discovery sets sessions and lease only on a
  record it creates, so it cannot hide a join or a return. A listener start aims at one read of each
  record: no subscriber goes without a read, and a race adds at most one more read or lookup of a
  record for a start. The start owes each listed canonical record a read at a new sequence once,
  at its refresh or at the first scan that sees the record's subscriber, a standing conflict
  included, unless the record's sequence moved since the listing, also for a retried start. A read
  owed at the listing does not cover the start, since its query may predate a push the listener
  acknowledged with no debt (`TestAStartRefreshOwesAReadThatAQueryInFlightCannotSettle`). The
  start renews the lease of each subscribed canonical record. Its scans owe no second read of a
  record the start wrote, nor of a record discovery made after the start, except at a scan that
  cannot make the topic record. The first scan sends
  each topic to discovery once more, also one whose discovery was pending at the listing, since
  its catalog can predate the start. The races that add one read or lookup: a read owed at the
  listing whose query was in flight across the start; a join while an older discovery is in
  flight; a topic whose discovery was pending at the start; a start with no topic record whose
  first scan runs after the lease of the record it read
  (`TestADelayedFirstScanAfterAStartWithNoTopicRecordReadsAgain`), could not make the topic
  record, or listed the bucket before the interest cache held the topic
  (`TestATopicRecordTheFirstScanCouldNotMakeCostsOneMoreRead`); a conflict confirmation in
  flight at the start. A NATS reconnect adds no debt of its own. Confirmation of a returning conflict restores
  `Standing` even when that head's original session was told.
- A close of a known pull request blocks its stale standing copy. With no subscriber, its
  cleanup read has an expired lease and makes no GitHub call until a later subscriber renews it.
- A head or base push also updates a known record while no session subscribes. Its read has
  an expired interest lease, so it makes no GitHub call. The next session renews that lease
  and must read the trigger before it can receive a standing copy. An observed reopen also
  cancels the old close's retirement clock when no session subscribes.
- A subject is not a GitHub repository name: `site.io` and `site_io` can both sanitize to
  `site_io`. Topic discovery has its own record. Dispatch reads an authoritative installation
  and repository catalog snapshot, shared across the discoveries of one `Reader.ResolveTopics`,
  rather than the App client's ten-minute cache. It durably records every matching canonical
  target and owes reads where validation is needed before marking discovery complete. The next
  `Reader.Pass` that lists the records reads them. A cached nonempty subset must
  not hide a second repository forever. An empty match or failed catalog read never guesses a
  repository or settles discovery. Other App clients retain their existing TTL cache.
  Signed webhook metadata supplies a canonical name directly. Canonical record keys retain
  the distinction between dots and underscores, so signed events cannot overwrite another
  repository's record. A scan discovers the whole topic even when one canonical record is
  already known. Its discovery record stays while the topic has subscribers. Steady scans do
  not repeat the catalog lookup. A newly observed session refreshes discovery, so an earlier
  catalog snapshot cannot hide a repository added later. A standing conflict with no unread
  trigger needs no extra GitHub merge-state read. The discovery record expires after departure.
  An older resolution cannot settle or delay a newer request, also one that a scan made again
  after it removed the topic record: each topic record a scan makes has its own incarnation. A
  canonical record that discovery creates takes the topic's observed sessions and interest lease;
  an existing one keeps its own, which the listener's scans write. The listener groups a topic's
  records, and finds a record's sessions, with discovery's own match (`mergestate.SameTopic`), so
  a topic spelled in another letter case than GitHub's gets the same reads. Retirement rechecks
  the current revision; an expired discovery finishing resolution cannot make an unsubscribed
  GitHub read.
- Configured former repository names are normalized before discovery. Recipient collection
  unions former-name and current-name subscriptions and deduplicates session IDs; records,
  GraphQL requests, payloads and notification identities retain the current canonical name.
- Only canonical positive GraphQL `Int` numbers (1 through 2,147,483,647) can start discovery
  or join a read batch. Invalid stored input cannot poison a valid pull request's shared query.


The claim-clock projection uses ten-second ticks. Two earlier queries, each of another App
installation, each complete in 20 seconds; the final query starts 40 seconds after the first. `readStart` acquires the
persisted owner/deadline, and a competing reader uses that deadline for eligibility. With a fresh
clock its claim expires at 70 seconds and the competitor cannot start a second in-flight read.
The `claim-from-pass-clock` fault instead persists a deadline of 30 seconds: the competing
transition really acquires the claim and appends a second read, breaking `freshChunkClaims`.
The projection reuses A for the two completed earlier queries and B for the final one; it does
not combine claim-clock interleavings with delivery scenarios. `TestMergeStateClaimClockAgreesWithTheModel`
replays its seven states against the production scheduler with three pull requests of three
installations.

## Model and replay

`stall_notice_envoy.qnt` models owed reads, in-flight answers, confirmation, per-session inboxes,
per-head sent history, terminal/reopen transitions, returning SHAs, stream expiry after receipt,
closed-record retirement, crashes, and late recovery. Obligations and actual receipts include
session identity. S1's receipt of H does not discharge S2's obligation for H.

Each modeled pull request has one active session at a time, plus retained receipts from prior
sessions. The Go publication-race test also keeps S1 subscribed while S2 joins. The bounded
namespace projection `repository_identity_test.qnt` checks discovery generations and session
transfer. The main model also carries the catalog, rename mapping, selected canonical targets,
and actual read/publication addresses. `namespace_test.qnt` drives those operational actions
for dotted names, ambiguous topics, former names and GraphQL-number boundaries.

The number inputs are the four raw strings `1`, `2147483647`, `0`, and `2147483648`. The
namespace scenarios classify these bounded inputs rather than implement another numeric parser;
the Go boundary tests exercise the production validator. Keeping the inputs as strings also
avoids TLC's signed-integer limit without dropping its first-out-of-range case.

The fast profile uses `stall_notice_envoy_fast` in `stall_notice_envoy_checks.qnt`. Its unrestricted
cases explore one head push **or** one base push, from both clean/conflicting and
subscribed/unsubscribed starts, with and without the reader. Additional reachable guided
prefixes cover publication retries, a recurring conflict, compaction, late subscribers,
inactive base triggers, offline delivery, canonical namespace inputs, and the three-chunk
claim clock. These prefixes stop after their case; they do not claim exhaustive coverage of
every continuation. Deep retains the original scenario unions and the larger histories.

The fast liveness instance uses ordinary initial states and finite, reachable session prefixes:
the actual model actions first deliver H to S1, then replace it with S2. From that frontier,
TLC explores **every continuation**, including storing S2's copy, with the original fairness
premises. It does not force a fair infinite delivery schedule. Its ordinary starts
cover a conflicting head, code before the change, a clean head with one possibly lost base push,
unbounded scans, and one head push (`MAX_HEAD=1`), so `told` and `toldCurrent` are checked for a
second conflicting head of the same pull request: the smallest bound where a new head can happen.
A copy whose conflict event key carries no head fails `told` there. Prefixes avoid re-exploring
every ordering of S1's already-tested delivery. Deep still explores those orderings from the
original initial states.

| Check or case | Fast `ci` | `deep` |
| --- | --- | --- |
| Every declared safety property | Unrestricted single-head and single-base cases plus bounded edge-case prefixes | Every original scenario and its original continuation bounds |
| Both Told forms and all eleven paired assumption controls | Stable-head initial states, one head push to a second head, and reachable S1/S2 frontiers; all continuations | Full deep union; the equivalent current form, with the session-specific late-copy control still paired |
| All ten witnesses and all fourteen planted faults | Seeded simulation plus TLC, at the smallest case that reaches or refutes each | Larger seeded simulation plus the full deep TLC union |
| Canonical names, ambiguous topics, former names, number boundaries, fresh chunk clocks | Guided operational cases, unit tests and real-consumer Go replays | The same checks plus unrestricted namespace continuations |
| New head and clean/conflicting base changes | Every interleaving within one head-push case or one base-push case | Three heads, three base pushes and the original joint head/base case |
| Crash, return to an old SHA, compaction, disconnect and replacement combinations | Deterministic model tests and production replays; bounded prefixes for individual cases | Original unrestricted returning-SHA, crash/replacement, inactive head/base/reopen, and larger histories |
| Production scheduler and actual per-session receipts | All four deterministic delivery/retirement replays, four seeded random traces, canonical-discovery and claim-clock replays | The same deterministic replays and the original 100 random traces from 1,000 samples |

No property, witness, fault or original deep scenario is removed. Deep simulation retains
200,000 samples of 120 steps over three pull requests, and draws a new random seed for each
simulator run. The CI seed is fixed at `0x51a7`;
its smaller simulation is a search aid, not a replacement for TLC's exhaustive safety run.

The ten fast witnesses are declared as Quint `observation`s. One seeded simulator run counts
them together instead of starting a process for each. Directed stale-answer, repeated-base and
identity-pruning prefixes also let the seeded fault runs find their own original-property
counterexamples. A sample that finds nothing still defers to TLC; it never proves a fault caught.

Reader fairness includes the listener's discovery request and Dispatch's catalog resolution,
not only merge-state reads of records that already exist. Otherwise a valid dotted-name topic
can wait forever before its first record is created while every record-read fairness condition
holds. Namespace delivery obligations apply only to the valid inputs in the model's bounded
number domain; a subscription to `0` or `2147483648` is not a subscription to a real pull request.

**Told's two temporal forms.** The original `toldWhileStuck` quantifies each `(PR, head,
session)` and requires `eventually(always(stuckAt(PR,head) and session==S))` to imply an eventual
receipt for that identity. A replaced head or departed session that never becomes current again
has a false antecedent: it does not leave an unpaid receipt obligation. Returning to an earlier
head can make that identity current again; its retained receipt still counts.

`toldCurrentWhileStuck` says that eventually every current conflicting `(PR, head, session)`
stays told. It implies the original form directly. Conversely, head/base/repeat/close/subscribe/
leave counters bound all changes to those matching predicates, and receipt history only grows.
After the last identity change, the original form gives each remaining identity its receipt.
Taking the latest of those times over the finite identity set gives the current form. Thus the
forms agree on these bounds; no environment case, head or session was removed for this rewrite.

CI keeps `told` as the original form and checks `toldCurrent` beside it. Each CI premise control
is `originalControl or currentControl`: a TLC counterexample must refute both on the same trace.
The late-copy control also retains its requirement that S1 received the head while S2 did not.
Deep exports the current form as `told` and `toldCurrent`, and uses its premise controls; the
late-copy control stays paired so its counterexample still includes S1's actual receipt.

Deep retains the original larger scenario bounds. Its recorded combined safety check visited
2,363,713 states in 139.39 seconds; the two current-form Told exports took 607.96 and 566.12
seconds. The paired late-copy control was refuted after 293,632 states in 324.94 seconds.
Deep allows five minutes for safety, witnesses, ordinary violations and planted faults, and
fifteen minutes for temporal checks other than `toldCurrent`. The deep simulator gets 30 minutes
per invocation, and `toldCurrent` gets 25 minutes. On the [standard Arm runner](https://github.com/cybermonklabs/legion/actions/runs/46775727595/job/143101624941),
simulation completed 200,000 samples of up to 120 steps in 1,516.4 seconds, and TLC checked
2,363,720 states for `toldCurrent` in 826.0 seconds. The five-minute fast-check limit is unchanged.

Each entry's transpile to TLA+ (`quint compile --target=tlaplus`) has its own bound,
`timeouts.transpile`, from measurement rather than the stage's timeout: 15.8 to 28.4 s per
entry on GitHub's runners (runs
[46590748250](https://github.com/cybermonklabs/legion/actions/runs/46590748250) and
[46582859485](https://github.com/cybermonklabs/legion/actions/runs/46582859485)) and about
21 s per planted fault on the 4-vCPU ci leg (run
[46646751357](https://github.com/cybermonklabs/legion/actions/runs/46646751357)). At ci it is
2 minutes, about four times the slowest. At deep it is 1 minute, twice the slowest.
The deep budget counts fifteen transpiles. The one-minute transpile allowance leaves room
for the longer `toldCurrent` check within the 21,000-second TLC budget.
A transpile past its bound fails every check of its entry with `NORESULT` naming the bound.

`TestMergeStateAgreesWithTheModel` drives production `Reader.Pass`, claim and answer
application, webhook observation, subscription scans, and publication. Its GitHub boundary
waits between starting and completing the modeled query. Publishes go through a real embedded
JetStream stream; each session has an actual durable pull consumer. Delivery steps fetch and
acknowledge real messages and compare `(PR, session, head)` receipts. A reachable deterministic
scenario guarantees coverage of a late copy and a crash retry. A second scenario replays a
closed record's compaction, reopening at the same SHA without another receipt, and a merge.
A third races an open answer against a close and reopens before compaction. Compaction resets
only the transient confirmation streak, matching production's cleared `First`; received and
decided identities survive. Its next decision needs two new reads a minute apart. A Go unit
test also checks that a subscription scan cannot recreate a retired merged record.
A fourth scenario stores S2's late copy without consuming it, advances through closed retirement,
and verifies that transport expiry does not invent a receipt for S2 or erase S1's receipt.
Deterministic scenarios run before random trace generation, so a planted publication fault
fails at its publication step without first generating the sampling corpus.
The retirement macro advances only that record's eligibility clock. It expires that pull
request's actual stored messages and buffered copies and models forgotten transport duplicate
IDs without shortening NATS's real 72-hour window. Receipt identities and counts never reset.
`TestReplayTransportExpiryDoesNotHideDuplicateReceipt` injects an actual second message after
transport expiry and requires a count of two for the same `(PR, session, head)` identity.
Seeded traces also explore two pull requests.
Consumer pending counts are snapshots, not receipt evidence. The replay pulls actual messages
even when that count is zero, waits for the requested copy, and buffers unrelated copies.
Its Go controls force a stale zero count with real queued messages and withhold the requested
copy while another pull request's copy arrives.
It fails when pinned Quint is unavailable. Envoy's ordinary Go test target,
`//packages/envoy/internal/mergestate:mergestate_test`, skips the model's three Go tests by name
with its `-test.skip` argument (`MODEL_TESTS` in that package's `BUILD.bazel`). The go-tests
leg invokes the same Bazel-built test executable with each of the manifest's three selectors.
At `ci` the depth runs as two legs, each a Bazel target in `internal/mergestate` under the
five-minute limit: `quint` (`:formal_model_stall_notice_envoy_quint`) runs the typecheck, the
Quint tests, the simulator and TLC with every planted fault, and `go-tests`
(`:formal_model_stall_notice_envoy_go_tests`) runs these Go tests. The Go tests live in
`internal/mergestate` because a test in `cmd/dispatch` compiles the whole Dispatch server, which
took one CI job past five minutes beside the TLC runs.

`TestMergeStateCanonicalDiscoveryAgreesWithTheModel` replays operational namespace traces
through the production resolver (`mergestate.NewRepositoryResolver`, which Dispatch's reader runs
over the App's fresh catalog), `Reader.Pass`, listener, real stream and session consumer.
It compares actual GraphQL repository targets, stored copies and receipts for both ambiguous
matches. The planted wrong-target transition changes the addresses used by real modeled reads;
its trace must fail the Go comparison at `readPass`. Separate namespace regressions also check
later subscribers and one discovery per session without extra merge-state reads.

The run-test files separate historical examples, review regressions, publication-state mapping,
interest expiry, and terminal-interest cleanup. Planted faults cover omitted and repeated
notices, early confirmation, forgotten clean observations, missing base reads, unsubscribed
reads, missing late copies, stale-answer loss, missing publication deduplication, and guessed
repository names. The exhaustive controls remove delivery and fairness assumptions individually.

### Review regressions

| Finding | Model check | Go check |
| --- | --- | --- |
| Publication crash and subscription race | `crashThenNewSessionTest`, per-session `onceForEachHead` | `TestReviewCrashThenNewSubscriberGetsOwnCopy`, `TestReviewSubscribeDuringPublicationHasNoBroadcastRace` |
| Stale terminal answer | `reopenedSurvivesClosedAnswerTest`, `noTriggerLost` | `TestReviewStaleTerminalAnswerKeepsReopen` |
| Returning conflict on a told head | `recurringConflictStandsTest` | `TestReviewRecurrentConflictRestoresStanding` |
| Lossy repository subject and disconnected property | `canonicalRepositoryIdentity`, `dottedTargetIsActuallyReadTest`, `ambiguousTargetsAreBothReadPublishedAndReceivedTest`, `wrongOperationalLookupIsObservedTest`; the fault changes operational discovery bindings | `TestMergeStateCanonicalDiscoveryAgreesWithTheModel`, `TestReviewCanonicalAndTopicRepositoryHaveSeparateIdentity`, `TestReviewDistinctCanonicalRepositoriesDoNotOverwrite`, plus canonical discovery-generation regressions |
| New session after completed discovery | `laterSessionRefreshesCatalogTest` | `TestReviewLaterSessionRefreshesCanonicalDiscovery`; the real-consumer namespace regression also checks one discovery per session without extra merge-state reads |
| Expiry, a return to an old SHA, and closed compaction | `normalStreamExpiryKeepsSentIdentityTest`, `returningShaKeepsSentIdentityTest`, `closedCompactionKeepsReopenIdentityTest`, `closedRetirementKeepsReceiptObserverTest`, `closedIdentityLossCannotHideDuplicateReceiptTest` | `TestReviewMergeIdentityRetentionAndScanRefresh`, `TestReviewReturningSHAKeepsDeliveryHistory`, `TestReviewClosedRetirementKeepsHeadSessionIdentityAcrossRestart`, `TestReviewRetirementCompactsClosedStateWithoutDeletingAnObservedReopen`, `TestReplayTransportExpiryDoesNotHideDuplicateReceipt` |
| S1's receipt cannot tell S2 | `told`, `toldWithoutLateCopies`, `firstReceiptDoesNotTellSecondSessionTest` | `TestMergeStateAgreesWithTheModel` checks actual per-session consumer receipts; `TestReplayReceivesActualCopyDespiteStaleConsumerCount` and `TestReplayDoesNotInventAMissingCopyFromOtherCopies` check the receipt probe |
| New subscriber after a clean read | `newSubscriberRefreshesCleanRecordTest` | `TestReviewLaterSubscriberRefreshesCleanRecord` |
| Known trigger while unsubscribed | `knownTriggersBlockStaleCopies`, `inactiveHeadPushCannotHideANewHeadFromNextSessionTest`, `inactiveBasePushCannotCopyAClearedConflictTest`, `inactiveObservedReopenCancelsRetirementTest` | `TestReviewUnsubscribedPushRefreshesStandingBeforeNextSession`, `TestReviewUnsubscribedObservedReopenCancelsRetirement`; no GitHub call is permitted before renewed interest |
| Retry and interest lifetime | `twentyFiveUnknownAnswersKeepInterestTest`, `noSubscribersStopRetriesAfterLeaseTest`, `departureBeforeFirstScanStopsUnknownRetriesTest` | `TestReviewUnknownNeverAbandonsInterestedRead`, `TestReviewInterestExpiryStopsUnknownAndFailedReads`, `TestReviewDepartureBeforeFirstScanStopsRetries` |
| Stale pass clock on a later chunk | `claim_clock_test.qnt`, operational `freshChunkClaims`: three claimed chunks, advancing time, and a competing reader; the planted fault changes the persisted deadline and permits a second read | `TestMergeStateClaimClockAgreesWithTheModel` replays all seven clock states through three calls of `Reader.Pass`, one query of each of three installations; the two earlier queries each take 20 seconds, within their 25-second deadline |
| Configured former repository names | `formerSubjectFindsCurrentCanonicalTargetTest` | `TestMergeStateFormerNameSubscriberReceivesExactlyOneCanonicalNotice` consumes one canonical notice with only former-name interest, then checks union/deduplication |
| GraphQL number domain | `zeroRejectedBeforeDiscoveryTest`, `oversizedIntRejectedBeforeDiscoveryTest`, `maximumPositiveIntStartsDiscoveryTest` | `TestReviewPullRequestNumberUsesPositiveGraphQLInt`, `TestReviewInvalidNumberCannotPoisonValidReadOrStartDiscovery` |
| Confirmation clock across closed compaction | `closedCompactionRestartsConfirmationClockTest`, `toldInTime` | `TestMergeStateAgreesWithTheModel` includes the 24-state compacted-confirmation trace |
| Consumption before retention | `consumedBeforeExpiry`, `toldWithoutRetention`, `unreadExpiryIsObservableTest` | `TestMergeStateAgreesWithTheModel` includes the 18-state unread-expiry trace with real per-session consumers |

Repository moves freeze the former canonical record before merging its sent and queued
identities into a configured, canonically known current record. The destination is committed
before the source is marked moved; retries union identities and retain each queued copy's
original stream identity, so a crash after an old-name publish cannot create a new-name duplicate.
A later configured return reactivates the prior canonical address and owes a fresh read,
without discarding that address's or the current source's sent identities and queued stream keys.
Current repository matching is case-insensitive; former subscription subjects remain case-sensitive.
`TestMergeStateMoveRetainsSentAndQueuedIdentity` covers recorded sends and a crash before the
sent mark with real consumer receipts. `TestRereviewMoveBackMustBecomeReadable` covers A to B
and back to A, both histories and queued keys, and confirmation and publication of a new head.
`TestRereviewReadinessGapMustRefreshStanding` covers accepted head and base triggers before
readiness and a restart that receives neither trigger again, through the production readiness
loop, scans, and `Reader.Pass`. A trigger after readiness must add its own owed read, beside the
one readiness owes, so a gate that dropped deliveries once the store opened fails it. Startup
readiness is outside the bounded model; this Go probe checks that accepted pre-readiness triggers
become retained read obligations. Repository-address
changes preserve the model's abstract pull-request identity; the migration regressions check
that abstraction boundary.

The operational clock property checks the competing reader's acquisition decision, not a
standalone arithmetic helper. The fault changes the deadline actually stored at acquisition;
the seven-state scheduler replay compares each production claim deadline and the final
competing acquisition against that execution.
The late-copy temporal control requires S1 to have received H, then keeps S2 on that same H while
withholding its copy. Its conclusion and `told` share the session-specific `received` predicate.
The unit control fails if that predicate accepts S1's receipt for S2, and the temporal control
then fails because its required counterexample disappears. Copy witnesses exclude an already
stored publication and do not attribute a publication after record expiry to an earlier copy.

## GraphQL budget

One Dispatch process reads at a time, and two of its queries of one App installation start at least
`mergestate.QuerySpacing` (4 seconds) apart. So one installation gets at most 3,600 / 4 + 1 = 901
queries in any hour, however many pull requests have a subscriber, however often their bases move,
and however often a listener starts and owes each of its records a fresh read. The reads that do
not fit wait.

After each query the installation also rests as long as that query took GitHub, which is at most
10 seconds (`mergestate.QueryTimeout`). So its queries take at most 35 seconds of any 60: half of
the minute, and half of the longest query.
[GitHub allows](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api)
60 seconds of CPU time for the GraphQL API in any 60 seconds.

The tests of `internal/mergestate/load_test.go` run the reader in simulated time.
`TestMergeStateReadsKeepTheirHourlyLimit…` hold the hourly limit with every answer `UNKNOWN`, with
twenty times the recorded pushes, with failures, at a listener's start and when the reading process
stops. `TestMergeStateNoticesComeInTime…` hold the limit on query time in a recorded hour, and how
soon a session hears of a conflict.

A query has no connections, so it costs one point: GitHub answered a `rateLimit.cost` of 1 for a
query of 400 pull requests and for one over 14 repositories. 901 points an hour are 18% of the
baseline of 5,000 points per hour that an installation has at least.

## Commands

From the repository root:

```sh
bazel test --config=ci \
  //packages/envoy/internal/mergestate:formal_model_stall_notice_envoy_quint \
  //packages/envoy/internal/mergestate:formal_model_stall_notice_envoy_go_tests
```

To check the `deep` depth on demand, run `models run stall-notice-envoy --depth deep` with the pinned model tools supplied in its environment.

Run the non-model Go checks from `packages/envoy`:

```sh
go vet -p 2 ./internal/mergestate ./internal/webhook ./internal/cistore ./cmd/dispatch
go test -count=1 -p 2 ./internal/mergestate ./internal/webhook ./internal/cistore ./cmd/dispatch
go test -count=1 -p 2 ./cmd/listener -run '^TestMergeState'
```

For the publication negative control, plant a no-op publication decision in the listener and
run `TestMergeStateAgreesWithTheModel`. The deterministic scenario must fail at its named
publication step rather than accept an empty publication set. Restore the production decision
before running the positive check.
