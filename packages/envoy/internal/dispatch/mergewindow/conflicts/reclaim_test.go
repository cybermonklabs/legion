package conflicts_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type answeredRequest struct {
	res conflicts.Response
	err error
}

type fillableVolume struct{ full atomic.Bool }

func (v *fillableVolume) handler(gitDir, origin string, parallel int) http.Handler {
	h := conflicts.NewDiskGuardedHandler(gitDir, origin, parallel)
	conflicts.SetGitVolumeStat(h, func(_ string, volume *syscall.Statfs_t) error {
		volume.Blocks, volume.Bavail, volume.Bsize = 100, 90, 4096
		if v.full.Load() {
			volume.Bavail = 1
		}
		return nil
	})
	return h
}

type stalledWorker struct {
	origin  *mergewindowtest.StallingOrigin
	handler http.Handler
	client  *conflicts.Client
	clone   string
	bases   []string
	stalled string
	heads   []string
	cancel  context.CancelFunc
	held    chan answeredRequest
}

func newStalledWorker(t *testing.T, newHandler func(gitDir, origin string, parallel int) http.Handler) *stalledWorker {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	w := &stalledWorker{held: make(chan answeredRequest, 1)}
	base := o.Commit(t, work, main, "edit s9", map[string]string{"s.txt": bodyLines("s", map[int]string{9: "s9 base"})})
	w.bases = append(w.bases, base)
	for _, name := range []string{"base2", "base3"} {
		base = o.Commit(t, work, base, "add "+name, map[string]string{name + ".txt": name + "\n"})
		w.bases = append(w.bases, base)
	}
	w.stalled = o.Commit(t, work, main, "edit s1", map[string]string{"s.txt": bodyLines("s", map[int]string{1: "s1 head"})})
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		w.heads = append(w.heads, o.Commit(t, work, main, "add "+name, map[string]string{name + ".txt": name + "\n"}))
	}
	w.origin = o.ServeStalling(t)
	gitDir := t.TempDir()
	w.clone = filepath.Join(gitDir, "o", "r")
	w.handler = newHandler(gitDir, w.origin.URL, 4)
	server := httptest.NewServer(w.handler)
	t.Cleanup(server.Close)
	t.Cleanup(func() { conflicts.WaitMaintenance(w.handler) })
	w.client = conflicts.NewClient(server.URL, server.Client())

	fetchSmallPacks(t, o, w.client, w.bases[0], 2)
	holding := w.origin.HoldOnce(o.Git(t, work, "rev-parse", w.stalled+":s.txt"))
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	w.cancel = cancel
	go func() {
		res, err := w.client.Conflicts(ctx, conflicts.Request{Repo: "o/r", Base: w.bases[0], Questions: []conflicts.Question{{Head: w.stalled, Protected: w.heads[0]}}})
		w.held <- answeredRequest{res, err}
	}()
	testwait.Receive(t, "the origin holding the first base's lazy fetch", holding)
	return w
}

func (w *stalledWorker) restart(t *testing.T) {
	t.Helper()
	w.handler = conflicts.NewHandler(filepath.Dir(filepath.Dir(w.clone)), w.origin.URL, 4)
	server := httptest.NewServer(w.handler)
	t.Cleanup(server.Close)
	t.Cleanup(func() { conflicts.WaitMaintenance(w.handler) })
	w.client = conflicts.NewClient(server.URL, server.Client())
}

func (w *stalledWorker) ask(t *testing.T, base, head, protected string) conflicts.Answer {
	t.Helper()
	asked := make(chan answeredRequest, 1)
	go func() {
		res, err := w.client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{{Head: head, Protected: protected}}})
		asked <- answeredRequest{res, err}
	}()
	got := testwait.Receive(t, "the answer to a question that needs no stalled fetch", asked)
	if got.err != nil {
		t.Fatal(got.err)
	}
	return got.res.Answers[0]
}

func (w *stalledWorker) wantClean(t *testing.T, base, head, protected string) {
	t.Helper()
	if a := w.ask(t, base, head, protected); a.Verdict != conflicts.VerdictClean {
		t.Fatalf("a question at base %s: %+v, want clean", base, a)
	}
}

