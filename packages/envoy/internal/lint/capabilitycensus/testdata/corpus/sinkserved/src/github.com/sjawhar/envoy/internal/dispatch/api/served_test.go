package api

// Each package the server links that package api does not import, so that the census's api pass
// reads the whole served program.
import _ "github.com/sjawhar/envoy/internal/dispatch/clock"
