package crafted

import "strings"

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
