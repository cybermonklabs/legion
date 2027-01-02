//go:build testhooks && !race

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func zzElements() string {
	var text strings.Builder
	for table := range 32 {
		fmt.Fprintf(&text, "## Table %d\n\n| A | B | C | D |\n| --- | --- | --- | --- |\n", table)
		for row := range 72 {
			fmt.Fprintf(&text, "| Entry %02d-%03d says what is done | its state is open and waits here | a person reads it on a Monday | and answers it in a few words |\n", table, row)
		}
		text.WriteString("\n")
	}
	return text.String()
}

func zzLines() string {
	var text strings.Builder
	for line := range 11_000 {
		fmt.Fprintf(&text, "Line %05d holds a few plain words for its reader.\n\n", line)
	}
	return text.String()
}

func zzAlloc(run func()) (uint64, time.Duration) {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	at := time.Now()
	run()
	took := time.Since(at)
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, took
}

func zzCount(node *pmdoc.Node) (elements, texts int) {
	if node.Type == "text" {
		return 0, 1
	}
	elements = 1
	for _, child := range node.Children {
		e, x := zzCount(child)
		elements, texts = elements+e, texts+x
	}
	return elements, texts
}

func TestZZE6Design(t *testing.T) {
	for _, document := range []struct {
		name, markdown string
		phrase         func(n int) string
	}{
		{"r1-100KiB", proseMarkdown(t, 100<<10), func(n int) string { return fmt.Sprintf("Paragraph %d holds", 5+n*7) }},
		{"r1-1MiB", proseMarkdown(t, 1<<20), func(n int) string { return fmt.Sprintf("Paragraph %d holds", 150+n*40) }},
		{"blocks550-1MB", lockHoldProse(1_000_000), func(n int) string { return fmt.Sprintf("Paragraph %d is plain", 300+n*100) }},
		{"cells9k-900KB", zzElements(), func(n int) string { return fmt.Sprintf("Entry %02d-%03d says", 4+n*3, 40+n) }},
		{"paragraphs11000-600KB", zzLines(), func(n int) string { return fmt.Sprintf("Line %05d holds", 2000+n*700) }},
	} {
		t.Run(document.name, func(t *testing.T) {
			service, _, _, id := newPreloadService(t, document.markdown)
			ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
			out := func(what string, format string, values ...any) {
				fmt.Printf("E6 %-18s %-34s %s\n", document.name, what, fmt.Sprintf(format, values...))
			}
			mb := func(n int64) float64 { return float64(n) / 1e6 }

			closed := heldHeap(service)
			if err := service.warmLiveDocument(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			read := heldHeap(service)
			edit := func(from, to string) {
				ctx, err := loadEdit(context.Background(), service, id)
				if err != nil {
					t.Fatal(err)
				}
				if err := joinedWriteContext(ctx, service, func(joined context.Context) error {
					_, err := service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: from, With: to}}, preloadedAgent, nil)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			edit(document.phrase(0), document.phrase(0)+" now")
			edited := heldHeap(service)
			live := service.srv.GetDoc(id)
			if live == nil {
				t.Fatal("the document is closed")
			}
			out("room heap", "read %.2f MB, edited once %.2f MB, ratio %.3f", mb(read-closed), mb(edited-closed), float64(edited-closed)/float64(read-closed))

			var fork *crdt.Doc
			for n := range 3 {
				fork = nil
				allocated, took := zzAlloc(func() {
					live.View(func(view *crdt.ApplyView) { fork = view.Clone(forkOptions(crdt.NewClientID())...) })
				})
				out("copy", "#%d allocates %.2f MB, %.2f ms", n, mb(int64(allocated)), ms(took))
			}
			with := heldHeap(service)
			out("copy, live heap", "%.2f MB, %.3f of the room read", mb(with-edited), float64(with-edited)/float64(read-closed))
			var tree markedTree
			for n := range 3 {
				tree = markedTree{}
				allocated, took := zzAlloc(func() {
					var err error
					if tree, err = service.readMarkedTree(fork); err != nil {
						t.Fatal(err)
					}
				})
				out("tree of the copy", "#%d allocates %.2f MB, %.2f ms", n, mb(int64(allocated)), ms(took))
			}
			both := heldHeap(service)
			elements, texts := zzCount(tree.tree.Node())
			out("tree, live heap", "%.2f MB, %.3f of the room read; %d elements, %d texts, %d blocks; treeWeight %.2f MB", mb(both-with), float64(both-with)/float64(read-closed), elements, texts, len(tree.tree.Node().Children), mb(treeWeight(tree.tree.Node())))
			words := strings.Repeat("x", 1<<20)
			held := 0
			var share func(node *pmdoc.Node)
			share = func(node *pmdoc.Node) {
				held += len(node.Text)
				node.Text = words[:min(len(node.Text), len(words))]
				for _, child := range node.Children {
					share(child)
				}
			}
			withWords := heldHeap(service)
			share(tree.tree.Node())
			shared := heldHeap(service)
			runtime.KeepAlive(tree)
			runtime.KeepAlive(words)
			out("tree without its words, live heap", "%.2f MB, %.3f of the room read; the words are %.2f MB", mb(both-with-(withWords-shared)), float64(both-with-(withWords-shared))/float64(read-closed), mb(int64(held)))
			for n := range 2 {
				allocated, took := zzAlloc(func() {
					if err := service.readLive(live, func(view *crdt.ApplyView, fragment *crdt.YXmlFragment) {
						if _, err := pmdoc.ReadOwnedInView(view, fragment); err != nil {
							t.Fatal(err)
						}
					}); err != nil {
						t.Fatal(err)
					}
				})
				out("tree under View, no copy", "#%d allocates %.2f MB, %.2f ms", n, mb(int64(allocated)), ms(took))
			}
			runtime.KeepAlive(fork)
			fork, tree = nil, markedTree{}

			fragment := live.GetXmlFragment(fragmentName)
			current, err := pmdoc.ReadUnshared(fragment)
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := renderedDocumentOf(pmdoc.ServedSchema(), current)
			if err != nil {
				t.Fatal(err)
			}
			before := crdt.EncodeStateAsUpdateV1(live, nil)
			for n := 1; n <= 5; n++ {
				op := model.EditOp{Op: "replace", Find: document.phrase(n), With: document.phrase(n) + " again"}
				var valid pmdoc.ValidDocument
				var runs []pmdoc.BlockRun
				var start *batchTree
				planned, planning := zzAlloc(func() {
					var err error
					if start, err = editTree(current, func() (*pmdoc.Node, error) { return nil, errors.New("the tree holds a block without an id") }); err != nil {
						t.Fatal(err)
					}
					start.rendered = rendered
					batch, err := applyBatch(start, []model.EditOp{op}, nil, notInTransaction)
					if err != nil {
						t.Fatal(err)
					}
					if batch, err = settleBatchTree(batch); err != nil {
						t.Fatal(err)
					}
					if _, valid, err = batch.outcome(1); err != nil {
						t.Fatal(err)
					}
					if _, runs, err = renderedAfter(rendered, pmdoc.ServedSchema(), valid); err != nil {
						t.Fatal(err)
					}
				})
				client := crdt.NewClientID()
				var update []byte
				var readBack pmdoc.ValidDocument
				structs := 0
				wrote, writing := zzAlloc(func() {
					var err error
					update, err = live.Speculate(client, nil, func(txn *crdt.Transaction) error {
						var err error
						readBack, err = pmdoc.UpdateEditedDocument(txn, fragment, current, runs, valid, start.node)
						return err
					}, crdt.WithEncodeStructCount(func(count int) { structs = count }))
					if err != nil {
						t.Fatal(err)
					}
				})
				var fork *crdt.Doc
				live.View(func(view *crdt.ApplyView) { fork = view.Clone(forkOptions(client)...) })
				was, err := service.readMarkedTree(fork)
				if err != nil {
					t.Fatal(err)
				}
				vector := fork.StateVector()
				forked := fork.GetXmlFragment(fragmentName)
				fork.Transact(func(txn *crdt.Transaction) {
					if _, err := pmdoc.UpdateEditedDocument(txn, forked, was.tree, runs, valid, was.tree.Node()); err != nil {
						t.Fatal(err)
					}
				})
				viaCopy := crdt.EncodeStateAsUpdateV1(fork, vector)
				same := bytes.Equal(before, crdt.EncodeStateAsUpdateV1(live, nil))
				out("write inside Speculate", "#%d plan %.2f MB %.2f ms | write allocates %.3f MB, holds the document %.3f ms, update %d bytes, %d structs | read back %t | same bytes as by the copy %t | document as before %t",
					n, mb(int64(planned)), ms(planning), mb(int64(wrote)), ms(writing), len(update), structs, readBack.Node() != nil && readBack.Node().EqualWithBlockIDs(valid.Node()), bytes.Equal(update, viaCopy), same)
			}

			current, rendered = pmdoc.ValidDocument{}, nil
			file, err := os.Create(filepath.Join(os.Getenv("ZZ_OUT"), "e6-"+document.name+"-before.pb.gz"))
			if err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			runtime.GC()
			if err := pprof.Lookup("allocs").WriteTo(file, 0); err != nil {
				t.Fatal(err)
			}
			_ = file.Close()
			for n := 1; n <= 5; n++ {
				allocated, took := zzAlloc(func() { edit(document.phrase(n), document.phrase(n)+" again") })
				out("whole edit, no version", "#%d allocates %.2f MB, %.2f ms", n, mb(int64(allocated)), ms(took))
			}
			if file, err = os.Create(filepath.Join(os.Getenv("ZZ_OUT"), "e6-"+document.name+"-after.pb.gz")); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			runtime.GC()
			if err := pprof.Lookup("allocs").WriteTo(file, 0); err != nil {
				t.Fatal(err)
			}
			_ = file.Close()
		})
	}
}
