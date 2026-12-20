package docs

// Throwaway proof for INFRA-7437's cut to one spelling per tree per write: the head's settlement
// and seed paths against the base's, over the versions of an export. Never committed. It prints
// ids and counts, never a document's text.

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// zzLines captures every log record of the default logger as one line.
type zzLines struct {
	mu    sync.Mutex
	lines []string
}

func (h *zzLines) Enabled(context.Context, slog.Level) bool { return true }
func (h *zzLines) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Level.String() + " " + r.Message)
	r.Attrs(func(a slog.Attr) bool {
		if a.Key != "stack" {
			b.WriteString(" " + a.Key + "=" + a.Value.String())
		}
		return true
	})
	h.mu.Lock()
	h.lines = append(h.lines, b.String())
	h.mu.Unlock()
	return nil
}
func (h *zzLines) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *zzLines) WithGroup(string) slog.Handler      { return h }
func (h *zzLines) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	lines := h.lines
	h.lines = nil
	return lines
}

// The base's seed: spelled with no bound, then within it.
func zzBaseSpelledSeed(form pmdoc.Form, tree *pmdoc.Node) (renderedTree, []pmdoc.Loss, error) {
	spelling, err := form.Spell(tree)
	if err != nil {
		return renderedTree{}, nil, renderTreeError(err)
	}
	if spelling.Rendered {
		return renderedTree{tree: spelling.Tree, markdown: spelling.Markdown, offsets: spelling.Offsets}, spelling.Losses, nil
	}
	canonical, offsets, err := renderTreeWithOffsets(spelling.Tree)
	if err != nil {
		return renderedTree{}, nil, err
	}
	return renderedTree{tree: spelling.Tree, markdown: canonical, offsets: offsets}, spelling.Losses, nil
}

func zzBaseSeedInForm(tree *pmdoc.Node) (renderedTree, pmdoc.Form, []pmdoc.Loss, error) {
	form := pmdoc.Form{}
	seeded, losses, err := zzBaseSpelledSeed(form, tree)
	if err != nil {
		return renderedTree{}, form, nil, err
	}
	refusal := weighRendering("", seeded.markdown)
	if refusal == nil {
		return seeded, form, losses, nil
	}
	base, err := pmdoc.BaseBytes(tree)
	if err != nil {
		return renderedTree{}, form, nil, refusal
	}
	if err := weighRendering("", base); err != nil {
		return renderedTree{}, form, nil, err
	}
	form = form.Within(pmdoc.MaxDocumentBytes)
	if seeded, losses, err = zzBaseSpelledSeed(form, tree); err != nil {
		return renderedTree{}, form, nil, err
	}
	if weighRendering("", seeded.markdown) == nil {
		return seeded, form, losses, nil
	}
	if !pmdoc.BaseFormDiffers(tree) {
		return renderedTree{}, form, nil, refusal
	}
	form = pmdoc.BaseForm.Within(pmdoc.MaxDocumentBytes)
	if seeded, losses, err = zzBaseSpelledSeed(form, tree); err != nil {
		return renderedTree{}, form, nil, err
	}
	if err := weighRendering("", seeded.markdown); err != nil {
		return renderedTree{}, form, nil, err
	}
	return seeded, form, losses, nil
}

// The base's capture of a version: a render, then a spelling within the bound past it.
func zzBaseVersionRendering(tree *pmdoc.Node) (renderedTree, error) {
	markdown, offsets, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return renderedTree{}, err
	}
	rendered := renderedTree{tree: tree, markdown: markdown, offsets: offsets}
	if len(markdown) > pmdoc.MaxDocumentBytes {
		spelling, err := settlementSpelling(rendered.tree)
		if err != nil || !spelling.Rendered || !spelling.Fits {
			return rendered, err
		}
		rendered.markdown, rendered.offsets, rendered.losses = spelling.Markdown, spelling.Offsets, spelling.Losses
	}
	return rendered, nil
}

// zzSeeded is what one seed path answers.
type zzSeeded struct {
	Markdown string
	Offsets  []pmdoc.BlockOffset
	Tree     string
	Form     string
	Losses   []pmdoc.Loss
	Err      string
}

