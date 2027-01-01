package routing

import (
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
)

// InternalRoot is the root of the calls that only Dispatch's own programs make. They are rows of
// /api/v2 at a second address, so a refusal under it has the form of one under /api/v2.
const InternalRoot = "/api/internal"

// FormOfPath is the form of a refusal that a layer outside the API's routes writes for r:
// V2Problem under /api/v2 and InternalRoot, and V1 under every other path.
func FormOfPath(r *http.Request) refusalform.Form {
	if UnderV2(CleanedPath(r)) {
		return refusalform.V2Problem
	}
	return refusalform.V1
}

// CleanedPath is the escaped path of r, rooted, without doubled slashes and without the segments
// "." and "..".
func CleanedPath(r *http.Request) string { return filepath.Clean("/" + r.URL.EscapedPath()) }

// UnderV2 says that escapedPath lies under a root of /api/v2's rows: /api/v2 or InternalRoot.
func UnderV2(escapedPath string) bool { return UnderRoot(escapedPath, "/api/v2", InternalRoot) }

// UnderRoot says that the first two segments of escapedPath, each unescaped alone, are one of roots.
func UnderRoot(escapedPath string, roots ...string) bool {
	segments := strings.SplitN(escapedPath, "/", 4)
	if len(segments) < 3 {
		return false
	}
	first, firstErr := url.PathUnescape(segments[1])
	second, secondErr := url.PathUnescape(segments[2])
	return firstErr == nil && secondErr == nil && slices.Contains(roots, "/"+first+"/"+second)
}
