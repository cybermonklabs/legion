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
