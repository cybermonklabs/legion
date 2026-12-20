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
// The listing takes every attempt and judges each GUID as GitHub's own redelivery script does: a
// GUID with an OK attempt is delivered, whatever its failures, and every attempt whose status is
// not OK is a failure. GitHub's status=failure filter takes only status codes from 400 to 599, and
// nothing shows that GitHub gives an attempt that got no HTTP answer (a timeout, a refused or reset
// connection) a code in that range.
//
// GitHub rate-limits the App: redelivery requests are paced (Sweeper.Pace), and a rate-limited
// answer to any request stops the sweep, which then sends GitHub nothing until the time GitHub
// gave, at least a minute doubled for every limit since a sweep last finished clear. That backoff
// is the sweep's own scope (backoffScope) in the GitHub rate limits every Dispatch process
// shares (githubapp/ratelimit), judged by the database's clock.
//
// The running sweep lists GitHub's attempts back to the newest attempt the last sweep that ran
// whole judged, by GitHub's own id and delivered_at (the cursor's judged), less listingLookback,
// 30 seconds, and by time never further back than the cursor, the start of that sweep, less
// cursorOverlap; an attempt GitHub lists above the judged one is listed whatever its time. So each
// attempt is listed by the first sweep after GitHub logs it, and again only while it lies inside
// the look-back. An attempt GitHub logged below a newer one is still listed while it lies inside
// the look-back, unless an attempt GitHub lists above it already lies past the listing's end. A
// cursor that names no judged attempt sends the listing back to the cursor less cursorOverlap by
// time alone; a first sweep, with no cursor, lists the 72 hours GitHub keeps. After a listing an
// earlier sweep left unfinished, the newest attempts are listed back to that sweep's start less
// cursorOverlap, and at no attempt GitHub lists above the newest one that sweep judged (the listing
// progress's judged). What a sweep's listing costs follows the deliveries since the sweep before,
// one request for each page of up to 100 attempts, and not a fixed window. It reads a page at a
// time and decides that page's deliveries before it asks for the next, so it never holds the
// attempts it listed (listing.go). A delivery is decided when the
// listing names it: a failed attempt brings it into the sweep, and so does an OK redelivery of a
// delivery whose record is still open, which closes that record (openRedelivered). A listing a
// failure, a rate limit or a cap cuts short leaves its progress, and the next sweep takes it up at
// the first page this one did not finish.
//
// Once a day (latenessCheckEvery) one running sweep lists its newest attempts back to its cursor
// less cursorOverlap, the floor every listing's time bound keeps, to measure the look-back in
// production. Each failed attempt past where listingLookback would have ended that listing that no
// sweep decided its delivery from (the delivery's record holds no attempt as new, record.Seen) is
// one the look-back missed: the sweep decides its delivery as any other, makes any request for it
// under the caller kind webhook_redelivery_late (LateCaller) in
// envoy_dispatch_github_requests_total, logs it at WARN with its lateness, how far below the
// judged attempt GitHub's time puts it, and counts it in the summary line's late=, whose
// lateness_check= says the sweep was the day's check or took up the rest of one. A check a cap or a
// failure cuts short keeps that it is one with its listing's progress, so the sweep that takes it
// up counts the rest. The cursor keeps when the last check ran.
//
// The running sweep reads the rest of the deliveries it must decide from an index of its records,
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
// Dispatch runs the sweep because it holds the App's private key, which the list and redeliver
// endpoints require (they take only an App JWT).
//
// # The bucket's format
//
// TestTheRedeliveryBucketKeepsItsFormat (bucket_golden_test.go) has today's sweep write one record
// in each state into the bucket, on a clock set to a fixed moment, and compares every key the
// bucket then holds exactly, and each value as JSON with its members in any order, with
// packages/envoy/internal/dispatch/redeliver/testdata/bucket-golden.json. The states are open and
// due with no next_attempt_at, in backoff with a next_attempt_at, claimed in_flight, delivered,
// expired, and a first claim undone at a rate limit, which the test reaches through the sweep
// itself: a failed delivery with no record whose first redelivery request GitHub answers 429, so
// undoClaim puts back the zero record with the claim's entry, a record that is not closed, whose
// delivery is the zero githubapp.Delivery and so names no delivery, and whose pending names the
// claim's entry. The golden also holds the index entry each record names, each open record's and
// the undone claim's, the cursor, the back-fill marker and the listing progress the rate-limited
// sweep left, and the test checks that the bucket holds every entry a record names. A change of a
// member's name, type or default, or of a key or the key layout, fails the test until the same
// change rewrites the golden (-args -update). Envoy intake reads this format from the golden and
// from this comment, and imports no Dispatch package.
//
// The App hook's state is six kinds of key, all under the bucket's 72-hour TTL (retention in
// sweep.go, which OpenState gives the bucket), so a key nothing writes again expires 72 hours after
// its last write. A named hook (Sweeper.Hook) keeps the same keys, each behind its hook and a dot
// (Sweeper.key); the golden holds the App hook's alone:
//
//   - guid.<GUID> (recordPrefix): the delivery's record (record in state.go). attempts, refusals
//     and delivery (the GitHub attempt the last request or the claim named, a githubapp.Delivery;
//     its zero value until a claim names an attempt — in a record the sweep expired with no prior
//     claim, in the record an undone first claim puts back, below, and in that record once a later
//     sweep writes it delivered or expired) are always there; last_attempt_at, next_attempt_at,
//     first_delivered_at and claimed_at are left out when zero, and delivered, expired,
//     expired_reason, in_flight and pending when false or empty; seen, the id of the newest failed
//     attempt a sweep decided the delivery from, is left out when zero, as an older build writes
//     it. A record is open while it is neither delivered nor expired and its delivery names a GUID
//     (record.open), so a record with the zero delivery is not open, whatever else it holds.
//   - cursor (cursorKey): at, indexed, judged and checked (cursorRecord): at is the start of the
//     last complete running sweep, which always writes indexed true (writeCursor); judged, left
//     out until GitHub has listed the sweep any attempt, holds the id and delivered_at GitHub gave
//     the newest attempt the sweeps have listed (judgedAttempt); and checked is the start of the
//     last lateness check, or of the sweep that started the day when none has run.
//   - index (indexKey): the back-fill marker, whose one member at (indexMarker) is the start of the
//     sweep whose back-fill gave every open record an index entry (backfillIndex). The marker is
//     fresh while at is no further behind than Lookback (indexFresh); a running sweep back-fills,
//     reading every record, when it is not, or when the cursor lacks indexed.
//   - pending.<YYYYMMDD>.<HH>.<MM>.<GUID> (pendingKey, pendingLayout): one index entry per open
//     record, keyed by the UTC minute that delivery next needs a sweep, with an empty value; an
//     entry whose record is not open, an undone first claim's among them, is a stray (below).
//   - listing (progressKey): a running sweep's unfinished listing (listingProgress): at, the start
//     of the sweep that last read the newest attempts; judged, left out when zero, the id of the
//     newest attempt that sweep judged; and owed, at most two stretches of a page link (next), the
//     time they end at (bound) and, left out when zero, the id of the judged attempt no newer than
//     which they end (judged), the judged attempt of the head the stretch is the rest of, and,
//     left out on every stretch but the rest of the day's lateness check, check (checkState): end
//     and end_judged, where listingLookback would have ended that check's head, judged_at, the
//     time of the attempt the cursor named judged, and past, left out when false, that the check
//     had read past that end (stretch). A sweep that ends its listing whole deletes it as it
//     writes the cursor.
//   - since (sinceProgressKey): the same for the sweeps given a window of their own, apart from the
//     running sweep's; such a sweep that owes nothing more deletes it.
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
//     the claim's revision, with pending naming the claim's entry (undoClaim). Where the claim was
//     the delivery's first write, the record read is the zero record (readState reads an absent key
//     as the zero value at revision zero), so the undone claim leaves a record with the zero
//     delivery and the claim's entry: neither open nor closed, and its entry a stray (below).
//     GitHub's listing of the failed delivery brings the delivery back to the sweep: a later sweep
//     whose listing (GitHub.DeliveryPage, in Sweeper.Sweep) returns one of its failed attempts hands
//     them to decide, which reads the record as a delivery no request was made for: not closed, not
//     in_flight, no request counted, its first failed attempt the oldest listed (firstDeliveredAt,
//     since the record holds no time of its own), naming an entry, so not written again for one,
//     and due at once, with no next_attempt_at. It is written delivered when GitHub lists an OK
//     attempt for it and expired 72 hours after its first failed attempt, and is otherwise claimed
//     with delivery the newest listed attempt and asked for; the claim's write (writeRecord) puts
//     the claim's own entry and deletes the undone claim's, unless openDue deleted that one first
//     as a stray in the same sweep. Nothing else brings the delivery back: openDue skips its record
//     as not open, and the back-fill and a sweep given a window of its own read open records alone
//     (scanOpenRecords). The sweep that undid the claim stopped at the rate limit before it finished
//     that page, so it wrote no cursor (stoppedAtLimit returns before writeCursor) and its progress
//     still names that page, which the next sweep of its kind reads again; a failed attempt that no
//     later listing reaches is asked for no more, and its record expires with the bucket's TTL, as
//     a delivery with no record does.
//   - Compare-and-set. Every record write and the cursor's write is a compare-and-set over the
//     revision the sweeper read (writeState): it creates the key when that revision is zero and
//     otherwise updates the key only at that revision. A record write that loses the race is
//     written false with no error, since another sweeper decided the delivery first (putRecord); a
//     cursor write that loses it is dropped (writeCursor). The index entries, the marker and the
//     listing progress are not compare-and-set writes: entries are written with Put (putPending)
//     and deleted with Delete (dropPending), the marker is written with Put (backfillIndex), and
//     the progress with Put and Delete (saveProgress), so two sweepers writing one key have nothing
//     to settle; a progress that loses a race makes a later sweep read again what one of them read.
//   - The pending index follows each open record. pendingFor is the entry a record must have once
//     it is written at now: none once it is delivered or expired, and otherwise the minute of the
//     claim's end while it is in_flight, else of its next_attempt_at (attention), but never a
//     minute before now. writeRecord, which every record write but undoClaim's goes through, writes
//     that entry first (putPending), then the record with pending naming it (putRecord), then
//     deletes the entry the record named before (dropPending). undoClaim keeps the claim's entry.
//     An entry whose record is gone or not open (closed, or holding the zero delivery, as after an
//     undone first claim), or whose record names another entry, is a stray, which a running sweep
//     that reads it deletes once its key is more than strayMargin behind now (Sweeper.openDue);
//     an open record that names no entry adopts the entry that reads it.
//   - The steps of Sweeper.decide. For each delivery, in this order: a closed record is closed and
//     left as it is; a record under a live claim is claimed-elsewhere; a void claim is cleared; a
//     delivery GitHub logged OK is written delivered when it has a record; one whose first failed
//     attempt (first_delivered_at, or the oldest listed, firstDeliveredAt) is 72 hours (retention)
//     old or older is written expired (expire); a record that names no entry is written again so
//     that it has one; a record whose next_attempt_at is still ahead is waiting; otherwise the
//     claim is written, the request made, and GitHub's answer written over the claim
//     (recordOutcome): attempts or refusals counted, last_attempt_at set, next_attempt_at nine
//     tenths of the backoff after the claim (duty.LeasePeriod), and expired at a 404 (expire); at a
//     rate limit the claim is undone (undoClaim). A dry run writes none of these.
package redeliver
