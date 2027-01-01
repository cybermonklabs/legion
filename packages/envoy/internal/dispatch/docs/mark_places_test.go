package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const placesMarkID = "00000000-0000-4000-8000-0000000000f7"

type placesDocument struct {
	t          *testing.T
	service    *Service
	artifactID string
	kind       string
	mark       pmdoc.Mark
	ids        map[string]string
}

type placesAnchor struct {
	block, quote string
	orphaned     bool
	marked       string
}

func (kind placesKind) table() string { return anchorTable(string(kind.mark)) }

type placesKind struct {
	name, row string
	mark      MarkKind
	close     string
}

var (
	placesOpenComment = placesKind{name: "an open comment", row: "comment", mark: MarkComment}
	placesOpenAsk     = placesKind{name: "an open ask", row: "ask", mark: MarkAsk}
	placesSuggestion  = placesKind{name: "an open suggestion", row: "suggestion", mark: MarkSuggestion}
	placesInsertion   = placesKind{name: "an open insertion", row: "suggestion", mark: MarkSuggestion}
	placesResolved    = placesKind{name: "a resolved comment", row: "comment", mark: MarkComment,
		close: `update comments set resolved = true, resolved_by = '{"kind":"user","id":"alice"}', resolved_at = now() where id = $1`}
	placesAnswered = placesKind{name: "an answered ask", row: "ask", mark: MarkAsk,
		close: `update asks set state = 'answered', answer = '{"text":"Yes."}' where id = $1`}
	placesOpen   = []placesKind{placesOpenComment, placesOpenAsk, placesSuggestion}
	placesClosed = []placesKind{placesResolved, placesAnswered}
)

func newPlacesDocument(t *testing.T, kind placesKind, holdsBlock bool) *placesDocument {
	t.Helper()
	return newPlacesDocumentSettling(t, kind, holdsBlock, time.Hour)
}

func newPlacesDocumentSettling(t *testing.T, kind placesKind, holdsBlock bool, settle time.Duration) *placesDocument {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = settle
	seedServiceText(t, service, artifactID, "a red\n\nseparator\n\nthe blue\n\ntail\n")
	settleCurrentGeneration(t, service, artifactID)
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: kind.mark, ID: placesMarkID, By: model.Actor{Kind: "user", ID: "alice"},
	}, "blue", nil)
	if err != nil {
		t.Fatalf("mark blue: %v", err)
	}
	insertAnchorRow(t, service, artifactID, kind.row, placesMarkID, placesMarkID, "blue")
	ctx := context.Background()
	if holdsBlock {
		if _, err := service.store.Pool.Exec(ctx, `
			update `+kind.table()+` set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text)) where id = $1
		`, placesMarkID, anchored.BlockID); err != nil {
			t.Fatalf("give the anchor its block: %v", err)
		}
	}
	if kind.close != "" {
		if _, err := service.store.Pool.Exec(ctx, kind.close, placesMarkID); err != nil {
			t.Fatalf("close the anchor's row: %v", err)
		}
	}
	document := &placesDocument{t: t, service: service, artifactID: artifactID, kind: kind.table(), ids: map[string]string{}}
	tree := liveTree(t, service, artifactID)
	for index, name := range []string{"red", "separator", "own", "tail"} {
		document.ids[name] = tree.Children[index].ID()
	}
	attrs, found := pmdoc.FindMarkAttrs(tree, string(kind.mark), placesMarkID)
	if !found {
		t.Fatal("the document holds no mark after its create")
	}
	document.mark = pmdoc.Mark{Type: string(kind.mark), Attrs: attrs}
	return document
}

func (d *placesDocument) peerWrites(layout string) {
	d.t.Helper()
	editAsPeer(d.t, d.service, d.artifactID, d.laidOut(layout))
}

