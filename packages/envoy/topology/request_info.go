package topology

// ImportingAccountNameMaxBytes is the longest name of an account whose service import carries a
// publish into a store.
const ImportingAccountNameMaxBytes = len("CATCHUP_STORE")

// RequestInfoHeaderMaxBytes is the longest Nats-Request-Info line, with its CRLF, that nats-server
// adds to a publish which crosses one service import. A stream of three copies counts the line toward
// its largest message, and stores the message without it.
const RequestInfoHeaderMaxBytes = len(`Nats-Request-Info: {"acc":"`) + ImportingAccountNameMaxBytes +
	len(`","rtt":9223372036854775807}`) + len("\r\n")
