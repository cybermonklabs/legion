package main

import (
	"errors"
	"testing"
)

// A start Docker refuses because a host port it picked is in use is tried again, up to three
// starts, and the first that succeeds is the answer; a start that fails otherwise is not tried
// again. The refusal is the one a reader's start met on the test-arm64 leg of CI run 50570316111
// (job 156041267056). Control: a missing image, which a second start does not cure, is answered at
// once.
func TestAStartRefusedForAHostPortInUseIsTriedAgain(t *testing.T) {
	inUse := errors.New("generic container: start container: container start: Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint friendly_black (1cff24f3725c4c709598a2bef2636d4d568327235a091ee68f4dba163c4812af): failed to bind host port for 0.0.0.0::10.211.0.4:4195/tcp: address already in use")
	noImage := errors.New("generic container: create container: Error response from daemon: No such image: ghcr.io/cybermonklabs/legion/ci:connect-4.123.0-ab320197")
	for _, c := range []struct {
		name string
		// errs is each start's error in turn; a start past the last succeeds.
		errs       []error
		wantStarts int
		// wantErr is the error the starts answer, nil where one succeeds.
		wantErr error
	}{
		{name: "in use once, then started", errs: []error{inUse}, wantStarts: 2},
		{name: "in use on every start", errs: []error{inUse, inUse, inUse, inUse}, wantStarts: 3, wantErr: inUse},
		{name: "no such image", errs: []error{noImage, noImage}, wantStarts: 1, wantErr: noImage},
	} {
		t.Run(c.name, func(t *testing.T) {
			starts := 0
			got, err := startRetrying("a container", func() (int, error) {
				starts++
				if starts <= len(c.errs) {
					return 0, c.errs[starts-1]
				}
				return starts, nil
			})
			if starts != c.wantStarts {
				t.Errorf("startRetrying started %d times, want %d", starts, c.wantStarts)
			}
			if c.wantErr == nil {
				if err != nil || got != c.wantStarts {
					t.Errorf("startRetrying answered %d, %v; want start %d's answer, %d, nil", got, err, c.wantStarts, c.wantStarts)
				}
				return
			}
			if !errors.Is(err, c.wantErr) {
				t.Errorf("startRetrying answered %v; want an error that holds %v", err, c.wantErr)
			}
		})
	}
}
