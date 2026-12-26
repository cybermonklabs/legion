// Package app is the package under test of the fixture, which a run keys with its function
// bodies.
package app

import "example.com/fixture/lib"

// Sum adds the numbers through the package the fixture imports.
func Sum(xs ...int) int {
	total := 0
	for _, x := range xs {
		total = lib.Add(total, x)
	}
	return total
}

// Hello returns the greeting of the package the fixture imports.
func Hello() string { return lib.Say(lib.English{}) }