func (d *placesDocument) laidOut(layout string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = nil
		for _, line := range strings.Split(layout, "|") {
			name, text, _ := strings.Cut(line, ":")
			block := &pmdoc.Node{Type: "paragraph"}
			if id := d.ids[name]; id != "" {
				block.Attrs.BlockID = pmdoc.Some(id)
			}
			for marked := false; text != ""; marked = !marked {
				part, rest, _ := strings.Cut(text, map[bool]string{false: "[", true: "]"}[marked])
				if part != "" {
					run := &pmdoc.Node{Type: "text", Text: part}
					if marked {
						run.Marks = []pmdoc.Mark{d.mark}
					}
					block.Children = append(block.Children, run)
				}
				text = rest
			}
			tree.Children = append(tree.Children, block)
		}
		return tree
	}
}

func (d *placesDocument) settles(layout string) {
	d.t.Helper()
	d.peerWrites(layout)
	settleCurrentGeneration(d.t, d.service, d.artifactID)
}

func (d *placesDocument) uploads(layout string) {
	d.t.Helper()
	var blocks []string
	for _, line := range strings.Split(layout, "|") {
		text := line[strings.Index(line, ":")+1:]
		blocks = append(blocks, strings.NewReplacer("[", "", "]", "").Replace(text))
	}
	uploadDocumentVersion(d.t, d.service.store, d.service, d.artifactID, strings.Join(blocks, "\n\n")+"\n")
	settleCurrentGeneration(d.t, d.service, d.artifactID)
}

func (d *placesDocument) applies(ops ...model.EditOp) {
	d.t.Helper()
	if _, err := joinedApplyOps(d.service, d.artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		d.t.Fatalf("apply the edit: %v", err)
	}
	settleCurrentGeneration(d.t, d.service, d.artifactID)
}

func (d *placesDocument) reads() placesAnchor {
	d.t.Helper()
	var encoded []byte
	if err := d.service.store.Pool.QueryRow(context.Background(), `select anchor from `+d.kind+` where id = $1`, placesMarkID).Scan(&encoded); err != nil {
		d.t.Fatalf("read the anchor: %v", err)
	}
	var anchor struct {
		BlockID  string `json:"block_id"`
		Quote    string `json:"quote"`
		Orphaned bool   `json:"orphaned"`
	}
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		d.t.Fatalf("decode the anchor: %v", err)
	}
	read := placesAnchor{quote: anchor.Quote, orphaned: anchor.Orphaned}
	if anchor.BlockID != "" {
		read.block = "a block that stands nowhere"
	}
	for _, block := range persistedProofTree(d.t, d.service.store, d.artifactID).Children {
		var text strings.Builder
		for _, run := range block.Children {
			shown := run.Text
			for _, mark := range run.Marks {
				if mark.Type == d.mark.Type {
					shown = "[" + run.Text + "]"
				}
			}
			text.WriteString(shown)
		}
		if block.ID() == anchor.BlockID && anchor.BlockID != "" {
			read.block = strings.NewReplacer("[", "", "]", "").Replace(text.String())
		}
		if read.marked != "" {
			read.marked += "|"
		}
		read.marked += text.String()
	}
	return read
}

const (
	placesBoth    = "red:a [red]|separator:separator|own:the [blue]|tail:tail"
	placesRedOnly = "red:a [red]|separator:separator|tail:tail"
)

