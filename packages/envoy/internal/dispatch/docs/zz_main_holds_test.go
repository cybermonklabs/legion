package docs

// INFRA-7437 throwaway, never committed, built at main (e8e1d26b) through -overlay: main's owner-lock
// hold for the writes of the Job rows that compare with it. Each write is one edit request's try, as
// the head's rows run it (Join, ApplyOps, SnapshotVersion, Commit), in a service whose settle timer
// never fires. Its hold is from its first owner-lock take (store.ZZOwnerLocked) to its commit.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type zzTakes struct {
	mu    sync.Mutex
	first time.Time
	takes int
}

func (z *zzTakes) taken([]store.Owner) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.first.IsZero() {
		z.first = time.Now()
	}
	z.takes++
}

// zzEditTry runs ops as one try of an edit request and answers its hold, its time and its takes.
func zzEditTry(t *testing.T, service *Service, artifactID string, ops []model.EditOp) (hold, took time.Duration, takes int) {
	t.Helper()
	takes0 := &zzTakes{}
	store.ZZOwnerLocked = takes0.taken
	defer func() { store.ZZOwnerLocked = nil }()
	ctx := context.Background()
	started := time.Now()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joined, artifactID, ops, actor, nil); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, actor); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	ended := time.Now()
	if takes0.first.IsZero() {
		t.Fatal("the write took no owner lock")
	}
	return ended.Sub(takes0.first), ended.Sub(started), takes0.takes
}

func zzService(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestServiceTo(t, slog.New(slog.DiscardHandler))
	service.settle = time.Hour
	return service, artifactID
}

func zzSeedRoom(t *testing.T, service *Service, artifactID string, tree *pmdoc.Node) {
	t.Helper()
	seedServiceText(t, service, artifactID, "Start.\n")
	settleBrowserWrite(t, service, artifactID)
	editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node { return tree })
	waitForLandedAppends(t, service, artifactID)
}

// The forced-race row's write (11a): one block inserted into a room holding copies crafted
// paragraphs, 20 at the reduced size and 47 at the full.
func TestZZMainHoldOfTheForcedRaceWrite(t *testing.T) {
	for _, copies := range []int{20, 47} {
		service, artifactID := zzService(t)
		zzSeedRoom(t, service, artifactID, zzCopiesDocument(copies))
		hold, took, takes := zzEditTry(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted."}})
		if !strings.Contains(latestVersionMarkdown(t, service, artifactID), "Inserted.") {
			t.Fatal("the insert was not stored")
		}
		fmt.Printf("ZZMAIN under-lock/crafted copies=%d hold_ms=%.1f took_ms=%.1f takes=%d\n", copies, ms(hold), ms(took), takes)
	}
}

// The decode-cap rows' write (row 10): "Inserted." after a history within a few structs of the
// decode cap, with no room open and with one open; with ZZ_ROOM_OPEN set to false or true, that
// one alone (zz_mainhold_once.sh).
func TestZZMainHoldOfTheDecodeCapRows(t *testing.T) {
	for _, open := range []bool{false, true} {
		if only := os.Getenv("ZZ_ROOM_OPEN"); only != "" && only != fmt.Sprint(open) {
			continue
		}
		service, artifactID := zzService(t)
		inserted, err := pmdoc.ParseForWrite("Inserted.\n", nil)
		if err != nil {
			t.Fatal(err)
		}
		zzNearCapHistory(t, service, artifactID, zzInsertRoom(t, inserted.Children[0]))
		if open {
			liveTree(t, service, artifactID)
		}
		hold, took, takes := zzEditTry(t, service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted.\n"}})
		fmt.Printf("ZZMAIN decode-cap room_open=%t hold_ms=%.1f took_ms=%.1f takes=%d\n", open, ms(hold), ms(took), takes)
	}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// The crafted documents, as head's pmdoctest draws them.
type zzSource struct{ state uint64 }

func (s *zzSource) intn(n int) int {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

func (s *zzSource) pick(choices []string) string { return choices[s.intn(len(choices))] }

func zzCraftedParagraph() *pmdoc.Node {
	source := zzSource{state: 11}
	titles := []string{"a\n<span>\n+ b", "a\n# b", "a\n10. b", "a\n```\nb", "a\n|-|-|\nb", "a\n- b"}
	codes := []string{"&\n``", "a\n```\nb", "x\n|-|-|\ny", "a``b", "a\n~~~", "```", "x\n|-|\ny\nz", "a | b\n|-|-|\nc"}
	htmls := []string{"<span>", "<b>\n</b>", "<pre title=\"a\n```\">", "<x\n# b>", "<a\n|-|-|\nb=\"c\">", "#\n", "<br>", "~~~"}
	texts := []string{" w ", " a | b ", " ", "x", " \\` ", "!", " *a* "}
	var nodes []*pmdoc.Node
	for range 300 {
		nodes = append(nodes, &pmdoc.Node{Type: "text", Text: source.pick(texts)})
		switch source.intn(3) {
		case 0:
			link := pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(source.pick(titles))}}}
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: "x", Marks: []pmdoc.Mark{link}})
		case 1:
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: source.pick(codes), Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
		default:
			nodes = append(nodes, &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(source.pick(htmls))}}})
		}
	}
	nodes = append(nodes, &pmdoc.Node{Type: "text", Text: " end"})
	return &pmdoc.Node{Type: "paragraph", Children: nodes}
}

