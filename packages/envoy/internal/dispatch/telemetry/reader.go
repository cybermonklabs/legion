package telemetry

import _ "embed"

// ReaderConfig is the reader's configuration, reader/redpanda-connect.yaml: Redpanda Connect
// 4.123.0 bound to the durables clickhouse-notifications and clickhouse-ci, inserting each message
// into events.bus_in as a user of the role legion_bus_writer. It holds no address and no secret:
// it reads them from the LEGION_READER_* environment variables its header lists. The envoy image
// ships it at /usr/local/share/legion/telemetry/redpanda-connect.yaml, and telemetrytest runs the
// reader on it.
//
//go:embed reader/redpanda-connect.yaml
var ReaderConfig []byte
