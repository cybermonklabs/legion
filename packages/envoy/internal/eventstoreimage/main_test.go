package main

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/testlimits"
)

// superuserReserve is Postgres's default superuser_reserved_connections, which the image keeps.
const superuserReserve = 3

// setting is the value postgresCommand gives name, and whether it gives one.
func setting(name string) (string, bool) {
	for index, arg := range postgresCommand {
		if arg == "-c" && index+1 < len(postgresCommand) {
			if key, value, ok := strings.Cut(postgresCommand[index+1], "="); ok && key == name {
				return value, true
			}
		}
	}
	return "", false
}

// The helper's Postgres allows what Dispatch's test processes need: testlimits.PoolBudget gives
// them no budget at its max_connections and Postgres's reserve, as on every CI lane's server, where
// a server of the image's default 100 refuses TestDispatchAppliesTheEventStoreAtBoot's processes
// (CI run 50456071127, job 155685838108). It keeps testpg's compression setting and preloads
// pg_textsearch, which Dispatch's migrations use, and allows the prepared transactions CI's servers
// allow. Control: the image's default, 100, which PoolBudget refuses.
func TestThePostgresStartAllowsDispatchsTestProcesses(t *testing.T) {
	raw, ok := setting("max_connections")
	if !ok {
		t.Fatalf("postgresCommand %q sets no max_connections, so the server allows the image's default of 100", postgresCommand)
	}
	maxConnections, err := strconv.Atoi(raw)
	if err != nil {
		t.Fatalf("postgresCommand's max_connections %q is no number", raw)
	}
	if budget, err := testlimits.PoolBudget(maxConnections, superuserReserve); err != nil || budget != 0 {
		t.Errorf("at max_connections=%d testlimits.PoolBudget answers %d, %v; want no budget (0, nil): the server allows less than testlimits.FullSizeServerConnections=%d beyond its reserve",
			maxConnections, budget, err, testlimits.FullSizeServerConnections)
	}
	if _, err := testlimits.PoolBudget(100, superuserReserve); err == nil {
		t.Error("control: testlimits.PoolBudget takes the image's default of 100 connections, so the check above cannot fail")
	}
	for name, want := range map[string]string{
		"max_prepared_transactions":       "10",
		"shared_preload_libraries":        "pg_textsearch",
		"pg_textsearch.compress_segments": "off",
	} {
		if got, ok := setting(name); !ok || got != want {
			t.Errorf("postgresCommand sets %s to %q (set: %t), want %q", name, got, ok, want)
		}
	}
}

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
