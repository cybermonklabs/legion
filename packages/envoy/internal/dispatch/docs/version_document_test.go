package docs

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

var versionDocumentSeeds = []uint64{1, 2, 3, 4}

type versionedPage struct {
	processPair
	t      *testing.T
	random *rand.Rand
	typed  int
}

var waysToStoreAVersion = []struct {
	name  string
	store func(page *versionedPage, on *Service)
}{
	{"a settlement of typed blocks", (*versionedPage).settleTypedBlocks},
	{"a settlement that repairs a repeated id", (*versionedPage).settleRepeatedID},
	{"an agent's edit of the open page", (*versionedPage).editOpenPage},
	{"an agent's edit of the closed page", (*versionedPage).editClosedPage},
	{"a named version", (*versionedPage).nameVersion},
	{"a comment on a block with no id", (*versionedPage).commentOnNewBlock},
	{"edits through two servers", (*versionedPage).editThroughBothServers},
	{"an upload", (*versionedPage).upload},
	{"another renderer's spelling", (*versionedPage).respellVersion},
}

func TestTheEditsOfEachVersionGiveItsBlocks(t *testing.T) {
	t.Parallel()
	for _, seed := range versionDocumentSeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			page := &versionedPage{
				processPair: newSeededProcessPair(t, "Opening.\n"),
				t:           t,
				random:      rand.New(rand.NewPCG(seed, 7364)),
			}
			settleCurrentGeneration(t, page.taskA, page.artifactID)
			page.requireTheEditsGiveTheVersion(page.taskA, "the first settlement")
			for range 2 {
				for _, index := range page.random.Perm(len(waysToStoreAVersion)) {
					way, on := waysToStoreAVersion[index], page.server()
					before := savedVersion(t, page.database, page.artifactID)
					way.store(page, on)
					if after := savedVersion(t, page.database, page.artifactID); after <= before {
						t.Fatalf("%s left version %d the newest, so nothing here is tested", way.name, after)
					}
					page.requireTheEditsGiveTheVersion(on, way.name)
				}
			}
		})
	}
}

func (p *versionedPage) server() *Service {
	return []*Service{p.taskA, p.taskB}[p.random.IntN(2)]
}

// settle first gives on's page the edits of the other server: a settlement that has to take them in stores the new
// ids alone and leaves the version to the next one.
func (p *versionedPage) settle(on *Service) {
	p.t.Helper()
	waitForLandedAppends(p.t, on, p.artifactID)
	on.catchUps.catchUp(context.Background(), p.artifactID)
	settleCurrentGeneration(p.t, on, p.artifactID)
}

func (p *versionedPage) words(what string) string {
	p.typed++
	return fmt.Sprintf("%s %d.", what, p.typed)
}

func (p *versionedPage) typeBlocks(on *Service, markdown string) {
	p.t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		p.t.Fatalf("parse the typed blocks: %v", err)
	}
	removeBlockIDs(parsed)
	editLiveTree(p.t, on, p.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	})
}

func (p *versionedPage) untypedBlocks() string {
	return []string{
		p.words("Paragraph") + "\n",
		"# " + p.words("Heading") + "\n",
		p.words("Before a list") + "\n\n- " + p.words("Item") + "\n- " + p.words("Item") + "\n",
		p.words("Before a quote") + "\n\n> " + p.words("Quote") + "\n",
	}[p.random.IntN(4)]
}

func (p *versionedPage) settleTypedBlocks(on *Service) {
	p.typeBlocks(on, p.untypedBlocks())
	if p.random.IntN(2) == 0 {
		p.typeBlocks(on, ":::plan_task{}\n"+p.words("Task")+"\n:::\n")
	}
	p.settle(on)
}

func (p *versionedPage) settleRepeatedID(on *Service) {
	copied := appendBlocks(p.t, p.words("Copy")+"\n")
	editLiveTree(p.t, on, p.artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = copied(tree)
		tree.Children[len(tree.Children)-1].Attrs.BlockID = tree.Children[0].Attrs.BlockID
		return tree
	})
	if repairs := pmdoc.BlockIDRepairCount(liveTree(p.t, on, p.artifactID)); repairs == 0 {
		p.t.Fatal("no block of the page repeats an id, so nothing here is tested")
	}
	p.settle(on)
}

