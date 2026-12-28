package topology

// ImportingAccountNameMaxBytes is the longest name of an account whose service import carries a
// publish into a store, CATCHUP_STORE's. natslayout, which names the accounts, holds each of its
// layouts to it.
const ImportingAccountNameMaxBytes = len("CATCHUP_STORE")

// RequestInfoHeaderMaxBytes is the longest Nats-Request-Info line, with its CRLF, that a publish
// crossing one service import into any store carries when it reaches the stream. nats-server v2.15.4
// sets that header on a publish that crosses a service import and is no response
// (server/client.go:5259-5276). For a client that shares nothing, its value is
// {"acc":"<the importing account>","rtt":<nanoseconds>}. This bound takes the longest importing
// account's name and a round-trip time at an int64's 19 digits.
//
// A three-copy stream checks a message's header block and value together against its max_msg_size
// before it strips the header (server/jetstream_cluster.go:13745); it strips it only when it stores
// the message (server/stream.go:6769). An atomic batch's message is checked with the header too
// (server/stream.go:7728). So the line counts toward the limit but not toward the stored bytes.
//
// Two longer forms are outside this bound:
//   - svc names a second import on the path (server/client.go:5251-5258);
//   - reply comes with a fast batch (FastBatchRequestInfoHeaderMaxBytes).
const RequestInfoHeaderMaxBytes = len("Nats-Request-Info: ") + len(`{"acc":"`) + ImportingAccountNameMaxBytes +
	len(`","rtt":`) + len("9223372036854775807") + len("}") + len("\r\n")

// FastBatchRequestInfoHeaderMaxBytes is RequestInfoHeaderMaxBytes for a message of a fast batch,
// whose reply subject the server adds to the value as "reply" (server/client.go:5262-5264).
// Dispatch's outbox alone sends fast batches, with the reply
// _INBOX_envoy.dispatch.<machine id>.outbox.<nuid>.<flow>.<gap>.<sequence>.<operation>.$FI. This
// bound takes the longest machine id that names a listener durable (bus.CheckListenerMachineID),
// written with no character JSON escapes, and each number at its type's largest value.
const FastBatchRequestInfoHeaderMaxBytes = RequestInfoHeaderMaxBytes + len(`,"reply":""`) +
	len("_INBOX_envoy.dispatch.") + machineIDMaxBytes + len(".outbox.") + nuidBytes +
	len(".65535.fail.18446744073709551615.4.$FI")

const (
	machineIDMaxBytes = 255 - len("listener-")
	nuidBytes         = 22
)