func TestAMarkOnSeveralPlacesMovesNoAnchorsBlock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		kinds []placesKind
		steps func(*placesDocument)
		want  placesAnchor
	}{
		{
			name: "an edit puts the mark on red too and changes no text", kinds: placesOpen,
			steps: func(d *placesDocument) { d.settles(placesBoth) },
			want:  placesAnchor{block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]|tail"},
		},
		{
			name: "an edit puts the mark on red too and changes no text", kinds: placesClosed,
			steps: func(d *placesDocument) { d.settles(placesBoth) },
			want:  placesAnchor{block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]|tail"},
		},
		{
			name: "then the tail's text changes", kinds: placesOpen,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles("red:a [red]|separator:separator|own:the [blue]|tail:tail one")
			},
			want: placesAnchor{block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]|tail one"},
		},
		{
			name: "a server operation on the tail beside both", kinds: placesOpen,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.applies(model.EditOp{Op: "replace", Find: "tail", With: "tail one"})
			},
			want: placesAnchor{block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]|tail one"},
		},
		{
			name: "red loses the mark again", kinds: placesOpen,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles("red:a red|separator:separator|own:the [blue]|tail:tail")
			},
			want: placesAnchor{block: "the blue", quote: "blue", marked: "a red|separator|the [blue]|tail"},
		},
		{
			name: "red loses the mark again", kinds: placesClosed,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles("red:a red|separator:separator|own:the [blue]|tail:tail")
			},
			want: placesAnchor{block: "the blue", quote: "blue", marked: "a red|separator|the [blue]|tail"},
		},
		{
			name: "blue loses the mark and no text changes, and an upload changes the tail", kinds: []placesKind{placesOpenComment},
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles("red:a [red]|separator:separator|own:the blue|tail:tail")
				d.uploads("red:a red|separator:separator|own:the blue|tail:tail one")
			},
			want: placesAnchor{block: "the blue", quote: "blue", orphaned: true, marked: "a red|separator|the blue|tail one"},
		},
		{
			name: "blue is deleted and its block stands", kinds: placesClosed,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles("red:a [red]|separator:separator|own:the |tail:tail")
			},
			want: placesAnchor{block: "a red", quote: "blue", marked: "a [red]|separator|the |tail"},
		},
		{
			name: "the block of blue is deleted with it", kinds: placesClosed,
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.settles(placesRedOnly)
			},
			want: placesAnchor{block: "a red", quote: "blue", marked: "a [red]|separator|tail"},
		},
		{
			name: "one edit deletes the block of blue and then red", kinds: []placesKind{placesOpenComment, placesOpenAsk},
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.applies(model.EditOp{Op: "delete", Block: d.ids["own"]}, model.EditOp{Op: "delete", Find: "red"})
			},
			want: placesAnchor{quote: "blue", orphaned: true, marked: "a |separator|tail"},
		},
		{
			name: "one edit deletes blue and then red, and both blocks stand", kinds: []placesKind{placesOpenComment, placesOpenAsk},
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.applies(model.EditOp{Op: "delete", Find: "blue"}, model.EditOp{Op: "delete", Find: "red"})
			},
			want: placesAnchor{block: "the ", quote: "blue", orphaned: true, marked: "a |separator|the |tail"},
		},
		{
			name: "blue is deleted by an edit that did not settle, and a server operation deletes red", kinds: []placesKind{placesOpenComment},
			steps: func(d *placesDocument) {
				d.settles(placesBoth)
				d.peerWrites("red:a [red]|separator:separator|own:the |tail:tail")
				d.applies(model.EditOp{Op: "delete", Find: "red"})
			},
			want: placesAnchor{block: "the ", quote: "blue", orphaned: true, marked: "a |separator|the |tail"},
		},
		{
			name: "an orphan's mark comes back on both and no text changes", kinds: []placesKind{placesOpenComment, placesOpenAsk},
			steps: func(d *placesDocument) {
				d.settles("red:a red|separator:separator|own:the blue|tail:tail")
				d.settles(placesBoth)
			},
			want: placesAnchor{block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]|tail"},
		},
	} {
		for _, kind := range row.kinds {
			t.Run(kind.name+": "+row.name, func(t *testing.T) {
				t.Parallel()
				document := newPlacesDocument(t, kind, true)
				row.steps(document)
				if got := document.reads(); got != row.want {
					t.Errorf("the anchor reads %+v, want %+v", got, row.want)
				}
			})
		}
	}
}

