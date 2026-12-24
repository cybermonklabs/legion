package specgraph

import "fmt"

type namedMember struct{ member, what, value string }

func nameFault(members ...namedMember) string {
	for _, m := range members {
		if m.value != "" && !hasWord(m.value) {
			return fmt.Sprintf("it sets a %s of no letter and no digit, which names no %s", m.member, m.what)
		}
	}
	return ""
}
