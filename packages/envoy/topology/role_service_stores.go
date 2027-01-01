package topology

// Whoever makes the stream of the bucket envoy_role_groups (bus.RoleGroupsBucket) writes the records of the
// groups after it. While the stream's metadata holds RoleGroupKeysMetadataKey with the value
// RoleGroupKeysUnwritten, they are not written yet, and the role service does not start: it would take a new
// store for a lost one.
const (
	RoleGroupKeysMetadataKey = "envoy_group_keys"
	RoleGroupKeysUnwritten   = "unwritten"
)