func TestASettlementThatWritesNoVersionLeavesTheQuote(t *testing.T) {
	t.Parallel()
	const phrase, whole = "beta gamma delta", "the [beta gamma delta]"
	for _, row := range []struct {
		name        string
		writes      []string
		each        bool
		quote       string
		uploaded    string
		withoutMark bool
	}{
		{name: "the last word goes and comes back", writes: []string{"the [beta gamma ]", "the [beta gamma ]delta"}, quote: phrase, uploaded: whole},
		{name: "the first word goes and comes back", writes: []string{"the [ gamma delta]", "the beta[ gamma delta]"}, quote: phrase, uploaded: whole},
		{name: "the middle word goes and comes back", writes: []string{"the [beta  delta]", "the [beta ]gamma[ delta]"}, quote: phrase, uploaded: whole},
		{name: "each word but one goes and comes back, with a settlement after each", each: true,
			writes: []string{"the [beta gamma ]delta", "the [beta ]gamma delta"}, quote: phrase, uploaded: whole},
		{name: "every word goes and comes back, with a settlement after each", each: true,
			writes: []string{"the [beta gamma ]delta", "the [beta ]gamma delta", "the beta gamma delta"}, quote: phrase, uploaded: "the beta gamma delta", withoutMark: true},
		{name: "the first word goes, and a version is written", writes: []string{"the [gamma delta]"}, quote: "gamma delta", uploaded: "the [gamma delta]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, placesOpenComment, true)
			document.settles("red:a red|separator:separator|own:" + whole + "|tail:tail")
			for _, own := range row.writes {
				document.peerWrites("red:a red|separator:separator|own:" + own + "|tail:tail")
				if row.each {
					settleCurrentGeneration(t, document.service, document.artifactID)
				}
			}
			settleCurrentGeneration(t, document.service, document.artifactID)
			last := row.writes[len(row.writes)-1]
			text := strings.NewReplacer("[", "", "]", "").Replace(last)
			want := placesAnchor{block: text, quote: row.quote, orphaned: row.withoutMark, marked: "a red|separator|" + last + "|tail"}
			if got := document.reads(); got != want {
				t.Errorf("after the settlement the anchor reads %+v, want %+v", got, want)
			}
			document.uploads("red:a red|separator:separator|own:" + text + "|tail:tail of the upload")
			want.marked = "a red|separator|" + row.uploaded + "|tail of the upload"
			if got := document.reads(); got != want {
				t.Errorf("after the upload the anchor reads %+v, want %+v", got, want)
			}
		})
	}
}

func TestTheAnchorBlockBackfillGivesNoBlockOfACopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, layout, block string
		kind                placesKind
	}{
		{name: "both places", layout: placesBoth, kind: placesResolved},
		{name: "both places, for an open comment", layout: placesBoth, kind: placesOpenComment},
		{name: "the copy red alone", layout: placesRedOnly, kind: placesResolved, block: "a red"},
		{name: "the copy red alone, for an open comment", layout: placesRedOnly, kind: placesOpenComment, block: "a red"},
		{name: "its own words alone", layout: "separator:separator|own:the [blue]|tail:tail", kind: placesResolved, block: "the blue"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, row.kind, false)
			document.settles(row.layout)
			report, err := document.service.BackfillAnchorBlocks(context.Background())
			if err != nil {
				t.Fatalf("backfill the anchor blocks: %v", err)
			}
			if row.block == "" && (report.Comments != 0 || report.Skipped != 1) {
				t.Errorf("the backfill reports %#v, want the one row skipped", report)
			}
			if got := document.reads(); got.block != row.block {
				t.Errorf("the backfill leaves the comment on the block %q, want %q", got.block, row.block)
			}
		})
	}
}

