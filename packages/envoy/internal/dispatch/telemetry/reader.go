package telemetry

import (
	_ "embed"
	"strings"
)

// ReaderConfig is the reader's configuration, reader/redpanda-connect.yaml: Redpanda Connect
// 4.123.0 bound to the durables clickhouse-notifications and clickhouse-ci, inserting each message
// but a copy on a per-session form (its pipeline's drop) into events.bus_in as a user of the role
// legion_bus_writer. It holds no address and no secret:
// it reads them from the LEGION_READER_* environment variables its header lists, and reads the bus
// as the NATS user and password LEGION_READER_NATS_USER and LEGION_READER_NATS_PASSWORD name. The
// envoy image ships it at /usr/local/share/legion/telemetry/redpanda-connect.yaml, and telemetrytest
// runs the reader on it.
//
//go:embed reader/redpanda-connect.yaml
var ReaderConfig []byte

// ReaderNkeyConfig is ReaderConfig for a hub that admits the reader as a static nkey user: each
// input's user and password are replaced by nkey_file, read from LEGION_READER_NATS_NKEY_FILE, the
// path of a file holding that user's nkey seed, with which connect signs the server's challenge
// (connect v4.123.0 internal/impl/nats/auth.go, authConfToOptions, lines 130-135); it reads neither
// LEGION_READER_NATS_USER nor LEGION_READER_NATS_PASSWORD, and its header says so.
//
// Each form is a file of its own because one auth block cannot hold both: connect refuses at its
// start a block whose user and password are both empty, even beside nkey_file, and one that sets
// nkey_file beside a user or a password (auth.go, AuthFromParsedConfig, lines 208-226 and
// 229-251), and the environment's values are put into the file as text, so no variable left unset
// can take a key out of it.
var ReaderNkeyConfig = []byte(readerNkeyForm.Replace(string(ReaderConfig)))

// readerNkeyForm turns ReaderConfig into ReaderNkeyConfig: each input's auth block, and the
// header's lines for the two variables it no longer reads.
var readerNkeyForm = strings.NewReplacer(
	"            user: \"${LEGION_READER_NATS_USER}\"\n            password: \"${LEGION_READER_NATS_PASSWORD}\"\n",
	"            nkey_file: \"${LEGION_READER_NATS_NKEY_FILE}\"\n",
	"#   LEGION_READER_NATS_USER             the NATS user it reads the durables as\n#   LEGION_READER_NATS_PASSWORD         that user's password (the hub takes the issuer-signed JWT)\n",
	"#   LEGION_READER_NATS_NKEY_FILE        the path of a file holding its NATS user's nkey seed\n",
)
