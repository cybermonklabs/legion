package api

import "github.com/sjawhar/envoy/internal/dispatch/plantrig"

// Only this test file imports plantrig, so it is in the program of the census's pass and outside
// the server's production closure.
var _ = plantrig.Rig
