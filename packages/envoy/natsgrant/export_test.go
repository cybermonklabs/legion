package natsgrant

// HeldEntryStream is heldEntryStream, the stream an entry of the held operator's grant names.
var HeldEntryStream = heldEntryStream

// OverlapsFlowControlForm is overlapsFlowControlForm, whether a grant that allows a subject could answer the flow
// control of the retired store.
var OverlapsFlowControlForm = overlapsFlowControlForm

// OperatorHeldShared is operatorHeldShared, the held entries that name no stream.
func OperatorHeldShared() []string {
	return operatorHeldShared()
}

// OperatorGrant is operatorGrant, the operator's grant in a phase from a publish list of the
// caller's, so a test can give a phase a row it does not hold.
var OperatorGrant = operatorGrant

// NewDispatchRightsBetween is newDispatchRights, so a test can compare two grants that no release has.
func (r *ProgramRecords) NewDispatchRightsBetween(older, newer Permissions) []DispatchRight {
	return r.newDispatchRights(older, newer)
}

// KeepsSourceDenies is keepsSourceDenies, so a test can hand it a scoped grant that carries a
// deny WithinProjects never adds itself.
var KeepsSourceDenies = keepsSourceDenies

// AtNextRetentionGeneration is pc once the notification stream's generation has risen by one.
func AtNextRetentionGeneration(pc *ProtectedConsumers) *ProtectedConsumers {
	next := *pc
	next.retentionGeneration++
	return &next
}

// FamilyDenyComparisons is the number of comparisons of two patterns that FamilyDeny makes.
func FamilyDenyComparisons(p Permissions, grant FamilyGrant) int {
	compared := 0
	familyDeny(p, grant, func(a, b string) bool {
		compared++
		return SubjectsOverlap(a, b)
	})
	return compared
}

// FamilyDenies are the denies of the protected families, which can be wider than their captures.
func FamilyDenies() []string {
	var denies []string
	for _, family := range protectedFamilies() {
		denies = append(denies, family.deny)
	}
	return denies
}

// Staged is staged, the grant of allows alone that DispatchStaged returns, so a test can build it empty.
func Staged(publish, subscribe []string) Permissions { return staged(publish, subscribe) }
