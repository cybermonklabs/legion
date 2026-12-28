package prompttags

import (
	"regexp"
	"strings"
)

type Tags struct {
	opening, escaped, once, twice *regexp.Regexp
}

func New(names ...string) *Tags {
	tail := `(/?(?i:` + strings.Join(names, "|") + `))\b`
	return &Tags{
		opening: regexp.MustCompile(`<` + tail),
		escaped: regexp.MustCompile(`&((?:amp;)*)lt;` + tail),
		once:    regexp.MustCompile(`&lt;` + tail),
		twice:   regexp.MustCompile(`&amp;((?:amp;)*)lt;` + tail),
	}
}

func (t *Tags) Found(text string) []string {
	var found []string
	for _, match := range t.opening.FindAllStringSubmatch(text, -1) {
		found = append(found, "<"+match[1])
	}
	return found
}

func (t *Tags) Escape(text string) string {
	if !strings.ContainsAny(text, "<&") {
		return text
	}
	return t.opening.ReplaceAllString(t.escaped.ReplaceAllString(text, "&amp;${1}lt;${2}"), "&lt;${1}")
}

func (t *Tags) Unescape(text string) string {
	if !strings.Contains(text, "&") {
		return text
	}
	return t.twice.ReplaceAllString(t.once.ReplaceAllString(text, "<${1}"), "&${1}lt;${2}")
}
