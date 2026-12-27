package tables

import (
	"path"
	"strings"
)

const dispatchDir = "packages/envoy/internal/dispatch"

func IsTestSupport(name string) bool {
	for dir := path.Clean(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if strings.HasSuffix(path.Base(dir), "test") {
			return true
		}
		switch dir {
		case dispatchDir + "/testlimits", "packages/envoy/fixtureenv", dispatchDir + "/benchtime", "packages/envoy/internal/tests3":
			return true
		}
	}
	return false
}
