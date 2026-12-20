// Package api declares the constant in another file.
package api // want `^punctdoc: results\.go declares no constant plainPunctuation, so no doc comment lists the runes a word of a pull-request line may hold$`

// plainPunctuation moved out of results.go.
// Runes: . ,
const plainPunctuation = `.,`