func zzSeedOf(seeded renderedTree, form pmdoc.Form, losses []pmdoc.Loss, err error) zzSeeded {
	out := zzSeeded{Markdown: seeded.markdown, Offsets: seeded.offsets, Form: fmt.Sprintf("%v/%d/%v", form.Base(), form.Room(), form.IsUnspelled()), Losses: losses}
	if seeded.tree != nil {
		raw, _ := seeded.tree.JSON()
		out.Tree = string(raw)
	}
	if err != nil {
		out.Err = err.Error()
	}
	return out
}

// zzSpelled is what one settlement spelling answers.
type zzSpelled struct {
	Markdown string
	Offsets  []pmdoc.BlockOffset
	Tree     string
	Losses   []pmdoc.Loss
	Rendered bool
	Fits     bool
	Fitted   bool
	Read     string
	Err      string
}

func zzSpellOf(s pmdoc.DocumentSpelling, err error) zzSpelled {
	out := zzSpelled{Markdown: s.Markdown, Offsets: s.Offsets, Losses: s.Losses, Rendered: s.Rendered, Fits: s.Fits, Fitted: s.Fitted, Read: s.ReadBack.Markdown}
	if s.Tree != nil {
		raw, _ := s.Tree.JSON()
		out.Tree = string(raw)
	}
	if err != nil {
		out.Err = err.Error()
	}
	return out
}

type zzRender struct {
	Markdown string
	Offsets  []pmdoc.BlockOffset
	Losses   []pmdoc.Loss
	Err      string
}

func zzRenderOf(markdown string, offsets []pmdoc.BlockOffset, losses []pmdoc.Loss, err error) zzRender {
	out := zzRender{Markdown: markdown, Offsets: offsets, Losses: losses}
	if err != nil {
		out.Err = err.Error()
	}
	return out
}

// zzSettle runs the settlement's spelling calls on a room's read: the read rendered, spelled,
// spelled again as the repair's transaction reads it (an equal copy), and, where it loses, the
// repaired read spelled and rendered for the version. base says whether to run the base's calls,
// each a fresh spelling, or the head's.
func zzSettle(read *pmdoc.Node, base bool) []any {
	st := &settlement{}
	render := func(tree *pmdoc.Node) zzRender {
		if base {
			m, o, err := renderTreeWithOffsets(tree)
			return zzRenderOf(m, o, nil, err)
		}
		m, o, err := st.rendering(tree)
		return zzRenderOf(m, o, nil, err)
	}
	spell := func(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
		if base {
			return settlementSpelling(tree)
		}
		return st.spelling(tree)
	}
	live := zzRoomCopy(read)
	out := []any{render(read)}
	first, err := spell(read)
	out = append(out, zzSpellOf(first, err))
	again, err := spell(live)
	out = append(out, zzSpellOf(again, err))
	if err == nil && len(again.Losses) > 0 {
		repaired := zzRoomCopy(again.Tree)
		spelled, err := spell(repaired)
		out = append(out, zzSpellOf(spelled, err), render(repaired))
	}
	if base {
		r, err := zzBaseVersionRendering(read)
		out = append(out, zzRenderOf(r.markdown, r.offsets, r.losses, err))
	} else {
		r, err := versionRendering(read)
		out = append(out, zzRenderOf(r.markdown, r.offsets, r.losses, err))
	}
	return out
}

// zzRoomCopy is tree as a room holds it once written: written into a live document and read back
// (pmdoc.Update, treeOfTransaction), with no seed of a parse.
func zzRoomCopy(tree *pmdoc.Node) *pmdoc.Node {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		panic(err)
	}
	var read *pmdoc.Node
	if err := doc.TransactE(func(txn *crdt.Transaction) (err error) {
		read, err = treeOfTransaction(txn, fragment)
		return err
	}); err != nil {
		panic(err)
	}
	return read
}

