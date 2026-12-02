// Package helper holds a site that the root package's pass reports; the test reads its line and
// column from this file's text.
package helper

// Value is what the root package uses.
var Value = 1

func double(n int) int {
	return 2 * n
}

var (
	first, plantedSite = double(Value), 2
)
