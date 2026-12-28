//go:build testhooks

package docs

import (
	"regexp"
)

var fullCommitID = regexp.MustCompile(`^[0-9a-f]{40}$`)
