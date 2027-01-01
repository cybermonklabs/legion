// Package logread reads one contiguous log suffix through a private ephemeral consumer.
// Pull demand bounds buffered and in-flight messages together to the configured window,
// with at most 1,000 messages and 4 MiB in one request. Eight slice readers share one
// connection, so their combined requests must stay below its server-side pending limit.
// The stream settings check is separate from Open so a slice can report a wrong setting
// and wait without changing the stream. A Hole stops that reader until its caller opens
// another one after deciding how to handle the missing range.
// A consumer can skip retained messages, so a delivery above the next expected number
// first triggers exact leader reads of those numbers; only leader-confirmed misses
// constitute a Hole.
//
// No send of a request waits longer than the client's own limit, whatever deadline Next's
// caller has. With WithDial, a request that goes unanswered goes out once more, within that
// limit again, and the two sends stay within the caller's deadline where it has one. Next ends
// with its caller, with Close, and with the few errors that no further request mends: the
// stream is gone, a right is missing, the connection is closed, or the log's own content ends
// the reading, by a Hole or a stored header that nobody can read. After every other error it
// reads on at the next unreturned message, after a pause that grows from 10 to 250 ms, and an
// error that it does not know gives a note. The reader does not check the log's identity again
// after Open.
//
// A lane header is read at the leader before its message is returned, since a delivered header
// map omits bytes after an empty line. A lane message that the leader no longer has by then is
// a Hole of that one number. Where the leader has another subject, time or body under the
// number, the reading starts again there: the log was put back between the two reads. An answer
// that names another number or stream than the one asked for counts as no answer.
//
// A new consumer replaces one that a pull lost; the old one's deletion is sent and not waited for,
// since a consumer whose server is gone answers none and an unused one ends by itself. Each create
// of a consumer asks for the name of the one before it until the reader holds a consumer of that
// name, by a create that succeeds or a read of its state, so a create whose answer was lost and
// that made the consumer all the same gets that consumer when it goes out again. A refusal of a
// create, or a JetStream error in answer to it, says nothing about an earlier send of it, so the
// name stays. Where Open fails after such a create, it sends the delete of the consumer of that
// name and waits for its answer only while its context lasts; Close deletes that consumer where it
// comes after one. Where only a create's repeat on a connection of its own was answered, the reader
// takes the consumer by a read of its state, not by another create; where that read fails, the next
// create asks for the same name again.
//
// A server answers no request that the reader has no right to send, or whose answer it has no
// right to hear. The reader's connection, which other senders share, keeps one last error, and
// the server's refusal names a subject alone, so the reader takes no refusal from that connection.
// With WithDial, each request that goes unanswered there goes out again as the one publish of a
// connection of its own, and its reply is read as one on the reader's connection would be: its
// answer, a JetStream error among them, is the request's answer, and a refusal there, of the
// request or of its reply subscription, is the request's own and ends the reading. A pull whose
// heartbeat goes missing, as one does whose publish or reply subscription the server refused,
// gets a probe on such a connection: a pull of the reader's consumer for one message more than the
// consumer's limit, under a reply subject of the form that the pull's own subscribes, which the
// server answers with a status and no message, and whose refusal ends the reading. The reader leaves
// that consumer after the pull all the same and makes another from its next number. Where the
// connection of its own answers nothing too, the request counts as unanswered. Without WithDial no
// refusal ends the reading. Delivered headers and bodies remain
// owned by the NATS client buffers and stored time comes from server metadata.
package logread