func (w *stalledWorker) wantRefused(t *testing.T) {
	t.Helper()
	if a := w.ask(t, w.bases[1], w.heads[2], w.heads[4]); a.Verdict != conflicts.VerdictError || !strings.Contains(a.Error, "git disk pressure") {
		t.Fatalf("a question on a full volume: %+v, want a disk-pressure refusal", a)
	}
}

func (w *stalledWorker) startPass(t *testing.T) {
	t.Helper()
	if err := conflicts.MaintainAfter(w.handler, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	base := w.bases[0]
	res, err := w.client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Answers[0].Error != "" {
		t.Fatalf("the forward-merge answer that starts the pass: %+v", res.Answers[0])
	}
}

func (w *stalledWorker) release(t *testing.T) {
	t.Helper()
	w.origin.Release()
	got := testwait.Receive(t, "the stalled question's answer once the origin serves its blob", w.held)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if a := got.res.Answers[0]; a.Verdict != conflicts.VerdictClean {
		t.Fatalf("the stalled question once the origin serves its blob: %+v, want clean", a)
	}
}

func (w *stalledWorker) sweeps(t *testing.T) int {
	t.Helper()
	return count(t, filepath.Join(w.clone, "maintenance-trash"), "base-*")
}

func (w *stalledWorker) packs(t *testing.T) []string {
	t.Helper()
	packs, err := filepath.Glob(filepath.Join(w.clone, "objects", "pack", "pack-*.pack"))
	if err != nil {
		t.Fatal(err)
	}
	return packs
}

func (w *stalledWorker) owedPacks(t *testing.T) []string {
	t.Helper()
	owed := conflicts.OwedPacks(t, w.handler, "o/r")
	if len(owed) < 2 {
		t.Fatalf("packs owed a deletion: %v, want the two or more that the pass rolled up", owed)
	}
	for _, pack := range owed {
		if !slices.Contains(w.packs(t), pack) {
			t.Fatalf("%s is gone while the stalled question may still read it", pack)
		}
	}
	return owed
}

func (w *stalledWorker) wantGone(t *testing.T, owed []string) {
	t.Helper()
	for _, pack := range w.packs(t) {
		if slices.Contains(owed, pack) {
			t.Fatalf("%s is left, want every owed pack gone: %v", pack, owed)
		}
	}
}

func (w *stalledWorker) stats(t *testing.T) conflicts.RepositoryStats {
	t.Helper()
	st, ok := conflicts.Stats(w.handler, "o/r")
	if !ok {
		t.Fatal("Stats has no o/r")
	}
	return st
}

// TestABaseMoveDoesNotWaitForAStalledFetch: while the origin holds a lazy fetch at one base, two
// newer bases are recorded and questions at each of the three are answered, and nothing that the
// held question can read is deleted. Once it ends, one sweep clears what both moves left.
func TestABaseMoveDoesNotWaitForAStalledFetch(t *testing.T) {
	t.Parallel()
	w := newStalledWorker(t, conflicts.NewHandler)
	w.wantClean(t, w.bases[1], w.heads[0], w.heads[1])
	w.wantClean(t, w.bases[0], w.heads[1], w.heads[2])
	w.wantClean(t, w.bases[2], w.heads[0], w.heads[1])
	if got := conflicts.RecordedBase(t, w.handler, "o/r"); got != w.bases[2] {
		t.Fatalf("the recorded base is %s, want the newest, %s", got, w.bases[2])
	}
	if n := w.sweeps(t); n != 0 {
		t.Fatalf("%d sweeps while a question still reads the store, want none", n)
	}
	select {
	case got := <-w.held:
		t.Fatalf("the stalled question ended while the origin held its fetch: %+v", got)
	default:
	}

	w.release(t)
	if n := w.sweeps(t); n != 1 {
		t.Fatalf("%d sweeps once the stalled question ended, want the one that both moves owed", n)
	}
	moves := w.stats(t).BaseMoves
	if len(moves) != 3 {
		t.Fatalf("base moves %+v, want one for each base", moves)
	}
	for _, m := range moves {
		if m.Error != "" {
			t.Fatalf("base move %+v, want no error", m)
		}
	}
	w.wantClean(t, w.bases[2], w.stalled, w.heads[3])
	w.wantClean(t, w.bases[0], w.stalled, w.heads[4])
}

// TestAnOwedSweepRunsOnceACanceledQuestionLeaves: the question that keeps a base move's sweep
// waiting is canceled and no other question follows, and the sweep still runs.
//
//nolint:paralleltest // it sets the package variable gitWaitDelay.
func TestAnOwedSweepRunsOnceACanceledQuestionLeaves(t *testing.T) {
	conflicts.SetGitWaitDelay(t, 100*time.Millisecond)
	w := newStalledWorker(t, conflicts.NewHandler)
	w.wantClean(t, w.bases[1], w.heads[0], w.heads[1])
	if n := w.sweeps(t); n != 0 {
		t.Fatalf("%d sweeps while a question still reads the store, want none", n)
	}
	w.cancel()
	testwait.Eventually(t, "the sweep that the canceled question held off", func() bool { return w.sweeps(t) == 1 })
}

// TestAPassLeavesPacksToAStalledFetchBelowItsLimits: a pass that a stalled question would hold up
// ends without waiting, with the packs it rolled up in place. The stalled question deletes them as
// it ends, with no later request or pass, except one that git has marked to keep.
func TestAPassLeavesPacksToAStalledFetchBelowItsLimits(t *testing.T) {
	t.Parallel()
	w := newStalledWorker(t, conflicts.NewHandler)
	before := w.packs(t)
	w.startPass(t)
	testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	if passes := w.stats(t).Maintenance; len(passes) != 1 || passes[0].Error != "" || passes[0].HeldSeconds != 0 {
		t.Fatalf("maintenance passes %+v, want one that held no question off", passes)
	}
	if n := len(w.packs(t)); n != len(before)+1 {
		t.Fatalf("%d packs while a question may still read them, want the %d before the pass and its roll-up", n, len(before))
	}
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[1])
	owed := w.owedPacks(t)
	keep := strings.TrimSuffix(owed[0], ".pack") + ".keep"
	if err := os.WriteFile(keep, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	w.release(t)
	w.wantGone(t, owed[1:])
	if !slices.Contains(w.packs(t), owed[0]) {
		t.Fatalf("%s is gone, want it left while %s stands", owed[0], keep)
	}
	passes := w.stats(t).Maintenance
	if len(passes) != 1 || passes[0].Error != "" || passes[0].HeldSeconds == 0 {
		t.Fatalf("maintenance passes %+v, want the one pass, with the time its deferred deletion held", passes)
	}
	if n := count(t, filepath.Join(w.clone, "maintenance-trash"), "*"); n != 0 {
		t.Fatalf("%d entries of trash after the deferred deletion, want none", n)
	}
}

// TestARunningPassKeepsTheOwedPacks: the stalled question ends while a second pass is about to write
// its roll-up. The owed packs stay until that pass ends, and go then, though it failed.
//
//nolint:paralleltest // it replaces the package's repackPause.
func TestARunningPassKeepsTheOwedPacks(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	w.startPass(t)
	testwait.Returns(t, "the first pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	owed := w.owedPacks(t)
	reached, resume := conflicts.PauseRepack(t)
	w.startPass(t)
	testwait.Receive(t, "the second pass, about to write its roll-up", reached)
	listed := w.packs(t)
	w.release(t)
	if after := w.packs(t); !slices.Equal(after, listed) {
		t.Fatalf("packs while a pass runs: %v, want all of %v", after, listed)
	}

	trash := filepath.Join(w.clone, "maintenance-trash")
	if err := os.Rename(trash, filepath.Join(t.TempDir(), "trash")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trash, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	resume()
	conflicts.WaitMaintenance(w.handler)
	passes := w.stats(t).Maintenance
	if len(passes) != 2 || passes[0].Error != "" || passes[1].Error == "" {
		t.Fatalf("maintenance passes %+v, want the first with no error and the second failed", passes)
	}
	w.wantGone(t, owed)
}

// TestAPartlyDeletedPackStaysOwed: one file of an owed pack cannot be deleted. The pack stays owed
// though its .pack file is gone, each later question to end tries again, and the first one that finds
// the file deletable settles the debt.
//
//nolint:paralleltest // it replaces the package's packFileFault.
func TestAPartlyDeletedPackStaysOwed(t *testing.T) {
	for _, ext := range []string{".idx", ".promisor"} {
		t.Run(ext, func(t *testing.T) {
			w := newStalledWorker(t, conflicts.NewHandler)
			w.startPass(t)
			testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
			owed := w.owedPacks(t)
			stuck := strings.TrimSuffix(owed[0], ".pack") + ext
			restore := conflicts.FailRemovePackFile(t, errors.New("planted removal fault of "+ext), stuck)
			stillOwed := func(try string) string {
				t.Helper()
				w.wantGone(t, owed)
				if left := conflicts.OwedPacks(t, w.handler, "o/r"); !slices.Equal(left, owed[:1]) {
					t.Fatalf("packs owed a deletion after the %s try: %v, want %v", try, left, owed[:1])
				}
				passes := w.stats(t).Maintenance
				if len(passes) != 1 || !strings.Contains(passes[0].Error, "planted removal fault") {
					t.Fatalf("maintenance passes after the %s try %+v, want the one pass with the fault", try, passes)
				}
				return passes[0].Error
			}

			w.release(t)
			first := stillOwed("first")
			w.wantClean(t, w.bases[0], w.heads[2], w.heads[1])
			if second := stillOwed("second"); second != first {
				t.Fatalf("the pass's error after a second try %q, want it as it was, %q", second, first)
			}

			restore()
			w.wantClean(t, w.bases[0], w.heads[2], w.heads[3])
			if left := conflicts.OwedPacks(t, w.handler, "o/r"); len(left) != 0 {
				t.Fatalf("packs owed a deletion once %s can go: %v, want none", stuck, left)
			}
			if _, err := os.Stat(stuck); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stat %s = %v, want it gone", stuck, err)
			}
			checkDrained(t, w.clone)
		})
	}
}

// TestTrashThatCannotBeDeletedStaysOwed: a pass, or the question that deletes its packs, moves files
// into a folder that it cannot delete. The folder stays owed, each later question to end tries that
// one again, and the first that can delete it settles the debt with no later pass.
//
//nolint:paralleltest // it replaces the package's removeAll.
func TestTrashThatCannotBeDeletedStaysOwed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		inPass bool
	}{{"the pass's folder", true}, {"the question's folder", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newStalledWorker(t, conflicts.NewHandler)
			var restore func()
			fail := func() { restore = conflicts.FailRemoveAll(t, errors.New("planted folder fault")) }
			if tc.inPass {
				fail()
			}
			w.startPass(t)
			testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
			if !tc.inPass {
				fail()
			}
			owed := w.owedPacks(t)
			w.release(t)
			for _, head := range w.heads[2:4] {
				w.wantClean(t, w.bases[0], head, w.heads[1])
				if n := count(t, filepath.Join(w.clone, "maintenance-trash"), "*"); n != 1 {
					t.Fatalf("%d folders of trash while none can be deleted, want the one that is owed", n)
				}
			}
			w.wantGone(t, owed)
			restore()
			w.wantClean(t, w.bases[0], w.heads[4], w.heads[1])
			checkDrained(t, w.clone)
			if passes := w.stats(t).Maintenance; len(passes) != 1 || !strings.Contains(passes[0].Error, "planted folder fault") {
				t.Fatalf("maintenance passes %+v, want the one pass with the fault", passes)
			}
		})
	}
}

