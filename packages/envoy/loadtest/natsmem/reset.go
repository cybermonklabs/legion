package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// resetPoll is how often a reset reads the acknowledgements and the restarted servers' /jsz.
const resetPoll = 100 * time.Millisecond

// resetServers replaces every server with a fresh one and proves the fresh cluster is at the idle
// reading before the next experiment. The handshake with the process that runs the servers is a
// pair of private files beside ResetFile: the rig closes its connection and atomically replaces
// ResetFile.req with the next sequence number (1, 2, ...) and a newline; that process writes the
// same number to ResetFile.ack.<i> once server i, in Config.Servers' order, runs again on an empty
// store. The rig then waits until every server's /jsz lists no stream and names one meta leader,
// connects again, refuses servers whose names or version differ from the first ones, and runs
// quiesce against the idle reading, whose second forced-GC reading it returns. Each wait is
// bounded by QuiesceTimeout, and refuses with what it last read.
func (r *rig) resetServers(ctx context.Context) ([]Reading, error) {
	seq := strconv.Itoa(r.resets + 1)
	// An acknowledgement that already holds this number is a previous run's, and would pass for
	// a reset that never happened.
	for i := range r.cfg.Servers {
		got, err := r.resetAck(i)
		if err != nil {
			return nil, err
		}
		if got == seq {
			return nil, fmt.Errorf("server %d's acknowledgement already holds reset %s before it was requested: remove the stale acknowledgement files", i, seq)
		}
	}
	if err := r.phase("reset-" + seq + "-start"); err != nil {
		return nil, err
	}
	r.nc.Close()
	r.resets++
	if err := writeAtomic(r.cfg.ResetFile+".req", []byte(seq+"\n")); err != nil {
		return nil, fmt.Errorf("request reset %s: %w", seq, err)
	}
	if err := r.pollUntil(ctx, "acknowledgement of reset "+seq, func(context.Context) (string, error) {
		var waiting []string
		for i := range r.cfg.Servers {
			got, err := r.resetAck(i)
			if err != nil {
				return "", err
			}
			if got != seq {
				waiting = append(waiting, fmt.Sprintf("server %d acknowledged %q", i, got))
			}
		}
		return strings.Join(waiting, "; "), nil
	}); err != nil {
		return nil, err
	}
	if err := r.pollUntil(ctx, "fresh cluster after reset "+seq, func(ctx context.Context) (string, error) {
		return r.freshCluster(ctx), nil
	}); err != nil {
		return nil, err
	}
	if err := r.connect(); err != nil {
		return nil, err
	}
	names := slices.Clone(r.names)
	version, err := r.identify(ctx)
	if err != nil {
		return nil, err
	}
	if version != r.version || !slices.Equal(r.names, names) {
		return nil, fmt.Errorf("the fresh servers are %v at %s, not %v at %s", r.names, version, names, r.version)
	}
	fresh, err := r.quiesce(ctx, nil, r.idleRead)
	if err != nil {
		return nil, fmt.Errorf("fresh servers at idle: %w", err)
	}
	return fresh, r.phase("reset-" + seq + "-end")
}

// resetAck is server i's acknowledgement file's sequence number, "" while it has none.
func (r *rig) resetAck(i int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("%s.ack.%d", r.cfg.ResetFile, i))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read server %d's reset acknowledgement: %w", i, err)
	}
	return strings.TrimSpace(string(data)), nil
}

// freshCluster is why the restarted cluster cannot be measured yet, or "" once every server
// answers /jsz with no stream and all of them name the same meta leader. A server that does not
// answer yet is a reason, not an error: it may still be starting.
func (r *rig) freshCluster(ctx context.Context) string {
	leader := ""
	for _, server := range r.cfg.Servers {
		address := strings.TrimRight(server.MonitorURL, "/") + "/jsz"
		body, err := r.get(ctx, address)
		if err != nil {
			return err.Error()
		}
		var listed jsz
		if err := json.Unmarshal(body, &listed); err != nil {
			return fmt.Sprintf("read %s: %v", address, err)
		}
		switch {
		case listed.Streams != 0:
			return fmt.Sprintf("%s lists %d streams", address, listed.Streams)
		case listed.Meta == nil || listed.Meta.Leader == "":
			return fmt.Sprintf("%s names no meta leader", address)
		case leader != "" && listed.Meta.Leader != leader:
			return fmt.Sprintf("the servers name different meta leaders, %s and %s", leader, listed.Meta.Leader)
		}
		leader = listed.Meta.Leader
	}
	return ""
}

// pollUntil reads check every resetPoll until it gives no reason, and refuses with the last reason
// at QuiesceTimeout. An error from check ends the wait at once.
func (r *rig) pollUntil(ctx context.Context, what string, check func(context.Context) (string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.QuiesceTimeout)
	defer cancel()
	for {
		reason, err := check(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if reason == "" {
			return nil
		}
		if err := wait(ctx, resetPoll); err != nil {
			return fmt.Errorf("%s: %w; last: %s", what, err, reason)
		}
	}
}

// writeAtomic replaces path with data through a private temporary file beside it, so a reader
// sees the old content or all of the new.
func writeAtomic(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return nil
}
