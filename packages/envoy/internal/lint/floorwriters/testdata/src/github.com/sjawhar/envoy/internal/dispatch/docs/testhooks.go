package docs // want `^floorwriters: floorwriters\.Callers names docs/testhooks\.go#AppendNestedLinkForTest calling AppendUpdate, which it calls nowhere: drop the entry, or name the declaration that calls it now$`

// AppendRenderOnlySchemaViolationForTest is a listed test-only injection.
func AppendRenderOnlySchemaViolationForTest() error {
	return (&PgVersioned{}).AppendUpdate() // allowed: a listed test-only injection
}

// AppendStoredChangeForTest is a listed test-only injection.
func AppendStoredChangeForTest() error {
	versioned := &PgVersioned{}
	return versioned.AppendUpdate() // allowed: a listed test-only injection
}

// appendSchemaInvalidUpdate is a listed test-only injection.
func appendSchemaInvalidUpdate() error {
	return (&PgVersioned{}).AppendUpdate() // allowed: a listed test-only injection
}

// appendTextEmbed is a listed test-only injection.
func appendTextEmbed() error {
	return (&PgVersioned{}).AppendUpdate() // allowed: a listed test-only injection
}
