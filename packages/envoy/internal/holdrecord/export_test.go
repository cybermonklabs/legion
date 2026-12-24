package holdrecord

// rulesBeforeStreamsLower are the current rules without StreamsLower: the table a command client
// or a broker built before `streams lower` joined the streams-update workflow carries.
func rulesBeforeStreamsLower() rules {
	r := currentRules
	r.StreamsLower = false
	return r
}

// UseTheTableBeforeStreamsLower makes c's Admit decide by the workflow table before StreamsLower,
// as a command client built before that change does.
func UseTheTableBeforeStreamsLower(c *Client) {
	t := tableFor(rulesBeforeStreamsLower())
	c.table = &t
}

// DecideBeforeStreamsLower is Decide by the workflow table before StreamsLower.
func DecideBeforeStreamsLower(d Done, req Request) error {
	return tableFor(rulesBeforeStreamsLower()).Decide(d, modelRequest{Request: req})
}

// rulesBeforeStoreRecovery are the current rules without StoreRecovery: the table a command client
// or a broker built before the store-recovery workflow carries.
func rulesBeforeStoreRecovery() rules {
	r := currentRules
	r.StoreRecovery = false
	r.RestoreFence, r.RestoreRestart, r.RestoreDischarge, r.RestoreAbort = false, false, false, false
	return r
}

// UseTheTableBeforeStoreRecovery makes c's Admit decide by the workflow table before
// StoreRecovery, as a command client built before that change does.
func UseTheTableBeforeStoreRecovery(c *Client) {
	t := tableFor(rulesBeforeStoreRecovery())
	c.table = &t
}

// DecideBeforeStoreRecovery is Decide by the workflow table before StoreRecovery.
func DecideBeforeStoreRecovery(d Done, req Request) error {
	return tableFor(rulesBeforeStoreRecovery()).Decide(d, modelRequest{Request: req})
}

// rulesBeforeSelectionTTL are the current rules without SelectionTTL: the table a command client
// or a broker built before the selection-ttl workflow joined it carries.
func rulesBeforeSelectionTTL() rules {
	r := currentRules
	r.SelectionTTL = false
	return r
}

// UseTheTableBeforeSelectionTTL makes c's Admit decide by the workflow table before SelectionTTL,
// as a command client built before that change does.
func UseTheTableBeforeSelectionTTL(c *Client) {
	t := tableFor(rulesBeforeSelectionTTL())
	c.table = &t
}

// DecideBeforeSelectionTTL is Decide by the workflow table before SelectionTTL.
func DecideBeforeSelectionTTL(d Done, req Request) error {
	return tableFor(rulesBeforeSelectionTTL()).Decide(d, modelRequest{Request: req})
}

// RestoreTargetOwnedInModel applies the store model to the real broker's verified journal.
func RestoreTargetOwnedInModel(d Done, name, id string, messages, consumers uint64, readable bool, control string) bool {
	return modelRestoreOwned(d, name, modelRestoreTarget{ID: id, Messages: messages, Consumers: consumers, Readable: readable}, control)
}

// SourceRestoreEvidenceForTest is the source-restore oracle's journal input, shared with its
// Postgres-backed serialization proof.
func SourceRestoreEvidenceForTest(completed bool) map[string]string {
	return sourceRestoreEvidence(completed)
}
