package topology

// The entry in the metadata of the stream of bus.RoleGroupsBucket that stands while the stores of the role service
// are being made and the records of its groups are not written yet. The provisioning sets it and takes it out.
// No role service starts while it stands, and a store that is missing then was not lost.
const (
	RoleGroupKeysMetadataKey = "envoy_group_keys"
	RoleGroupKeysUnwritten   = "unwritten"
)
