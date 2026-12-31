package reader

import (
	_ "embed"
	"strings"
)

//go:embed redpanda-connect.yaml
var Config []byte

var NkeyConfig = []byte(nkeyForm.Replace(string(Config)))

var nkeyForm = strings.NewReplacer(
	"            user: \"${LEGION_READER_NATS_USER}\"\n            password: \"${LEGION_READER_NATS_PASSWORD}\"\n",
	"            nkey_file: \"${LEGION_READER_NATS_NKEY_FILE}\"\n",
	"#   LEGION_READER_NATS_USER             the NATS user it reads the durables as\n#   LEGION_READER_NATS_PASSWORD         that user's password (the hub takes the issuer-signed JWT)\n",
	"#   LEGION_READER_NATS_NKEY_FILE        the path of a file holding its NATS user's nkey seed\n",
)

type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "SELECT", On: "system.clusters"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

const (
	RoleReader         = "legion_reader"
	RoleDispatchReader = "legion_dispatch_reader"
	RoleBusWriter      = "legion_bus_writer"
)
