package loadtest

import "strings"

// opened reads a request line by its route alone, in a tool the build ships.
func opened(line string) bool {
	return strings.Contains(line, " route=/ws/doc/{room} ") // want `loadtest/lines.go reads the server's text form raw`
}
