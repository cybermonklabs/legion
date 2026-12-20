package api

import (
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// detachedWork runs what its Go is given on a goroutine no request waits for.
type detachedWork struct{}

func (detachedWork) Go(run func()) { go run() }

// readBoth reads each name on an errgroup.Group, whose Wait answers the 403 a read makes, and
// hands a refusal no request waits for to the server's detached work.
func (s *server) readBoth(names []string) error {
	var group errgroup.Group
	for _, name := range names {
		group.Go(func() error {
			if name == "foreign" {
				return errorf(apicode.ProjectScope, "the read names another project")
			}
			return nil
		})
	}
	s.detached.Go(func() { _ = refuseLater(names) })
	return group.Wait()
}

func refuseLater(names []string) error {
	if len(names) == 0 {
		return errorf(apicode.ProjectScope, "nothing to read later")
	}
	return nil
}
