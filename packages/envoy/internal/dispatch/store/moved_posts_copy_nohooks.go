//go:build !testhooks

package store

import "context"

// MovedPostsCopyHooks holds nothing in this build: the copy runs to its end.
type MovedPostsCopyHooks struct{}

func (MovedPostsCopyHooks) standsPastStop(string) (bool, error) { return false, nil }

func (MovedPostsCopyHooks) runAfterBatch(context.Context, MovedPostsCopyStep, int, int) error {
	return nil
}

func (MovedPostsCopyHooks) stopsAfter(MovedPostsCopyStep, int, bool) bool { return false }
