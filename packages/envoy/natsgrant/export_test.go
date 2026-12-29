package natsgrant

// HeldEntryStream is heldEntryStream, the stream an entry of the held operator's grant names.
var HeldEntryStream = heldEntryStream

// OperatorHeldShared is operatorHeldShared, the held entries that name no stream.
func OperatorHeldShared() []string {
	return operatorHeldShared()
}

// OperatorGrant is operatorGrant, the operator's grant in a phase from a publish list of the
// caller's, so a test can give a phase a row it does not hold.
var OperatorGrant = operatorGrant

// KeepsSourceDenies is keepsSourceDenies, so a test can hand it a scoped grant that carries a
// deny WithinProjects never adds itself.
var KeepsSourceDenies = keepsSourceDenies

// AtNextRetentionGeneration is pc once the notification stream's generation has risen by one.
func AtNextRetentionGeneration(pc *ProtectedConsumers) *ProtectedConsumers {
	next := *pc
	next.retentionGeneration++
	return &next
}
