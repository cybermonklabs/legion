// Package carryunits stands in for a package of the module whose function answers a plain error
// to a caller of another package on a judge's walk.
package carryunits

import "fmt"

// Offset answers at where it falls within body, and a plain error where it does not.
func Offset(body string, at int) (int, error) {
	if at < 0 || at > len(body) {
		return 0, fmt.Errorf("offset %d is outside the body", at)
	}
	return at, nil
}
