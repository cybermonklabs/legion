package telemetry

// Grant is one privilege grant a login of the store holds: GRANT Privileges ON On, WITH GRANT
// OPTION where GrantOption is set.
type Grant struct {
	Privileges  string
	On          string
	GrantOption bool
}

// SchemaGrants are what the schema login (DISPATCH_CLICKHOUSE_SCHEMA_USER) holds, and no more:
// SELECT and INSERT with the grant option and every CREATE, ALTER and DROP of tables and views on
// events.*, so it can make the tables and views and grant the roles their reads; CREATE ROLE; ALTER
// ROLE on RoleReader and on RoleDispatchReader, one grant each, so a migration can change those
// roles' settings and no other role's; and CLUSTER, which each ON CLUSTER statement needs. It holds no CREATE SETTINGS PROFILE: the
// migrations put the readers' limits on their roles, and that grant alone lets its holder make
// every login read-only. A deployment gives its schema login these, and telemetrytest gives its
// own the same, so a migration that needs another grant fails a test before it fails a deployment.
var SchemaGrants = []Grant{
	{Privileges: "SELECT, INSERT, CREATE TABLE, CREATE VIEW, ALTER TABLE, ALTER VIEW, DROP TABLE, DROP VIEW", On: "events.*", GrantOption: true},
	{Privileges: "CREATE ROLE, CLUSTER", On: "*.*"},
	{Privileges: "ALTER ROLE", On: RoleReader},
	{Privileges: "ALTER ROLE", On: RoleDispatchReader},
}

// BusWriterGrants are what the migrations grant RoleBusWriter: an insert into events.bus_in, and a
// select of it, which answers no row, since the reader's sql_insert output selects the table's
// columns when it connects (REFERENCE.md, "The reader"). A deployment that cannot grant its
// reader's user the role before the migrations make it grants the user these directly.
var BusWriterGrants = []Grant{
	{Privileges: "INSERT, SELECT", On: "events.bus_in"},
}

// The roles the migrations make. A deployment makes the users and grants them these roles.
const (
	// RoleReader reads the store's versions and every lane only through the views that keep out
	// the rows of a project not marked public.
	RoleReader = "legion_reader"
	// RoleDispatchReader reads every table and view under Dispatch's read limits, the role's own
	// settings.
	RoleDispatchReader = "legion_dispatch_reader"
	// RoleBusWriter is the reader's: it holds BusWriterGrants and nothing else.
	RoleBusWriter = "legion_bus_writer"
)
