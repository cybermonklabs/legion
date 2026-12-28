package envoyload

import "slices"

const everyCheck = "*"

type mayChangeValue struct{ check, path, why string }

var valuesThatMayChange = []mayChangeValue{}

func mayChange(check, path string) bool {
	return slices.ContainsFunc(valuesThatMayChange, func(v mayChangeValue) bool {
		return v.path == path && (v.check == check || v.check == everyCheck)
	})
}
