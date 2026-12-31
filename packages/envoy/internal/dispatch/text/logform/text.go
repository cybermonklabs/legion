package logform

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	documentTopic   = regexp.MustCompile(`(notifications\.dispatch\.document\.[^.\s]+)\..+?(\.[a-z_]+\.[a-z_]+)([^.\w]|$)`)
	documentAddress = regexp.MustCompile(`\b((?:` + text.IssueKeyShape + `|` + text.ProjectKeyShape + `)/(?:artifacts?/|documents/)?)[^\s"'` + "`" + `#@,;:)\]/]+(/?)`)
)

// Text is s with a placeholder for the slug in each document's topic and each document's address:
// `<issue or project key>/<slug>`, or the same with `artifact` between the two.
func Text(s string) string {
	s = documentTopic.ReplaceAllString(s, "$1.{slug}$2$3")
	return documentAddress.ReplaceAllStringFunc(s, func(address string) string {
		if strings.HasSuffix(address, "/") {
			return address
		}
		return documentAddress.ReplaceAllString(address, "$1{slug}")
	})
}

// Texts is Text of each of all.
func Texts(all []string) []string {
	shown := make([]string, len(all))
	for i, s := range all {
		shown[i] = Text(s)
	}
	return shown
}

// Error is Text of err's message, and "" for nil.
func Error(err error) string {
	if err == nil {
		return ""
	}
	return Text(err.Error())
}
