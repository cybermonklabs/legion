// Package api has lost results.go.
package api // want `^punctdoc: results\.go is gone from package api, so the rule finds no plainPunctuation whose doc comment lists its runes$`

const plainPunctuation = `.,`
