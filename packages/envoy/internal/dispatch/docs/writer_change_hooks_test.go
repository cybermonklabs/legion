//go:build testhooks

package docs

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (d savedDocument) newest(t *testing.T) (number int, markdown string, writer int) {
	t.Helper()
	if err := d.database.Pool.QueryRow(t.Context(), `
		select number, markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, d.artifactID).Scan(&number, &markdown, &writer); err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	return number, markdown, writer
}

func (d savedDocument) withTyped(codec doctext.Codec) string {
	last := "Typed. Last \\[d] words.\n"
	if codec == doctext.Go() {
		last = "Typed. Last [d] words.\n"
	}
	at := strings.Index(d.markdown, "Last ")
	return d.markdown[:at] + last + d.markdown[at+strings.Index(d.markdown[at:], "\n")+1:]
}

func (p *roomPeer) typeAt(prefix, words string) {
	text := p.text(prefix)
	p.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, words, nil) })
}

func (p *roomPeer) typeAndUndo(prefix string) {
	text := p.text(prefix)
	p.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
	p.send(func(txn *crdt.Transaction) { text.Delete(txn, 0, 1) })
}

func (d savedDocument) reword(t *testing.T, service *Service, from, to string) {
	t.Helper()
	editLiveTree(t, service, d.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		markdown, err := documentMarkdown(tree)
		if err != nil || strings.Count(markdown, from) != 1 {
			t.Fatalf("the document holds %q %d times (%v), want once:\n%s", from, strings.Count(markdown, from), err, markdown)
		}
		next, err := pmdoc.ParseRendering(strings.Replace(markdown, from, to, 1))
		if err != nil {
			t.Fatalf("read the changed document: %v", err)
		}
		keepIDs(tree, next)
		return next
	})
}

func keepIDs(from, to *pmdoc.Node) {
	if from.Type != to.Type {
		return
	}
	if to.ID() == "" && from.ID() != "" {
		to.SetID(from.ID())
	}
	for index := range min(len(from.Children), len(to.Children)) {
		keepIDs(from.Children[index], to.Children[index])
	}
}

func TestTurningTheSwitchMakesNoVersion(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		wrote  doctext.Codec
		number int
	}{
		"the Go copy wrote it":       {doctext.Go(), pmdoc.RendererVersion},
		"an older Go copy wrote it":  {doctext.Go(), pmdoc.RendererVersion - 1},
		"the editor's code wrote it": {doctexttest.Respelled(), doctext.EditorWriter},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saved := saveDocument(t, row.wrote, openedDocument, nil)
			saved.respell(t, saved.markdown, row.number)
			for round := range 3 {
				for _, codec := range []doctext.Codec{doctexttest.Respelled(), doctext.Go()} {
					service, peer := saved.open(t, codec)
					if err := joinedWrite(service, func(ctx context.Context) error {
						_, err := service.SnapshotVersion(ctx, saved.artifactID, reuseAlice)
						return err
					}); err != nil {
						t.Fatalf("round %d: pin the version of a comment: %v", round, err)
					}
					saved.assertNoNewVersion(t, service)
					peer.typeAndUndo("Last ")
					saved.assertNoNewVersion(t, service)
					closeDocumentRoom(t, service, saved.artifactID)
					if _, markdown, writer := saved.newest(t); markdown != saved.markdown || writer != row.number {
						t.Fatalf("round %d: the version by writer %d reads\n%s\nwant that by writer %d\n%s", round, writer, markdown, row.number, saved.markdown)
					}
				}
			}
		})
	}
}

func TestAnEditAfterTheSwitchMakesOneVersionWithTheNewWriter(t *testing.T) {
	t.Parallel()
	for writer, wrote := range bothCopies() {
		for reader, codec := range bothCopies() {
			t.Run("written by "+writer+", edited with "+reader, func(t *testing.T) {
				t.Parallel()
				saved := saveDocument(t, wrote, openedDocument, nil)
				service, peer := saved.open(t, codec)
				peer.typeAt("Last ", "Typed. ")
				for range 2 {
					settleCurrentGeneration(t, service, saved.artifactID)
				}
				if versions := storedVersions(t, saved.database, saved.artifactID); versions != saved.versions+1 {
					t.Errorf("the document has %d versions, want one more than %d", versions, saved.versions)
				}
				if _, markdown, number := saved.newest(t); markdown != saved.withTyped(codec) || number != codec.Writer() {
					t.Errorf("the version by writer %d reads\n%s\nwant that by writer %d\n%s", number, markdown, codec.Writer(), saved.withTyped(codec))
				}
			})
		}
	}
}

var askID = regexp.MustCompile(`:::ask\{#([\w-]+)`)

func TestACopiedQuestionGetsItsOwnIDInTheVersion(t *testing.T) {
	t.Parallel()
	const question = ":::ask{#first urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- This\n- That\n:::\n"
	for reader, codec := range bothCopies() {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			saved := saveDocument(t, codec, "Before [x] words.\n\n"+question+"\nLast [d] words.\n", nil)
			service, _ := saved.open(t, codec)
			list, err := pmdoc.ParseRendering("- one\n- two\n")
			if err != nil {
				t.Fatal(err)
			}
			editLiveTree(t, service, saved.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = slices.Insert(tree.Children, 2, copiedNode(tree.Children[1]), list.Children[0])
				return tree
			})
			settleCurrentGeneration(t, service, saved.artifactID)
			_, markdown, _ := saved.newest(t)
			ids := askID.FindAllStringSubmatch(markdown, -1)
			if len(ids) != 2 || ids[0][1] == ids[1][1] {
				t.Errorf("the version names the questions %q, want two ids:\n%s", ids, markdown)
			}
			shown, blocks, err := service.TextWithBlocks(t.Context(), saved.artifactID)
			if err != nil || shown != markdown {
				t.Fatalf("the document reads\n%s\n(%v), want its version\n%s", shown, err, markdown)
			}
			for _, word := range []string{"one", "two"} {
				if !slices.ContainsFunc(blocks, func(block model.ArtifactBlock) bool {
					return block.Type == "paragraph" && block.ID != "" && strings.Contains(shown[block.From:block.To], word) && !strings.Contains(shown[block.From:block.To], "?")
				}) {
					t.Errorf("no block of the document is the paragraph %q of the list: %+v", word, blocks)
				}
			}
		})
	}
}

