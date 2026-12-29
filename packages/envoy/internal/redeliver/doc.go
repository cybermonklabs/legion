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
// A delivery is asked for again, on a doubling backoff, until GitHub records an OK attempt for it
// or 72 hours have passed since the first failed attempt the sweep saw: GitHub keeps a delivery 72
// hours, and a 404 to the request says it no longer has it. A newest failed attempt the listener
// answered 400 or 422 is asked for on a slower schedule. A 422 is a refusal for a state or a
// setting that can change, such as a CI record past its bound or an envelope past what NATS takes.
// A 400 is this listener's refusal of a delivery it received whole (a CI lane delivery whose
// X-GitHub-Delivery is no GUID or whose body holds no object of its event, a delivery without the
// headers GitHub sends, a complete body that is no JSON or an envelope that fails validation),
// which each redelivery meets again; but a listener of an older build, or a proxy in front of it,
// answers 400 to a body it did not receive whole too, which a redelivery gets through, and GitHub
// logs nothing that tells the two apart, so no 400 closes a delivery. This build answers a body it
// did not receive whole, its connection ended or reset, its body shorter than its Content-Length or
// its read past the deadline, 408 (bodybudget.BodyCutShort), and the sweep asks for that on the
// doubling backoff below. For a 400 or a 422 the sweep asks no sooner than refusedRetryAfter, an
// hour, after that attempt, waits refusedBackoff after each request, an hour doubling to 24 hours,
// and sends at most refusedRequests, two, such requests a sweep, 400 and 422 together; each over
// that number waits an hour more, with next_attempt_at written so the index brings it back. So the
// refusals cost at most two calls a sweep, 68 an hour at the shortest wait between sweeps (Run),
// inside the hook's hourly call allowance below. A pull request or workflow run whose next
// request's deadline before GitHub drops it (retryDeadline) comes before the end of refusedBackoff
// is asked for by that deadline instead, but still no sooner than refusedRetryAfter after its newest
// 400 or 422 attempt. Every other status code, another 4xx included, is asked for on the doubling
// backoff below.
//
// The sweep lists the failed attempts alone (GitHub's status=failure, status codes 400 to 599): at
// 700 to 4,500 deliveries a minute nearly every attempt is OK, and a listing of every status read
// all of them to find 0 or 1 failure. GitHub judges a GUID with an OK attempt delivered, whatever
// its failures, and the OK attempt a GUID with a failure can have is a redelivery's answer. So each
// request GitHub accepted, or whose answer was lost, marks its record awaiting that answer
// (record.Awaiting; a request GitHub refused with a status sent nothing), the record is due
// Sweeper.EventWait after the request, at once for a sweeper with no EventWait, and for a pull
// request or workflow run no later than its next request's deadline (retryDeadline), and the
// first sweep then reads GitHub's OK attempts (status=success) logged since the last read began, less
// listingLookback (answersProgress.Top), and closes the record on its OK answer; a
// failed answer is in the listing of failed attempts. A read settles that no OK answer came only
// for a request whose claim is listingLookback or more older than the moment the read began
// (answerWindow.covers): an answer to a later one, another sweeper's request claimed as this sweep
// reads, may not be in GitHub's log yet, so the sweep holds that delivery for the sweep after. A
// read that finds no answer while the next request is not due marks the record unanswered
// (record.Unanswered) and moves its index entry to the next request's time, and no sweep reads for
// it until then. Once that request is due, a sweep reads back to the request itself, less
// listingLookback, before it asks again (answerWindow.reachedBack): GitHub can list an OK answer
// late, below newer attempts, where the read after the request did not reach it. The read-back
// starts at GitHub's newest page as the first sweep at or after that time finds it, so no page a
// read passed before the request fell due counts toward it; a request that falls due while another
// read-back is unfinished waits for that one to end and is read back by the next. A record is not
// asked for again while its read-back is unfinished: what a cap or a limit leaves of the OK
// attempts is kept (answersProgress, with the read-back's start and bound), and each sweep reads
// every stretch still owed, then its newest OK attempts down to the last read's start less
// listingLookback: the owed stretches end, so a small cap cannot spend every sweep on the newest.
// With no request awaiting a read, a sweep reads no OK attempt and deletes that progress.
// GitHub documents no status code for an attempt that got no HTTP answer (a timeout, a refused or
// reset connection), which neither listing returns, so the sweep never redelivers one: in the
// seven days before 2026-12-21T03:33Z, Dispatch's sweep, listing every status, redelivered 4,619
// failed attempts, every one with a status code of 500, 502, 503 or 504. An OK redelivery a person
// asked GitHub for, of a failure no sweep has decided yet, is not seen either: the sweep asks for
// that delivery too, which delivers it twice.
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
// delivery and the bucket write room many times over. A record still open then is one whose event
// settled nothing: the redelivery failed, and its failed attempt is in the listing of failures;
// the listener that took it could not write the bucket; or a listener that does not sweep took it.
// The read of GitHub's OK attempts decides that record as it always has. A redelivery the listener
// settles costs no read of OK attempts at all.
//
// What the reads of OK attempts cost is a page for each 100 OK attempts GitHub logged in the time
// they read. The read after a request reads the time since the last read began, less
// listingLookback: at 700 to 4,500 deliveries a minute, 18 to 113 pages in a sweep two minutes
// after the last, and 27 to 173 after a sweep that spent its pace on a long read. For the listener,
// whose sweep reads only for a request its event did not settle within EventWait, that first read
// reaches back to the request less listingLookback, four and a half minutes: 32 to 203 pages. A
// request whose answer no listing returns is read for once more, when its next request is due, at
// most nine tenths of the longest backoff, 54 minutes, after it: the read-back is then 382 to 2,453
// pages,
// and with the OK attempts GitHub logs while the page cap (defaultListingPages, 600 a sweep, its
// head among them) spreads it over sweeps paced Sweeper.ListingPace apart, 392 to 3,484 pages over
// 1 to 6 sweeps. From such a request to its next, the sweeps send about 420 listing requests for
// the OK attempts at 700 deliveries a minute and 3,660 at 4,500, where reads that went back to the
// request at every sweep sent about 4,300 and 7,500; one such request at a time costs about 490
// listing requests an hour at 700 and 2,930 at 4,500, the page of failed attempts every sweep reads
// among them. Several awaiting at once cost each its own read-back while those do not overlap, and
// one that falls due while another is unfinished waits for it and is read back by the next, with
// every other request due by then: with their next requests spread evenly over the hour, 2 cost
// about 940 an hour at 700 deliveries a minute and 5,790 at 4,500, 3 about 1,380 and 8,540, 10
// about 4,550 and 8,510, and 30 about 7,240 and 8,470. The cap and the pace hold one sweeper to
// about 9,000 listing requests an hour however many await, and the lease (lease.go) holds the hook
// to one sweeper however many listeners sweep it, where each listener with the sweep on spent those
// requests again. With every redelivery settled by its event, the one sweeper reads no OK attempt:
// it sends one page of failed attempts a sweep, about 30 listing requests an hour, and one request
// for each redelivery. At 4,500 deliveries a minute what more awaiting reads cost is time instead,
// since a read-back of 6 sweeps paced to the cap takes about 22 minutes: from 3 awaiting at once,
// one can be asked for again up to about 45 minutes after its
// next request's time, against 22 with one alone, and 3 to 6 minutes at 700 to 1,680 a minute.
//
// GitHub rate-limits the App: redelivery requests are paced (Sweeper.Pace), and a rate-limited
// answer to any request stops the sweep, which then sends GitHub nothing until the time GitHub
// gave, at least a minute doubled for every limit met with no hour of quiet before it, up to 64
// minutes. That hold is kept in the sweep's bucket (hold.go), so every sweep of the hook obeys it,
// whichever process runs it, by its own clock; a sweep that finishes clear of it clears it, and a
// sweep that reaches the floor of the App's budget its answers name (30% of the limit,
// appBudgetFloorPercent) holds every sweep until GitHub resets that budget. A build of Dispatch
// that ran the sweep itself held it by
// Dispatch's GitHub rate limits in Postgres instead, so Dispatch carries the hold between the two
// (Hold and CarryHold; cmd/dispatch's holdCarry): a limit that build met holds this
// sweep, and this sweep's hold holds a Dispatch rolled back to that build. A carry never shortens
// the hold, and takes the strikes of whichever strike is later (hold.carried).
//
// The hook's sweeps send GitHub at most Sweeper.HourlyCalls requests in any 60 minutes, 450 by
// default (defaultHourlyCalls), listing pages and redelivery requests together (calls.go). Without
// it one sweeper could send up to 9,600 in one hour of passes that only list (16 passes of 600
// pages, defaultListingPages, paced 200 ms apart by the listener, each 108 to 120 seconds after the
// one before, Run), or 6,300 in an hour of passes that also send their 300 requests (7 passes of
// 900). The allowance is kept in the bucket (calls): the calls the hook's sweeps took in each
// minute of the bucket's clock, which count until the minute after that minute ends, and an hour
// and callsSlack, 10 seconds, more. A sweep reads the bucket's clock before each take of calls: it
// writes the allowance back as it is, reads the stamp the stream's leader put on that write, and
// moves that stamp on by the time its own clock measures since, by its monotonic reading, so a
// sweeper whose clock runs ahead or behind, or steps, charges and frees calls by the same minutes as
// every other; a read that takes longer than callsRead, 5 seconds, leaves the sweep sending
// nothing. The bucket's clock is its stream leader's, and a forward step of it, as when a replica
// whose clock runs ahead becomes the leader, frees early only calls charged before the step: a call
// charged to minute M counts until M and callsLive by the bucket's clock, which a step of S brings S
// sooner in real time, and it went out no later than a minute, callSend and callsRead, 95 seconds,
// after M. So any 60 real minutes from a hold at most the allowance and the calls charged by the
// clock before the step, those of a take written after the step from a reading before it among them,
// to the minutes M with a-95s < M <= a+S-130s, 130 seconds being what callsLive counts past the hour:
// at most ceil(S/60) minutes, and none for a step of 35 seconds or less. The calls charged by the
// stepped clock count in full. A backward step frees nothing early. A sweep takes
// callsGrant, 25, calls at a time, by compare-and-set, before it sends the first of them, and hands
// back the ones it did not send as it ends. The GitHub client asks the
// sweep's permit before each request it puts on the wire: a redirect, a retry, and a send net/http
// makes again on a new connection too (githubapp.WithRESTRequestPermit). Each permit spends a call
// charged to the minute the sweep's reading of the bucket's clock is in, the calls the sweep holds
// moving to the new minute as one turns, and a request whose permit the allowance refuses is not
// sent. Each GitHub call's deadline is set callSend, 30 seconds, after it begins and before it asks
// for its permit, and a permit granted later sends nothing: so a call goes out before the minute
// after its own ends, and counts at least an hour after it went. So the allowance holds across the
// hook's sweepers: the next holder of the lease reads the window the last one wrote, and the calls a
// holder took and did not hand back, at most 75 when it died, count until their minute frees them.
// Each kind of call takes its calls from its own pool, and the allowance counts the pages of failed
// and of OK attempts apart from the requests (callMinute). The listing of failed attempts, the
// read-back of OK attempts and the redelivery requests each keep a floor of a tenth of the
// allowance, 45 of 450 (Sweeper.callFloor), of every hour, and a reserve of a fifth more, 90
// (callReserve), is kept from all three: an ordinary call of one kind may take a call while the
// window, after it, still has room for the reserve and for what the other two have yet to spend of
// their floors (Sweeper.callRoom). So whatever the others send, each kind can take its floor while
// last calls have not taken it, and each kind takes at most 270 calls of 450 of its own, and the
// three together at most 360. A due delivery GitHub keeps no longer than expiringWithin more, the 62 minutes and 10
// seconds the calls charged now may count and the 2-minute pause before the next sweep, is near its
// expiry: it is asked for before the others, oldest expiry first, and its calls, the pages of OK
// attempts read back for it and its request, are last calls, which may take any call the window has
// room for, the floors and the reserve with the rest. So no delivery the sweeps listed expires
// unrequested because of a floor or the reserve while the hour has room: a delivery near its expiry
// expires unrequested only when its read-back needs more calls than the hour has room for, or when
// more deliveries near their expiry are due together than the hour has room for, the oldest asked
// for first. A failed attempt the listing has not reached is not asked for: the listing keeps 45
// pages, 4,500 failed attempts, of every hour the last calls leave room for; last calls can take all
// 450. A read-back for a delivery near its expiry does not stop at half the sweep's page cap while
// the listing owes older pages, as the head of the listing and other read-backs do. The slow schedule of a delivery the listener refused
// 400 or 422 ends expiringWithin before its expiry (refusedUntil), and the delivery is due on the
// ordinary schedule after that. A sweep that takes calls of one kind hands back, in the same write,
// the calls it holds of the others and did not send. A listing, a read-back or the ordinary
// requests stopped at their share log an INFO line with floor=, kind_spent=, reserve=, allowance=,
// spent= and frees_at=; the sweep reports the first such stop, allowance_stop=listing,
// allowance_stop=read_back or allowance_stop=requests, and is not complete; a listing keeps its
// progress and a read-back its stretch owed, and the sweep goes on with the other kinds. A sweep that finds the
// allowance spent sends GitHub nothing more, logs a WARN line with allowance=, spent= and frees_at=,
// reports allowance_stop=spent, counts allowance_spent on the sweeps metric and is not complete: a
// listing it cut short keeps its progress, a read of OK attempts keeps its stretch owed, a due
// delivery stays in the index, held and unclaimed, and the cursor does not move. A sweep whose
// bucket refuses the allowance's read or write, or that cannot read the bucket's clock, or whose
// permit came later than its call's deadline, sends GitHub nothing more either: it logs a WARN line
// with the error, reports allowance_stop=unread and counts allowance_unread, so the metric tells a
// failing bucket from a spent allowance. A sweep takes calls only when it is about to send one, so a
// sweep held by a rate limit, the gate or another sweeper's lease writes no allowance, and a
// delivery that only waits, closes or expires is decided whatever the allowance has left. A quiet
// hour costs about 30 listing pages and the hour's redelivery requests; a read-back of thousands of
// pages of OK attempts is spread over the hours it takes at up to 270 an hour, or more for a delivery
// near its expiry.
//
// The running sweep lists GitHub's failed attempts back to the newest one the last sweep that ran
// whole judged, by GitHub's own id and delivered_at (the cursor's judged), less listingLookback,
// 30 seconds, and by time never further back than the cursor, the start of that sweep, less
// cursorOverlap; an attempt GitHub lists above the judged one is listed whatever its time. So each
// failed attempt is listed by the first sweep after GitHub logs it, and again only while it lies
// inside that window. An attempt GitHub logged below a newer one is still listed while it lies
// inside the window, unless an attempt GitHub lists above it already lies past the listing's end. A
// cursor that names no judged attempt sends the listing back to the cursor less cursorOverlap by
// time alone; a first sweep, with no cursor, lists the 72 hours GitHub keeps. After a listing an
// earlier sweep left unfinished, the newest attempts are listed back to that sweep's start less
// cursorOverlap, and at no attempt GitHub lists above the newest one that sweep judged (the listing
// progress's judged). What a sweep's listing costs follows the failures since the sweep before, and
// the OK attempts since the last read for an answer and, for a request whose next one is due,
// since that request, one request for each page of up to 100 attempts, and not the webhook's
// traffic: nearly always one page. The sweep keeps one page of attempts and a bounded queue of
// deliveries, not the pages it listed. It gives each newly discovered failure an index entry
// before it advances past the page that named it. A sweep that dies or spends its request budget
// leaves those failures due in the index. An OK answer for an open record closes it.
//
// A page whose next link the same stretch has followed already fails the listing
// (errRepeatedLink), which would otherwise read the same pages again up to the cap. A cursor or a
// listing progress the bucket refuses to write, as while NATS reconnects, is kept by the Sweeper
// (keptState): its next sweep lists from it and writes it again, so a refused write makes no sweep
// list again what one listed, unless the bucket by then holds a later progress or a later cursor.
// A kept cursor is merged with the cursor the bucket holds before it is used and written, each
// member the later of the two (cursorRecord.merged): the later at and widened_until, the judged
// attempt with the greater id, and indexed and measured when either holds them. So a widening
// another sweeper wrote meanwhile, as a sweep cut short writes without moving at, stands.
//
// The sweep reads at most defaultListingPages pages, paced Sweeper.ListingPace apart. While it
// owes an older stretch, new failures and OK answers normally use at most half those pages.
// If a discovery cap or a failed head prevents it from reaching the oldest stretch, the next
// sweep starts there. The sweep saves unfinished pages apart from its read-back of OK answers.
// It reserves room in the App's budget for due requests, and a failed listing page does not
// prevent requests it can safely make from discoveries or the index. Before requesting, it sorts
// live pull requests and workflow runs by the time of their first failure, oldest first. For other
// events it handles new failures, then due retries, then queued backlog. Expiries need no request.
//
// A sweep whose cursor names a judged attempt measures how late GitHub logs failed attempts
// (lateness.go), with no request more than it sends anyway: every attempt down to the end of its
// listing lay in the listing of a complete sweep, which decided each failed one and wrote it to the
// delivery's record (record.Seen), so a failed attempt at or below the judged one that no sweep
// decided its delivery from was logged after the listing that covered its time. The summary line
// counts those in late_caught=, and puts in max_lateness= the most look-back any of them needed:
// the judged attempt's time less the oldest time the listing returned at or below it, down to that
// attempt, since the listing ends at the first attempt past its end and an attempt listed below
// that one is missed whatever its own time. A sweep that finds one needing more than widenAt, half
// the look-back, widens the look-back for widenFor, a day: every sweep until then lists its newest
// attempts back to its cursor less cursorOverlap (widened=true), and a late attempt it finds past
// where the look-back would have ended its listing is one the look-back missed, which it decides as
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
// marker, the listing progress the rate-limited sweep left, the start of the last read of OK
// attempts, the hold that sweep's rate limit struck, and the hook's hourly call allowance the
// sweeps took from. The test checks that the bucket holds every entry a record names. A change of
// a member's name, type or default, or of a key or the key layout, fails the test until the same
// change rewrites the golden (-args -update).
//
// The App hook's state is eleven kinds of key, all under the bucket's 72-hour TTL (retention in
// sweep.go, which OpenState gives the bucket), so a key nothing writes again expires 72 hours after
// its last write. A named hook (Sweeper.Hook) keeps the same keys, each behind its hook and a dot
// (Sweeper.key):
//
//   - guid.<GUID> (recordPrefix): the delivery's record (record in state.go). attempts, refusals
//     and delivery (the newest failed attempt of it a sweep decided while the record was open, or
//     named in the latest claim or request, a githubapp.Delivery) are always there;
//     last_attempt_at, next_attempt_at, first_delivered_at and claimed_at are left out when zero,
//     seen (the id of the newest failed attempt a sweep decided the delivery from) when zero, as
//     an older build writes it, awaiting (the time of the request whose answer no sweep has read)
//     and unanswered (the start of the read that found no answer to that request before the next
//     one was due) when zero, and delivered, expired, expired_reason, in_flight and pending when
//     false or empty; settled_by, "event" on a record the listener closed as it accepted the
//     redelivery (Settle), is left out of every other record. A record is open while it is neither
//     delivered nor expired and its delivery names a GUID (record.open), so a record with the zero
//     delivery is not open, whatever else it holds.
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
//     for a sweeper with none, and for a pull request or workflow run no later than its next
//     request's deadline (retryDeadline), until a read marks it unanswered, and then at the minute
//     its next request is due (attention).
//   - listing (progressKey): a running sweep's unfinished listing (listingProgress): at, the start
//     of the sweep that last read the newest attempts; judged, left out when zero, the id of the
//     newest attempt that sweep judged; and owed, newest first, at most four stretches (maxOwed),
//     each a page link (next), the time it ends at (bound) and, left out when zero, the id of the
//     judged attempt no newer than which it ends (judged), the judged attempt of the head the
//     stretch is the rest of (stretch). The optional older_first is true if the next sweep should
//     start at the oldest owed page. Each stretch is read from its own page, the oldest first;
//     a sweep that ends its listing whole deletes the progress when it writes the cursor.
//   - hold (holdKey): the sweep's rate-limit hold (hold): until, the time before which no sweep
//     sends GitHub a request; strikes, the limits met in the current run of them; and struck_at,
//     the last of those. A sweep that finishes clear of it deletes it.
//   - answers (answersKey): how far the reads of the OK attempts for answers have got
//     (answersProgress): top, the start of the last read of them, which the next read goes back
//     to less listingLookback; and, when a cap, a rate limit or a failure cut that read short,
//     owed, in the order the sweeps read them, each unread stretch's next (the link of its first
//     unread page, empty for the newest page) and bound (the time it ends at), with back and low,
//     the start and the bound of the read-back the cut left unfinished, when it was one. A sweep
//     with no request to read for deletes it; one that reads every stretch keeps top alone.
//   - since: the progress older builds kept for the operator's sweeps given a window of their own,
//     which a bucket may still hold until its TTL; no sweep reads or writes it.
//   - gate (gateKey): the gate (GateState) that Dispatch, not a sweep, writes while it holds the earlier Dispatch sweep's lease (cmd/dispatch, redelivery_gate.go): until, zero once closed, and holder; a sweep with Sweeper.Gate sends GitHub a request only while until is more than gateSendBound ahead.
//   - lease (leaseKey): the hook's lease among its sweepers (lease): holder, the Sweeper.Holder of
//     the sweeper that holds it, and until, when it lapses on that sweeper's clock, which a holder
//     that stops sets to its own now (releaseLease). Only a sweeper with a Holder reads or writes
//     it, by compare-and-set over the revision it read from the stream's leader.
//   - calls (callsKey): the hook's hourly call allowance (callWindow): minutes, oldest first, each
//     a UTC minute of the bucket's clock (at), the calls the sweeps took in it and did not hand
//     back (calls), and of those the pages of failed attempts (listing) and of OK attempts
//     (read_back), each left out when none. A minute is dropped once its calls stop counting,
//     callsLive after it begins: a minute, an hour and callsSlack after it ends; or when it holds
//     none. A sweep about to send its first request writes it back as it is, to read the bucket's
//     clock from the stamp of that write (readBucketClock), and writes it again for each callsGrant
//     calls it takes, as a minute turns, and as it ends, each by compare-and-set over the revision
//     it read (updateState); a sweep that sends nothing leaves it as it is.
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
//     first (putRecord); a cursor write that loses it is dropped, and one the bucket refuses some
//     other way is kept for the next sweep (putCursor), and a hold write that loses it reads the
//     hold again and keeps the later until (updateHold), as the call allowance's write reads the
//     allowance again (takeCalls, handBackCalls). The index entries, the marker, the listing
//     progress and the answers progress are not compare-and-set writes: entries are written with
//     Put (putPending) and deleted with Delete (dropPending), the marker is written with Put
//     (backfillIndex), and the progress with Put and Delete (saveProgress, saveAnswers), so two
//     sweepers writing one key have nothing to settle; a progress that loses a race makes a later
//     sweep read again what one of them read.
//   - The pending index follows each open record. pendingFor is the entry a record must have once
//     it is written at now: none once it is delivered or expired, and otherwise the minute of the
//     claim's end while it is in_flight, else of its awaiting plus Sweeper.EventWait, capped for a
//     pull request or workflow run at retryDeadline, while that is set and no read has marked it
//     unanswered, else of its next_attempt_at (attention), but never a
//     minute before now. writeRecord, which every record write but undoClaim's goes through, writes
//     that entry first (putPending), then the record with pending naming it (putRecord), then
//     deletes the entry the record named before (dropPending). undoClaim keeps the claim's entry.
//     An entry whose record is gone or not open, or whose record names another entry, is a stray.
//     The sweep deletes it once its key is more than strayMargin behind now (Sweeper.openDue);
//     an open record that names no entry adopts the entry that reads it.
//   - The steps of Sweeper.decide. For each delivery, in this order: a closed record is closed and
//     left as it is; a record under a live claim is claimed-elsewhere; a void claim is cleared and
//     awaits the answer to the request its sweeper may have sent; the newest failed attempt the
//     delivery is decided from becomes the record's seen when newer; a delivery GitHub logged OK is
//     written delivered when it has a record; one whose first failed attempt (first_delivered_at,
//     or the oldest listed, firstDeliveredAt) is 72 hours (retention) old or older is written
//     expired (expire); a record awaiting an answer (awaitingSince) stops awaiting when the newest
//     failed attempt is newer than the attempt its last request named; one marked unanswered whose
//     next request is still ahead is waiting, read for no more; otherwise it is held, deciding
//     nothing, until a read begun listingLookback or more after the request's claim
//     (answerWindow.covers) has read the OK attempts since the last read, and, once its next
//     request is due, back to the request less listingLookback (answerWindow.reachedBack); after
//     such a read with no answer it is marked unanswered from the request itself, written again so
//     that its index entry moves to its next request's time, while that request is not due, and
//     stops awaiting when it is; a record whose delivery names an older failed attempt than the
//     newest is written to name the newest, so a sweep that takes it from the index alone decides
//     it from that attempt, one the listener refused 400 or 422 after an attempt that failed
//     another way among them, which it asks for on the refusal's schedule; a record that
//     names no entry is written again so that it has one; a record whose next_attempt_at is still
//     ahead is waiting, and written again only when its seen, awaiting, unanswered or delivery
//     moved; a delivery whose request is due while the hook's hourly allowance leaves no call
//     (sweepRun.mayRequest), or whose request the allowance's permit refused, is held, unclaimed,
//     for a later sweep; otherwise the claim is written, the
//     request made, and GitHub's answer written over the claim (recordOutcome): attempts or
//     refusals counted, last_attempt_at set, awaiting set unless GitHub refused the request with a
//     status, next_attempt_at nine tenths of the backoff after the claim, or sooner for a pull
//     request or workflow run within one backoff of its last sweep interval before expiry. A 404
//     expires the delivery (expire); a rate limit undoes the claim (undoClaim).
package redeliver
