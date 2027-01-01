//go:build testhooks

package store

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The job's lock watch reads once a minute what a build waits for, though the build's own lock
// bound is days away, and the job names each session in the way once: the build of a_k waits for
// two open transactions, one after the other, and the log holds one line for the first over three
// readings and one for the second, which a first reading alone would never show.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the job's lines.
func TestTheJobNamesEachSessionThatHoldsItsBuildUpOnce(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := testwait.Context(t)
	store, _ := owedStore(t, map[string]string{
		"0001_a.up.sql":   "create table a (k integer); insert into a select generate_series(1, 10)",
		"0002_a_k.up.sql": markedSQL("a_k", "a (k)"),
	})
	fake := clocktest.New(time.Unix(0, 0).UTC())
	store.locking.Clock = fake
	ends := map[uint32]func() error{}
	for range 2 {
		end, pid := holdSnapshot(t, store)
		ends[pid] = end
	}
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	builder := waitForBuild(t, store, "a", "waiting for old snapshots")
	heldBy := func() uint32 {
		return testwait.Until(t, "the build of a_k to wait for one of the open transactions", func() (uint32, bool) {
			var pid uint32
			err := store.Pool.QueryRow(ctx, "select b from unnest(pg_blocking_pids($1)) b", builder).Scan(&pid)
			return pid, err == nil && ends[pid] != nil
		})
	}
	readings := func(n int) {
		for range n {
			at := fake.Now().Add(time.Minute)
			fake.AwaitArmedAt(t, "the lock watch's next reading, one minute on", at)
			fake.Set(at)
		}
		fake.AwaitArmedAt(t, "the lock watch to have read", fake.Now().Add(time.Minute))
	}
	for named := range 2 {
		pid := heldBy()
		readings(3)
		lines := loggedLines(records, owedIndexHeldUpLine)
		if len(lines) != named+1 {
			t.Fatalf("after three readings behind pid %d the log holds %d lines reading %q, want %d", pid, len(lines), owedIndexHeldUpLine, named+1)
		}
		stepLine(t, lines[named], "0002_a_k", "public.a_k", "public.a")
		if got := uint32(loggedAttr(t, lines[named], "pid").Uint64()); got != pid {
			t.Errorf("line %d names pid %d, want %d, which the build waits for", named+1, got, pid)
		}
		if level, mode := lines[named].Level, loggedAttr(t, lines[named], "mode").String(); level != slog.LevelInfo || mode != "ShareLock" {
			t.Errorf("line %d is at %s for the lock mode %q, want INFO and ShareLock, in which a build waits for a transaction's end", named+1, level, mode)
		}
		holder := regexp.MustCompile(fmt.Sprintf(`^pid %d \(user [^,]+, application "[^"]*", idle in transaction, transaction open [^,]+\)$`, pid))
		if got := loggedAttr(t, lines[named], "holder").String(); !holder.MatchString(got) {
			t.Errorf("line %d names the holder %q, want its pid, user, application, state and transaction age alone", named+1, got)
		}
		lines[named].Attrs(func(attr slog.Attr) bool {
			if strings.Contains(attr.Value.String(), "select 1") {
				t.Errorf("line %d holds the holder's query in %s", named+1, attr.Key)
			}
			return true
		})
		if err := ends[pid](); err != nil {
			t.Fatal(err)
		}
		delete(ends, pid)
	}
	if got := testwait.Receive(t, "the job's build once both transactions ended", answered); got.err != nil || len(got.built) != 1 {
		t.Errorf("the job answered %q, %v once both transactions ended; want a_k built", got.built, got.err)
	}
}
