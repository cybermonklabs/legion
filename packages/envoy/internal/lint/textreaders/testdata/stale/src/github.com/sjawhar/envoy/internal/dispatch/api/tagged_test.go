//go:build multiprocess

package api

import "testing"

// A file the build leaves out (its tag is not set) is judged in the tag set that builds it, so its
// entry is neither stale nor gone here, though it holds no read.
func TestATaggedFile(t *testing.T) {}