// TestAPassThatCannotCollectOwedTrashLeavesItOwed: one pass cannot delete its folder of trash, and the
// next cannot take that folder over but finishes its own cleanup. The folder stays owed, and the next
// question to end deletes it.
//
//nolint:paralleltest // it replaces the package's removeAll and moveTrash.
func TestAPassThatCannotCollectOwedTrashLeavesItOwed(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	w.release(t)
	trash := filepath.Join(w.clone, "maintenance-trash")
	restoreAll := conflicts.FailRemoveAll(t, errors.New("planted folder fault"))
	w.startPass(t)
	conflicts.WaitMaintenance(w.handler)
	folders, err := filepath.Glob(filepath.Join(trash, "*"))
	if err != nil || len(folders) != 1 {
		t.Fatalf("folders of trash after the first pass: %v, %v, want the one it could not delete", folders, err)
	}
	restoreAll()
	restore := conflicts.FailRemoveAll(t, errors.New("planted folder fault"), folders[0])
	move := conflicts.FailMoveTrash(t, errors.New("planted move fault"))
	w.startPass(t)
	conflicts.WaitMaintenance(w.handler)
	if passes := w.stats(t).Maintenance; len(passes) != 2 || !strings.Contains(passes[1].Error, "planted move fault") {
		t.Fatalf("maintenance passes %+v, want a second one that could not take the folder over", passes)
	}
	if after, err := filepath.Glob(filepath.Join(trash, "*")); err != nil || !slices.Equal(after, folders) {
		t.Fatalf("folders of trash after the second pass: %v, %v, want only %v", after, err, folders)
	}
	move()
	restore()
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[1])
	checkDrained(t, w.clone)
}

