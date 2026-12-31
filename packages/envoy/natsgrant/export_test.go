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

// FamilyDenyCounted is FamilyDeny with the number of comparisons of two patterns that it took.
func FamilyDenyCounted(p Permissions, grant FamilyGrant) (Permissions, int) {
	compared := 0
	denied := familyDeny(p, grant, func(a, b string) bool {
		compared++
		return SubjectsOverlap(a, b)
	})
	return denied, compared
}

// FamilyDenies are the denies of the protected families, which can be wider than their captures.
func FamilyDenies() []string {
	var denies []string
	for _, family := range protectedFamilies() {
		denies = append(denies, family.deny)
	}
	return denies
}

// DeclaredConsumerCalls is declaredConsumerCalls, so a test can give the topology step a row that no
// release declares yet.
var DeclaredConsumerCalls = declaredConsumerCalls
