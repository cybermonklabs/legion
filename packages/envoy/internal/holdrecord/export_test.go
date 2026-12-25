package holdrecord

// DecideBeforeStreamsLower is Decide by the workflow table before `streams lower` joined it, the
// one a command built before then carries.
func DecideBeforeStreamsLower(d Done, req Request) error {
	before := currentRules
	before.StreamsLower = false
	return tableFor(before).Decide(d, modelRequest{Request: req})
}
