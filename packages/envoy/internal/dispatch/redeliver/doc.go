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
// For pull_request and workflow_run, the backoff makes the next request due no
// later than one sweep interval before expiry, or at once inside that interval.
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
// A running sweep discovers failures before sending any redelivery requests. It lists
// attempts back to its cursor less an overlap for clock skew, or to 72 hours ago if
// there is no cursor. It saves each page's new failures as open records with
// due index entries before saving the next page link, so a process can stop
// before sending a request without losing what it found. A discovery cap
// (MaxDecisions) or the App's rate budget can leave unfinished pages. To keep
// a full head from starving older pages, the running sweep alternates which
// it reads first: the newest attempts or the oldest unfinished stretch.
//
// A sweep asks for due pull_request and workflow_run deliveries first, including
// retries from the due index, ordered by the oldest failed attempt known for each
// delivery. Newer failed attempts of the same delivery do not reset that time.
// Other events use the remaining POST budget: the head's failures, then due
// retries, then the rest of the backlog. The due index finds work even after its
// attempts stop appearing in the listing. The operator command reads all open
// records instead of using the index.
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
// The golden fixture at testdata/bucket-golden.json shows the keys and values
// written by TestTheRedeliveryBucketKeepsItsFormat. A change of a member's name, type or default,
// or of a key or the key layout, fails the test until the same change rewrites the golden
// (-args -update). Two builds of a rolling release share the bucket, so each must read the
// other's records. A delivery found and not yet asked for is an open record with no
// next_attempt_at and no request counted, which a build that requests as it lists also reads as
// due.
//
// The App hook's state is six kinds of key, all under the bucket's 72-hour TTL (retention in
// sweep.go, which OpenState gives the bucket), so a key nothing writes again expires 72 hours after
// its last write. A named hook (Sweeper.Hook) keeps the same keys, each behind its hook and a dot
// (Sweeper.key).
//
//   - guid.<GUID>: a delivery record. attempts, refusals and delivery are always
//     present. delivery is a failed GitHub attempt, kept so the index can bring a
//     delivery back once its attempts leave the listing. last_attempt_at,
//     next_attempt_at, first_delivered_at and claimed_at are omitted when zero.
//     delivered, expired, expired_reason, in_flight and pending are omitted when
//     false or empty. An open record names a delivery GUID and is not delivered
//     or expired. A discovered but unrequested delivery is open with no
//     next_attempt_at and both request counts zero.
//   - cursor (cursorKey): at and indexed (cursorRecord), the start of the last complete running
//     sweep, which always writes indexed true (writeCursor).
//   - index (indexKey): the back-fill marker, whose one member at (indexMarker) is the start of the
//     sweep whose back-fill gave every open record an index entry (backfillIndex). The marker is
//     fresh while at is no further behind than Lookback (indexFresh); a running sweep back-fills,
//     reading every record, when it is not, or when the cursor lacks indexed.
//   - pending.<YYYYMMDD>.<HH>.<MM>.<GUID> (pendingKey, pendingLayout): one entry per open
//     record, keyed by the UTC minute that delivery next needs a sweep, with an empty value.
//   - listing: the head's start time (at) and up to two unfinished stretches (owed), newest
//     first, each with a page link (next) and the oldest time to read (bound). The head's start
//     time can be newer than cursor.at, since discovery can finish before the request queue
//     drains. New unfinished pages join only the newer stretch; the older one keeps its link
//     and bound except as the sweep reads it. The optional older_first field gives the oldest
//     stretch the first read on the next sweep. An older build ignores that field and can
//     write progress without it; the next reader starts with the head in that case.
//   - since: separate progress for sweeps given their own time window. They read that window
//     first and delete the progress when no pages remain owed.
//
// The rules the bytes do not carry:
//
//   - The claim. Before a request, decide writes the record with in_flight true, claimed_at
//     and the attempt the request names. The claim stands for three GitHub request timeouts,
//     one minute. A live claim holds the record's revision so the claimant can record the
//     answer: another sweep leaves the record alone and only writes an entry for the claim's
//     end if the record names none (indexClaimEnd). Once the claim is void, decide clears
//     in_flight and claimed_at and decides from the rest of the record. GitHub's answer is
//     written over the claim's revision and ends it (recordOutcome, expire). A rate limit
//     restores the record from before the claim over the same revision, keeping the claim's
//     index entry to bring it back (undoClaim). The sweep discovers failures before it claims
//     them, so even a first claim restores an open record with no request counted. An older
//     build's undone first claim can instead leave a zero delivery: it is not open, its entry
//     is stray, and only another listing of its failed attempt can bring it back.
//   - Compare-and-set. Every record write and the cursor's write is a compare-and-set over the
//     revision the sweeper read (writeState): it creates the key when that revision is zero and
//     otherwise updates the key only at that revision. A record write that loses the race is
//     written false with no error, since another sweeper decided the delivery first (putRecord); a
//     cursor write that loses it is dropped (writeCursor). The index entries, the marker and the
//     listing progress are not compare-and-set writes: entries are written with Put (putPending)
//     and deleted with Delete (dropPending), the marker is written with Put (backfillIndex), and
//     the progress with Put and Delete (saveProgress), so two sweepers writing one key have nothing
//     to settle; a progress that loses a race makes a later sweep read again what one of them read.
//   - The pending index follows each open record. Its entry is the minute of the claim's
//     end while in_flight, otherwise the minute of next_attempt_at, but never a minute
//     before the write. A closed record needs no entry. Write a replacement entry before
//     the compare-and-set that names it, and delete the old entry afterwards (writeRecord).
//     Otherwise a failed write or a process exit could leave an open record with no entry.
//     A stray is an entry whose record is gone, is not open, or names a different entry.
//     Delete it only once its key is older than strayMargin, so a concurrent writer has
//     time to name a new entry. An open record that names no entry can adopt the one the
//     sweep finds it by (openDue) and take an entry of its own when next written.
//   - GitHub's OK beats both expiry and backoff: after checking for a closed record or a
//     live claim, decide closes a delivery on its OK attempt even if the next request is
//     not due. Otherwise expiry beats the next due time, since a delivery past retention
//     costs no request. A request's outcome counts an attempt or a refusal and records
//     last_attempt_at and next_attempt_at. A 404 expires the delivery; a rate limit undoes
//     the claim without counting a request. A dry run writes none of these.
//   - Keep a page owed if a live claim or a write failure prevents recording an OK redelivery.
//     No later index read can reconstruct the OK.
package redeliver
