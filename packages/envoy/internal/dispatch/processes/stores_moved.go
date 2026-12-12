package processes

// CapabilityStoresMoved identifies a build whose priority and workflow stores read and write
// graph tables. A later boot retires the old names only when the rollback build announces it.
const CapabilityStoresMoved = "stores_moved"
