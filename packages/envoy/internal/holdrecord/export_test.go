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
