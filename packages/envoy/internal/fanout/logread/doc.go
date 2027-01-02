// Package logread reads the message log in order from a chosen number, without a gap. Open reads
// through a private consumer that it makes and deletes. OpenDurable reads through a provisioned
// durable: it sets the durable back to the start number and pulls, and it never creates, changes,
// inspects or deletes one. Everything after the opening is the same code.
//
// CheckSettings is separate from the opening, so a slice can report a wrong setting and wait without
// changing the stream. A Hole ends the reader, and its caller decides what the missing range means
// before it opens another. The reader knows nothing of claims: the caller asks whether its claim stands
// before it opens a durable again after ErrSetBack, since opening ends the other reading in turn.
//
// All reads that decide something go to the log's leader. The stream's state counts only in an answer of
// its leader: a member that is still starting can answer with an empty log. Info names the lead with it,
// the server and since when it leads, and the leader's clock.
//
// # Order
//
// Continuity counts from the start number. A number that a delivery passes over is read at the leader
// first, and only a number that the leader does not hold is a Hole. A start above the number that the log
// stores next is refused on a durable. A start below the log's first number gives a Hole from Next.
//
// One request asks for at most 1,000 messages and 4 MiB, and one reader has one request open. Eight
// readers share one connection, so their open requests stay below its server-side limit. A message with a
// reply address is a stored one, whatever its headers say. The reader takes messages from the inbox
// itself, since the client library reads an empty stored message with a Status header as the server's
// word.
//
// A lane header is read at the leader before its message is returned, since a delivered header map omits
// bytes after an empty line. A failed read leaves the message pending, and the next call reads it again
// before any later message. A lane message that the leader no longer has by then is a Hole of that one
// number. Where the leader has another subject, time or body under the number, the reading starts again
// there: the log was put back between the two reads.
//
// Delivered headers and bodies stay in the client's buffers, and the stored time comes from the server's
// own data. Each message says under which name it first came and whether it is a role's copy, as
// internal/bus reads both from its headers. The first name is empty where nobody can tell it.
//
// # Errors that the reader waits out
//
// An answer that names another stream, message number or consumer than the one asked for, or another
// start for a durable, counts as no answer. No request waits longer than the client's own limit, whatever
// deadline the caller of Next has. Next ends with its caller, with Close, and with the few errors that no
// further request mends: a log that is gone, a missing right, a closed connection, a Hole and ErrSetBack.
// After every other error it reads on at the next number that it has not returned, after a pause that
// grows from 10 to 250 ms.
//
// A server answers no request that the reader has no right to send, or whose answer it has no right to
// hear: only the connection's last error tells this from a missing answer. A new private consumer
// replaces one that a request lost. The old one's deletion is sent and not waited for, since a consumer
// whose server is gone answers none and an unused one ends by itself. WithNotes hears of each wait, each
// request that ended at its limit, each new start and each error that the reader does not know. The
// reader does not check the log's identity again after the opening.
//
// # A durable that two readings share
//
// The server numbers a durable's deliveries from 1 again after each reset, and its deliveries do not say
// which reset they belong to. Requests that were open before the reset stay open and take deliveries
// after it. Each request has an inbox of its own, so an earlier request of the same reader is never read
// again.
//
//   - A delivery number that does not rise, or a log number below the next one, means that another
//     reading set the durable back. The reader counts the delivery, applies nothing and ends with
//     ErrSetBack.
//   - A log number above the next one is a jump. Up to one request's worth of numbers is read at the
//     leader; a longer jump sets the durable back once, and is read at the leader only where the same
//     jump comes again.
//   - The server's heartbeat on an open request names the durable's place. A place that went past the
//     next number without a delivery is a jump too.
//   - After a lost heartbeat, a leader change or a server's shutdown, the reader sets the durable back to
//     the next number itself.
//   - Only the durable's leader hears a reset, so a durable that is missing or has no leader gives no
//     answer. Next sends another reset after each one that got no answer.
//   - Two readings that start at the same number cannot be told apart while the earlier one has received
//     nothing. Both then read in order and share the deliveries, and what each misses it reads at the
//     leader.
package logread