func (p *versionedPage) agentVersion(on *Service) {
	p.t.Helper()
	edit := model.EditOp{Op: "insert", After: "end", Markdown: p.untypedBlocks()}
	named := p.random.IntN(2) == 0
	if err := joinedWrite(on, func(ctx context.Context) error {
		if _, err := on.ApplyOps(ctx, p.artifactID, []model.EditOp{edit}, storedOrderAgent, nil); err != nil {
			return err
		}
		if named {
			_, err := on.NamedVersion(ctx, p.artifactID, "The agent's version", storedOrderAgent)
			return err
		}
		_, err := on.SnapshotVersion(ctx, p.artifactID, storedOrderAgent)
		return err
	}); err != nil {
		p.t.Fatalf("the agent's edit and its version: %v", err)
	}
	waitForLandedAppends(p.t, on, p.artifactID)
}

func (p *versionedPage) editOpenPage(on *Service) {
	if err := on.warmLiveDocument(context.Background(), p.artifactID); err != nil {
		p.t.Fatalf("open the page: %v", err)
	}
	behind := roomBehind(p.t, on, p.artifactID)
	p.typeBlocks(on, p.untypedBlocks())
	if behind {
		// The agent's edit starts from the stored document here, which the typed blocks have to reach first.
		waitForLandedAppends(p.t, on, p.artifactID)
	}
	p.agentVersion(on)
}

func (p *versionedPage) editClosedPage(on *Service) {
	if err := on.Evict(context.Background(), p.artifactID); err != nil {
		p.t.Fatalf("close the page: %v", err)
	}
	if on.srv.GetDoc(p.artifactID) != nil {
		p.t.Fatal("the page is still open, so nothing here is tested")
	}
	p.agentVersion(on)
}

func (p *versionedPage) nameVersion(on *Service) {
	p.typeBlocks(on, p.untypedBlocks())
	waitForLandedAppends(p.t, on, p.artifactID)
	if _, err := namedVersion(p.t, on, p.artifactID, "A named version", storedOrderBob); err != nil {
		p.t.Fatalf("name a version: %v", err)
	}
}

func (p *versionedPage) commentOnNewBlock(on *Service) {
	passage := p.words("Passage")
	p.typeBlocks(on, passage+"\n")
	waitForLandedAppends(p.t, on, p.artifactID)
	mark := MarkSpec{Kind: MarkComment, ID: fmt.Sprintf("comment-%d", p.typed), By: storedOrderBob}
	if err := joinedWrite(on, func(ctx context.Context) error {
		if _, err := on.MarkQuote(ctx, p.artifactID, mark, passage, nil); err != nil {
			return err
		}
		_, err := on.SnapshotVersion(ctx, p.artifactID, storedOrderBob)
		return err
	}); err != nil {
		p.t.Fatalf("comment on the new block: %v", err)
	}
	waitForLandedAppends(p.t, on, p.artifactID)
}

func (p *versionedPage) editThroughBothServers(on *Service) {
	p.typeBlocks(p.taskA, p.untypedBlocks())
	p.typeBlocks(p.taskB, p.untypedBlocks())
	waitForLandedAppends(p.t, p.taskA, p.artifactID)
	waitForLandedAppends(p.t, p.taskB, p.artifactID)
	p.settle(on)
}

func (p *versionedPage) upload(on *Service) {
	added := p.untypedBlocks()
	if err := joinedWrite(on, func(ctx context.Context) error {
		current, err := on.Text(ctx, p.artifactID)
		if err != nil {
			return err
		}
		_, err = WriteDocumentText(ctx, on, p.artifactID, current+"\n"+added, storedOrderAgent, nil, false, joinedDocumentToken(p.t, ctx, on, p.artifactID))
		return err
	}); err != nil {
		p.t.Fatalf("upload the document: %v", err)
	}
	waitForLandedAppends(p.t, on, p.artifactID)
}

func (p *versionedPage) respellVersion(on *Service) {
	p.typeBlocks(on, p.words("Before a loose list")+"\n\n"+looseList)
	p.settle(on)
	stored := latestVersionMarkdown(p.t, on, p.artifactID)
	respelled := strings.Replace(stored, looseList, respelledLooseList, 1)
	if respelled == stored {
		p.t.Fatalf("the version reads %q, with no loose list to respell", stored)
	}
	respellLatestVersion(p.t, p.database, p.artifactID, respelled, pmdoc.RendererVersion-1)
}

