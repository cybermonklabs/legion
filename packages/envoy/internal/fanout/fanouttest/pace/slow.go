package pace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
)

// Slowed is which servers had each synced write wait for By on purpose before it started, from when until
// when, and how long the timed writes took on each server's disk once that began and before it ended.
type Slowed struct {
	Servers []string               `json:"servers"`
	By      time.Duration          `json:"by"`
	From    time.Time              `json:"from,omitzero"`
	Until   time.Time              `json:"until,omitzero"`
	Before  []fanouttest.SyncTimes `json:"before,omitempty"`
	After   []fanouttest.SyncTimes `json:"after,omitempty"`
}

func (s *Servers) fastOnes(times []fanouttest.SyncTimes) string {
	var fast []string
	for i := range 3 {
		if name := s.name(i); slices.Contains(s.Slowed.Servers, name) && (i >= len(times) || times[i].Syncs == 0 || times[i].Median < s.Slowed.By.Seconds()) {
			fast = append(fast, name)
		}
	}
	return strings.Join(fast, " and ")
}

func (s *Servers) slow(ctx context.Context, rig *fanouttest.Rig, check fanouttest.Steady) error {
	if s.Slowed == nil {
		return nil
	}
	if err := rig.Slow(ctx, s.Slowed.By); err != nil {
		return fmt.Errorf("slow the servers: %w", err)
	}
	s.Slowed.From = time.Now()
	var err error
	if s.Slowed.Before, err = rig.TimeWrites(ctx, check); err != nil {
		return err
	}
	if fast := s.fastOnes(s.Slowed.Before); fast != "" {
		return fmt.Errorf("the synced writes of %s were to take at least %s, and took %s", fast, s.Slowed.By, eachDisk(s.Slowed.Before))
	}
	return nil
}

// endSlow times the writes once more before it ends the waits. A run that was told to stop has no time for that.
func (s *Servers) endSlow(ctx context.Context, rig *fanouttest.Rig, check fanouttest.Steady) error {
	if s.Slowed == nil {
		return nil
	}
	after, stop := context.WithTimeout(context.WithoutCancel(ctx), check.Window+startWithin)
	defer stop()
	var err error
	if ctx.Err() == nil {
		s.Slowed.After, err = rig.TimeWrites(after, check)
	}
	s.Slowed.Until = time.Now()
	return errors.Join(err, rig.Slow(after, 0))
}

func (s *Servers) notShownSlow() []string {
	if s.Slowed == nil {
		return nil
	}
	var window []fanouttest.SyncTimes
	for _, disk := range s.Disks {
		window = append(window, disk.Syncs)
	}
	var not []string
	for _, at := range []struct {
		when  string
		times []fanouttest.SyncTimes
	}{{"before the first message", s.Slowed.Before}, {"in the window", window}, {"after the window", s.Slowed.After}} {
		if fast := s.fastOnes(at.times); fast != "" {
			not = append(not, fmt.Sprintf("the record does not show that the synced writes of %s took at least %s %s", fast, s.Slowed.By, at.when))
		}
	}
	return not
}

func (s *Servers) slowedSummary(line func(string, ...any)) {
	if s.Slowed == nil {
		return
	}
	servers, until := strings.Join(s.Slowed.Servers, " and "), "the run's end"
	if s.Slowed.From.IsZero() {
		line("%s: to be slowed by %s, which never began", servers, s.Slowed.By)
		return
	}
	if !s.Slowed.Until.IsZero() {
		until = s.Slowed.Until.Format("15:04:05")
	}
	line("SLOWED ON PURPOSE: %s, whose synced writes each waited %s before they started, from %s until %s", servers, s.Slowed.By, s.Slowed.From.Format("15:04:05"), until)
	line("  a synced write of 4 KiB took, once that began: %s", eachDisk(s.Slowed.Before))
	line("  and after the window: %s", eachDisk(s.Slowed.After))
}