func TestAnUploadMarksTheCommentsOwnPlaceAmongSeveral(t *testing.T) {
	t.Parallel()
	const tail = "|tail:tail"
	for _, row := range []struct {
		name, before, layout string
		settled, noBlock     bool
		refreshed, upload    string
		block, quote         string
		marked               string
	}{
		{name: "red above, blue in its block", layout: "red:a [red]|separator:separator|own:the [blue]",
			block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]"},
		{name: "red above, blue in its block, after a refresh", layout: "red:a [red]|separator:separator|own:the [blue]", settled: true, refreshed: "blue",
			block: "the blue", quote: "blue", marked: "a [red]|separator|the [blue]"},
		{name: "red and blue! in its block", layout: "separator:separator|own:the [red] and [blue!]",
			block: "the red and blue!", quote: "blue", marked: "separator|the [red] and [blue!]"},
		{name: "blue in its block, a copy below", layout: "own:the [blue]|separator:separator|red:a [blue]",
			block: "the blue", quote: "blue", marked: "the [blue]|separator|a blue"},
		{name: "blue! in its block, a copy below", layout: "own:the [blue!]|separator:separator|red:a [blue]",
			block: "the blue!", quote: "blue!", marked: "the [blue!]|separator|a blue"},
		{name: "a copy above, blue! in its block", layout: "red:a [blue]|separator:separator|own:the [blue!]",
			block: "the blue!", quote: "blue!", marked: "a blue|separator|the [blue!]"},
		{name: "blue! and an unedited copy behind it in its block", layout: "separator:separator|own:the [blue!] and [blue]",
			block: "the blue! and blue", quote: "blue", marked: "separator|the [blue!] and [blue]"},
		{name: "red in its block, blue in the block that Enter made", layout: "separator:separator|own:the [red] and|:then [blue]",
			block: "the red and", quote: "blue", marked: "separator|the [red] and|then [blue]"},
		{name: "red in its block, blue! in the block that Enter made", layout: "separator:separator|own:the [red] and|:then [blue!]",
			block: "the red and", quote: "blue", marked: "separator|the [red] and|then [blue!]"},
		{name: "azure in its block, a copy below", layout: "own:the [azure]|separator:separator|red:a [blue]",
			block: "the azure", quote: "blue", marked: "the [azure]|separator|a [blue]"},
		{name: "a copy above, azure in its block", layout: "red:a [blue]|separator:separator|own:the [azure]",
			block: "the azure", quote: "blue", marked: "a [blue]|separator|the [azure]"},
		{name: "a copy above without the mark on its middle, azure in its block", layout: "red:a [b]lu[e]|separator:separator|own:the [azure]",
			block: "the azure", quote: "blue", marked: "a [blue]|separator|the [azure]"},
		{name: "a copy above, red and blue in its block", layout: "red:a [blue]|separator:separator|own:the [red] and [blue]",
			block: "the red and blue", quote: "blue", marked: "a blue|separator|the [red] and [blue]"},
		{name: "two edited copies, its block gone", layout: "red:a [red]|separator:separator|:the [green]",
			quote: "red green", marked: "a [red]|separator|the [green]"},
		{name: "red in its block, green in another, blue deleted", layout: "separator:separator|own:the [red]|red:a [green]",
			block: "the red", quote: "red", marked: "separator|the [red]|a [green]"},
		{name: "green in another block, blue deleted", layout: "red:a [green]|separator:separator|own:the rest",
			block: "a green", quote: "green", marked: "a [green]|separator|the rest"},
		{name: "azure in its block", layout: "red:a red|separator:separator|own:the [azure]",
			block: "the azure", quote: "azure", marked: "a red|separator|the [azure]"},
		{name: "azure, and the anchor names no block", layout: "red:a red|separator:separator|own:the [azure]", noBlock: true,
			block: "the azure", quote: "azure", marked: "a red|separator|the [azure]"},
		{name: "the whole paragraph blue, its copy red directly below", layout: "separator:separator|own:[blue]|red:[red]",
			block: "blue", quote: "blue", marked: "separator|[blue]|[red]"},
		{name: "the copy red directly above the whole paragraph blue", layout: "separator:separator|red:[red]|own:[blue]",
			block: "blue", quote: "blue", marked: "separator|[red]|[blue]"},
		{name: "azure is the whole paragraph, a copy directly above", layout: "separator:separator|red:[red]|own:[azure]",
			block: "azure", quote: "red azure", marked: "separator|[red]|[azure]"},
		{name: "azure is the whole paragraph, a copy directly below", layout: "separator:separator|own:[azure]|red:[red]",
			block: "azure", quote: "azure red", marked: "separator|[azure]|[red]"},
		{name: "an empty paragraph between blue and its copy red", layout: "separator:separator|own:[blue]|:|red:[red]",
			block: "blue", quote: "blue", marked: "separator|[blue]|[red]"},
		{name: "Enter before blue, its copy red directly below", layout: "separator:separator|own:the|:[blue]|red:[red]",
			block: "the", quote: "blue", marked: "separator|the|[blue]|[red]"},
		{name: "Enter inside blue, a copy directly above", layout: "separator:separator|red:[blue]|own:x [bl]|:[ue]",
			block: "x bl", quote: "blue", marked: "separator|[blue]|x [bl]|[ue]"},
		{name: "both halves of blue after Enter, copies of both directly above",
			before: "separator:separator|own:the [bl]|:[ue] and",
			layout: "separator:separator|:the [bl]|:[ue] and|own:the [bl]|:[ue] and",
			block:  "the bl", quote: "bl ue", marked: "separator|the bl|ue and|the [bl]|[ue] and"},
		{name: "both halves of blue after Enter, copies of both directly above, after a refresh",
			before: "separator:separator|own:the [bl]|:[ue] and", settled: true, refreshed: "bl ue",
			layout: "separator:separator|:the [bl]|:[ue] and|own:the [bl]|:[ue] and",
			block:  "the bl", quote: "bl ue", marked: "separator|the bl|ue and|the [bl]|[ue] and"},
		{name: "red directly above, blue twice in its block, after a refresh", layout: "separator:separator|red:one [red]|own:[blue] and [blue]",
			settled: true, refreshed: "blue",
			block: "blue and blue", quote: "blue", marked: "separator|one [red]|[blue] and [blue]"},
		{name: "the middle of blue without the mark", layout: "separator:separator|own:the [b]lu[e]",
			block: "the blue", quote: "blue", marked: "separator|the [blue]"},
		{name: "the middle of blue without the mark, after a refresh that wrote no version",
			before: "red:a red|separator:separator|own:the [b]lu[e]", layout: "red:a red|separator:separator|own:the [b]lu[e]",
			block: "the blue", quote: "blue", marked: "a red|separator|the [blue]"},
		{name: "the middle of blue without the mark, a copy above", layout: "red:a [blue]|separator:separator|own:the [b]lu[e]",
			block: "the blue", quote: "blue", marked: "a blue|separator|the [blue]"},
		{name: "the middle of blue without the mark, a copy directly below", layout: "separator:separator|own:the [b]lu[e]|red:[blue]",
			block: "the blue", quote: "blue", marked: "separator|the [blue]|blue"},
		{name: "the middle of blue without the mark, and the anchor names no block", layout: "separator:separator|own:the [b]lu[e]", noBlock: true,
			block: "the blue", quote: "blue", marked: "separator|the [blue]"},
		{name: "Enter before blue, its middle without the mark", layout: "separator:separator|own:the|:[b]lu[e]",
			block: "blue", quote: "blue", marked: "separator|the|[blue]"},
		{name: "both halves of blue after Enter, the middle without the mark",
			before: "separator:separator|own:the [bl]|:[ue] and", layout: "separator:separator|own:the [b]l|:u[e] and",
			block: "the bl", quote: "bl ue", marked: "separator|the [bl]|[ue] and"},
		{name: "blue without the mark on its first letter", layout: "separator:separator|own:the b[lue]",
			block: "the blue", quote: "blue", marked: "separator|the [blue]"},
		{name: "blue without the mark on its last letter", layout: "separator:separator|own:the [blu]e",
			block: "the blue", quote: "blue", marked: "separator|the [blue]"},
		{name: "the whole paragraph blue without the mark on its first letter, a copy directly below", layout: "separator:separator|own:b[lue]|red:[blue]",
			block: "blue", quote: "blue", marked: "separator|[blue]|blue"},
		{name: "the whole paragraph blue without the mark on its last letter, a copy directly above", layout: "separator:separator|red:[blue]|own:[blu]e",
			block: "blue", quote: "blue", marked: "separator|blue|[blue]"},
		{name: "the whole paragraph blue without the mark on its first letter, its copy red directly below", layout: "separator:separator|own:b[lue]|red:[red]",
			block: "blue", quote: "blue", marked: "separator|[blue]|[red]"},
		{name: "the second ha of three without the mark, the comment on the last two",
			before: "separator:separator|own:ha [ha ha]", layout: "separator:separator|own:ha ha [ha]",
			block: "ha ha ha", quote: "ha ha", marked: "separator|ha [ha ha]"},
		{name: "the mark on the middle alone, in two stretches of its quote",
			before: "separator:separator|own:[a b a] b a", layout: "separator:separator|own:a b [a] b a",
			block: "a b a b a", quote: "a", marked: "separator|a b [a] b a"},
		{name: "beta alone keeps the mark, and the upload changes its paragraph",
			before: "separator:separator|own:the [beta gamma delta]", layout: "separator:separator|own:the [beta] gamma delta",
			upload: "separator|our beta gamma delta", block: "our beta gamma delta", quote: "beta gamma delta", marked: "separator|our [beta gamma delta]"},
		{name: "both halves of blue after Enter, a word typed behind the second, all marked",
			before: "separator:separator|own:the [bl]|:[ue]", layout: "separator:separator|own:the [bl]|:[ue!]",
			block: "the bl", quote: "bl ue!", marked: "separator|the [bl]|[ue!]"},
		{name: "the middle of blue without the mark and changed", layout: "separator:separator|own:the [b]LU[e]",
			block: "the bLUe", quote: "be", marked: "separator|the [b]LU[e]"},
		{name: "a copy above, the upload deletes its block", layout: "red:copied [blue]|separator:separator|own:the [blue]",
			upload: "copied blue|separator", quote: "blue", marked: "copied blue|separator"},
		{name: "a copy above, which the upload deletes", layout: "red:copied [blue]|separator:separator|own:the [blue]",
			upload: "separator|the blue", block: "the blue", quote: "blue", marked: "separator|the [blue]"},
		{name: "a copy above, the upload changes other words of its block", layout: "red:copied [blue]|separator:separator|own:the [blue]",
			upload: "copied blue|separator|that blue", block: "that blue", quote: "blue", marked: "copied blue|separator|that [blue]"},
		{name: "Enter inside blue", layout: "separator:separator|own:the [bl]|:[ue] and",
			block: "the bl", quote: "bl ue", marked: "separator|the [bl]|[ue] and"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, placesOpenComment, !row.noBlock)
			if row.before != "" {
				document.settles(row.before + tail)
			}
			layout := row.layout + tail
			document.peerWrites(layout)
			if row.settled {
				settleCurrentGeneration(t, document.service, document.artifactID)
				layout += " one"
				document.settles(layout)
				if got := document.reads().quote; got != row.refreshed {
					t.Fatalf("the refresh left the quote %q, want %q", got, row.refreshed)
				}
			}
			uploaded := layout + " of the upload"
			if row.upload != "" {
				uploaded = row.upload + tail
			}
			document.uploads(uploaded)
			want := placesAnchor{block: row.block, quote: row.quote, orphaned: !strings.Contains(row.marked, "["),
				marked: row.marked + "|" + strings.TrimPrefix(uploaded[strings.LastIndex(uploaded, "|"):], "|tail:")}
			if got := document.reads(); got != want {
				t.Errorf("the anchor reads %+v, want %+v", got, want)
			}
		})
	}
}

