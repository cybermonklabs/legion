package leasetest

import "github.com/sjawhar/envoy/rolelease"

// Count is the count of a role lease in generation after offset changes of its holder from the
// vacant start of that generation's range.
func Count(generation, offset uint64) uint64 { return generation<<24 + offset }

// Pair is the epoch pair of a role lease in generation after offset changes of its holder from the
// vacant start of that generation's range.
func Pair(generation, offset uint64) rolelease.Pair {
	return rolelease.Pair{Generation: generation, Count: Count(generation, offset)}
}
