package testwait

import shared "github.com/sjawhar/envoy/testwait"

// describe is how this module's wait prints its last reading: as %+v prints it at its top level;
// below the top it reads a basic value or calls a Format, Error or String method behind a pointer
// of an exported field, and it reads nothing behind an unexported field (no method of its value, no
// pointer it holds, which prints as its address) and no struct, slice or map behind any pointer
// below the top (shared.Describe).
func describe(value any) string { return shared.Describe(value) }
