//go:build testhooks

package text

import (
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
)

var trimmedBytes atomic.Uint64

func afterTrimRead(bytes int) { trimmedBytes.Add(uint64(bytes)) }

// DocumentReferenceVersion reads a version pin from an artifact reference, not
// an API request. Callers first use ParseRef to resolve the referenced artifact.
// A link with no pin returns zero; a supplied pin must be a positive integer.
func DocumentReferenceVersion(ref string) (int, bool) {
	parsed, err := url.Parse(ref)
	if err != nil {
		return 0, false
	}
	query := parsed.Query()
	version := query.Get("version")
	if version == "" {
		version = query.Get("v")
	}
	if version == "" && parsed.Scheme == "dispatch" {
		if _, suffix, found := strings.Cut(parsed.Path, "@v"); found {
			version = suffix
		}
	}
	if version == "" {
		return 0, true
	}
	number, err := strconv.Atoi(version)
	return number, err == nil && number > 0
}
