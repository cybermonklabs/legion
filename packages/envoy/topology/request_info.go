package topology

import "github.com/sjawhar/envoy/listenerwire/native"

// The account names of the account layout, from which internal/nativeaccounts names its accounts:
// the store accounts, each with JetStream, and the serving accounts, whose users reach the stores
// only through their account's imports. The longest of them sizes the Nats-Request-Info line an
// import adds (RequestInfoHeaderMaxBytes).
const (
	MailboxesAccount     = "MAILBOXES"
	NotificationsAccount = "NOTIFICATIONS"
	PresenceAccount      = "PRESENCE"
	StoreAccount         = "STORE"
	FanoutAccount        = "FANOUT"
	RoleAccount          = "ROLE"
	ServingAccount       = "SERVING"
	SessionAccount       = "SESSION"
)

// The accounts of the mark's other writers, also serving accounts: BROKER_NATS_SERVICES', the
// operator end command's, and each owner's, OwnerAccountPrefix and its token.
const (
	ClientsAccount     = "CLIENTS"
	EndToolAccount     = "ENDTOOL"
	OwnerAccountPrefix = "OWNER_"
)

// RequestInfoHeaderMaxBytes is the longest Nats-Request-Info line, with its CRLF, that a publish
// crossing one service import into any store carries when it reaches the stream. nats-server v2.15.4
// sets that header on a publish that crosses a service import and is no response
// (server/client.go:5259-5276). For a client that shares nothing, its value is
// {"acc":"<the importing account>","rtt":<nanoseconds>}. This bound takes the longest account name
// of the account layout and a round-trip time at an int64's 19 digits.
//
// A three-copy stream checks a message's header block and value together against its max_msg_size
// before it strips the header (server/jetstream_cluster.go:13745); it strips it only when it stores
// the message (server/stream.go:6769). An atomic batch's message is checked with the header too
// (server/stream.go:7728). So the line counts toward the limit but not toward the stored bytes.
//
// Two longer forms are outside this bound:
//   - svc names a second import on the path (server/client.go:5251-5258);
//   - reply comes with a fast batch (FastBatchSuffix).
const RequestInfoHeaderMaxBytes = len("Nats-Request-Info: ") + len(`{"acc":"`) + accountNameMaxBytes +
	len(`","rtt":`) + len("9223372036854775807") + len("}") + len("\r\n")

const accountNameMaxBytes = max(len(MailboxesAccount), len(NotificationsAccount), len(PresenceAccount), len(StoreAccount),
	len(FanoutAccount), len(RoleAccount), len(ServingAccount), len(SessionAccount),
	len(ClientsAccount), len(EndToolAccount), len(OwnerAccountPrefix)+native.MarkOwnerMaxBytes)
