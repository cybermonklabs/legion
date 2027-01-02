// Package redeliver asks GitHub to redeliver the App webhook's failed deliveries.
//
// GitHub does not redeliver a webhook delivery the receiver failed: a delivery the Envoy
// listener did not answer 2xx (starting up, a CI-store write that ran out of retries, a publish
// NATS refused) or that GitHub could not complete (the listener down, a reply slower than ten
// seconds) is lost to every consumer unless someone asks for it again. The sweep is GitHub's
// documented remedy: list the App webhook's failed attempts, and redeliver each delivery that has
// no answered attempt, through `POST /app/hook/deliveries/{id}/attempts`. A redelivery carries the
// original X-GitHub-Delivery GUID, and the listener publishes GitHub envelopes under a JetStream
// MsgId of that GUID's dedupe key, so asking again for a delivery that did reach the stream adds
// nothing to it.
//
// A delivery is asked for again, on a doubling backoff, whatever status code its failed attempts
// carry, until GitHub records an OK attempt for it or 72 hours have passed since the first failed
// attempt the sweep saw: GitHub keeps a delivery 72 hours, and a 404 to the request says it no
// longer has it.
//
// Each sweep reads GitHub's mixed delivery listing. It discovers failures that received no HTTP
// answer, and a successful attempt on the same page can close a delivery without another request.
// An accepted redelivery, or one whose request lost its response, marks the record awaiting an
// answer. The record is due for attention after Sweeper.EventWait or at its next retry, whichever
// comes first. A listing that covers the request but returns no answer can mark it unanswered,
// and the index then wakes it at its next retry.
//
// The listener closes most awaiting records itself, before any read. GitHub sends a redelivery to
// the webhook under the original delivery's GUID (X-GitHub-Delivery), and once the listener's
// GitHub route has answered it 2xx, the answer GitHub logs as the OK attempt a read would find, the
// listener closes the open record of that GUID as delivered, with settled_by "event" (Settle),
// through the compare-and-set every record write is. It writes from a bounded queue off the
// request's path, so a slow or refused bucket write neither delays nor fails the delivery's answer:
// it logs the failure and leaves the record to the read. The listener's sweep sets EventWait to
// twice its interval, four minutes. GitHub answers a redelivery request 202 Accepted and makes the
// redelivery after, giving the receiver ten seconds to answer it, so four minutes leave that
// delivery and the bucket write time before the record needs attention. The ordinary listing
// can settle a record that remains open. Event settlement never starts a second listing.
//
// GitHub rate-limits the App: redelivery requests are paced (Sweeper.Pace), and a rate-limited
// answer to any request stops the sweep, which then sends GitHub nothing until the time GitHub
// gave, at least a minute doubled for every limit met with no hour of quiet before it, up to 64
// minutes. That hold is kept in the sweep's bucket (hold.go), so every sweep of the hook obeys it,
// whichever process runs it, by its own clock; a sweep that finishes clear of it clears it, and a
// sweep that reaches the floor of the App's budget (20% of the limit)
// pauses until GitHub resets it. Before a GitHub request, Dispatch can hold the listener and
// continuous operator for a duration measured on the sweep's clock. A refused admission stops the
// pass. App limits reported by GitHub are sent to Dispatch with the end GitHub stated on its own
// clock, which Dispatch holds the App until, plus a second, on the database's clock (AppHoldEnd),
// or, where GitHub stated none, with the wait left, whose end Dispatch computes once, at its first
// record; and kept owed until acknowledged.
// A hand-back carries the bucket hold between the sweep and Dispatch's PostgreSQL hold record.
//
// The running sweep reads the mixed listing to the previous sweep's start less cursorOverlap.
// A first sweep without a cursor reads the 72 hours GitHub keeps. Each returned page holds at most
// 100 attempts, so the cost of the listing follows the volume in that window. The sweep indexes
// each newly discovered failure before advancing past its page. If the listing shows that a
// failed delivery also succeeded, the sweep stores a closed record without sending a request.
//
// A sweep with a page cap shares it between the newest attempts and the oldest unfinished
// stretch. It can save progress on one stretch while another remains unfinished.
// It reserves App budget for due requests and can use that budget after GitHub refuses a page.
// It asks for other events before CI results, and asks last for failures with status 422.
// Within each group, deliveries never asked for come first. It handles those CI results newest
// first while they have more than 24 hours left, and handles the other deliveries oldest first.
//
// A sweep whose cursor names a judged attempt measures how late GitHub logs failed attempts
// (lateness.go), with no request more than it sends anyway: every attempt down to the end of its
// listing lay in the listing of a complete sweep, which decided each failed one and wrote it to the
// delivery's record (record.Seen), so a failed attempt at or below the judged one that no sweep
// decided its delivery from was logged after the listing that covered its time. The summary line
// counts those in late_caught=, and puts in max_lateness= the most look-back any of them needed:
// the judged attempt's time less the oldest time the listing returned at or below it, down to that
// attempt, since the listing ends at the first attempt past its end and an attempt listed below
// that one is missed whatever its own time. If a failure needs more than widenAt, the summary
// carries widened=true for widenFor. The mixed listing still uses the ordinary cursor bound.
// A late attempt inside that bound is decided as
// any other, logs at WARN with lateness=, counts in late= and asks GitHub for under the requests
// metric's caller webhook_redelivery_late (RequestsMetric). A failed attempt GitHub logs more than
// about cursorOverlap late lies below every listing's floor, as it did before the look-back. A
// cursor an older build wrote, whose records hold no seen, and a sweep after an unfinished listing,
// whose undecided attempts GitHub logged on time, measure nothing.
//
// The sweep reads the rest of the deliveries it must decide from an index of its records,
// keyed by the minute each next needs a sweep (index.go), rather than from every record the bucket
// holds, so what one sweep costs follows what is due and not what three days of deliveries left
// behind. The summary line's deliveries= counts the deliveries the listing names and the ones the
// index says are due, so a delivery waiting out its backoff outside the listing's window is not
// among them; waiting is counted for a delivery the listing does return before its next request is
// due, for one whose index entry is keyed to the sweep's own minute with its request later in that
// minute, since an entry is keyed by the minute and a sweep's window reaches to its own (openDue),
// and for one whose entry the sweep adopts because a build without the index rewrote its record:
// the sweep gives that record an entry of its own and then waits out a request still ahead, from
// whatever minute the adopted entry was keyed to (decide). A listed delivery whose GUID the bucket
// cannot key is not among them either: it is left out of the sweep with a WARN line (keyRefusal).
// The line's listing_requests= counts the listing requests the sweep sent, and
// deliveries_in_window= the attempts of every status the listing returned from the start of the
// stretch it was reading on, which bounds them: a stretch that ends where its window starts sends
// at most deliveries_in_window/100+1 requests.
//
// A sweeper sweeps one hook (Sweeper.Hook) and keeps that hook's state apart in the one bucket,
// under keys of its own (Sweeper.key): its cursor, its listing's progress, its back-fill marker,
// and the records and index entries of its deliveries, which it alone reads and decides. GitHub
// gives an event one GUID on every webhook it reaches, so two sweepers of two Apps' webhooks over
// one bucket, as a deployment runs while it moves its webhook from one App to another, each keep
// their own record of such a GUID, and neither asks its App for the other's delivery, which the
// asking App would be answered 404 for and close as gone.
//
// A delivery's GUID, event and action are GitHub's text, and so is every key that holds a GUID, so
// each line and error of this package shows them as githubapp.ShownBody shows GitHub's text: whole
// up to 512 runes, and past that its first 512 runes and its size. An error the bucket answered
// quotes the key it refused. githubapp.ShownErr cuts such an error whole, as it cuts any other
// error that quotes GitHub's text, with the size of the error's text (bucketErr). GitHub's
// text in the errors of the GitHub calls (Sweeper.GitHub) reaches the sweep already cut by the
// githubapp client, so the sweep shows those errors as they are:
//
//   - A refusal's body is cut alone, with the body's size.
//   - A value an answer could not decode, in a time parse error or a JSON type error, is cut
//     alone, with the value's size. The error still names the layout, or the field and the type.
//     The reason of a time parse error quotes the text after a valid time, and it is cut alone
//     too, with the reason's size.
//   - A transport error cuts its URL, with the URL's size, and its cause. A line the cause quotes
//     is cut with the cause's text, with the size of the cause's text.
//   - githubapp.ShownErr answers no error longer than 4,414 bytes. An error whose text is still
//     longer after the cuts above is cut whole, with the size of that text.
//
// Envoy's webhook listener runs the sweep (cmd/listener), signing its calls with the App's private
// key, which the list and redeliver endpoints require (they take only an App JWT). Every listener
// with the setting on sweeps, and those of one hook share the bucket: the listener's replicas, two
// listener Deployments, the old and the new pods of a rollout. So each names itself in the hook's
// lease (Sweeper.Holder, lease.go), and only the holder sends GitHub requests. A sweep starts by
// taking or renewing the lease, and a sweep that finds another sweeper's live lease does nothing
// else; it counts standby in SweepsMetric and logs no line of its own, only an INFO line each time
// the holder it finds changes. The holder checks the lease again before each request (limitHeld),
// so a holder another sweeper replaced after its lease lapsed stops before its next request, with
// that request's claim undone. A holder that stops (Run's context ends) releases the lease as it
// returns: it writes until as now, by compare-and-set over the revision it read, so another
// sweeper takes the lease at its next sweep. A lease whose holder died without stopping, or whose
// release the bucket refused, lapses LeaseFor, five minutes, after its holder last wrote it, and
// another sweeper takes it at its first sweep after that. The lease is among sweepers and
// the gate is Dispatch's: a holder still sends only while the gate is open. Two sweepers sweeping
// at once, through a lapse a slow holder did not see, still take a delivery only through the
// compare-and-set claim on its record, so neither asks for one twice.
//
// # The bucket's format
//
// TestTheRedeliveryBucketKeepsItsFormat (bucket_golden_test.go) has today's sweep write one record
// in each state into the bucket, on a clock set to a fixed moment, and compares every key the
// bucket then holds exactly, and each value as JSON with its members in any order, with
// packages/envoy/internal/redeliver/testdata/bucket-golden.json. The states are open and
// due with no next_attempt_at, in backoff with a next_attempt_at, claimed in_flight, delivered,
// expired, a first claim undone at a rate limit, awaiting its read-back, which the test reaches
// through the sweep itself: when GitHub returns 429 on the first request, undoClaim restores
// the discovered delivery and keeps the claim's index entry without counting a request; a read
// finds no answer for another delivery before its next request is due; and delivered with
// settled_by "event", which Settle closes after the sweep's request. The golden also holds the
// lease a sweeper with a Holder takes.
//
// The golden also captures a named hook with two unfinished stretches and the older one due first.
//
// Every record the sweep decided also
// holds seen, the newest failed attempt it decided the delivery from, the undone claim's among
// them, since decide writes seen before the claim and undoClaim puts that record back. Each record
// whose last request's answer no sweep has read holds awaiting, and the one awaiting its read-back
// holds unanswered too. The golden also holds the index entry each record names, each open record's
// and the undone claim's, the cursor with its judged attempt and its measured mark, the back-fill
// marker, the unfinished listing and the rate-limit hold. The test checks that the bucket holds
// every entry a record names. A change of a member's name, type or default, or of a key or the key
// layout, fails the test until the same change rewrites the golden (-args -update).
//
// The App hook keeps its state under the bucket's 72-hour TTL (retention in
// sweep.go, which OpenState gives the bucket), so a key nothing writes again expires 72 hours after
// its last write. A named hook (Sweeper.Hook) keeps the same keys, each behind its hook and a dot
// (Sweeper.key):
//
//   - guid.<GUID> (recordPrefix): the delivery's record (record in state.go). attempts, refusals
//     and delivery (the failed attempt discovered before the first claim or named in the latest
//     claim or request, a githubapp.Delivery) are always there; last_attempt_at, next_attempt_at,
//     first_delivered_at and claimed_at are left out when zero, seen (the id of the newest failed
//     attempt a sweep decided the delivery from) when zero, as an older build writes it, awaiting
//     (the time of the request whose answer no sweep has read) and unanswered (the start of the
//     read that found no answer to that request before the next one was due) when zero, and
//     delivered, expired, expired_reason, in_flight and pending when false or empty; settled_by,
//     "event" on a record the listener closed as it accepted the redelivery (Settle), is left out
//     of every other record. A record is open while it is neither delivered nor expired and its
//     delivery names a GUID (record.open), so a record with the zero delivery is not open, whatever
//     else it holds.
//   - cursor (cursorKey): at, indexed, judged, measured and widened_until (cursorRecord): at is the
//     start of the last complete sweep, which always writes indexed and measured true
//     (writeCursor); judged, left out until GitHub has listed the sweep any failed attempt, holds
//     the id and delivered_at GitHub gave the newest failed attempt the sweeps have listed
//     (judgedAttempt); and widened_until, left out when zero, is until when the look-back stays
//     widened.
//   - index (indexKey): the back-fill marker, whose one member at (indexMarker) is the start of the
//     sweep whose back-fill gave every open record an index entry (backfillIndex). The marker is
//     fresh while at is no further behind than Lookback (indexFresh); a running sweep back-fills,
//     reading every record, when it is not, or when the cursor lacks indexed.
//   - pending.<YYYYMMDD>.<HH>.<MM>.<GUID> (pendingKey, pendingLayout): one index entry per open
//     record, keyed by the UTC minute that delivery next needs a sweep, with an empty value; an
//     awaiting record needs one Sweeper.EventWait after its request, at the minute of its request
//     for a sweeper with none. Once a read marks it unanswered, the next entry is due at its retry.
//   - listing (progressKey): a running sweep's unfinished listing (listingProgress): at, the start
//     of the sweep that last read the newest attempts; judged, left out when zero, the id of the
//     newest attempt that sweep judged; and owed, newest first, at most two stretches (maxOwed),
//     as main kept, the newest taking in the bound of any stretch after it but the oldest,
//     each with a page link (next) and its time bound (bound). The optional judged ID is
//     checkpoint metadata. The time bound ends the stretch. The optional older_first marks an
//     older stretch's turn when the page budget cannot be shared. A complete sweep writes the
//     cursor and deletes the listing progress.
//   - hold (holdKey): the sweep's rate-limit hold (hold): until, the time before which no sweep
//     sends GitHub a request; strikes, the limits met in the current run of them; struck_at,
//     the last of those; and dispatch, any App limit deadlines Dispatch has yet to acknowledge,
//     with dispatch_at, when the sweep met each; dispatch_stated, the end GitHub stated for each
//     on its own clock (its Date plus its wait, or the end it named), where it stated one;
//     dispatch_date, GitHub's Date on that refusal, on GitHub's clock, where it sent one, so that
//     Dispatch holds the App for the wait the sweep read, dispatch less dispatch_at, no longer
//     than the stated end less the Date (appLimitWait), and until the stated end only where GitHub
//     sent no Date (AppHoldEnd); dispatch_recorded, for a limit Dispatch holds for a wait, the end
//     a Dispatch process that left the limit owed recorded for it on the database's clock, which
//     every later record holds until; dispatch_written, when the stream stored the write that put
//     each limit there, on the NATS server's clock, which each later write keeps (hold.stamped);
//     and dispatch_id, a random number that names each limit, so that an acknowledgement or a
//     clear removes that limit and no other (hold.names). A sweep that finishes clear of the hold
//     deletes it.
//   - hold.clock (clockProbeKey): what a Dispatch carry writes to read the NATS server's clock, so
//     that it measures the age of a limit held for a wait (Sweeper.bucketNow).
//   - since (sinceProgressKey): the listing progress of an operator's sweep over a fixed window.
//   - gate (gateKey): the gate (GateState) that Dispatch, not a sweep, writes while it holds the earlier Dispatch sweep's lease (cmd/dispatch, redelivery_gate.go): until, zero once closed, and holder; a sweep with Sweeper.Gate sends GitHub a request only while until is more than gateSendBound ahead.
//   - lease (leaseKey): the hook's lease among its sweepers (lease): holder, the Sweeper.Holder of
//     the sweeper that holds it, and until, when it lapses on that sweeper's clock, which a holder
//     that stops sets to its own now (releaseLease). Only a sweeper with a Holder reads or writes
//     it, by compare-and-set over the revision it read from the stream's leader.
//   - validator (validatorKey), validator.index.<gen>.<part>, validator.used and
//     validator.<page>[.<gen>.<part>]: the answers GitHub gave the pages of the delivery listing a
//     sweep read, with their ETags and headers, so a listener started later sends each such page
//     with the kept ETag and GitHub answers an unchanged page with a 304, which does not count
//     against the App's rate limit (ListingValidator, githubapp.ConditionalReads.KeepDurably).
//     validator.<page>, where page is the hex of the first 8 bytes of the SHA-256 of the key the
//     client names the answer by ("sha256:" and the hex SHA-256 of the key its memory keeps the
//     answer under, githubapp's durableKey, one for each URL that answered a trip, so a page GitHub
//     redirected keeps the answer of each hop as a page of its own, and no key or value holds the
//     text of any URL), holds that key, the count of its keys, the generation of its later keys (8
//     random bytes each Save draws), the SHA-256 of the packed answer and the answer's first
//     validatorPartBytes; validator.<page>.<gen>.<part> holds each later share, up to
//     validatorParts in all. The age of a kept answer runs from the time the NATS server stored
//     validator.<page>, on the server's clock, which runs the bucket's TTL. validator is the index,
//     binary: a version byte, 5, then for each page, most recently used first, its 8-byte ID, its
//     charge, what main's conditional reads charged its answer (githubapp.DurableCharge), the
//     revision of its first key, the minute of its last Save and a byte that is 1 where the page is
//     evictable: its answer names no next page, the listing's last page, or holds fewer than 100
//     deliveries, a partly filled page, or holds no answer the client packed; at most
//     validatorPages pages and validatorBytes charged. Past validatorBytes a Save evicts the pages
//     used least recently, as main's byte LRU did; past validatorPages it evicts the evictable page
//     used least recently, the page it saves only where no other page kept is evictable, or, where
//     none is evictable, the page used least recently. validator.index.<gen>.<part> holds each
//     later share of the index. validator.used holds a version byte, 1, then the 8-byte IDs of the
//     pages loaded since the last Save, oldest first, at most validatorUsedPages: a listener writes
//     it, by compare-and-set, at most once every 8 seconds while its Loads find answers, each write
//     sent only before validatorUsedEvery, 10 seconds, after the first Load it names since the last
//     write (a write already sent may be stored later), and once more before its sweep lets another
//     process take the hook's lease: at the end of each pass, before it marks the lease idle, and
//     at a stop, before it releases the lease; a write where no Load found an answer since the last
//     write that succeeded writes nothing, and a write that succeeds drops the pages it names from
//     those its listener notes. A Save reads it from the stream's leader, as each write of it does,
//     puts first in the index the pages its listener wrote since its last Save that no Save placed
//     since, then the key's pages, where no Save wrote the index after the key's last write, then
//     those its listener noted and has not written, and then deletes it by compare-and-set, so a
//     page read before a restart keeps its place, a page its listener wrote keeps it where the Save
//     cannot read the key, and no page of a key a Save placed, or could not read, goes first again,
//     ahead of pages saved since. A write keeps the key's pages only where no Save wrote the index
//     after the key's last write, as its listener last wrote the index, or read its first key from
//     the stream's leader, since it started or last let the lease pass, and otherwise as it then
//     reads that key from the leader. A Save that fails and whose clean-up writes the index notes
//     again the pages it would have placed first. The listener writes validator.<page> by
//     compare-and-set over the revision it last read, so an answer saved from an older read never
//     replaces a newer one, and only once that write won writes validator, by compare-and-set,
//     naming the page at the revision its write answered, and only while validator.<page>, which it
//     reads after each read of the index, is still at that revision; where that index write fails
//     it deletes the page's keys and writes validator once, without the page where it names the
//     page at that revision or an earlier one, and as it read it otherwise, so a Save that read the
//     index before loses its compare-and-set and reads the page again. It deletes an evicted page's
//     keys only where its first key is still at the revision the index named. It reads a page's
//     keys before each page, and those of a URL a redirect names between the trips of the page's
//     request, with the request's end moved as late as that read took, and, where the answer is an
//     hour old or more, saves it again; after each full answer that carries an ETag, after a 304
//     that changes the Link GitHub pages by, and after a 304 for a page the bucket holds no answer
//     for, it reads the page's first key, writes the page's keys, reads validator.used from the
//     stream's leader, reads the index and the page's first key, writes the index, deletes
//     validator.used where it named pages and deletes the keys of the pages it evicts: for pages of
//     one key, 1 read a page, and 1 more for each URL a redirect names, and 4 reads and 2 writes
//     for each page it saves, a refresh 3 reads and 2 writes, and at most 1 read and 1 write of
//     validator.used per 8 seconds of Loads that find answers, 1 of each at the end of each pass,
//     and 1 of each at a stop after a pass whose last write failed, and 1 read of the index's first
//     key from the stream's leader before a write that finds pages its listener did not note, at
//     most one that lands a pass. Dispatch and the operator's command neither read nor write them.
//   - counted.<batch>: a report of the sweep's GitHub calls Dispatch claimed, then counted, on its
//     GitHub rate counter (bus.DispatchRedeliveryRequest.Batch). Before it counts the report, an
//     attempt of Dispatch's creates the key holding "claimed <token> <ms>", its own token and the
//     time of the claim; right before it counts, it writes the claim again, with the time then, over
//     the claim's revision, and counts nothing where another attempt took the claim over; once it
//     has counted, it writes "counted" over the claim's revision. An attempt that finds the key
//     counted counts nothing, so a report the sweep sends again counts once whichever Dispatch
//     process takes it. An attempt whose create or check fails reads the key back and counts where
//     it holds its own token, after a failed check only once it has written the claim's time again
//     over the revision read; an attempt that finds another's claim counts nothing and answers not
//     OK, unless the claim is a minute old or more, which it takes over by compare-and-set and
//     counts. A Dispatch process answers a report not OK, with no read or write, while an attempt
//     of its own still counts it; that attempt finishes on a context of its own, also after the
//     listener's request to it ended. Where Dispatch can neither write nor read the key, it counts
//     nothing and answers the request not OK, so the listener sends the report again. An attempt
//     that counts makes 3 writes on the ordinary path, the claim, its check and "counted"; a failed
//     create or check adds a read and at most one write, so at most 5 writes and 2 reads. A report
//     is counted once more, never lost, for each Dispatch process that stalls past the minute
//     between its check and its "counted" write, or dies between its count and that write, and once
//     more after two NATS failures in a row: a "counted" write that does not land, then an answer
//     that does not reach the listener, which sends the report again (cmd/dispatch's
//     redeliveryCallCounter, a named limit). The bucket's TTL removes it 72 hours after its last
//     write; the listener drops a report it has kept for 71 hours (maxReportAge), as it is about to
//     send it, so it sends none again once its key may be gone. The listener neither reads nor
//     writes it.
//
// The rules the bytes do not carry:
//
//   - The claim. Before each redelivery request Sweeper.decide writes a claim: the record it read,
//     with in_flight true, claimed_at the sweeper's clock and delivery the attempt the request
//     names. The claim stands until claimEndsAt, claimed_at plus claimDeadline(), which is three
//     times githubapp.RequestTimeout (20 s), so a minute. A sweeper that reads a record in_flight
//     before that moment, on its own clock, counts the delivery claimed-elsewhere and writes no
//     record, only the entry the claim's end is owed when the record names none (indexClaimEnd). At
//     or after that moment the claim is void: decide clears in_flight and claimed_at and decides
//     the delivery from the rest of the record. GitHub's answer is written over the claim's
//     revision and ends the claim (recordOutcome, expire). A request GitHub rate-limited, or one a
//     rate limit held back (limitHeld), puts back the record the sweep read before the claim, over
//     the claim's revision, with pending naming the claim's entry (undoClaim). The record put back
//     is the one decide wrote seen on, so the attempt the sweep decided from is not read as late
//     again. Even an undone first claim leaves the delivery open: discovery wrote its failed
//     attempt and first failure time before the claim. The claim's index entry makes the
//     delivery due again even if no subsequent failure listing reaches its original page.
//   - Compare-and-set. Every record write, the cursor's write and the hold's strike is a
//     compare-and-set over the revision the sweeper read (writeState): it creates the key when that
//     revision is zero and otherwise updates the key only at that revision. A record write that
//     loses the race is written false with no error, since another sweeper decided the delivery
//     first (putRecord); a cursor write that loses it is dropped (writeCursor), and a hold write
//     that loses it reads the hold again and keeps the later until. The index entries, marker and
//     listing progress use Put and Delete. A progress write that loses a race can make a later
//     sweep read again what one of the writers read.
//   - The pending index follows each open record. pendingFor is the entry a record must have once
//     it is written at now: none once it is delivered or expired, and otherwise the minute of the
//     claim's end while it is in_flight, else of its awaiting plus Sweeper.EventWait, capped at
//     next_attempt_at, while no read has marked it unanswered. An unanswered record is due at
//     next_attempt_at. No index entry is due before now. writeRecord, which every record write but
//     undoClaim's goes through, writes
//     that entry first (putPending), then the record with pending naming it (putRecord), then
//     deletes the entry the record named before (dropPending). undoClaim keeps the claim's entry.
//     An entry whose record is gone or not open, or whose record names another entry, is a stray.
//     The sweep deletes it once its key is more than strayMargin behind now (Sweeper.openDue);
//     an open record that names no entry adopts the entry that reads it.
//   - The steps of Sweeper.decide. For each delivery, in this order: a closed record is closed and
//     left as it is; a record under a live claim is claimed-elsewhere; a void claim is cleared and
//     awaits the answer to the request its sweeper may have sent; the newest failed attempt the
//     delivery is decided from becomes the record's seen when newer. A listed successful delivery
//     closes its record. A failed delivery whose first attempt is at least 72 hours old is
//     expired (expire); a record awaiting an answer (awaitingSince) stops awaiting when the newest
//     failed attempt is newer than the attempt its last request named; one marked unanswered whose
//     next request is still ahead is waiting. A covered mixed listing that finds no answer before
//     the retry is due marks it unanswered and moves its index entry to the next retry. Once that
//     retry is due, an unfinished listing holds the request unless it is near GitHub's expiry.
//     A record that names no entry is written again so that it has one;
//     a record whose next_attempt_at is still ahead is waiting, and written again only when its
//     seen, awaiting or unanswered moved; otherwise the claim is written, the request made, and
//     GitHub's answer written over the claim (recordOutcome): attempts or refusals counted,
//     last_attempt_at set, awaiting set unless GitHub refused the request with a status,
//     next_attempt_at nine tenths of the backoff after the claim, or sooner for a pull request
//     or workflow run within one backoff of its last sweep interval before expiry. A 404 expires
//     the delivery (expire); a rate limit undoes the claim (undoClaim).
package redeliver
