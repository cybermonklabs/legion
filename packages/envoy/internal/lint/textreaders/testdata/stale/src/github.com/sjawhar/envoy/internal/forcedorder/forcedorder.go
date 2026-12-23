//go:build odatrace

// Package forcedorder stands in for a package none of whose files a linux tag set compiles, which
// no pass reads: the declared-source check reads it by its syntax, so its read the census admits is not
// reported, the read it does not is, in either mode, and its entry that admits nothing is reported
// in the stale mode.
package forcedorder

import "strings"

func read(logs string) bool {
	listening := strings.Contains(logs, `msg="dispatch: listening"`)
	level := strings.Contains(logs, "level=WARN")
	starting := strings.Contains(logs, `msg="dispatch: starting"`)
	return listening && level && starting
}
