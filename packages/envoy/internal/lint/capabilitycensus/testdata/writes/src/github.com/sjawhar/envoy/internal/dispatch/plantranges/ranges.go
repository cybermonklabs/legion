// Package plantranges stands in for a package beside api that ranges over an iterator it is
// handed, which the census reads from its summary.
package plantranges

import "iter"

// CountParts ranges over the iterator it is given, a value of iter.Seq, a type another module
// declares: the range runs what each call of CountParts passes there.
func CountParts(parts iter.Seq[string]) int {
	count := 0
	for range parts {
		count++
	}
	return count
}
