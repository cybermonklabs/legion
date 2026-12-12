package natsgrant

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
)

// Publishes follows nats-server: a deny wins over an allow, `*` matches one token and `>` only as
// the last token, so an entry with an earlier `>`, which nats-server refuses, matches nothing.
// A Publish list with no entry is every subject, as Permissions says; no grant of this package
// has one (OpenDirection).
func (p Permissions) Publishes(subject string) bool {
	matches := func(entry string) bool { return entryMatches(entry, subject) }
	return (len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, matches)) && !slices.ContainsFunc(p.PublishDeny, matches)
}

func entryMatches(entry, subject string) bool {
	tokens := strings.Split(entry, ".")
	if slices.Contains(tokens[:len(tokens)-1], ">") {
		return false
	}
	return listenerwire.Match(entry, subject)
}
