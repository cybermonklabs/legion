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
// A pull for deliveries asks for at most 1,000 messages and 4 MiB, and one reader has one such pull
// open. Eight readers share one connection, so their open pulls stay below its server-side limit. A
// message with a reply address is a stored one, whatever its headers say. The reader takes messages from
// the inbox itself, since the client library reads an empty stored message with a Status header as the
// server's word.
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
// start for a durable, counts as no answer. No send of a request waits longer than the client's own
// limit, whatever deadline the caller of Next has; a pull ends at its own expiry or where its heartbeat
// goes missing. With WithDial, a request that gets no answer at all goes out once more, within that
// limit again, and the two sends stay within the caller's deadline where it has one; a reset whose
// answer names another durable or start does not go out again on a connection of its own. Next ends with
// its caller, with Close, and with the few errors that no further request mends: a log that is gone, a
// missing right, a closed connection, a Hole and ErrSetBack. After every other error it reads on at the
// next number that it has not returned, after a pause that grows from 10 to 250 ms.
//
// A new private consumer replaces one that a request lost. The old one's deletion is sent and not waited
// for, since a consumer whose server is gone answers none and an unused one ends by itself. Each create
// of a private consumer asks for the name of the one before it until the reader holds a consumer of that
// name, by a create that succeeds or a read of its state, so a create whose answer was lost and that
// made the consumer all the same gets that consumer when it goes out again. A refusal of a create, or a
// JetStream error in answer to it, says nothing about an earlier send of it, so the name stays. Where
// Open fails after such a create, it sends the delete of the consumer of that name and waits for its
// answer only while its context lasts; Close deletes that consumer where it comes after one. Where only
// a create's repeat on a connection of its own was answered, the reader takes the consumer by a read of
// its state, not by another create; where that read fails, the next create asks for the same name again.
// WithNotes hears of each wait, each request that ended at its limit, each new start and each error that
// the reader does not know. The reader does not check the log's identity again after the opening.
//
// A server answers no request that the reader has no right to send, or whose answer it has no right to
// hear. The reader's connection, which other senders share, keeps one last error, and the server's
// refusal names a subject alone, so the reader takes no refusal from that connection. With WithDial,
// each request that goes unanswered there goes out again as the one publish of a connection of its own,
// and its reply is read as one on the reader's connection would be: its answer, a JetStream error among
// them, is the request's answer, and a refusal there, of the request or of its reply subscription, is
// the request's own and ends the reading. A pull whose heartbeat goes missing, as one does whose publish
// or reply subscription the server refused, gets a probe on such a connection: a pull of the reader's
// consumer under a reply subject of the form that the pull's own subscribes, with a heartbeat and no
// expiry, which the server answers with a bad-request status before it delivers anything, whatever the
// consumer's settings. A refusal of the probe's publish or of its reply subscription ends the reading;
// that status does not. It asks for one message more than a private consumer's limit too. The reader
// leaves the pull all the same, and makes another private consumer or sets the durable back at its next
// number. Where the connection of its own answers nothing too, the request counts as unanswered. Without
// WithDial, a refusal ends the reading only where the client returns it as the answer to the reader's
// own request.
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
