//go:build !testhooks

package upkeep_test

import "testing"

func (*fixture) cover(t *testing.T) {
	t.Helper()
	t.Fatal("this test needs the embedding queue's test hooks: run it with -tags testhooks")
}