// TestARestartedWorkerDeletesAnIndexWithoutItsPack: a worker stops while an owed pack has lost its
// .pack file and kept its .idx file. The next worker's pass deletes that file, and keeps the one a
// .keep file marks.
//
//nolint:paralleltest // it replaces the package's packFileFault.
func TestARestartedWorkerDeletesAnIndexWithoutItsPack(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	w.startPass(t)
	testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	owed := w.owedPacks(t)
	slices.Sort(owed)
	orphan := strings.TrimSuffix(owed[0], ".pack") + ".idx"
	kept := strings.TrimSuffix(owed[1], ".pack") + ".idx"
	restore := conflicts.FailRemovePackFile(t, errors.New("planted removal fault"), orphan, kept)
	w.release(t)
	w.wantGone(t, owed[:2])
	restore()

	w.restart(t)
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[1])
	if err := os.WriteFile(strings.TrimSuffix(kept, ".idx")+".keep", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.startPass(t)
	conflicts.WaitMaintenance(w.handler)
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the index without its pack after the next worker's pass = %v, want it gone", err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("stat of the kept index after the next worker's pass: %v, want it in place", err)
	}
	checkDrained(t, w.clone)
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[3])
}

// TestALeftoverFileFoundUnderAStalledFetchGoesWhenItEnds: a killed git left a temporary pack file. A
// pass that adds no roll-up, because it finds no pack to roll up or because its roll-up fails, cannot
// delete the file while a question is stalled. The stalled question deletes it as it ends.
func TestALeftoverFileFoundUnderAStalledFetchGoesWhenItEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fails bool
	}{{"no pack to roll up", false}, {"a roll-up that fails", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newStalledWorker(t, conflicts.NewHandler)
			before := w.packs(t)
			if tc.fails {
				if err := os.WriteFile(filepath.Join(w.clone, "maintenance-trash"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			} else {
				for _, pack := range before {
					if err := os.WriteFile(strings.TrimSuffix(pack, ".pack")+".keep", nil, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			leftover := filepath.Join(w.clone, "objects", "pack", "tmp_pack_leftover")
			if err := os.WriteFile(leftover, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			w.startPass(t)
			testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
			if passes := w.stats(t).Maintenance; len(passes) != 1 || (passes[0].Error != "") != tc.fails {
				t.Fatalf("maintenance passes %+v, want one, failed %v", passes, tc.fails)
			}
			if after := w.packs(t); !slices.Equal(after, before) {
				t.Fatalf("packs after the pass: %v, want no roll-up beside %v", after, before)
			}
			if _, err := os.Stat(leftover); err != nil {
				t.Fatalf("stat of the leftover file while the question is stalled: %v, want it in place", err)
			}
			w.release(t)
			if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stat of the leftover file once the question ended = %v, want it gone", err)
			}
			checkDrained(t, w.clone)
		})
	}
}

// TestAnUnreadableStoreKeepsItsSweepOwed: the comparison store cannot be listed when a base move's
// sweep runs. The base move reports it and the sweep stays owed, and the next question to end runs it
// once the store can be read.
//
//nolint:paralleltest // it sets the package variable gitWaitDelay.
func TestAnUnreadableStoreKeepsItsSweepOwed(t *testing.T) {
	conflicts.SetGitWaitDelay(t, 100*time.Millisecond)
	w := newStalledWorker(t, conflicts.NewHandler)
	w.wantClean(t, w.bases[1], w.heads[0], w.heads[1])
	store := filepath.Join(w.clone, "comparison-objects")
	if err := os.Rename(store, store+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.cancel()
	testwait.Eventually(t, "the base move reporting the store it could not list", func() bool {
		moves := w.stats(t).BaseMoves
		return moves[len(moves)-1].Error != ""
	})
	if err := os.Remove(store); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(store+".aside", store); err != nil {
		t.Fatal(err)
	}
	w.wantClean(t, w.bases[1], w.heads[2], w.heads[3])
	if n := w.sweeps(t); n != 1 {
		t.Fatalf("%d sweeps once the store can be read again, want the owed one", n)
	}
}

// checkDrained reads the disk, not the worker's record of what it owes: no temporary or partly deleted
// pack is left without a .keep file, and no trash but what a base move sets aside for the next pass.
func checkDrained(t *testing.T, clone string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(clone, "objects", "pack"))
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]bool, len(entries))
	for _, e := range entries {
		files[e.Name()] = true
	}
	var left []string
	for name := range files {
		stem, _, _ := strings.Cut(name, ".")
		if !files[stem+".keep"] && (!files[stem+".pack"] || !files[stem+".idx"]) {
			left = append(left, name)
		}
	}
	trash := filepath.Join(clone, "maintenance-trash")
	if n, aside := count(t, trash, "*"), count(t, trash, "base-*"); n != aside {
		left = append(left, fmt.Sprintf("%d entries of trash", n-aside))
	}
	if len(left) != 0 {
		slices.Sort(left)
		t.Fatalf("the finished cleanup left %v in %s", left, clone)
	}
}

func heldObjects(packs map[string]clonePack) map[string]bool {
	held := map[string]bool{}
	for _, pack := range packs {
		maps.Copy(held, pack.objects)
	}
	return held
}

func checkHolds(t *testing.T, packs map[string]clonePack, want map[string]bool) {
	t.Helper()
	held := heldObjects(packs)
	lost := 0
	for object := range want {
		if !held[object] {
			lost++
		}
	}
	if lost != 0 {
		t.Fatalf("packs %v lack %d of the %d objects the clone held", slices.Sorted(maps.Keys(packs)), lost, len(want))
	}
}

// TestALaterRollUpKeepsWhatAPartlyDeletedPackHeld: an owed pack loses its .promisor file while its
// .idx and .pack files cannot be deleted, so git no longer calls it a promisor pack. A later pass
// rolls up the pack that took over its objects. The other packs of the clone still hold every object
// before the owed pack goes: git asked for one that no pack holds may never answer.
//
//nolint:paralleltest // it replaces the package's packFileFault.
func TestALaterRollUpKeepsWhatAPartlyDeletedPackHeld(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	packDir := filepath.Join(w.clone, "objects", "pack")
	before := clonePacks(t, packDir)
	w.startPass(t)
	testwait.Returns(t, "the first pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	firstRollUp := addedPacks(clonePacks(t, packDir), before)
	if len(firstRollUp) != 1 {
		t.Fatalf("the first pass added packs %v, want one", firstRollUp)
	}
	owed := w.owedPacks(t)
	stuck := strings.TrimSuffix(owed[0], ".pack")
	restore := conflicts.FailRemovePackFile(t, errors.New("planted removal fault"), stuck+".idx", owed[0])
	w.release(t)
	w.wantGone(t, owed[1:])
	if _, err := os.Stat(stuck + ".promisor"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat %s.promisor = %v, want it gone, so that git calls the pack no promisor pack", stuck, err)
	}

	for _, head := range w.heads[2:] {
		w.wantClean(t, w.bases[0], head, w.heads[1])
	}
	packs := clonePacks(t, packDir)
	want := heldObjects(packs)
	delete(packs, filepath.Base(stuck))
	if !rolledPacks(packs)[firstRollUp[0]] {
		t.Fatalf("the second pass's rule leaves the first roll-up %s alone, so this test cannot see it retired", firstRollUp[0])
	}
	w.startPass(t)
	conflicts.WaitMaintenance(w.handler)
	if _, err := os.Stat(filepath.Join(packDir, firstRollUp[0]+".pack")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the first roll-up after the second pass = %v, want it gone", err)
	}
	packs = clonePacks(t, packDir)
	delete(packs, filepath.Base(stuck))
	checkHolds(t, packs, want)

	restore()
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[3])
	if left := conflicts.OwedPacks(t, w.handler, "o/r"); len(left) != 0 {
		t.Fatalf("packs owed a deletion once their files can go: %v, want none", left)
	}
	checkDrained(t, w.clone)
	checkHolds(t, clonePacks(t, packDir), want)
}

// TestAPackKeptAsARollUpIsNoLongerOwed: a pass finds that the pack it wrote is already in place, as
// one that an earlier pass owes a deletion. The stalled question deletes the other owed packs as it
// ends and leaves that one.
func TestAPackKeptAsARollUpIsNoLongerOwed(t *testing.T) {
	t.Parallel()
	w := newStalledWorker(t, conflicts.NewHandler)
	w.startPass(t)
	testwait.Returns(t, "the pass while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	owed := w.owedPacks(t)
	conflicts.KeepAsRollUp(t, w.handler, "o/r", owed[0])
	w.release(t)
	w.wantGone(t, owed[1:])
	if !slices.Contains(w.packs(t), owed[0]) {
		t.Fatalf("%s is gone, want it left as a pass's roll-up", owed[0])
	}
	checkDrained(t, w.clone)
}

// TestAnIndexWithoutItsPackIsNoFinishedRollUp: a clone holds the .idx file of the pack its next pass
// writes and not the .pack file, as a deletion that failed partway leaves them. The pass still puts
// its pack in place before it deletes the ones it rolled up.
//
// A twin clone's pass gives the pack's name. git orders a roll-up by its packs' times, so both clones
// carry the same ones.
func TestAnIndexWithoutItsPackIsNoFinishedRollUp(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	var shas []string
	for _, name := range []string{"a", "b", "c"} {
		shas = append(shas, o.Commit(t, work, main, "add "+name, map[string]string{name + ".txt": name + "\n"}))
	}
	fetchedAt := time.Unix(1_700_000_000, 0)
	type clone struct {
		handler http.Handler
		packDir string
		forward func(sha string)
	}
	fetched := func() clone {
		gitDir := t.TempDir()
		h := conflicts.NewHandler(gitDir, o.URL(), 2)
		server := httptest.NewServer(h)
		t.Cleanup(server.Close)
		t.Cleanup(func() { conflicts.WaitMaintenance(h) })
		client := conflicts.NewClient(server.URL, server.Client())
		c := clone{handler: h, packDir: filepath.Join(gitDir, "o", "r", "objects", "pack")}
		c.forward = func(sha string) {
			t.Helper()
			res, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}})
			if err != nil {
				t.Fatal(err)
			}
			if res.Answers[0].Error != "" {
				t.Fatal(res.Answers[0].Error)
			}
		}
		for _, sha := range append([]string{main}, shas...) {
			c.forward(sha)
		}
		for stem := range clonePacks(t, c.packDir) {
			if err := os.Chtimes(filepath.Join(c.packDir, stem+".pack"), fetchedAt, fetchedAt); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	rollUp := func(c clone) string {
		t.Helper()
		before := clonePacks(t, c.packDir)
		if err := conflicts.MaintainAfter(c.handler, "o/r", 1); err != nil {
			t.Fatal(err)
		}
		c.forward(main)
		conflicts.WaitMaintenance(c.handler)
		added := addedPacks(clonePacks(t, c.packDir), before)
		if len(added) != 1 {
			t.Fatalf("the pass added packs %v, want one", added)
		}
		return added[0]
	}
	twin, c := fetched(), fetched()
	name := rollUp(twin)
	idx, err := os.ReadFile(filepath.Join(twin.packDir, name+".idx"))
	if err != nil {
		t.Fatal(err)
	}
	want := heldObjects(clonePacks(t, c.packDir))
	planted := filepath.Join(c.packDir, name+".idx")
	if err := os.WriteFile(planted, idx, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := conflicts.MaintainAfter(c.handler, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	c.forward(main)
	conflicts.WaitMaintenance(c.handler)
	if _, err := os.Stat(filepath.Join(c.packDir, name+".pack")); err != nil {
		t.Fatalf("the pass left %s with no pack beside it: %v", planted, err)
	}
	checkDrained(t, filepath.Dir(filepath.Dir(c.packDir)))
	checkHolds(t, clonePacks(t, c.packDir), want)
}

// TestAPassOverThePackLimitWaitsForItsReaders: over the limit, a pass waits for the stalled question
// and deletes the packs it rolled up itself.
//
//nolint:paralleltest // it sets the package's pack limits.
func TestAPassOverThePackLimitWaitsForItsReaders(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	conflicts.SetPackLimits(t, 1024, 1)
	before := w.packs(t)
	w.startPass(t)
	testwait.Eventually(t, "the pass waiting for the stalled question", func() bool { return conflicts.ObjectsWriterWaits(t, w.handler, "o/r") })
	w.release(t)
	conflicts.WaitMaintenance(w.handler)
	if after := w.packs(t); len(after) >= len(before) {
		t.Fatalf("%d packs after a pass over the limit, want fewer than the %d before it", len(after), len(before))
	}
}

// TestABaseMoveOverThePackLimitWaitsForItsReaders: over a limit, a base move waits for the stalled
// question and sweeps before it is done.
//
//nolint:paralleltest // it sets the package's pack limits.
func TestABaseMoveOverThePackLimitWaitsForItsReaders(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	w.wantClean(t, w.bases[0], w.heads[2], w.heads[3])
	conflicts.SetStoreCheckEvery(t, 0)
	conflicts.SetPackLimits(t, 1024, 1)
	moved := make(chan answeredRequest, 1)
	go func() {
		res, err := w.client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: w.bases[1], Questions: []conflicts.Question{{Head: w.heads[0], Protected: w.heads[1]}}})
		moved <- answeredRequest{res, err}
	}()
	testwait.Eventually(t, "the base move waiting for the stalled question", func() bool { return conflicts.ObjectsWriterWaits(t, w.handler, "o/r") })
	w.release(t)
	got := testwait.Receive(t, "the answer at the newer base", moved)
	if got.err != nil {
		t.Fatal(got.err)
	}
	if a := got.res.Answers[0]; a.Verdict != conflicts.VerdictClean {
		t.Fatalf("the question at the newer base: %+v, want clean", a)
	}
	if n := w.sweeps(t); n != 1 {
		t.Fatalf("%d sweeps after a base move over the limit, want 1", n)
	}
}

// TestADiskRefusalReclaimsWhatABaseMoveLeft: the volume fills while a question holds off a base
// move's sweep. The worker refuses new work, and once the question ends, the next refusal starts
// the pass that deletes what the sweep moved aside, with the store still under its budget.
func TestADiskRefusalReclaimsWhatABaseMoveLeft(t *testing.T) {
	t.Parallel()
	var volume fillableVolume
	w := newStalledWorker(t, volume.handler)
	w.wantClean(t, w.bases[1], w.heads[0], w.heads[1])
	volume.full.Store(true)
	w.wantRefused(t)
	testwait.Returns(t, "the pass a refusal starts while a fetch is stalled", func() { conflicts.WaitMaintenance(w.handler) })
	if passes := w.stats(t).Maintenance; len(passes) != 1 {
		t.Fatalf("maintenance passes %+v after the first refusal, want the one it starts", passes)
	}

	w.release(t)
	if n := w.sweeps(t); n != 1 {
		t.Fatalf("%d sweeps once the stalled question ended, want 1", n)
	}
	w.wantRefused(t)
	conflicts.WaitMaintenance(w.handler)
	if n := count(t, filepath.Join(w.clone, "maintenance-trash"), "*"); n != 0 {
		t.Fatalf("%d entries of trash after a refusal on a full volume, want none", n)
	}
}

// TestAFailedSweepStaysOwed: a sweep that cannot delete the old base's objects reports its error on
// the base move and stays owed, and the next question to end runs it again.
//
//nolint:paralleltest // it replaces the package's removeAll.
func TestAFailedSweepStaysOwed(t *testing.T) {
	w := newStalledWorker(t, conflicts.NewHandler)
	w.wantClean(t, w.bases[1], w.heads[0], w.heads[1])
	trash := filepath.Join(w.clone, "maintenance-trash")
	if err := os.WriteFile(trash, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	restore := conflicts.FailRemoveAll(t, errors.New("planted removal fault"))
	w.release(t)
	moves := w.stats(t).BaseMoves
	if last := moves[len(moves)-1]; !strings.Contains(last.Error, "planted removal fault") {
		t.Fatalf("the base move whose sweep failed: %+v, want the sweep's error", last)
	}
	if len(looseObjects(t, filepath.Join(w.clone, "comparison-objects"))) == 0 {
		t.Fatal("no loose object is left, so the sweep did not fail")
	}
	restore()
	if err := os.Remove(trash); err != nil {
		t.Fatal(err)
	}
	w.wantClean(t, w.bases[1], w.heads[2], w.heads[3])
	if n := w.sweeps(t); n != 1 {
		t.Fatalf("%d sweeps once objects can be deleted again, want the owed one", n)
	}
}
