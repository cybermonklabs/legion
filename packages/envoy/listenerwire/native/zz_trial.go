package native

import "regexp"

const (
	ContextOwnerMaxBytes     = 64
	TokenAnswerScopeMaxBytes = 64
)

var contextOwnerPattern = regexp.MustCompile("^[a-z0-9-]{0,64}$")
