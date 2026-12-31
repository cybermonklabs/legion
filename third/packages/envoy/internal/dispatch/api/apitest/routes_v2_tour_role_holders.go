//go:build testhooks

package apitest

import (
	"slices"
)

func ReversedTour[T any](holders []T) []T {
	turned := slices.Clone(holders)
	slices.Reverse(turned)
	return turned
}
