package tables

import (
	"path"
	"strings"
)

const dispatchDir = "packages/envoy/internal/dispatch"

// IsTestSupport takes a repository-relative package directory, not a source filename.
func IsTestSupport(name string) bool {
	for dir := path.Clean(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if strings.HasSuffix(path.Base(dir), "test") {
			return true
		}
		switch dir {
		case dispatchDir + "/testlimits", dispatchDir + "/benchtime", "packages/envoy/internal/tests3",
			"packages/envoy/fixtureenv", "packages/envoy/testnkeys", "packages/envoy/testport", "packages/envoy/testskip",
			"packages/envoy/testtmp":
			return true
		}
	}
	return false
}
