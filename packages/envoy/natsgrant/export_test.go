package natsgrant

// HeldEntryStream is heldEntryStream, the stream an entry of the held operator's grant names.
var HeldEntryStream = heldEntryStream

// OperatorHeldShared is operatorHeldShared, the held entries that name no stream.
func OperatorHeldShared() []string {
	return operatorHeldShared()
}
