// Package rolecaller is what a service that calls the role service needs and the listener does not: the subject and
// the header of its question who holds a role, and the summary of a message that it sends.
// It is not in listenerwire, which nearly every package imports, so that a change here reaches the callers alone.
package rolecaller

import (
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// QuestionSubject is the subject on which a service, a daemon or Dispatch, signed in as identity, asks who holds a role.
// A session asks on native.RoleCallSubject.
func QuestionSubject(kind, identity string) (string, error) {
	if kind != native.RoleCallerDaemon && kind != native.RoleCallerDispatch {
		return "", fmt.Errorf("rolecaller: a %q caller does not ask who holds a role as a service", kind)
	}
	return native.RoleServiceSubject(native.RoleCallVerbRead, kind, identity, "")
}

// OneLineSummary is the first line of message that holds more than white space, cut to 160 runes with its ellipsis: the
// summary that the listener gives the same message (contracts.OneLineSummary, which another module cannot import).
func OneLineSummary(message string) string {
	for line := range strings.SplitSeq(message, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		line = strings.TrimLeft(line, " \t\r")
		if runes := []rune(line); len(runes) > 160 {
			return string(runes[:159]) + "…"
		}
		return line
	}
	return ""
}
