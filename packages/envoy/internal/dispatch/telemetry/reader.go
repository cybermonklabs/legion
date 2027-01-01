package telemetry

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/reader"

var ReaderConfig = reader.Config

var ReaderNkeyConfig = reader.NkeyConfig

type Grant = reader.Grant

var SchemaGrants = reader.SchemaGrants

var BusWriterGrants = reader.BusWriterGrants

const (
	RoleReader         = reader.RoleReader
	RoleDispatchReader = reader.RoleDispatchReader
	RoleBusWriter      = reader.RoleBusWriter
)
