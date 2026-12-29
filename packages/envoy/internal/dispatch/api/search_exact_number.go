package api

import (
	"regexp"
	"strings"
)

const searchWordsFirstLead = 0.5

var searchExactNumberPattern = regexp.MustCompile(`^[0-9]{10,}$`)

func (p searchParameters) listsWordsFirst() bool {
	return !p.kindsNamed && searchExactNumberPattern.MatchString(strings.TrimSpace(p.text))
}
