package crafted

import "strings"

// fnvCollidingPairs are pairs of strings of 11 letters and digits whose two strings take an
// unkeyed FNV-1a (64-bit) hash from one state to one state: the first pair from the state a
// text node's hash reaches before its text under such a hash ("text", 0xff, 0), and each later
// pair from the state the pair before it leaves.
var fnvCollidingPairs = [...][2]string{
	{"iKGYddlOTga", "vEyWy1Dc9hb"},
	{"x7KIHn9NDhA", "XNWmLMUipk3"},
	{"xs4Y9PtMOhp", "OMCLGnTIde9"},
	{"rJPlTxepAca", "g4ueLBDYscr"},
	{"TkjkzTrTtea", "89MZIDiH2a5"},
	{"cLI4xnDHPbf", "SunxpQ1Sga9"},
	{"ORVYxNlrjep", "2P8yEPUKMa7"},
	{"HRS9EXLmica", "cJwRKM5bdgK"},
}

// FNVCollidingTexts is 256 distinct texts of one length that a text node hashes alike under an
// unkeyed FNV-1a: each takes one string of each pair of fnvCollidingPairs, in order, which is a
// multicollision (https://www.iacr.org/archive/crypto2004/31520306/multicollisions.pdf).
func FNVCollidingTexts() []string {
	texts := make([]string, 1<<len(fnvCollidingPairs))
	for index := range texts {
		var text strings.Builder
		for at, pair := range fnvCollidingPairs {
			text.WriteString(pair[index>>at&1])
		}
		texts[index] = text.String()
	}
	return texts
}
