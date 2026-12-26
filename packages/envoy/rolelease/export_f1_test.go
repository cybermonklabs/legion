package rolelease

import (
	"maps"
	"slices"
)

func RegistryKinds() []Kind {
	return slices.Sorted(maps.Keys(valueDecoders))
}