func TestABlockInAListIsFoundAfterARestart(t *testing.T) {
	t.Parallel()
	for writer, wrote := range bothCopies() {
		for reader, codec := range bothCopies() {
			t.Run("written by "+writer+", opened by "+reader, func(t *testing.T) {
				t.Parallel()
				saved := saveDocument(t, wrote, openedDocument, nil)
				service, _ := saved.open(t, codec)
				shown, blocks, err := service.TextWithBlocks(t.Context(), saved.artifactID)
				if err != nil {
					t.Fatal(err)
				}
				at := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool {
					return block.Type == "paragraph" && strings.TrimSpace(shown[block.From:block.To]) == "more of one"
				})
				if at < 0 {
					t.Fatalf("no block is the second paragraph of the first item: %+v", blocks)
				}
				if _, err := joinedApplyOps(service, saved.artifactID, []model.EditOp{{Op: "delete", Block: blocks[at].ID}}, reuseAgent, nil); err != nil {
					t.Fatalf("delete the paragraph by its id: %v", err)
				}
				if left, _, err := service.TextWithBlocks(t.Context(), saved.artifactID); err != nil || strings.Contains(left, "more of one") || !strings.Contains(left, "- one\n") || !strings.Contains(left, "- two\n") {
					t.Errorf("without the paragraph the document reads\n%s\n(%v)", left, err)
				}
			})
		}
	}
}

