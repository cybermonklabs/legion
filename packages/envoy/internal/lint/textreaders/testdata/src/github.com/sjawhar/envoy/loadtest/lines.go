package loadtest

import (
	"fmt"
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

// A whole captured line in a non-test file is a read: only a test feeds a reader the lines it
// holds, whether the line is written whole or fmt.Sprintf writes its stamp.
var (
	captured = `time=2026-12-20T19:41:43Z level=INFO msg="dispatch: listening" addr=127.0.0.1:8080`                    // want `loadtest/lines.go reads the server's text form raw`
	stamped  = fmt.Sprintf(`time=%s level=INFO msg="dispatch: listening" addr=127.0.0.1:8080`, "2026-12-20T19:41:43Z") // want `loadtest/lines.go reads the server's text form raw`
)