func zzCopiesDocument(copies int) *pmdoc.Node {
	blocks := make([]*pmdoc.Node, copies)
	for index := range blocks {
		blocks[index] = zzCraftedParagraph()
	}
	doc := &pmdoc.Node{Type: "doc", Children: blocks}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}

// The near-cap history, as head's near_cap_history_test.go builds it.
const zzNearCapHTML = 20

func zzHTMLAfterText() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "x"}, {Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("~~~")}}}}}
}

func zzWriteTreeInto(t *testing.T, doc *crdt.Doc, tree *pmdoc.Node) {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		t.Fatalf("write a tree: %v", err)
	}
}

func zzInsertRoom(t *testing.T, inserted *pmdoc.Node) func(*pmdoc.Node) int {
	return func(last *pmdoc.Node) int {
		pmdoc.EnsureBlockIDs(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{inserted}})
		scratch := crdt.New()
		zzWriteTreeInto(t, scratch, last)
		before := scratch.StructCount()
		zzWriteTreeInto(t, scratch, &pmdoc.Node{Type: "doc", Children: append(slices.Clone(last.Children), inserted)})
		return scratch.StructCount() - before + zzNearCapHTML/2
	}
}

func zzNearCapHistory(t *testing.T, service *Service, artifactID string, room func(last *pmdoc.Node) int) *pmdoc.Node {
	t.Helper()
	write := func(doc *crdt.Doc, tree *pmdoc.Node) { zzWriteTreeInto(t, doc, tree) }
	var fixed []*pmdoc.Node
	for range zzNearCapHTML {
		fixed = append(fixed, zzHTMLAfterText())
	}
	fixed = append(fixed, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}})
	padding := []byte("p" + strings.Repeat("abcdefghij", 10))
	kept := slices.Repeat([]bool{true}, len(padding))
	paddingNode := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text"}}}
	var fillers []*pmdoc.Node
	last := func(fillerCount int) *pmdoc.Node {
		var text strings.Builder
		for index, char := range padding {
			if kept[index] {
				text.WriteByte(char)
			}
		}
		paddingNode.Children[0].Text = text.String()
		for len(fillers) < fillerCount {
			fillers = append(fillers, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "f"}}})
		}
		tree := &pmdoc.Node{Type: "doc", Children: append(append(slices.Clone(fixed), paddingNode), fillers[:fillerCount]...)}
		pmdoc.EnsureBlockIDs(tree)
		return tree
	}
	target := maxUpdateItems - room(last(0))
	writer := crdt.New(crdt.WithClientID(7))
	version := func(index int) *pmdoc.Node {
		tree, err := pmdoc.ParseForWrite(strings.Repeat(string(rune('a'+index%26))+"\n\n", 4096), nil)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	write(writer, version(0))
	first := writer.StructCount()
	write(writer, version(1))
	added := writer.StructCount() - first
	for index := 2; writer.StructCount()+2*added < target; index++ {
		write(writer, version(index))
	}
	fillerCount := 0
	write(writer, last(fillerCount))
	for per := 0; ; {
		gap := target - writer.StructCount()
		if per > 0 && gap < 2*per+8 {
			break
		}
		step := 1
		if per > 0 {
			step = (gap - per - 8) / per
		}
		before := writer.StructCount()
		fillerCount += step
		write(writer, last(fillerCount))
		if per == 0 {
			per = writer.StructCount() - before
		}
	}
	interior := 1
	for steps := 0; writer.StructCount() < target; steps++ {
		if steps == 32 {
			t.Fatalf("the history holds %d structs after %d deletions, want %d", writer.StructCount(), steps, target)
		}
		if target-writer.StructCount() >= 2 {
			kept[interior] = false
			interior += 2
		} else {
			kept[len(kept)-1] = false
		}
		write(writer, last(fillerCount))
	}
	tree := last(fillerCount)
	appendUpdates(t, NewPgVersioned(service.store), artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
	return tree
}