func TestATextInBothSpellingsCostsNothing(t *testing.T) {
	t.Parallel()
	saved := saveDocument(t, doctext.Go(), "See [one] first.\n\n"+checksDocument(firstCheck, firstWords, secondCheck)+"\nLast [d] words.\n", nil)
	service, peer := saved.open(t, doctexttest.Respelled())
	peer.typeAt("Last ", "Typed. ")
	settleCurrentGeneration(t, service, saved.artifactID)
	approved, markdown, writer := saved.newest(t)
	if writer != doctext.EditorWriter || !strings.Contains(markdown, "See [one] first.") || !strings.Contains(markdown, `Last \[d] words.`) {
		t.Fatalf("the version by writer %d does not hold both spellings:\n%s", writer, markdown)
	}
	approveStoredVersion(t, saved.database, saved.artifactID, approved, "alice")
	shown, blocks, err := service.TextWithBlocks(t.Context(), saved.artifactID)
	if err != nil {
		t.Fatal(err)
	}
	see := blocks[slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return strings.HasPrefix(shown[block.From:block.To], "See ") })].ID
	changed := func() (version int) {
		if err := saved.database.Pool.QueryRow(t.Context(), `select changed_version from document_blocks where artifact_id = $1 and block_id = $2`, saved.artifactID, see).Scan(&version); err != nil {
			t.Fatalf("read when the block was changed: %v", err)
		}
		return version
	}
	since := changed()
	for index, turn := range []struct {
		codec    doctext.Codec
		from, to string
	}{
		{doctexttest.Respelled(), "go test ./first", "go test ./first -race"},
		{doctext.Go(), "go test ./second", "go test ./second -race"},
	} {
		if index > 0 {
			closeDocumentRoom(t, service, saved.artifactID)
			service, peer = saved.open(t, turn.codec)
		}
		before, _, _ := saved.newest(t)
		peer.typeAndUndo("See ")
		settleCurrentGeneration(t, service, saved.artifactID)
		if number, _, _ := saved.newest(t); number != before || changed() != since {
			t.Errorf("turn %d: after a letter that was typed and taken back the version is %d and the block is of %d, want %d and %d", index, number, changed(), before, since)
		}
		saved.reword(t, service, turn.from, turn.to)
		named := namedVersionByTheAgent(t, service, saved.artifactID, "Another run")
		var reviews int
		if err := saved.database.Pool.QueryRow(t.Context(), `
			select count(*) from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
		`, saved.artifactID, named).Scan(&reviews); err != nil {
			t.Fatalf("read the approval of version %d: %v", named, err)
		}
		if named != before+1 || reviews != 1 || changed() != since {
			t.Errorf("turn %d: with another run the version is %d with %d approvals, and the block is of %d, want %d with one, and %d", index, named, reviews, changed(), before+1, since)
		}
	}
}

func TestTheCloseOfAnIssueWritesTheChangedBlockOnly(t *testing.T) {
	t.Parallel()
	for reader, codec := range bothCopies() {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			saved := saveDocument(t, doctext.Go(), openedDocument, nil)
			var mu sync.Mutex
			var written []string
			service, peer := saved.open(t, doctexttest.Codec{
				WriterNumber: codec.Writer(),
				ReadFunc:     codec.Read,
				WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
					writings, err := codec.Write(ctx, runs)
					mu.Lock()
					defer mu.Unlock()
					for _, writing := range writings {
						written = append(written, strings.TrimSpace(writing.Markdown))
					}
					return writings, err
				},
			})
			peer.typeAt("Last ", "Typed. ")
			waitForLandedAppends(t, service, saved.artifactID)
			if err := joinedCommit(t, service, func(ctx context.Context, _ pgx.Tx) error {
				return service.PrepareIssueClose(ctx, "DOC-1", nil)
			}); err != nil {
				t.Fatalf("close the issue: %v", err)
			}
			want := saved.withTyped(codec)
			if _, markdown, writer := saved.newest(t); markdown != want || writer != codec.Writer() {
				t.Errorf("the version by writer %d reads\n%s\nwant that by writer %d\n%s", writer, markdown, codec.Writer(), want)
			}
			if versions := storedVersions(t, saved.database, saved.artifactID); versions != saved.versions+1 {
				t.Errorf("the document has %d versions, want one more than %d", versions, saved.versions)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(written) == 0 || slices.ContainsFunc(written, func(text string) bool {
				return !strings.HasPrefix(text, "Typed. Last ") || strings.Contains(text, "\n")
			}) {
				t.Errorf("the close wrote %q, want the changed paragraph alone", written)
			}
		})
	}
}

