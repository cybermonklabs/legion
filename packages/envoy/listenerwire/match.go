package listenerwire

import "strings"

// Match reports whether topic matches pattern under NATS wildcard rules: tokens split on every
// ".", an empty one included, `*` matches one token and `>` the one or more that are left. A `>`
// that is not last ends the pattern too, so what follows it is never compared. It is the reference
// rule every retained matcher of Envoy is held to by a property test.
func Match(pattern string, topic string) bool {
	return MatchTokens(pattern, strings.Split(topic, "."))
}

// MatchTokens applies Match to a subject already split on dots so callers can reuse its tokens.
// It does not modify the token slice.
func MatchTokens(pattern string, subjectTokens []string) bool {
	pp := strings.Split(pattern, ".")

	for len(pp) > 0 {
		part := pp[0]
		pp = pp[1:]

		if part == ">" {
			return len(subjectTokens) > 0
		}
		if len(subjectTokens) == 0 {
			return false
		}
		if part != "*" && part != subjectTokens[0] {
			return false
		}
		subjectTokens = subjectTokens[1:]
	}

	return len(subjectTokens) == 0
}
