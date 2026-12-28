package listenerwire

import "strings"

// FirstNonEmptyLine is the first line of s that holds more than white space, without the white space before it.
func FirstNonEmptyLine(s string) string {
	for line := range strings.SplitSeq(s, "\n") {
		line = strings.TrimLeft(line, " \t\r")
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// OneLineSummary returns the first non-empty message line, capped at 160 runes
// including its ellipsis. It is the common human-facing summary contract for
// normalized webhooks, listener API messages, a daemon's sends to a role, and settled CI notifications.
func OneLineSummary(s string) string {
	line := FirstNonEmptyLine(s)
	runes := []rune(line)
	if len(runes) <= 160 {
		return line
	}
	return string(runes[:159]) + "…"
}