type blockText struct{ id, kind, text string }

func blockTexts(markdown string, blocks []pmdoc.BlockOffset) []blockText {
	texts := make([]blockText, len(blocks))
	for index, block := range blocks {
		texts[index] = blockText{id: block.ID, kind: block.Type, text: markdown[block.From:block.To]}
	}
	return texts
}

func (p *versionedPage) requireTheEditsGiveTheVersion(on *Service, way string) {
	p.t.Helper()
	ctx := context.Background()
	markdown, blocks, err := on.TextWithBlocks(ctx, p.artifactID)
	if err != nil {
		p.t.Fatalf("after %s: read the page: %v", way, err)
	}
	want := blockTexts(markdown, blockOffsetsOf(blocks))
	withoutID := pmdoc.BlockIDRepairCount(liveTree(p.t, on, p.artifactID)) > 0
	number := savedVersion(p.t, p.database, p.artifactID)
	if withoutID && p.dropIndexedVersion(number) {
		p.t.Logf("after %s: version %d was indexed as it was stored", way, number)
	}
	document, found, err := p.server().readVersionDocument(ctx, p.artifactID)
	if err != nil || !found {
		p.t.Fatalf("after %s: version %d read from its edits = %t, %v, want its document", way, number, found, err)
	}
	if document.version != number || document.markdown != markdown {
		p.t.Fatalf("after %s: the edits give version %d as\n%s\nwant version %d, which the page reads as\n%s", way, document.version, document.markdown, number, markdown)
	}
	if stored := latestVersionMarkdown(p.t, on, p.artifactID); way != "another renderer's spelling" && document.markdown != stored {
		p.t.Fatalf("after %s: the edits give\n%s\nwant the version's text\n%s", way, document.markdown, stored)
	}
	if got := blockTexts(document.markdown, document.blocks); !slices.Equal(got, want) {
		p.t.Fatalf("after %s: the edits give the blocks\n%q\nwant those of the page\n%q", way, got, want)
	}
	if !withoutID {
		return
	}
	p.settle(on)
	if after := savedVersion(p.t, p.database, p.artifactID); after != number {
		p.t.Fatalf("after %s: the settlement that gave the new blocks their ids wrote version %d, want none", way, after)
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(p.t, on, p.artifactID)); repairs != 0 {
		p.t.Fatalf("after %s: the settlement left %d blocks to repair, want none", way, repairs)
	}
	p.requireTheEditsGiveTheVersion(on, way)
}

// dropIndexedVersion makes a version that was indexed as it was stored one that no pass has indexed yet: a
// version with a block that has no id reads from its edits only as that.
func (p *versionedPage) dropIndexedVersion(number int) (dropped bool) {
	p.t.Helper()
	tag, err := p.database.Pool.Exec(context.Background(),
		`delete from document_indexed_versions where artifact_id = $1 and version = $2`, p.artifactID, number)
	if err != nil {
		p.t.Fatalf("drop the record of version %d's index: %v", number, err)
	}
	return tag.RowsAffected() > 0
}

func requireNoVersionDocument(t *testing.T, service *Service, artifactID, where string) {
	t.Helper()
	if document, found, err := service.readVersionDocument(context.Background(), artifactID); found || err != nil {
		t.Fatalf("%s: the edits give %+v, found %t, error %v, want false and no error", where, document, found, err)
	}
}

func TestAnUploadOfThePagesTextOverAnUnstoredEditDoesNotReadFromItsEdits(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	awaitHeldAppend(t, entered)
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the page: %v", err)
	}
	shown := liveDocumentToken(t, service, artifactID)
	before := savedVersion(t, service.store, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := WriteDocumentText(ctx, service, artifactID, text, storedOrderAgent, nil, false, shown)
		return err
	}); err != nil {
		t.Fatalf("upload the page's own text: %v", err)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); savedVersion(t, service.store, artifactID) != before+1 || !strings.Contains(stored, "bob") {
		t.Fatalf("the newest version reads %q, want the upload's, with the edit that is not stored", stored)
	}
	requireNoVersionDocument(t, service, artifactID, "with the edit not stored")

	release()
	waitForLandedAppends(t, service, artifactID)
	if past := contentRowsPastLatestVersion(t, service.store, artifactID); past != 1 {
		t.Fatalf("%d edits past the version's place changed the text, want bob's alone", past)
	}
	requireNoVersionDocument(t, service, artifactID, "with the edit stored past the version's place")
}

