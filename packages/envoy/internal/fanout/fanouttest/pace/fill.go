package pace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// FilledMailboxes start a run on stores that a filling wrote: old mail and a row for each session, of which
// only the newest bytes are in the servers' machines' memory.
const FilledMailboxes = "filled"

const fillWithin = 40 * time.Minute

const (
	voidFillings = 2
	dropsAgain   = 3
)

const readAfterWithin = time.Minute

func planFilling(cfg Config, w *fanouttest.Window) (*fanouttest.Filling, error) {
	if cfg.Arrangement.Short {
		whole, err := fanouttest.ArrangementOf(cfg.Arrangement.Name)
		if err != nil {
			return nil, err
		}
		if w, err = readWindow(cfg.Replay, whole); err != nil {
			return nil, err
		}
	}
	file, err := os.Open(cfg.Replay)
	if err != nil {
		return nil, err
	}
	day, err := fanouttest.ReadDayCopies(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("read the copies of the staged day: %w", err)
	}
	return fanouttest.PlanFilling(w, day, *cfg.Fill)
}

func (r *Result) fill(ctx context.Context, sets *fanouttest.Sets, filling *fanouttest.Filling) (*fanouttest.Filled, error) {
	filled, leads, err := filling.Write(ctx, sets, r.Servers.Leads.Server, r.Servers.Leads.Made, r.Filling)
	r.Servers.Leads.Filled = &leads
	if err != nil {
		return nil, err
	}
	select {
	case <-time.After(filling.Config.Rest):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return filled, r.drop(ctx, sets.Mailboxes, filled)
}

func (r *Result) drop(ctx context.Context, rig *fanouttest.Rig, filled *fanouttest.Filled) error {
	began := time.Now()
	if err := rig.DropCache(ctx, r.Filling.Config.Newest); err != nil {
		return fmt.Errorf("drop the old blocks from the caches: %w", err)
	}
	r.Filling.Drops++
	r.Filling.Steps = append(r.Filling.Steps, fanouttest.FillStep{Name: "drop from the caches", Seconds: time.Since(began).Seconds()})
	reading, err := rig.ReadCache(ctx, r.Filling.Config.Newest, filled)
	r.Filling.Dropped = &reading
	return err
}

func (r *Result) awaitCold(ctx context.Context, rig *fanouttest.Rig, filled *fanouttest.Filled) error {
	for {
		reading, err := rig.ReadCache(ctx, r.Filling.Config.Newest, filled)
		if err != nil {
			return err
		}
		r.Filling.Play = &reading
		over := reading.OverShare()
		if over == "" {
			return nil
		}
		if r.Filling.Drops > dropsAgain {
			return fmt.Errorf("nothing is played: after %d drops %s, over %.0f%%", r.Filling.Drops, over, 100*fanouttest.OldCachedShare)
		}
		if err := r.drop(ctx, rig, filled); err != nil {
			return err
		}
	}
}

func fillSummary(f *fanouttest.FillRecord, line func(string, ...any)) {
	if f == nil {
		return
	}
	c := f.Config
	between := "sizes drawn from the day's"
	if c.Between > 0 {
		between = fmt.Sprintf("%d bytes each between the last ones", c.Between)
	}
	line("filling with the seed %d: %d copies, %d MiB in %s, bodies of %s; %d rows, %d of them written twice, %d MiB in %s (a row takes %.0f bytes on average, the largest %d)",
		c.Seed, f.Copies, f.MailboxBytes>>20, native.MailboxStream, between, f.Rows, f.Replaced, f.BucketBytes>>20, native.FanoutBucket, f.RowBytes, f.LargestRow)
	line("  sessions by where their newest filled copy lies: %d %s, %d %s (at most %d in one block), %d %s, %d %s", f.Sessions[fanouttest.OldLead], fanouttest.OldLead, f.Sessions[fanouttest.OldWindow], fanouttest.OldWindow, f.PerBlock,
		f.Sessions[fanouttest.Recent], fanouttest.Recent, f.Sessions[fanouttest.Anywhere], fanouttest.Anywhere)
	var steps []string
	for _, s := range f.Steps {
		steps = append(steps, fmt.Sprintf("%s %.1f s", s.Name, s.Seconds))
	}
	line("  took: %s", strings.Join(steps, ", "))
	for _, void := range f.Void {
		line("  a filling before it was void: %s", void)
	}
	line("  %d sessions got their first copy of the run in the window and as a quiet one; their newest filled copies lie in %d old blocks", f.OldSessions, f.OldBlocks)
	if f.OldBlocksRead != nil {
		line("  of these blocks %s had read %d by the replica's end: more than half of the file was in its machine's file cache", f.After.Server, *f.OldBlocksRead)
	} else {
		line("  the record does not say how many of these blocks the server that led %s had read by the replica's end", native.MailboxStream)
	}
	for _, at := range []struct {
		when    string
		reading *fanouttest.CacheReading
	}{{"after the last drop", f.Dropped}, {"before the first message", f.Play}, {"at the window's start", f.Window}} {
		if at.reading == nil {
			continue
		}
		line("  in the file caches %s, after %d drops, read in %.2f s:", at.when, f.Drops, at.reading.Seconds)
		for i, streams := range at.reading.Servers {
			for _, s := range streams {
				line("    n%d %-24s %d blocks (largest %d bytes), %d MiB: of the old %d MiB %.3f%% in %d of %d blocks, of the newest %d MiB %d MiB%s; its Raft log %d blocks, %d MiB, of which %d MiB",
					i+1, s.Stream, s.Blocks, s.LargestBlock, s.Bytes>>20, s.Old>>20, 100*s.Share(), s.OldBlocksCached, s.OldBlocks, (s.Bytes-s.Old)>>20, s.NewCached>>20, regions(s), s.RaftBlocks, s.Raft.Bytes>>20, s.Raft.Cached>>20)
			}
		}
	}
}

func regions(s fanouttest.StreamCache) string {
	var each []string
	for _, place := range []fanouttest.FillPlace{fanouttest.OldLead, fanouttest.OldWindow, fanouttest.Recent} {
		if of, ok := s.Regions[place]; ok {
			each = append(each, fmt.Sprintf("%s %d of %d KiB", place, of.Cached>>10, of.Bytes>>10))
		}
	}
	if len(each) == 0 {
		return ""
	}
	return " (" + strings.Join(each, "; ") + ")"
}

func (r *Result) readAfter(ctx context.Context, rig *fanouttest.Rig) {
	if r.Filling == nil || r.Servers.Leads.End == nil {
		return
	}
	reading, stop := context.WithTimeout(ctx, readAfterWithin)
	defer stop()
	if blocks, err := rig.ReadMailboxBlocks(reading, r.Servers.Leads.mailboxLeader()); err == nil {
		r.Filling.After = blocks
	}
}
