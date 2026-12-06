//go:build !seedspeedimpact

package api

// impactSearchBuilt is false in every build but the seeded O5 measurement build
// (search_impact_mode_on.go), so a server runs O2's statements unless that build made it.
const impactSearchBuilt = false