func TestAVersionReadsFromItsEditsOnlyWhereTheyGiveIt(t *testing.T) {
	t.Parallel()
	const seed = "First.\n\nSecond.\n"
	ctx := context.Background()
	requireVersion := func(t *testing.T, service *Service, artifactID, markdown string) versionDocument {
		t.Helper()
		document, found, err := service.readVersionDocument(ctx, artifactID)
		if err != nil || !found || document.version != 2 || document.markdown != markdown {
			t.Fatalf("the edits give %+v, found %t, error %v, want version 2 as %q", document, found, err, markdown)
		}
		return document
	}

	t.Run("a version with no place", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		requireNoVersionDocument(t, newTestServiceOn(t, history.database), history.artifactID, "with every edit past it")
	})

	t.Run("edits past the end", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		service := newTestServiceOn(t, history.database)
		markdown := history.markdown()
		history.version(markdown, 1)
		history.store(history.edit(replaceRun("Second.", "Second, edited.")), true)
		requireVersion(t, service, history.artifactID, markdown)
		if _, err := NewPgVersioned(history.database).Compact(ctx, history.artifactID, 1); err != nil {
			t.Fatalf("fold every edit into the head: %v", err)
		}
		requireNoVersionDocument(t, service, history.artifactID, "with the edits folded past the end")
	})

	t.Run("another text", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.version("Another text.\n", 1)
		requireNoVersionDocument(t, newTestServiceOn(t, history.database), history.artifactID, "with a version of another text")
	})

	t.Run("an edit that no document takes", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.version(history.markdown(), history.store([]byte("no update"), false))
		requireNoVersionDocument(t, newTestServiceOn(t, history.database), history.artifactID, "with an edit that cannot be folded")
	})

	t.Run("a block that got its id later", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		service := newTestServiceOn(t, history.database)
		added := appendBlocks(t, "Third.\n")
		edited := history.store(history.edit(func(tree *pmdoc.Node) *pmdoc.Node {
			tree = added(tree)
			removeBlockIDs(tree.Children[len(tree.Children)-1])
			return tree
		}), true)
		markdown := history.markdown()
		history.version(markdown, edited)
		if blocks := requireVersion(t, service, history.artifactID, markdown).blocks; len(blocks) != 2 {
			t.Fatalf("the edits give the blocks %+v, want the two with an id", blocks)
		}
		if _, err := history.database.Pool.Exec(ctx,
			`insert into document_indexed_versions (artifact_id, version) values ($1, 2)`, history.artifactID); err != nil {
			t.Fatalf("record version 2 as indexed: %v", err)
		}
		requireNoVersionDocument(t, service, history.artifactID, "with the version indexed and a block with no id")
		history.store(history.edit(func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.EnsureBlockIDs(tree)
			return tree
		}), false)
		if blocks := requireVersion(t, service, history.artifactID, markdown).blocks; len(blocks) != 3 {
			t.Fatalf("the edits give the blocks %+v, want also the one whose id came after the version's place", blocks)
		}
	})

	t.Run("an ask whose state the version leaves out", func(t *testing.T) {
		const state = ` state="answered" answered_by="alice"`
		history := newCraftedHistory(t, ":::ask{#ttl urgency=\"med\" multiple=\"false\""+state+"}\nShip it?\n:::\n")
		stored := strings.Replace(history.markdown(), state, "", 1)
		if stored == history.markdown() {
			t.Fatalf("the document reads %q, want the ask's state in it", stored)
		}
		history.version(stored, 1)
		requireVersion(t, newTestServiceOn(t, history.database), history.artifactID, stored)
	})

	t.Run("an ended context", func(t *testing.T) {
		history := newCraftedHistory(t, seed)
		history.version("Another text.\n", 1)
		ended, end := context.WithCancel(ctx)
		end()
		if _, found, err := newTestServiceOn(t, history.database).readVersionDocument(ended, history.artifactID); found || !errors.Is(err, context.Canceled) {
			t.Fatalf("a read with an ended context = %t, %v, want its error", found, err)
		}
	})
}
