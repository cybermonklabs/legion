package twopkg

import "testing"

const subName = "internal"

func TestInternal(t *testing.T) {
	t.Run(subName, func(t *testing.T) {})
	runSub(t)
}

func runSub(t *testing.T) {
	t.Run("internal helper", func(t *testing.T) {})
}
