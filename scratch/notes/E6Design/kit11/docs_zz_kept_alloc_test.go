//go:build testhooks && !race

package docs

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func zzSpent(run func()) (uint64, time.Duration) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	at := time.Now()
	run()
	took := time.Since(at)
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, took
}

func TestZZKeptAlloc(t *testing.T) {
	for _, document := range []struct {
		name string
		size int
	}{{"100KiB", 100 << 10}, {"1MiB", 1 << 20}} {
		service, _, _, id := newPreloadService(t, proseMarkdown(t, document.size))
		service.checkKeptTree = nil
		holdRoomsResident(t, service)
		if err := service.warmLiveDocument(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		live := service.srv.GetDoc(id)
		rendering := service.renderingOf(live)
		bob := newRoomPeer(t, service, id, 1, reuseBob, nil)
		typed := bob.text("Paragraph 2 holds")
		tell := func(what string, n int, run func()) {
			bytes, took := zzSpent(run)
			fmt.Printf("ALLOC %-7s %-44s #%d %.3f MB %.2f ms\n", document.name, what, n, float64(bytes)/1e6, float64(took.Microseconds())/1000)
		}
		drop := func() {
			live.View(func(*crdt.ApplyView) {
				rendering.tree.mu.Lock()
				defer rendering.tree.mu.Unlock()
				rendering.endTree()
			})
		}
		letter := func() {
			bob.send(func(txn *crdt.Transaction) { typed.Insert(txn, 0, "x", nil) })
		}
		words := []string{"Paragraph 1 holds", "Paragraph 1 holds now"}
		edits := 0
		edit := func(n int, what string, before func()) {
			{
				before()
				ctx, cancel := context.WithCancel(context.Background())
				var loaded context.Context
				tell(what+": its load", n, func() {
					var err error
					if loaded, err = loadEdit(ctx, service, id); err != nil {
						t.Fatal(err)
					}
				})
				tell(what+": its write and version", n, func() {
					if err := joinedWriteContext(loaded, service, func(joined context.Context) error {
						from, to := words[edits%2], words[(edits+1)%2]
						if _, err := service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: from, With: to}}, preloadedAgent, nil); err != nil {
							return err
						}
						_, err := service.SnapshotVersion(joined, id, preloadedAgent)
						return err
					}); err != nil {
						t.Fatal(err)
					}
				})
				edits++
				cancel()
			}
		}
		for n := range 6 {
			edit(n, "first edit, no tree", drop)
			edit(n, "next edit, tree kept", func() {})
			edit(n, "next edit, a letter typed before", letter)
		}
		for n := range 3 {
			drop()
			tell("under the lock: reading the whole tree", n, func() { live.View(func(*crdt.ApplyView) { rendering.keptTree() }) })
			tell("under the lock: taking the kept tree", n, func() { live.View(func(*crdt.ApplyView) { rendering.keptTree() }) })
			tell("under the lock: the clone alone", n, func() {
				live.View(func(view *crdt.ApplyView) { _ = view.Clone(forkOptions(crdt.NewClientID())...) })
			})
			fork := live.Clone(forkOptions(crdt.NewClientID())...)
			tell("a whole reading of the copy, as on main", n, func() {
				if _, err := service.readMarkedTree(fork); err != nil {
					t.Fatal(err)
				}
			})
			var last string
			read := func() {
				blocks, err := service.Blocks(context.Background(), id)
				if err != nil {
					t.Fatal(err)
				}
				last = blocks[len(blocks)-1].ID
			}
			drop()
			tell("the blocks read, no tree and no answer kept", n, read)
			for range 2 {
				tell("the blocks read again, from the kept answer", n, read)
			}
			tell("the path of the last block", n, func() {
				if _, err := service.BlockPath(context.Background(), id, last); err != nil {
					t.Fatal(err)
				}
			})
			letter()
			tell("the blocks read after a typed letter", n, read)
		}
	}
}