type placesPage struct {
	*statusFramePage
	document *placesDocument
	undo     *crdt.UndoManager
}

func (d *placesDocument) opensPage() *placesPage {
	d.t.Helper()
	d.ids["entered"] = "00000000-0000-4000-8000-0000000000e7"
	page := dialWritableStatusFramePage(d.t, newTestServer(d.t, d.service).URL, d.artifactID)
	page.handshake()
	undo := crdt.NewUndoManager(page.doc, []crdt.SharedType{page.doc.GetXmlFragment(fragmentName)})
	testcleanup.Add(d.t, undo.Destroy)
	return &placesPage{statusFramePage: page, document: d, undo: undo}
}

func (p *placesPage) sends(edit func()) {
	p.t.Helper()
	sent, answers := p.doc.StateVector(), len(p.statuses)
	edit()
	p.sendSync(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(p.doc, sent)))
	p.readUntil("the room's answer to the page's edit", func() bool { return len(p.statuses) > answers })
	if p.statuses[len(p.statuses)-1] != 1 {
		p.t.Fatalf("the room refused the page's edit: %v", p.statuses)
	}
}

func (p *placesPage) writes(layout string) {
	p.t.Helper()
	p.sends(func() {
		fragment := p.doc.GetXmlFragment(fragmentName)
		if err := p.doc.TransactE(func(txn *crdt.Transaction) error {
			tree, err := treeOfTransaction(txn, fragment)
			if err != nil {
				return err
			}
			return pmdoc.Update(txn, fragment, p.document.laidOut(layout)(tree))
		}); err != nil {
			p.t.Fatalf("edit the page: %v", err)
		}
	})
}