func TestTheSavedTextIsTheWholeDocumentsText(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ document, from, to string }{
		"an item more":                      {"Before [x].\n\n- one\n- two\n\nAfter [y].\n", "- two", "- two\n- three"},
		"an item less":                      {"- one\n- two\n- three\n\nAfter [y].\n", "- two\n", ""},
		"an item that makes the list loose": {"- one\n- two\n\nAfter [y].\n", "- two", "- two\n\n  more [z]"},
		"a list beside a list":              {"- one\n\nBetween [x].\n\n- two\n", "Between [x].\n\n", ""},
		"a wider cell":                      {"| a | b |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n\nAfter [y].\n", "| 3 |", "| [three] more |"},
		"a row more":                        {"| a | b |\n| --- | --- |\n| 1 | 2 |\n\nAfter [y].\n", "| 1 | 2 |", "| 1 | 2 |\n| 3 | 4 |"},
		"another heading":                   {"| a | b |\n| --- | --- |\n| 1 | 2 |\n\nAfter [y].\n", "| a |", "| [a] |"},
		"a footnote's words":                {"Words[^a] and [x].\n\n[^a]: A note.\n\nAfter [y].\n", "A note.", "Another [z] note."},
		"a footnote more":                   {"Words[^a] here.\n\n[^a]: A note.\n", "here.\n\n[^a]: A note.", "here[^b].\n\n[^a]: A note.\n\n[^b]: And one."},
		"words before the first rule":       {"***\n\nAfter [y].\n", "***", "Before [x].\n\n***"},
		"no words before the first rule":    {"Before [x].\n\n***\n\nAfter [y].\n", "Before [x].\n\n", ""},
		"a callout's title and a paragraph": {":::callout{#call kind=\"note\" title=\"Old\"}\nFirst [x]\n\nSecond\n:::\n\nAfter [y].\n", "title=\"Old\"}\nFirst [x]", "title=\"New\"}\nFirst [z] again"},
		"a paragraph of a callout, deep":    {":::callout{#call kind=\"note\"}\n- one\n\n  deep [x]\n:::\n\nAfter [y].\n", "deep [x]", "deeper [z]"},
	} {
		for reader, codec := range bothCopies() {
			t.Run(name+", with "+reader, func(t *testing.T) {
				t.Parallel()
				saved := saveDocument(t, doctext.Go(), row.document, nil)
				service, _ := saved.open(t, codec)
				if _, _, err := service.TextWithBlocks(t.Context(), saved.artifactID); err != nil {
					t.Fatal(err)
				}
				saved.reword(t, service, row.from, row.to)
				settleCurrentGeneration(t, service, saved.artifactID)
				_, markdown, writer := saved.newest(t)
				whole, err := documentMarkdown(liveTree(t, service, saved.artifactID))
				if err != nil {
					t.Fatal(err)
				}
				back, err := pmdoc.ParseRendering(markdown)
				if err != nil {
					t.Fatalf("read the version: %v", err)
				}
				read, err := documentMarkdown(back)
				if err != nil || read != whole || writer != codec.Writer() {
					t.Errorf("the version by writer %d\n%s\nreads as\n%s\n(%v), want by writer %d\n%s", writer, markdown, read, err, codec.Writer(), whole)
				}
				if codec == doctext.Go() && markdown != whole {
					t.Errorf("the version is\n%s\nwant the text of the whole document\n%s", markdown, whole)
				}
			})
		}
	}
}
