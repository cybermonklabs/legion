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
// No request waits longer than the client's own limit, whatever deadline Next's caller has.
// Next ends with its caller, with Close, and with the few errors that no further request
// mends: the stream is gone, a right is missing, the connection is closed, or the log's own
// content ends the reading, by a Hole or a stored header that nobody can read. After every
// other error it reads on at the next unreturned message, after a pause that grows from 10
// to 250 ms, and an error that it does not know gives a note. The reader does not check the
// log's identity again after Open.
//
// A lane header is read at the leader before its message is returned, since a delivered header
// map omits bytes after an empty line. A lane message that the leader no longer has by then is
// a Hole of that one number. Where the leader has another subject, time or body under the
// number, the reading starts again there: the log was put back between the two reads. An answer
// that names another number or stream than the one asked for counts as no answer.
//
// A new consumer replaces one that a pull lost; the old one's deletion is sent and not waited
// for, since a consumer whose server is gone answers none and an unused one ends by itself. A
// server answers no request that the reader has no right to send, or whose answer it has no
// right to hear: only the connection's last error tells this from a missing answer. Delivered
// headers and bodies remain owned by the NATS client buffers and stored time comes from server
// metadata.
package logread