func (p *placesPage) undoes() {
	p.t.Helper()
	p.sends(func() {
		if !p.undo.Undo() {
			p.t.Fatal("the page held nothing to undo")
		}
	})
}

func (d *placesDocument) awaits(what string, want placesAnchor) {
	d.t.Helper()
	testwait.Until(d.t, what, func() (placesAnchor, bool) {
		got := d.reads()
		return got, got == want
	})
}

func TestAnUndoneSplitOrJoinLeavesTheCommentOnTheBlockOfItsWords(t *testing.T) {
	t.Parallel()
	undone := placesAnchor{block: "the blue", quote: "blue", marked: "a red|separator|the [blue]|tail"}
	for _, row := range []struct {
		name, layout string
		settled      placesAnchor
	}{
		{
			name: "a split before the words", layout: "red:a red|separator:separator|own:the |entered:[blue]|tail:tail",
			settled: placesAnchor{block: "blue", quote: "blue", marked: "a red|separator|the |[blue]|tail"},
		},
		{
			name: "a join into the paragraph above", layout: "red:a red|separator:separatorthe [blue]|tail:tail",
			settled: placesAnchor{block: "separatorthe blue", quote: "blue", marked: "a red|separatorthe [blue]|tail"},
		},
	} {
		t.Run(row.name+", undone after its settlement", func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocumentSettling(t, placesOpenComment, true, 20*time.Millisecond)
			page := document.opensPage()
			page.writes(row.layout)
			document.awaits("the timer's settlement of the edit to move the comment", row.settled)
			page.undoes()
			document.awaits("the timer's settlement of the undo to move the comment back", undone)
		})
		t.Run(row.name+", undone before a settlement", func(t *testing.T) {
			t.Parallel()
			document := newPlacesDocument(t, placesOpenComment, true)
			page := document.opensPage()
			page.writes(row.layout)
			page.undoes()
			settleCurrentGeneration(t, document.service, document.artifactID)
			if got := document.reads(); got != undone {
				t.Errorf("after the settlement the anchor reads %+v, want %+v", got, undone)
			}
		})
	}
}

func TestTheNextEditMovesACommentThatAnOlderServerLeftOnTheBlockAbove(t *testing.T) {
	t.Parallel()
	document := newPlacesDocument(t, placesOpenComment, true)
	pinAnchorBlock(t, document.service, document.kind, placesMarkID, document.ids["separator"])
	left := placesAnchor{block: "separator", quote: "blue", marked: "a red|separator|the [blue]|tail"}
	if got := document.reads(); got != left {
		t.Fatalf("before the edit the anchor reads %+v, want %+v", got, left)
	}
	document.settles("red:a red|separator:separator|own:the [blue]|tail:tail one")
	want := placesAnchor{block: "the blue", quote: "blue", marked: "a red|separator|the [blue]|tail one"}
	if got := document.reads(); got != want {
		t.Errorf("after the edit the anchor reads %+v, want %+v", got, want)
	}
}
