package natscred

import (
	"strconv"
	"strings"
)

const retirementWriterPrefix = "envoy-retirement-writer window-"

// RetirementWriterName is the CONNECT name of the connection that writes the retirement key in the
// broker's retirement window at gen, the gen its open answered. The auth service gives the write to
// a connection of this name alone.
func RetirementWriterName(gen uint64) string {
	return retirementWriterPrefix + strconv.FormatUint(gen, 10)
}

// IsRetirementWriter reports whether name asks for the write of some retirement window, open or not.
func IsRetirementWriter(name string) bool { return strings.HasPrefix(name, retirementWriterPrefix) }
