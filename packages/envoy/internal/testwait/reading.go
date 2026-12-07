package testwait

import shared "github.com/sjawhar/envoy/testwait"

// describe is how this module's wait prints its last reading: as %+v prints it at its top level,
// and below the top a pointer only where it points to a basic value or to one that prints by a
// Format, Error or String method, any other pointer as its address (shared.Describe).
func describe(value any) string { return shared.Describe(value) }
