package loadtest

import (
	"regexp"
	"strings"
)

// opened reads a request line by its route alone, in a tool the build ships.
func opened(line string) bool {
	return strings.Contains(line, " route=/ws/doc/{room} ") // want `loadtest/lines.go reads the server's text form raw`
}

// listened reads the listening line by a pattern that starts with a stamp, which is no captured
// line: its stamp is no whole time.
var listened = regexp.MustCompile(`time=2\S* level=INFO msg="dispatch: listening"`) // want `loadtest/lines.go reads the server's text form raw`