// TestZZOneSpellingPerTree runs the base's and the head's seed, settlement and version-capture
// spellings over every version of ZZ_EXPORT (jsonl.gz of {"id","md"}) and requires byte-identical
// answers and log lines.
func TestZZOneSpellingPerTree(t *testing.T) {
	path := os.Getenv("ZZ_EXPORT")
	if path == "" {
		t.Skip("ZZ_EXPORT names no export")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := &zzLines{}
	previous := slog.Default()
	slog.SetDefault(slog.New(lines))
	defer slog.SetDefault(previous)
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<20), 64<<20)
	var versions, parsedSeeds, roomReads, candidates, lossy, differ, lineDiffer, baseLines, headLines, unparsed, fitted int
	shard, shards := 0, 1
	if spec := os.Getenv("ZZ_SHARD"); spec != "" {
		fmt.Sscanf(spec, "%d/%d", &shard, &shards)
	}
	started := time.Now()
	line := -1
	for scanner.Scan() {
		line++
		if line%shards != shard {
			continue
		}
		var record struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		versions++
		report := func(what string) {
			differ++
			if differ <= 50 {
				fmt.Printf("ZZDIFF %s %s\n", record.ID, what)
			}
		}
		compareLines := func(what string, base, head []string) {
			baseLines += len(base)
			headLines += len(head)
			if !slices.Equal(base, head) {
				lineDiffer++
				if lineDiffer <= 50 {
					fmt.Printf("ZZLINES %s %s base=%d head=%d\n", record.ID, what, len(base), len(head))
				}
			}
		}
		if seed, err := pmdoc.ParseForWrite(record.MD, nil); err == nil {
			parsedSeeds++
			lines.take()
			baseSeed := zzSeedOf(zzBaseSeedInForm(seed))
			baseLog := lines.take()
			headSeed := zzSeedOf(seedInForm(seed))
			headLog := lines.take()
			if !reflect.DeepEqual(baseSeed, headSeed) {
				report("seed")
			}
			if len(headSeed.Losses) > 0 {
				fmt.Printf("ZZLOSSY seed %s\n", record.ID)
			}
			compareLines("seed", baseLog, headLog)
		}
		read, err := pmdoc.ParseRendering(record.MD)
		if err != nil {
			unparsed++
			continue
		}
		pmdoc.EnsureBlockIDs(read)
		read = zzRoomCopy(read)
		roomReads++
		lines.take()
		baseSettle := zzSettle(read, true)
		baseLog := lines.take()
		headSettle := zzSettle(read, false)
		headLog := lines.take()
		if headSettle[1].(zzSpelled).Rendered {
			candidates++
		}
		if len(baseSettle) > 4 {
			lossy++
			fmt.Printf("ZZLOSSY room %s\n", record.ID)
		}
		if !reflect.DeepEqual(baseSettle, headSettle) {
			// The settlement versions a lossless fitted spelling within the bound where the base
			// versioned the render past it: the change after the cut, reported apart. It is that
			// change alone where the base's answers, each render of a tree whose spelling the fit
			// brought within the bound with no loss given that spelling's bytes, are the head's.
			if reflect.DeepEqual(zzWindow(baseSettle), headSettle) {
				fitted++
				fmt.Printf("ZZFITTED %s\n", record.ID)
			} else {
				report("settlement")
			}
		}
		compareLines("settlement", baseLog, headLog)
		if versions%5000 == 0 {
			fmt.Printf("ZZPROGRESS %d versions in %v\n", versions, time.Since(started).Round(time.Second))
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("ZZSUMMARY shard=%d/%d versions=%d seeds=%d roomReads=%d unparsed=%d candidates=%d lossyReads=%d differ=%d fittedWindow=%d lineDiffer=%d baseLines=%d headLines=%d time=%v\n",
		shard, shards, versions, parsedSeeds, roomReads, unparsed, candidates, lossy, differ, fitted, lineDiffer, baseLines, headLines, time.Since(started).Round(time.Second))
	if differ > 0 || lineDiffer > 0 {
		t.Fail()
	}
}

// zzWindow is a settlement's answers (zzSettle) with each render that follows its tree's spelling,
// where the fit brought that spelling within the bound with no loss, given the spelling's bytes.
func zzWindow(settled []any) []any {
	out := slices.Clone(settled)
	for _, at := range [][2]int{{0, 1}, {4, 3}} {
		if at[0] >= len(out)-1 {
			continue
		}
		spelled := out[at[1]].(zzSpelled)
		if spelled.Rendered && spelled.Fitted && len(spelled.Losses) == 0 && spelled.Err == "" {
			out[at[0]] = zzRender{Markdown: spelled.Markdown, Offsets: spelled.Offsets}
		}
	}
	return out
}
